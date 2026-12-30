package bitfinex

import (
	"runtime"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestWebsocketDataFrameUnmarshalJSON(t *testing.T) {
	t.Parallel()
	exp := wsDataFrame[json.RawMessage]{ChannelID: 7, Data: json.RawMessage(`[1,2]`), Time: types.Time(time.UnixMilli(1792128955839))}
	testTupleDecode(t, "every position", `[7,[1,2],1792128955839]`, exp)
	exp.Time = types.Time{}
	testTupleDecode(t, "an event without its time", `[7,[1,2]]`, exp)
	testTupleRefusesObject[wsDataFrame[json.RawMessage]](t)
	t.Run("a negative channel ID", func(t *testing.T) {
		t.Parallel()
		var f wsDataFrame[json.RawMessage]
		assert.ErrorIs(t, f.UnmarshalJSON([]byte(`[-1,[1],1792128955839]`)), json.ErrTupleElementType, "UnmarshalJSON should refuse a negative channel ID")
	})
}

func TestWebsocketTypedFrameUnmarshalJSON(t *testing.T) {
	t.Parallel()
	exp := wsTypedFrame[json.RawMessage]{ChannelID: 7, Type: "tu", Data: json.RawMessage(`[1,2]`), Time: types.Time(time.UnixMilli(1792128955839))}
	testTupleDecode(t, "every position", `[7,"tu",[1,2],1792128955839]`, exp)
	exp.Time = types.Time{}
	testTupleDecode(t, "an event without its time", `[7,"tu",[1,2]]`, exp)
	testTupleRefusesObject[wsTypedFrame[json.RawMessage]](t)
	t.Run("a negative channel ID", func(t *testing.T) {
		t.Parallel()
		var f wsTypedFrame[json.RawMessage]
		assert.ErrorIs(t, f.UnmarshalJSON([]byte(`[-1,"on",[1],1792128955839]`)), json.ErrTupleElementType, "UnmarshalJSON should refuse a negative channel ID")
	})
}

// stateConnection is a connection reporting itself connected or not
type stateConnection struct {
	websocket.Connection
	connected bool
}

func (c *stateConnection) IsConnected() bool { return c.connected }

// newRegistryConnections returns two open connections, whose channels a registry keeps apart
func newRegistryConnections() (conn, other *stateConnection) {
	return &stateConnection{connected: true}, &stateConnection{connected: true}
}

// confirmChannel records a request for a subscription on a connection, by the channel ID that then confirms it
func confirmChannel(t *testing.T, r *wsChannelRegistry, conn websocket.Connection, channelID uint64, s *subscription.Subscription) {
	t.Helper()
	subID := strconv.FormatUint(channelID, 10)
	r.addPending(subID, conn, s)
	mapped, err := r.confirm(subID, conn, channelID)
	require.NoErrorf(t, err, "confirm must not error for channel %d", channelID)
	require.Truef(t, mapped, "confirm must map channel %d", channelID)
}

// isParked reports whether the connection's channel carrying the subscription itself has been unsubscribed, and not yet
// subscribed again or forgotten
func isParked(r *wsChannelRegistry, conn websocket.Connection, s *subscription.Subscription) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.ContainsFunc(r.parked, func(p wsPendingSubscription) bool { return p.conn == conn && p.sub == s })
}

// newDrainingRegistry returns a registry holding a connection's channels 9 and 10 draining, their subscription
// unsubscribed before Bitfinex confirmed them
func newDrainingRegistry(t *testing.T, conn websocket.Connection) *wsChannelRegistry {
	t.Helper()
	r := newWebsocketChannelRegistry()
	s := fixtureSubscription(t, "ticker:tBTCUSD")
	r.addPending("9", conn, s)
	r.addPending("10", conn, s)
	r.dropPending(conn, s)
	for _, channelID := range []uint64{9, 10} {
		mapped, err := r.confirm(strconv.FormatUint(channelID, 10), conn, channelID)
		require.NoErrorf(t, err, "confirm must not error for channel %d's dropped request", channelID)
		require.Falsef(t, mapped, "confirm must leave channel %d draining", channelID)
	}
	return r
}

// nearSubscriptions returns the subscriptions differing in one respect each from "ticker:tBTCUSD", whose channel and
// requests the registry must keep apart from theirs
func nearSubscriptions(t *testing.T) map[string]*subscription.Subscription {
	t.Helper()
	near := make(map[string]*subscription.Subscription)
	for name, change := range map[string]func(*subscription.Subscription){
		"another channel":  func(s *subscription.Subscription) { s.Channel = subscription.AllTradesChannel },
		"another pair":     func(s *subscription.Subscription) { s.Pairs = currency.Pairs{testETHUSD} },
		"another asset":    func(s *subscription.Subscription) { s.Asset = asset.Margin },
		"another interval": func(s *subscription.Subscription) { s.Interval = kline.OneHour },
		"another length":   func(s *subscription.Subscription) { s.Levels = 25 },
	} {
		near[name] = fixtureSubscription(t, "ticker:tBTCUSD")
		change(near[name])
	}
	return near
}

func TestNewWebsocketChannelRegistry(t *testing.T) {
	t.Parallel()
	assert.Equal(t, &wsChannelRegistry{
		channels: map[wsChannelKey]wsMappedChannel{},
		pending:  map[string]wsPendingSubscription{},
		awaited:  map[string]struct{}{},
		dropped:  map[string]struct{}{},
		draining: map[wsChannelKey]struct{}{},
	}, newWebsocketChannelRegistry(), "newWebsocketChannelRegistry should return a registry holding nothing, ready to record")
}

func TestWebsocketChannelRegistryAddPending(t *testing.T) {
	t.Parallel()
	conn, other := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	s := fixtureSubscription(t, "ticker:tBTCUSD")
	r.addPending("a", conn, s)
	r.addPending("again", conn, s)
	r.addPending("b", other, s)
	require.Len(t, r.pending, 3, "addPending must record each request, a subscription's second included")
	assert.Equal(t, wsPendingSubscription{conn: conn, sub: s}, r.pending["a"], "addPending should record the request's connection and subscription")
	assert.Same(t, s, r.pending["b"].sub, "addPending should record the subscription itself")
	mapped, err := r.confirm("a", conn, 7)
	require.NoError(t, err, "confirm must not error for a request addPending recorded")
	assert.True(t, mapped, "a request addPending recorded should map the channel confirming it")
}

func TestWebsocketChannelRegistryAwait(t *testing.T) {
	t.Parallel()
	conn, _ := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	awaited, other, dropped := fixtureSubscription(t, "ticker:tBTCUSD"), fixtureSubscription(t, "trades:tBTCUSD"), fixtureSubscription(t, "ticker:fUSD")
	r.addPending("9", conn, dropped)
	r.dropPending(conn, dropped)
	r.await("7")
	confirmChannel(t, r, conn, 7, awaited)
	confirmChannel(t, r, conn, 8, other)
	r.markFailed(conn, awaited, 1)
	r.markFailed(conn, other, 2)
	_, _, err := r.renewable(conn, awaited, 1)
	assert.ErrorIs(t, err, errWebsocketChannelAwaited, "await should hold back the renewal of the channel its request maps")
	_, mapped, err := r.renewable(conn, other, 2)
	require.NoError(t, err, "renewable must not error for a request nothing awaits")
	assert.True(t, mapped, "await should leave another request's channel renewable")
	mapped, err = r.confirm("9", conn, 9)
	require.NoError(t, err, "confirm must not error for a dropped request")
	assert.False(t, mapped, "await should leave another request dropped")
}

func TestWebsocketChannelRegistrySettle(t *testing.T) {
	t.Parallel()
	conn, _ := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	settled, awaited, dropped := fixtureSubscription(t, "ticker:tBTCUSD"), fixtureSubscription(t, "trades:tBTCUSD"), fixtureSubscription(t, "ticker:fUSD")
	r.addPending("9", conn, dropped)
	r.dropPending(conn, dropped)
	r.await("7")
	r.await("8")
	confirmChannel(t, r, conn, 7, settled)
	confirmChannel(t, r, conn, 8, awaited)
	r.markFailed(conn, settled, 1)
	r.markFailed(conn, awaited, 2)
	r.settle("7")
	channelID, mapped, err := r.renewable(conn, settled, 1)
	require.NoError(t, err, "renewable must not error once settle forgets the request")
	assert.True(t, mapped, "settle should keep the channel mapped")
	assert.Equal(t, uint64(7), channelID, "settle should leave the channel's ID as it was")
	_, _, err = r.renewable(conn, awaited, 2)
	assert.ErrorIs(t, err, errWebsocketChannelAwaited, "settle should leave another request awaited")
	mapped, err = r.confirm("9", conn, 9)
	require.NoError(t, err, "confirm must not error for a dropped request")
	assert.False(t, mapped, "settle should leave another request dropped")
}

func TestMarkFailed(t *testing.T) {
	t.Parallel()
	conn, other := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	s, equal := fixtureSubscription(t, "ticker:tBTCUSD"), fixtureSubscription(t, "ticker:tBTCUSD")
	r.markFailed(conn, s, 1)
	assert.Empty(t, r.channels, "markFailed should map no channel for a subscription without one")
	confirmChannel(t, r, conn, 7, s)
	confirmChannel(t, r, conn, 8, equal)
	confirmChannel(t, r, other, 7, s)
	for _, resync := range []uint64{2, 3} {
		r.markFailed(conn, s, resync)
		assert.Equalf(t, map[wsChannelKey]wsMappedChannel{
			{conn: conn, id: 7}:  {sub: s, subID: "7", resync: resync},
			{conn: conn, id: 8}:  {sub: equal, subID: "8"},
			{conn: other, id: 7}: {sub: s, subID: "7"},
		}, r.channels, "markFailed should mark the connection's channel carrying the subscription itself for resync %d, and no other", resync)
	}
}

func TestWebsocketChannelRegistryRenewable(t *testing.T) {
	t.Parallel()
	conn, other := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	confirmed := func(subID string, channelID uint64) *subscription.Subscription {
		t.Helper()
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		r.addPending(subID, conn, s)
		_, err := r.confirm(subID, conn, channelID)
		require.NoErrorf(t, err, "confirm must not error for channel %d", channelID)
		return s
	}

	r.await("settled")
	s := confirmed("settled", 7)
	r.markFailed(conn, s, 2)
	_, _, err := r.renewable(conn, s, 1)
	assert.ErrorIs(t, err, errWebsocketChannelAwaited, "renewable should hold back an earlier resync's renewal while the channel's request is awaited")
	_, _, err = r.renewable(conn, s, 2)
	assert.ErrorIs(t, err, errWebsocketChannelAwaited, "renewable should hold back the renewal of a failed channel while its request is awaited")
	r.settle("settled")
	channelID, mapped, err := r.renewable(conn, s, 2)
	require.NoError(t, err, "renewable must not error for a channel whose request has settled")
	assert.True(t, mapped, "renewable should report a settled request's channel mapped")
	assert.Equal(t, uint64(7), channelID, "renewable should return the channel's ID")
	_, _, err = r.renewable(conn, s, 1)
	assert.ErrorIs(t, err, errWebsocketChannelRenewed, "renewable should leave a channel marked for a later resync to that one's renewal")
	_, _, err = r.renewable(other, s, 2)
	assert.ErrorIs(t, err, errWebsocketChannelDropped, "renewable should not renew the channel of another connection")
	// Another renewal of the connection has parked a channel first
	earlier := confirmed("earlier", 6)
	r.markFailed(conn, earlier, 2)
	r.park(conn, 6)
	r.park(conn, 7)
	for name, parked := range map[string]*subscription.Subscription{"parked first": earlier, "parked after another": s} {
		_, mapped, err = r.renewable(conn, parked, 2)
		require.NoErrorf(t, err, "renewable must not error for a channel %s", name)
		assert.Falsef(t, mapped, "renewable should report a channel %s unmapped, to subscribe again", name)
	}
	_, _, err = r.renewable(conn, s, 1)
	assert.ErrorIs(t, err, errWebsocketChannelDropped, "renewable should leave a channel parked for a later resync to that one's renewal")
	_, _, err = r.renewable(other, s, 2)
	assert.ErrorIs(t, err, errWebsocketChannelDropped, "renewable should not subscribe what a renewal parked on another connection")

	r.await("abandoned")
	s = confirmed("abandoned", 8)
	r.markFailed(conn, s, 3)
	_, ok := r.abandon("abandoned")
	require.True(t, ok, "abandon must return the channel")
	_, _, err = r.renewable(conn, s, 3)
	assert.ErrorIs(t, err, errWebsocketChannelDropped, "renewable should drop an abandoned request's channel")
	s = confirmed("abandoned", 9)
	_, _, err = r.renewable(conn, s, 3)
	assert.ErrorIs(t, err, errWebsocketChannelRenewed, "renewable should leave a channel alone whose book has not failed")
	r.markFailed(conn, s, 4)
	_, mapped, err = r.renewable(conn, s, 4)
	require.NoError(t, err, "renewable must not error for a channel mapped since")
	assert.True(t, mapped, "abandon should forget the request it abandons")

	r.await("taken over")
	taken := confirmed("taken over", 10)
	r.markFailed(conn, taken, 5)
	adopter := fixtureSubscription(t, "ticker:tBTCUSD")
	require.True(t, r.adopt(conn, 10, adopter, "adopter"), "adopt must take over a channel carrying an equal subscription")
	_, mapped, err = r.renewable(conn, adopter, 5)
	require.NoError(t, err, "renewable must not error for a channel taken over")
	assert.True(t, mapped, "renewable should follow the request that took a channel over")
}

func TestWebsocketChannelRegistryRemovePending(t *testing.T) {
	t.Parallel()
	conn, _ := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	s := fixtureSubscription(t, "ticker:tBTCUSD")
	r.addPending("refused", conn, s)
	r.addPending("dropped", conn, s)
	r.dropPending(conn, s)
	r.addPending("kept", conn, s)
	r.removePending("refused")
	_, err := r.confirm("refused", conn, 7)
	assert.ErrorIs(t, err, errWebsocketChannelUnknown, "removePending should forget the request")
	assert.Equal(t, map[string]struct{}{"dropped": {}}, r.dropped, "removePending should forget that its own request was dropped, and no other")
	mapped, err := r.confirm("kept", conn, 8)
	require.NoError(t, err, "confirm must not error for a request removePending leaves")
	assert.True(t, mapped, "removePending should leave another request to map its channel")
}

func TestWebsocketChannelRegistryDropPending(t *testing.T) {
	t.Parallel()
	conn, other := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	s, before := fixtureSubscription(t, "ticker:tBTCUSD"), fixtureSubscription(t, "trades:tBTCUSD")
	r.addPending("dropped before", conn, before)
	r.dropPending(conn, before)
	r.addPending("same", conn, s)
	r.addPending("equal", conn, fixtureSubscription(t, "ticker:tBTCUSD"))
	r.addPending("another", conn, fixtureSubscription(t, "ticker:fUSD"))
	r.addPending("other connection", other, s)
	r.dropPending(conn, s)
	// The requests share the registry, so each is confirmed with a channel ID of its own
	for i, tc := range []struct {
		subID  string
		conn   websocket.Connection
		mapped bool
	}{
		{subID: "dropped before", conn: conn},
		{subID: "same", conn: conn},
		{subID: "equal", conn: conn},
		{subID: "another", conn: conn, mapped: true},
		{subID: "other connection", conn: other, mapped: true},
	} {
		t.Run(tc.subID, func(t *testing.T) {
			t.Parallel()
			channelID := uint64(i) + 7 //nolint:gosec // The index is small
			mapped, err := r.confirm(tc.subID, tc.conn, channelID)
			require.NoErrorf(t, err, "confirm must not error for the %s request", tc.subID)
			assert.Equalf(t, tc.mapped, mapped, "dropPending should drop only the connection's requests for equal subscriptions, checking the %s one", tc.subID)
			assert.Equalf(t, !tc.mapped, r.isDraining(tc.conn, channelID), "the channel of a dropped request should drain, checking the %s one", tc.subID)
		})
	}
}

func TestWebsocketChannelRegistryConfirm(t *testing.T) {
	t.Parallel()
	s := fixtureSubscription(t, "ticker:tBTCUSD")

	t.Run("a request sent", func(t *testing.T) {
		t.Parallel()
		conn, other := newRegistryConnections()
		r := newWebsocketChannelRegistry()
		_, err := r.confirm("a", conn, 7)
		assert.ErrorIs(t, err, errWebsocketChannelUnknown, "confirm should refuse a request never sent")
		r.addPending("a", conn, s)
		_, err = r.confirm("a", other, 7)
		assert.ErrorIs(t, err, errWebsocketChannelUnknown, "confirm should refuse a request sent on another connection")
		mapped, err := r.confirm("a", conn, 7)
		require.NoError(t, err, "confirm must not error for a request sent")
		assert.True(t, mapped, "confirm should report the channel mapped")
		assert.Same(t, s, r.get(conn, 7), "confirm should map the channel to the request's subscription")
		_, err = r.confirm("a", conn, 7)
		assert.ErrorIs(t, err, errWebsocketChannelUnknown, "confirm should forget a request it has confirmed")
	})

	t.Run("a request dropped", func(t *testing.T) {
		t.Parallel()
		conn, _ := newRegistryConnections()
		r := newDrainingRegistry(t, conn)
		assert.Nil(t, r.get(conn, 9), "confirm should not map a dropped request's channel")
		assert.True(t, r.isDraining(conn, 9), "confirm should leave a dropped request's channel draining")
		assert.Empty(t, r.dropped, "confirm should forget that the request was dropped")
	})

	t.Run("a renewal's request", func(t *testing.T) {
		t.Parallel()
		conn, other := newRegistryConnections()
		r := newWebsocketChannelRegistry()
		equal := s.Clone()
		confirmChannel(t, r, conn, 7, s)
		confirmChannel(t, r, conn, 8, equal)
		confirmChannel(t, r, other, 9, s)
		r.markFailed(conn, s, 1)
		r.park(conn, 7)
		r.park(conn, 8)
		r.park(other, 9)
		confirmChannel(t, r, conn, 10, s)
		assert.Same(t, s, r.get(conn, 10), "confirm should map a renewal's channel to the subscription renewed")
		_, _, err := r.renewable(conn, s, 1)
		assert.ErrorIs(t, err, errWebsocketChannelRenewed, "confirm should map a renewal's channel without the mark of the one it replaces")
		assert.False(t, isParked(r, conn, s), "confirm should unpark the subscription it maps a channel to")
		assert.True(t, isParked(r, conn, equal), "confirm should leave an equal subscription parked")
		assert.True(t, isParked(r, other, s), "confirm should leave another connection's subscription parked")
	})
}

func TestWebsocketChannelRegistryAbandon(t *testing.T) {
	t.Parallel()
	ex, conn := newChannelTestExchange(t)
	other, err := ex.Websocket.CreateTestConnection(wsPublicConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	r := newWebsocketChannelRegistry()
	s, awaited := fixtureSubscription(t, "ticker:tBTCUSD"), fixtureSubscription(t, "trades:tBTCUSD")
	r.await("6")
	confirmChannel(t, r, conn, 6, awaited)

	r.addPending("unconfirmed", conn, s)
	_, ok := r.abandon("unconfirmed")
	assert.False(t, ok, "abandon should return no channel for a request Bitfinex has not confirmed")
	_, _, err = r.renewable(conn, awaited, 1)
	assert.ErrorIs(t, err, errWebsocketChannelAwaited, "abandon should leave another request awaited")
	mapped, err := r.confirm("unconfirmed", conn, 7)
	require.NoError(t, err, "confirm must not error for an abandoned request")
	assert.False(t, mapped, "confirm should not map the channel of an abandoned request")
	assert.True(t, r.isDraining(conn, 7), "the channel of an abandoned request should drain")

	r.addPending("confirmed", conn, s)
	_, err = r.confirm("confirmed", conn, 8)
	require.NoError(t, err, "confirm must not error")
	r.addPending("other connection", other, s)
	_, err = r.confirm("other connection", other, 8)
	require.NoError(t, err, "confirm must not error")
	channelID, ok := r.abandon("confirmed")
	assert.True(t, ok, "abandon should return the channel its request's confirmation mapped")
	assert.Equal(t, uint64(8), channelID, "abandon should return the channel's ID")
	assert.Nil(t, r.get(conn, 8), "abandon should stop mapping the channel")
	assert.True(t, r.isDraining(conn, 8), "the abandoned channel should drain")
	assert.Same(t, s, r.get(other, 8), "abandon should leave another connection's channel")

	r.addPending("taken over", conn, s)
	_, err = r.confirm("taken over", conn, 9)
	require.NoError(t, err, "confirm must not error")
	equal := fixtureSubscription(t, "ticker:tBTCUSD")
	require.True(t, r.adopt(conn, 9, equal, "adopter"), "adopt must take over a channel carrying an equal subscription")
	_, ok = r.abandon("taken over")
	assert.False(t, ok, "abandon should leave a channel another request has taken over")
	assert.Same(t, equal, r.get(conn, 9), "the request that took the channel over should keep it")

	_, ok = r.abandon("unknown")
	assert.False(t, ok, "abandon should return no channel for an unknown request")
}

func TestWebsocketChannelRegistryIsDraining(t *testing.T) {
	t.Parallel()
	ex, conn := newChannelTestExchange(t)
	other, err := ex.Websocket.CreateTestConnection(wsPublicConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	r := newDrainingRegistry(t, conn)
	assert.True(t, r.isDraining(conn, 9), "isDraining should report a channel whose request was dropped before Bitfinex confirmed it")
	assert.True(t, r.isDraining(conn, 9), "isDraining should leave the channel it reports draining")
	assert.True(t, r.isDraining(conn, 10), "isDraining should report each draining channel")
	assert.False(t, r.isDraining(conn, 11), "isDraining should not report another channel")
	assert.False(t, r.isDraining(other, 9), "isDraining should keep each connection's channels apart")
	assert.Nil(t, r.get(conn, 9), "a draining channel should carry no subscription")
}

func TestWebsocketChannelRegistryDrained(t *testing.T) {
	t.Parallel()
	ex, conn := newChannelTestExchange(t)
	other, err := ex.Websocket.CreateTestConnection(wsPublicConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	r := newDrainingRegistry(t, conn)
	assert.False(t, r.drained(other, 9), "drained should keep each connection's channels apart")
	assert.True(t, r.drained(conn, 9), "drained should report a draining channel Bitfinex has unsubscribed")
	assert.False(t, r.isDraining(conn, 9), "drained should forget the channel")
	assert.True(t, r.isDraining(conn, 10), "drained should leave another channel draining")
	assert.False(t, r.drained(conn, 9), "drained should not report a channel it has forgotten")
}

func TestWebsocketChannelRegistryAdopt(t *testing.T) {
	t.Parallel()
	ex, conn := newChannelTestExchange(t)
	other, err := ex.Websocket.CreateTestConnection(wsPublicConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	r := newWebsocketChannelRegistry()
	confirm := func(subID string, c websocket.Connection, channelID uint64, s *subscription.Subscription) {
		t.Helper()
		r.addPending(subID, c, s)
		_, err := r.confirm(subID, c, channelID)
		require.NoErrorf(t, err, "confirm must not error for channel %d", channelID)
	}
	carried := fixtureSubscription(t, "ticker:tBTCUSD")
	confirm("carried", conn, 7, carried)
	r.markFailed(conn, carried, 2)
	// A renewal parks its subscription until Bitfinex confirms the channel carrying it
	renewed, equal := fixtureSubscription(t, "ticker:tBTCUSD"), fixtureSubscription(t, "ticker:tBTCUSD")
	confirm("renewal", conn, 8, renewed)
	r.markFailed(conn, renewed, 1)
	r.park(conn, 8)
	confirm("other renewal", other, 8, renewed)
	r.park(other, 8)
	confirm("equal renewal", conn, 10, equal)
	r.park(conn, 10)

	assert.False(t, r.adopt(conn, 9, renewed, "adopter"), "adopt should refuse a channel the connection has not confirmed")
	assert.False(t, r.adopt(other, 7, renewed, "adopter"), "adopt should keep each connection's channels apart")
	assert.True(t, isParked(r, conn, renewed), "adopt should leave a subscription parked when it adopts no channel")
	assert.True(t, r.adopt(conn, 7, renewed, "adopter"), "adopt should take over a channel carrying an equal subscription")
	assert.Same(t, renewed, r.get(conn, 7), "adopt should map the channel to the subscription adopting it")
	_, mapped, err := r.renewable(conn, renewed, 2)
	assert.NoError(t, err, "adopt should keep the mark of a channel whose book has failed")
	assert.True(t, mapped, "a channel adopted should be renewed for the resync its book started before")
	assert.False(t, isParked(r, conn, renewed), "adopt should unpark the subscription it maps")
	assert.True(t, isParked(r, conn, equal), "adopt should leave an equal subscription parked")
	assert.True(t, isParked(r, other, renewed), "adopt should leave another connection's parked subscription")
	_, ok := r.abandon("carried")
	assert.False(t, ok, "adopt should take the channel from the request that mapped it")
	id, ok := r.abandon("adopter")
	assert.True(t, ok, "adopt should map the channel for the request adopting it")
	assert.Equal(t, uint64(7), id, "adopt should keep the channel's ID")

	for name, s := range nearSubscriptions(t) {
		t.Run("a channel carrying "+name, func(t *testing.T) {
			t.Parallel()
			conn, _ := newRegistryConnections()
			r := newWebsocketChannelRegistry()
			carried := fixtureSubscription(t, "ticker:tBTCUSD")
			confirmChannel(t, r, conn, 7, carried)
			assert.Falsef(t, r.adopt(conn, 7, s, "adopter"), "adopt should refuse the channel for a subscription to %s", name)
			assert.Same(t, carried, r.get(conn, 7), "adopt should leave a channel it refuses to the subscription it carries")
		})
	}
}

func TestWebsocketChannelRegistryGet(t *testing.T) {
	t.Parallel()
	conn, other := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	s := fixtureSubscription(t, "ticker:tBTCUSD")
	confirmChannel(t, r, conn, 7, s)
	assert.Same(t, s, r.get(conn, 7), "get should return the subscription a channel carries")
	assert.Nil(t, r.get(conn, 8), "get should return nothing for a channel never confirmed")
	assert.Nil(t, r.get(other, 7), "get should keep each connection's channels apart")
}

func TestWebsocketChannelRegistryIDOf(t *testing.T) {
	t.Parallel()
	conn, other := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	confirmChannel(t, r, conn, 7, fixtureSubscription(t, "ticker:tBTCUSD"))
	confirmChannel(t, r, conn, 8, fixtureSubscription(t, "trades:fUSD"))
	elsewhere := fixtureSubscription(t, "ticker:fUSD")
	confirmChannel(t, r, other, 9, elsewhere)
	id, ok := r.idOf(conn, fixtureSubscription(t, "ticker:tBTCUSD"))
	assert.True(t, ok, "idOf should find a channel carrying an equal subscription")
	assert.Equal(t, uint64(7), id, "idOf should return the ID of the channel carrying the subscription")
	_, ok = r.idOf(conn, elsewhere)
	assert.False(t, ok, "idOf should keep each connection's channels apart")
	for name, s := range nearSubscriptions(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, ok := r.idOf(conn, s)
			assert.Falsef(t, ok, "idOf should find no channel for a subscription to %s", name)
		})
	}
}

func TestWebsocketChannelRegistryWithBooks(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	_, conn := newChannelTestExchange(t)
	open, closed := &stateConnection{Connection: conn, connected: true}, &stateConnection{Connection: conn}
	r := newWebsocketChannelRegistry()
	book, fundingBook := fixtureSubscription(t, "book:tBTCUSD:R0"), fixtureSubscription(t, "book:fUSD:P0")
	for _, c := range []struct {
		conn      websocket.Connection
		sub       *subscription.Subscription
		channelID uint64
	}{
		{open, book, 1},
		{open, fixtureSubscription(t, "ticker:tBTCUSD"), 2},
		{closed, fixtureSubscription(t, "book:tETHUSD:P0"), 3},
		{open, fundingBook, 5},
	} {
		subID := strconv.FormatUint(c.channelID, 10)
		r.addPending(subID, c.conn, c.sub)
		_, err := r.confirm(subID, c.conn, c.channelID)
		require.NoErrorf(t, err, "confirm must not error for channel %d", c.channelID)
	}
	r.addPending("late", open, fixtureSubscription(t, "book:tETHUSD:P0"))
	confirmed := make(chan error, 1)
	r.withBooks(func(books []*subscription.Subscription) {
		assert.ElementsMatch(t, []*subscription.Subscription{book, fundingBook}, books, "withBooks should give the order books of open connections")
		go func() {
			_, err := r.confirm("late", open, 4)
			confirmed <- err
		}()
		// A writer waiting for the registry turns new readers away, which shows the confirmation waiting
		require.Eventually(t, func() bool {
			if len(confirmed) != 0 {
				return true
			}
			if r.mu.TryRLock() {
				r.mu.RUnlock()
				return false
			}
			return true
		}, 10*time.Second, time.Millisecond, "confirm must wait for the registry or map its channel")
		assert.Empty(t, confirmed, "withBooks should hold back mapping a channel until it returns")
	})
	select {
	case err := <-confirmed:
		assert.NoError(t, err, "confirm should not error once withBooks returns")
	case <-time.After(10 * time.Second):
		require.Fail(t, "a channel must be mapped once withBooks returns")
	}
}

// TestWebsocketStateLocks runs each method of the types the websocket's goroutines share beside every method of its
// type, for the race detector to report one that takes no lock. Each list's order gives most methods something to do
func TestWebsocketStateLocks(t *testing.T) {
	t.Parallel()
	conn, other := newRegistryConnections()
	s, creds := fixtureSubscription(t, "book:tBTCUSD:R0"), &accounts.Credentials{Key: "a"}
	k := key.PairAsset{Base: currency.BTC.Item, Quote: currency.USD.Item, Asset: asset.Spot}
	var login accountLogin
	calcs, ids, resyncs, channels := newWebsocketWalletCalcs(), newWebsocketFundingBookIDs(), newWebsocketBookResync(), newWebsocketChannelRegistry()
	for name, calls := range map[string][]func(){
		"logins": {
			func() { _ = login.start(other, creds) },
			func() { _ = login.start(conn, creds) },
			func() { login.finish(conn, true) },
			func() { login.open() },
			func() { login.credentials(conn) },
			func() { _, _ = login.connection(creds) },
			func() { login.end(conn, true) },
		},
		"calc requests": {
			func() { calcs.request([]string{"wallet_exchange_BTC"}) },
			func() { calcs.done("wallet_exchange_BTC") },
			calcs.reset,
		},
		"funding level IDs": {
			func() { ids.load(k, orderbook.Levels{{Price: 0.0002, Period: 30}}) },
			func() { _, _ = ids.id(k, 0.0003, 30, false) },
			func() { _, _ = ids.id(k, 0.0003, 30, true) },
			func() { _, _ = ids.id(k, 0.0004, 30, false) },
			func() { _, _ = ids.id(k, 0.0004, 30, true) },
		},
		"book resyncs": {
			func() { resyncs.start(k) },
			func() { resyncs.pending(k) },
			func() { resyncs.abandon(k, 1) },
			func() { resyncs.finish(k) },
		},
		"channels": {
			func() { channels.addPending("1", conn, s) },
			func() { channels.await("1") },
			func() { _, _ = channels.confirm("1", conn, 7) },
			func() { channels.settle("1") },
			func() { channels.markFailed(conn, s, 1) },
			func() { _, _, _ = channels.renewable(conn, s, 1) },
			func() { channels.adopt(conn, 7, s, "2") },
			func() { channels.get(conn, 7) },
			func() { channels.idOf(conn, s) },
			func() { channels.withBooks(func([]*subscription.Subscription) {}) },
			func() { channels.park(conn, 7) },
			func() { channels.unpark(conn, s) },
			func() { channels.remove(conn, 7) },
			func() { channels.addPending("3", conn, s) },
			func() { channels.dropPending(conn, s) },
			func() { _, _ = channels.confirm("3", conn, 8) },
			func() { channels.isDraining(conn, 8) },
			func() { channels.drained(conn, 8) },
			func() { channels.abandon("1") },
			func() { channels.removePending("1") },
			channels.pruneClosed,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, call := range calls {
				var done atomic.Bool
				go func() {
					defer done.Store(true)
					for range 50 {
						for _, f := range calls {
							f()
							runtime.Gosched()
						}
					}
				}()
				// Repeating the call until the others are done has the race detector see it beside each of them
				for !done.Load() {
					call()
					runtime.Gosched()
				}
			}
		})
	}
}

func TestWebsocketChannelRegistryRemove(t *testing.T) {
	t.Parallel()
	conn, other := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	s, equal := fixtureSubscription(t, "ticker:tBTCUSD"), fixtureSubscription(t, "ticker:tBTCUSD")
	confirmChannel(t, r, conn, 7, s)
	confirmChannel(t, r, conn, 8, s)
	confirmChannel(t, r, conn, 9, equal)
	confirmChannel(t, r, other, 7, s)
	r.park(conn, 9)
	r.remove(conn, 7)
	assert.Nil(t, r.get(conn, 7), "remove should forget the channel")
	assert.Same(t, s, r.get(conn, 8), "remove should leave the connection's other channels")
	assert.Same(t, s, r.get(other, 7), "remove should leave another connection's channel")
	assert.False(t, isParked(r, conn, s), "remove should keep no subscription for a renewal")
	assert.True(t, isParked(r, conn, equal), "remove should leave an equal subscription parked for its renewal")
}

func TestWebsocketChannelRegistryPark(t *testing.T) {
	t.Parallel()
	conn, other := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	s, another := fixtureSubscription(t, "ticker:tBTCUSD"), nearSubscriptions(t)["another pair"]
	confirmChannel(t, r, conn, 7, s)
	confirmChannel(t, r, conn, 9, another)
	confirmChannel(t, r, other, 7, s)
	r.markFailed(conn, s, 1)
	r.park(conn, 8)
	assert.Empty(t, r.parked, "park should keep nothing for a channel carrying no subscription")
	r.park(conn, 7)
	r.park(conn, 9)
	assert.Nil(t, r.get(conn, 7), "park should forget the channel")
	assert.Equal(t, []wsPendingSubscription{{conn: conn, sub: s, resync: 1}, {conn: conn, sub: another}}, r.parked, "park should keep each channel's subscription, and the resync whose renewal it awaits")
	assert.Same(t, s, r.get(other, 7), "park should leave another connection's channel")
}

func TestWebsocketChannelRegistryUnpark(t *testing.T) {
	t.Parallel()
	conn, other := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	s, equal, another := fixtureSubscription(t, "ticker:tBTCUSD"), fixtureSubscription(t, "ticker:tBTCUSD"), nearSubscriptions(t)["another pair"]
	confirmChannel(t, r, conn, 7, s)
	confirmChannel(t, r, conn, 8, equal)
	confirmChannel(t, r, conn, 9, another)
	confirmChannel(t, r, other, 10, s)
	r.park(conn, 7)
	r.park(conn, 8)
	r.park(conn, 9)
	r.park(other, 10)
	r.unpark(conn, s)
	assert.Equal(t, []wsPendingSubscription{{conn: conn, sub: another}, {conn: other, sub: s}}, r.parked, "unpark should forget only the connection's subscriptions equal to the one given")
}

func TestParkedMatch(t *testing.T) {
	t.Parallel()
	conn, other := newRegistryConnections()
	match := parkedMatch(conn, fixtureSubscription(t, "ticker:tBTCUSD"))
	assert.True(t, match(wsPendingSubscription{conn: conn, sub: fixtureSubscription(t, "ticker:tBTCUSD")}), "parkedMatch should match an equal subscription")
	assert.False(t, match(wsPendingSubscription{conn: other, sub: fixtureSubscription(t, "ticker:tBTCUSD")}), "parkedMatch should not match an equal subscription of another connection")
	for name, s := range nearSubscriptions(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Falsef(t, match(wsPendingSubscription{conn: conn, sub: s}), "parkedMatch should not match a subscription to %s", name)
		})
	}
}

func TestWebsocketChannelRegistryPruneClosed(t *testing.T) {
	t.Parallel()
	open, closing := newRegistryConnections()
	r := newWebsocketChannelRegistry()
	s, dropped := fixtureSubscription(t, "ticker:tBTCUSD"), fixtureSubscription(t, "trades:tBTCUSD")
	// Each connection gives the registry one of everything it holds for a connection
	for _, conn := range []*stateConnection{open, closing} {
		confirmChannel(t, r, conn, 7, s)
		confirmChannel(t, r, conn, 8, s)
		r.park(conn, 8)
		suffix := " " + strconv.FormatBool(conn == open)
		r.addPending("draining"+suffix, conn, dropped)
		r.addPending("dropped"+suffix, conn, dropped)
		r.dropPending(conn, dropped)
		_, err := r.confirm("draining"+suffix, conn, 9)
		require.NoError(t, err, "confirm must not error for a dropped request")
		r.addPending("pending"+suffix, conn, s)
		r.await("pending" + suffix)
	}
	closing.connected = false
	r.pruneClosed()
	assert.Equal(t, &wsChannelRegistry{
		channels: map[wsChannelKey]wsMappedChannel{{conn: open, id: 7}: {sub: s, subID: "7"}},
		pending:  map[string]wsPendingSubscription{"dropped true": {conn: open, sub: dropped}, "pending true": {conn: open, sub: s}},
		// Its subscriber abandons a closed connection's request, once its wait fails
		awaited:  map[string]struct{}{"pending true": {}, "pending false": {}},
		parked:   []wsPendingSubscription{{conn: open, sub: s}},
		dropped:  map[string]struct{}{"dropped true": {}},
		draining: map[wsChannelKey]struct{}{{conn: open, id: 9}: {}},
	}, r, "pruneClosed should forget the closed connection's channels and requests, but not that a subscriber awaits one, and nothing held for the open connection")
	assert.Same(t, s, r.get(open, 7), "pruneClosed should keep the subscription itself an open connection's channel carries")
}

func TestWebsocketSharedChannelsSet(t *testing.T) {
	t.Parallel()
	var w wsSharedChannels
	first, second := fixtureSubscription(t, "ticker:tBTCUSD"), fixtureSubscription(t, "trades:tBTCUSD")
	assert.Empty(t, w.set(map[string]*subscription.Subscription{"first": first, "second": second}), "set should return no subscription the first time")
	again := second.Clone()
	assert.Equal(t, []*subscription.Subscription{first}, w.set(map[string]*subscription.Subscription{"second": again}), "set should return the subscription whose channel margin no longer shares")
	assert.Empty(t, w.set(map[string]*subscription.Subscription{"second": again}), "set should return no subscription while the channels stay shared")
	dropped := w.set(map[string]*subscription.Subscription{"first": first})
	require.Len(t, dropped, 1, "set must return the subscription whose channel another shared one replaces")
	assert.Same(t, again, dropped[0], "set should return the subscription it last held for the channel")
	assert.Empty(t, w.set(map[string]*subscription.Subscription{"first": first, "second": second}), "set should return no subscription for a channel margin shares as well")
	assert.ElementsMatch(t, []*subscription.Subscription{first, second}, w.set(nil), "set should return every subscription once no channel is shared")
	assert.Empty(t, w.set(nil), "set should return no subscription once no channel was shared")
}

func TestWebsocketSharedChannelsCarriesMargin(t *testing.T) {
	t.Parallel()
	var w wsSharedChannels
	spot := fixtureSubscription(t, "ticker:tBTCUSD")
	spot.QualifiedChannel = "shared"
	assert.False(t, w.carriesMargin(spot), "carriesMargin should report no shared channel before any is set")
	w.set(map[string]*subscription.Subscription{"shared": spot})
	assert.True(t, w.carriesMargin(spot), "carriesMargin should report a spot subscription whose channel margin shares")
	assert.True(t, w.carriesMargin(spot.Clone()), "carriesMargin should match a channel by its request")
	alone := spot.Clone()
	alone.QualifiedChannel = "alone"
	assert.False(t, w.carriesMargin(alone), "carriesMargin should not report a spot subscription whose channel margin does not share")
	for _, a := range []asset.Item{asset.Margin, asset.MarginFunding, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			other := spot.Clone()
			other.Asset = a
			assert.Falsef(t, w.carriesMargin(other), "carriesMargin should not report %s's own subscription", a)
		})
	}
}

func TestBalanceInfoUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `[4131.85,4130.5]`, BalanceInfo{AssetsUnderManagement: 4131.85, NetAssetsUnderManagement: 4130.5})
	testTupleRefusesObject[BalanceInfo](t)
	t.Run("an object over balance info", func(t *testing.T) {
		t.Parallel()
		var got BalanceInfo
		require.NoError(t, got.UnmarshalJSON([]byte(`[4131.85,4130.5]`)), "UnmarshalJSON must not error")
		assert.ErrorIs(t, got.UnmarshalJSON([]byte(`{}`)), json.ErrTupleNotArray, "UnmarshalJSON should refuse an object over balance info it decoded")
	})
}

func TestWebsocketNotificationSignature(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		notification string
		exp          string
	}{
		{name: "a new order by its client order ID", notification: `[1575287438515,"on-req",null,null,[1185815098,null,1575287436979,"tETHUSD"],null,"SUCCESS",""]`, exp: "on-req:1575287436979"},
		{name: "an order update by its ID", notification: `[1575287438515,"ou-req",null,null,[1185815100,null,1575289350475],null,"SUCCESS",""]`, exp: "ou-req:1185815100"},
		{name: "an order cancellation by its ID", notification: `[1575287438515,"oc-req",null,null,[1185815100],null,"SUCCESS",""]`, exp: "oc-req:1185815100"},
		{name: "a funding offer cancellation by its ID", notification: `[1575287438515,"foc-req",null,null,[41238934,"fUST"],null,"SUCCESS",""]`, exp: "foc-req:41238934"},
		{name: "a new funding offer by its type", notification: `[1575287438515,"fon-req",null,null,[41238934],null,"SUCCESS",""]`, exp: wsFundingOfferNewRequest},
		{name: "a multiple order cancellation by its type", notification: `[1575287438515,"oc_multi-req",null,null,[],null,"SUCCESS",""]`, exp: wsOrderCancelMultiRequest},
		{name: "a failed new order without a client order ID", notification: `[1575287438515,"on-req",null,null,[null,null,null],null,"ERROR",""]`, exp: ""},
		{name: "a price alert answering no request", notification: `[1575287438515,"uca",null,null,["k","price"],null,"SUCCESS",""]`, exp: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var n Notification[json.RawMessage]
			require.NoErrorf(t, n.UnmarshalJSON([]byte(tc.notification)), "UnmarshalJSON must not error for %s", tc.notification)
			assert.Equalf(t, tc.exp, wsNotificationSignature(&n), "wsNotificationSignature should match %s with its request", tc.notification)
		})
	}
}

func TestWebsocketInputSignature(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "on-req:77", wsInputSignature(wsOrderNewRequest, "77"), "wsInputSignature should name the notification's type and the ID it carries")
}
