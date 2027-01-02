package binance

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

// Derivatives pairs the websocket fixtures use, stored as the config formats store them
var (
	testUSDTMarginedFuturesPair         = currency.NewPairWithDelimiter("BTC", "USDT", currency.UnderscoreDelimiter)
	testUSDTMarginedFuturesDisabledPair = currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
	testCoinMarginedFuturesPair         = currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	testCoinMarginedFuturesDisabledPair = currency.NewPairWithDelimiter("ETHUSD", "PERP", currency.UnderscoreDelimiter)
	testOptionsPair                     = currency.NewPairWithDelimiter("BTC", "261030-85000-C", currency.DashDelimiter)
	testOptionsDisabledPair             = currency.NewPairWithDelimiter("ETH", "261009-2700-C", currency.DashDelimiter)
)

const testListenKey = "pqia91ma19a5s61cv6a81va65sdf19v8a65a1a5s61cv6a81va65sdf19v8a65a1"

// newDerivativesTestExchange returns an exchange named after the test, so tests writing the shared ticker, order book
// and account stores cannot collide. It has one enabled and one disabled pair per derivatives asset, placeholder
// credentials and a trade feed
func newDerivativesTestExchange(tb testing.TB) *Exchange {
	tb.Helper()
	ex := new(Exchange)
	require.NoError(tb, testexch.Setup(ex), "Setup must not error")
	ex.Name = tb.Name()
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	ex.Features.Enabled.TradeFeed = true
	ex.Websocket.Trade.Setup(true, ex.Websocket.DataHandler)
	for a, pairs := range map[asset.Item]currency.Pairs{
		asset.USDTMarginedFutures: {testUSDTMarginedFuturesPair, testUSDTMarginedFuturesDisabledPair},
		asset.CoinMarginedFutures: {testCoinMarginedFuturesPair, testCoinMarginedFuturesDisabledPair},
		asset.Options:             {testOptionsPair, testOptionsDisabledPair},
	} {
		require.NoErrorf(tb, ex.CurrencyPairs.StorePairs(a, pairs, false), "StorePairs must not error for %s available pairs", a)
		require.NoErrorf(tb, ex.CurrencyPairs.StorePairs(a, pairs[:1], true), "StorePairs must not error for %s enabled pairs", a)
	}
	return ex
}

// useTestOrderbookSync replaces the order book synchronisation with one taking its snapshots from fetch, without the
// fetch delay
func useTestOrderbookSync(ex *Exchange, fetch func(context.Context, currency.Pair, asset.Item) (*orderbook.Book, error)) {
	ex.orderbookSync = ex.newOrderbookSync(fetch, 0, 30*time.Second)
}

// fillTrades sets what the trades of an expected order take from the order an event updates, and the order's fee, which
// is its last trade's
func fillTrades(d *order.Detail) {
	for i := range d.Trades {
		trade := &d.Trades[i]
		trade.Exchange, trade.Type, trade.Side, trade.Timestamp = d.Exchange, d.Type, d.Side, d.LastUpdated
		d.Fee = trade.Fee
	}
}

// fixtureFrames returns the frames of a websocket fixture file, one per line
func fixtureFrames(tb testing.TB, path string) [][]byte {
	tb.Helper()
	f, err := os.Open(path)
	require.NoErrorf(tb, err, "Opening fixture %q must not error", path)
	defer func() { assert.NoError(tb, f.Close(), "Closing the fixture should not error") }()
	var frames [][]byte
	s := bufio.NewScanner(f)
	for s.Scan() {
		frames = append(frames, append([]byte(nil), s.Bytes()...))
	}
	require.NoError(tb, s.Err(), "Fixture scanner must not error")
	require.NotEmpty(tb, frames, "Fixture must contain frames")
	return frames
}

// fixtureFrame returns the first frame of a fixture whose stream, or for user data whose event type, matches
func fixtureFrame(tb testing.TB, path, streamOrEvent string) []byte {
	tb.Helper()
	for _, frame := range fixtureFrames(tb, path) {
		streamName, _ := jsonparser.GetString(frame, "stream")
		event, _ := jsonparser.GetString(frame, "data", "e")
		if streamName == streamOrEvent || event == streamOrEvent {
			return frame
		}
	}
	require.Failf(tb, "Fixture frame must exist", "%s has no %q frame", path, streamOrEvent)
	return nil
}

// fixtureFrameData returns the data of fixtureFrame
func fixtureFrameData(tb testing.TB, path, streamOrEvent string) []byte {
	tb.Helper()
	data, _, _, err := jsonparser.Get(fixtureFrame(tb, path, streamOrEvent), "data")
	require.NoError(tb, err, "Fixture frame data must exist")
	return data
}

// relayPauseKey is the context key a relayPauseContext pauses on, registered for FreezeContext, which DataHandler.Send
// calls before it queues a relay
type relayPauseKey struct{}

var registerRelayPauseKey = sync.OnceFunc(func() { common.RegisterContextKey(relayPauseKey{}) })

// relayPauseContext calls pause when asked for relayPauseKey, so a relay sent with it pauses before it is queued
type relayPauseContext struct {
	context.Context //nolint:containedctx // relayPauseContext implements context.Context
	pause           func()
}

// Value calls pause for relayPauseKey, and otherwise returns the parent context's value
func (c *relayPauseContext) Value(key any) any {
	if _, ok := key.(relayPauseKey); ok {
		c.pause()
	}
	return c.Context.Value(key)
}

// relayedPayloads drains what has been relayed so far, leaving out order book depth pointers, which the order book
// tests inspect through the stored books instead
func relayedPayloads(ex *Exchange) []any {
	var got []any
	for {
		select {
		case p := <-ex.Websocket.DataHandler.C:
			if _, ok := p.Data.(*orderbook.Depth); !ok {
				got = append(got, p.Data)
			}
		default:
			return got
		}
	}
}

// relayedOrder drains what has been relayed as relayedPayloads does, and returns the one payload, which must be an order
func relayedOrder(t *testing.T, ex *Exchange) *order.Detail {
	t.Helper()
	payloads := relayedPayloads(ex)
	require.Len(t, payloads, 1, "one payload must be relayed")
	d, ok := payloads[0].(*order.Detail)
	require.True(t, ok, "the payload must be an order")
	return d
}

// testConsumerChangesEvent tests that a handler, which process calls, relays an event and then one payload made from it,
// and is finished with the event by the time it relays it. Otherwise the race detector reports what change writes to the
// event as its consumer
func testConsumerChangesEvent[T any](t *testing.T, ex *Exchange, change func(event *T), process func() error) {
	t.Helper()
	changed := make(chan struct{})
	go func() {
		defer close(changed)
		event, ok := (<-ex.Websocket.DataHandler.C).Data.(*T)
		if ok {
			change(event) // Before any assertion, whose lock would order the change after what the handler has read
		}
		assert.Truef(t, ok, "a %T should be relayed first", event)
	}()
	require.NoError(t, process(), "processing the event must not error")
	waitFor(t, changed, "the event must be relayed")
	assert.Len(t, relayedPayloads(ex), 1, "what the event reports should be relayed after it")
}

// testFullRelay tests that a handler, which process calls, stops at whichever of an event's payloads finds the relay full
// and returns its error. The payloads give the types relayed, in order
func testFullRelay(t *testing.T, ex *Exchange, process func(context.Context) error, payloads ...any) {
	t.Helper()
	registerRelayPauseKey()
	for room, payload := range payloads {
		ex.Websocket.DataHandler = stream.NewRelay(uint(len(payloads)))
		for range payloads[room:] {
			require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "backlog"), "Send must not error")
		}
		var relays int
		err := process(&relayPauseContext{Context: t.Context(), pause: func() { relays++ }})
		assert.EqualErrorf(t, err, fmt.Sprintf("channel buffer is full: failed to relay <%T>", payload), "an event should return an error when its %T finds the relay full, with room for %d of its payloads", payload, room)
		assert.Equalf(t, room+1, relays, "nothing further of an event should be relayed when the relay has room for %d of its payloads", room)
	}
}

// testFramesOnFullRelay tests that handle, one of ex's stream handlers, returns the relay's error for each frame that
// finds the relay full, as that error is the only notice of a dropped event
func testFramesOnFullRelay(t *testing.T, ex *Exchange, frames [][]byte, handle func(context.Context, websocket.Connection, []byte) error) {
	t.Helper()
	ex.Websocket.DataHandler = stream.NewRelay(1)
	require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "backlog"), "Send must not error")
	for _, frame := range frames {
		assert.ErrorContainsf(t, handle(t.Context(), nil, frame), "channel buffer is full", "a full relay should be reported for %s", frame)
	}
}

// relayedBooks drains what has been relayed so far, returning the books of the order book depths in it and the other
// payloads apart. A relayed depth is the stored one, so its book is the stored book as it is now
func relayedBooks(tb testing.TB, ex *Exchange) (books []*orderbook.Book, others []any) {
	tb.Helper()
	for {
		select {
		case p := <-ex.Websocket.DataHandler.C:
			depth, ok := p.Data.(*orderbook.Depth)
			if !ok {
				others = append(others, p.Data)
				continue
			}
			book, err := depth.Retrieve()
			require.NoError(tb, err, "Retrieve must not error for a relayed depth")
			books = append(books, book)
		default:
			return books, others
		}
	}
}

// testUserDataSubscriptionGenerator checks that generate, a derivatives asset's user data subscription generator,
// subscribes the asset's user data stream only with authenticated websocket use, the asset enabled and usable
// credentials, the exchange's or the context's
func testUserDataSubscriptionGenerator(t *testing.T, a asset.Item, generate func(*Exchange, context.Context) (subscription.List, error)) {
	t.Helper()
	for _, tc := range []struct {
		name               string
		authenticated      bool
		assetDisabled      bool
		noCredentials      bool
		contextCredentials bool
		subscribed         bool
	}{
		{name: "authenticated", authenticated: true, subscribed: true},
		{name: "authenticated websocket use off"},
		{name: "asset disabled", authenticated: true, assetDisabled: true},
		{name: "no usable credentials", authenticated: true, noCredentials: true},
		{name: "credentials in the context", authenticated: true, noCredentials: true, contextCredentials: true, subscribed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newDerivativesTestExchange(t)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(tc.authenticated)
			if tc.assetDisabled {
				require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
			}
			if tc.noCredentials {
				ex.SetCredentials(&accounts.Credentials{})
			}
			ctx := t.Context()
			if tc.contextCredentials {
				ctx = accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: "context-key", Secret: "context-secret"})
			}
			subs, err := generate(ex, ctx)
			require.NoErrorf(t, err, "%s user data generation must not error", a)
			if !tc.subscribed {
				assert.Emptyf(t, subs, "%s user data should not be subscribed", a)
				return
			}
			assert.Equalf(t, subscription.List{{Channel: userDataStreamChannel, QualifiedChannel: userDataStreamChannel, Asset: a, Authenticated: true}}, subs, "%s user data should be subscribed as an authenticated subscription", a)
		})
	}
}

func TestFormatToInterval(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		input     string
		expected  kline.Interval
		expectErr bool
	}{
		{name: "one minute", input: "1m", expected: kline.OneMin},
		{name: "three minute", input: "3m", expected: kline.ThreeMin},
		{name: "five minute", input: "5m", expected: kline.FiveMin},
		{name: "fifteen minute", input: "15m", expected: kline.FifteenMin},
		{name: "thirty minute", input: "30m", expected: kline.ThirtyMin},
		{name: "one hour", input: "1h", expected: kline.OneHour},
		{name: "two hour", input: "2h", expected: kline.TwoHour},
		{name: "four hour", input: "4h", expected: kline.FourHour},
		{name: "six hour", input: "6h", expected: kline.SixHour},
		{name: "eight hour", input: "8h", expected: kline.EightHour},
		{name: "twelve hour", input: "12h", expected: kline.TwelveHour},
		{name: "one day", input: "1d", expected: kline.OneDay},
		{name: "three day", input: "3d", expected: kline.ThreeDay},
		{name: "one week", input: "1w", expected: kline.OneWeek},
		{name: "one month", input: "1M", expected: kline.OneMonth},
		{name: "invalid empty", input: "", expected: 0, expectErr: true},
		{name: "invalid casing", input: "1H", expected: 0, expectErr: true},
		{name: "invalid value", input: "10m", expected: 0, expectErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := formatToInterval(tc.input)
			if tc.expectErr {
				assert.ErrorIs(t, err, kline.ErrInvalidInterval, "formatToInterval should reject the interval")
				assert.Zero(t, got, "formatToInterval should return no interval")
				return
			}
			assert.NoError(t, err, "formatToInterval should not error")
			assert.Equal(t, tc.expected, got, "formatToInterval should return the interval")
		})
	}
}
