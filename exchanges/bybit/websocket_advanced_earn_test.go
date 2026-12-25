package bybit

import (
	"bufio"
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/types"
)

const advancedEarnOffersFixture = "testdata/wsAdvancedEarnOffers.jsonl"

var advancedEarnChannels = []string{
	AdvancedEarnDualAssetsOffersChannel, AdvancedEarnSmartLeverageOffersChannel, AdvancedEarnDiscountBuyOffersChannel, AdvancedEarnDoubleWinOffersChannel,
}

func TestAdvancedEarnConnectionSetup(t *testing.T) {
	t.Parallel()
	streamURL := "wss://stream-testnet.bybit.com" + advancedEarnPath
	for _, tc := range []struct {
		name         string
		checkTimeout time.Duration
		maxLimit     time.Duration
	}{
		{name: "default limits", checkTimeout: 30 * time.Millisecond, maxLimit: 7 * time.Second},
		{name: "other limits", checkTimeout: 45 * time.Millisecond, maxLimit: 9 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &config.Exchange{WebsocketResponseCheckTimeout: tc.checkTimeout, WebsocketResponseMaxLimit: tc.maxLimit}
			setup := e.AdvancedEarnConnectionSetup(cfg, streamURL)
			require.NotNil(t, setup, "AdvancedEarnConnectionSetup must return a setup")
			assert.Equal(t, streamURL, setup.URL, "AdvancedEarnConnectionSetup should set the URL given")
			assert.Equal(t, tc.checkTimeout, setup.ResponseCheckTimeout, "AdvancedEarnConnectionSetup should use the configured response check timeout")
			assert.Equal(t, tc.maxLimit, setup.ResponseMaxLimit, "AdvancedEarnConnectionSetup should use the configured response limit")
			assert.Equal(t, &config.Exchange{WebsocketResponseCheckTimeout: tc.checkTimeout, WebsocketResponseMaxLimit: tc.maxLimit}, cfg, "AdvancedEarnConnectionSetup should leave the configuration as it was")
			assert.Equal(t, AdvancedEarnOffersConnection, setup.MessageFilter, "AdvancedEarnConnectionSetup should set its message filter")
			assert.NotNil(t, setup.Connector, "AdvancedEarnConnectionSetup should set a connector")
			assert.NotNil(t, setup.GenerateSubscriptions, "AdvancedEarnConnectionSetup should set a subscription generator")
			assert.NotNil(t, setup.Subscriber, "AdvancedEarnConnectionSetup should set a subscriber")
			assert.NotNil(t, setup.Unsubscriber, "AdvancedEarnConnectionSetup should set an unsubscriber")
			assert.NotNil(t, setup.Handler, "AdvancedEarnConnectionSetup should set a handler")
		})
	}

	var dials atomic.Int32
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dials.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	server.Start()
	ex := newAdvancedEarnStreamInstance(t, "ws"+strings.TrimPrefix(server.URL, "http"))
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	assert.Zero(t, dials.Load(), "Connect should not dial the Advanced Earn stream when no Advanced Earn channel is configured")
}

func TestGenerateAdvancedEarnSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newAdvancedEarnTestExchange(t)
	subs, err := ex.generateAdvancedEarnSubscriptions(t.Context())
	require.NoError(t, err, "generateAdvancedEarnSubscriptions must not error")
	assert.Empty(t, subs, "generateAdvancedEarnSubscriptions should generate nothing by default")

	ex.Features.Subscriptions = subscription.List{
		{Enabled: true, Channel: AdvancedEarnDualAssetsOffersChannel},
		{Enabled: false, Channel: AdvancedEarnSmartLeverageOffersChannel},
		{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot},
		{Enabled: true, Channel: AdvancedEarnDoubleWinOffersChannel},
	}
	subs, err = ex.generateAdvancedEarnSubscriptions(t.Context())
	require.NoError(t, err, "generateAdvancedEarnSubscriptions must not error")
	exp := subscription.List{
		{Enabled: true, Channel: AdvancedEarnDualAssetsOffersChannel, QualifiedChannel: "earn.dualassets.offers"},
		{Enabled: true, Channel: AdvancedEarnDoubleWinOffersChannel, QualifiedChannel: "earn.doublewin.offers"},
	}
	assert.Equal(t, exp, subs, "generateAdvancedEarnSubscriptions should generate the enabled Advanced Earn channels")
	require.Len(t, subs, 2, "generateAdvancedEarnSubscriptions must generate two subscriptions")
	assert.NotSame(t, ex.Features.Subscriptions[0], subs[0], "generateAdvancedEarnSubscriptions should clone the configured subscriptions")
	for _, s := range ex.Features.Subscriptions {
		assert.Emptyf(t, s.QualifiedChannel, "generateAdvancedEarnSubscriptions should leave the configured %s subscription as it is", s.Channel)
	}

	every := subscription.List{
		{Enabled: true, Channel: AdvancedEarnDualAssetsOffersChannel, QualifiedChannel: "earn.dualassets.offers"},
		{Enabled: true, Channel: AdvancedEarnSmartLeverageOffersChannel, QualifiedChannel: "earn.smartleverage.offers"},
		{Enabled: true, Channel: AdvancedEarnDiscountBuyOffersChannel, QualifiedChannel: "earn.discountbuy.offers"},
		{Enabled: true, Channel: AdvancedEarnDoubleWinOffersChannel, QualifiedChannel: "earn.doublewin.offers"},
	}
	cases := map[string]subscription.List{"every channel": every}
	for _, s := range every {
		cases[s.Channel+" alone"] = subscription.List{s}
	}
	for name, exp := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newAdvancedEarnTestExchange(t)
			ex.Features.Subscriptions = make(subscription.List, len(exp))
			for i, s := range exp {
				ex.Features.Subscriptions[i] = &subscription.Subscription{Enabled: true, Channel: s.Channel}
			}
			subs, err := ex.generateAdvancedEarnSubscriptions(t.Context())
			require.NoError(t, err, "generateAdvancedEarnSubscriptions must not error")
			assert.Equal(t, exp, subs, "generateAdvancedEarnSubscriptions should qualify each channel by its topic")
		})
	}
}

func TestIsAdvancedEarnChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		channel string
		exp     bool
	}{
		{channel: "earn.dualassets.offers", exp: true},
		{channel: "earn.smartleverage.offers", exp: true},
		{channel: "earn.discountbuy.offers", exp: true},
		{channel: "earn.doublewin.offers", exp: true},
		{channel: "earn.sharkfin.offers"},
		{channel: subscription.TickerChannel},
		{channel: ""},
	} {
		t.Run(cmp.Or(tc.channel, "empty channel"), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isAdvancedEarnChannel(tc.channel), "isAdvancedEarnChannel should report whether the fp stream serves %q", tc.channel)
		})
	}
}

func TestWebsocketHandleAdvancedEarnData(t *testing.T) {
	t.Parallel()
	ex := newAdvancedEarnTestExchange(t)
	testexch.FixtureToDataHandler(t, advancedEarnOffersFixture, func(ctx context.Context, b []byte) error {
		return ex.wsHandleAdvancedEarnData(ctx, nil, b)
	})
	require.Len(t, ex.Websocket.DataHandler.C, 4, "wsHandleAdvancedEarnData must relay each topic's offers")
	relayed := make([]any, 0, 4)
	for range 4 {
		relayed = append(relayed, (<-ex.Websocket.DataHandler.C).Data)
	}
	assert.Equal(t, advancedEarnOffersExp(), relayed, "wsHandleAdvancedEarnData should relay every decoded field")

	conn := &advancedEarnMatchConnection{match: websocket.NewMatch()}
	replies, err := conn.match.Set("2f9d3c1e", 1)
	require.NoError(t, err, "match.Set must not error")
	reply := []byte(`{"req_id":"2f9d3c1e","success":true,"ret_msg":"","op":"subscribe","conn_id":"d7k2mock"}`)
	require.NoError(t, ex.wsHandleAdvancedEarnData(t.Context(), conn, reply), "wsHandleAdvancedEarnData must route a subscription reply")
	require.Len(t, replies, 1, "wsHandleAdvancedEarnData must deliver the reply to its request")
	assert.Equal(t, reply, <-replies, "wsHandleAdvancedEarnData should deliver the reply to its request")

	for _, tc := range []struct {
		name  string
		frame string
		err   error
	}{
		{name: "pong", frame: `{"op":"pong","args":["1791534543114"],"conn_id":"d7k2mock"}`},
		{name: "unrequested reply", frame: `{"req_id":"9a8b7c6d","success":true,"ret_msg":"","op":"unsubscribe","conn_id":"d7k2mock"}`, err: websocket.ErrSignatureNotMatched},
		{name: "unknown operation", frame: `{"op":"auth","success":true}`, err: errUnhandledAdvancedEarnMessage},
		{name: "unknown topic", frame: `{"topic":"earn.sharkfin.offers","data":[]}`, err: errUnhandledAdvancedEarnMessage},
		{name: "null", frame: `null`, err: errUnhandledAdvancedEarnMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ex.wsHandleAdvancedEarnData(t.Context(), &advancedEarnMatchConnection{match: websocket.NewMatch()}, []byte(tc.frame))
			assert.ErrorIs(t, err, tc.err, "wsHandleAdvancedEarnData should handle the frame")
		})
	}
	assert.Error(t, ex.wsHandleAdvancedEarnData(t.Context(), nil, []byte(`not json`)), "wsHandleAdvancedEarnData should error on a frame that is not JSON")
	testCtx := t.Context()
	for _, channel := range advancedEarnChannels {
		t.Run("undecodable "+channel, func(t *testing.T) {
			t.Parallel()
			frame := []byte(`{"topic":"` + channel + `","data":{}}`)
			assert.Errorf(t, ex.wsHandleAdvancedEarnData(testCtx, nil, frame), "wsHandleAdvancedEarnData should error on %s offers that do not decode", channel)
		})
	}
	t.Run("full data handler", func(t *testing.T) {
		t.Parallel()
		ex := newAdvancedEarnTestExchange(t)
		requireRelayErrors(t, ex, advancedEarnOffersFixture, func(ctx context.Context, b []byte) error {
			return ex.wsHandleAdvancedEarnData(ctx, nil, b)
		})
	})
}

var cancelledContextCases = []struct {
	name    string
	enabled bool
}{
	{name: "cancelled context"},
	{name: "cancelled context with an enabled subscription", enabled: true},
}

func TestAdvancedEarnSubscribe(t *testing.T) {
	t.Parallel()
	t.Run("stream", func(t *testing.T) {
		t.Parallel()
		ex, conn := advancedEarnStream(t, AdvancedEarnDualAssetsOffersChannel)
		doubleWin := &subscription.Subscription{Enabled: true, Channel: AdvancedEarnDoubleWinOffersChannel}
		err := ex.AdvancedEarnSubscribe(t.Context(), conn, subscription.List{
			{Enabled: true, Channel: "earn.sharkfin.offers"},
			doubleWin,
		})
		require.ErrorIs(t, err, errAdvancedEarnSubscriptionRejected, "AdvancedEarnSubscribe must report a rejected topic")
		assert.ErrorContains(t, err, "subscribe earn.sharkfin.offers", "AdvancedEarnSubscribe should name the rejected topic")
		assert.ElementsMatch(t, []string{AdvancedEarnDualAssetsOffersChannel, AdvancedEarnDoubleWinOffersChannel}, advancedEarnSubscriptionChannels(ex.Websocket.GetSubscriptions()), "AdvancedEarnSubscribe should still subscribe to the topics after a rejected one")
		assert.Equal(t, subscription.SubscribedState, doubleWin.State(), "AdvancedEarnSubscribe should mark an accepted topic subscribed")
		timeout := time.After(time.Minute)
		for {
			select {
			case payload := <-ex.Websocket.DataHandler.C:
				switch data := payload.Data.(type) {
				case []DoubleWinOffer:
					assert.NotEmpty(t, data, "the stream should relay the offers of a topic AdvancedEarnSubscribe subscribed to")
					return
				case error:
					require.NoError(t, data, "the stream must not relay errors")
				}
			case <-timeout:
				require.FailNow(t, "the stream must relay the offers of a topic AdvancedEarnSubscribe subscribed to within a minute")
			}
		}
	})

	t.Run("rejected topic", func(t *testing.T) {
		t.Parallel()
		ex := newAdvancedEarnTestExchange(t)
		conn := &FixtureConnection{reply: advancedEarnReply}
		sharkFin := &subscription.Subscription{Channel: "earn.sharkfin.offers"}
		dualAssets := &subscription.Subscription{Channel: AdvancedEarnDualAssetsOffersChannel}
		err := ex.AdvancedEarnSubscribe(t.Context(), conn, subscription.List{sharkFin, dualAssets})
		require.ErrorIs(t, err, errAdvancedEarnSubscriptionRejected, "AdvancedEarnSubscribe must report a rejected topic")
		assert.ErrorContains(t, err, "subscribe earn.sharkfin.offers", "AdvancedEarnSubscribe should name the rejected topic")
		assert.Equal(t, [][]string{{"earn.sharkfin.offers"}, {AdvancedEarnDualAssetsOffersChannel}}, advancedEarnRequestTopics(t, conn, "subscribe"), "AdvancedEarnSubscribe should send each topic in a subscribe request of its own")
		assert.Nil(t, ex.Websocket.GetSubscription(sharkFin), "AdvancedEarnSubscribe should not store a subscription whose topic the stream rejected")
		assert.Same(t, dualAssets, ex.Websocket.GetSubscription(dualAssets), "AdvancedEarnSubscribe should still subscribe to the topics after a rejected one")
		assert.Equal(t, subscription.SubscribedState, dualAssets.State(), "AdvancedEarnSubscribe should mark an accepted topic subscribed")
	})

	t.Run("list with spare capacity", func(t *testing.T) {
		t.Parallel()
		ex := newAdvancedEarnTestExchange(t)
		conn := &FixtureConnection{reply: advancedEarnReply}
		dualAssets := &subscription.Subscription{Channel: AdvancedEarnDualAssetsOffersChannel}
		doubleWin := &subscription.Subscription{Channel: AdvancedEarnDoubleWinOffersChannel}
		require.NoError(t, ex.AdvancedEarnSubscribe(t.Context(), conn, subscription.List{dualAssets, doubleWin}[:1]), "AdvancedEarnSubscribe must not error")
		assert.Equal(t, [][]string{{AdvancedEarnDualAssetsOffersChannel}}, advancedEarnRequestTopics(t, conn, "subscribe"), "AdvancedEarnSubscribe should send only the topics in its list")
		assert.Same(t, dualAssets, ex.Websocket.GetSubscription(dualAssets), "AdvancedEarnSubscribe should subscribe to the topic in its list")
		assert.Nil(t, ex.Websocket.GetSubscription(doubleWin), "AdvancedEarnSubscribe should not subscribe to a topic past the end of its list")
	})

	for _, tc := range cancelledContextCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newAdvancedEarnTestExchange(t)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			dualAssets := &subscription.Subscription{Enabled: tc.enabled, Channel: AdvancedEarnDualAssetsOffersChannel}
			err := ex.AdvancedEarnSubscribe(ctx, &contextConnection{FixtureConnection: &FixtureConnection{reply: advancedEarnReply}}, subscription.List{dualAssets})
			require.ErrorIs(t, err, context.Canceled, "AdvancedEarnSubscribe must send its requests with the context it is given")
			assert.Nil(t, ex.Websocket.GetSubscription(dualAssets), "AdvancedEarnSubscribe should not store a subscription whose request its context ended")
		})
	}
}

func TestAdvancedEarnUnsubscribe(t *testing.T) {
	t.Parallel()
	t.Run("stream", func(t *testing.T) {
		t.Parallel()
		ex, conn := advancedEarnStream(t, advancedEarnChannels...)
		subs := ex.Websocket.GetSubscriptions()
		require.Len(t, subs, len(advancedEarnChannels), "Connect must subscribe to every configured channel")
		i := slices.IndexFunc(subs, func(s *subscription.Subscription) bool { return s.Channel == AdvancedEarnDoubleWinOffersChannel })
		require.NotEqual(t, -1, i, "Connect must subscribe to the double win offers")
		kept := subs[i]
		leaving := slices.Delete(slices.Clone(subs), i, i+1)
		require.NoError(t, ex.AdvancedEarnUnsubscribe(t.Context(), conn, leaving), "AdvancedEarnUnsubscribe must not error")
		assert.Equal(t, subscription.List{kept}, ex.Websocket.GetSubscriptions(), "AdvancedEarnUnsubscribe should remove only the subscriptions it unsubscribes")
		for _, s := range leaving {
			assert.Equalf(t, subscription.UnsubscribedState, s.State(), "AdvancedEarnUnsubscribe should mark %s unsubscribed", s.Channel)
		}
		require.NoError(t, ex.AdvancedEarnUnsubscribe(t.Context(), conn, subscription.List{kept}), "AdvancedEarnUnsubscribe must not error")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "AdvancedEarnUnsubscribe should remove every subscription")
	})

	t.Run("rejected topic", func(t *testing.T) {
		t.Parallel()
		ex := newAdvancedEarnTestExchange(t)
		conn := &FixtureConnection{reply: advancedEarnReply}
		sharkFin := &subscription.Subscription{Channel: "earn.sharkfin.offers"}
		dualAssets := &subscription.Subscription{Channel: AdvancedEarnDualAssetsOffersChannel}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sharkFin, dualAssets), "AddSuccessfulSubscriptions must not error")
		err := ex.AdvancedEarnUnsubscribe(t.Context(), conn, subscription.List{sharkFin, dualAssets})
		require.ErrorIs(t, err, errAdvancedEarnSubscriptionRejected, "AdvancedEarnUnsubscribe must report a rejected topic")
		assert.ErrorContains(t, err, "unsubscribe earn.sharkfin.offers", "AdvancedEarnUnsubscribe should name the rejected topic")
		assert.Equal(t, [][]string{{"earn.sharkfin.offers"}, {AdvancedEarnDualAssetsOffersChannel}}, advancedEarnRequestTopics(t, conn, "unsubscribe"), "AdvancedEarnUnsubscribe should send each topic in an unsubscribe request of its own")
		assert.Same(t, sharkFin, ex.Websocket.GetSubscription(sharkFin), "AdvancedEarnUnsubscribe should keep a subscription whose topic the stream rejected")
		assert.Nil(t, ex.Websocket.GetSubscription(dualAssets), "AdvancedEarnUnsubscribe should still unsubscribe the topics after a rejected one")
	})

	t.Run("list with spare capacity", func(t *testing.T) {
		t.Parallel()
		ex := newAdvancedEarnTestExchange(t)
		conn := &FixtureConnection{reply: advancedEarnReply}
		dualAssets := &subscription.Subscription{Channel: AdvancedEarnDualAssetsOffersChannel}
		doubleWin := &subscription.Subscription{Channel: AdvancedEarnDoubleWinOffersChannel}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, dualAssets, doubleWin), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, ex.AdvancedEarnUnsubscribe(t.Context(), conn, subscription.List{dualAssets, doubleWin}[:1]), "AdvancedEarnUnsubscribe must not error")
		assert.Equal(t, [][]string{{AdvancedEarnDualAssetsOffersChannel}}, advancedEarnRequestTopics(t, conn, "unsubscribe"), "AdvancedEarnUnsubscribe should send only the topics in its list")
		assert.Nil(t, ex.Websocket.GetSubscription(dualAssets), "AdvancedEarnUnsubscribe should remove the subscription in its list")
		assert.Same(t, doubleWin, ex.Websocket.GetSubscription(doubleWin), "AdvancedEarnUnsubscribe should keep a subscription past the end of its list")
	})

	for _, tc := range cancelledContextCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newAdvancedEarnTestExchange(t)
			conn := &contextConnection{FixtureConnection: &FixtureConnection{reply: advancedEarnReply}}
			dualAssets := &subscription.Subscription{Enabled: tc.enabled, Channel: AdvancedEarnDualAssetsOffersChannel}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, dualAssets), "AddSuccessfulSubscriptions must not error")
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			err := ex.AdvancedEarnUnsubscribe(ctx, conn, subscription.List{dualAssets})
			require.ErrorIs(t, err, context.Canceled, "AdvancedEarnUnsubscribe must send its requests with the context it is given")
			assert.Same(t, dualAssets, ex.Websocket.GetSubscription(dualAssets), "AdvancedEarnUnsubscribe should keep a subscription whose request its context ended")
		})
	}
}

func TestAdvancedEarnOffersStream(t *testing.T) {
	t.Parallel()
	ex, conn := advancedEarnStream(t, advancedEarnChannels...)
	subs := ex.Websocket.GetSubscriptions()
	assert.ElementsMatch(t, advancedEarnChannels, advancedEarnSubscriptionChannels(subs), "Connect should subscribe to every configured Advanced Earn channel")
	for _, s := range subs {
		assert.Equalf(t, subscription.SubscribedState, s.State(), "Connect should mark %s subscribed", s.Channel)
	}

	offers := collectAdvancedEarnOffers(t, ex)
	if mockTests {
		assert.Equal(t, advancedEarnOffersExp(), offers, "the stream's offers should decode every field")
	} else {
		for i, o := range offers {
			assert.NotEmptyf(t, o, "the stream should relay %s offers", advancedEarnChannels[i])
		}
	}

	require.NoError(t, ex.AdvancedEarnUnsubscribe(t.Context(), conn, subs), "AdvancedEarnUnsubscribe must not error")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "AdvancedEarnUnsubscribe should remove every subscription")

	err := ex.AdvancedEarnSubscribe(t.Context(), conn, subscription.List{
		{Enabled: true, Channel: "earn.sharkfin.offers"},
		{Enabled: true, Channel: AdvancedEarnDoubleWinOffersChannel},
	})
	require.ErrorIs(t, err, errAdvancedEarnSubscriptionRejected, "AdvancedEarnSubscribe must report a rejected topic")
	assert.Equal(t, []string{AdvancedEarnDoubleWinOffersChannel}, advancedEarnSubscriptionChannels(ex.Websocket.GetSubscriptions()), "AdvancedEarnSubscribe should still subscribe to the topics after a rejected one")
}

func TestManageAdvancedEarnSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newAdvancedEarnTestExchange(t)
	dualAssets := &subscription.Subscription{Enabled: true, Channel: AdvancedEarnDualAssetsOffersChannel}
	sharkFin := &subscription.Subscription{Enabled: true, Channel: "earn.sharkfin.offers"}
	discountBuy := &subscription.Subscription{Enabled: true, Channel: AdvancedEarnDiscountBuyOffersChannel}
	doubleWin := &subscription.Subscription{Enabled: true, Channel: AdvancedEarnDoubleWinOffersChannel}

	conn := &FixtureConnection{reply: advancedEarnReply}
	err := ex.manageAdvancedEarnSubscriptions(t.Context(), conn, "subscribe", subscription.List{dualAssets, sharkFin, doubleWin})
	require.ErrorIs(t, err, errAdvancedEarnSubscriptionRejected, "manageAdvancedEarnSubscriptions must report the rejected topic")
	assert.ErrorContains(t, err, "subscribe earn.sharkfin.offers", "manageAdvancedEarnSubscriptions should name the rejected topic")
	assert.Equal(t, [][]string{{AdvancedEarnDualAssetsOffersChannel}, {"earn.sharkfin.offers"}, {AdvancedEarnDoubleWinOffersChannel}}, advancedEarnRequestTopics(t, conn, "subscribe"), "manageAdvancedEarnSubscriptions should send each topic in a request of its own")
	assert.ElementsMatch(t, []string{AdvancedEarnDualAssetsOffersChannel, AdvancedEarnDoubleWinOffersChannel}, advancedEarnSubscriptionChannels(ex.Websocket.GetSubscriptions()), "manageAdvancedEarnSubscriptions should store the accepted topics, including those after a rejected one")
	assert.Equal(t, subscription.SubscribedState, dualAssets.State(), "manageAdvancedEarnSubscriptions should mark an accepted topic subscribed")

	conn = &FixtureConnection{reply: advancedEarnReply}
	require.NoError(t, ex.manageAdvancedEarnSubscriptions(t.Context(), conn, "unsubscribe", subscription.List{dualAssets}), "manageAdvancedEarnSubscriptions must not error when unsubscribing")
	assert.Equal(t, [][]string{{AdvancedEarnDualAssetsOffersChannel}}, advancedEarnRequestTopics(t, conn, "unsubscribe"), "manageAdvancedEarnSubscriptions should send an unsubscribe request")
	assert.Equal(t, []string{AdvancedEarnDoubleWinOffersChannel}, advancedEarnSubscriptionChannels(ex.Websocket.GetSubscriptions()), "manageAdvancedEarnSubscriptions should remove an unsubscribed topic")

	conn = &FixtureConnection{reply: replySequence("", `{"req_id":"9a8b7c6d","success":true,"ret_msg":"","op":"subscribe","conn_id":"d7k2mock"}`)}
	err = ex.manageAdvancedEarnSubscriptions(t.Context(), conn, "subscribe", subscription.List{discountBuy, dualAssets})
	require.ErrorIs(t, err, errFixtureSend, "manageAdvancedEarnSubscriptions must report a failed send")
	assert.ErrorContains(t, err, "subscribe earn.discountbuy.offers", "manageAdvancedEarnSubscriptions should name the topic it could not send")
	assert.ElementsMatch(t, []string{AdvancedEarnDualAssetsOffersChannel, AdvancedEarnDoubleWinOffersChannel}, advancedEarnSubscriptionChannels(ex.Websocket.GetSubscriptions()), "manageAdvancedEarnSubscriptions should carry on past a failed send")

	err = ex.manageAdvancedEarnSubscriptions(t.Context(), &FixtureConnection{reply: advancedEarnReply}, "subscribe", subscription.List{doubleWin})
	require.ErrorIs(t, err, subscription.ErrDuplicate, "manageAdvancedEarnSubscriptions must report a subscription it holds already")

	t.Run("requests failing in turn", func(t *testing.T) {
		t.Parallel()
		requireFailedRequestsReported(t, failingRequestManager{
			manage: (*Exchange).manageAdvancedEarnSubscriptions,
			steps:  replySteps,
			batch:  1,
			newSubscriptions: func(n int) (subs, keys subscription.List, topics []string) {
				for _, channel := range []string{AdvancedEarnDiscountBuyOffersChannel, AdvancedEarnDualAssetsOffersChannel, AdvancedEarnDoubleWinOffersChannel}[:n] {
					s := &subscription.Subscription{Enabled: true, Channel: channel}
					subs, keys, topics = append(subs, s), append(keys, s.Clone()), append(topics, channel)
				}
				return subs, keys, topics
			},
			causes:    map[string][]error{"failed send": {errFixtureSend}, "timed-out send": {context.DeadlineExceeded}, "null reply": {errAdvancedEarnSubscriptionRejected, common.ErrNoResponse}, "rejected reply": {errAdvancedEarnSubscriptionRejected}},
			decodeErr: json.Unmarshal([]byte(`{"success":`), new(*WebsocketAdvancedEarnResponse)),
		})
	})
}

func TestSendAdvancedEarnSubscription(t *testing.T) {
	t.Parallel()
	ex := newAdvancedEarnTestExchange(t)
	req := &AdvancedEarnSubscriptionRequest{RequestID: "2f9d3c1e", Operation: "subscribe", Arguments: []string{AdvancedEarnDualAssetsOffersChannel}}
	ctx := t.Context()
	for _, tc := range []struct {
		name  string
		reply string // an empty reply fails the send
		err   error
	}{
		{name: "accepted", reply: `{"req_id":"2f9d3c1e","success":true,"ret_msg":"","op":"subscribe","conn_id":"d7k2mock"}`},
		{name: "rejected", reply: `{"req_id":"2f9d3c1e","success":false,"ret_msg":"Params Error","op":"subscribe","conn_id":"d7k2mock"}`, err: errAdvancedEarnSubscriptionRejected},
		{name: "null", reply: `null`, err: common.ErrNoResponse},
		{name: "failed send", err: errFixtureSend},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn := &signatureConnection{FixtureConnection: &FixtureConnection{reply: replySequence(tc.reply)}}
			err := ex.sendAdvancedEarnSubscription(ctx, conn, req)
			require.ErrorIsf(t, err, tc.err, "sendAdvancedEarnSubscription must return the expected error (%s)", tc.name)
			assert.Equalf(t, []any{req}, conn.sent, "sendAdvancedEarnSubscription should send the request (%s)", tc.name)
			assert.Equalf(t, []any{"2f9d3c1e"}, conn.signatures, "sendAdvancedEarnSubscription should wait on the request ID, which the reply echoes (%s)", tc.name)
		})
	}
	err := ex.sendAdvancedEarnSubscription(t.Context(), &FixtureConnection{reply: replySequence(`{"req_id":"2f9d3c1e","success":false,"ret_msg":"Params Error","op":"subscribe","conn_id":"d7k2mock"}`)}, req)
	assert.ErrorContains(t, err, "Params Error", "sendAdvancedEarnSubscription should carry the stream's reason for a rejection")
	err = ex.sendAdvancedEarnSubscription(t.Context(), &FixtureConnection{reply: replySequence(`{"success":"maybe"}`)}, req)
	require.Error(t, err, "sendAdvancedEarnSubscription must error for a reply that does not decode")
}

// advancedEarnReply answers an Advanced Earn subscription request as the fp stream does: it echoes the request ID and
// rejects a topic it does not serve with Params Error
func advancedEarnReply(r any) ([]byte, error) {
	req, ok := r.(*AdvancedEarnSubscriptionRequest)
	if !ok {
		return nil, errUnexpectedRequest
	}
	known := len(req.Arguments) == 1 && slices.Contains(advancedEarnChannels, req.Arguments[0])
	retMsg := ""
	if !known {
		retMsg = "Params Error"
	}
	return fmt.Appendf(nil, `{"req_id":%q,"success":%t,"ret_msg":%q,"op":%q,"conn_id":"d7k2mock"}`, req.RequestID, known, retMsg, req.Operation), nil
}

// advancedEarnRequestTopics returns the topics of each Advanced Earn request sent on conn, which must all be for
// operation
func advancedEarnRequestTopics(t *testing.T, conn *FixtureConnection, operation string) [][]string {
	t.Helper()
	topics := make([][]string, len(conn.sent))
	for i, r := range conn.sent {
		req, ok := r.(*AdvancedEarnSubscriptionRequest)
		require.True(t, ok, "conn.sent must hold AdvancedEarnSubscriptionRequests")
		require.Equal(t, operation, req.Operation, "req.Operation must match the operation")
		require.NotEmpty(t, req.RequestID, "req.RequestID must be set for the reply to match")
		topics[i] = req.Arguments
	}
	return topics
}

// newAdvancedEarnTestExchange returns an exchange of its own, for tests that change its websocket or subscriptions
func newAdvancedEarnTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	return ex
}

// newAdvancedEarnStreamInstance returns an exchange whose websocket holds only the Advanced Earn offers connection,
// registered as Setup registers it but pointed at url, with channels configured
func newAdvancedEarnStreamInstance(t *testing.T, url string, channels ...string) *Exchange {
	t.Helper()
	subs := make(subscription.List, len(channels))
	for i, c := range channels {
		subs[i] = &subscription.Subscription{Enabled: true, Channel: c}
	}
	return newStreamInstance(t, func(ex *Exchange) *websocket.ConnectionSetup { return ex.AdvancedEarnConnectionSetup(ex.Config, url) }, subs)
}

// advancedEarnStream returns an exchange connected to the Advanced Earn offers stream, which a mock serves unless live
// tests run, with channels subscribed, and its connection
func advancedEarnStream(t *testing.T, channels ...string) (*Exchange, websocket.Connection) {
	t.Helper()
	url := mainnetStreamOrigin + advancedEarnPath
	if mockTests {
		server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, advancedEarnMockStream))
		server.Start()
		url = "ws" + strings.TrimPrefix(server.URL, "http")
	}
	ex := newAdvancedEarnStreamInstance(t, url, channels...)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	conn, err := ex.Websocket.GetConnection(AdvancedEarnOffersConnection)
	require.NoError(t, err, "GetConnection must not error")
	return ex, conn
}

// advancedEarnMockStream answers like the fp stream: a topic it does not know is rejected with Params Error, a pong
// answers a ping, and each subscription is followed by the topic's recorded push
func advancedEarnMockStream(tb testing.TB, msg []byte, c *gws.Conn) error {
	tb.Helper()
	var req AdvancedEarnSubscriptionRequest
	if err := json.Unmarshal(msg, &req); err != nil {
		return err
	}
	if req.Operation == "ping" {
		return c.WriteMessage(gws.TextMessage, []byte(`{"op":"pong","args":["1791534543114"],"conn_id":"d7k2mock"}`))
	}
	if len(req.Arguments) != 1 {
		return fmt.Errorf("each request should carry one topic, not %q", req.Arguments)
	}
	push, known := advancedEarnRecordedPushes(tb)[req.Arguments[0]]
	retMsg := ""
	if !known {
		retMsg = "Params Error"
	}
	reply := fmt.Sprintf(`{"req_id":%q,"success":%t,"ret_msg":%q,"op":%q,"conn_id":"d7k2mock"}`, req.RequestID, known, retMsg, req.Operation)
	if err := c.WriteMessage(gws.TextMessage, []byte(reply)); err != nil {
		return err
	}
	if known && req.Operation == "subscribe" {
		return c.WriteMessage(gws.TextMessage, push)
	}
	return nil
}

// advancedEarnRecordedPushes returns the recorded push of each topic
func advancedEarnRecordedPushes(tb testing.TB) map[string][]byte {
	tb.Helper()
	f, err := os.Open(advancedEarnOffersFixture)
	require.NoError(tb, err, "Opening the offers fixture must not error")
	defer f.Close()
	pushes := make(map[string][]byte)
	s := bufio.NewScanner(f)
	for s.Scan() {
		var msg WebsocketAdvancedEarnResponse
		require.NoError(tb, json.Unmarshal(s.Bytes(), &msg), "Unmarshal must not error")
		pushes[msg.Topic] = slices.Clone(s.Bytes())
	}
	require.NoError(tb, s.Err(), "Scanning the offers fixture must not error")
	return pushes
}

// collectAdvancedEarnOffers returns the first offers relayed for each topic, in the order of advancedEarnChannels
func collectAdvancedEarnOffers(t *testing.T, ex *Exchange) []any {
	t.Helper()
	offers := make([]any, len(advancedEarnChannels))
	timeout := time.After(time.Minute)
	for slices.Contains(offers, nil) {
		select {
		case payload := <-ex.Websocket.DataHandler.C:
			var i int
			switch data := payload.Data.(type) {
			case []DualAssetsOffer:
				i = 0
			case []SmartLeverageOffer:
				i = 1
			case []DiscountBuyOffer:
				i = 2
			case []DoubleWinOffer:
				i = 3
			case error:
				require.NoError(t, data, "the stream must not relay errors")
			default:
				continue
			}
			if offers[i] == nil {
				offers[i] = payload.Data
			}
		case <-timeout:
			require.Fail(t, "the stream must relay offers for every topic within a minute")
		}
	}
	return offers
}

// advancedEarnSubscriptionChannels returns the channels of subs
func advancedEarnSubscriptionChannels(subs subscription.List) []string {
	channels := make([]string, len(subs))
	for i, s := range subs {
		channels[i] = s.Channel
	}
	return channels
}

// advancedEarnMatchConnection answers RequireMatchWithData from a match, standing in for a connection
type advancedEarnMatchConnection struct {
	websocket.Connection
	match *websocket.Match
}

func (c *advancedEarnMatchConnection) RequireMatchWithData(signature any, data []byte) error {
	return c.match.RequireMatchWithData(signature, data)
}

// advancedEarnOffersExp is what the recorded pushes in advancedEarnOffersFixture decode to
func advancedEarnOffersExp() []any {
	return []any{
		[]DualAssetsOffer{
			{
				ProductID:    "155494",
				CurrentPrice: 0.2392,
				BuyLowPrice: []DualAssetsOfferPrice{
					{
						SelectPrice:         0.235,
						APYScaledBy1E8:      222173550,
						MaxInvestmentAmount: 5000000,
						ExpiredAt:           types.Time(time.Unix(1791534555, 0)),
					},
					{
						SelectPrice:         0.23,
						APYScaledBy1E8:      164145150,
						MaxInvestmentAmount: 5000000,
						ExpiredAt:           types.Time(time.Unix(1791534555, 0)),
					},
				},
				SellHighPrice: []DualAssetsOfferPrice{
					{
						SelectPrice:         0.25,
						APYScaledBy1E8:      145787400,
						MaxInvestmentAmount: 20903010.0334,
						ExpiredAt:           types.Time(time.Unix(1791534555, 0)),
					},
				},
			},
			{
				ProductID:    "155477",
				CurrentPrice: 12.867,
				BuyLowPrice: []DualAssetsOfferPrice{
					{
						SelectPrice:         12.882,
						APYScaledBy1E8:      447660450,
						MaxInvestmentAmount: 5000000,
						ExpiredAt:           types.Time(time.Unix(1791534560, 0)),
					},
				},
				SellHighPrice: []DualAssetsOfferPrice{
					{
						SelectPrice:         12.883,
						APYScaledBy1E8:      448376850,
						MaxInvestmentAmount: 388078.2365,
						ExpiredAt:           types.Time(time.Unix(1791534560, 0)),
					},
				},
			},
		},
		[]SmartLeverageOffer{
			{
				ProductID:           "69219",
				BreakevenPrice:      2520.827409,
				ExpireAt:            types.Time(time.UnixMilli(1791534553126)),
				MaxInvestmentAmount: 9500,
				CurrentPrice:        2500.16,
			},
			{
				ProductID:           "69220",
				BreakevenPrice:      2479.741556,
				ExpireAt:            types.Time(time.UnixMilli(1791534562932)),
				MaxInvestmentAmount: 9500,
				CurrentPrice:        2500.16,
			},
		},
		[]DiscountBuyOffer{
			{
				ProductID:                 "15927",
				CurrentPrice:              82605.07,
				PurchasePrice:             82425,
				KnockoutPrice:             83400,
				KnockoutCouponScaledBy1E8: 10000000,
				MaxInvestmentAmount:       950000,
				InstitutionUID:            "103489231",
				ExpiredAt:                 types.Time(time.UnixMilli(1791534560467)),
			},
			{
				ProductID:                 "15928",
				CurrentPrice:              2500.15,
				PurchasePrice:             2492,
				KnockoutPrice:             2530,
				KnockoutCouponScaledBy1E8: 10000000,
				MaxInvestmentAmount:       950000,
				InstitutionUID:            "103489231",
				ExpiredAt:                 types.Time(time.UnixMilli(1791534563700)),
			},
		},
		[]DoubleWinOffer{
			{
				ProductID:           "45907",
				CurrentPrice:        110.264,
				Leverage:            49.99,
				MaxInvestmentAmount: 1900,
				ExpireTime:          types.Time(time.UnixMilli(1791534562846)),
			},
			{
				ProductID:           "45922",
				CurrentPrice:        1.07331,
				Leverage:            10.46,
				MaxInvestmentAmount: 2722.4231263,
				ExpireTime:          types.Time(time.UnixMilli(1791534553164)),
			},
		},
	}
}
