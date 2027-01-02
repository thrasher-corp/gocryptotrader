package bitfinex

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/config/versions"
	migration "github.com/thrasher-corp/gocryptotrader/config/versions/v25"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/nonce"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/configversion"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/logtest"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
)

// wsFixture holds a websocket fixture: the subscribed event confirming each recorded channel, and the channel's
// frames, under its fixture key
type wsFixture struct {
	subscribed map[string][]byte
	frames     map[string][][]byte
}

// wsPublicFixture holds testdata/wsPublic.jsonl, trimmed from live recordings of Bitfinex's public channels: each
// channel's subscribed event, labelled with its fixture key as its subscription ID, then its frames, each book's up to
// a checksum of the book they leave
var wsPublicFixture = sync.OnceValues(func() (*wsFixture, error) {
	f, err := os.Open("testdata/wsPublic.jsonl")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fixture := &wsFixture{subscribed: map[string][]byte{}, frames: map[string][][]byte{}}
	keys := map[int64]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		frame := bytes.Clone(s.Bytes())
		if frame[0] == '[' {
			channelID, err := jsonparser.GetInt(frame, "[0]")
			if err != nil {
				return nil, err
			}
			fixture.frames[keys[channelID]] = append(fixture.frames[keys[channelID]], frame)
			continue
		}
		if event, _ := jsonparser.GetString(frame, "event"); event != "subscribed" {
			continue
		}
		key, err := jsonparser.GetString(frame, "subId")
		if err != nil {
			return nil, err
		}
		channelID, err := jsonparser.GetInt(frame, "chanId")
		if err != nil {
			return nil, err
		}
		keys[channelID] = key
		fixture.subscribed[key] = frame
	}
	return fixture, s.Err()
})

var (
	testFundingUSD = currency.Pair{Base: currency.USD}
	testFundingBTC = currency.Pair{Base: currency.BTC}
	testETHUSD     = currency.NewPair(currency.ETH, currency.USD)
)

// fixtureSubscription returns the subscription carrying a recorded channel
func fixtureSubscription(tb testing.TB, fixtureKey string) *subscription.Subscription {
	tb.Helper()
	switch fixtureKey {
	case "ticker:tBTCUSD":
		return &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}}
	case "ticker:fUSD":
		return &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.MarginFunding, Pairs: currency.Pairs{testFundingUSD}}
	case "trades:tBTCUSD":
		return &subscription.Subscription{Channel: subscription.AllTradesChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}}
	case "trades:fUSD":
		return &subscription.Subscription{Channel: subscription.AllTradesChannel, Asset: asset.MarginFunding, Pairs: currency.Pairs{testFundingUSD}}
	case "candles:trade:1m:tBTCUSD":
		return &subscription.Subscription{Channel: subscription.CandlesChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}, Interval: kline.OneMin}
	case "candles:trade:1m:fUSD:p30":
		return &subscription.Subscription{Channel: subscription.CandlesChannel, Asset: asset.MarginFunding, Pairs: currency.Pairs{testFundingUSD}, Interval: kline.OneMin, Params: map[string]any{CandlesPeriodKey: "p30"}}
	case "book:tBTCUSD:R0":
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}, Levels: 25, Params: map[string]any{"prec": "R0"}}
	case "book:tETHUSD:P0":
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{testETHUSD}, Levels: 25, Params: map[string]any{"prec": "P0"}}
	case "book:fUSD:P0", "book:fUSD:R0", "book:fUSD:P2":
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.MarginFunding, Pairs: currency.Pairs{testFundingUSD}, Levels: 25, Params: map[string]any{"prec": fixtureKey[len(fixtureKey)-2:]}}
	case "status:deriv:tBTCF0:USTF0":
		return &subscription.Subscription{Channel: wsStatusChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{testDerivativePair}}
	}
	require.Failf(tb, "Fixture channel must be known", "%s has no subscription", fixtureKey)
	return nil
}

// enabledFixtureSubscriptions returns the subscriptions carrying recorded channels, enabled as a config's are
func enabledFixtureSubscriptions(tb testing.TB, fixtureKeys ...string) subscription.List {
	tb.Helper()
	subs := make(subscription.List, len(fixtureKeys))
	for i, fixtureKey := range fixtureKeys {
		subs[i] = fixtureSubscription(tb, fixtureKey)
		subs[i].Enabled = true
	}
	return subs
}

// conflictingFixtureBooks returns two different order books of one pair, for which GCT refuses the whole list, so a flush
// of them fails once it has come to the account connection
func conflictingFixtureBooks(tb testing.TB) subscription.List {
	tb.Helper()
	subs := enabledFixtureSubscriptions(tb, "book:tBTCUSD:R0", "book:tBTCUSD:R0")
	subs[0].Levels = 100
	return subs
}

// expandedBook returns an order book subscription with its request written out, as an expanded list's are
func expandedBook(t *testing.T, a asset.Item, p currency.Pair, levels int, prec string) *subscription.Subscription {
	t.Helper()
	symbol, err := symbolFor(a, p)
	require.NoErrorf(t, err, "symbolFor must not error for %s %s", a, p)
	return &subscription.Subscription{
		Channel: subscription.OrderbookChannel, Asset: a, Pairs: currency.Pairs{p}, Levels: levels, Params: map[string]any{"prec": prec},
		QualifiedChannel: `{"channel":"book","len":"` + strconv.Itoa(levels) + `","prec":"` + prec + `","symbol":"` + symbol + `"}`,
	}
}

// newChannelTestExchange returns an exchange named after the test, with the trade feed on, and a public connection that
// is not connected, for handling recorded frames
func newChannelTestExchange(t *testing.T) (*Exchange, websocket.Connection) {
	t.Helper()
	ex := newTestExchange(t)
	ex.Features.Enabled.TradeFeed = true
	ex.Websocket.Trade.Setup(true, ex.Websocket.DataHandler)
	conn, err := ex.Websocket.CreateTestConnection(wsPublicConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	return ex, conn
}

// subscribeFixtureChannel subscribes a recorded channel, as its subscribed event confirmed it, returning its
// subscription
func subscribeFixtureChannel(t *testing.T, ex *Exchange, conn websocket.Connection, fixtureKey string) *subscription.Subscription {
	t.Helper()
	fixture, err := wsPublicFixture()
	require.NoError(t, err, "wsPublicFixture must not error")
	require.Containsf(t, fixture.subscribed, fixtureKey, "the fixture must record channel %s", fixtureKey)
	s := fixtureSubscription(t, fixtureKey)
	ex.wsChannels.addPending(fixtureKey, conn, s)
	t.Cleanup(func() { ex.wsChannels.removePending(fixtureKey) })
	_, err = conn.MatchReturnResponses(t.Context(), wsSubscribeSignature(fixtureKey), 1)
	require.NoError(t, err, "MatchReturnResponses must not error")
	require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, fixture.subscribed[fixtureKey]), "wsHandleData must not error for channel %s's subscribed event", fixtureKey)
	return s
}

// replayFixtureChannel subscribes a recorded channel, then handles its frames, returning the errors handling them
func replayFixtureChannel(t *testing.T, ex *Exchange, conn websocket.Connection, fixtureKey string) []error {
	t.Helper()
	subscribeFixtureChannel(t, ex, conn, fixtureKey)
	fixture, err := wsPublicFixture()
	require.NoError(t, err, "wsPublicFixture must not error")
	var errs []error
	for _, frame := range fixture.frames[fixtureKey] {
		if err := ex.wsHandleData(t.Context(), conn, frame); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// relayRecorder keeps the errors relayed by a connected exchange, draining its data handler from before it connects, as
// a busy feed fills the handler's buffer in seconds
type relayRecorder struct {
	mu   sync.Mutex
	errs []error
}

// relayRecorders holds each connected test exchange's recorder
var relayRecorders sync.Map

// startRelayRecorder drains an exchange's data handler until the test ends
func startRelayRecorder(t *testing.T, ex *Exchange) {
	t.Helper()
	r := new(relayRecorder)
	relayRecorders.Store(ex, r)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case p := <-ex.Websocket.DataHandler.C:
				if err, ok := p.Data.(error); ok {
					r.mu.Lock()
					r.errs = append(r.errs, err)
					r.mu.Unlock()
				}
			case <-done:
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(done)
		relayRecorders.Delete(ex)
	})
}

// recordedErrors returns the errors a connected exchange has relayed
func recordedErrors(t *testing.T, ex *Exchange) []error {
	t.Helper()
	stored, ok := relayRecorders.Load(ex)
	require.True(t, ok, "the exchange must be connected with a relay recorder")
	r, ok := stored.(*relayRecorder)
	require.True(t, ok, "the relay recorder must be stored")
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.errs)
}

// decodeError returns the text of the error decoding data that is not JSON gives, which each JSON implementation words
// its own way
func decodeError(t *testing.T, data string) string {
	t.Helper()
	err := json.Unmarshal([]byte(data), new(any))
	require.Errorf(t, err, "%s must not be JSON", data)
	return err.Error()
}

// matchedResponse returns the one response a request awaiting a match received
func matchedResponse(t *testing.T, responses <-chan websocket.MatchedResponse) []byte {
	t.Helper()
	select {
	case r := <-responses:
		require.NoError(t, r.Err, "the matched response must not error")
		require.Len(t, r.Responses, 1, "one response must be matched")
		return r.Responses[0]
	case <-time.After(10 * time.Second):
		require.Fail(t, "a response must be matched")
		return nil
	}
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

// assertRelaysUnshared checks that the second payload a handler relays stays the same when a receiver changes the first,
// which it may do while the handler still runs. The race detector reports a handler that reads the first once it has
// relayed it. Call it in a synctest bubble, as it waits for the receiver
func assertRelaysUnshared(t *testing.T, ex *Exchange, handle func() error) {
	t.Helper()
	require.NoError(t, handle(), "the handler must not error")
	exp := relayedPayloads(ex)
	require.Len(t, exp, 2, "the handler must relay two payloads")
	go func() {
		select {
		case p := <-ex.Websocket.DataHandler.C:
			switch got := p.Data.(type) {
			case *AccountTradeResponse:
				*got = AccountTradeResponse{}
			case *ticker.Price:
				*got = ticker.Price{}
			case kline.Item:
				for i := range got.Candles { // One by one, as the race detector does not see a slice cleared
					got.Candles[i] = kline.Candle{}
				}
			default:
				assert.Failf(t, "the first payload should be one the receiver changes", "%T", got)
			}
		case <-t.Context().Done():
		}
	}()
	require.NoError(t, handle(), "the handler must not error for a receiver that changes the first payload")
	synctest.Wait()
	assert.Equal(t, exp[1:], relayedPayloads(ex), "the second payload should be the same when a receiver changes the first")
}

// fillRelay replaces an exchange's data handler with a relay already full, returning the error it refuses the next relay
// with, which the stream package does not export
func fillRelay(t *testing.T, ex *Exchange) error {
	t.Helper()
	ex.Websocket.DataHandler = stream.NewRelay(1)
	require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "full"), "the relay must fill")
	errFull := errors.Unwrap(ex.Websocket.DataHandler.Send(t.Context(), "refused"))
	require.Error(t, errFull, "a full relay must refuse the next")
	return errFull
}

// mustPublicFixture returns the public websocket fixture
func mustPublicFixture(t *testing.T) *wsFixture {
	t.Helper()
	fixture, err := wsPublicFixture()
	require.NoError(t, err, "wsPublicFixture must not error")
	return fixture
}

// waitForRenewals waits for the channel renewals an exchange started, failing rather than hanging should one keep
// retrying
func waitForRenewals(t *testing.T, ex *Exchange) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		ex.Websocket.Wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		require.FailNow(t, "channel renewals must end before the deadline")
	}
}

// newUnsetExchange returns an exchange named after the test with only its defaults set, and a configuration to set it up
// with
func newUnsetExchange(t *testing.T) (ex *Exchange, exch *config.Exchange) {
	t.Helper()
	exch = newTestExchange(t).Config
	ex = new(Exchange)
	ex.SetDefaults()
	ex.Name = t.Name()
	return ex, exch
}

func TestSetupWebsocket(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	t.Run("both connections", func(t *testing.T) {
		t.Parallel()
		ex, exch := newUnsetExchange(t)
		exch.WebsocketResponseMaxLimit = 3 * time.Second
		require.NoError(t, ex.setupWebsocket(exch), "setupWebsocket must not error")
		assert.Equal(t, 25, ex.Websocket.MaxSubscriptionsPerConnection, "setupWebsocket should limit each connection to five channels fewer than the 30 Bitfinex allows")
		for filter, u := range map[string]string{wsPublicConnection: publicWebsocketURL, wsAccountConnection: authenticatedWebsocketURL} {
			conn, err := ex.Websocket.CreateTestConnection(filter)
			require.NoErrorf(t, err, "CreateTestConnection must not error for the %s connection", filter)
			assert.Equalf(t, u, conn.GetURL(), "setupWebsocket should set the %s connection up with its endpoint", filter)
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				replies, err := conn.MatchReturnResponses(t.Context(), "unanswered", 1)
				require.NoError(t, err, "MatchReturnResponses must not error")
				assert.ErrorIsf(t, (<-replies).Err, websocket.ErrSignatureTimeout, "the %s connection should give up waiting for a reply", filter)
				assert.Equalf(t, exch.WebsocketResponseMaxLimit, time.Since(start), "setupWebsocket should have the %s connection wait for a reply as long as configured", filter)
			})
		}
		assert.ErrorContains(t, ex.setupWebsocket(exch), "already initialised", "setupWebsocket should refuse a websocket already set up")
	})
	for _, tc := range []struct {
		name          string
		trades, fills bool
	}{
		{name: "the trade feed on", trades: true},
		{name: "the fills feed on", fills: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, exch := newUnsetExchange(t)
			ex.Features.Enabled.TradeFeed, ex.Features.Enabled.FillsFeed = tc.trades, tc.fills
			require.NoError(t, ex.setupWebsocket(exch), "setupWebsocket must not error")
			trades, fills := []trade.Data{{TID: "1"}}, []fill.Data{{ID: "2"}}
			require.NoError(t, ex.Websocket.Trade.Update(false, trades...), "Update must not error for a trade")
			exp := []any{trades}
			if tc.fills {
				exp = []any{fills}
				require.NoError(t, ex.Websocket.Fills.Update(fills...), "Update must not error for a fill with the fills feed on")
			} else {
				assert.ErrorIs(t, ex.Websocket.Fills.Update(fills...), fill.ErrFeedDisabled, "setupWebsocket should leave the fills feed off")
			}
			assert.Equal(t, exp, relayedPayloads(ex), "setupWebsocket should turn on only the feed the exchange has on")
		})
	}
	t.Run("a connection that cannot be set up", func(t *testing.T) {
		t.Parallel()
		ex, exch := newUnsetExchange(t)
		ex.Websocket.TrafficAlert = nil
		assert.ErrorContains(t, ex.setupWebsocket(exch), "traffic alert is nil", "setupWebsocket should report a connection it cannot set up")
	})
	for _, tc := range []struct {
		name      string
		endpoints map[exchange.URL]string
	}{
		{name: "no public endpoint", endpoints: map[exchange.URL]string{exchange.WebsocketPrivate: authenticatedWebsocketURL}},
		{name: "no account endpoint", endpoints: map[exchange.URL]string{exchange.WebsocketSpot: publicWebsocketURL}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, exch := newUnsetExchange(t)
			ex.API.Endpoints = ex.NewEndpoints()
			require.NoError(t, ex.API.Endpoints.SetDefaultEndpoints(tc.endpoints), "SetDefaultEndpoints must not error")
			assert.ErrorIsf(t, ex.setupWebsocket(exch), exchange.ErrEndpointPathNotFound, "setupWebsocket should report %s", tc.name)
		})
	}
	t.Run("a public connection that cannot be dialled", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "refused", http.StatusServiceUnavailable)
		}))
		// The exchange dials with its own dialler, which reaches a listener but not the in-memory network
		server.Start()
		synctest.Test(t, func(t *testing.T) {
			ex := newAccountDialExchange(t)
			ex.Features.Subscriptions = enabledFixtureSubscriptions(t, "ticker:tBTCUSD")
			require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(server.URL, "http")), "SetAllConnectionURLs must not error")
			t.Cleanup(func() {
				assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
				// The connection monitor ends on its next cycle
				time.Sleep(ex.Config.ConnectionMonitorDelay)
			})
			start := time.Now()
			// Without authenticated websocket use, a connect dials the public connection alone
			for _, authenticated := range []bool{false, true, true} {
				ex.Websocket.SetCanUseAuthenticatedEndpoints(authenticated)
				require.ErrorIs(t, ex.Websocket.Connect(t.Context()), gws.ErrBadHandshake, "Connect must fail when the public connection cannot be dialled")
				assert.False(t, ex.wsAccountFailed.Load(), "a public connection that cannot be dialled should not hold the account connection back")
			}
			assert.InDelta(t, 3750*time.Millisecond, time.Since(start), float64(time.Millisecond), "setupWebsocket should space the account connection's dials to four every 15 seconds")
		})
	})
	t.Run("a public connection that a flush cannot dial", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the tests cannot have Bitfinex refuse a connection")
		}
		// The account channel needs no public connection, so the websocket connects with the account's alone
		account := subscription.List{{Enabled: true, Channel: subscription.MyAccountChannel, Authenticated: true, Asset: asset.All}}
		ex, _ := newWebsocketTestExchange(t, account, withRefusedDial(2))
		ex.Features.Subscriptions = enabledFixtureSubscriptions(t, "ticker:tBTCUSD")
		require.ErrorIs(t, ex.Websocket.FlushChannels(t.Context()), gws.ErrBadHandshake, "FlushChannels must fail when the public connection cannot be dialled")
		assert.True(t, ex.wsLogin.open(), "a public connection that cannot be dialled should leave the account logged in")
		assert.False(t, ex.wsAccountFailed.Load(), "a public connection that cannot be dialled should not hold the account connection back")
	})
	t.Run("a login before public subscriptions", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the tests cannot see when Bitfinex answers a login")
		}
		ex := newTestExchange(t)
		var subscribed atomic.Int64
		subscribed.Store(-1)
		connectWebsocketTestExchange(t, ex, enabledFixtureSubscriptions(t, "ticker:tBTCUSD"), withAuthHook(func() {
			subscribed.Store(int64(len(ex.Websocket.GetSubscriptions())))
		}))
		assert.Zero(t, subscribed.Load(), "setupWebsocket should have the account log in before the websocket subscribes to market data")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 2, "setupWebsocket should have the websocket subscribe to the ticker beside the account channel")
	})
	t.Run("a flush once authenticated websocket use is off", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t, enabledFixtureSubscriptions(t, "ticker:tBTCUSD"))
		conn, err := ex.Websocket.GetConnection(wsAccountConnection)
		require.NoError(t, err, "GetConnection must not error")
		// A caller can resubscribe the account channel without its qualified name, which leaves it stored without one
		account := &subscription.Subscription{Channel: subscription.MyAccountChannel, Authenticated: true, Asset: asset.All}
		require.NoError(t, ex.Websocket.ResubscribeFromConnection(t.Context(), conn, subscription.List{account}), "ResubscribeFromConnection must take the account channel without its qualified name")
		stored := ex.Websocket.GetSubscription(account)
		require.NotNil(t, stored, "ResubscribeFromConnection must store the account channel")
		require.Empty(t, stored.QualifiedChannel, "ResubscribeFromConnection must store the account channel without its qualified name")
		require.True(t, ex.wsLogin.open(), "ResubscribeFromConnection must leave the account connection logged in")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error once authenticated websocket use is off")
		assert.False(t, ex.wsLogin.open(), "FlushChannels should leave no account connection logged in once authenticated websocket use is off")
		subs := ex.Websocket.GetSubscriptions()
		require.Len(t, subs, 1, "FlushChannels must forget the account channel alone")
		assert.Equal(t, subscription.TickerChannel, subs[0].Channel, "FlushChannels should leave the public channel subscribed")
	})
	t.Run("books invalidated when the websocket shuts down", func(t *testing.T) {
		t.Parallel()
		ex, venue := newWebsocketTestExchange(t, enabledFixtureSubscriptions(t, "book:tBTCUSD:R0"))
		require.Eventually(t, func() bool {
			_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Spot)
			return err == nil
		}, 30*time.Second, 50*time.Millisecond, "the subscribed book must load")
		venue.closing()
		require.NoError(t, ex.Websocket.Disable(), "Disable must not error")
		if err := ex.Websocket.Shutdown(); err != nil {
			require.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown must only fail when the connection monitor has shut the websocket down first")
		}
		_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "a book should be invalidated once the websocket updating it shuts down")
	})
}

var errRefused = errors.New("refused")

// dialledConnection stands in for a connection that can dial either of Bitfinex's hosts, each refusing its first dials,
// as many as given, at once, and taking its own time to answer the rest, within the dialler's handshake timeout or else
// the manager's default. It records the hosts it dials, and whether a dial replaced a socket that was still open
type dialledConnection struct {
	websocket.Connection
	takes        map[string]time.Duration
	refused      map[string]int
	closeErr     error
	dialled      []string
	open, leaked bool
}

func (c *dialledConnection) Dial(ctx context.Context, dialler *gws.Dialer, _ http.Header, _ url.Values) error {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(dialler.HandshakeTimeout, 45*time.Second))
	defer cancel()
	host := c.GetURL()
	c.dialled = append(c.dialled, host)
	if c.refused[host] > 0 {
		c.refused[host]--
		return errRefused
	}
	select {
	case <-ctx.Done():
	case <-time.After(c.takes[host]):
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.leaked = c.leaked || c.open
	c.open = true
	return nil
}

func (c *dialledConnection) Shutdown() error {
	c.open = false
	return c.closeErr
}

func TestWebsocketConnect(t *testing.T) {
	t.Parallel()
	t.Run("a connection it cannot dial", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		assert.ErrorIs(t, ex.wsConnect(t.Context(), &dialledConnection{Connection: conn, refused: map[string]int{conn.GetURL(): 1}}), errRefused, "wsConnect should report a connection it cannot dial")
		assert.Empty(t, conn.sent, "wsConnect should not configure a connection it could not dial")
	})
	t.Run("an ended context", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		assert.ErrorIs(t, ex.wsConnect(ended, &dialledConnection{Connection: conn}), context.Canceled, "wsConnect should dial with its caller's context")
		assert.Empty(t, conn.sent, "wsConnect should not configure a connection it could not dial")
	})
	t.Run("a connection it dials", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		closed := &stateConnection{Connection: test}
		confirmChannel(t, ex.wsChannels, closed, 3, fixtureSubscription(t, "ticker:tBTCUSD"))
		sent := &scriptedConnection{Connection: test}
		conn := &dialledConnection{Connection: sent}
		require.NoError(t, ex.wsConnect(t.Context(), conn), "wsConnect must not error")
		assert.Len(t, conn.dialled, 1, "wsConnect should dial the connection once")
		// TIMESTAMP 32768 and OB_CHECKSUM 131072, as the docs number them
		assert.Equal(t, []string{`{"event":"conf","flags":163840}`}, sent.sent, "wsConnect should ask for event times and checksums")
		assert.Nil(t, ex.wsChannels.get(closed, 3), "wsConnect should forget the channels of closed connections, whose replacements Bitfinex numbers afresh")
	})
	t.Run("a connection it cannot configure", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &dialledConnection{Connection: &unsendableConnection{scriptedConnection: &scriptedConnection{Connection: test}, errs: []error{errRefused}}}
		assert.ErrorIs(t, ex.wsConnect(t.Context(), conn), errRefused, "wsConnect should report a connection it cannot configure")
	})
}

// newAccountDialExchange returns an exchange named after the test whose account connection dials have a limit of their own,
// as every other exchange shares one, which its dials would use up
func newAccountDialExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	request.WithLimiter(request.RateLimitDefinitions{websocketAccountEPL: request.NewRateLimitWithWeight(15*time.Second, 4, 1)})(ex.Requester)
	return ex
}

func TestWebsocketOpenAccount(t *testing.T) {
	t.Parallel()
	const account, public = authenticatedWebsocketURL, publicWebsocketURL
	conflicting := conflictingFixtureBooks(t)
	invalid := subscription.List{{Enabled: true, Channel: wsStatusChannel, Asset: asset.Spot}}
	for _, tc := range []struct {
		name      string
		connected bool
		limit     time.Duration
		noWait    bool
		spent     bool
		subs      subscription.List
		takes     map[string]time.Duration
		refused   map[string]int
		closeErr  error
		unsent    []error
		dialled   []string
		waited    time.Duration
		errs      []error
		leftOut   bool
	}{
		{name: "a connect", dialled: []string{account}},
		{name: "a connect that waits for its first dial", spent: true, takes: map[string]time.Duration{account: 5 * time.Second}, dialled: []string{account}, waited: 8750 * time.Millisecond},
		{name: "a connect while both hosts refuse dials", refused: map[string]int{account: 1, public: 1}, dialled: []string{account, public}, errs: []error{errRefused}},
		{name: "a connect while the account's host is silent and the public one refuses dials", takes: map[string]time.Duration{account: time.Hour}, refused: map[string]int{public: 1}, dialled: []string{account, public}, waited: 7 * time.Second, errs: []error{errRefused}},
		{name: "a connect whose first dial is refused", refused: map[string]int{account: 1}, dialled: []string{account, public, account}, waited: 3750 * time.Millisecond},
		{name: "a connect that cannot close its dial of the public host", refused: map[string]int{account: 1}, closeErr: io.ErrClosedPipe, dialled: []string{account, public}, errs: []error{io.ErrClosedPipe}},
		{name: "a connect whose last dial is slow", takes: map[string]time.Duration{account: 5 * time.Second}, refused: map[string]int{account: 1}, dialled: []string{account, public, account}, waited: 8750 * time.Millisecond},
		{name: "a connect while the public host is slow", takes: map[string]time.Duration{public: 40 * time.Second}, refused: map[string]int{account: 1}, dialled: []string{account, public, account}, waited: 40 * time.Second},
		{name: "a connect while the account's host refuses dials", refused: map[string]int{account: 2}, dialled: []string{account, public, account}, waited: 3750 * time.Millisecond, errs: []error{errRefused}, leftOut: true},
		{name: "a connect while the account's host is silent", takes: map[string]time.Duration{account: time.Hour}, dialled: []string{account, public, account}, waited: 14 * time.Second, errs: []error{context.DeadlineExceeded}, leftOut: true},
		{name: "a connect with 20 seconds while the account's host is silent", limit: 20 * time.Second, takes: map[string]time.Duration{account: time.Hour}, dialled: []string{account, public, account}, waited: 14 * time.Second, errs: []error{context.DeadlineExceeded}, leftOut: true},
		{name: "a connect that cannot send its configuration at first", unsent: []error{websocket.ErrNotConnected}, dialled: []string{account, public, account}, waited: 3750 * time.Millisecond},
		{name: "a connect whose context has ended", limit: -1, takes: map[string]time.Duration{public: 10 * time.Second}, dialled: []string{account, public}, errs: []error{context.DeadlineExceeded}},
		{name: "a connect without time to wait for its first dial", limit: time.Second, spent: true, errs: []error{context.DeadlineExceeded}},
		{name: "a connect without time to wait for its last dial", limit: time.Second, refused: map[string]int{account: 1}, dialled: []string{account, public}, errs: []error{context.DeadlineExceeded}, leftOut: true},
		{name: "a connect that allows no wait for its last dial", noWait: true, refused: map[string]int{account: 1}, dialled: []string{account, public}, errs: []error{request.ErrDelayNotAllowed}, leftOut: true},
		{name: "a connect whose time runs out during its last dial", limit: 5 * time.Second, takes: map[string]time.Duration{account: 3 * time.Second}, refused: map[string]int{account: 1}, dialled: []string{account, public, account}, waited: 5 * time.Second, errs: []error{context.DeadlineExceeded}, leftOut: true},
		{name: "a connect with a subscription left out", subs: invalid, dialled: []string{account}},
		{name: "a connect with its subscriptions refused as a whole", spent: true, subs: conflicting, errs: []error{websocket.ErrSubscriptionFailure, subscription.ErrExclusiveSubscription}},
		{name: "a flush", connected: true, subs: conflicting, takes: map[string]time.Duration{account: 10 * time.Second}, dialled: []string{account}, waited: 10 * time.Second},
		{name: "a flush while the account's host refuses dials", connected: true, refused: map[string]int{account: 1}, dialled: []string{account}, errs: []error{errRefused}, leftOut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newAccountDialExchange(t)
			ex.API.AuthenticatedWebsocketSupport = false
			if tc.connected {
				connectWebsocketTestExchange(t, ex, nil)
			}
			ex.Features.Subscriptions = tc.subs
			test, err := ex.Websocket.CreateTestConnection(wsAccountConnection)
			require.NoError(t, err, "CreateTestConnection must not error")
			test.SetURL(account)
			synctest.Test(t, func(t *testing.T) {
				sender := &unsendableConnection{scriptedConnection: &scriptedConnection{Connection: test}, errs: append(tc.unsent, nil)}
				conn := &dialledConnection{Connection: sender, takes: tc.takes, refused: tc.refused, closeErr: tc.closeErr}
				ctx := t.Context()
				if tc.limit != 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.limit)
					defer cancel()
				}
				if tc.noWait {
					ctx = request.WithDelayNotAllowed(ctx)
				}
				if tc.spent {
					require.NoError(t, ex.InitiateRateLimit(t.Context(), websocketAccountEPL), "InitiateRateLimit must not error")
				}
				start := time.Now()
				err := ex.wsOpenAccount(ctx, conn, &websocket.ConnectionSetup{URL: public})
				for _, exp := range tc.errs {
					assert.ErrorIs(t, err, exp, "wsOpenAccount should return the error that ends the connect or flush")
				}
				assert.Equal(t, len(tc.errs) == 0, err == nil, "wsOpenAccount should not error otherwise")
				assert.InDelta(t, tc.waited, time.Since(start), float64(time.Millisecond), "wsOpenAccount should take the expected time")
				assert.Equal(t, tc.dialled, conn.dialled, "wsOpenAccount should dial the right hosts in turn")
				assert.Equal(t, len(tc.errs) == 0, conn.open, "wsOpenAccount should leave the account connection open unless it fails")
				assert.Equal(t, conn.open, len(sender.sent) == 1, "wsOpenAccount should configure only the connection it leaves open")
				assert.False(t, conn.leaked, "wsOpenAccount should close a socket before it dials another")
				assert.Equal(t, account, conn.GetURL(), "wsOpenAccount should put the account's address back")
				assert.Equal(t, tc.leftOut, ex.wsAccountFailed.Load(), "wsOpenAccount should have the next connects go without the account connection only when a flush cannot dial it, or a connect the public host answers")
				if tc.connected {
					return
				}
				// With the websocket off, the retry does no more than leave the account connection to the next connect
				require.NoError(t, ex.Websocket.Disable(), "Disable must not error")
				time.Sleep(wsAccountRetryDelay)
				synctest.Wait()
				assert.False(t, ex.wsAccountFailed.Load(), "wsOpenAccount should have the account connection tried again after the retry delay")
			})
		})
	}
	t.Run("a login after a first dial is refused", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the tests cannot have Bitfinex refuse a connection")
		}
		ex, _ := newWebsocketTestExchange(t, enabledFixtureSubscriptions(t, "ticker:tBTCUSD"), withRefusedDial(1))
		assert.True(t, ex.wsLogin.open(), "wsOpenAccount should dial a connection that can log in after a first dial is refused")
		assert.False(t, ex.wsAccountFailed.Load(), "wsOpenAccount should not have a connection its second dial opens tried again")
	})
}

func TestWebsocketConnectAccount(t *testing.T) {
	t.Parallel()
	t.Run("a connection it dials", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		sent := &scriptedConnection{Connection: test}
		conn := &dialledConnection{Connection: sent}
		require.NoError(t, ex.wsConnectAccount(t.Context(), conn), "wsConnectAccount must not error")
		assert.Len(t, conn.dialled, 1, "wsConnectAccount should dial the connection once")
		assert.Len(t, sent.sent, 1, "wsConnectAccount should configure the connection as wsConnect does")
		assert.False(t, ex.wsAccountFailed.Load(), "wsConnectAccount should not have a connection it dials tried again")
	})
	t.Run("an ended context", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		assert.ErrorIs(t, ex.wsConnectAccount(ended, &dialledConnection{Connection: test}), context.Canceled, "wsConnectAccount should dial with its caller's context")
		assert.True(t, ex.wsAccountFailed.Load(), "wsConnectAccount should have the connection tried again when its caller stops waiting")
	})
	t.Run("a connection it cannot dial", func(t *testing.T) {
		t.Parallel()
		var dials atomic.Int32
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/public" {
				if client, err := new(gws.Upgrader).Upgrade(w, r, nil); err == nil {
					_ = client.Close()
				}
				return
			}
			dials.Add(1)
			http.Error(w, "refused", http.StatusTooManyRequests)
		}))
		// The exchange dials with its own dialler, which reaches a listener but not the in-memory network
		server.Start()
		synctest.Test(t, func(t *testing.T) {
			ex := new(Exchange)
			require.NoError(t, testexch.SetupWithConfig(ex, func(c *config.Exchange) {
				// The test receives no traffic, and the websocket must not reconnect for want of it
				c.WebsocketTrafficTimeout = time.Hour
				u := "ws" + strings.TrimPrefix(server.URL, "http")
				c.API.Endpoints = map[string]string{exchange.WebsocketSpot.String(): u + "/public", exchange.WebsocketPrivate.String(): u + "/account"}
			}), "SetupWithConfig must not error")
			require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
			ex.Name = t.Name()
			ex.Features.Subscriptions = nil
			t.Cleanup(func() {
				assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
				// The connection monitor shuts the websocket down and ends on its next cycle
				time.Sleep(ex.Config.ConnectionMonitorDelay)
			})
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			ctx, cancel := context.WithCancel(t.Context())
			require.ErrorIs(t, ex.Websocket.Connect(ctx), gws.ErrBadHandshake, "Connect must fail when the account connection cannot be dialled")
			cancel()
			require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must go without the account connection after a failed dial")
			assert.EqualValues(t, 2, dials.Load(), "Connect should not dial the account connection after two failed dials")
			time.Sleep(wsAccountRetryDelay / 2)
			ex.wsRetryAccount(gws.ErrBadHandshake)
			time.Sleep(wsAccountRetryDelay / 2)
			synctest.Wait()
			assert.EqualValues(t, 3, dials.Load(), "the account connection should be dialled again after the retry delay, though the failed dial's context has ended")
			assert.True(t, ex.Websocket.IsConnected(), "the websocket should stay connected when the account connection cannot be dialled again")
			time.Sleep(wsAccountRetryDelay)
			synctest.Wait()
			assert.EqualValues(t, 4, dials.Load(), "the account connection should be dialled once each retry delay while it cannot be, though another failure came meanwhile")
		})
	})
}

func TestWebsocketRetryAccount(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.NoError(t, ex.Websocket.Disable(), "Disable must not error")
	synctest.Test(t, func(t *testing.T) {
		ex.wsRetryAccount(gws.ErrBadHandshake)
		time.Sleep(wsAccountRetryDelay - time.Nanosecond)
		synctest.Wait()
		assert.True(t, ex.wsAccountFailed.Load(), "wsRetryAccount should leave the account connection out until the retry delay has passed")
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		assert.False(t, ex.wsAccountFailed.Load(), "wsRetryAccount should leave the account connection to the next connect once the retry delay has passed, while the websocket is off")
	})
}

func TestWebsocketReopenAccount(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	if !mockTests {
		t.Skip("the tests cannot have a live login refused")
	}
	t.Run("a connection left without a login", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		// The websocket connects without the account connection, which the flush below opens
		ex.API.AuthenticatedWebsocketSupport = false
		subs := enabledFixtureSubscriptions(t, "ticker:tBTCUSD", "trades:tBTCUSD")
		connectWebsocketTestExchange(t, ex, subs, withRefusedAuthNonces(wsAuthNonceAttempts), withRefusedResubscriptions("trades:tBTCUSD", 2))
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		ex.Features.Subscriptions = subs[:1]
		require.ErrorIs(t, ex.Websocket.FlushChannels(t.Context()), websocket.ErrSubscriptionFailure, "FlushChannels must report the login Bitfinex refuses")
		refused, err := ex.Websocket.GetConnection(wsAccountConnection)
		require.NoError(t, err, "GetConnection must not error")
		require.Nil(t, ex.wsLogin.credentials(refused), "the account connection must have no login")
		// Bitfinex refuses the trades in both flushes, which must open the account connection all the same
		ex.Features.Subscriptions = subs
		ex.wsReopenAccount()
		assert.False(t, ex.wsAccountFailed.Load(), "wsReopenAccount should leave the account connection in once Bitfinex accepts its login")
		conn, err := ex.Websocket.GetConnection(wsAccountConnection)
		require.NoError(t, err, "GetConnection must not error")
		assert.NotSame(t, refused, conn, "wsReopenAccount should replace a connection left without a login")
		assert.True(t, isConnectionClosed(refused), "wsReopenAccount should close the connection it replaces")
		assert.Equal(t, ex.GetDefaultCredentials(), ex.wsLogin.credentials(conn), "wsReopenAccount should log the new connection in")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 2, "wsReopenAccount should leave the ticker subscribed beside the account channel")
		ex.Features.Subscriptions = conflictingFixtureBooks(t)
		ex.wsReopenAccount()
		assert.False(t, ex.wsAccountFailed.Load(), "wsReopenAccount should not try a connection that is logged in again")
	})
	t.Run("flushes that fail once it has logged in", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.API.AuthenticatedWebsocketSupport = false
		connectWebsocketTestExchange(t, ex, enabledFixtureSubscriptions(t, "ticker:tBTCUSD"))
		ex.Features.Subscriptions = conflictingFixtureBooks(t)
		ex.wsReopenAccount()
		assert.False(t, ex.wsAccountFailed.Load(), "wsReopenAccount should not try the account connection again while authenticated websocket use is off")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		ex.wsReopenAccount()
		assert.True(t, ex.wsLogin.open(), "wsReopenAccount should log the account connection in though the flushes then fail")
		assert.False(t, ex.wsAccountFailed.Load(), "wsReopenAccount should not try a connection that has logged in again")
		conn, err := ex.Websocket.GetConnection(wsAccountConnection)
		require.NoError(t, err, "GetConnection must not error")
		require.NoError(t, conn.Shutdown(), "Shutdown must not error")
		ex.wsReopenAccount()
		assert.False(t, ex.wsAccountFailed.Load(), "wsReopenAccount should not hold the account connection back once it has closed, though the flushes fail")
		ex.wsAccountFailed.Store(true)
		// A websocket that is turned off stays connected until the connection monitor's next cycle
		require.NoError(t, ex.Websocket.Disable(), "Disable must not error")
		ex.wsReopenAccount()
		assert.False(t, ex.wsAccountFailed.Load(), "wsReopenAccount should leave the account connection to the next connect once the websocket is turned off")
	})
	t.Run("flushes that leave a subscription out", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.API.AuthenticatedWebsocketSupport = false
		connectWebsocketTestExchange(t, ex, enabledFixtureSubscriptions(t, "ticker:tBTCUSD"))
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		// Candles without an interval, whose request cannot be written
		ex.Features.Subscriptions = enabledFixtureSubscriptions(t, "candles:trade:1m:tBTCUSD")
		ex.Features.Subscriptions[0].Interval = 0
		ex.wsAccountFailed.Store(true)
		ex.wsReopenAccount()
		assert.True(t, ex.wsLogin.open(), "wsReopenAccount should log the account connection in though a subscription cannot be made")
		assert.False(t, ex.wsAccountFailed.Load(), "wsReopenAccount should not leave an account connection that logged in to be tried again")
	})
	t.Run("a websocket that is down", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		synctest.Test(t, func(t *testing.T) {
			ex.wsAccountFailed.Store(true)
			ex.wsReopenAccount()
			require.NoError(t, ex.Websocket.Disable(), "Disable must not error")
			time.Sleep(wsAccountRetryDelay - time.Nanosecond)
			synctest.Wait()
			assert.True(t, ex.wsAccountFailed.Load(), "wsReopenAccount should leave the account connection out of the connects of a websocket that is down until the retry delay has passed")
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			assert.False(t, ex.wsAccountFailed.Load(), "wsReopenAccount should run again after the retry delay, and leave the account connection to the next connect once the websocket is turned off")
		})
	})
	for _, tc := range []struct {
		name    string
		refused int
		// prepare returns the line the next retry should log, or none
		prepare func(*testing.T, *Exchange) string
	}{
		{name: "a login accepted, not logged", prepare: func(*testing.T, *Exchange) string { return "" }},
		{name: "a login refused again, logged once", refused: wsAuthNonceAttempts, prepare: func(*testing.T, *Exchange) string {
			return "websocket account connection failed, trying again in 30s: websocket authentication failed: nonce: small (code 10114)"
		}},
		{name: "an account removed since, logged once", prepare: func(t *testing.T, ex *Exchange) string {
			t.Helper()
			ex.SetCredentials(nil)
			_, err := ex.GetCredentials(t.Context())
			require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "GetCredentials must find no account")
			return "websocket authentication failed, authenticated websocket use is off: " + err.Error()
		}},
		{name: "flushes that fail with the account logged in, logged once", prepare: func(t *testing.T, ex *Exchange) string {
			t.Helper()
			require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
			ex.Features.Subscriptions = conflictingFixtureBooks(t)
			err := ex.Websocket.FlushChannels(t.Context())
			require.ErrorIs(t, err, subscription.ErrExclusiveSubscription, "FlushChannels must fail")
			return "websocket error flushing channels to open the account connection: " + err.Error()
		}},
		{name: "a websocket turned off with the account logged in, not logged", prepare: func(t *testing.T, ex *Exchange) string {
			t.Helper()
			require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
			require.True(t, ex.wsLogin.open(), "the account must be logged in")
			require.NoError(t, ex.Websocket.Disable(), "Disable must not error")
			return ""
		}},
	} {
		// Serial, as the logger is process-wide
		t.Run(tc.name, func(t *testing.T) {
			ex := newTestExchange(t)
			ex.SkipAuthCheck = false
			ex.API.AuthenticatedWebsocketSupport = false
			connectWebsocketTestExchange(t, ex, enabledFixtureSubscriptions(t, "ticker:tBTCUSD"), withRefusedAuthNonces(tc.refused))
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			var exp []logtest.Line
			if line := tc.prepare(t, ex); line != "" {
				exp = []logtest.Line{{Header: "[ERROR]", SubLogger: "EXCHANGE", Message: ex.Name + " " + line}}
			}
			ex.wsAccountFailed.Store(true)
			logged := logtest.Capture(t)
			ex.wsReopenAccount()
			assert.Equal(t, exp, logged(), "wsReopenAccount should log only a failure, once and with its reason")
		})
	}
}

// readLoginReply has the exchange's reader handle Bitfinex's reply to a login on a scripted connection, which returns
// the reply to the request itself, so the reader finds none awaiting it
func readLoginReply(t *testing.T, ex *Exchange, conn websocket.Connection, reply string) {
	t.Helper()
	assert.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(reply)), websocket.ErrSignatureNotMatched, "wsHandleData should find no request awaiting the login's reply")
}

func TestWebsocketSendAuth(t *testing.T) {
	t.Parallel()
	const (
		accepted     = `{"event":"auth","status":"OK","chanId":0}`
		nonceRefused = `{"event":"auth","status":"FAILED","code":10114,"msg":"nonce: small"}`
		keyRefused   = `{"event":"auth","status":"FAILED","code":10100,"msg":"apikey: invalid"}`
	)
	for _, tc := range []struct {
		name    string
		creds   *accounts.Credentials // In the context, over those configured
		replies []string
		waitErr error
		err     error
		message string
	}{
		{name: "an accepted key", replies: []string{accepted}},
		{name: "an accepted key from the context", creds: &accounts.Credentials{Key: "context", Secret: "context-secret"}, replies: []string{accepted}},
		{name: "a nonce accepted on the last attempt", replies: []string{nonceRefused, nonceRefused, accepted}},
		{name: "every nonce refused", replies: []string{nonceRefused, nonceRefused, nonceRefused}, err: errWebsocketAuthentication, message: "nonce: small (code 10114)"},
		{name: "a refused key", replies: []string{keyRefused}, err: errWebsocketAuthentication, message: "apikey: invalid (code 10100)"},
		{name: "a reply without a status", replies: []string{`{"event":"auth","chanId":0}`}, err: errWebsocketAuthentication},
		{name: "no reply", replies: []string{``}, waitErr: websocket.ErrSignatureTimeout, err: websocket.ErrSignatureTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			ctx, account := t.Context(), &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
			sharedtestvalues.SetTestCredentials(ex, account)
			if tc.creds != nil {
				ctx, account = accounts.DeployCredentialsToContext(ctx, tc.creds), tc.creds
			}
			var login *accounts.Credentials
			var requests []*wsAuthRequest
			conn := &scriptedConnection{Connection: test}
			for _, reply := range tc.replies {
				conn.script = append(conn.script, func(payload any) ([]byte, error) {
					req, ok := payload.(*wsAuthRequest)
					require.True(t, ok, "wsSendAuth must send an authentication request")
					requests = append(requests, req)
					// Another account configured meanwhile is not the login's
					ex.SetCredentials(&accounts.Credentials{Key: "other", Secret: "other-secret"})
					assert.Nil(t, ex.wsLogin.credentials(conn), "a connection should have no login until Bitfinex accepts one")
					if tc.waitErr == nil {
						readLoginReply(t, ex, conn, reply)
						login = ex.wsLogin.credentials(conn)
					}
					return []byte(reply), tc.waitErr
				})
			}
			err := ex.wsSendAuth(ctx, conn)
			require.ErrorIsf(t, err, tc.err, "wsSendAuth must report the outcome of %s", tc.name)
			if tc.message != "" {
				assert.ErrorContainsf(t, err, tc.message, "wsSendAuth should report Bitfinex's message and code for %s", tc.name)
			}
			require.Lenf(t, requests, len(tc.replies), "wsSendAuth must authenticate once a reply for %s", tc.name)
			assert.Equalf(t, tc.err == nil, login != nil, "the reader should record a login once Bitfinex accepts it, before wsSendAuth has the reply, for %s", tc.name)
			var last int64
			for _, req := range requests {
				n, err := strconv.ParseInt(req.AuthNonce, 10, 64)
				require.NoError(t, err, "the authentication's nonce must be a number")
				assert.Greater(t, n, last, "each authentication should send a larger nonce than the last")
				last = n
				signature, err := crypto.GetHMAC(crypto.HashSHA512_384, []byte("AUTH"+req.AuthNonce), []byte(account.Secret))
				require.NoError(t, err, "GetHMAC must not error")
				assert.Equal(t, &wsAuthRequest{Event: "auth", APIKey: account.Key, AuthPayload: "AUTH" + req.AuthNonce, AuthNonce: req.AuthNonce, AuthSig: hex.EncodeToString(signature)}, req, "wsSendAuth should sign AUTH and its nonce with the API secret")
			}
		})
	}
	t.Run("a reply that cannot be decoded", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
		conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){func(any) ([]byte, error) { return []byte(`{`), nil }}}
		assert.EqualError(t, ex.wsSendAuth(t.Context(), conn), decodeError(t, `{`), "wsSendAuth should report the error decoding a reply, rather than a refusal")
	})
	t.Run("an ended context", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		assert.ErrorIs(t, ex.wsSendAuth(ctx, &scriptedConnection{Connection: test}), context.Canceled, "wsSendAuth should wait for its reply with its caller's context")
	})
	login, other := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret, SubAccount: "desk"}, &accounts.Credentials{Key: "other", Secret: "other-secret"}
	for _, tc := range []struct {
		name, reply string
		err         error
		loggedInAs  *accounts.Credentials
	}{
		{name: "accepted", reply: accepted, err: errWebsocketAuthentication, loggedInAs: login},
		{name: "refused", reply: keyRefused, loggedInAs: other},
	} {
		t.Run("another account's login after three answered late, all "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			sharedtestvalues.SetTestCredentials(ex, login)
			cancelled, cancel := context.WithCancel(t.Context())
			expired, expire := context.WithDeadline(t.Context(), time.Now())
			defer expire()
			conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){
				// The manager's connection wraps the error too
				func(any) ([]byte, error) {
					return nil, fmt.Errorf("%w %v", websocket.ErrSignatureTimeout, wsAuthSignature)
				},
				func(any) ([]byte, error) {
					cancel()
					return nil, cancelled.Err()
				},
				func(any) ([]byte, error) { return nil, expired.Err() },
			}}
			require.ErrorIs(t, ex.wsSendAuth(t.Context(), conn), websocket.ErrSignatureTimeout, "wsSendAuth must report a login without a reply in time")
			require.ErrorIs(t, ex.wsSendAuth(cancelled, conn), context.Canceled, "wsSendAuth must send an account's login again while its last is unanswered")
			require.ErrorIs(t, ex.wsSendAuth(expired, conn), context.DeadlineExceeded, "wsSendAuth must send an account's login again while two are unanswered")
			ex.SetCredentials(other)
			for range 3 {
				assert.ErrorIs(t, ex.wsSendAuth(t.Context(), conn), errWebsocketAuthentication, "wsSendAuth should refuse another account's login while any is unanswered, as a late reply does not name the one it answers")
				readLoginReply(t, ex, conn, tc.reply)
			}
			assert.Empty(t, conn.sent, "wsSendAuth should send no login it refuses")
			conn.script = append(conn.script, func(any) ([]byte, error) {
				readLoginReply(t, ex, conn, accepted)
				return []byte(accepted), nil
			})
			require.ErrorIs(t, ex.wsSendAuth(t.Context(), conn), tc.err, "wsSendAuth must send another account's login only if Bitfinex has refused every one before it")
			assert.Equal(t, tc.loggedInAs, ex.wsLogin.credentials(conn), "the connection should keep to one account")
		})
	}
	t.Run("a connection already logged in", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
		scripted := &scriptedConnection{Connection: test}
		conn := &stateConnection{Connection: scripted, connected: true}
		scripted.script = []func(any) ([]byte, error){func(any) ([]byte, error) {
			readLoginReply(t, ex, conn, accepted)
			return []byte(accepted), nil
		}}
		require.NoError(t, ex.wsSendAuth(t.Context(), conn), "wsSendAuth must log the connection in")
		sameAccount := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret, OneTimePassword: "123456"})
		assert.NoError(t, ex.wsSendAuth(sameAccount, conn), "wsSendAuth should not error for the account the connection is logged in as")
		subAccount := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret, SubAccount: "desk"})
		assert.ErrorIs(t, ex.wsSendAuth(subAccount, conn), errWebsocketAuthentication, "wsSendAuth should refuse another account's login")
		contexts, err := request.NewRateLimitBarrierContexts(t.Context(), 2)
		require.NoError(t, err, "NewRateLimitBarrierContexts must not error")
		request.AbortRateLimitBarrier(contexts[1])
		assert.ErrorIs(t, ex.wsSendAuth(contexts[0], conn), request.ErrRateLimitBarrierRejected, "wsSendAuth should wait at its rate limit barrier with no login to send, as the requests beside it wait there for it")
		conn.connected = false
		assert.ErrorIs(t, ex.wsSendAuth(t.Context(), conn), websocket.ErrNotConnected, "wsSendAuth should report a connection that has closed since its login")
		assert.Empty(t, scripted.sent, "wsSendAuth should send no second login for the account the connection is logged in as")
	})
	t.Run("a login that could not be sent", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
		conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){
			func(any) ([]byte, error) { return nil, websocket.ErrNotConnected },
			func(any) ([]byte, error) { return []byte(accepted), nil },
		}}
		require.ErrorIs(t, ex.wsSendAuth(t.Context(), conn), websocket.ErrNotConnected, "wsSendAuth must report a login it could not send")
		assert.Nil(t, ex.wsLogin.credentials(conn), "a login that was never sent should not log the connection in")
		ex.SetCredentials(&accounts.Credentials{Key: "other", Secret: "other-secret"})
		assert.NoError(t, ex.wsSendAuth(t.Context(), conn), "wsSendAuth should send another account's login after one that was never sent, which has no reply to come")
	})
	t.Run("no credentials", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		ex.SkipAuthCheck = false
		sharedtestvalues.SetTestCredentials(ex, nil)
		assert.ErrorIs(t, ex.wsSendAuth(t.Context(), &scriptedConnection{Connection: test}), exchange.ErrCredentialsAreEmpty, "wsSendAuth should report missing credentials without sending a request")
	})
}

func TestWebsocketHandleData(t *testing.T) {
	t.Parallel()
	t.Run("order status cut short", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		// An order's events as Bitfinex sent them, on its paper trading pair, recorded by github.com/visualHFT/VisualHFT: from
		// the fifth fill on, its status is cut short, keeping its end
		frame := func(event, updated, remaining, status string) []byte {
			return []byte(`[0,"` + event + `",[198036008757,null,1740997824277,"tTESTETH:TESTUSD",1740997824277,` + updated + `,` + remaining +
				`,1093.673236,"EXCHANGE LIMIT",null,null,null,0,"` + status + `",null,null,2365.3,2365.3,0,0,null,null,null,0,0,null,null,null,"BFX",null,null,{}]]`)
		}
		// The cases are one order's events, handled on one exchange in the order Bitfinex sent them
		for _, tc := range []struct {
			name                string
			frame               []byte
			status              order.Status
			executed, remaining float64
		}{
			{name: "one fill", frame: frame("on", "1740997824279", "1039.73177083", "PARTIALLY FILLED @ 2365.3(53.94146517)"), status: order.PartiallyFilled, executed: 53.94146517, remaining: 1039.73177083},
			{name: "four fills", frame: frame("ou", "1740997826230", "794.14534185", "PARTIALLY FILLED @ 2365.3(53.94146517), PARTIALLY FILLED @ 2365.3(45.58642898), PARTIALLY FILLED @ 2365.3(100.0), PARTIALLY FILLED @ 2365.3(100.0)"), status: order.PartiallyFilled, executed: 299.52789415, remaining: 794.14534185},
			{name: "five fills cut short", frame: frame("ou", "1740997827231", "694.14534185", "... 2365.3(53.94146517), PARTIALLY FILLED @ 2365.3(45.58642898), PARTIALLY FILLED @ 2365.3(100.0), PARTIALLY FILLED @ 2365.3(100.0), PARTIALLY FILLED @ 2365.3(100.0)"), status: order.PartiallyFilled, executed: 399.52789415, remaining: 694.14534185},
			{name: "six fills cut short", frame: frame("ou", "1740997828232", "594.14534185", "...LLED @ 2365.3(45.58642898), PARTIALLY FILLED @ 2365.3(100.0), PARTIALLY FILLED @ 2365.3(100.0), PARTIALLY FILLED @ 2365.3(100.0), PARTIALLY FILLED @ 2365.3(100.0)"), status: order.PartiallyFilled, executed: 499.52789415, remaining: 594.14534185},
			{name: "cancelled cut short", frame: frame("oc", "1740997828295", "594.14534185", "CANCELED was: ...LLED @ 2365.3(45.58642898), PARTIALLY FILLED @ 2365.3(100.0), PARTIALLY FILLED @ 2365.3(100.0), PARTIALLY FILLED @ 2365.3(100.0), PARTIALLY FILLED @ 2365.3(100.0)"), status: order.PartiallyFilledCancelled, executed: 499.52789415, remaining: 594.14534185},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, tc.frame), "wsHandleData must not error for %s", tc.frame)
				relayed := relayedPayloads(ex)
				require.Lenf(t, relayed, 1, "wsHandleData must relay the order of %s", tc.frame)
				d, ok := relayed[0].(*order.Detail)
				require.Truef(t, ok, "wsHandleData must relay the order of %s as an order detail", tc.frame)
				assert.Equalf(t, tc.status, d.Status, "wsHandleData should report the order's status from %s", tc.frame)
				assert.Equalf(t, [3]float64{1093.673236, tc.executed, tc.remaining}, [3]float64{d.Amount, d.ExecutedAmount, d.RemainingAmount},
					"wsHandleData should report the order's whole amount, what it executed and what remains from %s", tc.frame)
			})
		}
	})

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		ex, conn := newChannelTestExchange(t)
		subscribeFixtureChannel(t, ex, conn, "ticker:tBTCUSD")
		// The cases share ex and conn in order, and wsHandleData is called again after them
		for _, tc := range []struct {
			frame string
			err   error
		}{
			{frame: ``, err: errWebsocketMalformedFrame},
			{frame: `  `, err: errWebsocketMalformedFrame},
			{frame: `"text"`, err: errWebsocketMalformedFrame},
			{frame: `["x"]`, err: errWebsocketMalformedFrame},
			{frame: `[]`, err: errWebsocketMalformedFrame},
			{frame: `[-1,[1]]`, err: errWebsocketMalformedFrame},
			{frame: `[-1,"hb"]`, err: errWebsocketMalformedFrame},
			{frame: `["1","hb"]`, err: errWebsocketMalformedFrame},
			{frame: `{"event":"subscribed","channel":"ticker","chanId":-1,"symbol":"tBTCUSD"}`, err: nil},
			{frame: `{"event":"info","code":-1,"msg":"platform info"}`, err: nil},
			{frame: `{"event":"auth","status":"OK"}`, err: websocket.ErrSignatureNotMatched},
			{frame: `{"event":"unsubscribed","chanId":5}`, err: websocket.ErrSignatureNotMatched},
			{frame: `[404,[1]]`, err: errWebsocketChannelUnknown},
			{frame: `[27793]`, err: errWebsocketMalformedFrame},
			{frame: `[27793,"zz",1]`, err: errWebsocketMalformedFrame},
			{frame: `[27793,"cs",1,1]`, err: errWebsocketMalformedFrame},
			{frame: `[27793,"te",[1,1,1,1],1]`, err: errWebsocketMalformedFrame},
			{frame: `[27793,[1,"x"],1]`, err: json.ErrTupleElementType},
			{frame: `[0]`, err: errWebsocketMalformedFrame},
			{frame: `[0,[1]]`, err: errWebsocketMalformedFrame},
			{frame: `[0,"on",{}]`, err: json.ErrTupleNotArray},
			{frame: `{"event":`, err: nil},
		} {
			t.Run(subtestName(tc.frame), func(t *testing.T) {
				err := ex.wsHandleData(t.Context(), conn, []byte(tc.frame))
				if tc.err == nil {
					assert.Errorf(t, err, "wsHandleData should error for %s", tc.frame)
					return
				}
				assert.ErrorIsf(t, err, tc.err, "wsHandleData should return the expected error for %s", tc.frame)
			})
		}
		assert.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[27793,"hb",1792128965585]`)), "a heartbeat should be handled")
		assert.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[404,"hb",1792128965585]`)), "a heartbeat Bitfinex sends before confirming its channel should be handled")
		assert.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[27793,"tu",[1,1,1,1],1]`)), "a trade execution update should be ignored")
		assert.NoError(t, ex.wsHandleData(t.Context(), conn, []byte("\n[27793,\"hb\",1792128965585]\r\n")), "whitespace around a frame should be ignored")
	})
}

func TestWebsocketHandleEvent(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	const novel = `{"event":"novel"}`
	confirmation := func(channelID, subID string) []byte {
		return []byte(`{"event":"subscribed","channel":"ticker","chanId":` + channelID + `,"symbol":"tBTCUSD","subId":"` + subID + `"}`)
	}
	for _, tc := range []struct {
		name, event string
		err         error
		message     string
	}{
		{name: "a subscription confirmed without a request", event: string(confirmation("1", "unknown")), err: errWebsocketChannelUnknown},
		{name: "an accepted configuration", event: `{"event":"conf","status":"OK","flags":163840}`},
		{name: "a refused configuration", event: `{"event":"conf","status":"FAILED"}`, err: errWebsocketEventFailed},
		{name: "an authentication no request awaits", event: `{"event":"auth","status":"OK"}`, err: websocket.ErrSignatureNotMatched},
		{name: "an unsubscription no request awaits", event: `{"event":"unsubscribed","chanId":5}`, err: websocket.ErrSignatureNotMatched},
		{name: "a refused unsubscription no request awaits", event: `{"event":"error","msg":"unsubscribe: invalid","code":10400,"chanId":5}`, err: websocket.ErrSignatureNotMatched},
		{name: "an error answering no request", event: `{"event":"error","msg":"something","code":10000}`, err: errWebsocketEventFailed, message: "something (code 10000)"},
		{name: "a pong", event: `{"event":"pong","cid":1234,"ts":1792128975841}`},
		{name: "the version Bitfinex sends on connecting", event: `{"event":"info","version":2,"serverId":"x","platform":{"status":1}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			err := ex.wsHandleEvent(t.Context(), conn, []byte(tc.event))
			require.ErrorIsf(t, err, tc.err, "wsHandleEvent must report the outcome of %s", tc.event)
			if tc.message != "" {
				assert.ErrorContainsf(t, err, tc.message, "wsHandleEvent should report Bitfinex's message and code for %s", tc.event)
			}
			assert.Emptyf(t, relayedPayloads(ex), "wsHandleEvent should relay nothing for %s", tc.event)
		})
	}
	t.Run("an event it cannot decode", func(t *testing.T) {
		t.Parallel()
		ex, conn := newChannelTestExchange(t)
		assert.EqualError(t, ex.wsHandleEvent(t.Context(), conn, []byte(`{"event":`)), decodeError(t, `{"event":`), "wsHandleEvent should report the error decoding an event")
	})

	for _, tc := range []struct {
		name, signature, reply string
	}{
		{name: "an authentication", signature: wsAuthSignature, reply: `{"event":"auth","status":"OK","chanId":0}`},
		{name: "a refused subscription", signature: wsSubscribeSignature("14"), reply: `{"channel":"book","symbol":"tNOPEUSD","subId":"14","event":"error","msg":"symbol: invalid","code":10300,"pair":"NOPEUSD"}`},
		{name: "a refused unsubscription", signature: wsUnsubscribeSignature(999999), reply: `{"event":"error","msg":"unsubscribe: invalid","chanId":999999,"code":10400}`},
	} {
		t.Run(tc.name+" its request awaits", func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			responses, err := conn.MatchReturnResponses(t.Context(), tc.signature, 1)
			require.NoError(t, err, "MatchReturnResponses must not error")
			require.NoErrorf(t, ex.wsHandleEvent(t.Context(), conn, []byte(tc.reply)), "%s must reach its request", tc.name)
			assert.Equal(t, tc.reply, string(matchedResponse(t, responses)), "the request should receive Bitfinex's reply as sent")
			assert.Emptyf(t, relayedPayloads(ex), "%s its request receives should not be relayed", tc.name)
		})
	}

	t.Run("a subscription its request awaits", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		ex.wsChannels.addPending("wanted", conn, s)
		responses, err := conn.MatchReturnResponses(t.Context(), wsSubscribeSignature("wanted"), 1)
		require.NoError(t, err, "MatchReturnResponses must not error")
		require.NoError(t, ex.wsHandleEvent(t.Context(), conn, confirmation("7", "wanted")), "a confirmation must be handled")
		assert.Contains(t, string(matchedResponse(t, responses)), `"chanId":7`, "the subscription request should receive its confirmation")
		assert.Same(t, s, ex.wsChannels.get(conn, 7), "a confirmed channel should carry its request's subscription")
		assert.Empty(t, conn.sent, "a confirmed channel should not be unsubscribed")
		assert.Empty(t, relayedPayloads(ex), "a confirmation its request receives should not be relayed")
	})
	t.Run("a subscription confirmed after its request was dropped", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		unsent := errors.New("unsent")
		unsendable := &unsendableConnection{scriptedConnection: &scriptedConnection{Connection: test}, errs: []error{unsent}}
		for subID, c := range map[string]websocket.Connection{"unwanted": conn, "refused": conn, "unsendable": unsendable} {
			ex.wsChannels.addPending(subID, c, s)
			ex.wsChannels.dropPending(c, s)
		}
		require.NoError(t, ex.wsHandleEvent(t.Context(), conn, confirmation("8", "unwanted")), "the confirmation of a dropped request must be handled")
		require.NoError(t, ex.wsHandleEvent(t.Context(), conn, confirmation("9", "refused")), "the confirmation of a dropped request must be handled")
		assert.Equal(t, []string{`{"event":"unsubscribe","chanId":8}`, `{"event":"unsubscribe","chanId":9}`}, conn.sent, "a dropped request's channel should be unsubscribed")
		assert.ErrorIs(t, ex.wsHandleEvent(t.Context(), unsendable, confirmation("10", "unsendable")), unsent, "wsHandleEvent should report a dropped request's channel it cannot unsubscribe")
		assert.NoError(t, ex.wsHandleEvent(t.Context(), conn, []byte(`{"event":"unsubscribed","status":"OK","chanId":8}`)), "a draining channel's unsubscription should be handled, though no request awaits it")
		assert.NoError(t, ex.wsHandleEvent(t.Context(), conn, []byte(`{"event":"error","msg":"unsubscribe: invalid","code":10400,"chanId":9}`)), "a draining channel Bitfinex no longer has should be handled, though no request awaits it")
		assert.Equal(t, map[wsChannelKey]struct{}{{conn: unsendable, id: 10}: {}}, ex.wsChannels.draining, "a draining channel should be forgotten once Bitfinex no longer has it")
		assert.Empty(t, relayedPayloads(ex), "events on a dropped request's channel should not be relayed")
	})
	t.Run("a subscription refused after its request stopped waiting", func(t *testing.T) {
		t.Parallel()
		ex, conn := newChannelTestExchange(t)
		ex.wsChannels.addPending("late", conn, fixtureSubscription(t, "ticker:tBTCUSD"))
		err := ex.wsHandleEvent(t.Context(), conn, []byte(`{"event":"error","msg":"subscribe: failed","code":10300,"subId":"late"}`))
		require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "a refusal no request awaits any longer must error")
		assert.ErrorContains(t, err, "subscribe: failed (code 10300)", "a refusal no request awaits any longer should report Bitfinex's message and code")
		assert.Empty(t, ex.wsChannels.pending, "a refused request should not stay pending")
		assert.Empty(t, relayedPayloads(ex), "a refusal no request awaits any longer should be reported, not relayed")
	})

	for name, awaited := range map[string]bool{"an unsubscription its request awaits": true, "an unsubscription confirmed after its request stopped waiting": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			// A channel on an open connection carries its book for as long as it is mapped
			conn := &stateConnection{Connection: test, connected: true}
			s := fixtureSubscription(t, "book:tBTCUSD:R0")
			confirmChannel(t, ex.wsChannels, conn, 7, s)
			loadTestBook(t, ex, asset.Spot, false)
			event := []byte(`{"event":"unsubscribed","status":"OK","chanId":7}`)
			if awaited {
				responses, err := conn.MatchReturnResponses(t.Context(), wsUnsubscribeSignature(7), 1)
				require.NoError(t, err, "MatchReturnResponses must not error")
				require.NoError(t, ex.wsHandleEvent(t.Context(), conn, event), "an unsubscription must reach its request")
				assert.Equal(t, event, matchedResponse(t, responses), "the unsubscription request should receive Bitfinex's confirmation")
				assert.Same(t, s, ex.wsChannels.get(conn, 7), "a channel should be left to the request that receives its confirmation")
				_, err = orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Spot)
				assert.NoError(t, err, "a channel's book should be left to the request that receives its confirmation")
				assert.Empty(t, relayedPayloads(ex), "an unsubscription its request receives should not be relayed")
				return
			}
			require.NoError(t, ex.wsHandleEvent(t.Context(), conn, event), "an unsubscription no request awaits any longer must be handled")
			assert.Nil(t, ex.wsChannels.get(conn, 7), "an unsubscribed channel should not stay mapped")
			assert.True(t, isParked(ex.wsChannels, conn, s), "an unsubscribed channel should be parked, for its renewal to subscribe again")
			_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Spot)
			assert.ErrorIs(t, err, errWebsocketBookNotUpdated, "the book of an unsubscribed channel should be invalidated")
			assert.Empty(t, relayedPayloads(ex), "an unsubscription no request awaits any longer should not be relayed")
		})
	}

	for _, code := range []uint64{wsInfoServerRestart, wsInfoMaintenanceStart, wsInfoMaintenanceEnd} {
		t.Run("info code "+strconv.FormatUint(code, 10), func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			require.NoErrorf(t, ex.wsHandleEvent(t.Context(), conn, []byte(`{"event":"info","code":`+strconv.FormatUint(code, 10)+`,"msg":"platform info"}`)), "info code %d must be handled", code)
			assert.Equalf(t, []any{&PlatformInfoEvent{Code: code, Message: "platform info"}}, relayedPayloads(ex), "info code %d should be relayed", code)
		})
	}
	t.Run("an unknown event", func(t *testing.T) {
		t.Parallel()
		ex, conn := newChannelTestExchange(t)
		require.NoError(t, ex.wsHandleEvent(t.Context(), conn, []byte(novel)), "an unknown event must be handled")
		assert.Equal(t, []any{websocket.UnhandledMessageWarning{Message: ex.Name + websocket.UnhandledMessage + novel}}, relayedPayloads(ex), "an unknown event should be relayed as unhandled, as Bitfinex sent it")
	})
	for name, event := range map[string]string{"an unknown event": novel, "platform info": `{"event":"info","code":20051,"msg":"platform info"}`} {
		t.Run("a full relay for "+name, func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			errFull := fillRelay(t, ex)
			assert.ErrorIsf(t, ex.wsHandleEvent(t.Context(), conn, []byte(event)), errFull, "wsHandleEvent should report %s it cannot relay", name)
		})
	}
	t.Run("a login recorded before its reply reaches the caller", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		creds := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
		var login *accounts.Credentials
		conn := &matchingConnection{Connection: test}
		conn.matched = func() { login = ex.wsLogin.credentials(conn) }
		require.NoError(t, ex.wsLogin.start(conn, creds), "start must not error")
		require.NoError(t, ex.wsHandleEvent(t.Context(), conn, []byte(`{"event":"auth","status":"OK","chanId":0}`)), "wsHandleEvent must not error")
		assert.Same(t, creds, login, "wsHandleEvent should record the login before delivering the reply to its request, whose caller goes on to use it")
	})
}

func TestWebsocketHandleInfo(t *testing.T) { //nolint:tparallel // The cases share ex and its relay in order, so they run serially
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.wsHandleInfo(t.Context(), &wsEvent{Event: "info"}), "wsHandleInfo must not error for the version Bitfinex sends on connecting")
	assert.Empty(t, relayedPayloads(ex), "wsHandleInfo should not relay the version")
	// The cases share ex and its relay in order, and wsHandleInfo is called again after them
	for _, code := range []uint64{wsInfoServerRestart, wsInfoMaintenanceStart, wsInfoMaintenanceEnd, 20099} {
		t.Run(strconv.FormatUint(code, 10), func(t *testing.T) {
			require.NoErrorf(t, ex.wsHandleInfo(t.Context(), &wsEvent{Event: "info", Code: code, Message: "platform info"}), "wsHandleInfo must not error for code %d", code)
			assert.Equalf(t, []any{&PlatformInfoEvent{Code: code, Message: "platform info"}}, relayedPayloads(ex), "wsHandleInfo should relay code %d", code)
		})
	}
	errFull := fillRelay(t, ex)
	assert.ErrorIs(t, ex.wsHandleInfo(t.Context(), &wsEvent{Event: "info", Code: wsInfoServerRestart}), errFull, "wsHandleInfo should report an event it cannot relay")
}

func TestWebsocketSubscribeSignature(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "subscribe:14", wsSubscribeSignature("14"), "wsSubscribeSignature should name the request by its subscription ID")
}

func TestWebsocketUnsubscribeSignature(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "unsubscribe:14", wsUnsubscribeSignature(14), "wsUnsubscribeSignature should name the request by its channel ID, apart from a subscribe request's")
}

func TestIsConnectionClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		conn   websocket.Connection
		closed bool
	}{
		{name: "connected", conn: &stateConnection{connected: true}},
		{name: "disconnected", conn: &stateConnection{}, closed: true},
		{name: "not saying whether it is connected", conn: &sentConnection{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.closed, isConnectionClosed(tc.conn), "isConnectionClosed should report only a connection that says it is disconnected")
		})
	}
}

func TestGenerateSubscriptions(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	ex := newTestExchange(t)
	// A pair enabled for spot and margin has one channel, spot's, for each subscription the two have alike
	require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Margin, currency.NewBTCUSD()), "EnablePair must not error")
	pairs := map[asset.Item]currency.Pairs{}
	assets := []asset.Item{asset.Spot, asset.Margin, asset.MarginFunding, asset.USDTMarginedFutures, asset.CoinMarginedFutures}
	for _, a := range assets {
		enabled, err := ex.GetEnabledPairs(a)
		require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
		require.NotEmptyf(t, enabled, "the test config must enable %s pairs", a)
		pairs[a] = enabled
	}
	spot := pairs[asset.Spot]
	marginOnly := slices.DeleteFunc(slices.Clone(pairs[asset.Margin]), func(p currency.Pair) bool { return spot.Contains(p, true) })
	var exp subscription.List
	add := func(channel string, a asset.Item, p currency.Pair, interval kline.Interval, levels int, params map[string]any, qualified string) {
		exp = append(exp, &subscription.Subscription{Enabled: true, Channel: channel, Asset: a, Pairs: currency.Pairs{p}, Interval: interval, Levels: levels, Params: params, QualifiedChannel: qualified})
	}
	for _, a := range assets {
		assetPairs := pairs[a]
		if a == asset.Margin {
			assetPairs = marginOnly
		}
		for _, p := range assetPairs {
			symbol, err := symbolFor(a, p)
			require.NoError(t, err, "symbolFor must not error")
			add(subscription.TickerChannel, a, p, 0, 0, nil, `{"channel":"ticker","symbol":"`+symbol+`"}`)
			add(subscription.AllTradesChannel, a, p, 0, 0, nil, `{"channel":"trades","symbol":"`+symbol+`"}`)
			if a == asset.MarginFunding {
				add(subscription.CandlesChannel, a, p, kline.OneMin, 0, map[string]any{CandlesPeriodKey: "p30"}, `{"channel":"candles","key":"trade:1m:`+symbol+`:p30"}`)
			} else {
				add(subscription.CandlesChannel, a, p, kline.OneMin, 0, nil, `{"channel":"candles","key":"trade:1m:`+symbol+`"}`)
			}
			add(subscription.OrderbookChannel, a, p, 0, 100, map[string]any{"prec": "R0"}, `{"channel":"book","len":"100","prec":"R0","symbol":"`+symbol+`"}`)
			if isDerivativeAsset(a) {
				add(wsStatusChannel, a, p, 0, 0, nil, `{"channel":"status","key":"deriv:`+symbol+`"}`)
			}
		}
	}
	subs, err := ex.generateSubscriptions(t.Context())
	require.NoError(t, err, "generateSubscriptions must not error")
	seenChannels := make(common.Seen[string], len(subs))
	for _, sub := range subs {
		assert.Falsef(t, seenChannels.CheckAndRecord(sub.QualifiedChannel), "QualifiedChannel should be unique, got duplicate %q", sub.QualifiedChannel)
	}
	testsubs.EqualLists(t, exp, subs.Clone())
	for _, s := range subs {
		shared := s.Asset == asset.Spot && s.Pairs[0].Equal(currency.NewBTCUSD())
		assert.Equalf(t, shared, ex.wsSharedChannels.carriesMargin(s), "%s should carry margin's data only when margin enables its pair", s)
	}

	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	ex.Features.Subscriptions = append(ex.Features.Subscriptions, &subscription.Subscription{Enabled: true, Channel: subscription.MyOrdersChannel, Asset: asset.Spot, Authenticated: true})
	subs, err = ex.generateSubscriptions(t.Context())
	require.NoError(t, err, "generateSubscriptions must not error for an authenticated subscription")
	testsubs.EqualLists(t, exp, subs.Clone())

	ex.Features.Subscriptions = append(ex.Features.Subscriptions, &subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel, Asset: asset.Spot, Levels: 25, Params: map[string]any{"prec": "P0"}})
	_, err = ex.generateSubscriptions(t.Context())
	assert.ErrorIs(t, err, subscription.ErrExclusiveSubscription, "generateSubscriptions should refuse a second book of a market")
	assert.NotErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions should refuse the whole of a list with a second book of a market")

	newTicker := func(a asset.Item, tickerPairs ...currency.Pair) *subscription.Subscription {
		return &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel, Asset: a, Pairs: tickerPairs}
	}
	for _, tc := range []struct {
		name string
		s    *subscription.Subscription
		err  error
	}{
		{name: "candles of another interval", s: &subscription.Subscription{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Interval: kline.TwoHour}, err: kline.ErrUnsupportedInterval},
		{name: "a reserved parameter", s: &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.All, Params: map[string]any{"pair": "BTCUSD"}}, err: errSubscriptionParamReserved},
		{name: "the status of a spot pair", s: &subscription.Subscription{Enabled: true, Channel: wsStatusChannel, Asset: asset.Spot}, err: errStatusChannelAsset},
		{name: "another asset's pair", s: newTicker(asset.USDTMarginedFutures, currency.NewBTCUSD()), err: errPairNotOfAsset},
	} {
		t.Run("a subscription refused for "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.Features.Subscriptions = subscription.List{tc.s, newTicker(asset.Spot, currency.NewBTCUSD()), newTicker(asset.Margin, currency.NewBTCUSD())}
			subs, err := ex.generateSubscriptions(t.Context())
			require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions must return an error which leaves the websocket connecting")
			assert.ErrorIs(t, err, tc.err, "generateSubscriptions should report why it leaves a subscription out")
			require.Len(t, subs, 1, "generateSubscriptions must return the one channel the other subscriptions share")
			assert.JSONEq(t, `{"channel":"ticker","symbol":"tBTCUSD"}`, subs[0].QualifiedChannel, "generateSubscriptions should return the other subscriptions' channel")
			assert.True(t, ex.wsSharedChannels.carriesMargin(subs[0]), "generateSubscriptions should share the other subscriptions' channel between spot and margin")

			ex.Features.Subscriptions = subscription.List{tc.s}
			subs, err = ex.generateSubscriptions(t.Context())
			assert.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions should leave the websocket connecting for the account's events without any other subscription")
			assert.ErrorIs(t, err, tc.err, "generateSubscriptions should report why it returns no subscription")
			assert.Empty(t, subs, "generateSubscriptions should return no subscription it cannot generate")
		})
	}
	for channel, name := range map[string]string{subscription.TickerChannel: "ticker", subscription.AllTradesChannel: "trades"} {
		t.Run(name+" of pairs named for all assets", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: channel, Asset: asset.All, Pairs: currency.Pairs{currency.NewBTCUSD(), testFundingUSD, testDerivativePair, testCoinMarginedPair}}}
			subs, err := ex.generateSubscriptions(t.Context())
			require.NoError(t, err, "generateSubscriptions must not error for pairs only some assets trade")
			got := make(map[asset.Item]string, len(subs))
			for _, s := range subs {
				got[s.Asset] = s.QualifiedChannel
			}
			assert.Len(t, subs, len(got), "generateSubscriptions should give each asset one subscription")
			assert.Equal(t, map[asset.Item]string{
				asset.Spot:                `{"channel":"` + name + `","symbol":"tBTCUSD"}`,
				asset.MarginFunding:       `{"channel":"` + name + `","symbol":"fUSD"}`,
				asset.USDTMarginedFutures: `{"channel":"` + name + `","symbol":"tBTCF0:USTF0"}`,
				asset.CoinMarginedFutures: `{"channel":"` + name + `","symbol":"tETHF0:BTCF0"}`,
			}, got, "generateSubscriptions should subscribe each asset to its own pairs")
		})
	}

	for _, tc := range []struct {
		name    string
		disable asset.Item
		rest    bool
		err     error
	}{
		{name: "a margin book its spot channel still carries"},
		{name: "a margin book its spot channel no longer carries", disable: asset.Margin, err: errWebsocketBookNotUpdated},
		{name: "a margin book loaded from REST its spot channel no longer carries", disable: asset.Margin, rest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Margin, currency.NewBTCUSD()), "EnablePair must not error")
			_, err := ex.generateSubscriptions(t.Context())
			require.NoError(t, err, "generateSubscriptions must not error with spot's channel carrying margin's book")
			loadTestBook(t, ex, asset.Margin, tc.rest)
			if tc.disable != asset.Empty {
				require.NoError(t, ex.CurrencyPairs.DisablePair(tc.disable, currency.NewBTCUSD()), "DisablePair must not error")
			}
			_, err = ex.generateSubscriptions(t.Context())
			require.NoError(t, err, "generateSubscriptions must not error once margin's book is loaded")
			_, err = orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Margin)
			assert.ErrorIs(t, err, tc.err, "generateSubscriptions should invalidate only a book the websocket loaded and no longer updates")
		})
	}

	// bitcoin shares a currency with each of the others
	bitcoin, ether, bitcoinTether := currency.NewBTCUSD(), testETHUSD, currency.NewPair(currency.BTC, currency.UST)
	books := func(a asset.Item, levels int, prec string, pairs ...currency.Pair) subscription.List {
		l := make(subscription.List, len(pairs))
		for i, p := range pairs {
			l[i] = expandedBook(t, a, p, levels, prec)
		}
		return l
	}
	tickers := func(a asset.Item) subscription.List {
		return subscription.List{{Channel: subscription.TickerChannel, Asset: a, Pairs: currency.Pairs{bitcoin}, QualifiedChannel: `{"channel":"ticker","symbol":"tBTCUSD"}`}}
	}
	// settings hold the subscriptions generateSubscriptions keeps, and margin's that it leaves out as they share spot's
	// channels
	type settings struct{ kept, sharing subscription.List }
	shared := func(levels int, prec string, pairs ...currency.Pair) settings {
		return settings{kept: books(asset.Spot, levels, prec, pairs...), sharing: books(asset.Margin, levels, prec, pairs...)}
	}
	generate := func(t *testing.T, ex *Exchange, s settings) subscription.List {
		t.Helper()
		// The margin subscriptions that share come first, where the default subscriptions above have spot's first
		given := slices.Concat(s.sharing, s.kept).Clone()
		ex.Features.Subscriptions = given.Clone()
		subs, err := ex.generateSubscriptions(t.Context())
		require.NoError(t, err, "generateSubscriptions must not error for expanded subscriptions")
		require.ElementsMatch(t, s.kept, subs, "generateSubscriptions must return all but margin's subscriptions that share spot's channels, unchanged")
		assert.Equal(t, given, ex.Features.Subscriptions, "generateSubscriptions should leave the subscriptions it is given as they are")
		exp := make(map[string]*subscription.Subscription, len(s.sharing))
		for _, m := range s.sharing {
			i := slices.IndexFunc(subs, func(c *subscription.Subscription) bool {
				return c.Asset == asset.Spot && c.QualifiedChannel == m.QualifiedChannel && len(c.Pairs) == 1
			})
			require.NotEqualf(t, -1, i, "spot must have the channel %s shares", m)
			exp[m.QualifiedChannel] = subs[i]
		}
		requests := ex.wsSharedChannels.requests.Load()
		require.NotNil(t, requests, "generateSubscriptions must record the channels margin shares")
		assert.Equal(t, exp, *requests, "only the spot subscriptions whose channels margin shares now should be recorded, each by its request")
		return subs
	}

	apart := slices.Concat(tickers(asset.Spot), books(asset.Spot, 25, "R0", bitcoin), books(asset.Margin, 100, "R0", bitcoin))
	both := func(a asset.Item) subscription.List { return slices.Concat(tickers(a), books(a, 25, "R0", bitcoin)) }
	for _, tc := range []struct {
		name          string
		before, after settings
		// stale holds the pairs whose margin books a channel margin no longer shares may have loaded
		stale currency.Pairs
	}{
		{name: "the same channels", before: shared(25, "R0", bitcoin, ether), after: shared(25, "R0", bitcoin, ether)},
		{name: "the same channel, its pair written another way", before: shared(25, "R0", bitcoin), after: settings{kept: books(asset.Spot, 25, "R0", bitcoin), sharing: books(asset.Margin, 25, "R0", currency.NewPairWithDelimiter("btc", "usd", "-"))}},
		{name: "one of two channels", before: shared(25, "R0", bitcoin, ether), after: settings{kept: books(asset.Spot, 25, "R0", bitcoin, ether), sharing: books(asset.Margin, 25, "R0", bitcoin)}, stale: currency.Pairs{ether}},
		{name: "neither of two channels", before: shared(25, "R0", bitcoin, ether), after: settings{kept: books(asset.Spot, 25, "R0", bitcoin, ether)}, stale: currency.Pairs{bitcoin, ether}},
		{name: "none of three channels", before: shared(25, "R0", bitcoin, ether, bitcoinTether), after: settings{kept: books(asset.Spot, 25, "R0", bitcoin, ether, bitcoinTether)}, stale: currency.Pairs{bitcoin, ether, bitcoinTether}},
		{name: "no aggregated channel", before: shared(25, "P0", bitcoin), after: settings{kept: books(asset.Spot, 25, "P0", bitcoin)}, stale: currency.Pairs{bitcoin}},
		{name: "a deeper channel instead", before: shared(25, "R0", bitcoin), after: shared(100, "R0", bitcoin), stale: currency.Pairs{bitcoin}},
		{name: "no channel, for a shallower one of its own", before: shared(100, "R0", bitcoin), after: settings{kept: slices.Concat(books(asset.Spot, 100, "R0", bitcoin), books(asset.Margin, 25, "R0", bitcoin))}, stale: currency.Pairs{bitcoin}},
		{name: "no channel, as spot has none", before: shared(25, "R0", bitcoin), after: settings{kept: books(asset.Margin, 25, "R0", bitcoin)}, stale: currency.Pairs{bitcoin}},
		{name: "no channel, as nothing is subscribed", before: shared(25, "R0", bitcoin), stale: currency.Pairs{bitcoin}},
		{name: "no ticker channel, its book having one of its own", before: settings{kept: apart, sharing: tickers(asset.Margin)}, after: settings{kept: apart}},
		{name: "a book's channel but no ticker's", before: settings{kept: both(asset.Spot), sharing: both(asset.Margin)}, after: settings{kept: both(asset.Spot), sharing: books(asset.Margin, 25, "R0", bitcoin)}},
		{name: "a ticker's channel but no book's", before: settings{kept: both(asset.Spot), sharing: both(asset.Margin)}, after: settings{kept: both(asset.Spot), sharing: tickers(asset.Margin)}, stale: currency.Pairs{bitcoin}},
	} {
		t.Run("margin books once margin shares "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			conn := &stateConnection{Connection: test, connected: true}
			var loaded currency.Pairs
			for i, s := range generate(t, ex, tc.before) {
				if s.Channel != subscription.OrderbookChannel {
					continue
				}
				snapshot := `,[[1,100,1],[2,101,-1]],1792128962861]`
				if !isRawBook(s) {
					snapshot = `,[[100,1,1],[101,1,-1]],1792128962861]`
				}
				confirmChannel(t, ex.wsChannels, conn, uint64(i+1), s)
				require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, []byte("["+strconv.Itoa(i+1)+snapshot)), "the snapshot of %s must load", s)
				loaded = loaded.Add(s.Pairs[0])
			}
			generate(t, ex, tc.after)
			for _, p := range loaded {
				_, err := orderbook.Get(ex.Name, p, asset.Margin)
				if tc.stale.Contains(p, true) {
					assert.ErrorIsf(t, err, errWebsocketBookNotUpdated, "generateSubscriptions should invalidate margin's %s book", p)
				} else {
					assert.NoErrorf(t, err, "generateSubscriptions should leave margin's %s book valid", p)
				}
				_, err = orderbook.Get(ex.Name, p, asset.Spot)
				assert.NoErrorf(t, err, "generateSubscriptions should leave spot's %s book valid", p)
			}
		})
	}

	for kind, channel := range map[string]func(asset.Item) subscription.List{"ticker": tickers, "book": func(a asset.Item) subscription.List { return books(a, 25, "R0", bitcoin) }} {
		for has, pairs := range map[string]currency.Pairs{"no list of pairs": nil, "an empty list of pairs": {}, "two pairs": {bitcoin, ether}} {
			refused := func(a asset.Item) subscription.List {
				l := channel(a)
				l[0].Pairs = pairs
				return l
			}
			for refusal, s := range map[string]settings{
				"spot's":                      {kept: slices.Concat(refused(asset.Spot), channel(asset.Margin))},
				"spot's after a valid one":    {kept: slices.Concat(channel(asset.Spot), refused(asset.Spot)), sharing: channel(asset.Margin)},
				"spot's before a valid one":   {kept: slices.Concat(refused(asset.Spot), channel(asset.Spot)), sharing: channel(asset.Margin)},
				"margin's":                    {kept: slices.Concat(channel(asset.Spot), refused(asset.Margin))},
				"margin's beside a valid one": {kept: slices.Concat(channel(asset.Spot), refused(asset.Margin)), sharing: channel(asset.Margin)},
			} {
				t.Run("a "+kind+" refused for having "+has+", "+refusal, func(t *testing.T) {
					t.Parallel()
					ex := newTestExchange(t)
					generate(t, ex, s)
					// Clearing the settings takes the pair of what margin shared, which a refused subscription may not have
					generate(t, ex, settings{})
				})
			}
		}
	}

	t.Run("a margin book its spot channel loaded while margin's own channel was still subscribed", func(t *testing.T) {
		t.Parallel()
		btc := currency.NewBTCUSD()
		ex, test := newChannelTestExchange(t)
		scripted := &scriptedConnection{Connection: test}
		conn := &stateConnection{Connection: scripted, connected: true}
		// An expanded list is not checked against the stored subscriptions, so margin's book can change its channel in one
		// flush
		spot, own := expandedBook(t, asset.Spot, btc, 25, "R0"), expandedBook(t, asset.Margin, btc, 100, "R0")
		generate := func(l ...*subscription.Subscription) subscription.List {
			ex.Features.Subscriptions = l
			subs, err := ex.generateSubscriptions(t.Context())
			require.NoError(t, err, "generateSubscriptions must not error")
			return subs
		}
		require.Len(t, generate(spot, own), 2, "margin must have a channel of its own")
		confirmChannel(t, ex.wsChannels, conn, 1, spot)
		confirmChannel(t, ex.wsChannels, conn, 2, own)
		const spotSnapshot, ownSnapshot = `[1,[[1,100,1],[2,101,-1]],1792128962861]`, `[[1,100,1],[3,99,1],[2,101,-1],[4,102,-1]],1792128962861]`
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[2,`+ownSnapshot)), "margin's own snapshot must load")

		require.Len(t, generate(spot, expandedBook(t, asset.Margin, btc, 25, "R0")), 1, "margin must share spot's channel")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(spotSnapshot)), "a fresh snapshot of spot's channel must load")
		got, err := orderbook.Get(ex.Name, btc, asset.Margin)
		require.NoError(t, err, "margin's book must be valid once spot's channel loads it")
		require.Equal(t, orderbook.Levels{{ID: 1, Price: 100, Amount: 1}}, got.Bids, "margin's book must hold the levels of spot's channel")

		// The flush stops before it unsubscribes margin's own channel, and the next has the settings put back, so it changes
		// no channel
		require.Len(t, generate(spot, own), 2, "margin must return to its own channel")
		_, err = orderbook.Get(ex.Name, btc, asset.Margin)
		assert.ErrorIs(t, err, errWebsocketBookNotUpdated, "margin's book should be invalidated once margin stops sharing the channel that loaded it, even with margin's own channel still open")
		_, err = orderbook.Get(ex.Name, btc, asset.Spot)
		assert.NoError(t, err, "spot's book should stay valid as margin stops sharing its channel")

		scripted.script = []func(any) ([]byte, error){
			func(payload any) ([]byte, error) {
				assert.Equal(t, &wsUnsubscribeRequest{Event: "unsubscribe", ChannelID: 2}, payload, "margin's own channel should be renewed")
				return []byte(`{"event":"unsubscribed","status":"OK","chanId":2}`), nil
			},
			func(payload any) ([]byte, error) {
				req, _ := payload.(map[string]any)
				subID, _ := req["subId"].(string)
				resp := []byte(`{"event":"subscribed","channel":"book","chanId":3,"symbol":"tBTCUSD","prec":"R0","len":"100","subId":"` + subID + `"}`)
				return resp, ex.wsHandleData(t.Context(), conn, resp)
			},
		}
		assert.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(`[2,[1,100,2],1792128962862]`)), orderbook.ErrOrderbookInvalid, "the next update of margin's own channel should find its book invalid")
		waitForRenewals(t, ex)
		assert.Empty(t, scripted.script, "margin's own channel should be replaced")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[3,`+ownSnapshot)), "the replacement's snapshot must load")
		got, err = orderbook.Get(ex.Name, btc, asset.Margin)
		require.NoError(t, err, "margin's book must be valid once its own channel is renewed")
		assert.Equal(t, orderbook.Levels{{ID: 1, Price: 100, Amount: 1}, {ID: 3, Price: 99, Amount: 1}}, got.Bids, "margin's book should hold its own channel's levels")
		_, err = orderbook.Get(ex.Name, btc, asset.Spot)
		assert.NoError(t, err, "spot's book should stay valid as margin's own channel is renewed")
	})

	t.Run("a margin book of its own in place of the one its spot channel carries", func(t *testing.T) {
		t.Parallel()
		btc := currency.NewBTCUSD()
		book := func(a asset.Item, levels int) *subscription.Subscription {
			return &subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel, Asset: a, Pairs: currency.Pairs{btc}, Levels: levels, Params: map[string]any{"prec": "R0"}}
		}
		spotTicker := &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{btc}}
		ex := newTestExchange(t)
		require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Margin, btc), "EnablePair must not error")
		bothValid := func() bool {
			_, spotErr := orderbook.Get(ex.Name, btc, asset.Spot)
			_, marginErr := orderbook.Get(ex.Name, btc, asset.Margin)
			return spotErr == nil && marginErr == nil
		}
		venue := connectWebsocketTestExchange(t, ex, subscription.List{book(asset.Spot, 25), book(asset.Margin, 25)})
		subs := ex.Websocket.GetSubscriptions().Public()
		require.Len(t, subs, 1, "one channel must carry both books")
		assert.True(t, ex.wsSharedChannels.carriesMargin(subs[0]), "spot's channel should carry margin's data")
		require.Eventually(t, bothValid, 30*time.Second, 10*time.Millisecond, "spot's channel must load both books")
		// The mock answers a connection's requests in turn, so once the ticker is confirmed, every event recorded for the
		// book has been handled. One handled just as margin stops sharing the channel could renew it
		ex.Features.Subscriptions = subscription.List{book(asset.Spot, 25), book(asset.Margin, 25), spotTicker}
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error for a ticker beside the books")

		ex.Features.Subscriptions = subscription.List{book(asset.Spot, 25), book(asset.Margin, 100), spotTicker}
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error for a margin book that differs from spot's subscribed one")
		subs = ex.Websocket.GetSubscriptions().Public()
		require.Len(t, subs, 3, "each book must have a channel beside the ticker's")
		for _, s := range subs {
			assert.Falsef(t, ex.wsSharedChannels.carriesMargin(s), "%s should not carry margin's data once margin has a book of its own", s)
		}
		require.Eventually(t, bothValid, 30*time.Second, 10*time.Millisecond, "margin's own channel must load its book, and spot's must stay valid")

		ex.Features.Subscriptions = subscription.List{book(asset.Spot, 25), spotTicker}
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error without margin's book")
		assert.Len(t, ex.Websocket.GetSubscriptions().Public(), 2, "only spot's channels should be left")
		_, err := orderbook.Get(ex.Name, btc, asset.Margin)
		assert.ErrorIs(t, err, errWebsocketBookNotUpdated, "margin's book should be invalidated once its channel is unsubscribed")
		_, err = orderbook.Get(ex.Name, btc, asset.Spot)
		assert.NoError(t, err, "spot's book should stay valid as margin's channel is unsubscribed")
		if mockTests {
			requests := venue.events("subscribe")
			for _, req := range requests {
				delete(req, "subId")
			}
			assert.Equal(t, []map[string]any{
				{"event": "subscribe", "channel": "book", "symbol": "tBTCUSD", "prec": "R0", "len": "25"},
				{"event": "subscribe", "channel": "ticker", "symbol": "tBTCUSD"},
				{"event": "subscribe", "channel": "book", "symbol": "tBTCUSD", "prec": "R0", "len": "100"},
			}, requests, "each channel should be subscribed once, margin's book as deep as its own subscription asks for")
			assert.Len(t, venue.events("unsubscribe"), 1, "only margin's channel should be unsubscribed")
		}
	})
}

func TestValidateSubscriptions(t *testing.T) {
	t.Parallel()
	book := func(a asset.Item, precision string, levels int, pairs ...currency.Pair) *subscription.Subscription {
		return &subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel, Asset: a, Pairs: pairs, Levels: levels, Params: map[string]any{"prec": precision}}
	}
	btc := currency.NewBTCUSD()
	authenticated := book(asset.Spot, "P0", 25, btc)
	authenticated.Authenticated = true
	for _, tc := range []struct {
		name   string
		stored subscription.List
		subs   subscription.List
		err    error
	}{
		{name: "the default subscriptions", subs: defaultSubscriptions.Clone()},
		{name: "the default subscriptions already stored", stored: defaultSubscriptions.Clone(), subs: defaultSubscriptions.Clone()},
		{name: "different books of two pairs", subs: subscription.List{book(asset.Spot, "R0", 100, btc), book(asset.Spot, "P0", 25, testETHUSD)}},
		{name: "different books of two assets", subs: subscription.List{book(asset.Spot, "R0", 100, btc), book(asset.Margin, "P0", 25, btc)}},
		{name: "a market's ticker and its book", subs: subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{btc}}, book(asset.Spot, "R0", 100, btc)}},
		{name: "books of a market by order and by level", subs: subscription.List{book(asset.Spot, "R0", 100, btc), book(asset.Spot, "P0", 100, btc)}, err: subscription.ErrExclusiveSubscription},
		{name: "books of a market of two lengths", subs: subscription.List{book(asset.Spot, "R0", 100, btc), book(asset.Spot, "R0", 25, btc)}, err: subscription.ErrExclusiveSubscription},
		{name: "books of a funding currency by offer and by level", subs: subscription.List{book(asset.MarginFunding, "R0", 100, testFundingUSD), book(asset.MarginFunding, "P0", 100, testFundingUSD)}, err: subscription.ErrExclusiveSubscription},
		{name: "a market's book beside every asset's", subs: subscription.List{book(asset.All, "R0", 100), book(asset.Spot, "P0", 100, btc)}, err: subscription.ErrExclusiveSubscription},
		{name: "a book of a market whose other is stored", stored: subscription.List{book(asset.Spot, "R0", 100, btc)}, subs: subscription.List{book(asset.Spot, "P0", 100, btc)}, err: subscription.ErrExclusiveSubscription},
		{name: "a market's book beside an authenticated one", subs: subscription.List{book(asset.Spot, "R0", 100, btc), authenticated}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			stored, err := tc.stored.ExpandTemplates(ex)
			require.NoError(t, err, "ExpandTemplates must not error for the stored subscriptions")
			require.NoError(t, ex.Websocket.AddSubscriptions(nil, stored...), "AddSubscriptions must not error")
			// Expanding a list's templates validates it together with the stored subscriptions, as a flush does
			_, err = tc.subs.ExpandTemplates(ex)
			assert.ErrorIsf(t, err, tc.err, "ExpandTemplates should validate %s", tc.name)
		})
	}

	assert.NoError(t, newTestExchange(t).ValidateSubscriptions(nil), "ValidateSubscriptions should accept no subscriptions")
	btcEuro, btcTether := currency.NewPair(currency.BTC, currency.EUR), currency.NewBTCUSDT()
	for _, tc := range []struct {
		name            string
		raw, aggregated currency.Pairs
	}{
		{name: "expanded subscriptions", raw: currency.Pairs{btc}, aggregated: currency.Pairs{testETHUSD, btc}},
		{name: "expanded subscriptions sharing neither's first pair", raw: currency.Pairs{btcEuro, btc}, aggregated: currency.Pairs{testETHUSD, btc, btcTether}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			raw, aggregated := book(asset.Spot, "R0", 100, tc.raw...), book(asset.Spot, "P0", 100, tc.aggregated...)
			raw.QualifiedChannel, aggregated.QualifiedChannel = "raw", "aggregated"
			assert.NoError(t, ex.ValidateSubscriptions(subscription.List{raw, raw.Clone()}), "ValidateSubscriptions should accept equal books, as a flush generates those already subscribed")
			err := ex.ValidateSubscriptions(subscription.List{raw, aggregated})
			require.ErrorIs(t, err, subscription.ErrExclusiveSubscription, "ValidateSubscriptions must refuse different books of a market, whichever of a subscription's pairs it is")
			assert.ErrorContains(t, err, "for BTCUSD spot between raw and aggregated", "ValidateSubscriptions should name the market and both books")
		})
	}
}

func TestGenerateAccountSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	subs, err := ex.generateAccountSubscriptions(t.Context())
	require.NoError(t, err, "generateAccountSubscriptions must not error")
	assert.Empty(t, subs, "generateAccountSubscriptions should generate nothing without authenticated websocket use")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	subs, err = ex.generateAccountSubscriptions(t.Context())
	require.NoError(t, err, "generateAccountSubscriptions must not error")
	exp := subscription.List{{Channel: subscription.MyAccountChannel, Authenticated: true, Asset: asset.All, QualifiedChannel: subscription.MyAccountChannel}}
	assert.Equal(t, exp, subs, "generateAccountSubscriptions should generate the account channel, qualified by its name")
	ex.wsAccountFailed.Store(true)
	subs, err = ex.generateAccountSubscriptions(t.Context())
	require.NoError(t, err, "generateAccountSubscriptions must not error")
	assert.Empty(t, subs, "generateAccountSubscriptions should generate nothing while the account connection is yet to be tried again")

	for _, tc := range []struct {
		name       string
		configured *accounts.Credentials
	}{
		{name: "a login accepted once its wait has ended", configured: &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}},
		{name: "a caller's login as another account", configured: &accounts.Credentials{Key: "another", Secret: testAPISecret}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newAccountTestExchange(t)
			ex.SetCredentials(tc.configured)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			ex.wsAccountFailed.Store(true)
			subs, err := ex.generateAccountSubscriptions(t.Context())
			require.NoError(t, err, "generateAccountSubscriptions must not error")
			assert.Equal(t, exp, subs, "generateAccountSubscriptions should generate the account channel of a connection logged in, as a flush closes one without it")
		})
	}

	t.Run("a channel already subscribed", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		subs, err := ex.generateAccountSubscriptions(t.Context())
		require.NoError(t, err, "generateAccountSubscriptions must not error")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
		subs, err = ex.generateAccountSubscriptions(t.Context())
		require.NoError(t, err, "generateAccountSubscriptions must not error")
		assert.Equal(t, exp, subs, "generateAccountSubscriptions should generate the account channel afresh, as a flush drops a channel that is not generated")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		subs, err = ex.generateAccountSubscriptions(t.Context())
		require.NoError(t, err, "generateAccountSubscriptions must not error")
		assert.Empty(t, subs, "generateAccountSubscriptions should generate nothing once authentication is turned off, so that a flush closes the account connection")
	})
}

func TestWebsocketSubscribeAccount(t *testing.T) {
	t.Parallel()
	newAccount := func() subscription.List {
		return subscription.List{{Channel: subscription.MyAccountChannel, Authenticated: true, Asset: asset.All, QualifiedChannel: subscription.MyAccountChannel}}
	}
	account := newAccount()
	ex, conn := newAccountTestExchange(t)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	assert.ErrorIs(t, ex.wsSubscribeAccount(t.Context(), conn, account), websocket.ErrSubscriptionFailure, "wsSubscribeAccount should refuse a connection that is not authenticated")
	assert.ErrorIs(t, ex.wsSubscribeAccount(t.Context(), nil, nil), websocket.ErrSubscriptionFailure, "wsSubscribeAccount should refuse without a connection or a channel too while not authenticated")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "wsSubscribeAccount should not record a channel it refuses")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.NoError(t, ex.wsSubscribeAccount(t.Context(), conn, account), "wsSubscribeAccount must not error")
	assert.Equal(t, account, ex.Websocket.GetSubscriptions(), "wsSubscribeAccount should record the account channel")
	assert.Equal(t, subscription.SubscribedState, account[0].State(), "wsSubscribeAccount should record the account channel as subscribed")
	assert.Empty(t, conn.messages(), "wsSubscribeAccount should send nothing, as authenticating subscribes the connection")

	for name, same := range map[string]bool{"the channel it recorded": true, "a channel equal to the one it recorded": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, conn := newAccountTestExchange(t)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			recorded, again := newAccount(), newAccount()
			if same {
				again = recorded
			}
			require.NoError(t, ex.wsSubscribeAccount(t.Context(), conn, recorded), "wsSubscribeAccount must not error")
			assert.ErrorIsf(t, ex.wsSubscribeAccount(t.Context(), conn, again), subscription.ErrDuplicate, "wsSubscribeAccount should refuse %s", name)
			assert.Equalf(t, recorded, ex.Websocket.GetSubscriptions(), "wsSubscribeAccount should keep the one record on refusing %s", name)
			assert.Equalf(t, subscription.SubscribedState, recorded[0].State(), "wsSubscribeAccount should leave the channel subscribed on refusing %s", name)
			assert.Emptyf(t, conn.messages(), "wsSubscribeAccount should send nothing on refusing %s", name)
		})
	}

	const (
		accepted = `{"event":"auth","status":"OK","chanId":0}`
		refused  = `{"event":"auth","status":"FAILED","chanId":0,"code":10100,"msg":"apikey: invalid"}`
	)
	for _, tc := range []struct {
		name string
		// first is the key configured for the first login tried, on connecting; testAPIKey is configured after it
		first string
		// replies are Bitfinex's to each login sent, or empty for one it does not answer
		replies    []string
		otherInCtx bool
		unread     bool
		err        error
	}{
		{name: "an accepted login", first: "first", replies: []string{accepted}},
		{name: "a refused login, then one accepted", first: "first", replies: []string{refused, accepted}},
		{name: "a refused login, then one accepted on a flush with another account's credentials in its context", first: "first", replies: []string{refused, accepted}, otherInCtx: true},
		{name: "a login refused again", first: "first", replies: []string{refused, refused}, err: websocket.ErrSubscriptionFailure},
		{name: "an unanswered login, then the same account's accepted", first: testAPIKey, replies: []string{"", accepted}},
		{name: "another account's unanswered login", first: "first", replies: []string{""}, err: websocket.ErrSubscriptionFailure},
		{name: "a refused login, then an accepted one the reader has no record of", first: "first", replies: []string{refused, accepted}, unread: true, err: websocket.ErrSubscriptionFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, test := newAccountTestExchange(t)
			var keys []string
			conn := &scriptedConnection{Connection: test}
			for _, reply := range tc.replies {
				conn.script = append(conn.script, func(payload any) ([]byte, error) {
					req, ok := payload.(*wsAuthRequest)
					require.True(t, ok, "wsSubscribeAccount must send nothing but logins")
					keys = append(keys, req.APIKey)
					if reply == "" {
						return nil, websocket.ErrSignatureTimeout
					}
					if !tc.unread || reply != accepted {
						readLoginReply(t, ex, conn, reply)
					}
					return []byte(reply), nil
				})
			}
			ex.SetCredentials(&accounts.Credentials{Key: tc.first, Secret: "first-secret"})
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, ex.wsAuthenticate(t.Context(), conn), "wsAuthenticate must not error")
			ctx := t.Context()
			if tc.otherInCtx {
				ctx = accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: "other", Secret: "other-secret"})
			}
			ex.SetCredentials(&accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
			if tc.replies[0] != accepted {
				sent := len(keys)
				require.ErrorIsf(t, ex.wsSubscribeAccount(ctx, conn, newAccount()), websocket.ErrSubscriptionFailure, "wsSubscribeAccount must refuse a connection whose login has only just failed, for %s", tc.name)
				require.Lenf(t, keys, sent, "wsSubscribeAccount must send no login on a connection whose login has only just failed, for %s", tc.name)
			}
			ex.wsAccountFailed.Store(false)
			account := newAccount()
			require.ErrorIsf(t, ex.wsSubscribeAccount(ctx, conn, account), tc.err, "wsSubscribeAccount must succeed only on a connection with a login recorded, after %s", tc.name)
			assert.Equalf(t, []string{tc.first, testAPIKey}[:len(tc.replies)], keys, "wsSubscribeAccount should try a login only on a connection without one recorded, as the configured account, after %s", tc.name)
			assert.Emptyf(t, conn.sent, "wsSubscribeAccount should send no login it refuses, after %s", tc.name)
			if tc.err != nil {
				account = nil
			}
			assert.ElementsMatchf(t, account, ex.Websocket.GetSubscriptions(), "wsSubscribeAccount should record the account channel only on a connection with a login recorded, after %s", tc.name)
			assert.Equalf(t, tc.replies[len(tc.replies)-1] != accepted, ex.wsAccountFailed.Load(), "wsSubscribeAccount should have the account connection tried again unless Bitfinex accepts the login, after %s", tc.name)
		})
	}
}

func TestWebsocketUnsubscribeAccount(t *testing.T) {
	t.Parallel()
	account := subscription.List{{Channel: subscription.MyAccountChannel, Authenticated: true, Asset: asset.All, QualifiedChannel: subscription.MyAccountChannel}}
	ex, conn := newAccountTestExchange(t)
	assert.ErrorIs(t, ex.wsUnsubscribeAccount(t.Context(), conn, account), subscription.ErrNotFound, "wsUnsubscribeAccount should report a channel that is not recorded")
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, account...), "AddSuccessfulSubscriptions must not error")
	require.NoError(t, ex.wsUnsubscribeAccount(t.Context(), conn, account), "wsUnsubscribeAccount must not error")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "wsUnsubscribeAccount should forget the account channel")
	assert.Equal(t, subscription.UnsubscribedState, account[0].State(), "wsUnsubscribeAccount should mark the account channel unsubscribed")
	assert.NotNil(t, ex.wsLogin.credentials(conn), "wsUnsubscribeAccount should leave the connection logged in")
	assert.Empty(t, conn.messages(), "wsUnsubscribeAccount should send nothing, as the channel lasts as long as its connection")
}

func TestGenerateSubscriptionsFromMigratedConfig(t *testing.T) {
	t.Parallel()
	latest, err := versions.Manager.Latest()
	require.NoError(t, err, "Latest must not error")
	withPerpetualPairs := configversion.SavedConfig(t, configversion.Number(t, new(migration.Version))-1)
	i := slices.IndexFunc(configversion.SavedExchangeNames(t, withPerpetualPairs), func(name string) bool { return strings.EqualFold(name, "Bitfinex") })
	require.NotEqual(t, -1, i, "the saved configuration must hold Bitfinex")
	bitfinex := []string{"exchanges", "[" + strconv.Itoa(i) + "]"}
	rawSubscriptions, _, _, err := jsonparser.Get(withPerpetualPairs, slices.Concat(bitfinex, []string{"features", "subscriptions"})...)
	require.NoError(t, err, "jsonparser.Get must read Bitfinex's saved subscriptions")
	var savedSubscriptions subscription.List
	require.NoError(t, json.Unmarshal(rawSubscriptions, &savedSubscriptions), "Unmarshal must decode Bitfinex's saved subscriptions")
	previousDefaults := subscription.List{
		{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.All},
		{Enabled: true, Channel: subscription.AllTradesChannel, Asset: asset.All},
		{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Interval: kline.OneMin},
		{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Margin, Interval: kline.OneMin},
		{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.MarginFunding, Interval: kline.OneMin, Params: map[string]any{CandlesPeriodKey: "p30"}},
		{Enabled: true, Channel: subscription.OrderbookChannel, Asset: asset.All, Levels: 100, Params: map[string]any{"prec": "R0"}},
	}
	require.ElementsMatch(t, previousDefaults, savedSubscriptions, "the configuration saved before the migration must hold the previous version's default subscriptions")
	// A configuration saved before perpetual contracts holds no perpetual pairs, and one the migration downgrades keeps them.
	// The config loader reads a pair store's asset in any case
	pairStores := slices.Concat(bitfinex, []string{"currencyPairs", "pairs"})
	var perpetualPairStores []string
	perpetualAssets := make(map[asset.Item]bool)
	require.NoError(t, jsonparser.ObjectEach(withPerpetualPairs, func(key, _ []byte, _ jsonparser.ValueType, _ int) error {
		if a, parseErr := asset.New(string(key)); parseErr == nil && slices.Contains([]asset.Item{asset.USDTMarginedFutures, asset.CoinMarginedFutures}, a) {
			perpetualPairStores = append(perpetualPairStores, string(key))
			perpetualAssets[a] = true
		}
		return nil
	}, pairStores...), "ObjectEach must read Bitfinex's saved pair stores")
	require.Len(t, perpetualAssets, 2, "the saved configuration must hold both perpetual contracts' pair stores")
	withoutPerpetualPairs := withPerpetualPairs
	for _, key := range perpetualPairStores {
		withoutPerpetualPairs = jsonparser.Delete(withoutPerpetualPairs, slices.Concat(pairStores, []string{key})...)
	}
	// The config loader finds Bitfinex's configuration whatever the case of its name
	for _, name := range []string{"Bitfinex", "bitfinex", "BITFINEX"} {
		for _, tc := range []struct {
			pairs          string
			saved          []byte
			perpetualPairs bool
		}{
			{pairs: "without perpetual pairs", saved: withoutPerpetualPairs},
			{pairs: "with perpetual pairs", saved: withPerpetualPairs, perpetualPairs: true},
		} {
			t.Run(name+" "+tc.pairs, func(t *testing.T) {
				t.Parallel()
				saved, err := jsonparser.Set(tc.saved, []byte(strconv.Quote(name)), slices.Concat(bitfinex, []string{"name"})...)
				require.NoError(t, err, "jsonparser.Set must not error")
				path := filepath.Join(t.TempDir(), "config.json")
				require.NoError(t, os.WriteFile(path, saved, 0o600), "WriteFile must not error")
				var cfg config.Config
				require.NoError(t, cfg.ReadConfigFromFile(path, true), "ReadConfigFromFile must upgrade the configuration saved before the migration")
				assert.EqualValues(t, latest, cfg.Version, "ReadConfigFromFile should advance the configuration to the latest version")
				require.NoError(t, cfg.CheckExchangeConfigValues(), "CheckExchangeConfigValues must accept the upgraded configuration")
				exchCfg, err := cfg.GetExchangeConfig("Bitfinex")
				require.NoError(t, err, "GetExchangeConfig must not error")
				testsubs.EqualLists(t, defaultSubscriptions.Clone(), exchCfg.Features.Subscriptions.Clone())

				ex := new(Exchange)
				require.NoError(t, testexch.SetupWithConfig(ex, func(c *config.Exchange) { *c = *exchCfg }), "SetupWithConfig must not error for the upgraded configuration")
				ex.Name = t.Name()
				subs, err := ex.generateSubscriptions(t.Context())
				require.NoError(t, err, "generateSubscriptions must not error for the upgraded configuration")
				// The cases share subs, which later statements search again
				for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.MarginFunding} {
					t.Run(a.String(), func(t *testing.T) {
						// The cases share subs, which later statements search again
						for _, channel := range []string{subscription.TickerChannel, subscription.AllTradesChannel, subscription.CandlesChannel, subscription.OrderbookChannel} {
							t.Run(channel, func(t *testing.T) {
								n := slices.IndexFunc(subs, func(s *subscription.Subscription) bool { return s.Channel == channel && s.Asset == a })
								assert.NotEqualf(t, -1, n, "the upgraded configuration should subscribe %s's %s channel", a, channel)
							})
						}
					})
				}
				if !tc.perpetualPairs {
					n := slices.IndexFunc(subs, func(s *subscription.Subscription) bool { return isDerivativeAsset(s.Asset) })
					assert.Equal(t, -1, n, "the upgraded configuration should subscribe no perpetual contract without its pairs")
					return
				}
				// The cases share ex, so each also checks that a call keeps nothing from the last
				for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
					t.Run(a.String(), func(t *testing.T) {
						enabled, err := ex.GetEnabledPairs(a)
						require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
						require.NotEmptyf(t, enabled, "the upgraded configuration must enable %s pairs", a)
						// The cases share subs, which later cases search again
						for _, channel := range []string{subscription.TickerChannel, subscription.AllTradesChannel, subscription.CandlesChannel, subscription.OrderbookChannel, wsStatusChannel} {
							t.Run(channel, func(t *testing.T) {
								n := slices.IndexFunc(subs, func(s *subscription.Subscription) bool { return s.Channel == channel && s.Asset == a })
								assert.NotEqualf(t, -1, n, "the upgraded configuration should subscribe %s's %s channel", a, channel)
							})
						}
					})
				}
			})
		}
	}
}

func TestGetSubscriptionTemplate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		s    *subscription.Subscription
		exp  string
		err  error
	}{
		{name: "a request for each pair", s: &subscription.Subscription{Channel: subscription.TickerChannel}, exp: `{"channel":"ticker","symbol":"tBTCUSD"},{"channel":"ticker","symbol":"tETHUSD"},;`},
		{name: "a parameter the request sets itself", s: &subscription.Subscription{Channel: subscription.TickerChannel, Params: map[string]any{"symbol": "tLTCUSD"}}, err: errSubscriptionParamReserved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmpl, err := e.GetSubscriptionTemplate(tc.s)
			require.NoError(t, err, "GetSubscriptionTemplate must not error")
			var b strings.Builder
			err = tmpl.Execute(&b, map[string]any{
				"S": tc.s, "AssetPairs": map[asset.Item]currency.Pairs{asset.Spot: {currency.NewBTCUSD(), testETHUSD}},
				"PairSeparator": ",", "AssetSeparator": ";",
			})
			require.ErrorIs(t, err, tc.err, "the template must execute with the expected error")
			if tc.err == nil {
				assert.Equal(t, tc.exp, strings.TrimSpace(b.String()), "the template should write each pair's subscribe request")
			}
		})
	}
}

func TestKeepOwnPairs(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	for a, enabled := range map[asset.Item]currency.Pairs{asset.Spot: nil, asset.Margin: {currency.NewPairWithDelimiter("ETH", "USD", "-")}, asset.MarginFunding: nil, asset.USDTMarginedFutures: nil, asset.CoinMarginedFutures: nil} {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, enabled, true), "StorePairs must not error for %s", a)
	}
	named := currency.Pairs{currency.NewBTCUSD(), testETHUSD, testFundingUSD, testDerivativePair, testCoinMarginedPair, currency.EMPTYPAIR}
	everyAsset := func() map[asset.Item]currency.Pairs {
		return map[asset.Item]currency.Pairs{asset.Spot: named, asset.Margin: named, asset.MarginFunding: named, asset.USDTMarginedFutures: named, asset.CoinMarginedFutures: named}
	}
	for _, tc := range []struct {
		name       string
		s          *subscription.Subscription
		pairs, exp map[asset.Item]currency.Pairs
	}{
		{name: "all assets naming pairs", s: &subscription.Subscription{Asset: asset.All, Pairs: named}, pairs: everyAsset(), exp: map[asset.Item]currency.Pairs{
			asset.Spot: {currency.NewBTCUSD(), testETHUSD}, asset.Margin: {testETHUSD}, asset.MarginFunding: {testFundingUSD},
			asset.USDTMarginedFutures: {testDerivativePair}, asset.CoinMarginedFutures: {testCoinMarginedPair},
		}},
		{
			name: "all assets naming pairs, only spot enabled", s: &subscription.Subscription{Asset: asset.All, Pairs: named},
			pairs: map[asset.Item]currency.Pairs{asset.Spot: named}, exp: map[asset.Item]currency.Pairs{asset.Spot: {currency.NewBTCUSD(), testETHUSD}},
		},
		{
			name: "all assets naming one pair", s: &subscription.Subscription{Asset: asset.All, Pairs: named[:1]},
			pairs: map[asset.Item]currency.Pairs{asset.Spot: named[:1], asset.USDTMarginedFutures: named[:1]},
			exp:   map[asset.Item]currency.Pairs{asset.Spot: {currency.NewBTCUSD()}, asset.USDTMarginedFutures: {}},
		},
		{name: "all assets naming none", s: &subscription.Subscription{Asset: asset.All}, pairs: everyAsset(), exp: everyAsset()},
		{name: "one asset naming pairs", s: &subscription.Subscription{Asset: asset.Spot, Pairs: named}, pairs: everyAsset(), exp: everyAsset()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Empty(t, ex.keepOwnPairs(tc.s, tc.pairs), "keepOwnPairs should write nothing into the template")
			assert.Equal(t, tc.exp, tc.pairs, "keepOwnPairs should leave each asset only its own pairs when a subscription to all assets names them")
		})
	}
	t.Cleanup(func() {
		assert.Equal(t, currency.Pairs{currency.NewBTCUSD(), testETHUSD, testFundingUSD, testDerivativePair, testCoinMarginedPair, currency.EMPTYPAIR}, named, "keepOwnPairs should leave the subscription's pairs as they are")
	})
}

func TestSubToMap(t *testing.T) {
	t.Parallel()
	_, err := subToMap(&subscription.Subscription{Channel: subscription.CandlesChannel, Params: map[string]any{CandlesPeriodKey: 30}}, asset.MarginFunding, testFundingUSD)
	assert.ErrorIs(t, err, common.ErrTypeAssertFailure, "subToMap should error for a candle period that is not a string")
	// Each is tried with the values a request could hold under its name, and with two that none would
	reserved := map[string][]any{
		"channel":  {"ticker", "trades", "candles", "book", "status"},
		"key":      {"trade:1m:tBTCUSD", "trade:1m:fUSD:p30", "deriv:tBTCF0:USTF0"},
		"symbol":   {"tBTCUSD", "fUSD"},
		"pair":     {"BTCUSD"},
		"currency": {"USD"},
		"len":      {"25"},
		"event":    {"subscribe"},
		"subId":    {"1"},
	}
	for _, channel := range []string{"ticker:tBTCUSD", "ticker:fUSD", "trades:tBTCUSD", "trades:fUSD", "candles:trade:1m:tBTCUSD", "candles:trade:1m:fUSD:p30", "book:tBTCUSD:R0", "book:fUSD:P0", "status:deriv:tBTCF0:USTF0"} {
		s := fixtureSubscription(t, channel)
		for k, values := range reserved {
			for _, v := range slices.Concat(values, []any{"x", nil}) {
				t.Run(fmt.Sprintf("reserved %s as %v on %s", k, v, channel), func(t *testing.T) {
					t.Parallel()
					given := s.Clone()
					if given.Params == nil {
						given.Params = make(map[string]any)
					}
					given.Params[k] = v
					_, err := subToMap(given, given.Asset, given.Pairs[0])
					assert.ErrorIs(t, err, errSubscriptionParamReserved, "subToMap should refuse a reserved parameter")
				})
			}
		}
	}
	_, err = subToMap(&subscription.Subscription{Channel: subscription.TickerChannel}, asset.Options, currency.NewBTCUSD())
	assert.ErrorIs(t, err, asset.ErrNotSupported, "subToMap should refuse an asset Bitfinex has no symbol for")
	got, err := subToMap(&subscription.Subscription{Channel: "novel", Params: map[string]any{"freq": "F1"}}, asset.Spot, currency.NewPair(currency.NewCode("AVAX"), currency.USD))
	require.NoError(t, err, "subToMap must not error")
	assert.Equal(t, map[string]any{"channel": "novel", "freq": "F1", "symbol": "tAVAX:USD"}, got, "subToMap should pass other channels and parameters through, with the pair's symbol")
	t.Run("an order book without a precision", func(t *testing.T) {
		t.Parallel()
		book, err := subToMap(&subscription.Subscription{Channel: subscription.OrderbookChannel, Levels: 25}, asset.Spot, currency.NewBTCUSD())
		require.NoError(t, err, "subToMap must not error")
		assert.Equal(t, map[string]any{"channel": "book", "len": "25", "symbol": "tBTCUSD"}, book, "subToMap should send an order book's levels whether or not it has a precision")
	})
	// Serial, as subToMap is called again after these cases
	for a, p := range map[asset.Item]currency.Pair{asset.USDTMarginedFutures: testDerivativePair, asset.CoinMarginedFutures: testCoinMarginedPair} {
		t.Run(a.String()+" status", func(t *testing.T) {
			got, err = subToMap(&subscription.Subscription{Channel: wsStatusChannel}, a, p)
			require.NoErrorf(t, err, "subToMap must not error for %s's status", a)
			symbol, err := symbolFor(a, p)
			require.NoError(t, err, "symbolFor must not error")
			assert.Equalf(t, map[string]any{"channel": "status", "key": "deriv:" + symbol}, got, "subToMap should key %s's status by its derivative pair", a)
		})
	}
	_, err = subToMap(&subscription.Subscription{Channel: wsStatusChannel}, asset.Spot, currency.NewBTCUSD())
	assert.ErrorIs(t, err, errStatusChannelAsset, "subToMap should refuse the status of a pair that is not a derivative's")
	// Serial, as subToMap is called again after these cases
	for interval, timeFrame := range map[kline.Interval]string{kline.OneMin: "1m", kline.FourHour: "4h", kline.OneDay: "1D", kline.OneWeek: "1W", kline.TwoWeek: "14D", kline.OneMonth: "1M"} {
		t.Run(interval.Short()+" candles", func(t *testing.T) {
			got, err = subToMap(&subscription.Subscription{Channel: subscription.CandlesChannel, Interval: interval}, asset.Spot, currency.NewBTCUSD())
			require.NoErrorf(t, err, "subToMap must not error for %s candles", interval)
			assert.Equalf(t, map[string]any{"channel": "candles", "key": "trade:" + timeFrame + ":tBTCUSD"}, got, "subToMap should key %s candles by Bitfinex's time frame", interval)
		})
	}
	for interval, exp := range map[kline.Interval]string{kline.OneMin: "trade:1m:fUSD:p7", kline.OneHour: "trade:1h:fUSD:p7"} {
		t.Run(interval.Short()+" funding candles", func(t *testing.T) {
			t.Parallel()
			got, err := subToMap(&subscription.Subscription{Channel: subscription.CandlesChannel, Interval: interval, Params: map[string]any{CandlesPeriodKey: "p7"}}, asset.MarginFunding, testFundingUSD)
			require.NoError(t, err, "subToMap must not error for funding candles")
			assert.Equal(t, map[string]any{"channel": "candles", "key": exp}, got, "subToMap should key funding candles by the interval and period their subscription sets")
		})
	}
	_, err = subToMap(&subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.TwoHour}, asset.Spot, currency.NewBTCUSD())
	assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "subToMap should refuse candles of an interval Bitfinex has no time frame for")
}

func TestWebsocketSubscribe(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	subs := enabledFixtureSubscriptions(t, "ticker:tBTCUSD", "book:tBTCUSD:R0")
	ex, venue := newWebsocketTestExchange(t, subs)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		_, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
		assert.NoError(c, err, "GetTicker should find the subscribed ticker")
		book, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Spot)
		if assert.NoError(c, err, "GetOrderbook should find the subscribed book") {
			assert.NotEmpty(c, book.Bids, "the subscribed book should hold bids")
			assert.NotEmpty(c, book.Asks, "the subscribed book should hold asks")
		}
	}, 30*time.Second, 50*time.Millisecond, "the subscribed channels must deliver data")
	if !mockTests {
		// Bitfinex sends a busy book's checksum every few seconds
		assert.Never(t, func() bool { return len(recordedErrors(t, ex)) > 0 }, 10*time.Second, 100*time.Millisecond, "the book's checksums should match while it updates")
	}
	assert.Empty(t, recordedErrors(t, ex), "the subscribed channels should be handled without error, their checksums matching")
	if mockTests {
		confs := venue.events("conf")
		require.NotEmpty(t, confs, "each connection must configure its flags")
		// TIMESTAMP 32768 and OB_CHECKSUM 131072, as the docs number them
		assert.Equal(t, map[string]any{"event": "conf", "flags": float64(163840)}, confs[0], "the connection should ask for event times and checksums")
		requests := venue.events("subscribe")
		require.Len(t, requests, 2, "each subscription must be sent")
		for _, req := range requests {
			assert.NotEmpty(t, req["subId"], "a subscription should carry an ID to match its confirmation with")
		}
	}

	conn, err := ex.Websocket.GetConnection(wsPublicConnection)
	require.NoError(t, err, "GetConnection must not error")
	stored := ex.Websocket.GetSubscriptions().Public()
	require.Len(t, stored, 2, "both subscriptions must be stored")
	require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, stored), "UnsubscribeChannels must not error")
	assert.Empty(t, ex.Websocket.GetSubscriptions().Public(), "unsubscribing should forget the subscriptions")
	for _, s := range stored {
		_, ok := ex.wsChannels.idOf(conn, s)
		assert.Falsef(t, ok, "unsubscribing should forget %s's channel", s)
	}
	if mockTests {
		assert.Len(t, venue.events("unsubscribe"), 2, "each channel should be unsubscribed")
	}

	for _, tc := range []struct {
		name, channel, param, value string
		expanded                    bool
	}{
		{name: "one connection", channel: "ticker", param: "symbol", value: "tBTCUSD"},
		{name: "one connection, already expanded", channel: "ticker", param: "symbol", value: "tBTCUSD", expanded: true},
		{name: "one connection's candles", channel: "candles", param: "key", value: "trade:1m:tBTCUSD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			conn := &scriptedConnection{Connection: test}
			conn.script = []func(any) ([]byte, error){func(payload any) ([]byte, error) {
				req, _ := payload.(map[string]any)
				subID, _ := req["subId"].(string)
				assert.Equal(t, map[string]any{"event": "subscribe", "subId": subID, "channel": tc.channel, tc.param: tc.value}, req, "wsSubscribe should send the subscription's request")
				resp := []byte(`{"event":"subscribed","channel":"` + tc.channel + `","chanId":7,"` + tc.param + `":"` + tc.value + `","subId":"` + subID + `"}`)
				return resp, ex.wsHandleData(t.Context(), conn, resp)
			}}
			subs := enabledFixtureSubscriptions(t, tc.channel+":"+tc.value)
			if tc.expanded {
				subs[0].QualifiedChannel = `{"channel":"` + tc.channel + `","` + tc.param + `":"` + tc.value + `"}`
			}
			require.NoError(t, ex.wsSubscribe(t.Context(), conn, subs), "wsSubscribe must not error")
			stored := ex.Websocket.GetSubscriptions()
			require.Len(t, stored, 1, "wsSubscribe must record the subscription Bitfinex confirms")
			assert.Same(t, stored[0], ex.wsChannels.get(conn, 7), "wsSubscribe should map the confirmed channel to the subscription it records")
			assert.True(t, subscription.ExactKey{Subscription: enabledFixtureSubscriptions(t, tc.channel+":"+tc.value)[0]}.Match(subscription.ExactKey{Subscription: stored[0]}), "wsSubscribe should record the channel, asset, pair and interval it is given")
			if tc.expanded {
				assert.Same(t, subs[0], stored[0], "wsSubscribe should record the subscription it is given once expanded, as the manager checks its own")
			}
		})
	}

	several := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD(), testETHUSD}, QualifiedChannel: `{"channel":"ticker"}`}
	unreadable := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}, QualifiedChannel: `{`}
	reserved := &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}, Params: map[string]any{"symbol": "tLTCUSD"}}
	for _, tc := range []struct {
		name string
		s    *subscription.Subscription
		// err is nil where the error is the JSON implementation's
		err     error
		message string
	}{
		{name: "a subscription to several pairs", s: several, err: errSubscriptionNotSinglePair, message: several.String()},
		{name: "a subscription whose request cannot be read", s: unreadable, message: decodeError(t, `{`) + ": " + unreadable.String()},
		{name: "a subscription it cannot expand", s: reserved, err: errSubscriptionParamReserved, message: reserved.String()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			conn := &scriptedConnection{Connection: test}
			recorded := subscription.List{fixtureSubscription(t, "ticker:fUSD")}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, recorded...), "AddSuccessfulSubscriptions must not error")
			err := ex.wsSubscribe(t.Context(), conn, subscription.List{tc.s})
			require.Errorf(t, err, "wsSubscribe must refuse %s", tc.name)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "wsSubscribe should say why it refuses %s", tc.name)
			}
			assert.ErrorContainsf(t, err, tc.message, "wsSubscribe should name the subscription it refuses for %s", tc.name)
			assert.Equalf(t, recorded, ex.Websocket.GetSubscriptions(), "wsSubscribe should not record %s, and should keep the subscriptions recorded", tc.name)
			assert.Equalf(t, subscription.SubscribedState, recorded[0].State(), "wsSubscribe should leave the subscriptions recorded subscribed on refusing %s", tc.name)
			assert.Emptyf(t, conn.sent, "wsSubscribe should send no request for %s", tc.name)
		})
	}

	t.Run("shuts its websocket down when its test ends", func(t *testing.T) {
		t.Parallel()
		var owned *Exchange
		// A failing run's fallback, registered here so that it runs after the checks below
		t.Cleanup(func() {
			if owned != nil && owned.Websocket.IsEnabled() {
				assert.NoError(t, owned.Websocket.Disable(), "Websocket disable should not error")
			}
		})
		t.Run("owner", func(t *testing.T) {
			owned, _ = newWebsocketTestExchange(t, subscription.List{})
			require.True(t, owned.Websocket.IsConnected(), "Websocket must be connected during its test")
		})
		require.NotNil(t, owned, "The owner must set up an exchange")
		assert.False(t, owned.Websocket.IsEnabled(), "Websocket should be disabled once its test ends")
		assert.False(t, owned.Websocket.IsConnected(), "Websocket should be shut down once its test ends")
	})
}

func TestWebsocketChecksumResubscribes(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	if !mockTests {
		t.Skip("Bitfinex's checksums cannot be made to fail live")
	}
	subs := enabledFixtureSubscriptions(t, "book:tBTCUSD:R0")
	ex, venue := newWebsocketTestExchange(t, subs, withBadChecksum("book:tBTCUSD:R0"))
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Len(c, venue.events("subscribe"), 2, "the book should be resubscribed after failing its checksum")
		_, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Spot)
		assert.NoError(c, err, "the resubscribed book should be valid")
	}, 30*time.Second, 50*time.Millisecond, "the book must recover")
	assert.Len(t, venue.events("unsubscribe"), 1, "the failed channel should be unsubscribed before resubscribing")
	// Until its resync ends, a book's checksums go unchecked
	k := key.PairAsset{Base: currency.BTC.Item, Quote: currency.USD.Item, Asset: asset.Spot}
	assert.Eventually(t, func() bool { return !ex.wsBookResync.pending(k) }, 10*time.Second, 10*time.Millisecond, "the fresh snapshot should end the book's resync")
}

func TestWebsocketChecksumResubscribeRetries(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	if !mockTests {
		t.Skip("Bitfinex's checksums cannot be made to fail live")
	}
	subs := enabledFixtureSubscriptions(t, "book:tBTCUSD:R0")
	ex, venue := newWebsocketTestExchange(t, subs, withBadChecksum("book:tBTCUSD:R0"), withRefusedResubscriptions("book:tBTCUSD:R0", 1))
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Len(c, venue.events("subscribe"), 3, "the book should be subscribed again after its refused resubscription")
		_, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Spot)
		assert.NoError(c, err, "the resubscribed book should be valid")
	}, 30*time.Second, 50*time.Millisecond, "the book must recover from a refused resubscription")
	assert.Len(t, venue.events("unsubscribe"), 1, "a retry should subscribe the channel its refused resubscription left unsubscribed")
	assert.Len(t, ex.Websocket.GetSubscriptions().Public(), 1, "the manager should keep the book's subscription throughout")
}

func TestWebsocketRenewChannel(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	t.Run("a refused subscription and its retry", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("renewing a channel needs the mock's replies")
		}
		subs := enabledFixtureSubscriptions(t, "ticker:tBTCUSD")
		ex, venue := newWebsocketTestExchange(t, subs, withRefusedResubscriptions("ticker:tBTCUSD", 1))
		conn, err := ex.Websocket.GetConnection(wsPublicConnection)
		require.NoError(t, err, "GetConnection must not error")
		stored := ex.Websocket.GetSubscriptions().Public()
		require.Len(t, stored, 1, "the ticker's subscription must be stored")
		s := stored[0]
		first, ok := ex.wsChannels.idOf(conn, s)
		require.True(t, ok, "the ticker's channel must be confirmed")

		ex.wsChannels.markFailed(conn, s, 1)
		assert.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), websocket.ErrSubscriptionFailure, "a renewal whose subscription is refused should error")
		_, ok = ex.wsChannels.idOf(conn, s)
		assert.False(t, ok, "a refused renewal should leave the channel unsubscribed")
		assert.True(t, isParked(ex.wsChannels, conn, s), "a refused renewal should park the subscription for its retry")
		require.NoError(t, ex.wsRenewChannel(t.Context(), conn, s, 1), "retrying the renewal must not error")
		renewed, ok := ex.wsChannels.idOf(conn, s)
		require.True(t, ok, "a renewal must map the channel Bitfinex gives it")
		assert.NotEqual(t, first, renewed, "a renewal should map the new channel")
		assert.False(t, isParked(ex.wsChannels, conn, s), "a renewal should unpark the subscription once subscribed")
		assert.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), errWebsocketChannelRenewed, "a renewal should leave the channel it renewed alone")
		assert.Len(t, venue.events("unsubscribe"), 1, "a retry should not unsubscribe a channel already unsubscribed, or already renewed")
		assert.Len(t, venue.events("subscribe"), 3, "each renewal should subscribe the channel")

		ex.wsChannels.markFailed(conn, s, 2)
		require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, stored), "UnsubscribeChannels must not error")
		assert.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 2), errWebsocketChannelDropped, "a channel the manager unsubscribed should not be renewed")
		assert.Len(t, venue.events("subscribe"), 3, "a dropped channel should not be subscribed")

		require.NoError(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{s.Clone()}), "SubscribeToChannels must not error")
		since, ok := ex.wsChannels.idOf(conn, s)
		require.True(t, ok, "the equal subscription's channel must be confirmed")
		ex.wsChannels.markFailed(conn, ex.wsChannels.get(conn, since), 2)
		assert.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 2), errWebsocketChannelDropped, "a renewal should follow its own subscription, not an equal one subscribed since")
		assert.Len(t, venue.events("subscribe"), 4, "a dropped renewal should not subscribe")
		assert.Len(t, venue.events("unsubscribe"), 2, "a dropped renewal should not unsubscribe the channel of an equal subscription")
	})

	t.Run("a channel Bitfinex does not unsubscribe", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){func(any) ([]byte, error) {
			return []byte(`{"event":"error","msg":"unsubscribe: failed","code":10000,"chanId":7}`), nil
		}}}
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		confirmChannel(t, ex.wsChannels, conn, 7, s)
		ex.wsChannels.markFailed(conn, s, 1)
		assert.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), errWebsocketUnsubscribe, "wsRenewChannel should report a channel Bitfinex does not unsubscribe")
		assert.Same(t, s, ex.wsChannels.get(conn, 7), "a channel Bitfinex does not unsubscribe should stay mapped")
		assert.False(t, isParked(ex.wsChannels, conn, s), "a channel Bitfinex does not unsubscribe should not be parked")
		assert.Empty(t, conn.sent, "a channel Bitfinex does not unsubscribe should not be subscribed again")
	})

	for _, tc := range []struct {
		name string
		// shared is whether the channel carries margin's book too
		shared bool
		rest   bool
	}{
		{name: "a book its channel loaded"},
		{name: "a book REST has loaded since", rest: true},
		{name: "the books a shared channel loaded", shared: true},
		{name: "the books of a shared channel that REST has loaded since", shared: true, rest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){
				func(any) ([]byte, error) { return []byte(`{"event":"unsubscribed","status":"OK","chanId":7}`), nil },
				func(any) ([]byte, error) {
					return []byte(`{"event":"error","msg":"subscribe: failed","code":10300}`), nil
				},
			}}
			s := fixtureSubscription(t, "book:tBTCUSD:R0")
			s.QualifiedChannel = `{"channel":"book","symbol":"tBTCUSD","prec":"R0","len":"25"}`
			assets := []asset.Item{asset.Spot}
			if tc.shared {
				assets = append(assets, asset.Margin)
				ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
			}
			confirmChannel(t, ex.wsChannels, conn, 7, s)
			ex.wsChannels.markFailed(conn, s, 1)
			for _, a := range assets {
				loadTestBook(t, ex, a, tc.rest)
			}
			require.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), websocket.ErrSubscriptionFailure, "wsRenewChannel must report a refused subscription")
			for _, a := range assets {
				_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), a)
				if tc.rest {
					assert.NoErrorf(t, err, "wsRenewChannel should leave the %s book REST has loaded valid", a)
				} else {
					assert.ErrorIsf(t, err, errWebsocketBookNotUpdated, "wsRenewChannel should invalidate the %s book its channel no longer updates", a)
				}
			}
		})
	}

	t.Run("a channel the manager could unsubscribe meanwhile", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		// Between the channel's unsubscription and its replacement's request the manager would find nothing to unsubscribe, and
		// leave the replacement streaming, so it waits for the attempt to end
		reply := func(resp string) func(any) ([]byte, error) {
			return func(any) ([]byte, error) {
				if !assert.Falsef(t, ex.wsRenewMu.TryRLock(), "wsRenewChannel should hold off the manager until it is sent %s", resp) {
					ex.wsRenewMu.RUnlock()
				}
				return []byte(resp), nil
			}
		}
		conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){
			reply(`{"event":"unsubscribed","status":"OK","chanId":7}`),
			reply(`{"event":"subscribed","channel":"ticker","chanId":8,"symbol":"tBTCUSD"}`),
		}}
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		s.QualifiedChannel = `{"channel":"ticker","symbol":"tBTCUSD"}`
		confirmChannel(t, ex.wsChannels, conn, 7, s)
		ex.wsChannels.markFailed(conn, s, 1)
		require.NoError(t, ex.wsRenewChannel(t.Context(), conn, s, 1), "wsRenewChannel must not error")
		assert.Empty(t, conn.script, "wsRenewChannel should send both of its requests")
		if assert.True(t, ex.wsRenewMu.TryLock(), "wsRenewChannel should let the manager go on once it returns") {
			ex.wsRenewMu.Unlock()
		}
	})

	t.Run("a channel the manager unsubscribes as its renewal waits", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		confirmChannel(t, ex.wsChannels, conn, 7, s)
		ex.wsChannels.markFailed(conn, s, 1)
		renewed := make(chan error, 1)
		conn.script = []func(any) ([]byte, error){func(any) ([]byte, error) {
			go func() { renewed <- ex.wsRenewChannel(t.Context(), conn, s, 1) }()
			// A renewal waiting for the manager turns new readers away
			require.Eventually(t, func() bool {
				if ex.wsRenewMu.TryRLock() {
					ex.wsRenewMu.RUnlock()
					return false
				}
				return true
			}, 10*time.Second, time.Millisecond, "the renewal must wait for the manager")
			return []byte(`{"event":"unsubscribed","status":"OK","chanId":7}`), nil
		}}
		require.NoError(t, ex.wsUnsubscribeChannel(t.Context(), conn, s), "wsUnsubscribeChannel must not error")
		assert.ErrorIs(t, <-renewed, errWebsocketChannelDropped, "wsRenewChannel should report a channel the manager has unsubscribed meanwhile")
		assert.Empty(t, conn.sent, "wsRenewChannel should send nothing for a channel the manager has unsubscribed meanwhile")
	})

	t.Run("a channel unsubscribed after its renewal stopped waiting", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		var requests []any
		reply := func(resp string, err error) func(any) ([]byte, error) {
			return func(payload any) ([]byte, error) {
				requests = append(requests, payload)
				return []byte(resp), err
			}
		}
		conn.script = []func(any) ([]byte, error){reply(``, websocket.ErrSignatureTimeout), reply(`{"event":"subscribed","channel":"ticker","chanId":8,"symbol":"tBTCUSD"}`, nil)}
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		s.QualifiedChannel = `{"channel":"ticker","symbol":"tBTCUSD"}`
		confirmChannel(t, ex.wsChannels, conn, 7, s)
		ex.wsChannels.markFailed(conn, s, 2)
		require.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 2), websocket.ErrSignatureTimeout, "wsRenewChannel must report an unsubscription without a reply")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"event":"unsubscribed","status":"OK","chanId":7}`)), "the confirmation still to come must be handled")
		assert.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), errWebsocketChannelDropped, "an earlier resync's renewal should leave the channel to the later one's")
		require.NoError(t, ex.wsRenewChannel(t.Context(), conn, s, 2), "wsRenewChannel must not error once Bitfinex subscribes the channel")
		require.Len(t, requests, 2, "the renewal must send a request each time")
		assert.Equal(t, &wsUnsubscribeRequest{Event: "unsubscribe", ChannelID: 7}, requests[0], "the renewal should unsubscribe the channel first")
		assert.Subset(t, requests[1], map[string]any{"event": "subscribe", "symbol": "tBTCUSD"}, "the retry should subscribe the channel, already unsubscribed")
	})

	t.Run("a channel whose replacement was confirmed late", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		unsubscribed := func(any) ([]byte, error) { return []byte(`{"event":"unsubscribed","status":"OK","chanId":7}`), nil }
		var subID string
		conn.script = []func(any) ([]byte, error){unsubscribed, func(payload any) ([]byte, error) {
			subID, _ = payload.(map[string]any)["subId"].(string)
			return nil, websocket.ErrSignatureTimeout
		}}
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		s.QualifiedChannel = `{"channel":"ticker","symbol":"tBTCUSD"}`
		confirmChannel(t, ex.wsChannels, conn, 7, s)
		ex.wsChannels.markFailed(conn, s, 1)
		require.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), websocket.ErrSignatureTimeout, "wsRenewChannel must report a subscription without a reply")
		// Bitfinex gives the replacement the ID of the channel it replaces
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"event":"subscribed","channel":"ticker","chanId":7,"symbol":"tBTCUSD","subId":"`+subID+`"}`)), "the confirmation still to come must be handled")
		assert.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), errWebsocketChannelRenewed, "wsRenewChannel should report a channel already renewed")
		ex.wsChannels.markFailed(conn, s, 2)
		assert.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), errWebsocketChannelRenewed, "an earlier resync's renewal should leave a channel that has failed since to the later one's")
		assert.Empty(t, conn.sent, "wsRenewChannel should send nothing for a channel already renewed")
		assert.Same(t, s, ex.wsChannels.get(conn, 7), "wsRenewChannel should leave a channel already renewed mapped")

		conn.script = []func(any) ([]byte, error){unsubscribed, func(any) ([]byte, error) {
			return []byte(`{"event":"subscribed","channel":"ticker","chanId":7,"symbol":"tBTCUSD"}`), nil
		}}
		require.NoError(t, ex.wsRenewChannel(t.Context(), conn, s, 2), "wsRenewChannel must not error for a later renewal of the channel")
		assert.Empty(t, conn.script, "wsRenewChannel should unsubscribe a renewed channel that needs renewing again, and subscribe its replacement")
	})
}

// matchingConnection runs matched when the reader hands a reply to the request awaiting it
type matchingConnection struct {
	websocket.Connection
	matched func()
}

func (c *matchingConnection) RequireMatchWithData(_ any, _ []byte) error {
	c.matched()
	return nil
}

// scriptedConnection is a connection answering the requests awaiting replies with its script, in turn, and recording
// the messages sent without awaiting one, as encoded
type scriptedConnection struct {
	websocket.Connection
	script []func(payload any) ([]byte, error)
	sent   []string
}

// SendJSONMessage records the message
func (c *scriptedConnection) SendJSONMessage(_ context.Context, _ request.EndpointLimit, data any) error {
	msg, err := json.Marshal(data)
	if err != nil {
		return err
	}
	c.sent = append(c.sent, string(msg))
	return nil
}

// SendMessageReturnResponse answers a request with the next reply of the script. It refuses a request the script has no
// reply for, recording it as sent too, so that a test expecting none sees it, unless the request's context has ended,
// whose error it returns, as a wait does. It also refuses a request whose wait nothing can cancel, recording why
// instead, so that a test expecting that very request sees it as well
func (c *scriptedConnection) SendMessageReturnResponse(ctx context.Context, epl request.EndpointLimit, _, payload any) ([]byte, error) {
	if ctx.Done() == nil {
		err := fmt.Errorf("request %v sent without its caller's context", payload)
		c.sent = append(c.sent, err.Error())
		return nil, err
	}
	if len(c.script) == 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, common.AppendError(fmt.Errorf("unscripted request %v", payload), c.SendJSONMessage(ctx, epl, payload))
	}
	reply := c.script[0]
	c.script = c.script[1:]
	return reply(payload)
}

func TestWebsocketSendSubscribe(t *testing.T) {
	t.Parallel()
	const refused = `{"event":"error","msg":"symbol: invalid","code":10300}`
	newTicker := func() *subscription.Subscription {
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		s.QualifiedChannel = `{"channel":"ticker","symbol":"tBTCUSD"}`
		return s
	}
	for _, tc := range []struct {
		name    string
		carried *subscription.Subscription
		// pending is whether Bitfinex has yet to confirm an earlier request for the channel
		pending bool
		reply   string
		waitErr error
		err     error
		message string
	}{
		{name: "a subscription Bitfinex confirms", reply: `{"event":"subscribed","channel":"ticker","chanId":8,"symbol":"tBTCUSD"}`},
		{name: "a subscription Bitfinex refuses", reply: refused, err: websocket.ErrSubscriptionFailure, message: "symbol: invalid (code 10300)"},
		{name: "a duplicate of its own channel", carried: newTicker(), reply: `{"event":"error","msg":"subscribe: dup","code":10301,"chanId":7}`},
		{name: "a duplicate of another channel", carried: fixtureSubscription(t, "ticker:fUSD"), reply: `{"event":"error","msg":"subscribe: dup","code":10301,"chanId":7}`, err: websocket.ErrSubscriptionFailure, message: "subscribe: dup (code 10301)"},
		{name: "a duplicate of a channel Bitfinex has yet to confirm", pending: true, reply: `{"event":"error","msg":"subscribe: dup","code":10301,"chanId":7}`, err: websocket.ErrSubscriptionFailure, message: "subscribe: dup (code 10301)"},
		{name: "a duplicate of a channel it has not requested", reply: `{"event":"error","msg":"subscribe: dup","code":10301,"chanId":7}`, err: websocket.ErrSubscriptionFailure, message: "subscribe: dup (code 10301)"},
		{name: "another refusal naming its own channel", carried: newTicker(), reply: `{"event":"error","msg":"subscribe: failed","code":10300,"chanId":7}`, err: websocket.ErrSubscriptionFailure, message: "subscribe: failed (code 10300)"},
		{name: "a subscription without a reply", waitErr: websocket.ErrSignatureTimeout, err: websocket.ErrSignatureTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			conn := &scriptedConnection{Connection: test}
			if tc.carried != nil {
				confirmChannel(t, ex.wsChannels, conn, 7, tc.carried)
			}
			if tc.pending {
				ex.wsChannels.addPending("earlier", conn, newTicker())
			}
			conn.script = []func(any) ([]byte, error){func(payload any) ([]byte, error) {
				assert.Equal(t, map[string]any{"event": "subscribe", "subId": "request", "channel": "ticker", "symbol": "tBTCUSD"}, payload, "wsSendSubscribe should send the subscription's request with its ID")
				return []byte(tc.reply), tc.waitErr
			}}
			s := newTicker()
			err := ex.wsSendSubscribe(t.Context(), conn, s, "request")
			require.ErrorIsf(t, err, tc.err, "wsSendSubscribe must report the outcome of %s", tc.name)
			if tc.message != "" {
				assert.ErrorContainsf(t, err, tc.message, "wsSendSubscribe should report Bitfinex's message and code for %s", tc.name)
			}
			if tc.carried != nil {
				exp := wsMappedChannel{sub: tc.carried, subID: "7"}
				if tc.err == nil {
					exp = wsMappedChannel{sub: s, subID: "request"}
				}
				got := ex.wsChannels.channels[wsChannelKey{conn: conn, id: 7}]
				assert.Same(t, exp.sub, got.sub, "only a duplicate of its own channel should take the channel over")
				assert.Equal(t, exp.subID, got.subID, "a channel taken over should be the request's that took it over")
			}
			// The reader, which this test leaves out, forgets a request once Bitfinex replies to it
			mapped, err := ex.wsChannels.confirm("request", conn, 9)
			require.NoError(t, err, "wsSendSubscribe must leave its request pending until the reader handles a reply")
			assert.True(t, mapped, "a confirmation arriving after its wait ended should map its channel")
			if tc.pending {
				mapped, err := ex.wsChannels.confirm("earlier", conn, 7)
				require.NoError(t, err, "wsSendSubscribe must leave an earlier request pending")
				assert.True(t, mapped, "an earlier request's confirmation should map its channel, though a later request was refused as its duplicate")
			}
		})
	}

	refuse := func(t *testing.T, s *subscription.Subscription) error {
		t.Helper()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		err := ex.wsSendSubscribe(t.Context(), conn, s, "request")
		assert.Empty(t, conn.sent, "wsSendSubscribe should not send a request it refuses")
		assert.Empty(t, ex.wsChannels.pending, "wsSendSubscribe should leave no request it did not send pending")
		return err
	}
	for kind, s := range map[string]*subscription.Subscription{"ticker": newTicker(), "book": expandedBook(t, asset.Spot, currency.NewBTCUSD(), 25, "R0")} {
		for has, pairs := range map[string]currency.Pairs{"no list of pairs": nil, "an empty list of pairs": {}, "several pairs": {currency.NewBTCUSD(), testETHUSD}} {
			t.Run("a "+kind+" with "+has, func(t *testing.T) {
				t.Parallel()
				given := s.Clone()
				given.Pairs = pairs
				assert.ErrorIsf(t, refuse(t, given), errSubscriptionNotSinglePair, "wsSendSubscribe should refuse a %s with %s", kind, has)
			})
		}
		for has, request := range map[string]string{"null": `null`, "null between spaces": ` null `, "no fields": `{}`, "a space for its fields": `{ }`} {
			t.Run("a "+kind+" whose request has "+has, func(t *testing.T) {
				t.Parallel()
				given := s.Clone()
				given.QualifiedChannel = request
				assert.ErrorIsf(t, refuse(t, given), errSubscriptionRequestEmpty, "wsSendSubscribe should refuse a %s whose request has %s as empty", kind, has)
			})
		}
		t.Run("a "+kind+" whose request it cannot read", func(t *testing.T) {
			t.Parallel()
			given := s.Clone()
			given.QualifiedChannel = `{`
			assert.EqualErrorf(t, refuse(t, given), decodeError(t, `{`), "wsSendSubscribe should report the error decoding a %s's request", kind)
		})
	}
	t.Run("a reply it cannot decode", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){func(any) ([]byte, error) { return []byte(`{`), nil }}}
		assert.EqualError(t, ex.wsSendSubscribe(t.Context(), conn, newTicker(), "undecodable"), decodeError(t, `{`), "wsSendSubscribe should report the error decoding a reply, rather than a refusal")
	})
	t.Run("an ended context", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		assert.ErrorIs(t, ex.wsSendSubscribe(ctx, &scriptedConnection{Connection: test}, newTicker(), "request"), context.Canceled, "wsSendSubscribe should wait for its reply with its caller's context")
	})
}

func TestWebsocketUnsubscribeChannel(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	t.Run("a confirmed channel", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		s := fixtureSubscription(t, "book:tBTCUSD:R0")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		confirmChannel(t, ex.wsChannels, conn, 7, s)
		loadTestBook(t, ex, asset.Spot, false)
		var requests []any
		reply := func(resp string) func(any) ([]byte, error) {
			return func(payload any) ([]byte, error) {
				requests = append(requests, payload)
				return []byte(resp), nil
			}
		}
		conn.script = []func(any) ([]byte, error){
			reply(`{"event":"error","msg":"unsubscribe: failed","code":10000,"chanId":7}`),
			reply(`{"event":"unsubscribed","status":"OK","chanId":7}`),
		}
		require.ErrorIs(t, ex.wsUnsubscribeChannel(t.Context(), conn, s), errWebsocketUnsubscribe, "wsUnsubscribeChannel must report a channel Bitfinex does not unsubscribe")
		assert.Same(t, s, ex.wsChannels.get(conn, 7), "a channel Bitfinex does not unsubscribe should stay mapped")
		assert.Same(t, s, ex.Websocket.GetSubscription(s), "a channel Bitfinex does not unsubscribe should stay recorded")
		_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Spot)
		assert.NoError(t, err, "the book of a channel Bitfinex does not unsubscribe should stay valid")

		require.NoError(t, ex.wsUnsubscribeChannel(t.Context(), conn, s), "wsUnsubscribeChannel must not error once Bitfinex unsubscribes the channel")
		assert.Equal(t, slices.Repeat([]any{&wsUnsubscribeRequest{Event: "unsubscribe", ChannelID: 7}}, 2), requests, "wsUnsubscribeChannel should unsubscribe the subscription's channel each time")
		assert.Nil(t, ex.wsChannels.get(conn, 7), "wsUnsubscribeChannel should forget the channel")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "wsUnsubscribeChannel should forget the subscription")
		assert.Equal(t, subscription.UnsubscribedState, s.State(), "wsUnsubscribeChannel should mark the subscription unsubscribed")
		_, err = orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Spot)
		assert.ErrorIs(t, err, errWebsocketBookNotUpdated, "wsUnsubscribeChannel should invalidate the book, which nothing updates any longer")
	})

	t.Run("a channel Bitfinex has not confirmed", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		ex.wsChannels.addPending("late", conn, s)
		require.NoError(t, ex.wsUnsubscribeChannel(t.Context(), conn, s), "wsUnsubscribeChannel must not error without a channel to unsubscribe")
		assert.Empty(t, conn.sent, "wsUnsubscribeChannel should send no request without a channel to unsubscribe")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "wsUnsubscribeChannel should forget the subscription")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"event":"subscribed","channel":"ticker","chanId":8,"symbol":"tBTCUSD","subId":"late"}`)), "a confirmation still to come must be handled")
		assert.Equal(t, []string{`{"event":"unsubscribe","chanId":8}`}, conn.sent, "a confirmation still to come should have its channel unsubscribed")
		assert.Nil(t, ex.wsChannels.get(conn, 8), "a confirmation still to come should not map its channel")
	})

	t.Run("margin's own channel once margin shares spot's", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		scripted := &scriptedConnection{Connection: test}
		conn := &stateConnection{Connection: scripted, connected: true}
		s, own := expandedBook(t, asset.Spot, currency.NewBTCUSD(), 25, "R0"), expandedBook(t, asset.Margin, currency.NewBTCUSD(), 100, "R0")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s, own), "AddSuccessfulSubscriptions must not error")
		confirmChannel(t, ex.wsChannels, conn, 7, s)
		confirmChannel(t, ex.wsChannels, conn, 8, own)
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[7,[[1,100,1],[2,101,-1]],1792128962861]`)), "spot's snapshot must load")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[8,[[1,100,1],[3,90,1],[2,101,-1]],1792128962861]`)), "margin's deeper snapshot must load")

		ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
		scripted.script = []func(any) ([]byte, error){
			func(any) ([]byte, error) { return []byte(`{"event":"unsubscribed","status":"OK","chanId":8}`), nil },
			func(any) ([]byte, error) { return []byte(`{"event":"unsubscribed","status":"OK","chanId":7}`), nil },
			func(payload any) ([]byte, error) {
				subID, _ := payload.(map[string]any)["subId"].(string)
				resp := []byte(`{"event":"subscribed","channel":"book","chanId":9,"symbol":"tBTCUSD","prec":"R0","len":"25","subId":"` + subID + `"}`)
				return resp, ex.wsHandleData(t.Context(), conn, resp)
			},
		}
		require.NoError(t, ex.wsUnsubscribeChannel(t.Context(), conn, own), "wsUnsubscribeChannel must not error")
		_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Margin)
		assert.ErrorIs(t, err, errWebsocketBookNotUpdated, "wsUnsubscribeChannel should invalidate the book margin's own channel loaded, whose deeper orders spot's does not update")
		_, err = orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Spot)
		assert.NoError(t, err, "wsUnsubscribeChannel should leave spot's book valid")

		require.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(`[7,[4,99,1],1792128962862]`)), orderbook.ErrOrderbookInvalid, "spot's next update must find margin's book invalid")
		waitForRenewals(t, ex)
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[9,[[1,100,1],[4,99,1],[2,101,-1]],1792128962863]`)), "the renewed channel's snapshot must load")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			book, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), a)
			require.NoErrorf(t, err, "the %s book must be valid once spot's channel is renewed", a)
			assert.Equalf(t, orderbook.Levels{{ID: 1, Price: 100, Amount: 1}, {ID: 4, Price: 99, Amount: 1}}, book.Bids, "the %s book should hold the renewed channel's bids alone", a)
		}
	})

	t.Run("a channel a renewal left unsubscribed", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		s := fixtureSubscription(t, "book:tBTCUSD:R0")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		confirmChannel(t, ex.wsChannels, conn, 7, s)
		loadTestBook(t, ex, asset.Spot, false)
		ex.wsChannels.park(conn, 7)
		require.NoError(t, ex.wsUnsubscribeChannel(t.Context(), conn, s), "wsUnsubscribeChannel must not error without a channel to unsubscribe")
		assert.Empty(t, conn.sent, "wsUnsubscribeChannel should send no request without a channel to unsubscribe")
		assert.False(t, isParked(ex.wsChannels, conn, s), "wsUnsubscribeChannel should leave no subscription for the renewal to subscribe again")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "wsUnsubscribeChannel should forget the subscription")
		_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Spot)
		assert.ErrorIs(t, err, errWebsocketBookNotUpdated, "wsUnsubscribeChannel should invalidate the book the renewal will not load again")
	})

	t.Run("a channel whose earlier unsubscription is confirmed meanwhile", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		confirmChannel(t, ex.wsChannels, conn, 7, s)
		conn.script = []func(any) ([]byte, error){func(any) ([]byte, error) {
			require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"event":"unsubscribed","status":"OK","chanId":7}`)), "the earlier confirmation must be handled")
			require.True(t, isParked(ex.wsChannels, conn, s), "the earlier confirmation must park the channel")
			return []byte(`{"event":"error","msg":"unsubscribe: invalid","code":10400,"chanId":7}`), nil
		}}
		require.NoError(t, ex.wsUnsubscribeChannel(t.Context(), conn, s), "wsUnsubscribeChannel must not error for a channel Bitfinex no longer has")
		assert.False(t, isParked(ex.wsChannels, conn, s), "wsUnsubscribeChannel should leave no subscription for a renewal to subscribe again")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "wsUnsubscribeChannel should forget the subscription")
	})

	t.Run("a subscription while none is stored", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		require.ErrorIs(t, ex.wsUnsubscribeChannel(t.Context(), conn, s), subscription.ErrNotFound, "wsUnsubscribeChannel must report a subscription that is not stored")
		assert.Empty(t, conn.sent, "wsUnsubscribeChannel should send no request for a subscription that is not stored")
		assert.Equal(t, subscription.InactiveState, s.State(), "a subscription that is not stored should not be marked unsubscribed")
	})

	for _, channel := range []string{"book:tBTCUSD:R0", "ticker:tBTCUSD"} {
		for has, pairs := range map[string]currency.Pairs{"no list of pairs": nil, "an empty list of pairs": {}, "another pair": {testETHUSD}, "several pairs": {currency.NewBTCUSD(), testETHUSD}} {
			t.Run("a subscription with "+has+" whose key finds "+channel, func(t *testing.T) {
				t.Parallel()
				ex, test := newChannelTestExchange(t)
				conn := &scriptedConnection{Connection: test}
				s := fixtureSubscription(t, channel)
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
				confirmChannel(t, ex.wsChannels, conn, 7, s)
				loadTestBook(t, ex, asset.Spot, false)
				given := s.Clone()
				given.Pairs, given.Key = pairs, subscription.IgnoringPairsKey{Subscription: given}
				require.Same(t, s, ex.Websocket.GetSubscription(given), "the subscription's key must find the stored one")

				require.ErrorIs(t, ex.wsUnsubscribeChannel(t.Context(), conn, given), subscription.ErrNotFound, "wsUnsubscribeChannel must report a subscription that is not stored")
				assert.Empty(t, conn.sent, "wsUnsubscribeChannel should send no request for a subscription that is not stored")
				assert.Same(t, s, ex.wsChannels.get(conn, 7), "the stored subscription's channel should stay mapped")
				assert.Equal(t, subscription.List{s}, ex.Websocket.GetSubscriptions(), "the stored subscription should stay stored")
				assert.Equal(t, subscription.SubscribedState, s.State(), "the stored subscription should stay marked subscribed")
				assert.Equal(t, subscription.SubscribedState, given.State(), "a subscription that is not stored should not be marked unsubscribed")
				_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Spot)
				assert.NoError(t, err, "a valid book should stay valid")
			})
		}
	}

	for has, pairs := range map[string]currency.Pairs{"no list of pairs": nil, "an empty list of pairs": {}, "several pairs": {currency.NewBTCUSD(), testETHUSD}} {
		t.Run("a book a program has stored with "+has, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			conn := &scriptedConnection{Connection: test}
			s := expandedBook(t, asset.Spot, currency.NewBTCUSD(), 25, "R0")
			s.Pairs = pairs
			require.NoError(t, ex.Websocket.AddSubscriptions(conn, s), "AddSubscriptions must not error")
			require.NoError(t, ex.wsUnsubscribeChannel(t.Context(), conn, s), "wsUnsubscribeChannel must not error for a subscription that cannot have a channel")
			assert.Empty(t, conn.sent, "wsUnsubscribeChannel should send no request without a channel to unsubscribe")
			assert.Empty(t, ex.Websocket.GetSubscriptions(), "wsUnsubscribeChannel should forget the subscription")
		})
	}

	for _, tc := range []struct {
		name string
		// change alters the stored subscription or the copy of it given
		change func(stored, given *subscription.Subscription) error
		err    error
	}{
		{name: "a copy", change: func(_, _ *subscription.Subscription) error { return nil }},
		{name: "a copy never subscribed", change: func(_, given *subscription.Subscription) error { return given.SetState(subscription.InactiveState) }},
		{name: "a copy already marked unsubscribed", change: func(_, given *subscription.Subscription) error { return given.SetState(subscription.UnsubscribedState) }},
		{name: "a copy of one already marked unsubscribed", change: func(stored, _ *subscription.Subscription) error {
			return stored.SetState(subscription.UnsubscribedState)
		}, err: subscription.ErrInStateAlready},
		{name: "a copy whose pair is written another way", change: func(_, given *subscription.Subscription) error {
			given.Pairs = given.Pairs.Format(currency.PairFormat{Delimiter: "-"})
			return nil
		}},
		{name: "a copy whose request has its fields in another order", change: func(_, given *subscription.Subscription) error {
			given.QualifiedChannel = `{"symbol":"tBTCUSD","prec":"R0","len":"25","channel":"book"}`
			return nil
		}},
	} {
		for keyed, key := range map[string]any{"a default key": nil, "a plain key": "bitcoin"} {
			t.Run(tc.name+" under "+keyed, func(t *testing.T) {
				t.Parallel()
				ex, test := newChannelTestExchange(t)
				var requests []any
				conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){func(payload any) ([]byte, error) {
					requests = append(requests, payload)
					return []byte(`{"event":"unsubscribed","status":"OK","chanId":7}`), nil
				}}}
				s := expandedBook(t, asset.Spot, currency.NewBTCUSD(), 25, "R0")
				s.Key = key
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
				confirmChannel(t, ex.wsChannels, conn, 7, s)
				ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
				for _, a := range []asset.Item{asset.Spot, asset.Margin} {
					loadTestBook(t, ex, a, false)
				}
				given := s.Clone()
				given.Key = key
				require.NoError(t, tc.change(s, given), "the change must not error")

				require.ErrorIs(t, ex.wsUnsubscribeChannel(t.Context(), conn, given), tc.err, "wsUnsubscribeChannel must return the error of marking the stored subscription, if any")
				assert.Equal(t, []any{&wsUnsubscribeRequest{Event: "unsubscribe", ChannelID: 7}}, requests, "wsUnsubscribeChannel should unsubscribe the stored subscription's channel once")
				assert.Nil(t, ex.wsChannels.get(conn, 7), "wsUnsubscribeChannel should forget the channel")
				assert.Empty(t, ex.Websocket.GetSubscriptions(), "wsUnsubscribeChannel should forget the subscription")
				assert.Equal(t, subscription.UnsubscribedState, s.State(), "the stored subscription should be marked unsubscribed")
				assert.Equal(t, subscription.UnsubscribedState, given.State(), "the copy should be marked unsubscribed")
				for _, a := range []asset.Item{asset.Spot, asset.Margin} {
					_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), a)
					assert.ErrorIsf(t, err, errWebsocketBookNotUpdated, "the %s book the channel carried should be invalid", a)
				}
			})
		}
	}

	for _, tc := range []struct {
		name string
		// plain stores the subscriptions under plain keys and removes them by flushes, rather than by copies whose keys
		// ignore their pairs
		plain bool
	}{
		{name: "copies whose keys ignore their pairs"},
		{name: "subscriptions stored under plain keys", plain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bases := []string{"BTC", "ETH", "LTC", "XRP", "SOL", "ADA", "DOT", "XLM"}
			subs := make(subscription.List, len(bases))
			for i, base := range bases {
				subs[i] = expandedBook(t, asset.Spot, currency.NewPair(currency.NewCode(base), currency.USD), 25, "R0")
				if tc.plain {
					subs[i].Key = base
				}
			}
			ex, venue := newWebsocketTestExchange(t, subs)
			for i := range subs {
				subs[i] = ex.wsStoredSubscription(subs[i])
				if tc.plain {
					require.Equal(t, bases[i], subs[i].Key, "the manager must store the subscription under its plain key")
				}
			}
			conn, err := ex.Websocket.GetConnection(wsPublicConnection)
			require.NoError(t, err, "GetConnection must not error")
			for i, s := range subs {
				channelID, ok := ex.wsChannels.idOf(conn, s)
				require.Truef(t, ok, "%s must have a channel", s)
				if tc.plain {
					ex.Features.Subscriptions = subs[i+1:]
					require.NoErrorf(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error without %s", s)
				} else {
					given := s.Clone()
					given.Key = subscription.IgnoringPairsKey{Subscription: given}
					require.NoErrorf(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, subscription.List{given}), "UnsubscribeChannels must not error for %s", s)
					assert.Equalf(t, subscription.UnsubscribedState, given.State(), "the copy of %s should be marked unsubscribed", s)
				}
				assert.Nilf(t, ex.wsChannels.get(conn, channelID), "the channel of %s should be forgotten", s)
				assert.ElementsMatchf(t, subs[i+1:], ex.Websocket.GetSubscriptions().Public(), "the manager should forget %s alone", s)
				assert.Equalf(t, subscription.UnsubscribedState, s.State(), "%s should be marked unsubscribed, as the manager stored it", s)
				if mockTests {
					requests := venue.events("unsubscribe")
					require.Lenf(t, requests, i+1, "%s must be unsubscribed by one request", s)
					assert.EqualValuesf(t, channelID, requests[i]["chanId"], "the channel of %s should be unsubscribed", s)
				}
			}
		})
	}

	t.Run("a resubscription to a copy whose key finds another subscription", func(t *testing.T) {
		t.Parallel()
		s, other := expandedBook(t, asset.Spot, currency.NewBTCUSD(), 25, "R0"), expandedBook(t, asset.Spot, testETHUSD, 25, "R0")
		ex, venue := newWebsocketTestExchange(t, subscription.List{s, other})
		s, other = ex.wsStoredSubscription(s), ex.wsStoredSubscription(other)
		conn, err := ex.Websocket.GetConnection(wsPublicConnection)
		require.NoError(t, err, "GetConnection must not error")
		channelID, ok := ex.wsChannels.idOf(conn, s)
		require.True(t, ok, "the subscription must have a channel")
		otherID, ok := ex.wsChannels.idOf(conn, other)
		require.True(t, ok, "the other subscription must have a channel")
		given := s.Clone()
		given.Key = subscription.IgnoringPairsKey{Subscription: given}
		require.ErrorIs(t, ex.Websocket.ResubscribeToChannel(t.Context(), conn, given), subscription.ErrDuplicate, "the manager must refuse a subscription its key takes for another")
		assert.Equal(t, subscription.List{other}, ex.Websocket.GetSubscriptions().Public(), "only the subscription resubscribed to should be forgotten")
		_, ok = ex.wsChannels.idOf(conn, s)
		assert.False(t, ok, "a subscription the manager does not store should have no channel")
		assert.Same(t, other, ex.wsChannels.get(conn, otherID), "the other subscription's channel should stay mapped")
		if mockTests {
			assert.Len(t, venue.events("subscribe"), 2, "a subscription the manager refuses should not be sent")
			requests := venue.events("unsubscribe")
			require.Len(t, requests, 1, "one channel must be unsubscribed")
			assert.EqualValues(t, channelID, requests[0]["chanId"], "the subscription's own channel should be unsubscribed")
		}
	})

	for _, tc := range []struct {
		name  string
		clone bool
	}{
		{name: "a late renewal of the stored subscription"},
		{name: "a late renewal of an equal subscription", clone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			confirmation := []byte(`{"event":"subscribed","channel":"book","chanId":8,"subId":"late","symbol":"tBTCUSD","prec":"R0","freq":"F0","len":"25"}`)
			for range 500 {
				conn := &scriptedConnection{Connection: test}
				conn.script = []func(any) ([]byte, error){func(payload any) ([]byte, error) {
					return []byte(`{"event":"unsubscribed","status":"OK","chanId":8}`), conn.SendJSONMessage(t.Context(), request.Unset, payload)
				}}
				s := fixtureSubscription(t, "book:tBTCUSD:R0")
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
				// The renewal timed out with its subscription parked and the replacement still pending
				confirmChannel(t, ex.wsChannels, conn, 7, s)
				ex.wsChannels.park(conn, 7)
				ex.wsChannels.addPending("late", conn, s)

				target := s
				if tc.clone {
					target = s.Clone()
				}
				errs := make(chan error, 2)
				// The registry is locked while both calls are launched, so that either can take it first
				ex.wsChannels.mu.Lock()
				go func() { errs <- ex.wsUnsubscribeChannel(t.Context(), conn, target) }()
				go func() { errs <- ex.wsHandleData(t.Context(), conn, confirmation) }()
				runtime.Gosched()
				ex.wsChannels.mu.Unlock()
				for range 2 {
					select {
					case err := <-errs:
						require.NoError(t, err, "the unsubscribe and the confirmation must not error")
					case <-time.After(5 * time.Second):
						require.Fail(t, "the unsubscribe and the confirmation must finish")
					}
				}
				require.Equal(t, []string{`{"event":"unsubscribe","chanId":8}`}, conn.sent, "the renewed channel must be unsubscribed, once")
				require.Nil(t, ex.wsChannels.get(conn, 8), "the renewed channel must not stay mapped")
				require.False(t, isParked(ex.wsChannels, conn, s), "the subscription must not stay parked for a renewal")
				require.Empty(t, ex.Websocket.GetSubscriptions(), "wsUnsubscribeChannel must forget the subscription")
			}
		})
	}
}

func TestWebsocketStoredSubscription(t *testing.T) {
	t.Parallel()
	bitcoin, ether := fixtureSubscription(t, "book:tBTCUSD:R0"), fixtureSubscription(t, "book:tETHUSD:P0")
	bitcoinTicker, trades := fixtureSubscription(t, "ticker:tBTCUSD"), fixtureSubscription(t, "trades:tBTCUSD")
	bitcoinTicker.Key, trades.Key = "ticker", subscription.MustChannelKey(subscription.AllTradesChannel)
	// Bitfinex takes one pair for a request, but a program can store a subscription to several
	litecoin, several := currency.NewPair(currency.LTC, currency.USD), fixtureSubscription(t, "book:tBTCUSD:R0")
	several.Pairs, several.Key = currency.Pairs{litecoin, currency.NewPair(currency.XRP, currency.USD)}, "several"
	// Exact keys ignore the parameters, by which alone these differ
	week, month := fixtureSubscription(t, "candles:trade:1m:fUSD:p30"), fixtureSubscription(t, "candles:trade:1m:fUSD:p30")
	week.Params[CandlesPeriodKey], week.Key, month.Key = "p7", "week", "month"
	all := map[string]*subscription.Subscription{"bitcoin's book": bitcoin, "ether's book": ether, "a book of several pairs": several, "a ticker": bitcoinTicker, "trades": trades, "a week's candles": week, "a month's candles": month}
	ex, conn := newChannelTestExchange(t)
	for name, s := range all {
		require.NoErrorf(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error for %s", name)
	}
	// The manager tries its subscriptions in no set order, so each lookup is repeated
	const lookups = 20
	for name, s := range all {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			given := s.Clone()
			given.Key = s.Key
			for range lookups {
				require.Samef(t, s, ex.wsStoredSubscription(s), "wsStoredSubscription must find %s as stored", name)
				require.Samef(t, s, ex.wsStoredSubscription(given), "wsStoredSubscription must find %s by a copy with its key", name)
			}
		})
	}
	for name, s := range map[string]*subscription.Subscription{"bitcoin's book": bitcoin, "ether's book": ether, "a book of several pairs": several, "a ticker": bitcoinTicker, "trades": trades} {
		for written, change := range map[string]func(*subscription.Subscription){
			"as stored": func(*subscription.Subscription) {},
			"with its pairs in another form and order": func(s *subscription.Subscription) {
				s.Pairs = s.Pairs.Format(currency.PairFormat{Delimiter: "-"})
				slices.Reverse(s.Pairs)
			},
			"with a request": func(s *subscription.Subscription) { s.QualifiedChannel = `{"channel":"` + s.Channel + `"}` },
		} {
			for keyed, key := range map[string]func(*subscription.Subscription) any{
				"no key":                   func(*subscription.Subscription) any { return nil },
				"a key ignoring its pairs": func(s *subscription.Subscription) any { return subscription.IgnoringPairsKey{Subscription: s} },
				"a key ignoring its asset": func(s *subscription.Subscription) any { return subscription.IgnoringAssetKey{Subscription: s} },
				"a key of its channel":     func(s *subscription.Subscription) any { return subscription.MustChannelKey(s.Channel) },
				"another's plain key":      func(*subscription.Subscription) any { return week.Key },
				"a plain key nothing has":  func(*subscription.Subscription) any { return "nothing" },
			} {
				t.Run("a copy of "+name+" "+written+", under "+keyed, func(t *testing.T) {
					t.Parallel()
					given := s.Clone()
					change(given)
					given.Key = key(given)
					for range lookups {
						require.Same(t, s, ex.wsStoredSubscription(given), "wsStoredSubscription must find the stored subscription equal to the copy")
					}
				})
			}
		}
	}
	for s, k := range map[*subscription.Subscription]any{bitcoin: subscription.MustChannelKey(bitcoin.Channel), bitcoinTicker: bitcoinTicker.Key} {
		for difference, change := range map[string]func(*subscription.Subscription){
			"another channel":        func(s *subscription.Subscription) { s.Channel = subscription.MyTradesChannel },
			"another asset":          func(s *subscription.Subscription) { s.Asset = asset.Margin },
			"no list of pairs":       func(s *subscription.Subscription) { s.Pairs = nil },
			"an empty list of pairs": func(s *subscription.Subscription) { s.Pairs = currency.Pairs{} },
			"another pair":           func(s *subscription.Subscription) { s.Pairs = currency.Pairs{litecoin} },
			"a second pair":          func(s *subscription.Subscription) { s.Pairs = currency.Pairs{currency.NewBTCUSD(), testETHUSD} },
			"other levels":           func(s *subscription.Subscription) { s.Levels++ },
			"another interval":       func(s *subscription.Subscription) { s.Interval = kline.OneMin },
		} {
			t.Run("a copy of the "+s.Channel+" with "+difference, func(t *testing.T) {
				t.Parallel()
				given := s.Clone()
				given.Key = k
				change(given)
				require.NotNil(t, ex.Websocket.GetSubscription(given), "the key must find a stored subscription")
				assert.Nilf(t, ex.wsStoredSubscription(given), "wsStoredSubscription should find none equal to a copy with %s", difference)
			})
		}
	}
}

func TestWebsocketSendUnsubscribe(t *testing.T) {
	t.Parallel()
	send := func(t *testing.T, reply string, waitErr error) error {
		t.Helper()
		ex, test := newChannelTestExchange(t)
		var sent []any
		conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){func(payload any) ([]byte, error) {
			sent = append(sent, payload)
			return []byte(reply), waitErr
		}}}
		err := ex.wsSendUnsubscribe(t.Context(), conn, 7)
		assert.Equal(t, []any{&wsUnsubscribeRequest{Event: "unsubscribe", ChannelID: 7}}, sent, "wsSendUnsubscribe should send the channel's unsubscribe request")
		assert.Empty(t, conn.sent, "wsSendUnsubscribe should send no other request")
		return err
	}
	for _, tc := range []struct {
		name    string
		reply   string
		waitErr error
		err     error
		message string
	}{
		{name: "the channel unsubscribed", reply: `{"event":"unsubscribed","status":"OK","chanId":7}`},
		{name: "a channel Bitfinex does not have", reply: `{"event":"error","msg":"unsubscribe: invalid","code":10400,"chanId":7}`},
		{name: "a channel not subscribed", reply: `{"event":"error","msg":"unsubscribe: not subscribed","code":10401,"chanId":7}`},
		{name: "another error", reply: `{"event":"error","msg":"unsubscribe: failed","code":10000,"chanId":7}`, err: errWebsocketUnsubscribe, message: "unsubscribe: failed (code 10000)"},
		{name: "an error numbered after those", reply: `{"event":"error","msg":"unsubscribe: failed","code":10402,"chanId":7}`, err: errWebsocketUnsubscribe, message: "unsubscribe: failed (code 10402)"},
		{name: "no reply", waitErr: websocket.ErrSignatureTimeout, err: websocket.ErrSignatureTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := send(t, tc.reply, tc.waitErr)
			require.ErrorIsf(t, err, tc.err, "wsSendUnsubscribe must report the outcome of %s", tc.name)
			if tc.message != "" {
				assert.ErrorContainsf(t, err, tc.message, "wsSendUnsubscribe should report Bitfinex's message and code for %s", tc.name)
			}
		})
	}
	t.Run("a reply it cannot read", func(t *testing.T) {
		t.Parallel()
		assert.EqualError(t, send(t, `{`, nil), decodeError(t, `{`), "wsSendUnsubscribe should report the error decoding a reply, rather than a refusal")
	})
	t.Run("an ended context", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		assert.ErrorIs(t, ex.wsSendUnsubscribe(ctx, &scriptedConnection{Connection: test}, 7), context.Canceled, "wsSendUnsubscribe should wait for its reply with its caller's context")
	})
}

func TestWebsocketLateSubscribeConfirmation(t *testing.T) {
	t.Parallel()
	ex, test := newChannelTestExchange(t)
	var lateID string
	conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){
		func(any) ([]byte, error) { return []byte(`{"event":"unsubscribed","status":"OK","chanId":1}`), nil },
		func(payload any) ([]byte, error) {
			lateID, _ = payload.(map[string]any)["subId"].(string)
			return nil, fmt.Errorf("%w: %s", websocket.ErrSignatureTimeout, lateID)
		},
		func(any) ([]byte, error) {
			return []byte(`{"event":"error","msg":"subscribe: dup","channel":"ticker","code":10301,"chanId":2,"symbol":"tBTCUSD"}`), nil
		},
	}}
	s := fixtureSubscription(t, "ticker:tBTCUSD")
	s.QualifiedChannel = `{"channel":"ticker","symbol":"tBTCUSD"}`
	ex.wsChannels.addPending("initial", conn, s)
	_, err := ex.wsChannels.confirm("initial", conn, 1)
	require.NoError(t, err, "confirm must not error")

	ex.wsChannels.markFailed(conn, s, 1)
	require.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), websocket.ErrSignatureTimeout, "a renewal whose confirmation is late must error")
	require.NotEmpty(t, lateID, "the renewal must send its subscription")
	assert.True(t, isParked(ex.wsChannels, conn, s), "a renewal awaiting its confirmation should keep the subscription parked")
	require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"event":"subscribed","channel":"ticker","chanId":2,"symbol":"tBTCUSD","subId":"`+lateID+`"}`)), "a late confirmation must be handled")
	assert.Same(t, s, ex.wsChannels.get(conn, 2), "a late confirmation should map the channel Bitfinex gave to the subscription renewed")
	assert.False(t, isParked(ex.wsChannels, conn, s), "a late confirmation should unpark its subscription")

	equal := s.Clone()
	require.NoError(t, ex.wsSendSubscribe(t.Context(), conn, equal, "equal"), "a subscription Bitfinex refuses for its channel already carrying it must succeed")
	assert.Same(t, equal, ex.wsChannels.get(conn, 2), "a subscription refused as a duplicate should take its channel over")
	other := fixtureSubscription(t, "ticker:fUSD")
	other.QualifiedChannel = `{"channel":"ticker","symbol":"fUSD"}`
	conn.script = append(conn.script, func(any) ([]byte, error) {
		return []byte(`{"event":"error","msg":"subscribe: dup","code":10301,"chanId":2}`), nil
	})
	assert.ErrorIs(t, ex.wsSendSubscribe(t.Context(), conn, other, "other"), websocket.ErrSubscriptionFailure, "a duplicate of another subscription's channel should fail")

	cancelled := fixtureSubscription(t, "trades:tBTCUSD")
	cancelled.QualifiedChannel = `{"channel":"trades","symbol":"tBTCUSD"}`
	var cancelledID string
	conn.script = append(conn.script, func(payload any) ([]byte, error) {
		cancelledID, _ = payload.(map[string]any)["subId"].(string)
		return nil, context.Canceled
	})
	require.ErrorIs(t, ex.wsSendSubscribe(t.Context(), conn, cancelled, "cancelled"), context.Canceled, "a subscription whose wait is cancelled must error")
	require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"event":"subscribed","channel":"trades","chanId":4,"symbol":"tBTCUSD","subId":"`+cancelledID+`"}`)), "a confirmation arriving after its wait was cancelled must be handled")
	assert.Same(t, cancelled, ex.wsChannels.get(conn, 4), "a confirmation arriving after its wait was cancelled should map its channel")

	ex.wsChannels.addPending("refused", conn, other)
	err = ex.wsHandleData(t.Context(), conn, []byte(`{"event":"error","msg":"subscribe: failed","code":10300,"subId":"refused"}`))
	assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "a refusal arriving after its request stopped waiting should be reported")
	_, err = ex.wsChannels.confirm("refused", conn, 3)
	assert.ErrorIs(t, err, errWebsocketChannelUnknown, "a refused request should no longer be pending")
}

func TestWebsocketLateConfirmationAfterUnsubscribe(t *testing.T) { //nolint:tparallel // The cases share ex and conn in order, so they run serially
	t.Parallel()
	ex, test := newChannelTestExchange(t)
	var subIDs []string
	late := func(payload any) ([]byte, error) {
		subID, _ := payload.(map[string]any)["subId"].(string)
		subIDs = append(subIDs, subID)
		return nil, fmt.Errorf("%w: %s", websocket.ErrSignatureTimeout, subID)
	}
	conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){late, late}}
	tickerFrame := func(channelID string) []byte {
		return []byte(`[` + channelID + `,[82191,2.9326838,82200,1.3811192,1108,0.01366484,82192,530.82146983,82641,79821,1358182043000],1792128955839]`)
	}
	// The cases share ex and conn in order, each reading what the connection recorded by its index
	for i, tc := range []struct {
		name      string
		channelID uint64
		reply     string
	}{
		{name: "the channel unsubscribed", channelID: 7, reply: `{"event":"unsubscribed","status":"OK","chanId":7}`},
		{name: "a channel Bitfinex does not have", channelID: 8, reply: `{"event":"error","msg":"unsubscribe: invalid","code":10400,"chanId":8}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixtureSubscription(t, "ticker:tBTCUSD")
			s.QualifiedChannel = `{"channel":"ticker","symbol":"tBTCUSD"}`
			lateID := "late " + strconv.FormatUint(tc.channelID, 10)
			require.ErrorIs(t, ex.wsSendSubscribe(t.Context(), conn, s, lateID), websocket.ErrSignatureTimeout, "a subscription whose confirmation is late must error")
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, ex.wsUnsubscribe(t.Context(), conn, subscription.List{s}), "wsUnsubscribe must not error for a subscription Bitfinex has not confirmed")
			require.Empty(t, ex.Websocket.GetSubscriptions(), "unsubscribing must forget the subscription")

			channelID := strconv.FormatUint(tc.channelID, 10)
			require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, []byte(`{"event":"subscribed","channel":"ticker","chanId":`+channelID+`,"symbol":"tBTCUSD","subId":"`+subIDs[i]+`"}`)), "a confirmation of an unsubscribed subscription must be handled for channel %s", channelID)
			assert.Nilf(t, ex.wsChannels.get(conn, tc.channelID), "a confirmation of an unsubscribed subscription should not map channel %s", channelID)
			assert.Equalf(t, `{"event":"unsubscribe","chanId":`+channelID+`}`, conn.sent[i], "channel %s, which no subscription wants, should be unsubscribed", channelID)
			assert.NoErrorf(t, ex.wsHandleData(t.Context(), conn, tickerFrame(channelID)), "an event on draining channel %s should be dropped", channelID)
			require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, []byte(tc.reply)), "the reply unsubscribing draining channel %s must be handled", channelID)
			assert.ErrorIsf(t, ex.wsHandleData(t.Context(), conn, tickerFrame(channelID)), errWebsocketChannelUnknown, "an event on drained channel %s should be unknown", channelID)
		})
	}
	_, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
	assert.Error(t, err, "a draining channel's events should not be stored")
}

// endedContextConnection is a scripted connection refusing to send a message once its context has ended, as a
// connection waiting on its rate limit does
type endedContextConnection struct {
	*scriptedConnection
}

// SendJSONMessage refuses a message whose context has ended, and records the others
func (c *endedContextConnection) SendJSONMessage(ctx context.Context, epl request.EndpointLimit, data any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.scriptedConnection.SendJSONMessage(ctx, epl, data)
}

// unsendableConnection is a scripted connection failing to send messages without awaiting their replies, each with the
// next of its errors, the last of them from then on. It sends a message whose error is nil
type unsendableConnection struct {
	*scriptedConnection
	errs []error
}

// SendJSONMessage returns the message's error, or records the message without one
func (c *unsendableConnection) SendJSONMessage(ctx context.Context, epl request.EndpointLimit, data any) error {
	err := c.errs[0]
	if len(c.errs) > 1 {
		c.errs = c.errs[1:]
	}
	if err != nil {
		return err
	}
	return c.scriptedConnection.SendJSONMessage(ctx, epl, data)
}

func TestWebsocketSubscribeChannel(t *testing.T) {
	t.Parallel()
	t.Run("a channel Bitfinex confirms", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		conn.script = []func(any) ([]byte, error){func(payload any) ([]byte, error) {
			subID, _ := payload.(map[string]any)["subId"].(string)
			resp := []byte(`{"event":"subscribed","channel":"ticker","chanId":7,"symbol":"tBTCUSD","subId":"` + subID + `"}`)
			return resp, ex.wsHandleData(t.Context(), conn, resp)
		}}
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		s.QualifiedChannel = `{"channel":"ticker","symbol":"tBTCUSD"}`
		require.NoError(t, ex.wsSubscribeChannel(t.Context(), conn, s), "wsSubscribeChannel must not error")
		assert.Same(t, s, ex.wsChannels.get(conn, 7), "the confirmed channel should carry the subscription")
		assert.Same(t, s, ex.Websocket.GetSubscription(s), "wsSubscribeChannel should record the subscription")
		assert.Equal(t, subscription.SubscribedState, s.State(), "wsSubscribeChannel should record the subscription as subscribed")
		ex.wsChannels.markFailed(conn, s, 1)
		channelID, _, err := ex.wsChannels.renewable(conn, s, 1)
		require.NoError(t, err, "wsSubscribeChannel must settle its request, so that the channel can be renewed")
		assert.Equal(t, uint64(7), channelID, "the confirmed channel should be the one to renew")
		assert.Empty(t, conn.sent, "wsSubscribeChannel should not unsubscribe a confirmed channel")

		t.Run("and has already", func(t *testing.T) {
			t.Parallel()
			conn.script = []func(any) ([]byte, error){func(any) ([]byte, error) {
				return []byte(`{"event":"error","msg":"subscribe: dup","code":10301,"chanId":7}`), nil
			}}
			assert.ErrorIs(t, ex.wsSubscribeChannel(t.Context(), conn, s.Clone()), subscription.ErrDuplicate, "wsSubscribeChannel should report a subscription already recorded")
		})
	})

	t.Run("a channel whose wait fails", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &endedContextConnection{scriptedConnection: &scriptedConnection{Connection: test}}
		confirmation := func(channelID, subID string) []byte {
			return []byte(`{"event":"subscribed","channel":"ticker","chanId":` + channelID + `,"symbol":"tBTCUSD","subId":"` + subID + `"}`)
		}
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		// The manager records no subscription whose wait fails, so its channel is unsubscribed however its confirmation
		// arrives: after the wait timed out or its context ended, or as either happened. The cases share ex and conn in
		// order, and wsSubscribeChannel is called again after them
		for _, tc := range []struct {
			name      string
			channelID string
			ctx       context.Context //nolint:containedctx // Each case subscribes with its own context
			waitErr   error
			confirmed bool
		}{
			{name: "a confirmation after a timeout", channelID: "7", ctx: t.Context(), waitErr: websocket.ErrSignatureTimeout},
			{name: "a confirmation after the context ended", channelID: "8", ctx: ended, waitErr: context.Canceled},
			{name: "a confirmation as the wait timed out", channelID: "9", ctx: t.Context(), waitErr: websocket.ErrSignatureTimeout, confirmed: true},
			{name: "a confirmation as the context ended", channelID: "10", ctx: ended, waitErr: context.Canceled, confirmed: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var subID string
				conn.script = append(conn.script, func(payload any) ([]byte, error) {
					subID, _ = payload.(map[string]any)["subId"].(string)
					if tc.confirmed {
						require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, confirmation(tc.channelID, subID)), "wsHandleData must not error for %s", tc.name)
					}
					return nil, tc.waitErr
				})
				s := fixtureSubscription(t, "ticker:tBTCUSD")
				s.QualifiedChannel = `{"channel":"ticker","symbol":"tBTCUSD"}`
				sent := len(conn.sent)
				require.ErrorIsf(t, ex.wsSubscribeChannel(tc.ctx, conn, s), tc.waitErr, "wsSubscribeChannel must return the wait's error for %s", tc.name)
				assert.Emptyf(t, ex.Websocket.GetSubscriptions(), "wsSubscribeChannel should record no subscription for %s", tc.name)
				if !tc.confirmed {
					require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, confirmation(tc.channelID, subID)), "wsHandleData must not error for %s", tc.name)
				}
				id, err := strconv.ParseUint(tc.channelID, 10, 64)
				require.NoError(t, err, "ParseUint must not error")
				assert.Nilf(t, ex.wsChannels.get(conn, id), "the channel of %s should not be mapped", tc.name)
				assert.Equalf(t, []string{`{"event":"unsubscribe","chanId":` + tc.channelID + `}`}, conn.sent[sent:], "the channel of %s should be unsubscribed", tc.name)
				// Bitfinex's reply is the draining channel's, which no request awaits
				require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, []byte(`{"event":"unsubscribed","status":"OK","chanId":`+tc.channelID+`}`)), "wsHandleData must not error unsubscribing the channel of %s", tc.name)
				assert.Falsef(t, ex.wsChannels.isDraining(conn, id), "the channel of %s should be forgotten once unsubscribed", tc.name)
			})
		}

		// The same subscription on another connection, such as the one replacing this, keeps its request and its channel
		other, err := ex.Websocket.CreateTestConnection(wsPublicConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		s.QualifiedChannel = `{"channel":"ticker","symbol":"tBTCUSD"}`
		ex.wsChannels.addPending("other confirmed", other, s)
		_, err = ex.wsChannels.confirm("other confirmed", other, 11)
		require.NoError(t, err, "confirm must not error for the other connection's request")
		ex.wsChannels.addPending("other pending", other, s)
		conn.script = append(conn.script, func(payload any) ([]byte, error) {
			subID, _ := payload.(map[string]any)["subId"].(string)
			require.NoError(t, ex.wsHandleData(t.Context(), conn, confirmation("11", subID)), "wsHandleData must not error")
			return nil, websocket.ErrSignatureTimeout
		})
		sent := len(conn.sent)
		require.ErrorIs(t, ex.wsSubscribeChannel(t.Context(), conn, s), websocket.ErrSignatureTimeout, "wsSubscribeChannel must return the wait's error")
		assert.Equal(t, []string{`{"event":"unsubscribe","chanId":11}`}, conn.sent[sent:], "a failed wait should unsubscribe its own connection's channel alone")
		assert.Same(t, s, ex.wsChannels.get(other, 11), "a failed wait should leave the same subscription's channel on another connection")
		mapped, err := ex.wsChannels.confirm("other pending", other, 12)
		require.NoError(t, err, "confirm must not error for the other connection's pending request")
		assert.True(t, mapped, "a failed wait should leave the same subscription's request on another connection to map its channel")

		errUnsent := errors.New("unsent")
		unsendable := &unsendableConnection{scriptedConnection: &scriptedConnection{Connection: test}, errs: []error{errUnsent}}
		unsendable.script = append(unsendable.script, func(payload any) ([]byte, error) {
			subID, _ := payload.(map[string]any)["subId"].(string)
			require.NoError(t, ex.wsHandleData(t.Context(), unsendable, confirmation("13", subID)), "wsHandleData must not error")
			return nil, websocket.ErrSignatureTimeout
		})
		err = ex.wsSubscribeChannel(t.Context(), unsendable, s)
		assert.ErrorIs(t, err, websocket.ErrSignatureTimeout, "wsSubscribeChannel should return the wait's error")
		assert.ErrorIs(t, err, errUnsent, "wsSubscribeChannel should report an unsubscribe it cannot send")
	})

	t.Run("a channel taken over as its wait fails", func(t *testing.T) {
		t.Parallel()
		book := func(channelID, subID string) []byte {
			return []byte(`{"event":"subscribed","channel":"book","chanId":` + channelID + `,"symbol":"tBTCUSD","prec":"R0","len":"25","subId":"` + subID + `"}`)
		}
		// A request refused as a duplicate of the channel confirmed as another's wait fails takes the channel over, and its
		// subscription may renew it; the failed wait leaves both to it. The manager subscribes an equal subscription, or the
		// same one, again while it records neither
		for _, tc := range []struct {
			name  string
			same  bool
			renew bool
		}{
			{name: "an equal subscription"},
			{name: "an equal subscription renewing the channel", renew: true},
			{name: "the same subscription", same: true},
			{name: "the same subscription renewing the channel", same: true, renew: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, test := newChannelTestExchange(t)
				conn := &scriptedConnection{Connection: test}
				require.NoError(t, ex.Websocket.TrackTestConnection(wsPublicConnection, conn), "TrackTestConnection must not error")
				first := fixtureSubscription(t, "book:tBTCUSD:R0")
				first.QualifiedChannel = `{"channel":"book","symbol":"tBTCUSD","prec":"R0","len":"25"}`
				taker := first.Clone()
				if tc.same {
					taker = first
				}
				var renewalID string
				conn.script = []func(any) ([]byte, error){
					func(payload any) ([]byte, error) {
						// The manager subscribes on another goroutine, which require must not end
						subID, _ := payload.(map[string]any)["subId"].(string)
						assert.NoErrorf(t, ex.wsHandleData(t.Context(), conn, book("7", subID)), "the first request's confirmation should be handled for %s", tc.name)
						// The channel's book can fail before it is taken over
						ex.wsChannels.markFailed(conn, first, 1)
						assert.NoErrorf(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{taker}), "%s refused as a duplicate should take the channel over", tc.name)
						if tc.renew {
							assert.ErrorIsf(t, ex.wsRenewChannel(t.Context(), conn, taker, 1), websocket.ErrSignatureTimeout, "the renewal should still await its confirmation for %s", tc.name)
						}
						return nil, websocket.ErrSignatureTimeout
					},
					func(payload any) ([]byte, error) {
						// The reader forgets a refused request
						subID, _ := payload.(map[string]any)["subId"].(string)
						ex.wsChannels.removePending(subID)
						return []byte(`{"event":"error","msg":"subscribe: dup","code":10301,"chanId":7}`), nil
					},
					func(any) ([]byte, error) { return []byte(`{"event":"unsubscribed","status":"OK","chanId":7}`), nil },
					func(payload any) ([]byte, error) {
						renewalID, _ = payload.(map[string]any)["subId"].(string)
						return nil, websocket.ErrSignatureTimeout
					},
				}
				require.ErrorIsf(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{first}), websocket.ErrSignatureTimeout, "the first request's wait must fail for %s", tc.name)
				assert.Samef(t, taker, ex.Websocket.GetSubscription(first), "the manager should keep %s recorded", tc.name)
				channelID := uint64(7)
				if tc.renew {
					require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, book("8", renewalID)), "the renewal's confirmation must be handled for %s", tc.name)
					channelID = 8
				}
				assert.Samef(t, taker, ex.wsChannels.get(conn, channelID), "%s should keep the channel it took over", tc.name)
				assert.Emptyf(t, conn.sent, "the failed wait should not unsubscribe the channel %s took over", tc.name)
			})
		}
	})

	t.Run("a book whose wait fails", func(t *testing.T) {
		t.Parallel()
		// A book loaded from the snapshot of a channel whose request is abandoned would no longer be updated, so it is
		// invalidated, spot's and margin's when they share the channel, unless a channel on an open connection carries it
		for _, tc := range []struct {
			name    string
			shared  bool
			carried bool
			closed  bool
		}{
			{name: "a spot book"},
			{name: "spot and margin books sharing a channel", shared: true},
			{name: "books another connection carries", shared: true, carried: true},
			{name: "books a closed connection carried", shared: true, carried: true, closed: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, test := newChannelTestExchange(t)
				conn := &scriptedConnection{Connection: test}
				s := fixtureSubscription(t, "book:tBTCUSD:R0")
				s.QualifiedChannel = `{"channel":"book","symbol":"tBTCUSD","prec":"R0","len":"25"}`
				assets := []asset.Item{asset.Spot}
				if tc.shared {
					ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
					assets = append(assets, asset.Margin)
				}
				if tc.carried {
					created, err := ex.Websocket.CreateTestConnection(wsPublicConnection)
					require.NoError(t, err, "CreateTestConnection must not error")
					other := &stateConnection{Connection: created, connected: !tc.closed}
					ex.wsChannels.addPending("other", other, s.Clone())
					_, err = ex.wsChannels.confirm("other", other, 3)
					require.NoError(t, err, "confirm must not error")
				}
				conn.script = []func(any) ([]byte, error){func(payload any) ([]byte, error) {
					subID, _ := payload.(map[string]any)["subId"].(string)
					require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, []byte(`{"event":"subscribed","channel":"book","chanId":7,"symbol":"tBTCUSD","prec":"R0","len":"25","subId":"`+subID+`"}`)), "the confirmation must be handled for %s", tc.name)
					require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, []byte(`[7,[[1,100,0.5],[2,101,-0.25]],1792128962861]`)), "the snapshot must be handled for %s", tc.name)
					return nil, websocket.ErrSignatureTimeout
				}}
				require.ErrorIsf(t, ex.wsSubscribeChannel(t.Context(), conn, s), websocket.ErrSignatureTimeout, "wsSubscribeChannel must return the wait's error for %s", tc.name)
				// The cases share ex, so each also checks that a call keeps nothing from the last
				for _, a := range assets {
					t.Run(a.String(), func(t *testing.T) {
						_, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), a)
						if tc.carried && !tc.closed {
							assert.NoErrorf(t, err, "the %s book should stay valid for %s", a, tc.name)
						} else {
							assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s book should be invalidated for %s", a, tc.name)
						}
					})
				}
			})
		}
	})
}

// pausingContextKey is the key whose first read pauses a pausingContext
type pausingContextKey struct{}

// pausingContext pauses the first read of its key, which relaying a book does once the book has loaded, until released
type pausingContext struct {
	context.Context //nolint:containedctx // The context is what the test hands the handler, to pause it mid relay
	once            sync.Once
	paused          chan struct{}
	release         chan struct{}
}

// Value pauses the first read of pausingContextKey until the context is released or done
func (c *pausingContext) Value(k any) any {
	if k == (pausingContextKey{}) {
		c.once.Do(func() {
			close(c.paused)
			select {
			case <-c.release:
			case <-c.Done():
			}
		})
	}
	return c.Context.Value(k)
}

func TestWebsocketBookLoadedAsChannelAbandoned(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	// A snapshot handled as its channel is abandoned can load a book after the abandonment invalidated it: here the
	// subscriber abandons the channel once spot's book has loaded, while the snapshot is relayed, and before margin's,
	// which shares it, loads. The reader invalidates what the snapshot loaded once it sees the channel abandoned
	common.RegisterContextKey(pausingContextKey{})
	ex, test := newChannelTestExchange(t)
	conn := &scriptedConnection{Connection: test}
	s := fixtureSubscription(t, "book:tBTCUSD:R0")
	s.QualifiedChannel = `{"channel":"book","symbol":"tBTCUSD","prec":"R0","len":"25"}`
	ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pausing := &pausingContext{Context: ctx, paused: make(chan struct{}), release: make(chan struct{})}
	handled := make(chan error, 1)
	conn.script = []func(any) ([]byte, error){func(payload any) ([]byte, error) {
		subID, _ := payload.(map[string]any)["subId"].(string)
		if err := ex.wsHandleData(t.Context(), conn, []byte(`{"event":"subscribed","channel":"book","chanId":7,"symbol":"tBTCUSD","prec":"R0","len":"25","subId":"`+subID+`"}`)); err != nil {
			return nil, err
		}
		go func() {
			handled <- ex.wsHandleData(pausing, conn, []byte(`[7,[[1,100,0.5],[2,101,-0.25]],1792128962861]`))
		}()
		select {
		case <-pausing.paused:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return nil, websocket.ErrSignatureTimeout
	}}
	require.ErrorIs(t, ex.wsSubscribeChannel(t.Context(), conn, s), websocket.ErrSignatureTimeout, "wsSubscribeChannel must return the wait's error")
	close(pausing.release)
	select {
	case err := <-handled:
		require.NoError(t, err, "the snapshot must be handled")
	case <-ctx.Done():
		require.FailNow(t, "the snapshot must be handled before the deadline")
	}
	// The cases share ex, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.Margin} {
		t.Run(a.String(), func(t *testing.T) {
			_, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), a)
			assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s book the snapshot loaded as its channel was abandoned should be invalidated", a)
		})
	}
}

// testBookPair returns a pair Bitfinex trades as an asset, or for funding a currency, which has no quote
func testBookPair(a asset.Item) currency.Pair {
	switch a {
	case asset.MarginFunding:
		return testFundingUSD
	case asset.USDTMarginedFutures:
		return testDerivativePair
	case asset.CoinMarginedFutures:
		return testCoinMarginedPair
	}
	return currency.NewBTCUSD()
}

// loadTestBook loads an asset's book as a REST refresh or the websocket does, which its depth tells apart
func loadTestBook(t *testing.T, ex *Exchange, a asset.Item, rest bool) {
	t.Helper()
	book := &orderbook.Book{
		Exchange: ex.Name, Pair: testBookPair(a), Asset: a, LastUpdated: time.Now(),
		Bids: orderbook.Levels{{Price: 100, Amount: 0.5}}, Asks: orderbook.Levels{{Price: 101, Amount: 0.25}},
	}
	if rest {
		require.NoError(t, book.Process(), "Process must not error")
		return
	}
	require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), book), "LoadSnapshot must not error")
}

func TestInvalidateUnfedBooks(t *testing.T) {
	t.Parallel()
	btc, assets := currency.NewBTCUSD(), []asset.Item{asset.Spot, asset.Margin, asset.MarginFunding, asset.USDTMarginedFutures, asset.CoinMarginedFutures}
	spot, spotDeep, spotLevels := expandedBook(t, asset.Spot, btc, 25, "R0"), expandedBook(t, asset.Spot, btc, 250, "R0"), expandedBook(t, asset.Spot, btc, 25, "P0")
	own, ownLevels := expandedBook(t, asset.Margin, btc, 100, "R0"), expandedBook(t, asset.Margin, btc, 100, "P0")
	withPairs := func(pairs currency.Pairs) *subscription.Subscription {
		s := spot.Clone()
		s.Pairs = pairs
		return s
	}
	resubscribing := spot.Clone()
	require.NoError(t, resubscribing.SetState(subscription.ResubscribingState), "SetState must not error")
	// otherPairs' channels carry none of the books the cases load, though all but funding's share a currency with the book of
	// their asset, and one is spot's pair reversed, as Bitfinex lists both BTC/XAUT and XAUT/BTC. Margin shares the first,
	// wherever it is mapped
	bitcoinTether, litecoin := currency.NewPair(currency.BTC, currency.UST), currency.NewPair(currency.LTC, currency.USD)
	otherPairs := subscription.List{
		expandedBook(t, asset.Spot, testETHUSD, 25, "R0"),
		expandedBook(t, asset.Spot, bitcoinTether, 25, "R0"),
		expandedBook(t, asset.Spot, litecoin, 25, "P0"),
		expandedBook(t, asset.Spot, currency.NewPair(currency.USD, currency.BTC), 25, "R0"),
		expandedBook(t, asset.Margin, testETHUSD, 100, "R0"),
		expandedBook(t, asset.Margin, bitcoinTether, 100, "R0"),
		expandedBook(t, asset.Margin, litecoin, 100, "P0"),
		expandedBook(t, asset.MarginFunding, currency.Pair{Base: currency.BTC}, 25, "P0"),
		expandedBook(t, asset.USDTMarginedFutures, currency.NewPair(currency.NewCode("ETHF0"), testDerivativePair.Quote), 25, "R0"),
		expandedBook(t, asset.CoinMarginedFutures, currency.NewPair(currency.NewCode("LTCF0"), testCoinMarginedPair.Quote), 25, "R0"),
	}
	besides := map[string]subscription.List{"": nil, ", beside other pairs' channels": otherPairs}
	for _, s := range otherPairs {
		besides[", beside "+s.Pairs[0].String()+"'s "+s.Asset.String()+" channel"] = subscription.List{s}
	}
	for _, tc := range []struct {
		name string
		s    *subscription.Subscription
		// shared is the spot subscription whose channel margin shares, and carried another channel's, which has a connection
		// of its own. closed is whether that connection has closed
		shared, carried *subscription.Subscription
		closed, rest    bool
		invalid         []asset.Item
	}{
		{name: "a ticker's channel", s: fixtureSubscription(t, "ticker:tBTCUSD")},
		{name: "a book without a pair", s: withPairs(nil)},
		{name: "a book with an empty list of pairs", s: withPairs(currency.Pairs{})},
		{name: "a book with several pairs", s: withPairs(currency.Pairs{btc, testETHUSD})},
		{name: "a book's channel", s: spot, invalid: []asset.Item{asset.Spot}},
		{name: "a book's channel being resubscribed to", s: resubscribing, invalid: []asset.Item{asset.Spot}},
		{name: "a funding currency's channel", s: expandedBook(t, asset.MarginFunding, testFundingUSD, 25, "P0"), invalid: []asset.Item{asset.MarginFunding}},
		{name: "a USDT-margined pair's channel", s: expandedBook(t, asset.USDTMarginedFutures, testDerivativePair, 25, "R0"), invalid: []asset.Item{asset.USDTMarginedFutures}},
		{name: "a coin-margined pair's channel", s: expandedBook(t, asset.CoinMarginedFutures, testCoinMarginedPair, 25, "R0"), invalid: []asset.Item{asset.CoinMarginedFutures}},
		{name: "a book's channel margin shares", s: spot, shared: spot, invalid: []asset.Item{asset.Spot, asset.Margin}},
		{name: "an aggregated book's channel margin shares", s: spotLevels, shared: spotLevels, invalid: []asset.Item{asset.Spot, asset.Margin}},
		{name: "a book's channel beside margin's own", s: spot, carried: own, invalid: []asset.Item{asset.Spot}},
		{name: "margin's own channel", s: own, invalid: []asset.Item{asset.Margin}},
		{name: "margin's own channel beside a spot one it does not share", s: own, carried: spot, invalid: []asset.Item{asset.Margin}},
		{name: "margin's own channel once margin shares spot's", s: own, shared: spot, carried: spot, invalid: []asset.Item{asset.Margin}},
		{name: "margin's own channel once margin shares a deeper one of spot's", s: own, shared: spotDeep, carried: spotDeep, invalid: []asset.Item{asset.Margin}},
		{name: "margin's own aggregated channel once margin shares spot's", s: ownLevels, shared: spotLevels, carried: spotLevels, invalid: []asset.Item{asset.Margin}},
		{name: "margin's own channel beside another of margin's", s: own, carried: own},
		{name: "books REST has loaded since", s: spot, shared: spot, rest: true},
		{name: "books another channel carries", s: spot, shared: spot, carried: spot},
		{name: "books another channel carries, its pair given in lower case", s: spot, shared: spot, carried: withPairs(currency.Pairs{btc.Lower()})},
		{name: "books another channel carried until its connection closed", s: spot, shared: spot, carried: spot, closed: true, invalid: []asset.Item{asset.Spot, asset.Margin}},
		{name: "a margin book its own channel carries", s: spot, shared: spot, carried: own, invalid: []asset.Item{asset.Spot}},
		{name: "a margin book its own channel carried until its connection closed", s: spot, shared: spot, carried: own, closed: true, invalid: []asset.Item{asset.Spot, asset.Margin}},
		{name: "a margin book beside a spot channel margin does not share", s: spot, shared: spot, carried: spotLevels, invalid: []asset.Item{asset.Margin}},
	} {
		for beside, others := range besides {
			t.Run(tc.name+beside, func(t *testing.T) {
				t.Parallel()
				ex, test := newChannelTestExchange(t)
				conn, carrying := &stateConnection{Connection: test, connected: true}, &stateConnection{Connection: test, connected: true}
				sharing := make(map[string]*subscription.Subscription)
				if tc.shared != nil {
					sharing[tc.shared.QualifiedChannel] = tc.shared
				}
				for i, s := range others {
					if s == otherPairs[0] {
						sharing[s.QualifiedChannel] = s
					}
					confirmChannel(t, ex.wsChannels, conn, uint64(i+1), s)
				}
				ex.wsSharedChannels.set(sharing)
				if tc.carried != nil {
					confirmChannel(t, ex.wsChannels, carrying, 1, tc.carried)
				}
				carrying.connected = !tc.closed
				for _, a := range assets {
					loadTestBook(t, ex, a, tc.rest)
				}
				ex.invalidateUnfedBooks(tc.s)
				for _, a := range assets {
					_, err := orderbook.Get(ex.Name, testBookPair(a), a)
					if slices.Contains(tc.invalid, a) {
						assert.ErrorIsf(t, err, errWebsocketBookNotUpdated, "invalidateUnfedBooks should invalidate the %s book for %s", a, tc.name)
					} else {
						assert.NoErrorf(t, err, "invalidateUnfedBooks should leave the %s book valid for %s", a, tc.name)
					}
				}
			})
		}
	}
}

func TestInvalidateWebsocketBook(t *testing.T) {
	t.Parallel()
	t.Run("a book that is not loaded", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.invalidateWebsocketBook(currency.NewBTCUSD(), asset.Spot)
		_, err := orderbook.GetDepth(ex.Name, currency.NewBTCUSD(), asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookNotFound, "invalidateWebsocketBook should not create a book that is not loaded")
	})
	t.Run("a book that is already invalid", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		loadTestBook(t, ex, asset.Spot, false)
		depth, err := orderbook.GetDepth(ex.Name, currency.NewBTCUSD(), asset.Spot)
		require.NoError(t, err, "GetDepth must not error")
		require.ErrorIs(t, depth.Invalidate(errChecksumMismatch), errChecksumMismatch, "Invalidate must return the book's error with its reason")
		ex.invalidateWebsocketBook(currency.NewBTCUSD(), asset.Spot)
		_, err = orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Spot)
		assert.ErrorIs(t, err, errChecksumMismatch, "invalidateWebsocketBook should keep the reason a book is already invalid for")
	})
	for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.MarginFunding, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			ex, p := newTestExchange(t), testBookPair(a)
			loadTestBook(t, ex, a, false)
			ex.invalidateWebsocketBook(p, a)
			_, err := orderbook.Get(ex.Name, p, a)
			assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "invalidateWebsocketBook should invalidate a %s book the websocket loaded", a)
			assert.ErrorIsf(t, err, errWebsocketBookNotUpdated, "invalidateWebsocketBook should give its reason for the %s book", a)
			loadTestBook(t, ex, a, true)
			ex.invalidateWebsocketBook(p, a)
			_, err = orderbook.Get(ex.Name, p, a)
			assert.NoErrorf(t, err, "invalidateWebsocketBook should leave a %s book REST loaded valid", a)
		})
	}
}

func TestWebsocketRenewChannelAwaited(t *testing.T) {
	t.Parallel()
	ex, test := newChannelTestExchange(t)
	conn := &scriptedConnection{Connection: test}
	s := fixtureSubscription(t, "book:tBTCUSD:R0")
	s.QualifiedChannel = `{"channel":"book","symbol":"tBTCUSD","prec":"R0","len":"25"}`
	// A channel confirmed while its subscriber still awaits the confirmation is not renewed, as the subscriber abandons it
	// should its wait fail
	ex.wsChannels.await("abandoned")
	ex.wsChannels.addPending("abandoned", conn, s)
	_, err := ex.wsChannels.confirm("abandoned", conn, 7)
	require.NoError(t, err, "confirm must not error")
	ex.wsChannels.markFailed(conn, s, 1)
	assert.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), errWebsocketChannelAwaited, "a channel whose request is awaited should not be renewed")
	_, ok := ex.wsChannels.abandon("abandoned")
	require.True(t, ok, "abandon must drain the channel")
	assert.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), errWebsocketChannelDropped, "an abandoned channel should not be renewed")
	assert.Empty(t, conn.sent, "a renewal should send nothing for a channel whose request is awaited, or that is abandoned")

	ex.wsChannels.await("settled")
	ex.wsChannels.addPending("settled", conn, s)
	_, err = ex.wsChannels.confirm("settled", conn, 8)
	require.NoError(t, err, "confirm must not error")
	ex.wsChannels.settle("settled")
	conn.script = []func(any) ([]byte, error){
		func(any) ([]byte, error) { return []byte(`{"event":"unsubscribed","status":"OK","chanId":8}`), nil },
		func(payload any) ([]byte, error) {
			subID, _ := payload.(map[string]any)["subId"].(string)
			resp := []byte(`{"event":"subscribed","channel":"book","chanId":9,"symbol":"tBTCUSD","prec":"R0","len":"25","subId":"` + subID + `"}`)
			return resp, ex.wsHandleData(t.Context(), conn, resp)
		},
	}
	ex.wsChannels.markFailed(conn, s, 2)
	require.NoError(t, ex.wsRenewChannel(t.Context(), conn, s, 2), "wsRenewChannel must renew the channel of a request that has settled")
	assert.Same(t, s, ex.wsChannels.get(conn, 9), "the renewed channel should be mapped")
}

func TestResubscribeBook(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	const (
		book         = `{"channel":"book","symbol":"tBTCUSD","prec":"R0","len":"25"}`
		unsubscribed = `{"event":"unsubscribed","status":"OK","chanId":7}`
		// snapshot follows a frame's channel ID
		snapshot = `,[[1,100,0.5],[2,101,-0.25]],1792128962861]`
	)
	subIDOf := func(payload any) string {
		req, _ := payload.(map[string]any)
		subID, _ := req["subId"].(string)
		return subID
	}
	confirmation := func(payload any) []byte {
		return []byte(`{"event":"subscribed","channel":"book","chanId":8,"symbol":"tBTCUSD","prec":"R0","len":"25","subId":"` + subIDOf(payload) + `"}`)
	}
	duplicate := func(payload any) []byte {
		return []byte(`{"event":"error","msg":"subscribe: dup","code":10301,"chanId":8,"subId":"` + subIDOf(payload) + `"}`)
	}
	refusal := func(payload any) []byte {
		return []byte(`{"event":"error","msg":"subscribe: failed","code":10300,"subId":"` + subIDOf(payload) + `"}`)
	}
	// refuse answers a subscribe request with a refusal. The scripted connection matches no replies, so the reader takes it
	// for one arriving late, and forgets the request alone
	refuse := func(t *testing.T, ex *Exchange, conn websocket.Connection, reply func(any) []byte) func(any) ([]byte, error) {
		t.Helper()
		return func(payload any) ([]byte, error) {
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), conn, reply(payload)), websocket.ErrSubscriptionFailure, "the reader should report a refusal that answers no waiting request")
			return reply(payload), nil
		}
	}
	timeout := func(any) ([]byte, error) { return nil, websocket.ErrSignatureTimeout }
	recordSent := func(script []func(any) ([]byte, error)) *[]string {
		started, sent := time.Now(), new([]string)
		for i, reply := range script {
			script[i] = func(payload any) ([]byte, error) {
				event := " subscribe"
				if unsubscribe, ok := payload.(*wsUnsubscribeRequest); ok {
					event = " unsubscribe " + strconv.FormatUint(unsubscribe.ChannelID, 10)
				}
				*sent = append(*sent, time.Since(started).String()+event)
				return reply(payload)
			}
		}
		return sent
	}
	for _, tc := range []struct {
		name string
		// subscribe holds whether Bitfinex confirms each subscribe request the renewal sends, and late whether it does so
		// as the request's wait ends
		subscribe []bool
		late      bool
		closed    bool
		renewed   bool
	}{
		{name: "a channel renewed at once", subscribe: []bool{true}, renewed: true},
		{name: "a channel renewed on a retry", subscribe: []bool{false, true}, renewed: true},
		{name: "a channel confirmed as its wait ends", subscribe: []bool{true}, late: true, renewed: true},
		{name: "a connection closed before a retry", subscribe: []bool{false}, closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			scripted := &scriptedConnection{Connection: test}
			conn := &stateConnection{Connection: scripted, connected: !tc.closed}
			s := fixtureSubscription(t, "book:tBTCUSD:R0")
			s.QualifiedChannel = book
			confirmChannel(t, ex.wsChannels, conn, 7, s)
			scripted.script = append(scripted.script, func(payload any) ([]byte, error) {
				assert.Equal(t, &wsUnsubscribeRequest{Event: "unsubscribe", ChannelID: 7}, payload, "resubscribeBook should unsubscribe the book's channel")
				return []byte(unsubscribed), nil
			})
			for _, confirmed := range tc.subscribe {
				scripted.script = append(scripted.script, func(payload any) ([]byte, error) {
					if !confirmed {
						return refuse(t, ex, conn, refusal)(payload)
					}
					if err := ex.wsHandleData(t.Context(), conn, confirmation(payload)); err != nil {
						return nil, err
					}
					if tc.late {
						return nil, websocket.ErrSignatureTimeout
					}
					return confirmation(payload), nil
				})
			}
			ex.resubscribeBook(t.Context(), conn, s, testBitcoinBookKey, startBookResync(t, ex.wsBookResync, testBitcoinBookKey))
			if tc.late {
				// The snapshot follows the late confirmation, ending the resync before the renewal tries again
				require.Eventually(t, func() bool { return ex.wsChannels.get(conn, 8) == s }, 10*time.Second, time.Millisecond, "the late confirmation must map its channel")
				require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[8`+snapshot)), "the snapshot must be handled")
			}
			waitForRenewals(t, ex)
			assert.Emptyf(t, scripted.script, "resubscribeBook should send every request expected for %s", tc.name)
			assert.Equalf(t, tc.renewed, ex.wsChannels.get(conn, 8) == s, "resubscribeBook should renew the channel unless it gives up, for %s", tc.name)
			assert.Equalf(t, tc.renewed && !tc.late, ex.wsBookResync.pending(testBitcoinBookKey), "the resync should last until the renewed channel's snapshot or the renewal giving up, for %s", tc.name)
		})
	}

	// newChannel returns an exchange whose channel 7, on an open connection, carries a book's subscription
	newChannel := func(t *testing.T) (*Exchange, *scriptedConnection, *stateConnection, *subscription.Subscription) {
		t.Helper()
		ex, test := newChannelTestExchange(t)
		scripted := &scriptedConnection{Connection: test}
		conn := &stateConnection{Connection: scripted, connected: true}
		s := fixtureSubscription(t, "book:tBTCUSD:R0")
		s.QualifiedChannel = book
		confirmChannel(t, ex.wsChannels, conn, 7, s)
		return ex, scripted, conn, s
	}
	for _, tc := range []struct {
		name string
		// refused has Bitfinex refuse the renewal's retry as a duplicate of the channel it has yet to confirm, and takenOver
		// has a subscriber take the channel over once it is confirmed
		refused   bool
		takenOver bool
	}{
		{name: "a channel confirmed after its wait ended"},
		{name: "a channel confirmed after its wait ended that a subscriber takes over", takenOver: true},
		{name: "a channel confirmed after a retry is refused as its duplicate", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex, scripted, conn, s := newChannel(t)
				var late any
				scripted.script = []func(any) ([]byte, error){
					func(any) ([]byte, error) { return []byte(unsubscribed), nil },
					func(payload any) ([]byte, error) {
						late = payload
						return nil, websocket.ErrSignatureTimeout
					},
				}
				// The deadline ends a renewal that never stops retrying, which the fake clock would otherwise let run forever
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				if tc.refused {
					scripted.script = append(scripted.script, refuse(t, ex, conn, duplicate))
				}
				ex.resubscribeBook(ctx, conn, s, testBitcoinBookKey, startBookResync(t, ex.wsBookResync, testBitcoinBookKey))
				synctest.Wait()
				if tc.refused {
					time.Sleep(wsRenewRetryDelay)
					synctest.Wait()
				}
				require.Empty(t, scripted.script, "resubscribeBook must send every request expected before the late confirmation")
				require.NoError(t, ex.wsHandleData(t.Context(), conn, confirmation(late)), "the late confirmation must be handled")
				if tc.takenOver {
					// The renewal's next attempt finds the subscriber awaiting its request, refused as a duplicate, and the one after
					// finds the request settled
					ex.wsChannels.await("taker")
					require.True(t, ex.wsChannels.adopt(conn, 8, s, "taker"), "adopt must take the channel over")
					time.Sleep(wsRenewRetryDelay + time.Millisecond)
					ex.wsChannels.settle("taker")
				}
				ex.Websocket.Wg.Wait()
				assert.NoError(t, ctx.Err(), "resubscribeBook should stop once its channel is renewed")
				assert.Empty(t, scripted.sent, "resubscribeBook should not renew again the channel its late confirmation brought")
				assert.Same(t, s, ex.wsChannels.get(conn, 8), "resubscribeBook should leave the channel its late confirmation brought mapped")
				assert.True(t, ex.wsBookResync.pending(testBitcoinBookKey), "the resync should last until the renewed channel's snapshot")
				require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[8`+snapshot)), "the snapshot must be handled")
				assert.False(t, ex.wsBookResync.pending(testBitcoinBookKey), "the renewed channel's snapshot should end the resync")
			})
		})
	}

	for _, tc := range []struct {
		name string
		// confirmed is whether Bitfinex confirms the unsubscription, once its request has stopped waiting, before the retry
		confirmed bool
		sent      []string
	}{
		{name: "an unsubscription confirmed before the retry", confirmed: true, sent: []string{"0s unsubscribe 7", "1s subscribe", "3s subscribe"}},
		{name: "an unsubscription still unanswered at the retry", sent: []string{"0s unsubscribe 7", "1s unsubscribe 7", "1s subscribe", "3s subscribe"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex, scripted, conn, s := newChannel(t)
				scripted.script = []func(any) ([]byte, error){timeout}
				if !tc.confirmed {
					scripted.script = append(scripted.script, func(any) ([]byte, error) { return []byte(unsubscribed), nil })
				}
				scripted.script = append(scripted.script,
					refuse(t, ex, conn, refusal),
					func(payload any) ([]byte, error) {
						return confirmation(payload), ex.wsHandleData(t.Context(), conn, confirmation(payload))
					})
				sent := recordSent(scripted.script)
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				ex.resubscribeBook(ctx, conn, s, testBitcoinBookKey, startBookResync(t, ex.wsBookResync, testBitcoinBookKey))
				synctest.Wait()
				if tc.confirmed {
					require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(unsubscribed)), "the late unsubscription must be handled")
				}
				ex.Websocket.Wg.Wait()
				assert.NoError(t, ctx.Err(), "resubscribeBook should stop once its channel is renewed")
				assert.Equal(t, tc.sent, *sent, "resubscribeBook should replace the channel once it is unsubscribed, and double the delay before each retry")
				assert.Same(t, s, ex.wsChannels.get(conn, 8), "resubscribeBook should renew the channel")
			})
		})
	}

	// A replacement confirmed late can fail in turn before the renewal that requested it hears of it. The renewal its
	// failure starts takes over then, and alone renews the channel, at delays of its own
	for _, tc := range []struct {
		name string
		// adopted has the replacement fail as the earlier renewal's retry is refused as its duplicate, rather than before the
		// retry, and late has Bitfinex confirm the later renewal's unsubscription once its request has stopped waiting.
		// refusals is how many of the later renewal's subscriptions Bitfinex refuses first
		adopted  bool
		late     bool
		refusals int
		sent     []string
	}{
		{name: "whose unsubscription is confirmed late", late: true, sent: []string{"500ms unsubscribe 8", "1.5s subscribe"}},
		{name: "whose subscription is refused", refusals: 2, sent: []string{"500ms unsubscribe 8", "500ms subscribe", "1.5s subscribe", "3.5s subscribe"}},
		{name: "whose channel the earlier one adopts", adopted: true, sent: []string{"1s subscribe", "1s unsubscribe 8", "1s subscribe"}},
	} {
		// Bitfinex can give the last replacement the ID of the channel it replaces
		for _, id := range []string{"8", "9"} {
			t.Run("a later renewal "+tc.name+", then confirmed as channel "+id, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					ex, scripted, conn, s := newChannel(t)
					ex.wsSharedChannels.set(map[string]*subscription.Subscription{book: s})
					require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[7`+snapshot)), "the channel's snapshot must be handled")
					// The deadline ends a renewal that never stops retrying, which the fake clock would otherwise let run forever
					ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
					defer cancel()
					var first any
					// The earlier renewal's own goroutine can call failReplacement, which require must not end
					failReplacement := func() {
						assert.NoError(t, ex.wsHandleData(ctx, conn, confirmation(first)), "the replacement's late confirmation should be handled")
						assert.NoError(t, ex.wsHandleData(ctx, conn, []byte(`[8`+snapshot)), "the replacement's snapshot should be handled")
						assert.ErrorIs(t, ex.wsHandleData(ctx, conn, []byte(`[8,"cs",12345,1792128962862]`)), errChecksumMismatch, "the replacement's book should fail")
					}
					script := []func(any) ([]byte, error){
						func(any) ([]byte, error) { return []byte(unsubscribed), nil },
						func(payload any) ([]byte, error) {
							first = payload
							return timeout(payload)
						},
					}
					if tc.adopted {
						script = append(script, func(payload any) ([]byte, error) {
							failReplacement()
							return refuse(t, ex, conn, duplicate)(payload)
						})
					}
					if tc.late {
						script = append(script, timeout)
					} else {
						script = append(script, func(any) ([]byte, error) {
							return []byte(`{"event":"unsubscribed","status":"OK","chanId":8}`), nil
						})
					}
					script = append(script, slices.Repeat([]func(any) ([]byte, error){refuse(t, ex, conn, refusal)}, tc.refusals)...)
					script = append(script, func(payload any) ([]byte, error) {
						resp := bytes.Replace(confirmation(payload), []byte(`"chanId":8`), []byte(`"chanId":`+id), 1)
						return resp, ex.wsHandleData(t.Context(), conn, resp)
					})
					sent := recordSent(script)
					scripted.script = script
					require.ErrorIs(t, ex.wsHandleData(ctx, conn, []byte(`[7,"cs",12345,1792128962862]`)), errChecksumMismatch, "the channel's book must fail")
					if !tc.adopted {
						time.Sleep(wsRenewRetryDelay / 2)
						synctest.Wait()
						failReplacement()
					}
					if tc.late {
						synctest.Wait()
						require.NoError(t, ex.wsHandleData(ctx, conn, []byte(`{"event":"unsubscribed","status":"OK","chanId":8}`)), "the late unsubscription must be handled")
					}
					ex.Websocket.Wg.Wait()
					assert.NoError(t, ctx.Err(), "both renewals should stop once the channel is renewed")
					assert.Equal(t, slices.Concat([]string{"0s unsubscribe 7", "0s subscribe"}, tc.sent), *sent, "only the later renewal should renew the failed replacement, at its own delays")
					assert.Empty(t, scripted.sent, "neither renewal should replace the renewed channel")
					assert.Len(t, ex.wsChannels.channels, 1, "the renewed channel should be the only one mapped")
					assert.Empty(t, ex.wsChannels.pending, "no subscription should still await its confirmation")
					assert.True(t, ex.wsBookResync.pending(testBitcoinBookKey), "the later resync should last until the renewed channel's snapshot")
					require.NoError(t, ex.wsHandleData(ctx, conn, []byte(`[`+id+snapshot)), "the renewed channel's snapshot must be handled")
					assert.False(t, ex.wsBookResync.pending(testBitcoinBookKey), "the renewed channel's snapshot should end the later resync")
					for _, a := range []asset.Item{asset.Spot, asset.Margin} {
						_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), a)
						assert.NoErrorf(t, err, "the %s book should be valid once its channel is renewed", a)
					}
				})
			})
		}
	}

	t.Run("a channel whose earlier unsubscription is confirmed as its book fails", func(t *testing.T) {
		t.Parallel()
		ex, scripted, conn, s := newChannel(t)
		scripted.script = []func(any) ([]byte, error){func(payload any) ([]byte, error) {
			return confirmation(payload), ex.wsHandleData(t.Context(), conn, confirmation(payload))
		}}
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[7`+snapshot)), "the channel's snapshot must be handled")
		// The manager's unsubscription holds the renewal off until it stops waiting
		ex.wsRenewMu.RLock()
		failed := ex.wsHandleData(t.Context(), conn, []byte(`[7,"cs",12345,1792128962862]`))
		confirmed := ex.wsHandleData(t.Context(), conn, []byte(unsubscribed))
		ex.wsRenewMu.RUnlock()
		require.ErrorIs(t, failed, errChecksumMismatch, "the channel's book must fail")
		require.NoError(t, confirmed, "the unsubscription must be handled")
		waitForRenewals(t, ex)
		assert.Empty(t, scripted.script, "resubscribeBook should mark its channel before the reader parks it, and so subscribe it again")
		assert.Same(t, s, ex.wsChannels.get(conn, 8), "resubscribeBook should renew the channel")
	})

	t.Run("a channel the manager replaces before a retry", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex, scripted, conn, s := newChannel(t)
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
			scripted.script = []func(any) ([]byte, error){func(any) ([]byte, error) { return nil, websocket.ErrSignatureTimeout }}
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			defer cancel()
			ex.resubscribeBook(ctx, conn, s, testBitcoinBookKey, startBookResync(t, ex.wsBookResync, testBitcoinBookKey))
			synctest.Wait()
			scripted.script = []func(any) ([]byte, error){
				func(any) ([]byte, error) { return []byte(unsubscribed), nil },
				func(payload any) ([]byte, error) {
					return confirmation(payload), ex.wsHandleData(t.Context(), conn, confirmation(payload))
				},
			}
			require.NoError(t, ex.wsUnsubscribe(t.Context(), conn, subscription.List{s}), "wsUnsubscribe must not error")
			require.NoError(t, ex.wsSubscribe(t.Context(), conn, subscription.List{s}), "wsSubscribe must not error")
			require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[8`+snapshot)), "the snapshot must be handled")
			ex.Websocket.Wg.Wait()
			assert.NoError(t, ctx.Err(), "resubscribeBook should stop once a snapshot has ended its book's resync")
			assert.Empty(t, scripted.sent, "resubscribeBook should not renew a channel whose snapshot has ended its book's resync")
			assert.Same(t, s, ex.wsChannels.get(conn, 8), "resubscribeBook should leave the manager's channel mapped")
		})
	})

	t.Run("a channel whose snapshot arrives as it is unsubscribed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex, scripted, conn, s := newChannel(t)
			scripted.script = []func(any) ([]byte, error){
				func(any) ([]byte, error) {
					// The renewal sends its requests on its own goroutine, which require must not end
					assert.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[7`+snapshot)), "the snapshot should be handled")
					return []byte(unsubscribed), nil
				},
				func(payload any) ([]byte, error) {
					_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Spot)
					assert.ErrorIs(t, err, errWebsocketBookNotUpdated, "the book of an unsubscribed channel should be invalidated, though a snapshot ended its resync")
					return refuse(t, ex, conn, refusal)(payload)
				},
				func(payload any) ([]byte, error) {
					return confirmation(payload), ex.wsHandleData(t.Context(), conn, confirmation(payload))
				},
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			defer cancel()
			ex.resubscribeBook(ctx, conn, s, testBitcoinBookKey, startBookResync(t, ex.wsBookResync, testBitcoinBookKey))
			ex.Websocket.Wg.Wait()
			assert.NoError(t, ctx.Err(), "resubscribeBook should stop once its channel is renewed")
			assert.Empty(t, scripted.script, "resubscribeBook should subscribe an unsubscribed channel again, though a snapshot ended its book's resync")
			assert.Same(t, s, ex.wsChannels.get(conn, 8), "resubscribeBook should renew the channel once Bitfinex confirms it")
		})
	})

	for _, tc := range []struct {
		name  string
		later bool
	}{
		{name: "a channel unsubscribed meanwhile"},
		{name: "a channel unsubscribed meanwhile whose book has started a later resync", later: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			conn := &scriptedConnection{Connection: test}
			resync := startBookResync(t, ex.wsBookResync, testBitcoinBookKey)
			if tc.later {
				ex.wsBookResync.finish(testBitcoinBookKey)
				startBookResync(t, ex.wsBookResync, testBitcoinBookKey)
			}
			ex.resubscribeBook(t.Context(), conn, fixtureSubscription(t, "book:tBTCUSD:R0"), testBitcoinBookKey, resync)
			waitForRenewals(t, ex)
			assert.Equalf(t, tc.later, ex.wsBookResync.pending(testBitcoinBookKey), "resubscribeBook should abandon its own resync alone, for %s", tc.name)
			assert.Emptyf(t, conn.sent, "resubscribeBook should send nothing for %s", tc.name)
		})
	}

	t.Run("gives up once its context ends", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex, test := newChannelTestExchange(t)
			var refused int
			refuse := func(any) ([]byte, error) {
				refused++
				if refused > 3 {
					return nil, errWebsocketChannelDropped // Ends a renewal that retries too often, so the count fails
				}
				return []byte(`{"event":"error","msg":"unsubscribe: failed","code":10000,"chanId":7}`), nil
			}
			conn := &stateConnection{Connection: &scriptedConnection{Connection: test, script: slices.Repeat([]func(any) ([]byte, error){refuse}, 10)}, connected: true}
			s := fixtureSubscription(t, "book:tBTCUSD:R0")
			confirmChannel(t, ex.wsChannels, conn, 7, s)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			started := time.Now()
			ex.resubscribeBook(ctx, conn, s, testBitcoinBookKey, startBookResync(t, ex.wsBookResync, testBitcoinBookKey))
			waitForRenewals(t, ex)
			assert.Equal(t, 5*time.Second, time.Since(started), "resubscribeBook should stop waiting once its context ends")
			assert.Equal(t, 3, refused, "resubscribeBook should retry until its context ends")
			assert.False(t, ex.wsBookResync.pending(testBitcoinBookKey), "resubscribeBook should abandon the resync of a book it stops renewing")
		})
	})

	for _, tc := range []struct {
		name      string
		cancelled bool
	}{
		{name: "gives up once its context is cancelled during a request", cancelled: true},
		{name: "gives up once its context's deadline passes during a request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex, scripted, conn, s := newChannel(t)
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				scripted.script = []func(any) ([]byte, error){
					func(any) ([]byte, error) {
						if tc.cancelled {
							cancel()
						}
						<-ctx.Done()
						return nil, ctx.Err()
					},
					func(any) ([]byte, error) { return nil, errWebsocketChannelDropped }, // Ends a renewal that sends another
				}
				ex.resubscribeBook(ctx, conn, s, testBitcoinBookKey, startBookResync(t, ex.wsBookResync, testBitcoinBookKey))
				waitForRenewals(t, ex)
				assert.Len(t, scripted.script, 1, "resubscribeBook should send one request, and no other once its context ends")
				assert.Empty(t, scripted.sent, "resubscribeBook should send nothing without awaiting its reply")
				assert.False(t, ex.wsBookResync.pending(testBitcoinBookKey), "resubscribeBook should abandon the resync of a book it stops renewing")
			})
		})
	}

	t.Run("retries further and further apart", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex, scripted, conn, s := newChannel(t)
			scripted.script = append(scripted.script, func(any) ([]byte, error) { return []byte(unsubscribed), nil })
			exp := []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second, 15 * time.Second, 31 * time.Second, 63 * time.Second, 123 * time.Second}
			started := time.Now()
			var sent []time.Duration
			for i := range exp {
				scripted.script = append(scripted.script, func(payload any) ([]byte, error) {
					sent = append(sent, time.Since(started))
					if i < len(exp)-1 {
						return refuse(t, ex, conn, refusal)(payload)
					}
					return confirmation(payload), ex.wsHandleData(t.Context(), conn, confirmation(payload))
				})
			}
			// The deadline ends a renewal that never stops retrying, which the fake clock would otherwise let run forever
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			defer cancel()
			ex.resubscribeBook(ctx, conn, s, testBitcoinBookKey, startBookResync(t, ex.wsBookResync, testBitcoinBookKey))
			ex.Websocket.Wg.Wait()
			assert.NoError(t, ctx.Err(), "resubscribeBook should stop retrying once Bitfinex confirms the channel")
			assert.Equal(t, exp, sent, "resubscribeBook should double the delay before each retry, up to a minute")
			assert.Same(t, s, ex.wsChannels.get(conn, 8), "resubscribeBook should renew the channel once Bitfinex confirms it")
		})
	})
}

// closingConnection is a connection that closes after reporting itself connected once
type closingConnection struct {
	websocket.Connection
	reported bool
}

func (c *closingConnection) IsConnected() bool {
	defer func() { c.reported = true }()
	return !c.reported
}

func TestWebsocketRenewWait(t *testing.T) {
	t.Parallel()
	const delay = 2 * time.Second
	open := func(conn websocket.Connection) websocket.Connection {
		return &stateConnection{Connection: conn, connected: true}
	}
	for _, tc := range []struct {
		name string
		conn func(websocket.Connection) websocket.Connection
		// deadline is when the context ends of itself, if it does, and end what else happens a second into the wait
		deadline time.Duration
		end      func(*Exchange, context.CancelFunc)
		waited   time.Duration
		retry    bool
	}{
		{name: "the delay passes", conn: open, waited: delay, retry: true},
		{name: "a closed connection", conn: func(conn websocket.Connection) websocket.Connection { return &stateConnection{Connection: conn} }},
		{name: "a connection closing during the delay", conn: func(conn websocket.Connection) websocket.Connection { return &closingConnection{Connection: conn} }, waited: delay},
		{name: "the context is cancelled", conn: open, end: func(_ *Exchange, cancel context.CancelFunc) { cancel() }, waited: time.Second},
		{name: "the context's deadline passes", conn: open, deadline: time.Second, waited: time.Second},
		{name: "the websocket shuts down", conn: open, end: func(ex *Exchange, _ context.CancelFunc) { close(ex.Websocket.ShutdownC) }, waited: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex, test := newChannelTestExchange(t)
				conn := tc.conn(test)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.deadline != 0 {
					ctx, cancel = context.WithTimeout(ctx, tc.deadline)
					defer cancel()
				}
				if tc.end != nil {
					time.AfterFunc(time.Second, func() { tc.end(ex, cancel) })
				}
				started := time.Now()
				assert.Equalf(t, tc.retry, ex.wsRenewWait(ctx, conn, delay), "wsRenewWait should allow a retry only once its delay passes on an open connection, for %s", tc.name)
				assert.Equalf(t, tc.waited, time.Since(started), "wsRenewWait should wait no longer than a retry can follow, for %s", tc.name)
			})
		})
	}
}

func TestWebsocketRenewalAwaitsSubscription(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	// A book whose checksum fails while its subscriber awaits the confirmation is not renewed then, and once the wait
	// fails its channel is only unsubscribed
	ex, test := newChannelTestExchange(t)
	conn := &scriptedConnection{Connection: test}
	s := fixtureSubscription(t, "book:tBTCUSD:R0")
	s.QualifiedChannel = `{"channel":"book","symbol":"tBTCUSD","prec":"R0","len":"25"}`
	var renewed bool
	conn.script = []func(any) ([]byte, error){
		func(payload any) ([]byte, error) {
			subID, _ := payload.(map[string]any)["subId"].(string)
			require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"event":"subscribed","channel":"book","chanId":7,"symbol":"tBTCUSD","prec":"R0","len":"25","subId":"`+subID+`"}`)), "the confirmation must be handled")
			require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[7,[[1,100,0.5],[2,101,-0.25]],1792128962861]`)), "the snapshot must be handled")
			require.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(`[7,"cs",12345,1792128962862]`)), errChecksumMismatch, "a checksum the book does not match must be reported")
			assert.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), errWebsocketChannelAwaited, "a renewal during the wait should await the subscription")
			return nil, websocket.ErrSignatureTimeout
		},
		func(any) ([]byte, error) {
			renewed = true
			return nil, websocket.ErrSignatureTimeout
		},
	}
	require.ErrorIs(t, ex.wsSubscribeChannel(t.Context(), conn, s), websocket.ErrSignatureTimeout, "wsSubscribeChannel must return the wait's error")
	waitForRenewals(t, ex)
	assert.False(t, renewed, "a channel whose subscription awaited its confirmation should not be renewed")
	assert.Equal(t, []string{`{"event":"unsubscribe","chanId":7}`}, conn.sent, "the abandoned channel should be unsubscribed once")
}

func TestWebsocketRenewalAfterSubscription(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	// A book whose checksum fails while its subscriber awaits the confirmation is renewed once the subscriber hears it
	ex, test := newChannelTestExchange(t)
	conn := &scriptedConnection{Connection: test}
	s := fixtureSubscription(t, "book:tBTCUSD:R0")
	s.QualifiedChannel = `{"channel":"book","symbol":"tBTCUSD","prec":"R0","len":"25"}`
	ex.wsChannels.await("initial")
	ex.wsChannels.addPending("initial", conn, s)
	_, err := ex.wsChannels.confirm("initial", conn, 7)
	require.NoError(t, err, "confirm must not error")
	require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[7,[[1,100,0.5],[2,101,-0.25]],1792128962861]`)), "the snapshot must be handled")
	conn.script = []func(any) ([]byte, error){
		func(any) ([]byte, error) { return []byte(`{"event":"unsubscribed","status":"OK","chanId":7}`), nil },
		func(payload any) ([]byte, error) {
			subID, _ := payload.(map[string]any)["subId"].(string)
			resp := []byte(`{"event":"subscribed","channel":"book","chanId":8,"symbol":"tBTCUSD","prec":"R0","len":"25","subId":"` + subID + `"}`)
			return resp, ex.wsHandleData(t.Context(), conn, resp)
		},
	}
	require.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(`[7,"cs",12345,1792128962862]`)), errChecksumMismatch, "a checksum the book does not match must be reported")
	// The renewal's first attempt finds the request awaited, and its retry follows a second later
	time.Sleep(100 * time.Millisecond)
	ex.wsChannels.settle("initial")
	waitForRenewals(t, ex)
	assert.Same(t, s, ex.wsChannels.get(conn, 8), "the channel should be renewed once its subscription has settled")
}

func TestWebsocketUnsubscribe(t *testing.T) {
	t.Parallel()
	t.Run("a parked subscription", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test}
		s := subscribeFixtureChannel(t, ex, conn, "ticker:tBTCUSD")
		channelID, ok := ex.wsChannels.idOf(conn, s)
		require.True(t, ok, "the ticker's channel must be confirmed")
		ex.wsChannels.markFailed(conn, s, 1)
		ex.wsChannels.park(conn, channelID)
		require.True(t, isParked(ex.wsChannels, conn, s), "park must keep the subscription for its renewal")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, ex.wsUnsubscribe(t.Context(), conn, subscription.List{s}), "wsUnsubscribe must not error for a parked subscription")
		assert.False(t, isParked(ex.wsChannels, conn, s), "unsubscribing a parked subscription should cancel its renewal")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "unsubscribing a parked subscription should forget it")
		assert.ErrorIs(t, ex.wsRenewChannel(t.Context(), conn, s, 1), errWebsocketChannelDropped, "a renewal cancelled by unsubscribing should not subscribe")
		assert.Empty(t, conn.sent, "unsubscribing a parked subscription should send no request, as its channel is already unsubscribed")
	})
	for name, clone := range map[string]bool{"a subscription without a channel": false, "a copy of a subscription without a channel": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			conn := &scriptedConnection{Connection: test}
			s := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}, QualifiedChannel: `{"channel":"ticker"}`}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
			if clone {
				s = s.Clone()
			}
			require.NoError(t, ex.wsUnsubscribe(t.Context(), conn, subscription.List{s}), "wsUnsubscribe must not error for a subscription without a channel")
			assert.Empty(t, ex.Websocket.GetSubscriptions(), "wsUnsubscribe should forget a subscription without a channel")
			assert.Equal(t, subscription.UnsubscribedState, s.State(), "wsUnsubscribe should mark the subscription it is given unsubscribed, as the manager checks its own")
			assert.Empty(t, conn.sent, "wsUnsubscribe should send no request for a subscription without a channel")
		})
	}
	t.Run("a subscription it cannot expand", func(t *testing.T) {
		t.Parallel()
		ex, conn := newChannelTestExchange(t)
		reserved := &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}, Params: map[string]any{"symbol": "tLTCUSD"}}
		assert.ErrorIs(t, ex.wsUnsubscribe(t.Context(), conn, subscription.List{reserved}), errSubscriptionParamReserved, "wsUnsubscribe should report a subscription it cannot expand")
	})
	t.Run("a channel Bitfinex does not unsubscribe", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){func(any) ([]byte, error) {
			return []byte(`{"event":"error","msg":"unsubscribe: failed","code":10000,"chanId":7}`), nil
		}}}
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		confirmChannel(t, ex.wsChannels, conn, 7, s)
		err := ex.wsUnsubscribe(t.Context(), conn, subscription.List{s})
		require.ErrorIs(t, err, errWebsocketUnsubscribe, "wsUnsubscribe must report a channel Bitfinex does not unsubscribe")
		assert.ErrorContains(t, err, s.String(), "wsUnsubscribe should name the subscription")
		assert.Equal(t, subscription.List{s}, ex.Websocket.GetSubscriptions(), "wsUnsubscribe should not forget a subscription Bitfinex does not unsubscribe")
		assert.Equal(t, subscription.SubscribedState, s.State(), "wsUnsubscribe should leave a subscription Bitfinex does not unsubscribe subscribed")
		assert.Same(t, s, ex.wsChannels.get(conn, 7), "wsUnsubscribe should leave a channel Bitfinex does not unsubscribe mapped")
	})
}

func TestWebsocketAuthenticate(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	configured := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
	for _, tc := range []struct {
		name    string
		creds   *accounts.Credentials
		reply   string
		waitErr error
		canUse  bool
		retried bool
	}{
		{name: "an accepted key", creds: configured, reply: `{"event":"auth","status":"OK","chanId":0}`, canUse: true},
		{name: "a refused key", creds: configured, reply: `{"event":"auth","status":"FAILED","code":10100,"msg":"apikey: invalid"}`, canUse: true, retried: true},
		{name: "a key Bitfinex does not answer for", creds: configured, waitErr: websocket.ErrSignatureTimeout, canUse: true, retried: true},
		{name: "a login that cannot be sent", creds: configured, waitErr: websocket.ErrNotConnected, canUse: true, retried: true},
		{name: "a login whose caller stops waiting", creds: configured, waitErr: context.Canceled, canUse: true, retried: true},
		{name: "a key without its secret", creds: &accounts.Credentials{Key: testAPIKey}},
		{name: "no key but the call's own"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			ex.SkipAuthCheck = false
			sharedtestvalues.SetTestCredentials(ex, tc.creds)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			require.NotEmpty(t, ex.wsWalletCalcs.request([]string{"wallet_exchange_BTC"}), "request must ask for a wallet's calculation")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			conn := &scriptedConnection{Connection: test, script: []func(any) ([]byte, error){func(any) ([]byte, error) {
				if errors.Is(tc.waitErr, context.Canceled) {
					cancel()
				}
				return []byte(tc.reply), tc.waitErr
			}}}
			if tc.creds == nil {
				ctx = accounts.DeployCredentialsToContext(ctx, configured)
			}
			require.NoErrorf(t, ex.wsAuthenticate(ctx, conn), "wsAuthenticate must not error for %s, as the manager would then shut the connection down", tc.name)
			assert.Equalf(t, tc.canUse, len(conn.script) == 0, "wsAuthenticate should send a login only with an account to log in as, for %s", tc.name)
			assert.Equalf(t, tc.canUse, ex.Websocket.CanUseAuthenticatedEndpoints(), "wsAuthenticate should turn authenticated websocket use off only without an account to log in as, for %s", tc.name)
			assert.Equalf(t, tc.retried, ex.wsAccountFailed.Load(), "wsAuthenticate should have the account connection tried again only after the configured account's login fails, for %s", tc.name)
			assert.Empty(t, ex.wsWalletCalcs.pending, "wsAuthenticate should forget the calculations the last connection asked for")
		})
	}

	for name, deploy := range map[string]func(context.Context) context.Context{
		"another account's credentials": func(ctx context.Context) context.Context {
			return accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: "other", Secret: "other-secret"})
		},
		"a sub account": func(ctx context.Context) context.Context {
			return accounts.DeploySubAccountOverrideToContext(ctx, "other")
		},
	} {
		t.Run("a websocket enabled with "+name, func(t *testing.T) {
			t.Parallel()
			const accepted = `{"event":"auth","status":"OK","chanId":0}`
			ex, test := newChannelTestExchange(t)
			configured := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret, SubAccount: "desk"}
			sharedtestvalues.SetTestCredentials(ex, configured)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			conn := &scriptedConnection{Connection: test}
			conn.script = []func(any) ([]byte, error){func(payload any) ([]byte, error) {
				req, ok := payload.(*wsAuthRequest)
				require.True(t, ok, "wsAuthenticate must send an authentication request")
				assert.Equalf(t, testAPIKey, req.APIKey, "wsAuthenticate should send the configured account's key for a websocket enabled with %s", name)
				readLoginReply(t, ex, conn, accepted)
				return []byte(accepted), nil
			}}
			require.NoErrorf(t, ex.wsAuthenticate(deploy(t.Context()), conn), "wsAuthenticate must not error for a websocket enabled with %s", name)
			assert.Equalf(t, configured, ex.wsLogin.credentials(conn), "wsAuthenticate should log in as the configured account for a websocket enabled with %s", name)
		})
	}

	t.Run("the account connection", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex := newTestExchange(t)
		// Bitfinex keeps one nonce per key across REST and the websocket
		before := ex.Requester.GetNonce(nonce.UnixNano)
		venue := connectWebsocketTestExchange(t, ex, nil)
		assert.True(t, ex.wsLogin.open(), "authenticating should log the account connection in")
		if !mockTests {
			return
		}
		auth := venue.events("auth")
		require.Len(t, auth, 1, "the account connection must authenticate")
		assert.Equal(t, testAPIKey, auth[0]["apiKey"], "authentication should send the API key")
		authNonce, ok := auth[0]["authNonce"].(string)
		require.True(t, ok, "authentication must send its nonce as a string")
		assert.Equal(t, "AUTH"+authNonce, auth[0]["authPayload"], "authentication should sign AUTH and the nonce")
		sent, err := strconv.ParseInt(authNonce, 10, 64)
		require.NoError(t, err, "authentication's nonce must be a number")
		assert.Greater(t, sent, int64(before), "authentication's nonce should follow the REST requests signed before it")
		assert.Greater(t, int64(ex.Requester.GetNonce(nonce.UnixNano)), sent, "REST requests signed after authenticating should follow its nonce")

		// A nonce a REST request overtook is refused, and authentication tries again with a fresh one
		retried := newTestExchange(t)
		retriedVenue := connectWebsocketTestExchange(t, retried, nil, withRefusedAuthNonces(wsAuthNonceAttempts-1))
		assert.True(t, retried.wsLogin.open(), "authentication should succeed once Bitfinex takes its nonce")
		retriedAuth := retriedVenue.events("auth")
		require.Len(t, retriedAuth, wsAuthNonceAttempts, "authentication must try again while its nonce is refused")
		var last int64
		for _, a := range retriedAuth {
			n, ok := a["authNonce"].(string)
			require.True(t, ok, "authentication must send its nonce as a string")
			sent, err := strconv.ParseInt(n, 10, 64)
			require.NoError(t, err, "authentication's nonce must be a number")
			assert.Greater(t, sent, last, "each authentication should send a larger nonce than the last")
			last = sent
		}
		refused := newTestExchange(t)
		connectWebsocketTestExchange(t, refused, nil, withRefusedAuthNonces(wsAuthNonceAttempts))
		assert.False(t, refused.wsLogin.open(), "authentication should give up once Bitfinex refuses every nonce")

		// The mock authenticates only the placeholder key's signature
		bad := newTestExchange(t)
		bad.SetCredentials(&accounts.Credentials{Key: "other", Secret: testAPISecret})
		connectWebsocketTestExchange(t, bad, nil)
		assert.False(t, bad.wsLogin.open(), "a rejected authentication should leave the account connection without a login")
		assert.True(t, bad.Websocket.IsConnected(), "a rejected authentication should leave the public connection up")
		assert.ErrorIs(t, bad.AuthenticateWebsocket(t.Context()), errWebsocketAuthentication, "AuthenticateWebsocket should report a rejected authentication")
	})
}
