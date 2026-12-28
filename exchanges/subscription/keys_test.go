package subscription

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
)

// DummyKey is a test key type that ensures that cross compatible keys can be used
// It will panic if Match() is called
type DummyKey struct {
	*Subscription
	detonator testing.TB
}

var _ MatchableKey = DummyKey{} // Enforce DummyKey must implement MatchableKey

// GetSubscription returns the underlying subscription
func (k DummyKey) GetSubscription() *Subscription {
	return k.Subscription
}

// Match implements MatchableKey
func (k DummyKey) Match(_ MatchableKey) bool {
	k.detonator.Fatal("DummyKey Match should never be called")
	return false
}

// TestExactKeyMatch exercises ExactKey.Match
func TestExactKeyMatch(t *testing.T) {
	t.Parallel()

	key := &ExactKey{&Subscription{Channel: TickerChannel}}
	try := &DummyKey{&Subscription{Channel: OrderbookChannel}, t}

	require.False(t, key.Match(nil), "Match on a nil must return false")
	require.False(t, key.Match(try), "Gate 1: Match must reject a bad Channel")
	try.Channel = TickerChannel
	require.True(t, key.Match(try), "Gate 1: Match must accept a good Channel")
	key.Asset = asset.Spot
	require.False(t, key.Match(try), "Gate 2: Match must reject a bad Asset")
	try.Asset = asset.Spot
	require.True(t, key.Match(try), "Gate 2: Match must accept a good Asset")
	key.Pairs = currency.Pairs{btcusdtPair}
	require.False(t, key.Match(try), "Gate 3: Match must reject B empty Pairs when key has Pairs")
	try.Pairs = currency.Pairs{btcusdtPair}
	key.Pairs = nil
	require.False(t, key.Match(try), "Gate 3: Match must reject B has Pairs when key has empty Pairs")
	key.Pairs = currency.Pairs{btcusdtPair}
	require.True(t, key.Match(try), "Gate 3: Match must accept matching pairs")
	key.Pairs = currency.Pairs{ethusdcPair}
	require.False(t, key.Match(try), "Gate 3: Match must reject when key.Pairs not matching")
	try.Pairs = currency.Pairs{btcusdtPair, ethusdcPair}
	require.False(t, key.Match(try), "Gate 3: Match must reject when key.Pairs is only a subset")
	key.Pairs = currency.Pairs{ethusdcPair, btcusdtPair}
	require.True(t, key.Match(try), "Gate 3: Match accept when Pairs match in different order")
	key.Levels = 4
	require.False(t, key.Match(try), "Gate 4: Match must reject a bad Level")
	try.Levels = 4
	require.True(t, key.Match(try), "Gate 4: Match must accept a good Level")
	key.Interval = kline.FiveMin
	require.False(t, key.Match(try), "Gate 5: Match must reject a bad Interval")
	try.Interval = kline.FiveMin
	require.True(t, key.Match(try), "Gate 5: Match must accept a good Interval")
}

// TestExactKeyString exercises ExactKey.String
func TestExactKeyString(t *testing.T) {
	t.Parallel()
	key := &ExactKey{}
	assert.Equal(t, "Uninitialised ExactKey", key.String())
	key = &ExactKey{&Subscription{Asset: asset.Spot, Channel: TickerChannel, Pairs: currency.Pairs{ethusdcPair, btcusdtPair}}}
	assert.Equal(t, "ticker spot ETH/USDC,BTC/USDT", key.String())
}

// TestIgnoringPairsKeyMatch exercises IgnoringPairsKey.Match
func TestIgnoringPairsKeyMatch(t *testing.T) {
	t.Parallel()

	key := &IgnoringPairsKey{&Subscription{Channel: TickerChannel, Pairs: currency.Pairs{btcusdtPair}}}
	try := &DummyKey{&Subscription{Channel: OrderbookChannel, Pairs: currency.Pairs{ethusdcPair}}, t}

	require.False(t, key.Match(nil), "Match on a nil must return false")
	require.False(t, key.Match(try), "Gate 1: Match must reject a bad Channel")
	try.Channel = TickerChannel
	require.True(t, key.Match(try), "Gate 1: Match must accept a good Channel")
	key.Asset = asset.Spot
	require.False(t, key.Match(try), "Gate 2: Match must reject a bad Asset")
	try.Asset = asset.Spot
	require.True(t, key.Match(try), "Gate 2: Match must accept a good Asset")
	key.Levels = 4
	require.False(t, key.Match(try), "Gate 3: Match must reject a bad Level")
	try.Levels = 4
	require.True(t, key.Match(try), "Gate 3: Match must accept a good Level")
	key.Interval = kline.FiveMin
	require.False(t, key.Match(try), "Gate 4: Match must reject a bad Interval")
	try.Interval = kline.FiveMin
	require.True(t, key.Match(try), "Gate 4: Match must accept a good Interval")
}

// TestIgnoringPairsKeyString exercises IgnoringPairsKey.String
func TestIgnoringPairsKeyString(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "Uninitialised IgnoringPairsKey", IgnoringPairsKey{}.String())
	key := &IgnoringPairsKey{&Subscription{Asset: asset.Spot, Channel: TickerChannel, Pairs: currency.Pairs{ethusdcPair, btcusdtPair}}}
	assert.Equal(t, "ticker spot", key.String())
}

// TestIgnoringAssetKeyMatch exercises IgnoringAssetKey.Match
func TestIgnoringAssetKeyMatch(t *testing.T) {
	t.Parallel()

	key := &IgnoringAssetKey{&Subscription{Channel: TickerChannel, Asset: asset.Spot}}
	try := &DummyKey{&Subscription{Channel: OrderbookChannel}, t}

	require.False(t, key.Match(nil), "Match on a nil must return false")
	require.False(t, key.Match(try), "Gate 1: Match must reject a bad Channel")
	try.Channel = TickerChannel
	require.True(t, key.Match(try), "Gate 1: Match must accept a good Channel")
	key.Pairs = currency.Pairs{btcusdtPair}
	require.False(t, key.Match(try), "Gate 2: Match must reject bad Pairs")
	try.Pairs = currency.Pairs{btcusdtPair}
	require.True(t, key.Match(try), "Gate 2: Match must accept a good Pairs")
	key.Levels = 4
	require.False(t, key.Match(try), "Gate 3: Match must reject a bad Level")
	try.Levels = 4
	require.True(t, key.Match(try), "Gate 3: Match must accept a good Level")
	key.Interval = kline.FiveMin
	require.False(t, key.Match(try), "Gate 4: Match must reject a bad Interval")
	try.Interval = kline.FiveMin
	require.True(t, key.Match(try), "Gate 4: Match must accept a good Interval")
}

// TestIgnoringAssetKeyString exercises IgnoringAssetKey.String
func TestIgnoringAssetKeyString(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "Uninitialised IgnoringAssetKey", IgnoringAssetKey{}.String())
	key := &IgnoringAssetKey{&Subscription{Asset: asset.Spot, Channel: TickerChannel, Pairs: currency.Pairs{ethusdcPair, btcusdtPair}}}
	assert.Equal(t, "ticker [ETHUSDC BTCUSDT]", key.String())
}

// TestGetSubscription exercises GetSubscription
func TestGetSubscription(t *testing.T) {
	t.Parallel()
	s := &Subscription{Asset: asset.Spot}
	assert.Same(t, s, ExactKey{s}.GetSubscription(), "ExactKey.GetSubscription Must return a pointer to the subscription")
	assert.Same(t, s, IgnoringPairsKey{s}.GetSubscription(), "IgnorePairKeys.GetSubscription Must return a pointer to the subscription")
}

func TestMustChannelKey(t *testing.T) {
	t.Parallel()
	require.Panics(t, func() { MustChannelKey("") }, "no channel string must panic")
	key := MustChannelKey(TickerChannel)
	assert.Equal(t, TickerChannel, key.Subscription.Channel)
}

func TestChannelKeyMatch(t *testing.T) {
	t.Parallel()
	key := ChannelKey{&Subscription{Channel: TickerChannel}}
	try := &DummyKey{&Subscription{Channel: OrderbookChannel}, t}

	require.Panics(t, func() { key.Match(nil) }, "Match on a nil must panic")
	require.False(t, key.Match(try), "Match must reject a different channel")
	try.Channel = TickerChannel
	assert.True(t, key.Match(try), "Match should accept an identical channel")
}

func TestChannelKeyGetSubscription(t *testing.T) {
	t.Parallel()
	key := ChannelKey{&Subscription{Channel: TickerChannel}}
	assert.Same(t, key.Subscription, key.GetSubscription(), "GetSubscription should return the underlying subscription")
}

func TestQualifiedKeyMatch(t *testing.T) {
	t.Parallel()
	priceIndex := func() *Subscription {
		return &Subscription{Channel: "price_index", Params: map[string]any{"index_name": "btc_usd"}, QualifiedChannel: "deribit_price_index.btc_usd"}
	}
	for _, tc := range []struct {
		name string
		key  MatchableKey
		exp  bool
	}{
		{"the same qualified channel", QualifiedKey{&Subscription{QualifiedChannel: "deribit_price_index.btc_usd"}}, true},
		{"the same qualified channel under another type of key", &DummyKey{&Subscription{QualifiedChannel: "deribit_price_index.btc_usd"}, t}, true},
		{"the same qualified channel, whatever else the subscription names", &ExactKey{&Subscription{Enabled: true, Channel: TickerChannel, Params: map[string]any{"index_name": "eth_usd"}, Asset: asset.Margin, Authenticated: true, Pairs: currency.Pairs{btcusdtPair}, Interval: kline.HundredMilliseconds, Levels: 10, QualifiedChannel: "deribit_price_index.btc_usd"}}, true},
		{"a channel differing by a parameter", QualifiedKey{&Subscription{Channel: "price_index", Params: map[string]any{"index_name": "btc_usd"}, QualifiedChannel: "deribit_price_index.eth_usd"}}, false},
		{"a qualified channel differing only in case", &ExactKey{&Subscription{QualifiedChannel: "deribit_price_index.BTC_USD"}}, false},
		{"a subscription without a qualified channel", &ExactKey{&Subscription{Channel: "price_index", Params: map[string]any{"index_name": "btc_usd"}}}, false},
		{"a nil key", nil, false},
		{"a nil pointer to a key", (*ExactKey)(nil), false},
		{"a key without a subscription", QualifiedKey{}, false},
		{"another type of key without a subscription", &ExactKey{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k := QualifiedKey{priceIndex()}
			assert.Equal(t, tc.exp, k.Match(tc.key), "Match should report whether a key's subscription has the key's qualified channel")
			assert.Equal(t, priceIndex(), k.Subscription, "Match should leave the key's subscription unchanged")
		})
	}

	for _, tc := range []struct {
		name string
		a, b string
	}{
		{"an index whose name extends another's", "deribit_price_index.btc_usd", "deribit_price_index.btc_usdc"},
		{"an index's channel and the index's name", "deribit_price_index.btc_usd", "btc_usd"},
		{"a ticker whose name extends another's", "ticker.BTC_USD", "ticker.BTC_USDT"},
		{"two cases of one ticker", "ticker.BTC_USD", "ticker.btc_usd"},
		{"a ticker and the same padded with a space", "ticker.BTC_USD", "ticker.BTC_USD "},
		{"the public trades and the account's", "trades.BTC-PERPETUAL.100ms", "user.trades.BTC-PERPETUAL.100ms"},
		{"two instruments' books", "book.BTC-PERPETUAL.100ms", "book.ETH-PERPETUAL.100ms"},
		{"two rates of one book", "book.BTC-PERPETUAL.100ms", "book.BTC-PERPETUAL.agg2"},
		{"two depths of one book", "book.BTC-PERPETUAL.none.10.100ms", "book.BTC-PERPETUAL.none.20.100ms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, b := QualifiedKey{&Subscription{QualifiedChannel: tc.a}}, QualifiedKey{&Subscription{QualifiedChannel: tc.b}}
			assert.Falsef(t, a.Match(b), "Match should not match %s to %s", tc.a, tc.b)
			assert.Falsef(t, b.Match(a), "Match should not match %s to %s", tc.b, tc.a)
		})
	}

	t.Run("a held subscription and the channel received for it", func(t *testing.T) {
		t.Parallel()
		held := func() *Subscription {
			return &Subscription{Enabled: true, Channel: OrderbookChannel, Pairs: currency.Pairs{btcusdtPair}, Asset: asset.Futures, Params: map[string]any{"group": "none"}, Interval: kline.HundredMilliseconds, QualifiedChannel: "book.BTC-PERPETUAL.100ms", state: SubscribedState}
		}
		received := func() *Subscription { return &Subscription{QualifiedChannel: "book.BTC-PERPETUAL.100ms"} }
		h, r := held(), received()
		assert.True(t, QualifiedKey{r}.Match(QualifiedKey{h}), "Match should match a received channel to the subscription held for it")
		assert.True(t, QualifiedKey{h}.Match(QualifiedKey{r}), "Match should match a held subscription to the channel received for it")
		assert.Equal(t, held(), h, "Match should leave the held subscription unchanged")
		assert.Equal(t, received(), r, "Match should leave the received channel's subscription unchanged")
	})

	t.Run("a key without a subscription of its own", func(t *testing.T) {
		t.Parallel()
		assert.False(t, QualifiedKey{}.Match(QualifiedKey{&Subscription{}}), "Match should match nothing to a key without a subscription")
		assert.False(t, QualifiedKey{}.Match(QualifiedKey{}), "Match should not match two keys without a subscription")
	})

	t.Run("subscriptions held in a store", func(t *testing.T) {
		t.Parallel()
		store := NewStore()
		ticker := &Subscription{Channel: TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{btcusdtPair}, QualifiedChannel: "ticker.BTC_USD"}
		btc := priceIndex()
		eth := &Subscription{Channel: "price_index", Params: map[string]any{"index_name": "eth_usd"}, QualifiedChannel: "deribit_price_index.eth_usd"}
		unqualified := &Subscription{Channel: "price_index"}
		for _, s := range []*Subscription{btc, eth, unqualified} {
			s.SetKey(QualifiedKey{s})
		}
		for _, s := range []*Subscription{ticker, btc, eth, unqualified} {
			require.NoErrorf(t, store.Add(s), "Add must not error for %s", s)
			assert.Samef(t, s, store.Get(QualifiedKey{&Subscription{QualifiedChannel: s.QualifiedChannel}}), "a store should find %s by its qualified channel", s)
		}
		assert.Nil(t, store.Get(QualifiedKey{&Subscription{QualifiedChannel: "ticker.ETH_USD"}}), "a store should find no subscription without the key's qualified channel")
		again := priceIndex()
		again.SetKey(QualifiedKey{again})
		assert.ErrorIs(t, store.Add(again), ErrDuplicate, "a store should hold a qualified channel once")
		require.NoError(t, store.Remove(btc), "Remove must not error")
		require.NoError(t, store.Remove(unqualified), "Remove must not error for a subscription without a qualified channel")
		assert.ElementsMatch(t, List{ticker, eth}, store.List(), "a store should remove only the subscriptions named")
	})
}

func TestQualifiedKeyGetSubscription(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sub  func() *Subscription
	}{
		{"an index's subscription", func() *Subscription {
			return &Subscription{Channel: "price_index", Params: map[string]any{"index_name": "btc_usd"}, QualifiedChannel: "deribit_price_index.btc_usd"}
		}},
		{"a book's subscription, which names its pair", func() *Subscription {
			return &Subscription{Channel: OrderbookChannel, Pairs: currency.Pairs{btcusdtPair}, Asset: asset.Futures, Interval: kline.HundredMilliseconds, QualifiedChannel: "book.BTC-PERPETUAL.100ms"}
		}},
		{"the account's trades, held by the store", func() *Subscription {
			return &Subscription{Enabled: true, Channel: MyTradesChannel, Authenticated: true, QualifiedChannel: "user.trades.BTC-PERPETUAL.100ms", state: SubscribedState}
		}},
		{"a subscription naming only its qualified channel", func() *Subscription { return &Subscription{QualifiedChannel: "ticker.BTC_USD"} }},
		{"a subscription without a qualified channel", func() *Subscription { return &Subscription{Channel: "price_index"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := tc.sub()
			assert.Same(t, s, QualifiedKey{s}.GetSubscription(), "GetSubscription should return the key's subscription")
			assert.Equal(t, tc.sub(), s, "GetSubscription should leave the subscription unchanged")
		})
	}

	t.Run("a key without a subscription", func(t *testing.T) {
		t.Parallel()
		assert.Nil(t, QualifiedKey{}.GetSubscription(), "GetSubscription should return no subscription for a key without one")
	})
}

func TestQualifiedKeyGetQualifiedChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sub  func() *Subscription
		exp  string
	}{
		{"an index", func() *Subscription {
			return &Subscription{Channel: "price_index", Params: map[string]any{"index_name": "btc_usd"}, QualifiedChannel: "deribit_price_index.btc_usd"}
		}, "deribit_price_index.btc_usd"},
		{"the account's trades", func() *Subscription {
			return &Subscription{Channel: MyTradesChannel, Authenticated: true, QualifiedChannel: "user.trades.BTC-PERPETUAL.100ms"}
		}, "user.trades.BTC-PERPETUAL.100ms"},
		{"a channel named by its qualified channel alone", func() *Subscription { return &Subscription{QualifiedChannel: "ticker.BTC_USD"} }, "ticker.BTC_USD"},
		{"a channel padded with a space, kept as given", func() *Subscription { return &Subscription{QualifiedChannel: "ticker.BTC_USD "} }, "ticker.BTC_USD "},
		{"a subscription without a qualified channel", func() *Subscription { return &Subscription{Channel: "price_index"} }, ""},
		{"a key without a subscription", func() *Subscription { return nil }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := tc.sub()
			assert.Equal(t, tc.exp, QualifiedKey{s}.GetQualifiedChannel(), "GetQualifiedChannel should return the subscription's qualified channel")
			assert.Equal(t, tc.sub(), s, "GetQualifiedChannel should leave the subscription unchanged")
		})
	}
}

func TestQualifiedKeyString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sub  func() *Subscription
		exp  string
	}{
		{"an index", func() *Subscription {
			return &Subscription{Channel: "price_index", Params: map[string]any{"index_name": "btc_usd"}, QualifiedChannel: "deribit_price_index.btc_usd"}
		}, "deribit_price_index.btc_usd"},
		{"an instrument's book, named by its qualified channel alone", func() *Subscription { return &Subscription{QualifiedChannel: "book.BTC-PERPETUAL.100ms"} }, "book.BTC-PERPETUAL.100ms"},
		{"a ticker", func() *Subscription { return &Subscription{QualifiedChannel: "ticker.BTC_USD"} }, "ticker.BTC_USD"},
		{"a channel padded with a space, kept as given", func() *Subscription { return &Subscription{QualifiedChannel: "ticker.BTC_USD "} }, "ticker.BTC_USD "},
		{"the account's trades", func() *Subscription {
			return &Subscription{Channel: MyTradesChannel, Authenticated: true, QualifiedChannel: "user.trades.BTC-PERPETUAL.100ms"}
		}, "user.trades.BTC-PERPETUAL.100ms"},
		{"a subscription without a qualified channel", func() *Subscription { return &Subscription{Channel: "price_index"} }, ""},
		{"a key without a subscription", func() *Subscription { return nil }, "Uninitialised QualifiedKey"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := tc.sub()
			assert.Equal(t, tc.exp, QualifiedKey{s}.String(), "String should return the subscription's qualified channel")
			assert.Equal(t, tc.sub(), s, "String should leave the subscription unchanged")
		})
	}
}
