package subscription

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

// TestListExpand exercises the Expand entry point of the manager boundary type
func TestListExpand(t *testing.T) {
	t.Parallel()

	e := newMockEx()
	e.tpl = "subscriptions.tmpl"

	x, err := List{{Channel: "single-channel"}}.Expand(e)
	require.NoError(t, err, "Expand must not error")
	require.Equal(t, 1, x.Len(), "a mono-channel template must expand to one subscription")
	assert.Equal(t, "single-channel", x.List()[0].QualifiedChannel, "Expand should qualify the channel")

	t.Run("copies an expanded list", func(t *testing.T) {
		t.Parallel()
		s := &Subscription{Channel: "single-channel", QualifiedChannel: "single-channel", Key: "custom-key"}
		got, err := List{s}.Expand(e)
		require.NoError(t, err, "Expand must not error on an expanded list")
		require.Equal(t, 1, got.Len(), "Expand must keep the subscription")
		assert.NotSame(t, s, got.List()[0], "Expand should not return the caller's subscription")
		assert.Equal(t, "custom-key", got.List()[0].Key, "Expand should keep the key")
	})

	t.Run("rejects a duplicated instance", func(t *testing.T) {
		t.Parallel()
		s := &Subscription{Channel: "single-channel", QualifiedChannel: "single-channel"}
		_, err := List{s, s}.Expand(e)
		assert.ErrorIs(t, err, ErrNotExpanded, "Expand should reject a duplicated instance")
	})

	// A template which fans out to one subscription per enabled pair must report the expanded count
	x, err = List{{Channel: "expand-pairs", Asset: asset.All, Levels: 1}}.Expand(e)
	require.NoError(t, err, "Expand must not error on a fan-out template")
	require.Greater(t, x.Len(), 1, "template fan-out must be visible after expansion")
	for _, s := range x.List() {
		assert.NotEmpty(t, s.QualifiedChannel, "every expanded subscription should be qualified")
	}

	_, err = List{nil}.Expand(e)
	require.ErrorIs(t, err, common.ErrNilPointer, "Expand must reject a nil entry")
	_, err = List{{Channel: "ticker"}, nil}.Expand(e)
	require.ErrorIs(t, err, common.ErrNilPointer, "Expand must reject a nil entry")
}

// TestNewExpandedList ensures the boundary invariant is enforced at construction
func TestNewExpandedList(t *testing.T) {
	t.Parallel()

	s := &Subscription{Channel: "ticker", QualifiedChannel: "ticker-spot"}
	x, err := NewExpandedList(List{s})
	require.NoError(t, err, "a fully qualified list must be accepted")
	require.Equal(t, 1, x.Len(), "a fully qualified list must keep its subscription")
	assert.Same(t, s, x.List()[0], "validation should not replace subscription instances")

	_, err = NewExpandedList(List{{Channel: "ticker"}})
	assert.ErrorIs(t, err, ErrNotExpanded, "an unexpanded template should be rejected")

	_, err = NewExpandedList(List{nil})
	assert.ErrorIs(t, err, common.ErrNilPointer, "a nil entry should be rejected")

	_, err = NewExpandedList(List{s, s})
	assert.ErrorIs(t, err, ErrNotExpanded, "a duplicated instance should be rejected")

	x, err = NewExpandedList(List{})
	require.NoError(t, err, "an empty list must be accepted")
	assert.True(t, x.Empty(), "an empty list should report Empty")
	assert.Empty(t, x.Strings(), "an empty list should have no strings")
}

// TestExpandedListFilter ensures filtering only drops entries and keeps identity
func TestExpandedListFilter(t *testing.T) {
	t.Parallel()

	a := &Subscription{Channel: "a", QualifiedChannel: "a"}
	b := &Subscription{Channel: "b", QualifiedChannel: "b"}
	x, err := NewExpandedList(List{a, b})
	require.NoError(t, err)

	f := x.Filter(func(s *Subscription) bool { return s != b })
	require.Equal(t, 1, f.Len(), "filter must drop excluded subscriptions")
	assert.Same(t, a, f.List()[0], "filter should retain the instance of kept subscriptions")
	assert.Equal(t, 2, x.Len(), "filter should not mutate the source list")
}

// TestExpandedListList ensures List hands back the underlying list, as reconciliation needs the same instances
func TestExpandedListList(t *testing.T) {
	t.Parallel()

	assert.Empty(t, ExpandedList{}.List(), "a zero ExpandedList should hold no subscriptions")

	l := List{
		{Channel: TickerChannel, QualifiedChannel: "spot.ticker"},
		{Channel: MyOrdersChannel, QualifiedChannel: "spot.orders", Authenticated: true},
		{Channel: OrderbookChannel, QualifiedChannel: "spot.orderbook"},
	}
	got := ExpandedList{list: l[:len(l)-1]}.List()
	require.Len(t, got, len(l)-1, "List must return the list's subscriptions and nothing beyond them")
	assert.Same(t, &l[0], &got[0], "List should return the underlying slice without copying it")
	for i := range got {
		assert.Samef(t, l[i], got[i], "List should return subscription %d itself", i)
	}
}

// TestExpandedListLen ensures Len counts subscriptions, the unit connection capacity is counted in
func TestExpandedListLen(t *testing.T) {
	t.Parallel()

	twoPairs := &Subscription{QualifiedChannel: "spot.ticker"}
	twoPairs.AddPairs(btcusdtPair, ethusdcPair)
	for _, tc := range []struct {
		name string
		list List
		want int
	}{
		{name: "zero value", want: 0},
		{name: "empty list with spare capacity", list: make(List, 0, 4), want: 0},
		{name: "one subscription for two pairs", list: List{twoPairs}, want: 1},
		{name: "two subscriptions to one channel", list: List{{QualifiedChannel: "spot.ticker"}, {QualifiedChannel: "spot.ticker"}}, want: 2},
		{name: "private subscription", list: List{{QualifiedChannel: "spot.orders", Authenticated: true}}, want: 1},
		{name: "spare capacity", list: append(make(List, 0, 8), twoPairs, &Subscription{QualifiedChannel: "spot.orderbook"}, &Subscription{QualifiedChannel: "spot.candles"}), want: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, ExpandedList{list: tc.list}.Len(), "Len should count every subscription once")
		})
	}
}

func TestExpandedListEmpty(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		list List
		want bool
	}{
		{name: "zero value", want: true},
		{name: "empty list with spare capacity", list: make(List, 0, 4), want: true},
		{name: "one subscription", list: List{{QualifiedChannel: "spot.ticker"}}, want: false},
		{name: "private subscription", list: List{{QualifiedChannel: "spot.orders", Authenticated: true}}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, ExpandedList{list: tc.list}.Empty(), "Empty should report whether the list holds no subscriptions")
		})
	}
}

func TestExpandedListStrings(t *testing.T) {
	t.Parallel()

	assert.Empty(t, ExpandedList{}.Strings(), "a zero ExpandedList should have no strings")

	l := List{
		{Channel: TickerChannel, Asset: asset.Spot, QualifiedChannel: "spot.ticker"},
		{Key: 42, Channel: CandlesChannel, Asset: asset.Spot, QualifiedChannel: "spot.candles"},
		{Channel: MyOrdersChannel, Asset: asset.Spot, QualifiedChannel: "spot.orders", Authenticated: true},
		{Channel: TickerChannel, Asset: asset.Spot, QualifiedChannel: "spot.ticker"},
		{Channel: OrderbookChannel, Asset: asset.Spot, QualifiedChannel: "spot.orderbook"},
	}
	exp := []string{"42: candles spot ", "myOrders spot ", "ticker spot ", "ticker spot "}
	assert.Equal(t, exp, ExpandedList{list: l[:len(l)-1]}.Strings(), "Strings should return the string of each of the list's subscriptions in sorted order")
}
