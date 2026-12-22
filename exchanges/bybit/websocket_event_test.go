package bybit

import (
	"context"
	"errors"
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
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestEventPublicConnectionSetup(t *testing.T) {
	t.Parallel()
	streamURL := testnetStreamOrigin + eventPublicPath
	newSetup := func(t *testing.T, subs subscription.List) (*Exchange, *websocket.ConnectionSetup) {
		t.Helper()
		ex := testInstance(t)
		if subs != nil {
			ex.Features.Subscriptions = subs
		}
		setup := ex.EventPublicConnectionSetup(&config.Exchange{WebsocketResponseCheckTimeout: time.Second, WebsocketResponseMaxLimit: 2 * time.Second}, streamURL)
		require.NotNil(t, setup, "EventPublicConnectionSetup must return a setup")
		return ex, setup
	}
	_, setup := newSetup(t, nil)
	assert.Equal(t, streamURL, setup.URL, "EventPublicConnectionSetup should connect to the URL given")
	assert.Equal(t, time.Second, setup.ResponseCheckTimeout, "EventPublicConnectionSetup should use the configured response check timeout")
	assert.Equal(t, 2*time.Second, setup.ResponseMaxLimit, "EventPublicConnectionSetup should use the configured response limit")
	for field, fn := range map[string]any{"Connector": setup.Connector, "GenerateSubscriptions": setup.GenerateSubscriptions, "Subscriber": setup.Subscriber, "Unsubscriber": setup.Unsubscriber, "Handler": setup.Handler} {
		require.NotNilf(t, fn, "EventPublicConnectionSetup must set %s", field)
	}

	t.Run("connector", func(t *testing.T) {
		t.Parallel()
		_, setup := newSetup(t, nil)
		dialled := &pingConnection{FixtureConnection: &FixtureConnection{}}
		require.NoError(t, setup.Connector(t.Context(), dialled), "Connector must not error")
		assert.Len(t, dialled.handlers, 1, "Connector should start the connection's heartbeat")
		assert.Empty(t, dialled.sent, "Connector should connect without authenticating")
	})

	t.Run("failed dial", func(t *testing.T) {
		t.Parallel()
		_, setup := newSetup(t, nil)
		exp := errors.New("dial error")
		failing := &pingConnection{FixtureConnection: &FixtureConnection{dialError: exp}}
		assert.ErrorIs(t, setup.Connector(t.Context(), failing), exp, "Connector should return the dial error")
		assert.Empty(t, failing.handlers, "Connector should start no heartbeat on a connection it could not dial")
	})

	t.Run("default subscriptions", func(t *testing.T) {
		t.Parallel()
		_, setup := newSetup(t, nil)
		subs, err := setup.GenerateSubscriptions(t.Context())
		require.NoError(t, err, "GenerateSubscriptions must not error")
		assert.Empty(t, subs, "GenerateSubscriptions should generate no subscriptions by default")
	})

	t.Run("configured subscriptions", func(t *testing.T) {
		t.Parallel()
		ex, setup := newSetup(t, subscription.List{{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": eventTestTargetSymbol}}})
		subs, err := setup.GenerateSubscriptions(t.Context())
		require.NoError(t, err, "GenerateSubscriptions must not error")
		require.Equal(t, []string{"publicTrade." + eventTestTargetSymbol}, subs.QualifiedChannels(), "GenerateSubscriptions must generate the configured event topic")
		conn := &topicFixtureConnection{match: websocket.NewMatch(), reply: commandReply(t), handler: setup.Handler}
		require.NoError(t, setup.Subscriber(t.Context(), conn, subs), "Subscriber must not error")
		stored := ex.Websocket.GetSubscriptions()
		require.Len(t, stored, 1, "Subscriber must store the subscription")
		assert.Same(t, subs[0], stored[0], "Subscriber should store the subscription generated")
		assert.Equal(t, ChannelEventPublicTrade, stored[0].Channel, "Subscriber should store the subscription to the channel configured")
		assert.Equal(t, "publicTrade."+eventTestTargetSymbol, stored[0].QualifiedChannel, "Subscriber should store the subscription to the topic generated")
		require.NoError(t, setup.Unsubscriber(t.Context(), conn, subs), "Unsubscriber must not error")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "Unsubscriber should remove the subscriptions")
		require.Len(t, conn.sent, 2, "Subscriber and Unsubscriber must each send a request")
		assert.Equal(t, subscribeOperation, conn.sent[0].Operation, "Subscriber should send a subscribe request")
		assert.Equal(t, []string{"publicTrade." + eventTestTargetSymbol}, conn.sent[0].Arguments, "Subscriber should name the topic generated")
		assert.Equal(t, unsubscribeOperation, conn.sent[1].Operation, "Unsubscriber should send an unsubscribe request")
		assert.Equal(t, []string{"publicTrade." + eventTestTargetSymbol}, conn.sent[1].Arguments, "Unsubscriber should name the topic generated")
	})

	t.Run("rejected topics", func(t *testing.T) {
		t.Parallel()
		ex, setup := newSetup(t, subscription.List{{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": "FAILUSDT-15MIN-DOWN"}}})
		subs, err := setup.GenerateSubscriptions(t.Context())
		require.NoError(t, err, "GenerateSubscriptions must not error")
		conn := &topicFixtureConnection{match: websocket.NewMatch(), reply: commandReply(t), handler: setup.Handler}
		assert.ErrorIs(t, setup.Subscriber(t.Context(), conn, subs), errTopicsRejected, "Subscriber should report the topics Bybit failed")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "Subscriber should not store a subscription whose topic Bybit failed")
		assert.ErrorIs(t, setup.Unsubscriber(t.Context(), conn, subs), errTopicsRejected, "Unsubscriber should report the topics Bybit failed")
	})

	t.Run("handler", func(t *testing.T) {
		t.Parallel()
		ex, setup := newSetup(t, nil)
		conn := &topicFixtureConnection{match: websocket.NewMatch(), handler: setup.Handler}
		testexch.FixtureToDataHandler(t, "testdata/wsEventPublic.jsonl", func(ctx context.Context, b []byte) error { return setup.Handler(ctx, conn, b) })
		assert.Equal(t, eventPublicFixtureFrames(), relayedFrames(ex), "Handler should relay each fixture frame decoded")
	})
}

func TestGenerateEventPublicSubscriptions(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	symbol := map[string]any{"symbol": eventTestTargetSymbol}
	ex.Features.Subscriptions = subscription.List{
		{Enabled: true, Channel: subscription.OrderbookChannel},
		{Enabled: true, Channel: ChannelEventOrderbook, Params: symbol},
		{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": eventTestRangeSymbol}, Levels: 1},
		{Enabled: true, Channel: ChannelEventPublicTrade, Params: symbol},
		{Enabled: false, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": eventTestRangeSymbol}},
	}
	subs, err := ex.generateEventPublicSubscriptions(t.Context())
	require.NoError(t, err, "generateEventPublicSubscriptions must not error")
	assert.Equal(t, []string{
		"orderbook.25." + eventTestRangeSymbol,
		"orderbook.25." + eventTestTargetSymbol,
		"publicTrade." + eventTestTargetSymbol,
	}, subs.QualifiedChannels(), "generateEventPublicSubscriptions should qualify each enabled event subscription by its topic")
	for _, s := range subs {
		assert.IsTypef(t, topicKey{}, s.Key, "subscription %s should be keyed by its topic", s.QualifiedChannel)
	}

	unusable := subscription.List{
		{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": 5001801}},
		{Enabled: true, Channel: ChannelEventPublicTrade},
		{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": ""}},
	}
	ex.Features.Subscriptions = append(subscription.List{{Enabled: true, Channel: ChannelEventPublicTrade, Params: symbol}}, unusable...)
	subs, err = ex.generateEventPublicSubscriptions(t.Context())
	assert.NoError(t, err, "generateEventPublicSubscriptions should not error for subscriptions without a usable symbol")
	assert.Equal(t, []string{"publicTrade." + eventTestTargetSymbol}, subs.QualifiedChannels(), "generateEventPublicSubscriptions should return only the subscriptions with a symbol")
	for _, s := range unusable {
		assert.Truef(t, s.Enabled, "generateEventPublicSubscriptions should leave %s with params %v as configured", s.Channel, s.Params)
	}
	subs, err = ex.generateEventPublicSubscriptions(t.Context())
	assert.NoError(t, err, "generateEventPublicSubscriptions should not error when generating again")
	assert.Equal(t, []string{"publicTrade." + eventTestTargetSymbol}, subs.QualifiedChannels(), "generateEventPublicSubscriptions should generate the same subscriptions again")

	for _, unusable := range []struct {
		name   string
		params map[string]any
	}{
		{name: "no params"},
		{name: "empty params", params: map[string]any{}},
		{name: "params without a symbol", params: map[string]any{"label": "weekly"}},
		{name: "a null symbol", params: map[string]any{"symbol": nil}},
		{name: "an empty symbol", params: map[string]any{"symbol": ""}},
		{name: "an integer symbol", params: map[string]any{"symbol": 5001801}},
		{name: "a symbol ID", params: map[string]any{"symbol": uint64(5001801)}},
		{name: "a decoded number symbol", params: map[string]any{"symbol": 5001801.0}},
	} {
		for _, channel := range []string{ChannelEventOrderbook, ChannelEventPublicTrade} {
			t.Run(channel+" with "+unusable.name+" before usable subscriptions", func(t *testing.T) {
				t.Parallel()
				ex := testInstance(t)
				ex.Features.Subscriptions = subscription.List{
					{Enabled: true, Channel: channel, Params: unusable.params},
					{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": eventTestTargetSymbol}},
					{Enabled: true, Channel: channel, Params: unusable.params, Levels: 25},
					{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": eventTestTargetSymbol}},
				}
				subs, err := ex.generateEventPublicSubscriptions(t.Context())
				assert.NoError(t, err, "generateEventPublicSubscriptions should not error for subscriptions without a usable symbol")
				assert.Equal(t, []string{"orderbook.25." + eventTestTargetSymbol, "publicTrade." + eventTestTargetSymbol}, subs.QualifiedChannels(), "generateEventPublicSubscriptions should generate each usable subscription listed after an unusable one")
			})
		}
	}

	for _, tc := range []struct {
		name string
		subs subscription.List
		exp  []string
	}{
		{
			name: "a book without a symbol at default levels after a usable book",
			subs: subscription.List{
				{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": eventTestTargetSymbol}},
				{Enabled: true, Channel: ChannelEventOrderbook},
				{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": eventTestTargetSymbol}},
			},
			exp: []string{"orderbook.25." + eventTestTargetSymbol, "publicTrade." + eventTestTargetSymbol},
		},
		{
			name: "two subscriptions without a symbol before a usable one",
			subs: subscription.List{
				{Enabled: true, Channel: ChannelEventOrderbook},
				{Enabled: true, Channel: ChannelEventPublicTrade},
				{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": eventTestTargetSymbol}},
			},
			exp: []string{"publicTrade." + eventTestTargetSymbol},
		},
		{
			name: "a book without a symbol at 50 levels before a usable subscription",
			subs: subscription.List{
				{Enabled: true, Channel: ChannelEventOrderbook, Levels: 50},
				{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": eventTestTargetSymbol}},
			},
			exp: []string{"publicTrade." + eventTestTargetSymbol},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testInstance(t)
			ex.Features.Subscriptions = tc.subs
			subs, err := ex.generateEventPublicSubscriptions(t.Context())
			assert.NoError(t, err, "generateEventPublicSubscriptions should not error for subscriptions without a usable symbol")
			assert.Equal(t, tc.exp, subs.QualifiedChannels(), "generateEventPublicSubscriptions should generate each usable subscription")
		})
	}

	t.Run("generating while the configuration is marshalled", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": eventTestTargetSymbol}},
			{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": 5001801}},
			{Enabled: true, Channel: ChannelEventPublicTrade},
			{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": ""}},
		}
		// Saving the configuration marshals its subscriptions, which generation only reads, even those it skips
		marshalled := make(chan struct{})
		go func() {
			defer close(marshalled)
			for range 50 {
				_, err := json.Marshal(ex.Features.Subscriptions)
				assert.NoError(t, err, "Marshal should not error")
			}
		}()
		for range 50 {
			_, err := ex.generateEventPublicSubscriptions(t.Context())
			assert.NoError(t, err, "generateEventPublicSubscriptions should not error while the configuration is marshalled")
		}
		select {
		case <-marshalled:
		case <-time.After(time.Minute):
			require.Fail(t, "the configuration must be marshalled within a minute")
		}
	})

	// Setup disables a configured event subscription without a symbol, and the websocket connects every other
	// subscription
	t.Run("connect", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		cfg, err := ex.GetStandardConfig()
		require.NoError(t, err, "GetStandardConfig must not error")
		cfg.WebsocketResponseMaxLimit = time.Minute
		noSymbol := &subscription.Subscription{Enabled: true, Channel: ChannelEventPublicTrade}
		emptySymbol := &subscription.Subscription{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": ""}}
		cfg.Features = &config.FeaturesConfig{
			Enabled: config.FeaturesEnabledConfig{Websocket: true},
			Subscriptions: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
				noSymbol,
				emptySymbol,
				{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": eventTestTargetSymbol}},
			},
		}
		require.NoError(t, ex.Setup(cfg), "Setup must not error")
		assert.False(t, noSymbol.Enabled, "Setup should disable the event subscription without a symbol in the configuration")
		assert.False(t, emptySymbol.Enabled, "Setup should disable the event subscription with an empty symbol in the configuration")
		ex.Name = t.Name()
		spotPair := currency.NewPair(currency.ETH, currency.USDT)
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{spotPair}, false), "StorePairs must not error for the available pairs")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{spotPair}, true), "StorePairs must not error for the enabled pairs")
		// Spot answers with the request ID, and the event stream with the topics it applied
		commandTopics := []string{"orderbook.25." + eventTestTargetSymbol}
		server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, msg []byte, c *gws.Conn) error {
			var req SubscriptionRequest
			if err := json.Unmarshal(msg, &req); err != nil {
				return err
			}
			if req.Operation != subscribeOperation && req.Operation != unsubscribeOperation {
				return nil
			}
			if slices.ContainsFunc(req.Arguments, func(topic string) bool { return slices.Contains(commandTopics, topic) }) {
				return c.WriteJSON(&CommandResponse{Success: true, ConnectionID: "dat42tru7geqm1secqg0-1k55h", Type: commandResponseType, Data: CommandResponseTopics{FailTopics: []string{}, SuccessTopics: req.Arguments}})
			}
			return c.WriteJSON(&SubscriptionResponse{Success: true, ConnectionID: "d9avrat34tmf5pih98i0-gsmne", RequestID: req.RequestID, Operation: req.Operation})
		}))
		server.Start()
		require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(server.URL, "http")), "SetAllConnectionURLs must not error")
		t.Cleanup(func() { stopWebsocket(t, ex) })
		require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
		assert.True(t, ex.Websocket.IsConnected(), "the websocket should be connected")
		exp := []string{"orderbook.25." + eventTestTargetSymbol, "tickers.ETHUSDT"}
		assert.Equal(t, exp, ex.Websocket.GetSubscriptions().QualifiedChannels(), "Connect should subscribe every subscription with a symbol")
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
		assert.Equal(t, exp, ex.Websocket.GetSubscriptions().QualifiedChannels(), "FlushChannels should keep the subscriptions")
	})

	t.Run("two contracts at 10000 levels with an asset after a trade", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": eventTestTargetSymbol}},
			{Enabled: true, Channel: ChannelEventOrderbook, Asset: asset.All, Params: map[string]any{"symbol": eventTestTargetSymbol}, Levels: 10000},
			{Enabled: true, Channel: ChannelEventOrderbook, Asset: asset.All, Params: map[string]any{"symbol": eventTestRangeSymbol}, Levels: 10000},
		}
		subs, err := ex.generateEventPublicSubscriptions(t.Context())
		require.NoError(t, err, "generateEventPublicSubscriptions must not error")
		assert.Equal(t, []string{
			"orderbook.25." + eventTestRangeSymbol,
			"orderbook.25." + eventTestTargetSymbol,
			"publicTrade." + eventTestTargetSymbol,
		}, subs.QualifiedChannels(), "generateEventPublicSubscriptions should give each contract its own orderbook.25 topic beside the trade")
	})

	t.Run("one book per configured entry across depths and outcomes", func(t *testing.T) {
		t.Parallel()
		const (
			below = "BTCUSDT-19DEC26-42000-BELOW"
			above = "BTCUSDT-19DEC26-42000-ABOVE"
		)
		ex := testInstance(t)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Channel: ChannelEventOrderbook, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, Params: map[string]any{"symbol": eventTestUpDownSymbol}, Levels: 50},
			{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": below}, Levels: 50},
			{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": below}, Levels: 25},
			{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": above}, Levels: 25},
		}
		subs, err := ex.generateEventPublicSubscriptions(t.Context())
		require.NoError(t, err, "generateEventPublicSubscriptions must not error")
		assert.Equal(t, []string{
			"orderbook.25." + eventTestUpDownSymbol,
			"orderbook.25." + above,
			"orderbook.25." + below,
			"orderbook.25." + below,
		}, subs.QualifiedChannels(), "generateEventPublicSubscriptions should generate one orderbook.25 topic for each configured book, named by its own symbol")
	})

	for _, tc := range []struct {
		name   string
		levels int
	}{
		{name: "order book at the default depth"},
		{name: "order book at one level", levels: 1},
		{name: "order book at 25 levels", levels: 25},
		{name: "order book at 50 levels", levels: 50},
		{name: "order book at 200 levels", levels: 200},
		{name: "order book at a negative depth", levels: -1},
		{name: "order book at 10 levels", levels: 10},
		{name: "order book at 100 levels", levels: 100},
		{name: "order book at 500 levels", levels: 500},
		{name: "order book at 1000 levels", levels: 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testInstance(t)
			ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": eventTestTargetSymbol}, Levels: tc.levels}}
			subs, err := ex.generateEventPublicSubscriptions(t.Context())
			require.NoError(t, err, "generateEventPublicSubscriptions must not error")
			assert.Equal(t, []string{"orderbook.25." + eventTestTargetSymbol}, subs.QualifiedChannels(), "generateEventPublicSubscriptions should generate the orderbook.25 topic at any configured depth")
		})
	}
}

func TestEventPublicSubscribe(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	ex.Features.Subscriptions = subscription.List{
		{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": eventTestTargetSymbol}},
		{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": eventTestTargetSymbol}},
	}
	subs, err := ex.generateEventPublicSubscriptions(t.Context())
	require.NoError(t, err, "generateEventPublicSubscriptions must not error")
	conn := &topicFixtureConnection{match: websocket.NewMatch(), reply: commandReply(t), handler: ex.wsHandleEventPublicData}

	require.NoError(t, ex.eventPublicSubscribe(t.Context(), conn, subs), "eventPublicSubscribe must not error")
	require.Len(t, conn.sent, 1, "eventPublicSubscribe must send one request for the batch")
	assert.Equal(t, "subscribe", conn.sent[0].Operation, "eventPublicSubscribe should send a subscribe request")
	assert.Equal(t, subs.QualifiedChannels(), conn.sent[0].Arguments, "eventPublicSubscribe should request every topic")
	for _, s := range subs {
		stored := ex.Websocket.GetSubscription(s)
		require.NotNilf(t, stored, "eventPublicSubscribe must store subscription %s", s.QualifiedChannel)
		assert.Equalf(t, subscription.SubscribedState, stored.State(), "subscription %s should be subscribed", s.QualifiedChannel)
	}

	require.NoError(t, ex.eventPublicUnsubscribe(t.Context(), conn, subs), "eventPublicUnsubscribe must not error")
	require.Len(t, conn.sent, 2, "eventPublicUnsubscribe must send one request after the subscribe request")
	assert.Equal(t, "unsubscribe", conn.sent[1].Operation, "eventPublicUnsubscribe should send an unsubscribe request")
	for _, s := range subs {
		assert.Nilf(t, ex.Websocket.GetSubscription(s), "eventPublicUnsubscribe should remove subscription %s", s.QualifiedChannel)
	}

	t.Run("failed topics, sends and replies", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": eventTestTargetSymbol}},
			{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": eventTestTargetSymbol}},
			{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": "FAILUSDT-15MIN-DOWN"}},
		}
		subs, err := ex.generateEventPublicSubscriptions(t.Context())
		require.NoError(t, err, "generateEventPublicSubscriptions must not error")
		require.Len(t, subs, 3, "generateEventPublicSubscriptions must generate each configured subscription")
		// The cases below pick subscriptions by position, which generation does not promise
		slices.SortFunc(subs, func(a, b *subscription.Subscription) int {
			return strings.Compare(a.QualifiedChannel, b.QualifiedChannel)
		})
		conn := &topicFixtureConnection{match: websocket.NewMatch(), reply: commandReply(t), handler: ex.wsHandleEventPublicData}

		err = ex.eventPublicSubscribe(t.Context(), conn, subs)
		require.ErrorIs(t, err, errTopicsRejected, "eventPublicSubscribe must report the topics Bybit failed")
		assert.ErrorContains(t, err, "publicTrade.FAILUSDT-15MIN-DOWN", "eventPublicSubscribe should name the failed topic")
		require.Len(t, conn.sent, 1, "eventPublicSubscribe must send one request for the batch")
		assert.Equal(t, "subscribe", conn.sent[0].Operation, "eventPublicSubscribe should send a subscribe request")
		assert.Equal(t, subs.QualifiedChannels(), conn.sent[0].Arguments, "eventPublicSubscribe should request every topic")
		for _, s := range subs[:2] {
			stored := ex.Websocket.GetSubscription(s)
			require.NotNilf(t, stored, "eventPublicSubscribe must store subscription %s", s.QualifiedChannel)
			assert.Equalf(t, subscription.SubscribedState, stored.State(), "subscription %s should be subscribed", s.QualifiedChannel)
		}
		assert.Nil(t, ex.Websocket.GetSubscription(subs[2]), "eventPublicSubscribe should not store a failed subscription")

		err = ex.eventPublicUnsubscribe(t.Context(), conn, subs[:2])
		require.NoError(t, err, "eventPublicUnsubscribe must not error")
		require.Len(t, conn.sent, 2, "eventPublicUnsubscribe must send one request after the subscribe request")
		assert.Equal(t, "unsubscribe", conn.sent[1].Operation, "eventPublicUnsubscribe should send an unsubscribe request")
		for _, s := range subs[:2] {
			assert.Nilf(t, ex.Websocket.GetSubscription(s), "eventPublicUnsubscribe should remove subscription %s", s.QualifiedChannel)
		}

		conn.sendErr = errFixtureSend
		err = ex.eventPublicSubscribe(t.Context(), conn, subs[:1])
		assert.ErrorIs(t, err, errFixtureSend, "eventPublicSubscribe should return a send failure")

		conn.sendErr = nil
		conn.reply = func(*SubscriptionRequest) []byte {
			return []byte(`{"success":false,"conn_id":"dat42tru7geqm1secqg0-1k55h","data":{"failTopics":[],"successTopics":["orderbook.25.` + eventTestTargetSymbol + `"]},"type":"COMMAND_RESP"}`)
		}
		err = ex.eventPublicSubscribe(t.Context(), conn, subs[:1])
		assert.ErrorIs(t, err, errTopicsRejected, "eventPublicSubscribe should fail every topic of an unsuccessful reply")

		unrouted := &topicFixtureConnection{match: websocket.NewMatch(), reply: func(*SubscriptionRequest) []byte { return []byte(`{"success":`) }}
		assert.Error(t, ex.eventPublicSubscribe(t.Context(), unrouted, subs[:1]), "eventPublicSubscribe should return a malformed reply's error")
	})

	t.Run("one subscription", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": eventTestTargetSymbol}}}
		subs, err := ex.generateEventPublicSubscriptions(t.Context())
		require.NoError(t, err, "generateEventPublicSubscriptions must not error")
		require.Len(t, subs, 1, "generateEventPublicSubscriptions must generate the configured subscription")
		conn := &topicFixtureConnection{match: websocket.NewMatch(), reply: commandReply(t), handler: ex.wsHandleEventPublicData}

		require.NoError(t, ex.eventPublicSubscribe(t.Context(), conn, subs), "eventPublicSubscribe must not error")
		require.NotNil(t, ex.Websocket.GetSubscription(subs[0]), "eventPublicSubscribe must store the subscription")
		require.NoError(t, ex.eventPublicUnsubscribe(t.Context(), conn, subs), "eventPublicUnsubscribe must not error")
		require.Len(t, conn.sent, 2, "eventPublicUnsubscribe must send one request after the subscribe request")
		assert.Equal(t, "unsubscribe", conn.sent[1].Operation, "eventPublicUnsubscribe should send an unsubscribe request")
		assert.Equal(t, []string{"publicTrade." + eventTestTargetSymbol}, conn.sent[1].Arguments, "eventPublicUnsubscribe should name the subscription's topic")
		assert.Nil(t, ex.Websocket.GetSubscription(subs[0]), "eventPublicUnsubscribe should remove the subscription")
	})
}

func TestEventPublicUnsubscribe(t *testing.T) {
	t.Parallel()
	t.Run("stream", func(t *testing.T) {
		t.Parallel()
		symbol := eventTestSymbol(t)
		ex, conn, mock := auxiliaryStream(t, eventPublicPath, func(ex *Exchange, streamURL string) *websocket.ConnectionSetup {
			return ex.EventPublicConnectionSetup(ex.Config, streamURL)
		}, commandReply(t), subscription.List{
			{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": symbol}},
			{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": symbol}},
		})
		stored := ex.Websocket.GetSubscriptions()
		i := slices.IndexFunc(stored, func(s *subscription.Subscription) bool { return s.Channel == ChannelEventPublicTrade })
		require.NotEqual(t, -1, i, "Connect must subscribe to the trade topic")
		trades := stored[i]
		require.NoError(t, ex.eventPublicUnsubscribe(t.Context(), conn, subscription.List{trades}), "eventPublicUnsubscribe must not error")
		assert.Equal(t, []string{"orderbook.25." + symbol}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "eventPublicUnsubscribe should remove only the subscription it unsubscribes")
		assert.Equal(t, subscription.UnsubscribedState, trades.State(), "eventPublicUnsubscribe should mark the subscription unsubscribed")
		if !mockTests {
			return
		}
		requests := mock.received()
		require.Len(t, requests, 2, "the stream must receive a subscribe and an unsubscribe request")
		assert.Equal(t, unsubscribeOperation, requests[1].Operation, "eventPublicUnsubscribe should send an unsubscribe request")
		assert.Equal(t, []string{"publicTrade." + symbol}, requests[1].Arguments, "eventPublicUnsubscribe should name only the topic it unsubscribes")
	})

	t.Run("failed topic", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		failing := topicSubscription(&subscription.Subscription{Channel: ChannelEventPublicTrade}, "publicTrade.FAILUSDT-15MIN-DOWN")
		trades := topicSubscription(&subscription.Subscription{Channel: ChannelEventPublicTrade}, "publicTrade."+eventTestTargetSymbol)
		conn := &topicFixtureConnection{match: websocket.NewMatch(), reply: commandReply(t), handler: ex.wsHandleEventPublicData}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, failing, trades), "AddSuccessfulSubscriptions must not error")
		err := ex.eventPublicUnsubscribe(t.Context(), conn, subscription.List{failing, trades})
		require.ErrorIs(t, err, errTopicsRejected, "eventPublicUnsubscribe must report the topic Bybit failed")
		assert.ErrorContains(t, err, "unsubscribe publicTrade.FAILUSDT-15MIN-DOWN", "eventPublicUnsubscribe should name the failed topic")
		require.Len(t, conn.sent, 1, "eventPublicUnsubscribe must send one request for the batch")
		assert.Equal(t, []string{"publicTrade." + eventTestTargetSymbol, "publicTrade.FAILUSDT-15MIN-DOWN"}, conn.sent[0].Arguments, "eventPublicUnsubscribe should name every topic")
		assert.Same(t, failing, ex.Websocket.GetSubscription(failing), "eventPublicUnsubscribe should keep a subscription whose topic Bybit failed")
		assert.Nil(t, ex.Websocket.GetSubscription(trades), "eventPublicUnsubscribe should remove a subscription Bybit unsubscribed")
	})

	t.Run("list with spare capacity", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		trades := topicSubscription(&subscription.Subscription{Channel: ChannelEventPublicTrade}, "publicTrade."+eventTestTargetSymbol)
		book := topicSubscription(&subscription.Subscription{Channel: ChannelEventOrderbook}, "orderbook.25."+eventTestTargetSymbol)
		conn := &topicFixtureConnection{match: websocket.NewMatch(), reply: commandReply(t), handler: ex.wsHandleEventPublicData}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, trades, book), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, ex.eventPublicUnsubscribe(t.Context(), conn, subscription.List{trades, book}[:1]), "eventPublicUnsubscribe must not error")
		require.Len(t, conn.sent, 1, "eventPublicUnsubscribe must send one request")
		assert.Equal(t, []string{"publicTrade." + eventTestTargetSymbol}, conn.sent[0].Arguments, "eventPublicUnsubscribe should name only the topics in its list")
		assert.Nil(t, ex.Websocket.GetSubscription(trades), "eventPublicUnsubscribe should remove the subscription in its list")
		assert.Same(t, book, ex.Websocket.GetSubscription(book), "eventPublicUnsubscribe should keep a subscription past the end of its list")
	})

	for _, tc := range []struct {
		name      string
		conn      func(*testing.T, *Exchange) websocket.Connection
		cancelled bool
		err       []error
	}{
		{
			name: "failed send",
			conn: func(*testing.T, *Exchange) websocket.Connection {
				return &topicFixtureConnection{match: websocket.NewMatch(), sendErr: errFixtureSend}
			},
			err: []error{errFixtureSend},
		},
		{
			name: "cancelled context",
			conn: func(*testing.T, *Exchange) websocket.Connection {
				return &contextConnection{FixtureConnection: &FixtureConnection{}}
			},
			cancelled: true,
			err:       []error{context.Canceled},
		},
		{
			name: "unsuccessful reply",
			conn: func(_ *testing.T, ex *Exchange) websocket.Connection {
				reply := []byte(`{"success":false,"conn_id":"dat42tru7geqm1secqg0-1k55h","data":{"failTopics":[],"successTopics":["publicTrade.` + eventTestTargetSymbol + `"]},"type":"COMMAND_RESP"}`)
				return &topicFixtureConnection{match: websocket.NewMatch(), reply: func(*SubscriptionRequest) []byte { return reply }, handler: ex.wsHandleEventPublicData}
			},
			err: []error{errTopicsRejected},
		},
		{
			name: "malformed reply",
			conn: func(*testing.T, *Exchange) websocket.Connection {
				return &topicFixtureConnection{match: websocket.NewMatch(), reply: func(*SubscriptionRequest) []byte { return []byte(`{"success":`) }}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testInstance(t)
			trades := topicSubscription(&subscription.Subscription{Channel: ChannelEventPublicTrade}, "publicTrade."+eventTestTargetSymbol)
			conn := tc.conn(t, ex)
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, trades), "AddSuccessfulSubscriptions must not error")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			err := ex.eventPublicUnsubscribe(ctx, conn, subscription.List{trades})
			require.ErrorContains(t, err, "unsubscribe publicTrade."+eventTestTargetSymbol, "eventPublicUnsubscribe must name the topic it could not unsubscribe")
			for _, want := range tc.err {
				require.ErrorIs(t, err, want, "eventPublicUnsubscribe must return the expected error")
			}
			assert.Same(t, trades, ex.Websocket.GetSubscription(trades), "eventPublicUnsubscribe should keep a subscription it could not unsubscribe")
			assert.Equal(t, subscription.SubscribedState, trades.State(), "eventPublicUnsubscribe should leave the subscription subscribed")
		})
	}
}

func TestWebsocketHandleEventPublicData(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	conn := &topicFixtureConnection{match: websocket.NewMatch()}
	handle := func(ctx context.Context, b []byte) error { return ex.wsHandleEventPublicData(ctx, conn, b) }

	if !mockTests {
		symbol := eventTestSymbol(t)
		topics := []string{"orderbook.25." + symbol, "publicTrade." + symbol}
		replies, err := conn.match.Set(commandSignature(topics), 1)
		require.NoError(t, err, "match.Set must not error")
		for _, frame := range liveWindowFrames(t, mainnetStreamOrigin+eventPublicPath, topics, 5*time.Second) {
			require.NoErrorf(t, handle(t.Context(), frame), "wsHandleEventPublicData must handle %s", frame)
		}
		require.Len(t, replies, 1, "wsHandleEventPublicData must route the subscription reply")
		var reply CommandResponse
		require.NoError(t, json.Unmarshal(<-replies, &reply), "Unmarshal must not error")
		assert.ElementsMatch(t, topics, reply.Data.SuccessTopics, "the event stream should accept every topic")
		got := relayedFrames(ex)
		require.NotEmpty(t, got, "wsHandleEventPublicData must relay the orderbook snapshot")
		for _, frame := range got {
			switch f := frame.(type) {
			case *WebsocketEventOrderbookUpdate:
				assert.Equal(t, symbol, f.Data.Symbol, "orderbook frames should be for the subscribed symbol")
			case *WebsocketEventPublicTradeUpdate:
				assert.NotEmpty(t, f.Data, "trade frames should hold trades")
			default:
				assert.Failf(t, "unexpected relayed frame", "the event stream should not relay %T", frame)
			}
		}
		return
	}

	testexch.FixtureToDataHandler(t, "testdata/wsEventPublic.jsonl", handle)
	assert.Equal(t, eventPublicFixtureFrames(), relayedFrames(ex), "wsHandleEventPublicData should relay every frame")

	assert.NoError(t, handle(t.Context(), []byte(`{"args":["1791534288825"],"op":"pong"}`)), "wsHandleEventPublicData should ignore a pong")
	assert.ErrorIs(t, handle(t.Context(), []byte(`{"success":true,"conn_id":"x","data":{"failTopics":[],"successTopics":["publicTrade.X"]},"type":"COMMAND_RESP"}`)), websocket.ErrSignatureNotMatched, "wsHandleEventPublicData should reject a reply no request awaits")
	assert.ErrorIs(t, handle(t.Context(), []byte(`{"topic":"tickers.ETHUSDT-6NOV26-2200-BELOW"}`)), errUnhandledStreamData, "wsHandleEventPublicData should reject an unknown topic")
	assert.Error(t, handle(t.Context(), []byte(`{"topic":`)), "wsHandleEventPublicData should reject malformed JSON")
}

// eventPublicFixtureFrames returns the frames testdata/wsEventPublic.jsonl decodes to
func eventPublicFixtureFrames() []any {
	return []any{
		&WebsocketEventOrderbookUpdate{
			Topic:     "orderbook.25.ETHUSDT-6NOV26-2200-BELOW",
			Type:      "snapshot",
			Timestamp: types.Time(time.UnixMilli(1791534287389)),
			Data: EventOrderbookData{
				Symbol: "ETHUSDT-6NOV26-2200-BELOW",
				Entries: []EventOrderbookEntry{
					{PayoutRatio: 3.5211, OrderValue: 500},
					{PayoutRatio: 3.3021, OrderValue: 1000},
				},
				UpdateID: 11240,
				Sequence: 101130842,
			},
			CreationTimestamp: types.Time(time.UnixMilli(1791534284744)),
		},
		&WebsocketEventOrderbookUpdate{
			Topic:     "orderbook.25.ETHUSDT-6NOV26-2200-BELOW",
			Type:      "delta",
			Timestamp: types.Time(time.UnixMilli(1791534292049)),
			Data: EventOrderbookData{
				Symbol: "ETHUSDT-6NOV26-2200-BELOW",
				Entries: []EventOrderbookEntry{
					{PayoutRatio: 3.3021},
				},
				UpdateID: 11241,
				Sequence: 101131105,
			},
			CreationTimestamp: types.Time(time.UnixMilli(1791534292029)),
		},
		&WebsocketEventPublicTradeUpdate{
			Topic:     "publicTrade.ETHUSDT-6NOV26-2200-BELOW",
			Type:      "snapshot",
			Timestamp: types.Time(time.UnixMilli(1791008160380)),
			Data: []EventWebsocketTrade{
				{
					OrderFillTimestamp: types.Time(time.UnixMilli(1791008160374)),
					Symbol:             "ETHUSDT-6NOV26-2200-BELOW",
					PayoutRatio:        3.4907,
					Amount:             500,
					TradeID:            "ea89cadf-6471-5fd4-8248-20b470d8478b",
					Sequence:           101174421,
				},
			},
		},
		&WebsocketEventOrderbookUpdate{
			Topic:     "orderbook.25.ETHUSDT-30OCT26-2100-ABOVE",
			Type:      "snapshot",
			Timestamp: types.Time(time.UnixMilli(1793347198806)),
			Data: EventOrderbookData{
				Symbol:   "ETHUSDT-30OCT26-2100-ABOVE",
				Entries:  []EventOrderbookEntry{},
				UpdateID: 1,
				Sequence: -1,
			},
			CreationTimestamp: types.Time(time.UnixMilli(1793326244226)),
		},
	}
}

func TestWebsocketHandleEventPrivateData(t *testing.T) {
	t.Parallel()
	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		reply := livePrivateSubscribe(t, []string{ChannelEventPosition, ChannelEventExecution, ChannelEventOrder})
		assert.Truef(t, reply.Success, "the private stream should accept the event topics: %s", reply.ReturnMessage)
		return
	}
	ex := testInstance(t)
	testexch.FixtureToDataHandler(t, "testdata/wsEventPrivate.jsonl", ex.wsHandleEventPrivateData)
	exp := []any{
		&WebsocketEventPositionUpdate{
			ID:           "592324d2bce751-ad38-48eb-8f42-4671d1fb4d4e",
			Topic:        "position.event",
			CreationTime: types.Time(time.UnixMilli(1791619200020)),
			Data: []EventPosition{
				{
					Symbol:                  "ETHUSDT-10OCT26-2580-2640-OUT",
					BaseCoin:                currency.ETH,
					SettleCoin:              currency.USDT,
					Side:                    "Sell",
					EventContractType:       "Range",
					EventContractDirection:  "RANGE_OUT",
					AveragePayoutRatio:      1.18,
					PositionValue:           200,
					EventContractSettleTime: types.Time(time.Unix(1791619200, 0)),
					CumulativeClosedPNL:     -36,
					CreatedTime:             types.Time(time.UnixMilli(1791008195002)),
					UpdatedTime:             types.Time(time.UnixMilli(1791619200015)),
					Sequence:                101180113,
				},
			},
		},
		&WebsocketEventExecutionUpdate{
			ID:           "1509583_BTCUSDT-15MIN-DOWN_1311",
			Topic:        "execution",
			CreationTime: types.Time(time.UnixMilli(1791008150640)),
			Data: []EventExecutionUpdate{
				{
					Category:                    "event",
					TransactionID:               "0176bba4-66fa-542b-af33-cea000a83dc0",
					ExecutionID:                 "8b9c0d1e-2f3a-5b4c-8d6e-7f8091a2b3c4",
					OrderID:                     "0f2b7c55-6e1d-4b8a-9d3f-2a4c6e8b0d12",
					OrderLinkID:                 "event-gct-003",
					Symbol:                      "BTCUSDT-15MIN-DOWN",
					SymbolID:                    500017,
					BaseCoin:                    currency.BTC,
					QuoteCoin:                   currency.USDT,
					SettleCoin:                  currency.USDT,
					Side:                        "Sell",
					FeeCoin:                     currency.USDT,
					ExecutionType:               "Trade",
					ExecutionPrice:              1.95,
					ExecutionValue:              50,
					ExecutionFee:                2.25,
					ExecutionFeeRate:            0.045,
					OrderPrice:                  1.95,
					EventContractType:           1,
					EventContractDirection:      2,
					EventContractDurationWindow: types.DurationSeconds(900 * time.Second),
					EventContractOrderValue:     50,
					EventContractIndexPrice:     121480.2,
					EventContractPayout:         97.5,
					EntryPrice:                  1.95,
					SettlePrice:                 121512.4,
					GrossPayoutRatio:            1.95,
					SessionRealisedPNL:          45.25,
					TransactionTime:             types.Time(time.UnixMilli(1791008150631)),
					SettleTime:                  types.Time(time.Unix(1791009000, 0)),
					CrossSequence:               1311,
					TimeInForce:                 "GoodTillCancel",
					ExtraFees:                   []EventExtraFee{},
				},
			},
		},
		&WebsocketEventExecutionUpdate{
			ID:           "1509583_ETHUSDT-6NOV26-2200-BELOW_101174421",
			Topic:        "execution.event",
			CreationTime: types.Time(time.UnixMilli(1791008160380)),
			Data: []EventExecutionUpdate{
				{
					Category:                 "event",
					TransactionID:            "5b1e9d3a-2c4f-5a6b-8d7e-1f0a2b3c4d5e",
					ExecutionID:              "ea89cadf-6471-5fd4-8248-20b470d8478b",
					OrderID:                  "746a6c87-a6dd-4008-8889-37e694046681",
					OrderLinkID:              "event-gct-001",
					Symbol:                   "ETHUSDT-6NOV26-2200-BELOW",
					SymbolID:                 5001801,
					BaseCoin:                 currency.ETH,
					QuoteCoin:                currency.USDT,
					SettleCoin:               currency.USDT,
					Side:                     "Sell",
					FeeCoin:                  currency.USDT,
					ExecutionType:            "Trade",
					ExecutionPrice:           3.4907,
					ExecutionValue:           500,
					ExecutionFee:             22.5,
					ExecutionFeeRate:         0.045,
					OrderPrice:               3.4907,
					EventContractType:        2,
					EventContractDirection:   4,
					EventContractTargetPrice: 2200,
					EventContractOrderValue:  500,
					EventContractIndexPrice:  2391.27,
					EventContractPayout:      1745.35,
					EntryPrice:               3.4907,
					GrossPayoutRatio:         3.4907,
					TransactionTime:          types.Time(time.UnixMilli(1791008160374)),
					SettleTime:               types.Time(time.Unix(1793952000, 0)),
					CrossSequence:            101174421,
					TimeInForce:              "GoodTillCancel",
					ExtraFees: []EventExtraFee{
						{
							FeeCoin:    currency.USDT,
							FeeType:    "GST",
							SubFeeType: "IND_GST",
							FeeRate:    0.0000675,
							Fee:        0.003375,
						},
					},
				},
				{
					Category:                "event",
					TransactionID:           "3c4d5e6f-7a8b-5c9d-8e0f-1a2b3c4d5e6f",
					ExecutionID:             "3f6a1c2e-9d8b-5e7f-a1b2-c3d4e5f60718",
					OrderID:                 "9c1d6f10-3b9a-4d7e-a0c2-5e8f7b2d4a61",
					OrderLinkID:             "event-gct-002",
					Symbol:                  "ETHUSDT-10OCT26-2580-2640-OUT",
					SymbolID:                5001709,
					BaseCoin:                currency.ETH,
					QuoteCoin:               currency.USDT,
					SettleCoin:              currency.USDT,
					Side:                    "Sell",
					FeeCoin:                 currency.USDT,
					ExecutionType:           "Trade",
					ExecutionPrice:          1.18,
					ExecutionValue:          200,
					ExecutionFee:            9,
					ExecutionFeeRate:        0.045,
					OrderPrice:              1.18,
					EventContractType:       3,
					EventContractDirection:  6,
					EventContractLowerBound: 2580,
					EventContractUpperBound: 2640,
					EventContractOrderValue: 1000,
					EventContractIndexPrice: 2391.27,
					EventContractPayout:     236,
					EntryPrice:              1.18,
					GrossPayoutRatio:        1.18,
					TransactionTime:         types.Time(time.UnixMilli(1791008195002)),
					SettleTime:              types.Time(time.Unix(1791619200, 0)),
					CrossSequence:           101174788,
					TimeInForce:             "GoodTillCancel",
					ExtraFees:               []EventExtraFee{},
				},
			},
		},
		&WebsocketEventOrderUpdate{
			ID:           "1509583_BTCUSDT-15MIN-DOWN_1311",
			Topic:        "order",
			CreationTime: types.Time(time.UnixMilli(1791008150640)),
			Data: []EventOrderUpdate{
				{
					Category:                    "event",
					OrderID:                     "0f2b7c55-6e1d-4b8a-9d3f-2a4c6e8b0d12",
					OrderLinkID:                 "event-gct-003",
					Symbol:                      "BTCUSDT-15MIN-DOWN",
					SymbolID:                    500017,
					Side:                        "Sell",
					BaseCoin:                    currency.BTC,
					QuoteCoin:                   currency.USDT,
					SettleCoin:                  currency.USDT,
					OrderStatus:                 "PartiallyFilled",
					EventContractType:           "UpDown",
					EventContractDirection:      "DOWN",
					EventContractDurationWindow: types.DurationSeconds(900 * time.Second),
					EventContractOrderValue:     5000,
					EventContractIndexPrice:     121480.2,
					EventContractSettleTime:     types.Time(time.Unix(1791009000, 0)),
					PayoutRatio:                 1.95,
					OrderAveragePayoutRatio:     1.95,
					CumulativeExecutedValue:     50,
					CumulativeExecutedFee:       2.25,
					LeavesValue:                 4950,
					CumulativePayout:            97.5,
					CreateType:                  1,
					CancelType:                  "UNKNOWN",
					RejectReason:                "EC_NoError",
					ExtraFees:                   []EventExtraFee{},
					TransactionTime:             types.Time(time.UnixMilli(1791008150631)),
					CreatedTime:                 types.Time(time.UnixMilli(1791008100118)),
					UpdatedTime:                 types.Time(time.UnixMilli(1791008150631)),
				},
			},
		},
		&WebsocketEventOrderUpdate{
			ID:           "1509583_ETHUSDT-10OCT26-2580-2640-OUT_101174788",
			Topic:        "order.event",
			CreationTime: types.Time(time.UnixMilli(1791008195010)),
			Data: []EventOrderUpdate{
				{
					Category:                "event",
					OrderID:                 "9c1d6f10-3b9a-4d7e-a0c2-5e8f7b2d4a61",
					OrderLinkID:             "event-gct-002",
					Symbol:                  "ETHUSDT-10OCT26-2580-2640-OUT",
					SymbolID:                5001709,
					Side:                    "Sell",
					BaseCoin:                currency.ETH,
					QuoteCoin:               currency.USDT,
					SettleCoin:              currency.USDT,
					OrderStatus:             "PartiallyFilled",
					EventContractType:       "Range",
					EventContractDirection:  "RANGE_OUT",
					EventContractLowerBound: 2580,
					EventContractUpperBound: 2640,
					EventContractOrderValue: 1000,
					EventContractIndexPrice: 2391.27,
					EventContractSettleTime: types.Time(time.Unix(1791619200, 0)),
					PayoutRatio:             1.18,
					OrderAveragePayoutRatio: 1.18,
					CumulativeExecutedValue: 200,
					CumulativeExecutedFee:   9,
					LeavesValue:             800,
					CumulativePayout:        236,
					CreateType:              1,
					CancelType:              "UNKNOWN",
					RejectReason:            "EC_NoError",
					ExtraFees: []EventExtraFee{
						{
							FeeCoin:    currency.USDT,
							FeeType:    "GST",
							SubFeeType: "IND_GST",
							FeeRate:    0.0000675,
							Fee:        0.0135,
						},
					},
					TransactionTime: types.Time(time.UnixMilli(1791008195002)),
					CreatedTime:     types.Time(time.UnixMilli(1791008190511)),
					UpdatedTime:     types.Time(time.UnixMilli(1791008195002)),
				},
				{
					Category:                 "event",
					OrderID:                  "746a6c87-a6dd-4008-8889-37e694046681",
					OrderLinkID:              "event-gct-001",
					Symbol:                   "ETHUSDT-6NOV26-2200-BELOW",
					SymbolID:                 5001801,
					Side:                     "Sell",
					BaseCoin:                 currency.ETH,
					QuoteCoin:                currency.USDT,
					SettleCoin:               currency.USDT,
					OrderStatus:              "Filled",
					EventContractType:        "Target",
					EventContractDirection:   "BELOW",
					EventContractTargetPrice: 2200,
					EventContractOrderValue:  500,
					EventContractIndexPrice:  2391.27,
					EventContractSettleTime:  types.Time(time.Unix(1793952000, 0)),
					PayoutRatio:              3.4907,
					OrderAveragePayoutRatio:  3.4907,
					CumulativeExecutedValue:  500,
					CumulativeExecutedFee:    22.5,
					CumulativePayout:         1745.35,
					CreateType:               1,
					CancelType:               "UNKNOWN",
					RejectReason:             "EC_NoError",
					ExtraFees:                []EventExtraFee{},
					TransactionTime:          types.Time(time.UnixMilli(1791008160374)),
					CreatedTime:              types.Time(time.UnixMilli(1791008100917)),
					UpdatedTime:              types.Time(time.UnixMilli(1791008160374)),
				},
			},
		},
	}
	assert.Equal(t, exp, relayedFrames(ex), "wsHandleEventPrivateData should relay every frame")

	assert.ErrorIs(t, ex.wsHandleEventPrivateData(t.Context(), []byte(`{"topic":"wallet"}`)), errUnhandledStreamData, "wsHandleEventPrivateData should reject an unknown topic")
	assert.Error(t, ex.wsHandleEventPrivateData(t.Context(), []byte(`{"op":"pong"}`)), "wsHandleEventPrivateData should reject a frame without a topic")
	assert.Error(t, ex.wsHandleEventPrivateData(t.Context(), []byte(`{"topic":"order.event","data":{}}`)), "wsHandleEventPrivateData should reject a malformed frame")
}

func TestIsEventContractFrame(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		frame string
		exp   bool
	}{
		{name: "event contract execution", frame: `{"topic":"execution","data":[{"category":"event","symbol":"BTCUSDT-15MIN-DOWN"}]}`, exp: true},
		{name: "linear order", frame: `{"topic":"order","data":[{"category":"linear","symbol":"BTCUSDT"}]}`},
		{name: "order with empty data", frame: `{"topic":"order","data":[]}`},
		{name: "truncated frame", frame: `{"topic":"order"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isEventContractFrame([]byte(tc.frame)), "isEventContractFrame should return %t for %s", tc.exp, tc.frame)
		})
	}
}
