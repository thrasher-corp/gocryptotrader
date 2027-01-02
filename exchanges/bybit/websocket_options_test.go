package bybit

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
)

// optionsReply answers an option subscription request applying every topic it lists
func optionsReply(r any) ([]byte, error) {
	req, ok := r.(*SubscriptionRequest)
	if !ok {
		return nil, errUnexpectedRequest
	}
	return json.Marshal(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: []string{}, SuccessTopics: req.Arguments}})
}

func TestGenerateOptionsDefaultSubscriptions(t *testing.T) {
	t.Parallel()
	ex := websocketTestInstance(t)
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{fixtureOptionPair}, false), "StorePairs must not error")
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{fixtureOptionPair}, true), "StorePairs must not error")
	subs, err := ex.GenerateOptionsDefaultSubscriptions(t.Context())
	require.NoError(t, err, "GenerateOptionsDefaultSubscriptions must not error")
	assert.ElementsMatch(t, []string{"orderbook.25.BTC-24SEP27-170000-P-USDT", "tickers.BTC-24SEP27-170000-P-USDT", "publicTrade.BTC"}, subs.QualifiedChannels(), "option subscriptions should take 25 levels and trades by base coin")
	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Options, false), "SetAssetEnabled must not error")
	subs, err = ex.GenerateOptionsDefaultSubscriptions(t.Context())
	require.NoError(t, err, "GenerateOptionsDefaultSubscriptions must not error for a disabled asset")
	assert.Empty(t, subs, "a disabled asset should generate no subscriptions")
}

func TestOptionsSubscribe(t *testing.T) {
	t.Parallel()
	ex := websocketTestInstance(t)
	subs := subscription.List{{Channel: subscription.OrderbookChannel, Asset: asset.Options, Pairs: currency.Pairs{fixtureOptionPair}, Levels: 100}}
	require.ErrorIs(t, ex.OptionsSubscribe(t.Context(), &FixtureConnection{reply: replySequence("")}, subs), errFixtureSend, "OptionsSubscribe must return the error of a request that fails")
	conn := &FixtureConnection{reply: optionsReply}
	require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subs), "OptionsSubscribe must not error")
	require.Len(t, conn.sent, 1, "OptionsSubscribe must send one request")
	req, ok := conn.sent[0].(*SubscriptionRequest)
	require.True(t, ok, "OptionsSubscribe must send a SubscriptionRequest")
	assert.Equal(t, []string{"orderbook.100.BTC-24SEP27-170000-P-USDT"}, req.Arguments, "OptionsSubscribe should send the topic")
	assert.Equal(t, []string{"orderbook.100.BTC-24SEP27-170000-P-USDT"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "OptionsSubscribe should store the subscription")
}

func TestOptionsUnsubscribe(t *testing.T) {
	t.Parallel()
	ex := websocketTestInstance(t)
	subs := subscription.List{{Channel: subscription.AllTradesChannel, Asset: asset.Options, Pairs: currency.Pairs{fixtureOptionPair}}}
	require.NoError(t, ex.OptionsSubscribe(t.Context(), &FixtureConnection{reply: optionsReply}, subs), "OptionsSubscribe must not error")
	require.ErrorIs(t, ex.OptionsUnsubscribe(t.Context(), &FixtureConnection{reply: replySequence("")}, subs), errFixtureSend, "OptionsUnsubscribe must return the error of a request that fails")
	conn := &FixtureConnection{reply: optionsReply}
	require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, subs), "OptionsUnsubscribe must not error")
	require.Len(t, conn.sent, 1, "OptionsUnsubscribe must send one request")
	req, ok := conn.sent[0].(*SubscriptionRequest)
	require.True(t, ok, "OptionsUnsubscribe must send a SubscriptionRequest")
	assert.Equal(t, unsubscribeOperation, req.Operation, "request operation should be unsubscribe")
	assert.Equal(t, []string{"publicTrade.BTC"}, req.Arguments, "OptionsUnsubscribe should send the base coin trade topic")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "OptionsUnsubscribe should remove the subscription")

	t.Run("order book", func(t *testing.T) {
		t.Parallel()
		ex := fixtureStreamInstance(t)
		conn := &FixtureConnection{reply: optionsReply}
		subs := subscription.List{{Channel: subscription.OrderbookChannel, Asset: asset.Options, Pairs: currency.Pairs{fixtureOptionPair}}}
		require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subs), "OptionsSubscribe must not error")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, asset.Options, []byte(`{"topic":"orderbook.25.BTC-24SEP27-170000-P-USDT","type":"snapshot","ts":1793406613771,"data":{"s":"BTC-24SEP27-170000-P-USDT","b":[["1","1"]],"a":[],"u":1,"seq":1},"cts":1793406613768}`)), "wsHandleData must not error for a snapshot")
		_, err := orderbook.Get(ex.Name, fixtureOptionPair, asset.Options)
		require.NoError(t, err, "Get must return the book the topic's snapshot loaded")
		require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, subs), "OptionsUnsubscribe must not error")
		_, err = orderbook.Get(ex.Name, fixtureOptionPair, asset.Options)
		assert.ErrorIs(t, err, errBookUnsubscribed, "OptionsUnsubscribe should invalidate the book of a topic it unsubscribes")
	})
}

func TestOptionsSharedTradeTopic(t *testing.T) {
	t.Parallel()
	trades := func(contract string) subscription.List {
		return subscription.List{{Channel: subscription.AllTradesChannel, Asset: asset.Options, Pairs: currency.Pairs{currency.NewPairWithDelimiter("BTC", contract, currency.DashDelimiter)}}}
	}
	ethTrade := func() *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.AllTradesChannel, Asset: asset.Options, Pairs: currency.Pairs{currency.NewPairWithDelimiter("ETH", "24SEP27-7000-P-USDT", currency.DashDelimiter)}}
	}
	ex := websocketTestInstance(t)
	conn := &FixtureConnection{reply: optionsReply}
	put, call := trades("24SEP27-170000-P-USDT"), trades("24SEP27-170000-C-USDT")
	require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, put), "OptionsSubscribe must not error")
	require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, call), "OptionsSubscribe must not error for another contract of the base coin")
	require.Len(t, conn.sent, 1, "OptionsSubscribe must subscribe a base coin's trade topic once")
	assert.Len(t, ex.Websocket.GetSubscriptions(), 2, "OptionsSubscribe should store both contracts' subscriptions")

	// The topic carries both contracts' trades, so it stays until neither subscription holds it
	require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, put), "OptionsUnsubscribe must not error")
	assert.Len(t, conn.sent, 1, "OptionsUnsubscribe should not unsubscribe a topic another subscription holds")
	assert.Nil(t, ex.Websocket.GetSubscription(put[0]), "OptionsUnsubscribe should remove the unsubscribed contract")
	assert.Same(t, call[0], ex.Websocket.GetSubscription(call[0]), "OptionsUnsubscribe should keep the other contract's subscription")

	require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, call), "OptionsUnsubscribe must not error for the last subscription")
	require.Len(t, conn.sent, 2, "OptionsUnsubscribe must unsubscribe the topic with its last subscription")
	req, ok := conn.sent[1].(*SubscriptionRequest)
	require.True(t, ok, "OptionsUnsubscribe must send a SubscriptionRequest")
	assert.Equal(t, unsubscribeOperation, req.Operation, "request operation should be unsubscribe")
	assert.Equal(t, []string{"publicTrade.BTC"}, req.Arguments, "OptionsUnsubscribe should send the base coin trade topic")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "OptionsUnsubscribe should remove the last subscription")

	for _, tc := range []struct {
		name              string
		leading, tickers  int
		adjacent          bool
		copyPut, copyCall bool
	}{
		{name: "both contracts in one request"},
		{name: "both contracts unsubscribed with the first as stored and the other copied", copyCall: true},
		{name: "both contracts unsubscribed with the second as stored and the other copied", copyPut: true},
		{name: "copies of both contracts unsubscribed", copyPut: true, copyCall: true},
		{name: "both contracts with the rest of a request between them", tickers: optionSubscriptionBatchSize - 1},
		{name: "both contracts followed by the rest of a request", tickers: optionSubscriptionBatchSize - 1, adjacent: true},
		{name: "both contracts with a full request's tickers between them", tickers: optionSubscriptionBatchSize},
		{name: "both contracts after a full request", leading: optionSubscriptionBatchSize, adjacent: true},
		{name: "both contracts after a full request with the rest of the next between them", leading: optionSubscriptionBatchSize, tickers: optionSubscriptionBatchSize - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			conn := &FixtureConnection{reply: optionsReply}
			put, call := trades("24SEP27-170000-P-USDT")[0], trades("24SEP27-170000-C-USDT")[0]
			tickers, tickerTopics := optionTickerBatches(3)
			subs := slices.Concat(tickers[:tc.leading], subscription.List{put})
			if tc.adjacent {
				subs = append(subs, call)
			}
			subs = append(subs, tickers[tc.leading:tc.leading+tc.tickers]...)
			if !tc.adjacent {
				subs = append(subs, call)
			}
			topics := slices.Concat(tickerTopics[:tc.leading], []string{"publicTrade.BTC"}, tickerTopics[tc.leading:tc.leading+tc.tickers])
			batches := slices.Collect(slices.Chunk(topics, optionSubscriptionBatchSize))
			require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subs), "OptionsSubscribe must not error")
			for _, s := range subs {
				require.Same(t, s, ex.Websocket.GetSubscription(s), "OptionsSubscribe must store each subscription")
			}
			unsubscribe := slices.Clone(subs)
			if tc.copyPut {
				unsubscribe[slices.Index(unsubscribe, put)] = trades("24SEP27-170000-P-USDT")[0]
			}
			if tc.copyCall {
				unsubscribe[slices.Index(unsubscribe, call)] = trades("24SEP27-170000-C-USDT")[0]
			}
			require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, unsubscribe), "OptionsUnsubscribe must not error")
			assert.Empty(t, ex.Websocket.GetSubscriptions(), "OptionsUnsubscribe should remove every subscription")
			require.Len(t, conn.sent, 2*len(batches), "OptionsSubscribe and OptionsUnsubscribe must each send as few requests as their topics take")
			for i, sent := range conn.sent {
				req, ok := sent.(*SubscriptionRequest)
				require.True(t, ok, "the connection must send only SubscriptionRequests")
				operation, batch := subscribeOperation, i
				if i >= len(batches) {
					operation, batch = unsubscribeOperation, i-len(batches)
				}
				assert.Equal(t, operation, req.Operation, "the requests should subscribe, then unsubscribe")
				assert.Equal(t, batches[batch], req.Arguments, "each request should name its topics once, in order")
			}
		})
	}

	for i, position := range []string{"first", "second"} {
		t.Run(position+" contract unsubscribed after subscribing both at once", func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			conn := &FixtureConnection{reply: optionsReply}
			subs := subscription.List{trades("24SEP27-170000-P-USDT")[0], trades("24SEP27-170000-C-USDT")[0]}
			require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subs), "OptionsSubscribe must not error")
			require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, subs[i:i+1]), "OptionsUnsubscribe must not error")
			assert.Len(t, conn.sent, 1, "OptionsUnsubscribe should not unsubscribe a topic another subscription holds")
			assert.Nil(t, ex.Websocket.GetSubscription(subs[i]), "OptionsUnsubscribe should remove the unsubscribed contract")
			assert.Same(t, subs[1-i], ex.Websocket.GetSubscription(subs[1-i]), "OptionsUnsubscribe should keep the other contract's subscription")
		})

		for _, refusal := range []struct {
			name   string
			copied [2]bool
			cloned bool
		}{
			{name: "both"},
			{name: "copies of both", copied: [2]bool{true, true}},
			{name: "the first as stored and a copy of the second", copied: [2]bool{false, true}},
			{name: "a copy of the first and the second as stored", copied: [2]bool{true, false}},
			{name: "clones of both", cloned: true},
		} {
			t.Run(position+" contract unsubscribed after a refused unsubscribe of "+refusal.name, func(t *testing.T) {
				t.Parallel()
				ex := websocketTestInstance(t)
				conn := &FixtureConnection{reply: optionsReply}
				contracts := []string{"24SEP27-170000-P-USDT", "24SEP27-170000-C-USDT"}
				subs := subscription.List{trades(contracts[0])[0], trades(contracts[1])[0]}
				require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subs), "OptionsSubscribe must not error")
				refused := slices.Clone(subs)
				for j, contract := range contracts {
					switch {
					case refusal.cloned:
						refused[j] = subs[j].Clone()
					case refusal.copied[j]:
						refused[j] = trades(contract)[0]
					}
				}
				conn.reply = replySequence(`{"success":true,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":["publicTrade.BTC"],"successTopics":[]},"type":"COMMAND_RESP"}`)
				require.ErrorIs(t, ex.OptionsUnsubscribe(t.Context(), conn, refused), websocket.ErrSubscriptionFailure, "OptionsUnsubscribe must report the refused topic")
				for _, s := range subs {
					assert.Same(t, s, ex.Websocket.GetSubscription(s), "OptionsUnsubscribe should keep each contract whose topic was refused")
				}
				conn.reply = optionsReply
				require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, subs[i:i+1]), "OptionsUnsubscribe must not error")
				assert.Equal(t, []string{"subscribe publicTrade.BTC", "unsubscribe publicTrade.BTC"}, sentRequests(t, conn), "OptionsUnsubscribe should keep the topic the other contract still holds after a refusal")
				assert.Nil(t, ex.Websocket.GetSubscription(subs[i]), "OptionsUnsubscribe should remove the unsubscribed contract")
				assert.Same(t, subs[1-i], ex.Websocket.GetSubscription(subs[1-i]), "OptionsUnsubscribe should keep the other contract's subscription")
			})
		}
	}

	t.Run("qualified contract subscribed with a fresh one", func(t *testing.T) {
		t.Parallel()
		ex := websocketTestInstance(t)
		conn := &FixtureConnection{reply: optionsReply}
		subs := subscription.List{trades("24SEP27-170000-P-USDT")[0], trades("24SEP27-170000-C-USDT")[0]}
		subs[0].QualifiedChannel = "publicTrade.BTC"
		require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subs), "OptionsSubscribe must not error")
		assert.Equal(t, []string{"subscribe publicTrade.BTC"}, sentRequests(t, conn), "OptionsSubscribe should subscribe the topic both contracts share once")
		for _, s := range subs {
			assert.Same(t, s, ex.Websocket.GetSubscription(s), "OptionsSubscribe should store each contract")
		}
	})

	t.Run("two contracts subscribed while a third holds their topic", func(t *testing.T) {
		t.Parallel()
		ex := websocketTestInstance(t)
		conn := &FixtureConnection{reply: optionsReply}
		subs := subscription.List{trades("24SEP27-170000-P-USDT")[0], trades("24SEP27-170000-C-USDT")[0], trades("31DEC27-170000-C-USDT")[0]}
		require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subs[2:]), "OptionsSubscribe must not error")
		require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subs[:2]), "OptionsSubscribe must not error for two more contracts")
		assert.Equal(t, []string{"subscribe publicTrade.BTC"}, sentRequests(t, conn), "OptionsSubscribe should not subscribe a topic another subscription holds")
		for _, s := range subs {
			assert.Same(t, s, ex.Websocket.GetSubscription(s), "OptionsSubscribe should store each contract")
		}
	})

	t.Run("two of three contracts unsubscribed", func(t *testing.T) {
		t.Parallel()
		ex := websocketTestInstance(t)
		conn := &FixtureConnection{reply: optionsReply}
		subs := subscription.List{trades("24SEP27-170000-P-USDT")[0], trades("24SEP27-170000-C-USDT")[0], trades("31DEC27-170000-C-USDT")[0]}
		require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subs), "OptionsSubscribe must not error")
		require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, subs[:2]), "OptionsUnsubscribe must not error")
		assert.Equal(t, []string{"subscribe publicTrade.BTC"}, sentRequests(t, conn), "OptionsUnsubscribe should not unsubscribe a topic another subscription holds")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 1, "OptionsUnsubscribe should remove both unsubscribed contracts")
		assert.Same(t, subs[2], ex.Websocket.GetSubscription(subs[2]), "OptionsUnsubscribe should keep the third contract's subscription")
	})

	t.Run("contracts of two base coins", func(t *testing.T) {
		t.Parallel()
		ex := websocketTestInstance(t)
		conn := &FixtureConnection{reply: optionsReply}
		subs := subscription.List{trades("24SEP27-170000-P-USDT")[0], ethTrade(), trades("24SEP27-170000-C-USDT")[0]}
		require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subs), "OptionsSubscribe must not error")
		for _, s := range subs {
			assert.Same(t, s, ex.Websocket.GetSubscription(s), "OptionsSubscribe should store each contract")
		}
		require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, subs), "OptionsUnsubscribe must not error")
		assert.Equal(t, []string{"subscribe publicTrade.BTC,publicTrade.ETH", "unsubscribe publicTrade.BTC,publicTrade.ETH"}, sentRequests(t, conn), "each base coin's trade topic should be sent once, in the order of its first contract")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "OptionsUnsubscribe should remove every contract")
	})

	for _, ethFirst := range []bool{false, true} {
		first, second := "BTC", "ETH"
		if ethFirst {
			first, second = "ETH", "BTC"
		}
		t.Run("qualified "+first+" contract subscribed with a fresh "+second+" contract", func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			conn := &FixtureConnection{reply: optionsReply}
			subs := subscription.List{trades("24SEP27-170000-P-USDT")[0], ethTrade()}
			if ethFirst {
				slices.Reverse(subs)
			}
			subs[0].QualifiedChannel = "publicTrade." + first
			require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subs), "OptionsSubscribe must not error")
			assert.Equal(t, []string{"subscribe publicTrade." + first + ",publicTrade." + second}, sentRequests(t, conn), "OptionsSubscribe should subscribe each base coin's trade topic")
			for j, base := range []string{first, second} {
				assert.Equalf(t, "publicTrade."+base, subs[j].QualifiedChannel, "OptionsSubscribe should give the %s contract its own base coin's topic", base)
				assert.Same(t, subs[j], ex.Websocket.GetSubscription(subs[j]), "OptionsSubscribe should store each contract")
			}
		})
	}

	for _, tc := range []struct {
		name   string
		shared bool
	}{
		{name: "another base coin's contract subscribed and unsubscribed while a contract holds the shared topic"},
		{name: "another base coin's contract subscribed and unsubscribed with a second contract while a contract holds the shared topic", shared: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			conn := &FixtureConnection{reply: optionsReply}
			holder := trades("24SEP27-170000-P-USDT")[0]
			require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subscription.List{holder}), "OptionsSubscribe must not error")
			joining := subscription.List{ethTrade()}
			if tc.shared {
				joining = append(joining, trades("24SEP27-170000-C-USDT")[0])
			}
			require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, joining), "OptionsSubscribe must not error for the joining contracts")
			for _, s := range joining {
				assert.Same(t, s, ex.Websocket.GetSubscription(s), "OptionsSubscribe should store each joining contract")
			}
			require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, joining), "OptionsUnsubscribe must not error for the joining contracts")
			assert.Equal(t, []string{"subscribe publicTrade.BTC", "subscribe publicTrade.ETH", "unsubscribe publicTrade.ETH"}, sentRequests(t, conn), "only the other base coin's trade topic should be subscribed and unsubscribed")
			assert.Len(t, ex.Websocket.GetSubscriptions(), 1, "OptionsUnsubscribe should remove each joining contract")
			assert.Same(t, holder, ex.Websocket.GetSubscription(holder), "OptionsUnsubscribe should keep the contract holding the shared topic")
		})
	}

	for _, ethFirst := range []bool{false, true} {
		order := "after"
		if ethFirst {
			order = "before"
		}
		t.Run("one contract unsubscribed after a reply refusing the shared topic and accepting another base coin's topic listed "+order+" it", func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			conn := &FixtureConnection{reply: optionsReply}
			btc, eth := subscription.List{trades("24SEP27-170000-P-USDT")[0], trades("24SEP27-170000-C-USDT")[0]}, ethTrade()
			subs, topics := subscription.List{btc[0], btc[1], eth}, "publicTrade.BTC,publicTrade.ETH"
			if ethFirst {
				subs, topics = subscription.List{eth, btc[0], btc[1]}, "publicTrade.ETH,publicTrade.BTC"
			}
			require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subs), "OptionsSubscribe must not error")
			conn.reply = replySequence(`{"success":true,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":["publicTrade.BTC"],"successTopics":["publicTrade.ETH"]},"type":"COMMAND_RESP"}`)
			require.ErrorIs(t, ex.OptionsUnsubscribe(t.Context(), conn, subs), websocket.ErrSubscriptionFailure, "OptionsUnsubscribe must report the refused topic")
			assert.Nil(t, ex.Websocket.GetSubscription(eth), "OptionsUnsubscribe should remove the contract whose topic was unsubscribed")
			for _, s := range btc {
				assert.Same(t, s, ex.Websocket.GetSubscription(s), "OptionsUnsubscribe should keep each contract whose topic was refused")
			}
			conn.reply = optionsReply
			require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, btc[:1]), "OptionsUnsubscribe must not error")
			assert.Equal(t, []string{"subscribe " + topics, "unsubscribe " + topics}, sentRequests(t, conn), "OptionsUnsubscribe should keep the refused topic the other contract still holds")
			assert.Same(t, btc[1], ex.Websocket.GetSubscription(btc[1]), "OptionsUnsubscribe should keep the other contract's subscription")
		})
	}

	t.Run("contract subscribed and unsubscribed beside one subscription of two contracts", func(t *testing.T) {
		t.Parallel()
		ex := websocketTestInstance(t)
		conn := &FixtureConnection{reply: optionsReply}
		group := &subscription.Subscription{Channel: subscription.AllTradesChannel, Asset: asset.Options, Pairs: currency.Pairs{
			currency.NewPairWithDelimiter("BTC", "24SEP27-170000-P-USDT", currency.DashDelimiter),
			currency.NewPairWithDelimiter("BTC", "24SEP27-170000-C-USDT", currency.DashDelimiter),
		}}
		single := trades("31DEC27-170000-C-USDT")
		require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, subscription.List{group}), "OptionsSubscribe must not error")
		require.NoError(t, ex.OptionsSubscribe(t.Context(), conn, single), "OptionsSubscribe must not error for another contract")
		require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, single), "OptionsUnsubscribe must not error")
		assert.Equal(t, []string{"subscribe publicTrade.BTC"}, sentRequests(t, conn), "the subscription of two contracts should hold the topic alone")
		assert.Same(t, group, ex.Websocket.GetSubscription(group), "OptionsUnsubscribe should keep the subscription of two contracts")
		require.NoError(t, ex.OptionsUnsubscribe(t.Context(), conn, subscription.List{group}), "OptionsUnsubscribe must not error for the last subscription")
		assert.Equal(t, []string{"subscribe publicTrade.BTC", "unsubscribe publicTrade.BTC"}, sentRequests(t, conn), "OptionsUnsubscribe should unsubscribe the topic with its last subscription")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "OptionsUnsubscribe should remove every subscription")
	})
}
