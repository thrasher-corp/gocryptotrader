package bybit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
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
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

var errUnexpectedRequest = errors.New("unexpected request type")

// FixtureConnection is a websocket connection that answers requests without a server
type FixtureConnection struct {
	url                               string
	dialError                         error
	sendMessageReturnResponseOverride []byte
	// reply answers each request sent through SendMessageReturnResponse when set
	reply func(request any) ([]byte, error)
	sent  []any
	match *websocket.Match
	websocket.Connection
}

func (d *FixtureConnection) SetupPingHandler(request.EndpointLimit, websocket.PingHandler) {}

func (d *FixtureConnection) GetURL() string { return d.url }

func (d *FixtureConnection) Dial(context.Context, *gws.Dialer, http.Header, url.Values) error {
	return d.dialError
}

func (d *FixtureConnection) SendMessageReturnResponse(_ context.Context, _ request.EndpointLimit, _, req any) ([]byte, error) {
	d.sent = append(d.sent, req)
	if d.reply != nil {
		return d.reply(req)
	}
	if d.sendMessageReturnResponseOverride != nil {
		return d.sendMessageReturnResponseOverride, nil
	}
	return []byte(`{"success":true,"ret_msg":"subscribe","conn_id":"5758770c-8152-4545-a84f-dae089e56499","req_id":"1","op":"subscribe"}`), nil
}

func (d *FixtureConnection) SendJSONMessage(context.Context, request.EndpointLimit, any) error {
	return nil
}

func (d *FixtureConnection) RequireMatchWithData(signature any, data []byte) error {
	return d.match.RequireMatchWithData(signature, data)
}

func (d *FixtureConnection) IncomingWithData(signature any, data []byte) bool {
	return d.match.IncomingWithData(signature, data)
}

// signatureConnection is a FixtureConnection that records the signature each request waits on, which decides whether
// the reply can reach it
type signatureConnection struct {
	*FixtureConnection
	signatures []any
}

func (c *signatureConnection) SendMessageReturnResponse(ctx context.Context, epl request.EndpointLimit, signature, req any) ([]byte, error) {
	c.signatures = append(c.signatures, signature)
	return c.FixtureConnection.SendMessageReturnResponse(ctx, epl, signature, req)
}

// contextConnection is a FixtureConnection that returns a request's context error once the context is done, as a
// connection waiting for the request's reply does
type contextConnection struct {
	*FixtureConnection
}

func (c *contextConnection) SendMessageReturnResponse(ctx context.Context, epl request.EndpointLimit, signature, req any) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.FixtureConnection.SendMessageReturnResponse(ctx, epl, signature, req)
}

// silentConnection is a FixtureConnection that signals each request on received and never answers it, so the request
// waits until its context ends
type silentConnection struct {
	*FixtureConnection
	received chan struct{}
}

func (c *silentConnection) SendMessageReturnResponse(ctx context.Context, _ request.EndpointLimit, _, req any) ([]byte, error) {
	c.sent = append(c.sent, req)
	c.received <- struct{}{}
	<-ctx.Done()
	return nil, ctx.Err()
}

// pingConnection is a FixtureConnection that records the heartbeat each SetupPingHandler call asks for
type pingConnection struct {
	*FixtureConnection
	limits   []request.EndpointLimit
	handlers []websocket.PingHandler
}

func (c *pingConnection) SetupPingHandler(epl request.EndpointLimit, handler websocket.PingHandler) {
	c.limits = append(c.limits, epl)
	c.handlers = append(c.handlers, handler)
}

// replySequence returns a reply func answering each request with the next of replies in turn; an empty reply fails
// the send with errFixtureSend
func replySequence(replies ...string) func(any) ([]byte, error) {
	return func(any) ([]byte, error) {
		if len(replies) == 0 {
			return nil, errUnexpectedRequest
		}
		reply := replies[0]
		replies = replies[1:]
		if reply == "" {
			return nil, errFixtureSend
		}
		return []byte(reply), nil
	}
}

// websocketTestInstance returns an exchange of its own for a websocket test, without the recorded REST responses. Its
// WebsocketResponseMaxLimit is two minutes, so a test that waits a minute for a request fails before that limit can
// end the request
func websocketTestInstance(tb testing.TB) *Exchange {
	tb.Helper()
	ex := new(Exchange)
	require.NoError(tb, testexch.Setup(ex), "Setup must not error")
	ex.WebsocketResponseMaxLimit = 2 * time.Minute
	return ex
}

// withMockCredentials gives ex the placeholder credentials, which account storage keys balances by
func withMockCredentials(ex *Exchange) *Exchange {
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	return ex
}

// stopWebsocket disables and shuts down the websocket of ex, so its connection monitor does not reconnect to a closed
// mock server
func stopWebsocket(t *testing.T, ex *Exchange) {
	t.Helper()
	assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
	if err := ex.Websocket.Shutdown(); err != nil {
		assert.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown should only fail because the websocket is not connected")
	}
}

// newStreamInstance returns an exchange of its own whose websocket holds only the connection setup returns, registered
// as Setup registers it, with subs configured. The connection keeps to the exchange's rate limits, which setup may change
func newStreamInstance(t *testing.T, setup func(*Exchange) *websocket.ConnectionSetup, subs subscription.List) *Exchange {
	t.Helper()
	ex := websocketTestInstance(t)
	ex.Websocket = websocket.NewManager()
	connection := setup(ex)
	require.NoError(t, ex.Websocket.Setup(&websocket.ManagerSetup{
		ExchangeConfig:               ex.Config,
		Features:                     &ex.Features.Supports.WebsocketCapabilities,
		UseMultiConnectionManagement: true,
		RateLimitDefinitions:         ex.GetRateLimiterDefinitions(),
	}), "Websocket.Setup must not error")
	require.NoError(t, ex.Websocket.SetupNewConnection(connection), "SetupNewConnection must not error")
	ex.Features.Subscriptions = subs
	t.Cleanup(func() { stopWebsocket(t, ex) })
	return ex
}

// optionStreamConnection returns an exchange of its own and its connection to a mock option stream that handler
// answers; the connection has the exchange's limit for each reply, so a test cancels the context of a request left
// unanswered
func optionStreamConnection(t *testing.T, handler mockws.WsMockFunc) (*Exchange, websocket.Connection) {
	t.Helper()
	server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, handler))
	server.Start()
	streamURL := "ws" + strings.TrimPrefix(server.URL, "http")
	ex := newStreamInstance(t, func(ex *Exchange) *websocket.ConnectionSetup {
		return &websocket.ConnectionSetup{
			URL:                  streamURL,
			ResponseCheckTimeout: ex.WebsocketResponseCheckTimeout,
			ResponseMaxLimit:     ex.WebsocketResponseMaxLimit,
			Connector:            ex.WebsocketConnect,
			Handler: func(ctx context.Context, conn websocket.Connection, resp []byte) error {
				return ex.wsHandleData(ctx, conn, asset.Options, resp)
			},
			SubscriptionsNotRequired: true,
			MessageFilter:            asset.Options,
		}
	}, nil)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	conn, err := ex.Websocket.GetConnection(asset.Options)
	require.NoError(t, err, "GetConnection must not error")
	return ex, conn
}

// streamMock answers each subscription request with what reply builds from it, and each ping with a pong, recording
// the requests it answers
type streamMock struct {
	reply    func(*SubscriptionRequest) []byte
	mu       sync.Mutex
	requests []SubscriptionRequest
}

func (m *streamMock) handle(_ testing.TB, msg []byte, c *gws.Conn) error {
	var req SubscriptionRequest
	if err := json.Unmarshal(msg, &req); err != nil {
		return err
	}
	if req.Operation == "ping" {
		return c.WriteMessage(gws.TextMessage, []byte(`{"op":"pong","args":["1791534543114"],"conn_id":"d7k2mock"}`))
	}
	m.mu.Lock()
	m.requests = append(m.requests, req)
	m.mu.Unlock()
	return c.WriteMessage(gws.TextMessage, m.reply(&req))
}

func (m *streamMock) received() []SubscriptionRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}

// fixtureFrames returns the frames a fixture file holds, one per line
func fixtureFrames(tb testing.TB, path string) [][]byte {
	tb.Helper()
	f, err := os.Open(path)
	require.NoErrorf(tb, err, "fixture %s must open", path)
	defer f.Close()
	var frames [][]byte
	s := bufio.NewScanner(f)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		if line := bytes.TrimSpace(s.Bytes()); len(line) != 0 {
			frames = append(frames, bytes.Clone(line))
		}
	}
	require.NoErrorf(tb, s.Err(), "fixture %s must read", path)
	require.NotEmptyf(tb, frames, "fixture %s must hold frames", path)
	return frames
}

// decodeFramesStrictly decodes each frame into T, refusing keys T does not model
func decodeFramesStrictly[T any](tb testing.TB, frames [][]byte) []T {
	tb.Helper()
	decoded := make([]T, len(frames))
	for i, frame := range frames {
		d := json.NewDecoder(bytes.NewReader(frame))
		d.DisallowUnknownFields()
		require.NoErrorf(tb, d.Decode(&decoded[i]), "frame %d must decode into %T without unknown keys", i, decoded[i])
	}
	return decoded
}

// liveStreamFrames subscribes to topics on a Bybit stream and returns up to perTopic frames pushed for each topic, and
// the reply to the subscription, within the wait. Reads run in a goroutine so the window never needs a read deadline
func liveStreamFrames(tb testing.TB, streamURL string, wait time.Duration, perTopic int, topics ...string) (frames [][]byte, reply []byte) {
	tb.Helper()
	conn, resp, err := gws.DefaultDialer.DialContext(tb.Context(), streamURL, nil)
	if resp != nil {
		resp.Body.Close()
	}
	require.NoError(tb, err, "Dial must not error")
	defer conn.Close()
	read := make(chan []byte, 256)
	go func() {
		defer close(read)
		for {
			_, p, err := conn.ReadMessage()
			if err != nil {
				return
			}
			select {
			case read <- p:
			default: // A busy topic must not stall the reader; later frames are not needed
			}
		}
	}()
	req, err := json.Marshal(&SubscriptionRequest{RequestID: "1", Operation: subscribeOperation, Arguments: topics})
	require.NoError(tb, err, "Marshal must not error")
	require.NoError(tb, conn.WriteMessage(gws.TextMessage, req), "WriteMessage must not error")
	counts := make(map[string]int, len(topics))
	window := time.After(wait)
	heartbeat := time.NewTicker(websocketPingInterval)
	defer heartbeat.Stop()
	for {
		select {
		case <-heartbeat.C:
			require.NoError(tb, conn.WriteMessage(gws.TextMessage, []byte(`{"op":"ping"}`)), "WriteMessage must not error for a ping")
		case p, ok := <-read:
			require.True(tb, ok, "stream must stay open")
			topic, _ := jsonparser.GetString(p, "topic")
			switch {
			case topic == "" && reply == nil:
				reply = p
			case slices.Contains(topics, topic) && counts[topic] < perTopic:
				counts[topic]++
				frames = append(frames, p)
			}
			if reply != nil && len(counts) == len(topics) && !slices.ContainsFunc(slices.Collect(maps.Values(counts)), func(c int) bool { return c < perTopic }) {
				return frames, reply
			}
		case <-window:
			require.NotNil(tb, reply, "subscription must be answered")
			return frames, reply
		}
	}
}

func TestAuxiliaryStreamURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		url string
		exp string
		err error
	}{
		{url: spotPublic, exp: mainnetStreamOrigin},
		{url: "wss://stream-testnet.bybit.com/v5/public/spot", exp: "wss://stream-testnet.bybit.com"},
		{url: "ws://127.0.0.1:8443/v5/public/spot", exp: "ws://127.0.0.1:8443"},
		{url: "ws://127.0.0.1:8443/bybit/v5/public/spot?region=eu#spot", exp: "ws://127.0.0.1:8443"},
		{url: "wss://stream.bybit.tr/v5/public/spot", exp: mainnetStreamOrigin},
		{url: "wss://stream.bybit.kz/v5/public/spot", exp: mainnetStreamOrigin},
		{url: "wss://stream.bybit.ae/v5/public/spot", exp: mainnetStreamOrigin},
		{url: "wss://stream.bybit.eu/v5/public/spot", exp: mainnetStreamOrigin},
		{url: "wss://stream.bybitgeorgia.ge:443/v5/public/spot", exp: mainnetStreamOrigin},
		{url: "wss://stream.bybit.id/v5/public/spot", exp: mainnetStreamOrigin},
		{url: "wss://stream.manepa.jp/v5/public/spot", exp: mainnetStreamOrigin},
		{url: "wss://stream.spark-fintech.com/v5/public/spot", exp: mainnetStreamOrigin},
		// The regional testnet hosts that resolve answer some or all of the three streams with 504 Gateway Timeout, and
		// Bybit's testnet serves all three
		{url: "wss://stream-testnet.spark-fintech.com/v5/public/spot", exp: "wss://stream-testnet.bybit.com"},
		{url: "wss://stream-testnet.bybit.kz/v5/public/spot", exp: "wss://stream-testnet.bybit.com"},
		{url: "wss://stream-testnet.bybit.eu/v5/public/spot", exp: "wss://stream-testnet.bybit.com"},
		{url: "wss://STREAM-TESTNET.BYBIT.AE/v5/public/spot", exp: "wss://stream-testnet.bybit.com"},
		// Hosts compare without regard to case, and a server Bybit does not name keeps its streams
		{url: "wss://STREAM.BYBIT.TR/v5/public/spot", exp: mainnetStreamOrigin},
		{url: "wss://STREAM.BYBIT.EU/v5/public/spot", exp: mainnetStreamOrigin},
		{url: "ws://stream.localhost:8443/v5/public/spot", exp: "ws://stream.localhost:8443"},
		{url: "wss://stream-testnet.bybits.org/v5/public/spot", exp: "wss://stream-testnet.bybits.org"},
		{url: "", err: common.ErrInvalidURL},
		{url: "/v5/public/spot", err: common.ErrInvalidURL},
		{url: "//stream.bybit.com/v5/public/spot", err: common.ErrInvalidURL},
		{url: "wss:///v5/public/spot", err: common.ErrInvalidURL},
		{url: "wss:stream.bybit.com/v5/public/spot", err: common.ErrInvalidURL},
		{url: "wss://stream.bybit.com:port/v5/public/spot", err: common.ErrInvalidURL},
		{url: "wss://stream bybit.com/v5/public/spot", err: common.ErrInvalidURL},
		{url: "wss://stream.bybit.com/v5/public/spot@eu", err: common.ErrInvalidURL},
	} {
		t.Run(strconv.Quote(tc.url), func(t *testing.T) {
			t.Parallel()
			for _, path := range []string{advancedEarnPath, rfqPublicPath, eventPublicPath} {
				t.Run(path, func(t *testing.T) {
					t.Parallel()
					got, err := auxiliaryStreamURL(tc.url, path)
					if tc.err != nil {
						assert.ErrorIsf(t, err, tc.err, "auxiliaryStreamURL should reject %q", tc.url)
						return
					}
					require.NoErrorf(t, err, "auxiliaryStreamURL must not error for %q", tc.url)
					assert.Equalf(t, tc.exp+path, got, "auxiliaryStreamURL should place %s of %q on %s", path, tc.url, tc.exp)
				})
			}
		})
	}
	// Every regional site's testnet host sends them to Bybit's testnet
	for _, host := range regionalStreamHosts {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			testnet := "wss://" + strings.Replace(host, "stream.", "stream-testnet.", 1)
			for _, path := range []string{advancedEarnPath, rfqPublicPath, eventPublicPath} {
				t.Run(path, func(t *testing.T) {
					t.Parallel()
					got, err := auxiliaryStreamURL(testnet+"/v5/public/spot", path)
					require.NoErrorf(t, err, "auxiliaryStreamURL must not error for %q", testnet)
					assert.Equalf(t, testnetStreamOrigin+path, got, "auxiliaryStreamURL should place %s of %q on %s", path, testnet, testnetStreamOrigin)
				})
			}
		})
	}
}

// auxiliaryStream returns an exchange connected through setup to the stream at path, with subs configured, its
// connection and the mock stream answering with reply, which serves the connection unless live tests run. The setup's
// message filter is set to path, so that the connection can be looked up
func auxiliaryStream(t *testing.T, path string, setup func(ex *Exchange, streamURL string) *websocket.ConnectionSetup, reply func(*SubscriptionRequest) []byte, subs subscription.List) (*Exchange, websocket.Connection, *streamMock) {
	t.Helper()
	streamURL := mainnetStreamOrigin + path
	mock := &streamMock{reply: reply}
	if mockTests {
		server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, mock.handle))
		server.Start()
		streamURL = "ws" + strings.TrimPrefix(server.URL, "http")
	}
	ex := newStreamInstance(t, func(ex *Exchange) *websocket.ConnectionSetup {
		s := setup(ex, streamURL)
		s.MessageFilter = path
		return s
	}, subs)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	conn, err := ex.Websocket.GetConnection(path)
	require.NoError(t, err, "GetConnection must not error")
	return ex, conn, mock
}

// TestAuxiliaryStreamSubscriptions connects each stream made only for configured channels, which subscribes through its
// connection's subscriber, then unsubscribes through its unsubscriber once the channels are no longer configured. Live
// runs use Bybit's streams, and mock runs a local stream answering as Bybit's does
func TestAuxiliaryStreamSubscriptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		path  string
		setup func(ex *Exchange, streamURL string) *websocket.ConnectionSetup
		reply func(testing.TB) func(*SubscriptionRequest) []byte
		// subscriptions returns the channels to configure and the topics Bybit is asked for
		subscriptions func(*testing.T) (subscription.List, []string)
	}{
		{
			name: "event public",
			path: eventPublicPath,
			setup: func(ex *Exchange, streamURL string) *websocket.ConnectionSetup {
				return ex.EventPublicConnectionSetup(ex.Config, streamURL)
			},
			reply: commandReply,
			subscriptions: func(t *testing.T) (subscription.List, []string) {
				t.Helper()
				symbol := eventTestSymbol(t)
				return subscription.List{
					{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": symbol}},
					{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": symbol}},
				}, []string{"orderbook.25." + symbol, "publicTrade." + symbol}
			},
		},
		{
			name: "RFQ public",
			path: rfqPublicPath,
			setup: func(ex *Exchange, streamURL string) *websocket.ConnectionSetup {
				return ex.RFQPublicConnectionSetup(ex.Config, streamURL)
			},
			reply: rfqReply,
			subscriptions: func(*testing.T) (subscription.List, []string) {
				return subscription.List{{Enabled: true, Channel: ChannelRFQPublicTrades}}, []string{ChannelRFQPublicTrades}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subs, topics := tc.subscriptions(t)
			ex, _, mock := auxiliaryStream(t, tc.path, tc.setup, tc.reply(t), subs)
			stored := ex.Websocket.GetSubscriptions()
			assert.ElementsMatch(t, topics, stored.QualifiedChannels(), "Connect should subscribe to every configured topic")
			for _, s := range stored {
				assert.Equalf(t, subscription.SubscribedState, s.State(), "Connect should mark %s subscribed", s.QualifiedChannel)
			}

			for _, s := range subs {
				s.Enabled = false
			}
			require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
			assert.Empty(t, ex.Websocket.GetSubscriptions(), "FlushChannels should unsubscribe from every topic no longer configured")
			if !mockTests {
				return
			}
			requests := mock.received()
			require.Len(t, requests, 2, "the stream must receive a subscribe and an unsubscribe request")
			for i, operation := range []string{subscribeOperation, unsubscribeOperation} {
				assert.Equalf(t, operation, requests[i].Operation, "request %d should be a %s request", i, operation)
				assert.ElementsMatchf(t, topics, requests[i].Arguments, "the %s request should name every configured topic", operation)
			}
		})
	}
}

func TestWebsocketConnect(t *testing.T) {
	t.Parallel()
	err := e.WebsocketConnect(t.Context(), &FixtureConnection{dialError: nil})
	require.NoError(t, err, "WebsocketConnect must not error")
	exp := errors.New("dial error")
	err = e.WebsocketConnect(t.Context(), &FixtureConnection{dialError: exp})
	require.ErrorIs(t, err, exp, "WebsocketConnect must return the dial error")

	conn := &pingConnection{FixtureConnection: &FixtureConnection{}}
	require.NoError(t, e.WebsocketConnect(t.Context(), conn), "WebsocketConnect must not error")
	assert.Equal(t, []request.EndpointLimit{wsSubscriptionEPL}, conn.limits, "WebsocketConnect should start one heartbeat under the subscription limit")
	assert.Equal(t, []websocket.PingHandler{{MessageType: gws.TextMessage, Message: []byte(`{"op":"ping"}`), Delay: 20 * time.Second}}, conn.handlers, "WebsocketConnect should send a text ping every 20 seconds, as Bybit recommends")
	failing := &pingConnection{FixtureConnection: &FixtureConnection{dialError: exp}}
	require.ErrorIs(t, e.WebsocketConnect(t.Context(), failing), exp, "WebsocketConnect must return the dial error")
	assert.Empty(t, failing.handlers, "WebsocketConnect should start no heartbeat on a connection it could not dial")
}

func TestWebsocketAuthenticatePrivateConnection(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	err := ex.WebsocketAuthenticatePrivateConnection(t.Context(), &FixtureConnection{})
	require.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled, "WebsocketAuthenticatePrivateConnection must error without authentication support")

	ex.API.AuthenticatedSupport = true
	ex.API.AuthenticatedWebsocketSupport = true
	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	conn := &FixtureConnection{sendMessageReturnResponseOverride: []byte(`{"success":false,"ret_msg":"Invalid apikey","op":"auth","conn_id":"cejreaspqfh3sjdnldmg-p","req_id":"1"}`)}
	err = ex.WebsocketAuthenticatePrivateConnection(ctx, conn)
	require.ErrorIs(t, err, errWebsocketAuthFailed, "WebsocketAuthenticatePrivateConnection must report a rejected authentication")

	err = ex.WebsocketAuthenticatePrivateConnection(ctx, &FixtureConnection{reply: func(any) ([]byte, error) { return nil, errors.New("connection lost") }})
	require.ErrorContains(t, err, "connection lost", "WebsocketAuthenticatePrivateConnection must return a failed send")
	err = ex.WebsocketAuthenticatePrivateConnection(ctx, &FixtureConnection{sendMessageReturnResponseOverride: []byte(`{"success":"maybe"}`)})
	require.Error(t, err, "WebsocketAuthenticatePrivateConnection must error for an undecodable reply")
	err = ex.WebsocketAuthenticatePrivateConnection(ctx, &FixtureConnection{sendMessageReturnResponseOverride: []byte(`null`)})
	require.ErrorIs(t, err, errWebsocketAuthFailed, "WebsocketAuthenticatePrivateConnection must not accept a null reply")
	assert.ErrorIs(t, err, common.ErrNoResponse, "WebsocketAuthenticatePrivateConnection should report a null reply")

	conn = &FixtureConnection{sendMessageReturnResponseOverride: []byte(`{"success":true,"ret_msg":"","op":"auth","conn_id":"cejreaspqfh3sjdnldmg-p","req_id":"1"}`)}
	require.NoError(t, ex.WebsocketAuthenticatePrivateConnection(ctx, conn), "WebsocketAuthenticatePrivateConnection must not error")
	require.Len(t, conn.sent, 1, "WebsocketAuthenticatePrivateConnection must send one request")
	req, ok := conn.sent[0].(*AuthenticationRequest)
	require.True(t, ok, "WebsocketAuthenticatePrivateConnection must send an AuthenticationRequest")
	assert.Equal(t, authOperation, req.Operation, "request operation should be auth")
	assert.NotEmpty(t, req.RequestID, "request should carry a request ID to match the reply")
}

func TestGetAuthenticationPayload(t *testing.T) {
	t.Parallel()
	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.API.AuthenticatedSupport = true
	ex.API.AuthenticatedWebsocketSupport = true
	start := time.Now()
	req, err := ex.GetAuthenticationPayload(ctx, "10001")
	require.NoError(t, err, "GetAuthenticationPayload must not error")
	require.Len(t, req.Arguments, 3, "arguments must hold the key, expiry and signature")
	assert.Equal(t, "10001", req.RequestID, "request ID should be kept")
	assert.Equal(t, authOperation, req.Operation, "operation should be auth")
	assert.Equal(t, "mock-api-key", req.Arguments[0], "first argument should be the API key")
	expires, ok := req.Arguments[1].(int64)
	require.True(t, ok, "expiry must be Unix milliseconds")
	assert.Greater(t, expires, start.UnixMilli(), "expiry should be in the future")
	sig, ok := req.Arguments[2].(string)
	require.True(t, ok, "signature must be a string")
	expSig := getSign("GET/realtime"+strconv.FormatInt(expires, 10), "mock-api-secret")
	assert.Equal(t, expSig, sig, "signature should sign GET/realtime and the expiry with the secret")
}

func TestWebsocketAuthenticationArguments(t *testing.T) {
	t.Parallel()
	ex := websocketTestInstance(t)
	_, err := ex.websocketAuthenticationArguments(t.Context())
	require.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled, "websocketAuthenticationArguments must error without authentication support")

	ex.API.AuthenticatedSupport = true
	ex.API.AuthenticatedWebsocketSupport = true
	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	start := time.Now()
	args, err := ex.websocketAuthenticationArguments(ctx)
	end := time.Now()
	require.NoError(t, err, "websocketAuthenticationArguments must not error")
	require.Len(t, args, 3, "websocketAuthenticationArguments must return the key, expiry and signature")
	expires, ok := args[1].(int64)
	require.True(t, ok, "websocketAuthenticationArguments must return the expiry in Unix milliseconds")
	// Bybit refuses an expiry that has passed; the arguments stay valid for six hours
	assert.GreaterOrEqual(t, expires, start.Add(6*time.Hour).UnixMilli(), "websocketAuthenticationArguments should expire six hours ahead")
	assert.LessOrEqual(t, expires, end.Add(6*time.Hour).UnixMilli(), "websocketAuthenticationArguments should expire six hours ahead")
	mac := hmac.New(sha256.New, []byte("mock-api-secret"))
	_, err = mac.Write([]byte("GET/realtime" + strconv.FormatInt(expires, 10)))
	require.NoError(t, err, "Write must not error")
	exp := []any{"mock-api-key", expires, hex.EncodeToString(mac.Sum(nil))}
	assert.Equal(t, exp, args, "websocketAuthenticationArguments should return the key, the expiry and the HMAC-SHA256 of GET/realtime and the expiry")

	t.Run("an account of the exchange's own", func(t *testing.T) {
		t.Parallel()
		ex.SetCredentials(&accounts.Credentials{Key: "key", Secret: "secret"})
		args, err := ex.websocketAuthenticationArguments(ctx)
		require.NoError(t, err, "websocketAuthenticationArguments must not error")
		require.Len(t, args, 3, "websocketAuthenticationArguments must return the key, expiry and signature")
		assert.Equal(t, getSign(fmt.Sprint("GET/realtime", args[1]), "mock-api-secret"), args[2], "websocketAuthenticationArguments should sign with the caller's secret")
	})
}

func TestSendSubscriptions(t *testing.T) {
	t.Parallel()
	sub := func(topic string) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter(topic, "USDT", "")}, QualifiedChannel: "tickers." + topic + "USDT"}
	}
	reject := func(named ...string) func(any) ([]byte, error) {
		return func(r any) ([]byte, error) {
			req, ok := r.(*SubscriptionRequest)
			if !ok {
				return nil, errUnexpectedRequest
			}
			for _, topic := range req.Arguments {
				if slices.Contains(named, topic) {
					return json.Marshal(&SubscriptionResponse{ReturnMessage: "error:handler not found,topic:" + topic, RequestID: req.RequestID, Operation: req.Operation})
				}
			}
			return json.Marshal(&SubscriptionResponse{Success: true, RequestID: req.RequestID, Operation: req.Operation})
		}
	}
	for _, tc := range []struct {
		name         string
		topics       []string
		reply        func(any) ([]byte, error)
		expSent      [][]string
		expStored    []string
		expRejected  []string
		expErrString string
	}{
		{
			name:      "all accepted",
			topics:    []string{"A", "B", "C"},
			reply:     reject(),
			expSent:   [][]string{{"tickers.AUSDT", "tickers.BUSDT", "tickers.CUSDT"}},
			expStored: []string{"tickers.AUSDT", "tickers.BUSDT", "tickers.CUSDT"},
		},
		{
			name:        "one bad topic in the first batch costs only itself",
			topics:      []string{"A", "BAD", "C", "D", "E", "F", "G", "H", "I", "J", "K", "L"},
			reply:       reject("tickers.BADUSDT"),
			expSent:     [][]string{{"tickers.AUSDT", "tickers.BADUSDT", "tickers.CUSDT", "tickers.DUSDT", "tickers.EUSDT", "tickers.FUSDT", "tickers.GUSDT", "tickers.HUSDT", "tickers.IUSDT", "tickers.JUSDT"}, {"tickers.AUSDT", "tickers.CUSDT", "tickers.DUSDT", "tickers.EUSDT", "tickers.FUSDT", "tickers.GUSDT", "tickers.HUSDT", "tickers.IUSDT", "tickers.JUSDT"}, {"tickers.KUSDT", "tickers.LUSDT"}},
			expStored:   []string{"tickers.AUSDT", "tickers.CUSDT", "tickers.DUSDT", "tickers.EUSDT", "tickers.FUSDT", "tickers.GUSDT", "tickers.HUSDT", "tickers.IUSDT", "tickers.JUSDT", "tickers.KUSDT", "tickers.LUSDT"},
			expRejected: []string{"tickers.BADUSDT"},
		},
		{
			name:        "each bad topic named in turn is dropped",
			topics:      []string{"A", "BAD", "WORSE"},
			reply:       reject("tickers.BADUSDT", "tickers.WORSEUSDT"),
			expSent:     [][]string{{"tickers.AUSDT", "tickers.BADUSDT", "tickers.WORSEUSDT"}, {"tickers.AUSDT", "tickers.WORSEUSDT"}, {"tickers.AUSDT"}},
			expStored:   []string{"tickers.AUSDT"},
			expRejected: []string{"tickers.BADUSDT", "tickers.WORSEUSDT"},
		},
		{
			name:   "a rejection naming no topic rejects its batch only",
			topics: []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K"},
			reply: func(r any) ([]byte, error) {
				req, ok := r.(*SubscriptionRequest)
				if !ok {
					return nil, errUnexpectedRequest
				}
				if len(req.Arguments) == subscriptionBatchSize {
					return json.Marshal(&SubscriptionResponse{ReturnMessage: "args size >10", RequestID: req.RequestID, Operation: req.Operation})
				}
				return json.Marshal(&SubscriptionResponse{Success: true, RequestID: req.RequestID, Operation: req.Operation})
			},
			expSent:      [][]string{{"tickers.AUSDT", "tickers.BUSDT", "tickers.CUSDT", "tickers.DUSDT", "tickers.EUSDT", "tickers.FUSDT", "tickers.GUSDT", "tickers.HUSDT", "tickers.IUSDT", "tickers.JUSDT"}, {"tickers.KUSDT"}},
			expStored:    []string{"tickers.KUSDT"},
			expRejected:  []string{"tickers.AUSDT", "tickers.JUSDT"},
			expErrString: "args size >10",
		},
		{
			name:         "a failed send skips its batch only",
			topics:       []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K"},
			reply:        func(r any) ([]byte, error) { return sendOrFail(r, "tickers.AUSDT") },
			expSent:      [][]string{{"tickers.AUSDT", "tickers.BUSDT", "tickers.CUSDT", "tickers.DUSDT", "tickers.EUSDT", "tickers.FUSDT", "tickers.GUSDT", "tickers.HUSDT", "tickers.IUSDT", "tickers.JUSDT"}, {"tickers.KUSDT"}},
			expStored:    []string{"tickers.KUSDT"},
			expRejected:  []string{"tickers.AUSDT"},
			expErrString: "connection lost",
		},
		{
			name:         "an undecodable reply skips its batch only",
			topics:       []string{"A"},
			reply:        func(any) ([]byte, error) { return []byte(`{"success":"maybe"}`), nil },
			expSent:      [][]string{{"tickers.AUSDT"}},
			expRejected:  []string{"tickers.AUSDT"},
			expErrString: "success",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			subs := make(subscription.List, len(tc.topics))
			for i, topic := range tc.topics {
				subs[i] = sub(topic)
			}
			conn := &FixtureConnection{reply: tc.reply}
			err := ex.sendSubscriptions(t.Context(), conn, subscribeOperation, subs)
			sent := make([][]string, len(conn.sent))
			for i, r := range conn.sent {
				req, ok := r.(*SubscriptionRequest)
				require.True(t, ok, "sendSubscriptions must send SubscriptionRequests")
				assert.Equal(t, subscribeOperation, req.Operation, "request operation should be subscribe")
				sent[i] = req.Arguments
			}
			assert.Equal(t, tc.expSent, sent, "sendSubscriptions should send every batch, resending a rejected one without the topics it names")
			assert.ElementsMatch(t, tc.expStored, ex.Websocket.GetSubscriptions().QualifiedChannels(), "sendSubscriptions should store only accepted subscriptions")
			if len(tc.expRejected) == 0 {
				require.NoError(t, err, "sendSubscriptions must not error")
				return
			}
			require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendSubscriptions must report rejected topics as subscription failures")
			for _, topic := range tc.expRejected {
				assert.ErrorContains(t, err, topic, "error should name each rejected topic")
			}
			if tc.expErrString != "" {
				assert.ErrorContains(t, err, tc.expErrString, "error should carry the cause")
			}
		})
	}

	ex := websocketTestInstance(t)
	subs := subscription.List{sub("A"), sub("B")}
	require.NoError(t, ex.sendSubscriptions(t.Context(), &FixtureConnection{reply: reject()}, subscribeOperation, subs), "sendSubscriptions must not error")
	conn := &FixtureConnection{reply: reject()}
	require.NoError(t, ex.sendSubscriptions(t.Context(), conn, unsubscribeOperation, subs), "sendSubscriptions must not error when unsubscribing")
	require.Len(t, conn.sent, 1, "unsubscribing must send one request")
	req, ok := conn.sent[0].(*SubscriptionRequest)
	require.True(t, ok, "sendSubscriptions must send a SubscriptionRequest")
	assert.Equal(t, unsubscribeOperation, req.Operation, "request operation should be unsubscribe")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "unsubscribed subscriptions should be removed")

	// Subscriptions sharing a topic are sent in one batch, so the topic is sent once wherever the batches fall
	shared := websocketTestInstance(t)
	topics := []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J"}
	subs = make(subscription.List, 0, len(topics)+1)
	for _, topic := range topics {
		subs = append(subs, sub(topic))
	}
	alias := sub("A")
	alias.Channel = chanPublicTicker
	subs = append(subs, alias)
	conn = &FixtureConnection{reply: reject()}
	require.NoError(t, shared.sendSubscriptions(t.Context(), conn, subscribeOperation, subs), "sendSubscriptions must not error for subscriptions sharing a topic")
	require.Len(t, conn.sent, 1, "sendSubscriptions must send a topic shared across batches once")
	req, ok = conn.sent[0].(*SubscriptionRequest)
	require.True(t, ok, "sendSubscriptions must send a SubscriptionRequest")
	assert.Len(t, req.Arguments, len(topics), "sendSubscriptions should send each topic once")
	assert.Len(t, shared.Websocket.GetSubscriptions(), len(subs), "sendSubscriptions should store every subscription sharing a topic")

	// A second orderbook depth of a symbol is neither sent nor stored, and the rest of the request goes ahead
	books := websocketTestInstance(t)
	book := func(levels int) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Levels: levels, QualifiedChannel: "orderbook." + strconv.Itoa(levels) + ".BTCUSDT"}
	}
	conn = &FixtureConnection{reply: reject()}
	err := books.sendSubscriptions(t.Context(), conn, subscribeOperation, subscription.List{book(50), book(1), sub("A")})
	require.ErrorIs(t, err, errOrderbookDepthConflict, "sendSubscriptions must refuse a second depth of a symbol asked for in one request")
	require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendSubscriptions must report a refusal as a subscription failure")
	assert.ErrorContains(t, err, "orderbook.1.BTCUSDT conflicts with depth 50", "error should name the refused topic and the depth asked for first")
	require.Len(t, conn.sent, 1, "sendSubscriptions must send the rest of the request")
	req, ok = conn.sent[0].(*SubscriptionRequest)
	require.True(t, ok, "sendSubscriptions must send a SubscriptionRequest")
	assert.Equal(t, []string{"orderbook.50.BTCUSDT", "tickers.AUSDT"}, req.Arguments, "sendSubscriptions should send every topic but the refused one")
	assert.ElementsMatch(t, []string{"orderbook.50.BTCUSDT", "tickers.AUSDT"}, books.Websocket.GetSubscriptions().QualifiedChannels(), "sendSubscriptions should store every subscription but the refused one")
	err = books.sendSubscriptions(t.Context(), conn, subscribeOperation, subscription.List{book(200)})
	require.ErrorIs(t, err, errOrderbookDepthConflict, "sendSubscriptions must refuse another depth of a symbol the connection holds")
	assert.ErrorContains(t, err, "orderbook.200.BTCUSDT conflicts with depth 50", "error should name the refused topic and the depth held")
	assert.Len(t, conn.sent, 1, "sendSubscriptions should send nothing for a request whose only subscription it refuses")
	assert.ElementsMatch(t, []string{"orderbook.50.BTCUSDT", "tickers.AUSDT"}, books.Websocket.GetSubscriptions().QualifiedChannels(), "sendSubscriptions should not store a refused subscription")
}

// sendOrFail fails a request that holds topic and accepts the rest
func sendOrFail(r any, topic string) ([]byte, error) {
	req, ok := r.(*SubscriptionRequest)
	if !ok {
		return nil, errUnexpectedRequest
	}
	if slices.Contains(req.Arguments, topic) {
		return nil, errors.New("connection lost")
	}
	return json.Marshal(&SubscriptionResponse{Success: true, RequestID: req.RequestID, Operation: req.Operation})
}

func TestSendSubscriptionBatch(t *testing.T) {
	t.Parallel()
	const (
		subscribed   = `{"success":true,"ret_msg":"subscribe","conn_id":"2324d924-aa4d-45b0-a858-7b8be29ab52b","req_id":"10001","op":"subscribe"}`
		unsubscribed = `{"success":true,"ret_msg":"","conn_id":"3cd84cb1-4d06-4a05-930a-2efe5fc70f0f","req_id":"10002","op":"unsubscribe"}`
		rejectsBad   = `{"success":false,"ret_msg":"Invalid symbol :[tickers.BADUSDT]","conn_id":"d9avrat34tmf5pih98i0-gsmne","req_id":"10001","op":"subscribe"}`
		rejectsAll   = `{"success":false,"ret_msg":"args size >10","conn_id":"d9avrat34tmf5pih98i0-gsmne","req_id":"10001","op":"subscribe"}`
	)
	for _, tc := range []struct {
		name      string
		operation string
		stored    bool // the batch is stored before it is sent
		bases     []string
		replies   []string // the reply to each request in turn; an empty one fails the send
		expSent   [][]string
		expStored []string
		expErrs   []error
		expNamed  []string // topics the error names
	}{
		{name: "subscribed", operation: subscribeOperation, bases: []string{"A", "B"}, replies: []string{subscribed}, expSent: [][]string{{"tickers.AUSDT", "tickers.BUSDT"}}, expStored: []string{"tickers.AUSDT", "tickers.BUSDT"}},
		{name: "rejected topic is resent without it", operation: subscribeOperation, bases: []string{"A", "BAD", "C"}, replies: []string{rejectsBad, subscribed}, expSent: [][]string{{"tickers.AUSDT", "tickers.BADUSDT", "tickers.CUSDT"}, {"tickers.AUSDT", "tickers.CUSDT"}}, expStored: []string{"tickers.AUSDT", "tickers.CUSDT"}, expErrs: []error{websocket.ErrSubscriptionFailure}, expNamed: []string{"tickers.BADUSDT"}},
		{name: "rejection naming no topic rejects the batch", operation: subscribeOperation, bases: []string{"A", "B"}, replies: []string{rejectsAll}, expSent: [][]string{{"tickers.AUSDT", "tickers.BUSDT"}}, expErrs: []error{websocket.ErrSubscriptionFailure}, expNamed: []string{"tickers.AUSDT", "tickers.BUSDT", "args size >10"}},
		{name: "failed send", operation: subscribeOperation, bases: []string{"A"}, replies: []string{""}, expSent: [][]string{{"tickers.AUSDT"}}, expErrs: []error{websocket.ErrSubscriptionFailure, errFixtureSend}, expNamed: []string{"tickers.AUSDT"}},
		{name: "failed resend keeps the rejection", operation: subscribeOperation, bases: []string{"A", "BAD"}, replies: []string{rejectsBad, ""}, expSent: [][]string{{"tickers.AUSDT", "tickers.BADUSDT"}, {"tickers.AUSDT"}}, expErrs: []error{websocket.ErrSubscriptionFailure, errFixtureSend}, expNamed: []string{"tickers.BADUSDT", "tickers.AUSDT"}},
		{name: "undecodable reply", operation: subscribeOperation, bases: []string{"A"}, replies: []string{`{"success":"maybe"}`}, expSent: [][]string{{"tickers.AUSDT"}}, expErrs: []error{websocket.ErrSubscriptionFailure}, expNamed: []string{"tickers.AUSDT"}},
		{name: "null reply", operation: subscribeOperation, bases: []string{"A", "B"}, replies: []string{`null`}, expSent: [][]string{{"tickers.AUSDT", "tickers.BUSDT"}}, expErrs: []error{websocket.ErrSubscriptionFailure, common.ErrNoResponse}, expNamed: []string{"tickers.AUSDT", "tickers.BUSDT"}},
		{name: "unsubscribed", operation: unsubscribeOperation, stored: true, bases: []string{"A", "B"}, replies: []string{unsubscribed}, expSent: [][]string{{"tickers.AUSDT", "tickers.BUSDT"}}},
		{name: "unsubscribed topic not stored", operation: unsubscribeOperation, bases: []string{"A"}, replies: []string{unsubscribed}, expSent: [][]string{{"tickers.AUSDT"}}, expErrs: []error{subscription.ErrNotFound}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			batch := make(subscription.List, len(tc.bases))
			for i, base := range tc.bases {
				batch[i] = &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter(base, "USDT", "")}, QualifiedChannel: "tickers." + base + "USDT"}
			}
			conn := &signatureConnection{FixtureConnection: &FixtureConnection{reply: replySequence(tc.replies...)}}
			if tc.stored {
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, batch...), "AddSuccessfulSubscriptions must not error")
			}
			err := ex.sendSubscriptionBatch(t.Context(), conn, tc.operation, batch)
			sent := make([][]string, len(conn.sent))
			for i, r := range conn.sent {
				req, ok := r.(*SubscriptionRequest)
				require.True(t, ok, "sendSubscriptionBatch must send SubscriptionRequests")
				assert.Equal(t, tc.operation, req.Operation, "sendSubscriptionBatch should send the operation")
				assert.Equal(t, req.RequestID, conn.signatures[i], "sendSubscriptionBatch should wait on the request ID, which the reply echoes")
				sent[i] = req.Arguments
			}
			assert.Equal(t, tc.expSent, sent, "sendSubscriptionBatch should send the batch, and resend it without the topics a rejection names")
			assert.ElementsMatch(t, tc.expStored, ex.Websocket.GetSubscriptions().QualifiedChannels(), "sendSubscriptionBatch should store only the subscriptions Bybit accepted")
			if len(tc.expErrs) == 0 {
				require.NoError(t, err, "sendSubscriptionBatch must not error")
				return
			}
			for _, expErr := range tc.expErrs {
				require.ErrorIs(t, err, expErr, "sendSubscriptionBatch must return the expected error")
			}
			for _, named := range tc.expNamed {
				assert.ErrorContains(t, err, named, "sendSubscriptionBatch should name each failed topic and Bybit's reason")
			}
		})
	}
}

// TestSpotSubscribeRejectedBatch reproduces issue #2431 through the websocket manager: a server rejecting the batch
// that holds one invalid symbol must not stop the later batches, and only the invalid topic may go unsubscribed
func TestSpotSubscribeRejectedBatch(t *testing.T) {
	t.Parallel()
	const badTopic = "orderbook.50.ZZZQUSDT"
	var mu sync.Mutex
	var received [][]string
	handler := func(_ testing.TB, msg []byte, c *gws.Conn) error {
		var req SubscriptionRequest
		if err := json.Unmarshal(msg, &req); err != nil {
			return err
		}
		if req.Operation != subscribeOperation {
			return nil
		}
		mu.Lock()
		received = append(received, req.Arguments)
		mu.Unlock()
		resp := &SubscriptionResponse{Success: true, ReturnMessage: "subscribe", ConnectionID: "d9avrat34tmf5pih98i0-gsmne", RequestID: req.RequestID, Operation: subscribeOperation}
		if slices.Contains(req.Arguments, badTopic) {
			resp.Success = false
			resp.ReturnMessage = "Invalid symbol :[" + badTopic + "]"
		}
		return c.WriteJSON(resp)
	}
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
		require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
	}
	bases := []string{"ZZZQ", "BTC", "ETH", "SOL", "XRP", "DOGE", "ADA", "LTC", "DOT", "LINK", "TRX", "AVAX"}
	pairs := make(currency.Pairs, 0, len(bases))
	for _, base := range bases {
		pairs = append(pairs, currency.NewPair(currency.NewCode(base), currency.USDT))
	}
	ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 50, Pairs: pairs}}
	s := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, handler))
	s.Start()
	require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(s.URL, "http")), "SetAllConnectionURLs must not error")

	err := ex.Websocket.Connect(context.WithoutCancel(t.Context()))
	t.Cleanup(func() { stopWebsocket(t, ex) })
	require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "Connect must report the rejected subscription")
	assert.ErrorContains(t, err, badTopic, "Connect should name the rejected topic")

	exp := make([]string, 0, len(pairs)-1)
	for _, p := range pairs[1:] {
		exp = append(exp, "orderbook.50."+p.Base.String()+"USDT")
	}
	assert.ElementsMatch(t, exp, ex.Websocket.GetSubscriptions().QualifiedChannels(), "every topic but the rejected one should be subscribed")
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, received, 3, "the server must receive the rejected batch, its resend and the next batch")
	assert.Contains(t, received[0], badTopic, "the first batch should hold the invalid topic")
	assert.NotContains(t, received[1], badTopic, "the resent batch should drop the invalid topic")
	assert.Len(t, received[1], subscriptionBatchSize-1, "the resent batch should keep every other topic")
	assert.Len(t, received[2], len(pairs)-subscriptionBatchSize, "the later batch should still be sent")
}

// TestSpotSharedTopic subscribes and unsubscribes two configured spot subscriptions sharing a topic through the
// websocket manager, against a stream that, as Bybit's does, carries each topic once and ends it on one unsubscribe
func TestSpotSharedTopic(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		topics   = make(map[string]bool)
		requests []string
	)
	handler := func(tb testing.TB, msg []byte, c *gws.Conn) error {
		tb.Helper()
		var req SubscriptionRequest
		if err := json.Unmarshal(msg, &req); err != nil {
			return err
		}
		if req.Operation != subscribeOperation && req.Operation != unsubscribeOperation {
			return nil
		}
		resp := &SubscriptionResponse{Success: true, ConnectionID: "d9avrat34tmf5pih98i0-gsmne", RequestID: req.RequestID, Operation: req.Operation}
		mu.Lock()
		for _, topic := range req.Arguments {
			requests = append(requests, req.Operation+" "+topic)
			switch {
			case req.Operation == unsubscribeOperation:
				delete(topics, topic)
			case topics[topic]:
				// The spot stream leaves a second subscribe to a topic unanswered; refusing it, as the linear stream
				// does, fails the test at once rather than at the reply timeout
				resp.Success = false
				resp.ReturnMessage = "error:already subscribed,topic:" + topic
			default:
				topics[topic] = true
			}
		}
		mu.Unlock()
		return c.WriteJSON(resp)
	}
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
		require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
	}
	pairs := currency.Pairs{currency.NewBTCUSDT()}
	// The generic ticker channel and Bybit's own name for it both expand to the tickers.BTCUSDT topic
	generic := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Pairs: pairs}
	named := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: chanPublicTicker, Pairs: pairs}
	ex.Features.Subscriptions = subscription.List{generic, named}
	s := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, handler))
	s.Start()
	require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(s.URL, "http")), "SetAllConnectionURLs must not error")
	t.Cleanup(func() { stopWebsocket(t, ex) })
	require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
	state := func() (stored, sent, held []string) {
		for _, s := range ex.Websocket.GetSubscriptions() {
			stored = append(stored, s.Channel+" "+s.QualifiedChannel)
		}
		mu.Lock()
		defer mu.Unlock()
		for topic := range topics {
			held = append(held, topic)
		}
		return stored, slices.Clone(requests), held
	}
	stored, sent, held := state()
	assert.ElementsMatch(t, []string{"ticker tickers.BTCUSDT", "tickers tickers.BTCUSDT"}, stored, "Connect should store both subscriptions")
	assert.Equal(t, []string{"subscribe tickers.BTCUSDT"}, sent, "Connect should subscribe the shared topic once")
	assert.Equal(t, []string{"tickers.BTCUSDT"}, held, "the stream should carry the topic")

	ex.Features.Subscriptions = subscription.List{generic}
	require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
	stored, sent, held = state()
	assert.Equal(t, []string{"ticker tickers.BTCUSDT"}, stored, "FlushChannels should remove the dropped subscription")
	assert.Equal(t, []string{"subscribe tickers.BTCUSDT"}, sent, "FlushChannels should not unsubscribe a topic another subscription holds")
	assert.Equal(t, []string{"tickers.BTCUSDT"}, held, "the stream should still carry the topic")

	ex.Features.Subscriptions = subscription.List{generic, named}
	require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error when a subscription shares a held topic")
	stored, sent, _ = state()
	assert.ElementsMatch(t, []string{"ticker tickers.BTCUSDT", "tickers tickers.BTCUSDT"}, stored, "FlushChannels should store a subscription to a held topic")
	assert.Equal(t, []string{"subscribe tickers.BTCUSDT"}, sent, "FlushChannels should not subscribe a topic the stream already carries")

	ex.Features.Subscriptions = subscription.List{named}
	require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
	ex.Features.Subscriptions = nil
	require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
	stored, sent, held = state()
	assert.Empty(t, stored, "FlushChannels should remove the last subscription")
	assert.Equal(t, []string{"subscribe tickers.BTCUSDT", "unsubscribe tickers.BTCUSDT"}, sent, "FlushChannels should unsubscribe the topic with its last subscription")
	assert.Empty(t, held, "the stream should no longer carry the topic")
}

// TestSpotOrderbookDepthFlush checks through the websocket manager that a flush changing the depth of a spot symbol's
// orderbook unsubscribes the old depth before it subscribes the new one, whose snapshot replaces the book, that a second
// configured depth is refused, and that a flush without the orderbook invalidates its book
func TestSpotOrderbookDepthFlush(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		topics   = make(map[string]bool)
		requests []string
	)
	handler := func(_ testing.TB, msg []byte, c *gws.Conn) error {
		var req SubscriptionRequest
		if err := json.Unmarshal(msg, &req); err != nil {
			return err
		}
		if req.Operation != subscribeOperation && req.Operation != unsubscribeOperation {
			return nil
		}
		mu.Lock()
		for _, topic := range req.Arguments {
			requests = append(requests, req.Operation+" "+topic)
			topics[topic] = req.Operation == subscribeOperation
		}
		mu.Unlock()
		if req.Operation == subscribeOperation {
			// Sent ahead of the reply, a snapshot is loaded by the time the subscribe returns. Its depth is its update ID
			for _, topic := range req.Arguments {
				depth, symbol, _ := orderbookDepthTopic(topic)
				if err := c.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"topic":%q,"type":"snapshot","ts":1793406613771,"data":{"s":%q,"b":[["1","1"]],"a":[["2","1"]],"u":%s,"seq":1},"cts":1793406613768}`, topic, symbol, depth)); err != nil {
					return err
				}
			}
		}
		return c.WriteJSON(&SubscriptionResponse{Success: true, ConnectionID: "d9avrat34tmf5pih98i0-gsmne", RequestID: req.RequestID, Operation: req.Operation})
	}
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
		require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
	}
	book := func(levels int) *subscription.Subscription {
		return &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: levels, Pairs: currency.Pairs{currency.NewBTCUSDT()}}
	}
	ex.Features.Subscriptions = subscription.List{book(50)}
	s := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, handler))
	s.Start()
	require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(s.URL, "http")), "SetAllConnectionURLs must not error")
	t.Cleanup(func() { stopWebsocket(t, ex) })
	require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
	state := func() (stored, sent, carried []string) {
		stored = ex.Websocket.GetSubscriptions().QualifiedChannels()
		mu.Lock()
		defer mu.Unlock()
		for topic, on := range topics {
			if on {
				carried = append(carried, topic)
			}
		}
		return stored, slices.Clone(requests), carried
	}

	ex.Features.Subscriptions = subscription.List{book(200)}
	require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error when the depth of a symbol changes")
	stored, sent, carried := state()
	assert.Equal(t, []string{"orderbook.200.BTCUSDT"}, stored, "FlushChannels should store the new depth only")
	assert.Equal(t, []string{"subscribe orderbook.50.BTCUSDT", "unsubscribe orderbook.50.BTCUSDT", "subscribe orderbook.200.BTCUSDT"}, sent, "FlushChannels should unsubscribe the old depth before it subscribes the new one")
	assert.Equal(t, []string{"orderbook.200.BTCUSDT"}, carried, "the stream should carry the new depth only")
	stream, err := orderbook.Get(ex.Name, currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "Get must return the book after its depth changes")
	assert.Equal(t, int64(200), stream.LastUpdateID, "the book should be the new depth's snapshot")

	ex.Features.Subscriptions = subscription.List{book(200), book(1)}
	err = ex.Websocket.FlushChannels(t.Context())
	require.ErrorIs(t, err, errOrderbookDepthConflict, "FlushChannels must report a second depth of a symbol")
	assert.ErrorContains(t, err, "orderbook.1.BTCUSDT conflicts with depth 200", "error should name the refused topic and the depth held")
	stored, sent, carried = state()
	assert.Equal(t, []string{"orderbook.200.BTCUSDT"}, stored, "FlushChannels should not store the refused depth")
	assert.Equal(t, []string{"subscribe orderbook.50.BTCUSDT", "unsubscribe orderbook.50.BTCUSDT", "subscribe orderbook.200.BTCUSDT"}, sent, "FlushChannels should not send the refused depth")
	assert.Equal(t, []string{"orderbook.200.BTCUSDT"}, carried, "the stream should carry the held depth only")
	_, err = orderbook.Get(ex.Name, currency.NewBTCUSDT(), asset.Spot)
	assert.NoError(t, err, "the held depth's book should stay valid")

	ex.Features.Subscriptions = nil
	require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error when the orderbook is dropped")
	_, err = orderbook.Get(ex.Name, currency.NewBTCUSDT(), asset.Spot)
	assert.ErrorIs(t, err, errBookUnsubscribed, "FlushChannels should invalidate the book of the orderbook it unsubscribes")
}

func TestTopicLength(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	spotPairs := currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}
	enableTestPairs(t, ex, asset.Spot, spotPairs)
	enableTestPairs(t, ex, asset.USDTMarginedFutures, spotPairs[:1])
	option := currency.NewPairWithDelimiter("BTC", "10OCT26-80000-C-USDT", currency.DashDelimiter)
	for _, tc := range []struct {
		name  string
		asset asset.Item
		s     *subscription.Subscription
		exp   int
	}{
		{name: "spot ticker", asset: asset.Spot, s: &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: "tickers.BTCUSDT"}, exp: 15},
		{name: "option orderbook", asset: asset.Options, s: &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: "orderbook.25.BTC-10OCT26-80000-C-USDT"}, exp: 37},
		{name: "spot ticker without a topic", asset: asset.Spot, s: &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: spotPairs[:1]}, exp: len("tickers.BTCUSDT")},
		{name: "spot tickers of two pairs without a topic", asset: asset.Spot, s: &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: spotPairs}, exp: len("tickers.BTCUSDT") + len("tickers.ETHUSDT")},
		{name: "a spot ticker naming its pair twice without a topic", asset: asset.Spot, s: &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{spotPairs[0], spotPairs[0]}}, exp: len("tickers.BTCUSDT")},
		{name: "tickers of every asset sharing a topic without one", asset: asset.Spot, s: &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.All, Pairs: spotPairs[:1]}, exp: len("tickers.BTCUSDT")},
		{name: "linear ticker without a topic", asset: asset.USDTMarginedFutures, s: &subscription.Subscription{Channel: subscription.TickerChannel, Pairs: currency.Pairs{currency.NewBTCUSDT()}}, exp: len("tickers.BTCUSDT")},
		{name: "inverse orderbook without a topic", asset: asset.CoinMarginedFutures, s: &subscription.Subscription{Channel: subscription.OrderbookChannel, Levels: 200, Pairs: currency.Pairs{currency.NewBTCUSD()}}, exp: len("orderbook.200.BTCUSD")},
		{name: "option trades without a topic", asset: asset.Options, s: &subscription.Subscription{Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{option}}, exp: len("publicTrade.BTC")},
		{name: "linear ticker without a topic or a pair", asset: asset.USDTMarginedFutures, s: &subscription.Subscription{Channel: subscription.TickerChannel}},
		{name: "spot candles without a topic at an interval Bybit lacks", asset: asset.Spot, s: &subscription.Subscription{Channel: subscription.CandlesChannel, Asset: asset.Spot, Pairs: spotPairs[:1], Interval: kline.TenSecond}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := tc.s.Clone()
			assert.Equal(t, tc.exp, ex.topicLength(tc.asset)(tc.s), "topicLength should return the length of the topics the subscription subscribes to")
			assert.Equal(t, before, tc.s, "topicLength should leave the subscription unchanged")
		})
	}
}

// TestPublicConnectionTopicLength checks through the websocket manager that the spot, futures and option public
// connections each take every topic generated for them while their topics come to at most 21,000 characters, and
// spread them over connections past that, each topic on one connection, when connecting and, for spot, when flushing,
// and that a spot request carries at most ten topics
func TestPublicConnectionTopicLength(t *testing.T) {
	t.Parallel()
	ex, stream := topicLengthTestInstance(t)
	spot := make(currency.Pairs, 230)
	for i := range spot {
		spot[i] = currency.NewPair(currency.NewCode("ARGS"+strconv.Itoa(i)), currency.USDT)
	}
	options := make(currency.Pairs, 60)
	for i := range options {
		options[i] = currency.NewPairWithDelimiter("BTC", "10OCT26-"+strconv.Itoa(80000+500*i)+"-C-USDT", currency.DashDelimiter)
	}
	enableTestPairs(t, ex, asset.Spot, spot[:150])
	enableTestPairs(t, ex, asset.Options, options)
	ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}}
	optionSubs, err := ex.GenerateOptionsDefaultSubscriptions(t.Context())
	require.NoError(t, err, "GenerateOptionsDefaultSubscriptions must not error")
	optionTopics := optionSubs.QualifiedChannels()
	// loads returns the number of topics each spot and option connection holds, the most topics a spot request carried,
	// and any topic held more than once
	loads := func() (spotLoads, optionLoads []int, requestSize int, repeated []string) {
		seen := make(map[string]bool)
		for _, topics := range stream.held() {
			if slices.ContainsFunc(topics, func(topic string) bool { return slices.Contains(optionTopics, topic) }) {
				optionLoads = append(optionLoads, len(topics))
			} else {
				spotLoads = append(spotLoads, len(topics))
			}
			for _, topic := range topics {
				if seen[topic] {
					repeated = append(repeated, topic)
				}
				seen[topic] = true
			}
		}
		slices.Sort(spotLoads)
		return spotLoads, optionLoads, stream.largestRequest(false), repeated
	}

	require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
	spotLoads, optionLoads, requestSize, repeated := loads()
	assert.Equal(t, []int{150}, spotLoads, "Connect should keep every spot topic on one connection")
	assert.Equal(t, []int{len(optionTopics)}, optionLoads, "Connect should keep every option topic on one connection")
	assert.LessOrEqual(t, requestSize, 10, "Connect should send at most the 10 topics a request that Bybit's spot stream accepts")
	assert.Equal(t, len(optionTopics), stream.largestRequest(true), "Connect should send the option topics in one request")
	assert.Empty(t, repeated, "Connect should subscribe each topic on one connection only")

	enableTestPairs(t, ex, asset.Spot, spot)
	require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
	spotLoads, optionLoads, requestSize, repeated = loads()
	assert.Equal(t, []int{len(spot)}, spotLoads, "FlushChannels should keep every spot topic on one connection")
	assert.Equal(t, []int{len(optionTopics)}, optionLoads, "FlushChannels should keep every option topic on one connection")
	assert.LessOrEqual(t, requestSize, 10, "FlushChannels should send at most the 10 topics a request that Bybit's spot stream accepts")
	assert.Empty(t, repeated, "FlushChannels should subscribe each topic on one connection only")
	assert.Len(t, ex.Websocket.GetSubscriptions(), len(spot)+len(optionTopics), "the websocket should store every spot and option subscription")

	// tickerPairs returns spot pairs whose ticker topics, tickers.{base}USDT, have the lengths given, each base naming
	// its place after prefix so that the pairs sort in the order given
	tickerPairs := func(prefix string, lengths ...int) currency.Pairs {
		pairs := make(currency.Pairs, len(lengths))
		for i, l := range lengths {
			base := fmt.Sprintf("%s%04d", prefix, i)
			pairs[i] = currency.NewPair(currency.NewCode(base+strings.Repeat("X", l-len("tickers.USDT")-len(base))), currency.USDT)
		}
		return pairs
	}
	// lengths returns n topic lengths of length followed by more
	lengths := func(n, length int, more ...int) []int {
		return append(slices.Repeat([]int{length}, n), more...)
	}

	for _, tc := range []struct {
		name string
		// connected are the lengths of the topics enabled when connecting, and flushed those enabled after them before
		// flushing, if any
		connected, flushed []int
		exp                []int
	}{
		{name: "connect topics coming to one below the limit and one that would take them over it", connected: lengths(999, 21, 20, 21), exp: []int{21, 20999}},
		{name: "connect topics coming to the limit and one more", connected: lengths(1000, 21, 21), exp: []int{21, 21000}},
		{name: "connect topics coming to one above the limit", connected: lengths(999, 21, 22), exp: []int{22, 20979}},
		{name: "flush topics bringing a connection to one below the limit and one that would take it over", connected: lengths(999, 21), flushed: []int{20, 21}, exp: []int{21, 20999}},
		{name: "flush topics bringing a connection to the limit and one more", connected: lengths(999, 21), flushed: []int{21, 21}, exp: []int{21, 21000}},
		{name: "flush a topic bringing a connection to one above the limit", connected: lengths(999, 21), flushed: []int{22}, exp: []int{22, 20979}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, stream := topicLengthTestInstance(t)
			pairs := tickerPairs("B", slices.Concat(tc.connected, tc.flushed)...)
			ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}}
			enableTestPairs(t, ex, asset.Spot, pairs[:len(tc.connected)])
			require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
			if len(tc.flushed) != 0 {
				enableTestPairs(t, ex, asset.Spot, pairs)
				require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
			}
			assertTopicLoads(t, stream.held(), tc.exp, len(pairs))
			assert.Len(t, ex.Websocket.GetSubscriptions(), len(pairs), "the websocket should store every subscription")
		})
	}

	t.Run("connect a topic shared with one on a full connection", func(t *testing.T) {
		t.Parallel()
		ex, stream := topicLengthTestInstance(t)
		pairs := tickerPairs("S", lengths(1001, 21)...)
		// Bybit's own name for the ticker channel and the generic one both expand to the ticker topic, here of the first
		// pair, whose subscription fills the first connection to the limit
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.Spot, Channel: chanPublicTicker, Pairs: pairs[:1]},
		}
		enableTestPairs(t, ex, asset.Spot, pairs)
		require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
		assertTopicLoads(t, stream.held(), []int{21, 21000}, len(pairs))
		assert.Len(t, ex.Websocket.GetSubscriptions(), len(pairs)+1, "the websocket should store both subscriptions to the shared topic")
	})

	t.Run("flush a topic shared with one on a later connection", func(t *testing.T) {
		t.Parallel()
		ex, stream := topicLengthTestInstance(t)
		pairs := tickerPairs("L", lengths(1001, 21)...)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}}
		enableTestPairs(t, ex, asset.Spot, pairs)
		require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
		require.Len(t, stream.held(), 2, "Connect must spread the topics over two connections")
		// Dropping the first pair leaves room on the first connection for the shared topic, which the second holds
		enableTestPairs(t, ex, asset.Spot, pairs[1:])
		ex.Features.Subscriptions = append(ex.Features.Subscriptions, &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: chanPublicTicker, Pairs: pairs[1000:]})
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
		assertTopicLoads(t, stream.held(), []int{21, 20979}, len(pairs)-1)
		assert.Len(t, ex.Websocket.GetSubscriptions(), len(pairs), "the websocket should store both subscriptions to the shared topic")
	})

	t.Run("subscribe linear tickers without a topic to a connection without room for them", func(t *testing.T) {
		t.Parallel()
		ex, stream := topicLengthTestInstance(t)
		pairs := make(currency.Pairs, 400)
		for i := range pairs {
			pairs[i] = currency.NewPair(currency.NewCode(fmt.Sprintf("T%07d", i)), currency.USDT)
		}
		enableTestPairs(t, ex, asset.USDTMarginedFutures, pairs[:350])
		require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
		connected := len(ex.Websocket.GetSubscriptions())
		conn, err := ex.Websocket.GetConnection(asset.USDTMarginedFutures)
		require.NoError(t, err, "GetConnection must not error")
		subs := make(subscription.List, 0, len(pairs)-350)
		for _, p := range pairs[350:] {
			subs = append(subs, &subscription.Subscription{Channel: subscription.TickerChannel, Pairs: currency.Pairs{p}})
		}
		err = ex.Websocket.SubscribeToChannels(t.Context(), conn, subs)
		require.ErrorContains(t, err, "subscriptions exceeds limit", "SubscribeToChannels must refuse topics past what the connection has room for")
		assertTopicLoads(t, stream.held(), nil, connected)
	})

	for _, tc := range []struct {
		asset asset.Item
		pairs func(i int) currency.Pair
	}{
		{asset: asset.USDTMarginedFutures, pairs: func(i int) currency.Pair {
			return currency.NewPair(currency.NewCode(fmt.Sprintf("T%07d", i)), currency.USDT)
		}},
		{asset: asset.USDCMarginedFutures, pairs: func(i int) currency.Pair {
			return currency.NewPairWithDelimiter(fmt.Sprintf("C%07d", i), "PERP", currency.DashDelimiter)
		}},
		{asset: asset.CoinMarginedFutures, pairs: func(i int) currency.Pair {
			return currency.NewPair(currency.NewCode(fmt.Sprintf("I%07d", i)), currency.USD)
		}},
		{asset: asset.Options, pairs: func(i int) currency.Pair {
			return currency.NewPairWithDelimiter("BTC", "10OCT26-"+strconv.Itoa(80000+100*i)+"-C-USDT", currency.DashDelimiter)
		}},
	} {
		t.Run("connect "+tc.asset.String()+" topics past the limit", func(t *testing.T) {
			t.Parallel()
			ex, stream := topicLengthTestInstance(t)
			pairs := make(currency.Pairs, 400)
			for i := range pairs {
				pairs[i] = tc.pairs(i)
			}
			enableTestPairs(t, ex, tc.asset, pairs)
			subs, err := ex.generatePublicDefaultSubscriptions(tc.asset)
			require.NoError(t, err, "generatePublicDefaultSubscriptions must not error")
			var characters int
			for _, s := range subs {
				characters += len(s.QualifiedChannel)
			}
			require.Greater(t, characters, 21000, "the topics must come to more than the limit")
			require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
			held := stream.held()
			assert.Greater(t, len(held), 1, "Connect should spread the topics over connections")
			assertTopicLoads(t, held, nil, len(subs))
			assert.Len(t, ex.Websocket.GetSubscriptions(), len(subs), "the websocket should store every subscription")
		})
	}
}

// topicStream records the topics each connection to a mock public stream holds and the most topics a request carries
type topicStream struct {
	mu      sync.Mutex
	topics  map[*gws.Conn][]string
	largest map[bool]int // By whether the request is for options
}

// held returns the topics of each connection that holds any
func (s *topicStream) held() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var held [][]string
	for _, topics := range s.topics {
		if len(topics) != 0 {
			held = append(held, slices.Clone(topics))
		}
	}
	return held
}

// largestRequest returns the most topics a request has carried, for options or for anything else
func (s *topicStream) largestRequest(options bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.largest[options]
}

// topicLengthTestInstance returns an exchange of its own with no asset enabled and every connection to a mock stream
// that accepts each subscription, and the stream's record of the topics each connection holds
func topicLengthTestInstance(t *testing.T) (*Exchange, *topicStream) {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	for _, a := range ex.GetAssetTypes(false) {
		require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
	}
	ex.Features.Subscriptions = nil
	stream := &topicStream{topics: make(map[*gws.Conn][]string), largest: make(map[bool]int)}
	s := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, msg []byte, c *gws.Conn) error {
		var req SubscriptionRequest
		if err := json.Unmarshal(msg, &req); err != nil {
			return err
		}
		if req.Operation != subscribeOperation && req.Operation != unsubscribeOperation {
			return nil
		}
		options := slices.ContainsFunc(req.Arguments, func(topic string) bool { return strings.HasSuffix(topic, "-C-USDT") || topic == "publicTrade.BTC" })
		stream.mu.Lock()
		stream.largest[options] = max(stream.largest[options], len(req.Arguments))
		for _, topic := range req.Arguments {
			if req.Operation == subscribeOperation {
				stream.topics[c] = append(stream.topics[c], topic)
			} else {
				stream.topics[c] = slices.DeleteFunc(stream.topics[c], func(h string) bool { return h == topic })
			}
		}
		stream.mu.Unlock()
		// The option stream answers with the topics it applied, and the others with the request ID
		if options {
			return c.WriteJSON(&CommandResponse{Success: true, ConnectionID: "dat42tru7geqm1secqg0-1k55h", Type: commandResponseType, Data: CommandResponseTopics{FailTopics: []string{}, SuccessTopics: req.Arguments}})
		}
		return c.WriteJSON(&SubscriptionResponse{Success: true, ConnectionID: "d9avrat34tmf5pih98i0-gsmne", RequestID: req.RequestID, Operation: req.Operation})
	}))
	s.Start()
	require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(s.URL, "http")), "SetAllConnectionURLs must not error")
	t.Cleanup(func() { stopWebsocket(t, ex) })
	return ex, stream
}

// enableTestPairs makes pairs the available and enabled pairs of asset a, and enables the asset
func enableTestPairs(t *testing.T, ex *Exchange, a asset.Item, pairs currency.Pairs) {
	t.Helper()
	require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, false), "StorePairs must not error for the available %s pairs", a)
	require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, true), "StorePairs must not error for the enabled %s pairs", a)
	require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, true), "SetAssetEnabled must not error for %s", a)
}

// assertTopicLoads checks that the connections, holding the topics in held, together hold count topics, each once, and
// that each holds at most 21,000 characters of topics, and if exp is set, as many as exp lists in ascending order
func assertTopicLoads(t *testing.T, held [][]string, exp []int, count int) {
	t.Helper()
	seen := make(map[string]bool)
	loads := make([]int, 0, len(held))
	var total int
	for _, topics := range held {
		var characters int
		for _, topic := range topics {
			assert.Falsef(t, seen[topic], "topic %s should be held on one connection only", topic)
			seen[topic] = true
			characters += len(topic)
		}
		assert.LessOrEqual(t, characters, 21000, "a connection should hold at most 21,000 characters of topics")
		loads = append(loads, characters)
		total += len(topics)
	}
	assert.Equal(t, count, total, "the connections should hold every topic")
	if exp != nil {
		slices.Sort(loads)
		assert.Equal(t, exp, loads, "the connections should hold topics of these lengths")
	}
}

func TestSplitRejectedSubscriptions(t *testing.T) {
	t.Parallel()
	a := &subscription.Subscription{QualifiedChannel: "orderbook.50.BTCUSDT"}
	b := &subscription.Subscription{QualifiedChannel: "orderbook.50.ZZZQUSDT"}
	c := &subscription.Subscription{QualifiedChannel: "orderbook.50.BTCUSD"}
	for _, tc := range []struct {
		message      string
		expRejected  subscription.List
		expRemaining subscription.List
	}{
		{message: "Invalid symbol :[orderbook.50.ZZZQUSDT]", expRejected: subscription.List{b}, expRemaining: subscription.List{a, c}},
		{message: "error:handler not found,topic:orderbook.50.ZZZQUSDT", expRejected: subscription.List{b}, expRemaining: subscription.List{a, c}},
		{message: "Invalid symbol :[orderbook.50.ZZZQUSDT, orderbook.50.BTCUSD]", expRejected: subscription.List{b, c}, expRemaining: subscription.List{a}},
		{message: "error:handler not found,topic:orderbook.50.BTCUSD", expRejected: subscription.List{c}, expRemaining: subscription.List{a, b}},
		{message: "args size >10", expRejected: subscription.List{a, b, c}},
	} {
		t.Run(tc.message, func(t *testing.T) {
			t.Parallel()
			rejected, remaining := splitRejectedSubscriptions(subscription.List{a, b, c}, tc.message)
			assert.Equalf(t, tc.expRejected, rejected, "splitRejectedSubscriptions should reject the named topics for %q", tc.message)
			assert.Equalf(t, tc.expRemaining, remaining, "splitRejectedSubscriptions should keep the other topics for %q", tc.message)
		})
	}
}

func TestSendCommandSubscriptions(t *testing.T) {
	t.Parallel()
	subs := subscription.List{
		{Channel: chanPublicTicker, Asset: asset.Options, QualifiedChannel: "tickers.BTC-24SEP27-170000-P-USDT"},
		{Channel: chanPublicTrade, Asset: asset.Options, QualifiedChannel: "publicTrade.BTC"},
		{Channel: chanPublicTrade, Asset: asset.Options, QualifiedChannel: "publicTrade.BTC"},
	}
	ex := websocketTestInstance(t)
	conn := &FixtureConnection{reply: func(any) ([]byte, error) {
		return []byte(`{"success":true,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":["publicTrade.BTC"],"successTopics":["tickers.BTC-24SEP27-170000-P-USDT"]},"type":"COMMAND_RESP"}`), nil
	}}
	err := ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, subs)
	require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendCommandSubscriptions must report failed topics")
	assert.ErrorContains(t, err, "publicTrade.BTC", "error should name the failed topic")
	require.Len(t, conn.sent, 1, "sendCommandSubscriptions must send one request")
	req, ok := conn.sent[0].(*SubscriptionRequest)
	require.True(t, ok, "sendCommandSubscriptions must send a SubscriptionRequest")
	assert.Equal(t, []string{"tickers.BTC-24SEP27-170000-P-USDT", "publicTrade.BTC"}, req.Arguments, "a topic shared by subscriptions should be sent once")
	assert.Equal(t, []string{"tickers.BTC-24SEP27-170000-P-USDT"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "only applied topics should be stored")

	ex = websocketTestInstance(t)
	conn = &FixtureConnection{reply: func(any) ([]byte, error) {
		return []byte(`{"success":false,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":[],"successTopics":[]},"type":"COMMAND_RESP"}`), nil
	}}
	err = ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, subs[:1])
	require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendCommandSubscriptions must treat an unsuccessful reply as a failure")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "nothing should be stored after an unsuccessful reply")

	err = ex.sendCommandSubscriptions(t.Context(), &FixtureConnection{reply: func(any) ([]byte, error) { return nil, errors.New("connection lost") }}, subscribeOperation, subs[:1])
	require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendCommandSubscriptions must report a failed send")
	err = ex.sendCommandSubscriptions(t.Context(), &FixtureConnection{reply: func(any) ([]byte, error) { return []byte(`{"success":"maybe"}`), nil }}, subscribeOperation, subs[:1])
	require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendCommandSubscriptions must report an undecodable reply")

	fresh := subscription.List{{Channel: chanPublicTicker, Asset: asset.Options, QualifiedChannel: "tickers.BTC-24SEP27-170000-P-USDT"}}
	conn = &FixtureConnection{reply: func(any) ([]byte, error) {
		return []byte(`{"success":true,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":[],"successTopics":["tickers.BTC-24SEP27-170000-P-USDT"]},"type":"COMMAND_RESP"}`), nil
	}}
	require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, fresh), "sendCommandSubscriptions must not error")
	require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, unsubscribeOperation, fresh), "sendCommandSubscriptions must not error when unsubscribing")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "unsubscribed topics should be removed")

	// Option books come in 25 and 100 levels, and an option takes one of them on a connection
	optionBook := func(levels int) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Options, Pairs: currency.Pairs{fixtureOptionPair}, Levels: levels, QualifiedChannel: "orderbook." + strconv.Itoa(levels) + ".BTC-24SEP27-170000-P-USDT"}
	}
	conn = &FixtureConnection{reply: func(any) ([]byte, error) {
		return []byte(`{"success":true,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":[],"successTopics":["orderbook.25.BTC-24SEP27-170000-P-USDT"]},"type":"COMMAND_RESP"}`), nil
	}}
	err = ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, subscription.List{optionBook(25), optionBook(100)})
	require.ErrorIs(t, err, errOrderbookDepthConflict, "sendCommandSubscriptions must refuse a second depth of an option")
	assert.ErrorContains(t, err, "orderbook.100.BTC-24SEP27-170000-P-USDT conflicts with depth 25", "error should name the refused topic and the depth asked for first")
	require.Len(t, conn.sent, 1, "sendCommandSubscriptions must send the rest of the request")
	req, ok = conn.sent[0].(*SubscriptionRequest)
	require.True(t, ok, "sendCommandSubscriptions must send a SubscriptionRequest")
	assert.Equal(t, []string{"orderbook.25.BTC-24SEP27-170000-P-USDT"}, req.Arguments, "sendCommandSubscriptions should not send the refused depth")
	assert.Equal(t, []string{"orderbook.25.BTC-24SEP27-170000-P-USDT"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "sendCommandSubscriptions should not store the refused depth")

	trades := func(contract string) *subscription.Subscription {
		return &subscription.Subscription{Channel: chanPublicTrade, Asset: asset.Options, Pairs: currency.Pairs{currency.NewPairWithDelimiter("BTC", contract, currency.DashDelimiter)}, QualifiedChannel: "publicTrade.BTC"}
	}

	t.Run("another exchange's unanswered request", func(t *testing.T) {
		t.Parallel()
		received := make(chan struct{}, 1)
		silent, silentConn := optionStreamConnection(t, func(_ testing.TB, msg []byte, _ *gws.Conn) error {
			var req SubscriptionRequest
			if err := json.Unmarshal(msg, &req); err != nil || req.Operation != subscribeOperation {
				return err
			}
			received <- struct{}{}
			return nil
		})
		ex, conn := optionStreamConnection(t, func(_ testing.TB, msg []byte, c *gws.Conn) error {
			var req SubscriptionRequest
			if err := json.Unmarshal(msg, &req); err != nil || req.Operation != subscribeOperation {
				return err
			}
			return c.WriteJSON(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: []string{}, SuccessTopics: req.Arguments}})
		})
		waiting, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		unanswered := make(chan error, 1)
		go func() {
			unanswered <- silent.sendCommandSubscriptions(waiting, silentConn, subscribeOperation, optionTickers("24SEP27-170000-P-USDT"))
		}()
		select {
		case <-received:
		case <-time.After(time.Minute):
			require.Fail(t, "the silent stream must receive its request")
		}

		result := make(chan error, 1)
		go func() {
			result <- ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, optionTickers("10OCT26-82750-C-USDT"))
		}()
		require.NoError(t, awaitError(t, result, "sendCommandSubscriptions must not wait for another exchange's reply"), "sendCommandSubscriptions must not error")
		assert.Equal(t, []string{"tickers.BTC-10OCT26-82750-C-USDT"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "sendCommandSubscriptions should store the applied subscription")
		assert.Empty(t, unanswered, "the unanswered request should still be waiting for its reply")

		cancel()
		err := awaitError(t, unanswered, "the unanswered request must end when its context does")
		assert.ErrorIs(t, err, context.Canceled, "the unanswered request should wait for its reply until its context ends")
	})

	t.Run("context ends while the exchange's other request waits", func(t *testing.T) {
		t.Parallel()
		// wait returns how long a request waits behind an unanswered one, until its context ends
		wait := func(t *testing.T, ex *Exchange, newContext func(context.Context) (context.Context, context.CancelFunc)) time.Duration {
			t.Helper()
			waiting, cancel := context.WithCancel(t.Context())
			defer cancel()
			conn := &silentConnection{FixtureConnection: &FixtureConnection{}, received: make(chan struct{}, 2)}
			first := make(chan error, 1)
			go func() {
				first <- ex.sendCommandSubscriptions(waiting, conn, subscribeOperation, optionTickers("24SEP27-170000-P-USDT"))
			}()
			select {
			case <-conn.received:
			case <-time.After(time.Minute):
				require.Fail(t, "the connection must receive the first request")
			}

			start := time.Now()
			ending, end := newContext(t.Context())
			defer end()
			second := make(chan error, 1)
			go func() {
				second <- ex.sendCommandSubscriptions(ending, conn, subscribeOperation, optionTickers("10OCT26-82750-C-USDT"))
			}()
			err := awaitError(t, second, "sendCommandSubscriptions must stop waiting for the other request's reply when its context ends")
			waited := time.Since(start)
			require.ErrorIs(t, err, ending.Err(), "sendCommandSubscriptions must return the context's error")
			assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendCommandSubscriptions should report a subscription failure")
			assert.ErrorContains(t, err, "tickers.BTC-10OCT26-82750-C-USDT", "error should name the topic not sent")

			cancel()
			err = awaitError(t, first, "the waiting request must end when its context does")
			assert.ErrorIs(t, err, context.Canceled, "the waiting request should end with its context")
			assert.Equal(t, []string{"subscribe tickers.BTC-24SEP27-170000-P-USDT"}, sentRequests(t, conn.FixtureConnection), "sendCommandSubscriptions should send the first request as asked, and nothing for the second")
			return waited
		}
		for _, tc := range []struct {
			name       string
			newContext func(context.Context) (context.Context, context.CancelFunc) // Ends after 100 ms
		}{
			{name: "timed out", newContext: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, 100*time.Millisecond)
			}},
			{name: "cancelled", newContext: func(ctx context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(ctx)
				time.AfterFunc(100*time.Millisecond, cancel)
				return ctx, cancel
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				// Real time first, beside another exchange's unanswered request: a request waiting for a mutex, or for a
				// channel made outside the bubble, would stop the bubble's clock, which moves only while every goroutine
				// waits and so measures the wait exactly
				wait(t, websocketTestInstance(t), func(ctx context.Context) (context.Context, context.CancelFunc) {
					wait(t, websocketTestInstance(t), tc.newContext)
					return tc.newContext(ctx)
				})
				synctest.Test(t, func(t *testing.T) {
					ex := websocketTestInstance(t)
					for range 2 { // The second wait needs the turn the first gave back
						assert.Equal(t, 100*time.Millisecond, wait(t, ex, tc.newContext), "sendCommandSubscriptions should stop waiting for the other request's reply as soon as its context ends")
					}
				})
			})
		}
	})

	t.Run("a request for a topic one in flight asks for waits until it is recorded", func(t *testing.T) {
		t.Parallel()
		received, release := make(chan struct{}), make(chan struct{})
		var mu sync.Mutex
		var sent []string // The operation and topics of each request the stream receives
		ex, conn := optionStreamConnection(t, func(_ testing.TB, msg []byte, c *gws.Conn) error {
			var req SubscriptionRequest
			if err := json.Unmarshal(msg, &req); err != nil || (req.Operation != subscribeOperation && req.Operation != unsubscribeOperation) {
				return err
			}
			mu.Lock()
			sent = append(sent, req.Operation+" "+strings.Join(req.Arguments, ","))
			first := len(sent) == 1
			mu.Unlock()
			if first {
				close(received)
				select {
				case <-release:
				case <-time.After(time.Minute):
					return errors.New("the first reply was not released")
				}
			}
			return c.WriteJSON(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: []string{}, SuccessTopics: req.Arguments}})
		})
		held, sharer := trades("24SEP27-170000-P-USDT"), trades("10OCT26-82750-C-USDT")
		first := make(chan error, 1)
		go func() {
			first <- ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, subscription.List{held})
		}()
		select {
		case <-received:
		case <-time.After(time.Minute):
			require.Fail(t, "the stream must receive the first request")
		}
		second, id := goRequest(t, func() error {
			return ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, subscription.List{sharer})
		})
		awaitBlocked(t, id)
		close(release)
		require.NoError(t, awaitError(t, first, "the first request must end once its reply is released"), "the first request must not error")
		require.NoError(t, awaitError(t, second, "the second request must end once the first is recorded"), "the second request must not error")
		assert.NotNil(t, ex.Websocket.GetSubscription(held), "sendCommandSubscriptions should store the first subscription")
		assert.NotNil(t, ex.Websocket.GetSubscription(sharer), "sendCommandSubscriptions should store the subscription sharing its topic")

		require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, unsubscribeOperation, subscription.List{held}), "sendCommandSubscriptions must not error")
		require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, unsubscribeOperation, subscription.List{sharer}), "sendCommandSubscriptions must not error")
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"subscribe publicTrade.BTC", "unsubscribe publicTrade.BTC"}, sent, "sendCommandSubscriptions should subscribe the topic with its first holder and unsubscribe it with its last")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "sendCommandSubscriptions should remove both subscriptions")
	})

	t.Run("an ended context sends and records nothing", func(t *testing.T) {
		t.Parallel()
		ex := websocketTestInstance(t)
		conn := &FixtureConnection{reply: func(req any) ([]byte, error) {
			r, ok := req.(*SubscriptionRequest)
			if !ok {
				return nil, errUnexpectedRequest
			}
			return json.Marshal(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: []string{}, SuccessTopics: r.Arguments}})
		}}
		held, sharer, joiner := trades("24SEP27-170000-P-USDT"), trades("10OCT26-82750-C-USDT"), trades("31DEC26-90000-C-USDT")
		require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, subscription.List{held, sharer}), "sendCommandSubscriptions must not error")
		ended, end := context.WithCancel(t.Context())
		end()
		// With the slot free, both cases of its select are ready and either may be taken, so each request is made often
		for range 20 {
			err := ex.sendCommandSubscriptions(ended, conn, unsubscribeOperation, subscription.List{held})
			require.ErrorIs(t, err, context.Canceled, "sendCommandSubscriptions must not take a holder off its shared topic once its context has ended")
			err = ex.sendCommandSubscriptions(ended, conn, subscribeOperation, subscription.List{joiner})
			require.ErrorIs(t, err, context.Canceled, "sendCommandSubscriptions must not share a held topic once its context has ended")
			err = ex.sendCommandSubscriptions(ended, conn, subscribeOperation, optionTickers("10OCT26-82750-C-USDT"))
			require.ErrorIs(t, err, context.Canceled, "sendCommandSubscriptions must not subscribe once its context has ended")
		}
		assert.Len(t, conn.sent, 1, "sendCommandSubscriptions should send nothing once its context has ended")
		assert.NotNil(t, ex.Websocket.GetSubscription(held), "sendCommandSubscriptions should keep the holder whose unsubscribe ended")
		assert.NotNil(t, ex.Websocket.GetSubscription(sharer), "sendCommandSubscriptions should keep the other holder")
		assert.Nil(t, ex.Websocket.GetSubscription(joiner), "sendCommandSubscriptions should not store a subscription whose request ended")
	})

	t.Run("a context ending as the turn frees sends and records nothing", func(t *testing.T) {
		t.Parallel()
		// A select finds which of its cases are ready, and picks one of them at random, once it has asked for each
		// channel, so a context ended and a turn freed as the request asks for the context's Done channel to wait for its
		// turn leave either case to be taken. A request may ask for the channel once before, to check the context first
		for _, tc := range []struct {
			name  string
			endAt int32
		}{
			{name: "ended at the first Done call", endAt: 1},
			{name: "ended at the second Done call", endAt: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := websocketTestInstance(t)
				var aheadTopic string               // The request ahead's, whose reply waits for release
				var received, release chan struct{} // Made afresh for each request ahead
				conn := &FixtureConnection{reply: func(req any) ([]byte, error) {
					r, ok := req.(*SubscriptionRequest)
					if !ok {
						return nil, errUnexpectedRequest
					}
					if slices.Equal(r.Arguments, []string{aheadTopic}) {
						close(received)
						select {
						case <-release:
						case <-time.After(time.Minute):
							return nil, errors.New("the request ahead was not released")
						}
					}
					return json.Marshal(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: []string{}, SuccessTopics: r.Arguments}})
				}}
				held, sharer, joiner, fresh := trades("24SEP27-170000-P-USDT"), trades("10OCT26-82750-C-USDT"), trades("31DEC26-90000-C-USDT"), optionTickers("10OCT26-82750-C-USDT")
				require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, subscription.List{held, sharer}), "sendCommandSubscriptions must not error")
				exp := []string{"subscribe publicTrade.BTC"}
				// behind makes a request behind one holding the turn, ending its context and freeing the turn at its
				// endAt-th Done call. A request waiting for its turn after fewer calls has its context ended, then the turn
				// freed, and one that has made none a second on has both done
				behind := func(operation string, subs subscription.List) error {
					t.Helper()
					ahead := optionTickers("27NOV26-" + strconv.Itoa(80000+500*len(exp)) + "-P-USDT")
					aheadTopic = ahead[0].QualifiedChannel
					exp = append(exp, subscribeOperation+" "+aheadTopic)
					received, release = make(chan struct{}), make(chan struct{})
					freed, aheadDone := release, make(chan struct{})
					var aheadErr error
					go func() {
						aheadErr = ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, ahead)
						close(aheadDone)
					}()
					select {
					case <-received:
					case <-time.After(time.Minute):
						require.Fail(t, "the request ahead must be sent")
					}
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					ending := &endingContext{Context: ctx, endAt: tc.endAt, end: sync.OnceFunc(func() {
						cancel()
						close(freed)
						select {
						case <-aheadDone:
						case <-time.After(time.Minute):
						}
					})}
					result, id := goRequest(t, func() error { return ex.sendCommandSubscriptions(ending, conn, operation, subs) })
					var err error
					for start := time.Now(); ; {
						select {
						case err = <-result:
						case <-time.After(time.Millisecond):
							calls := ending.calls.Load()
							if (calls > 0 && calls < tc.endAt && requestWaiting(id)) || (calls == 0 && time.Since(start) > time.Second) {
								ending.end()
							}
							require.Less(t, time.Since(start), time.Minute, "the request behind must end")
							continue
						}
						break
					}
					select {
					case <-aheadDone:
					case <-time.After(time.Minute):
						require.Fail(t, "the request ahead must end once released")
					}
					require.NoError(t, aheadErr, "the request ahead must not error")
					return err
				}
				for i := range 20 {
					err := behind(subscribeOperation, subscription.List{joiner})
					require.ErrorIsf(t, err, context.Canceled, "sendCommandSubscriptions must not share a held topic once its context has ended, iteration %d", i)
					err = behind(unsubscribeOperation, subscription.List{held})
					require.ErrorIsf(t, err, context.Canceled, "sendCommandSubscriptions must not take a holder off its shared topic once its context has ended, iteration %d", i)
					err = behind(subscribeOperation, fresh)
					require.ErrorIsf(t, err, context.Canceled, "sendCommandSubscriptions must not subscribe once its context has ended, iteration %d", i)
				}
				assert.Equal(t, exp, sentRequests(t, conn), "sendCommandSubscriptions should send nothing for a request whose context has ended")
				assert.Nil(t, ex.Websocket.GetSubscription(joiner), "sendCommandSubscriptions should not store a subscription whose request ended")
				assert.Nil(t, ex.Websocket.GetSubscription(fresh[0]), "sendCommandSubscriptions should not store a subscription whose request ended")
				assert.NotNil(t, ex.Websocket.GetSubscription(held), "sendCommandSubscriptions should keep the holder whose unsubscribe ended")
				assert.NotNil(t, ex.Websocket.GetSubscription(sharer), "sendCommandSubscriptions should keep the other holder")
			})
		}
	})

	t.Run("a request waiting its turn goes after every batch of the request ahead", func(t *testing.T) {
		t.Parallel()
		for _, ahead := range []string{subscribeOperation, unsubscribeOperation} {
			for _, waiter := range []string{subscribeOperation, unsubscribeOperation} {
				t.Run(waiter+" behind "+ahead, func(t *testing.T) {
					t.Parallel()
					ex := websocketTestInstance(t)
					aheadSubs, topics := optionTickerBatches(2)
					waiterSubs := optionTickers("24SEP27-170000-P-USDT")
					var second <-chan error
					var started bool
					var conn *FixtureConnection
					// The replies may be made on any goroutine, so they report a failure as the request's error rather than
					// stopping the test
					conn = &FixtureConnection{reply: func(req any) ([]byte, error) {
						r, ok := req.(*SubscriptionRequest)
						if !ok {
							return nil, errUnexpectedRequest
						}
						if r.Operation == ahead && slices.Equal(r.Arguments, topics[:optionSubscriptionBatchSize]) && !started {
							started = true
							var id string
							var err error
							if second, id, err = startRequest(func() error { return ex.sendCommandSubscriptions(t.Context(), conn, waiter, waiterSubs) }); err != nil {
								return nil, err
							}
							if err := waitBlocked(id); err != nil {
								return nil, err
							}
						}
						return json.Marshal(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: []string{}, SuccessTopics: r.Arguments}})
					}}
					var exp []string
					if waiter == unsubscribeOperation {
						require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, waiterSubs), "sendCommandSubscriptions must not error")
						exp = append(exp, subscribeOperation+" tickers.BTC-24SEP27-170000-P-USDT")
					}
					if ahead == unsubscribeOperation {
						require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, aheadSubs), "sendCommandSubscriptions must not error")
						exp = append(exp, subscribeOperation+" "+strings.Join(topics[:optionSubscriptionBatchSize], ","), subscribeOperation+" "+topics[optionSubscriptionBatchSize])
					}
					require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, ahead, aheadSubs), "sendCommandSubscriptions must not error")
					require.NoError(t, awaitError(t, second, "the second request must end once the first is recorded"), "the second request must not error")
					exp = append(exp, ahead+" "+strings.Join(topics[:optionSubscriptionBatchSize], ","), ahead+" "+topics[optionSubscriptionBatchSize], waiter+" tickers.BTC-24SEP27-170000-P-USDT")
					assert.Equal(t, exp, sentRequests(t, conn), "sendCommandSubscriptions should send every batch of a request before the request waiting its turn")
				})
			}
		}
	})

	t.Run("a request on another connection waits its turn", func(t *testing.T) {
		t.Parallel()
		for _, ahead := range []string{subscribeOperation, unsubscribeOperation} {
			for _, waiter := range []string{subscribeOperation, unsubscribeOperation} {
				t.Run(waiter+" behind "+ahead, func(t *testing.T) {
					t.Parallel()
					ex := websocketTestInstance(t)
					aheadSubs, topics := optionTickerBatches(2)
					waiterSubs := optionTickers("24SEP27-170000-P-USDT")
					var mu sync.Mutex
					var sent []string // The connection, operation and topics of each request, in the order the connections receive them
					reply := func(name string, r *SubscriptionRequest) ([]byte, error) {
						mu.Lock()
						sent = append(sent, name+" "+r.Operation+" "+strings.Join(r.Arguments, ","))
						mu.Unlock()
						return json.Marshal(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: []string{}, SuccessTopics: r.Arguments}})
					}
					other := &FixtureConnection{reply: func(req any) ([]byte, error) {
						r, ok := req.(*SubscriptionRequest)
						if !ok {
							return nil, errUnexpectedRequest
						}
						return reply("other", r)
					}}
					var second <-chan error
					var started bool
					// The replies may be made on any goroutine, so they report a failure as the request's error rather than
					// stopping the test
					conn := &FixtureConnection{reply: func(req any) ([]byte, error) {
						r, ok := req.(*SubscriptionRequest)
						if !ok {
							return nil, errUnexpectedRequest
						}
						if r.Operation == ahead && slices.Equal(r.Arguments, topics[:optionSubscriptionBatchSize]) && !started {
							started = true
							var id string
							var err error
							if second, id, err = startRequest(func() error { return ex.sendCommandSubscriptions(t.Context(), other, waiter, waiterSubs) }); err != nil {
								return nil, err
							}
							if err := waitBlocked(id); err != nil {
								return nil, err
							}
						}
						return reply("first", r)
					}}
					var exp []string
					if waiter == unsubscribeOperation {
						require.NoError(t, ex.sendCommandSubscriptions(t.Context(), other, subscribeOperation, waiterSubs), "sendCommandSubscriptions must not error")
						exp = append(exp, "other subscribe tickers.BTC-24SEP27-170000-P-USDT")
					}
					if ahead == unsubscribeOperation {
						require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, aheadSubs), "sendCommandSubscriptions must not error")
						exp = append(exp, "first subscribe "+strings.Join(topics[:optionSubscriptionBatchSize], ","), "first subscribe "+topics[optionSubscriptionBatchSize])
					}
					require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, ahead, aheadSubs), "sendCommandSubscriptions must not error")
					require.NoError(t, awaitError(t, second, "the request on the other connection must end once the first is recorded"), "the request on the other connection must not error")
					exp = append(exp, "first "+ahead+" "+strings.Join(topics[:optionSubscriptionBatchSize], ","), "first "+ahead+" "+topics[optionSubscriptionBatchSize], "other "+waiter+" tickers.BTC-24SEP27-170000-P-USDT")
					mu.Lock()
					defer mu.Unlock()
					assert.Equal(t, exp, sent, "sendCommandSubscriptions should take turns across the exchange's connections")
				})
			}
		}
	})

	t.Run("a refused batch does not stop the later batches", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			refused []bool // Whether Bybit refuses each batch the request sends
		}{
			{name: "first batch refused", refused: []bool{true, false}},
			{name: "both batches refused", refused: []bool{true, true}},
			{name: "second batch refused", refused: []bool{false, true}},
			{name: "first of three batches refused", refused: []bool{true, false, false}},
			{name: "first two of three batches refused", refused: []bool{true, true, false}},
			{name: "first and last of three batches refused", refused: []bool{true, false, true}},
			{name: "middle of three batches refused", refused: []bool{false, true, false}},
			{name: "last two of three batches refused", refused: []bool{false, true, true}},
			{name: "last of three batches refused", refused: []bool{false, false, true}},
			{name: "all three batches refused", refused: []bool{true, true, true}},
		} {
			for _, operation := range []string{subscribeOperation, unsubscribeOperation} {
				t.Run(tc.name+" on "+operation, func(t *testing.T) {
					t.Parallel()
					ex := websocketTestInstance(t)
					subs, topics := optionTickerBatches(len(tc.refused))
					batches := slices.Collect(slices.Chunk(topics, optionSubscriptionBatchSize))
					var sent int // The request's batches sent, whose replies are made one at a time
					conn := &FixtureConnection{reply: func(req any) ([]byte, error) {
						r, ok := req.(*SubscriptionRequest)
						if !ok {
							return nil, errUnexpectedRequest
						}
						applied := SubscriptionTopics{FailTopics: []string{}, SuccessTopics: r.Arguments}
						if r.Operation == operation {
							if sent < len(tc.refused) && tc.refused[sent] {
								applied = SubscriptionTopics{FailTopics: r.Arguments, SuccessTopics: []string{}}
							}
							sent++
						}
						return json.Marshal(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: applied})
					}}
					var exp, expStored []string
					if operation == unsubscribeOperation {
						require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, subs), "sendCommandSubscriptions must not error")
						for _, batch := range batches {
							exp = append(exp, subscribeOperation+" "+strings.Join(batch, ","))
						}
					}
					err := ex.sendCommandSubscriptions(t.Context(), conn, operation, subs)
					require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendCommandSubscriptions must report the refused batches")
					for i, batch := range batches {
						exp = append(exp, operation+" "+strings.Join(batch, ","))
						// A refused subscribe stores nothing and a refused unsubscribe keeps what it was to remove
						if tc.refused[i] == (operation == unsubscribeOperation) {
							expStored = append(expStored, batch...)
						}
						for _, topic := range batch {
							if tc.refused[i] {
								assert.ErrorContainsf(t, err, topic, "error should name refused batch %d's topic %s", i+1, topic)
							} else {
								assert.NotContainsf(t, err.Error(), topic, "error should not name applied batch %d's topic %s", i+1, topic)
							}
						}
					}
					assert.Equal(t, exp, sentRequests(t, conn), "sendCommandSubscriptions should send every batch after a refused one")
					assert.ElementsMatch(t, expStored, ex.Websocket.GetSubscriptions().QualifiedChannels(), "sendCommandSubscriptions should record what each batch's reply applied")
				})
			}
		}
	})

	t.Run("a context ending between batches sends no later batch", func(t *testing.T) {
		t.Parallel()
		for _, operation := range []string{subscribeOperation, unsubscribeOperation} {
			t.Run(operation, func(t *testing.T) {
				t.Parallel()
				ex := websocketTestInstance(t)
				ahead, topics := optionTickerBatches(2)
				ending, end := context.WithCancel(t.Context())
				t.Cleanup(end)
				conn := &FixtureConnection{reply: func(req any) ([]byte, error) {
					r, ok := req.(*SubscriptionRequest)
					if !ok {
						return nil, errUnexpectedRequest
					}
					if r.Operation == operation {
						end()
					}
					return json.Marshal(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: []string{}, SuccessTopics: r.Arguments}})
				}}
				exp := []string{subscribeOperation + " " + strings.Join(topics[:optionSubscriptionBatchSize], ",")}
				expStored := topics[:optionSubscriptionBatchSize]
				if operation == unsubscribeOperation {
					require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, ahead), "sendCommandSubscriptions must not error")
					exp = append(exp, subscribeOperation+" "+topics[optionSubscriptionBatchSize], unsubscribeOperation+" "+strings.Join(topics[:optionSubscriptionBatchSize], ","))
					expStored = topics[optionSubscriptionBatchSize:]
				}
				err := ex.sendCommandSubscriptions(ending, conn, operation, ahead)
				require.ErrorIs(t, err, context.Canceled, "sendCommandSubscriptions must return the context's error")
				assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendCommandSubscriptions should report a subscription failure")
				assert.ErrorContains(t, err, topics[optionSubscriptionBatchSize], "error should name the topic not sent")
				assert.Equal(t, exp, sentRequests(t, conn), "sendCommandSubscriptions should send no batch once its context has ended")
				assert.ElementsMatch(t, expStored, ex.Websocket.GetSubscriptions().QualifiedChannels(), "sendCommandSubscriptions should record only the batch sent")
			})
		}
	})

	t.Run("a request waiting its turn goes once the request ahead has kept its holders", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name            string
			operation       string                     // the refused request ahead's
			ahead           *subscription.Subscription // the request ahead's subscription, stored first when unsubscribing
			waiter          *subscription.Subscription // subscribed by the request waiting its turn
			otherConnection bool                       // whether the waiter's request is on a connection of its own
			expSent         []string                   // the requests sent on the request ahead's connection
			expWaiterSent   []string                   // the requests sent on the waiter's own connection
			expStored       []string
		}{
			{
				// The refused unsubscribe keeps the topic held, so the waiter shares it without a request
				name:      "refused unsubscribe with the waiter on the same connection",
				operation: unsubscribeOperation,
				ahead:     trades("24SEP27-170000-P-USDT"),
				waiter:    trades("10OCT26-82750-C-USDT"),
				expSent:   []string{"subscribe publicTrade.BTC", "unsubscribe publicTrade.BTC"},
				expStored: []string{"publicTrade.BTC", "publicTrade.BTC"},
			},
			{
				// The topic is held on the request ahead's connection alone, so the waiter subscribes it on its own
				name:            "refused unsubscribe with the waiter on another connection",
				operation:       unsubscribeOperation,
				ahead:           trades("24SEP27-170000-P-USDT"),
				waiter:          trades("10OCT26-82750-C-USDT"),
				otherConnection: true,
				expSent:         []string{"subscribe publicTrade.BTC", "unsubscribe publicTrade.BTC"},
				expWaiterSent:   []string{"subscribe publicTrade.BTC"},
				expStored:       []string{"publicTrade.BTC", "publicTrade.BTC"},
			},
			{
				// The refused depth no longer asks for the option's book, so the waiter may load it at another depth
				name:      "refused orderbook depth subscribe with the waiter on the same connection",
				operation: subscribeOperation,
				ahead:     optionBook(25),
				waiter:    optionBook(100),
				expSent:   []string{"subscribe orderbook.25.BTC-24SEP27-170000-P-USDT", "subscribe orderbook.100.BTC-24SEP27-170000-P-USDT"},
				expStored: []string{"orderbook.100.BTC-24SEP27-170000-P-USDT"},
			},
			{
				// Both connections are to the one stream, whose symbol has one book
				name:            "refused orderbook depth subscribe with the waiter on another connection",
				operation:       subscribeOperation,
				ahead:           optionBook(25),
				waiter:          optionBook(100),
				otherConnection: true,
				expSent:         []string{"subscribe orderbook.25.BTC-24SEP27-170000-P-USDT"},
				expWaiterSent:   []string{"subscribe orderbook.100.BTC-24SEP27-170000-P-USDT"},
				expStored:       []string{"orderbook.100.BTC-24SEP27-170000-P-USDT"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := websocketTestInstance(t)
				locked := make(chan struct{})
				reply := func(req any) ([]byte, error) {
					r, ok := req.(*SubscriptionRequest)
					if !ok {
						return nil, errUnexpectedRequest
					}
					if r.Operation == tc.operation && slices.Equal(r.Arguments, []string{tc.ahead.QualifiedChannel}) {
						// Holding topicMu stops the refused request keeping its holders until the test lets it
						ex.topicMu.Lock()
						close(locked)
						return json.Marshal(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: r.Arguments, SuccessTopics: []string{}}})
					}
					return json.Marshal(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: []string{}, SuccessTopics: r.Arguments}})
				}
				conn := &FixtureConnection{reply: reply}
				waiterConn := conn
				if tc.otherConnection {
					waiterConn = &FixtureConnection{reply: reply}
				}
				if tc.operation == unsubscribeOperation {
					require.NoError(t, ex.sendCommandSubscriptions(t.Context(), conn, subscribeOperation, subscription.List{tc.ahead}), "sendCommandSubscriptions must not error")
				}
				first, _ := goRequest(t, func() error {
					return ex.sendCommandSubscriptions(t.Context(), conn, tc.operation, subscription.List{tc.ahead})
				})
				select {
				case <-locked:
				case <-time.After(time.Minute):
					require.Fail(t, "the request ahead must be refused")
				}
				unlock := sync.OnceFunc(ex.topicMu.Unlock)
				t.Cleanup(unlock)
				require.Eventually(t, func() bool {
					return mutexWaiters(&ex.topicMu) != 0
				}, time.Minute, time.Millisecond, "the refused request must wait for topicMu to keep its holders")
				// A request given its turn before the request ahead has kept its holders waits for topicMu, which its
				// context ending does not stop, rather than for its turn
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				second, secondID := goRequest(t, func() error {
					return ex.sendCommandSubscriptions(ctx, waiterConn, subscribeOperation, subscription.List{tc.waiter})
				})
				awaitBlocked(t, secondID)
				cancel()
				err := awaitError(t, second, "the second request must stop waiting for its turn once its context ends")
				require.ErrorIs(t, err, context.Canceled, "the second request must return its context's error")
				unlock()
				err = awaitError(t, first, "the refused request must end once its holders are kept")
				require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendCommandSubscriptions must report the refused request")
				require.NoError(t, ex.sendCommandSubscriptions(t.Context(), waiterConn, subscribeOperation, subscription.List{tc.waiter}), "sendCommandSubscriptions must not error once the request ahead has kept its holders")
				assert.Equal(t, tc.expSent, sentRequests(t, conn), "sendCommandSubscriptions should send the requests in turn")
				if tc.otherConnection {
					assert.Equal(t, tc.expWaiterSent, sentRequests(t, waiterConn), "sendCommandSubscriptions should send the waiter's request on its connection")
				}
				assert.ElementsMatch(t, tc.expStored, ex.Websocket.GetSubscriptions().QualifiedChannels(), "sendCommandSubscriptions should store what the replies applied")
			})
		}
	})
}

// optionTickers returns the ticker subscription of a BTC option contract
func optionTickers(contract string) subscription.List {
	pair := currency.NewPairWithDelimiter("BTC", contract, currency.DashDelimiter)
	return subscription.List{{Channel: chanPublicTicker, Asset: asset.Options, Pairs: currency.Pairs{pair}, QualifiedChannel: "tickers.BTC-" + contract}}
}

// optionTickerBatches returns the ticker subscriptions of BTC option contracts that a request sends in the given number
// of batches, the last taking one contract, and their topics in order
func optionTickerBatches(batches int) (subs subscription.List, topics []string) {
	topics = make([]string, (batches-1)*optionSubscriptionBatchSize+1)
	subs = make(subscription.List, 0, len(topics))
	for i := range topics {
		contract := "25DEC26-" + strconv.Itoa(100000+500*i) + "-C-USDT"
		subs = append(subs, optionTickers(contract)...)
		topics[i] = "tickers.BTC-" + contract
	}
	return subs, topics
}

// sentRequests returns the operation and topics of each request sent on conn, in order. No topic carries a comma, so
// one that does would read as two once joined, and fails the test instead
func sentRequests(t *testing.T, conn *FixtureConnection) []string {
	t.Helper()
	sent := make([]string, 0, len(conn.sent))
	for _, req := range conn.sent {
		r, ok := req.(*SubscriptionRequest)
		require.True(t, ok, "the connection must send only SubscriptionRequests")
		for _, topic := range r.Arguments {
			require.NotContains(t, topic, ",", "each topic must be an argument of its own")
		}
		sent = append(sent, r.Operation+" "+strings.Join(r.Arguments, ","))
	}
	return sent
}

// awaitError returns the error a request sends on result, failing the test if it does not end in time
func awaitError(t *testing.T, result <-chan error, failure string) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(time.Minute):
		require.Fail(t, failure)
		return nil
	}
}

// blockedWaits are the wait reasons a stack dump gives a goroutine waiting for a mutex, on a channel, semaphore,
// condition or wait group, or sleeping
var blockedWaits = []string{"sync.Mutex.Lock", "sync.RWMutex.Lock", "sync.RWMutex.RLock", "select", "chan send", "chan receive", "semacquire", "sync.Cond.Wait", "sync.WaitGroup.Wait", "sleep"}

// goroutineID returns the ID of the goroutine calling it
func goroutineID() string {
	buf := make([]byte, 64)
	id, _, _ := strings.Cut(strings.TrimPrefix(string(buf[:runtime.Stack(buf, false)]), "goroutine "), " ")
	return id
}

// startRequest runs send on a goroutine of its own, and returns the channel its error is sent on and the goroutine's
// ID, or an error if the goroutine does not start in time. It takes no test, so a fixture connection's reply, which
// may be made on any goroutine, can return its error
func startRequest(send func() error) (result <-chan error, id string, err error) {
	errs, ids := make(chan error, 1), make(chan string, 1)
	go func() {
		ids <- goroutineID()
		errs <- send()
	}()
	select {
	case id = <-ids:
		return errs, id, nil
	case <-time.After(time.Minute):
		return nil, "", errors.New("the request's goroutine did not start")
	}
}

// goRequest is startRequest on the test's goroutine
func goRequest(t *testing.T, send func() error) (result <-chan error, id string) {
	t.Helper()
	result, id, err := startRequest(send)
	require.NoError(t, err, "the request's goroutine must start")
	return result, id
}

// traces is the buffer goroutineTraces dumps every goroutine's stack trace into, kept between calls
var traces struct {
	sync.Mutex
	buf []byte
}

// goroutineTraces returns every goroutine's stack trace. Each dump stops every goroutine, and the package's tests run
// thousands, whose traces take about 1KB each, so the buffer is sized from their count to need one dump rather than one
// for each doubling
func goroutineTraces() string {
	traces.Lock()
	defer traces.Unlock()
	if size := 2048 * runtime.NumGoroutine(); len(traces.buf) < size {
		traces.buf = make([]byte, size)
	}
	for {
		if n := runtime.Stack(traces.buf, true); n < len(traces.buf) {
			return string(traces.buf[:n])
		}
		traces.buf = make([]byte, 2*len(traces.buf))
	}
}

// mutexWaiters returns how many goroutines wait for mu, whose address a stack trace gives as the receiver of the
// mutex's slow path
func mutexWaiters(mu *sync.Mutex) int {
	return strings.Count(goroutineTraces(), fmt.Sprintf(".(*Mutex).lockSlow(%p)\n", mu))
}

// requestWaiting returns whether, of the goroutines with the IDs given and those one of them started directly or
// through another yet to exit, at least one is yet to exit and each yet to exit waits for one of blockedWaits
func requestWaiting(ids ...string) bool {
	blocked, starters := make(map[string]bool), make(map[string]string)
	for g := range strings.SplitSeq(goroutineTraces(), "\n\n") {
		header, trace, _ := strings.Cut(g, "\n")
		id, wait, ok := strings.Cut(strings.TrimPrefix(header, "goroutine "), " [")
		if !ok {
			continue
		}
		wait, _, _ = strings.Cut(wait, "]")
		wait, _, _ = strings.Cut(wait, ",")
		blocked[id] = slices.Contains(blockedWaits, wait)
		if _, starter, ok := strings.CutLast(trace, " in goroutine "); ok {
			starters[id], _, _ = strings.Cut(starter, "\n")
		}
	}
	family := make(map[string]bool, len(ids))
	for _, id := range ids {
		family[id] = true
	}
	for grown := true; grown; {
		grown = false
		for g, starter := range starters {
			if family[starter] && !family[g] {
				family[g], grown = true, true
			}
		}
	}
	var waiting bool
	for g := range family {
		if b, ok := blocked[g]; ok {
			if !b {
				return false
			}
			waiting = true
		}
	}
	return waiting
}

// waitBlocked waits until requestWaiting reports the goroutines with the IDs given waiting, and returns an error if they
// do not within a minute. It takes no test, so a fixture connection's reply, which may be made on any goroutine, can
// return its error
func waitBlocked(ids ...string) error {
	for deadline := time.Now().Add(time.Minute); !requestWaiting(ids...); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			return fmt.Errorf("goroutines %v and those they started did not wait", ids)
		}
	}
	return nil
}

// awaitBlocked is waitBlocked on the test's goroutine
func awaitBlocked(t *testing.T, ids ...string) {
	t.Helper()
	require.NoError(t, waitBlocked(ids...), "the goroutines must wait")
}

// endingContext calls end the endAt-th time a request asks for its Done channel
type endingContext struct {
	context.Context //nolint:containedctx // endingContext implements context.Context
	end             func()
	endAt           int32
	calls           atomic.Int32
}

func (c *endingContext) Done() <-chan struct{} {
	if c.calls.Add(1) == c.endAt {
		c.end()
	}
	return c.Context.Done()
}

func TestSendCommandSubscriptionBatch(t *testing.T) {
	t.Parallel()
	const (
		applied      = `{"success":true,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":[],"successTopics":["tickers.BTC-24SEP27-170000-P-USDT","publicTrade.BTC"]},"type":"COMMAND_RESP"}`
		tradesFailed = `{"success":true,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":["publicTrade.BTC"],"successTopics":["tickers.BTC-24SEP27-170000-P-USDT"]},"type":"COMMAND_RESP"}`
		unsuccessful = `{"success":false,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":[],"successTopics":[]},"type":"COMMAND_RESP"}`
	)
	for _, tc := range []struct {
		name      string
		operation string
		stored    bool // the batch is stored before it is sent
		reply     string
		expStored []string
		expErrs   []error
		expNamed  []string // topics the error names
	}{
		{name: "applied", operation: subscribeOperation, reply: applied, expStored: []string{"tickers.BTC-24SEP27-170000-P-USDT", "publicTrade.BTC", "publicTrade.BTC"}},
		{name: "failed topic", operation: subscribeOperation, reply: tradesFailed, expStored: []string{"tickers.BTC-24SEP27-170000-P-USDT"}, expErrs: []error{websocket.ErrSubscriptionFailure}, expNamed: []string{"publicTrade.BTC"}},
		{name: "unsuccessful reply rejects every topic", operation: subscribeOperation, reply: unsuccessful, expErrs: []error{websocket.ErrSubscriptionFailure}, expNamed: []string{"tickers.BTC-24SEP27-170000-P-USDT", "publicTrade.BTC"}},
		{name: "failed send", operation: subscribeOperation, expErrs: []error{websocket.ErrSubscriptionFailure, errFixtureSend}, expNamed: []string{"tickers.BTC-24SEP27-170000-P-USDT", "publicTrade.BTC"}},
		{name: "undecodable reply", operation: subscribeOperation, reply: `{"success":"maybe"}`, expErrs: []error{websocket.ErrSubscriptionFailure}, expNamed: []string{"tickers.BTC-24SEP27-170000-P-USDT", "publicTrade.BTC"}},
		{name: "null reply", operation: subscribeOperation, reply: `null`, expErrs: []error{websocket.ErrSubscriptionFailure, common.ErrNoResponse}, expNamed: []string{"tickers.BTC-24SEP27-170000-P-USDT", "publicTrade.BTC"}},
		{name: "unsubscribed", operation: unsubscribeOperation, stored: true, reply: applied},
		{name: "unsubscribed topics not stored", operation: unsubscribeOperation, reply: applied, expErrs: []error{subscription.ErrNotFound}},
		{
			name:      "unsubscribe with a failed topic",
			operation: unsubscribeOperation,
			stored:    true,
			reply:     tradesFailed,
			expStored: []string{"publicTrade.BTC", "publicTrade.BTC"},
			expErrs:   []error{websocket.ErrSubscriptionFailure},
			expNamed:  []string{"publicTrade.BTC"},
		},
		{
			name:      "unsubscribe refused by an unsuccessful reply",
			operation: unsubscribeOperation,
			stored:    true,
			reply:     unsuccessful,
			expStored: []string{"tickers.BTC-24SEP27-170000-P-USDT", "publicTrade.BTC", "publicTrade.BTC"},
			expErrs:   []error{websocket.ErrSubscriptionFailure},
			expNamed:  []string{"tickers.BTC-24SEP27-170000-P-USDT", "publicTrade.BTC"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			otherContract := currency.NewPairWithDelimiter("BTC", "10OCT26-82750-C-USDT", currency.DashDelimiter)
			batch := subscription.List{
				{Channel: chanPublicTicker, Asset: asset.Options, Pairs: currency.Pairs{fixtureOptionPair}, QualifiedChannel: "tickers.BTC-24SEP27-170000-P-USDT"},
				{Channel: chanPublicTrade, Asset: asset.Options, Pairs: currency.Pairs{fixtureOptionPair}, QualifiedChannel: "publicTrade.BTC"},
				{Channel: chanPublicTrade, Asset: asset.Options, Pairs: currency.Pairs{otherContract}, QualifiedChannel: "publicTrade.BTC"},
			}
			conn := &signatureConnection{FixtureConnection: &FixtureConnection{reply: replySequence(tc.reply)}}
			if tc.stored {
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, batch...), "AddSuccessfulSubscriptions must not error")
			}
			err := ex.sendCommandSubscriptionBatch(t.Context(), conn, tc.operation, batch)
			require.Len(t, conn.sent, 1, "sendCommandSubscriptionBatch must send one request")
			req, ok := conn.sent[0].(*SubscriptionRequest)
			require.True(t, ok, "sendCommandSubscriptionBatch must send a SubscriptionRequest")
			assert.Equal(t, tc.operation, req.Operation, "sendCommandSubscriptionBatch should send the operation")
			assert.Equal(t, []string{"tickers.BTC-24SEP27-170000-P-USDT", "publicTrade.BTC"}, req.Arguments, "sendCommandSubscriptionBatch should send a topic shared by subscriptions once")
			assert.Equal(t, []any{"COMMAND_RESP publicTrade.BTC,tickers.BTC-24SEP27-170000-P-USDT"}, conn.signatures, "sendCommandSubscriptionBatch should wait on the topics, since the reply echoes no request ID")
			assert.ElementsMatch(t, tc.expStored, ex.Websocket.GetSubscriptions().QualifiedChannels(), "sendCommandSubscriptionBatch should store only the applied subscriptions")
			if len(tc.expErrs) == 0 {
				require.NoError(t, err, "sendCommandSubscriptionBatch must not error")
				return
			}
			for _, expErr := range tc.expErrs {
				require.ErrorIs(t, err, expErr, "sendCommandSubscriptionBatch must return the expected error")
			}
			for _, named := range tc.expNamed {
				assert.ErrorContains(t, err, named, "sendCommandSubscriptionBatch should name each failed topic")
			}
		})
	}

	t.Run("a reply failing two of its topics", func(t *testing.T) {
		t.Parallel()
		for _, operation := range []string{subscribeOperation, unsubscribeOperation} {
			t.Run(operation, func(t *testing.T) {
				t.Parallel()
				ex := websocketTestInstance(t)
				batch := slices.Concat(optionTickers("24SEP27-170000-P-USDT"), optionTickers("10OCT26-82750-C-USDT"), optionTickers("31DEC26-90000-C-USDT"))
				conn := &FixtureConnection{reply: replySequence(`{"success":true,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":["tickers.BTC-10OCT26-82750-C-USDT","tickers.BTC-31DEC26-90000-C-USDT"],"successTopics":["tickers.BTC-24SEP27-170000-P-USDT"]},"type":"COMMAND_RESP"}`)}
				expStored := []string{"tickers.BTC-24SEP27-170000-P-USDT"}
				if operation == unsubscribeOperation {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, batch...), "AddSuccessfulSubscriptions must not error")
					expStored = []string{"tickers.BTC-10OCT26-82750-C-USDT", "tickers.BTC-31DEC26-90000-C-USDT"}
				}
				err := ex.sendCommandSubscriptionBatch(t.Context(), conn, operation, batch)
				require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendCommandSubscriptionBatch must report the failed topics")
				for _, topic := range []string{"tickers.BTC-10OCT26-82750-C-USDT", "tickers.BTC-31DEC26-90000-C-USDT"} {
					assert.ErrorContainsf(t, err, topic, "error should name failed topic %s", topic)
				}
				assert.NotContains(t, err.Error(), "tickers.BTC-24SEP27-170000-P-USDT", "error should not name the applied topic")
				assert.ElementsMatch(t, expStored, ex.Websocket.GetSubscriptions().QualifiedChannels(), "sendCommandSubscriptionBatch should record only what the reply applied")
			})
		}
	})

	t.Run("late reply to a request that gave up", func(t *testing.T) {
		t.Parallel()
		received := make(chan struct{}, 1)
		var unanswered []string // The topics of the request the stream leaves unanswered; only the stream reads it
		ex, conn := optionStreamConnection(t, func(_ testing.TB, msg []byte, c *gws.Conn) error {
			var req SubscriptionRequest
			if err := json.Unmarshal(msg, &req); err != nil || req.Operation != subscribeOperation {
				return err
			}
			if unanswered == nil {
				unanswered = req.Arguments
				received <- struct{}{}
				return nil
			}
			if err := c.WriteJSON(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: []string{}, SuccessTopics: unanswered}}); err != nil {
				return err
			}
			return c.WriteJSON(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: req.Arguments, SuccessTopics: []string{}}})
		})
		gaveUp, cancel := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() {
			result <- ex.sendCommandSubscriptionBatch(gaveUp, conn, subscribeOperation, optionTickers("24SEP27-170000-P-USDT"))
		}()
		select {
		case <-received:
		case <-time.After(time.Minute):
			require.Fail(t, "the stream must receive the first request")
		}
		cancel()
		require.ErrorIs(t, awaitError(t, result, "sendCommandSubscriptionBatch must end when its context does"), context.Canceled, "sendCommandSubscriptionBatch must end when its context does")

		// A request that timed out instead would name the topic too, so the error must be the rejection
		ctx, cancelNext := context.WithTimeout(t.Context(), time.Minute)
		defer cancelNext()
		err := ex.sendCommandSubscriptionBatch(ctx, conn, subscribeOperation, optionTickers("10OCT26-82750-C-USDT"))
		require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendCommandSubscriptionBatch must take its own reply, not the late reply to a request that gave up")
		assert.ErrorContains(t, err, "tickers.BTC-10OCT26-82750-C-USDT rejected", "error should be the stream's rejection of the topic")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "sendCommandSubscriptionBatch should store neither request's subscription")
	})

	// A reply naming no topics could be a late reply to a request that gave up, so the stream's own reply after it
	// decides each request
	for _, tc := range []struct {
		name    string
		first   string
		applied bool // the request's own reply applies its topic
	}{
		// Bybit's reply to an operation it does not know names no topics
		{name: "refusal naming no topics answers no request", first: `{"success":false,"conn_id":"dcd4b71nk6o1e14aruv0-54m3","ret_msg":"10001","type":"COMMAND_RESP"}`, applied: true},
		{name: "success naming no topics answers no request", first: `{"success":true,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":[],"successTopics":[]},"type":"COMMAND_RESP"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, conn := optionStreamConnection(t, func(_ testing.TB, msg []byte, c *gws.Conn) error {
				var req SubscriptionRequest
				if err := json.Unmarshal(msg, &req); err != nil || req.Operation != subscribeOperation {
					return err
				}
				if err := c.WriteMessage(gws.TextMessage, []byte(tc.first)); err != nil {
					return err
				}
				topics := SubscriptionTopics{FailTopics: req.Arguments, SuccessTopics: []string{}}
				if tc.applied {
					topics = SubscriptionTopics{FailTopics: []string{}, SuccessTopics: req.Arguments}
				}
				return c.WriteJSON(&SubscriptionResponse{Success: true, ConnectionID: "dat43eb07optjqfk6030-1k2ih", Type: commandResponseType, Data: topics})
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			err := ex.sendCommandSubscriptionBatch(ctx, conn, subscribeOperation, optionTickers("10OCT26-82750-C-USDT"))
			if tc.applied {
				require.NoError(t, err, "sendCommandSubscriptionBatch must take its own reply")
				assert.Equal(t, []string{"tickers.BTC-10OCT26-82750-C-USDT"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "sendCommandSubscriptionBatch should store the subscription its reply applied")
				return
			}
			require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendCommandSubscriptionBatch must take its own reply")
			assert.ErrorContains(t, err, "tickers.BTC-10OCT26-82750-C-USDT rejected", "error should be the stream's rejection of the topic")
			assert.Empty(t, ex.Websocket.GetSubscriptions(), "sendCommandSubscriptionBatch should store nothing its reply rejected")
		})
	}

	t.Run("an ended context sends nothing", func(t *testing.T) {
		t.Parallel()
		for _, operation := range []string{subscribeOperation, unsubscribeOperation} {
			t.Run(operation, func(t *testing.T) {
				t.Parallel()
				ex := websocketTestInstance(t)
				conn := &FixtureConnection{reply: replySequence(`{"success":true,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":[],"successTopics":["tickers.BTC-10OCT26-82750-C-USDT"]},"type":"COMMAND_RESP"}`)}
				batch := optionTickers("10OCT26-82750-C-USDT")
				var expStored []string
				if operation == unsubscribeOperation {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, batch...), "AddSuccessfulSubscriptions must not error")
					expStored = []string{"tickers.BTC-10OCT26-82750-C-USDT"}
				}
				ended, end := context.WithCancel(t.Context())
				end()
				err := ex.sendCommandSubscriptionBatch(ended, conn, operation, batch)
				require.ErrorIs(t, err, context.Canceled, "sendCommandSubscriptionBatch must return the context's error")
				assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "sendCommandSubscriptionBatch should report a subscription failure")
				assert.Empty(t, conn.sent, "sendCommandSubscriptionBatch should not send a request once its context has ended")
				assert.ElementsMatch(t, expStored, ex.Websocket.GetSubscriptions().QualifiedChannels(), "sendCommandSubscriptionBatch should record nothing once its context has ended")
			})
		}
	})
}

func TestRecordSubscriptions(t *testing.T) {
	t.Parallel()
	ex := websocketTestInstance(t)
	conn := &FixtureConnection{}
	subs := subscription.List{
		{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "tickers.BTCUSDT"},
		{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Levels: 50, QualifiedChannel: "orderbook.50.BTCUSDT"},
	}
	require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subs), "recordSubscriptions must not error")
	assert.ElementsMatch(t, []string{"tickers.BTCUSDT", "orderbook.50.BTCUSDT"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "recordSubscriptions should store the subscriptions")
	for _, s := range subs {
		assert.Equalf(t, subscription.SubscribedState, s.State(), "recordSubscriptions should mark %s subscribed", s.QualifiedChannel)
	}
	err := ex.recordSubscriptions(conn, subscribeOperation, subs[:1])
	require.ErrorIs(t, err, subscription.ErrDuplicate, "recordSubscriptions must not store a subscription twice")

	require.NoError(t, ex.recordSubscriptions(conn, unsubscribeOperation, subs), "recordSubscriptions must not error when unsubscribing")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "recordSubscriptions should remove unsubscribed subscriptions")
	for _, s := range subs {
		assert.Equalf(t, subscription.UnsubscribedState, s.State(), "recordSubscriptions should mark %s unsubscribed", s.QualifiedChannel)
	}
	err = ex.recordSubscriptions(conn, unsubscribeOperation, subs[:1])
	require.ErrorIs(t, err, subscription.ErrNotFound, "recordSubscriptions must report removing a subscription it does not hold")

	for _, a := range ex.GetAssetTypes(false) {
		t.Run(a.String()+" order book", func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			ex.Name = t.Name()
			subs, err := ex.generateSubscriptions(t.Context())
			if a != asset.Spot {
				subs, err = ex.generatePublicDefaultSubscriptions(a)
			}
			require.NoError(t, err, "generating the connection's subscriptions must not error")
			var symbol string
			i := slices.IndexFunc(subs, func(s *subscription.Subscription) (ok bool) {
				_, symbol, ok = orderbookDepthTopic(s.QualifiedChannel)
				return ok
			})
			require.NotEqual(t, -1, i, "the connection must subscribe to an order book")
			subs = subs[i : i+1]
			p := subs[0].Pairs[0]
			conn := &FixtureConnection{}
			require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subs), "recordSubscriptions must not error")
			snapshot := fmt.Appendf(nil, `{"topic":%q,"type":"snapshot","ts":1793406613771,"data":{"s":%q,"b":[["1","1"]],"a":[["2","1"]],"u":1,"seq":1},"cts":1793406613768}`, subs[0].QualifiedChannel, symbol)
			require.NoError(t, ex.wsHandleData(t.Context(), conn, a, snapshot), "wsHandleData must not error for a snapshot")
			_, err = orderbook.Get(ex.Name, p, a)
			require.NoError(t, err, "Get must return the book the topic's snapshot loaded")
			require.NoError(t, ex.recordSubscriptions(conn, unsubscribeOperation, subs), "recordSubscriptions must not error when unsubscribing")
			_, err = orderbook.Get(ex.Name, p, a)
			assert.ErrorIs(t, err, errBookUnsubscribed, "recordSubscriptions should invalidate the book of a topic unsubscribed")
		})
	}

	t.Run("during another call", func(t *testing.T) {
		t.Parallel()
		ex := websocketTestInstance(t)
		requireTopicLock(t, ex, func() error {
			return ex.recordSubscriptions(&FixtureConnection{}, subscribeOperation, subscription.List{spotTicker("BTC")})
		})
	})
}

// requireTopicLock requires call to wait while another holds topicMu, and to succeed once it is free
func requireTopicLock(t *testing.T, ex *Exchange, call func() error) {
	t.Helper()
	ex.topicMu.Lock()
	result, _ := goRequest(t, call)
	assert.Eventually(t, func() bool { return mutexWaiters(&ex.topicMu) != 0 || len(result) != 0 }, time.Minute, time.Millisecond, "the call should start")
	assert.Empty(t, result, "the call should wait for topicMu")
	ex.topicMu.Unlock()
	require.NoError(t, awaitError(t, result, "the call must end once topicMu is free"), "the call must not error")
}

func spotTicker(base string) *subscription.Subscription {
	return &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter(base, "USDT", "")}, QualifiedChannel: "tickers." + base + "USDT"}
}

func TestRecordSubscriptionsLocked(t *testing.T) {
	t.Parallel()
	ex := websocketTestInstance(t)
	conn, other := &FixtureConnection{}, &FixtureConnection{}
	ex.topicMu.Lock()
	t.Cleanup(ex.topicMu.Unlock)
	require.Nil(t, ex.topicHolders, "a new exchange must hold no records")

	btc, eth := spotTicker("BTC"), spotTicker("ETH")
	require.NoError(t, ex.recordSubscriptionsLocked(conn, subscribeOperation, subscription.List{btc, eth}), "recordSubscriptionsLocked must not error")
	assert.Equal(t, map[*subscription.Subscription]topicHolder{btc: {conn: conn}, eth: {conn: conn}}, ex.topicHolders, "recordSubscriptionsLocked should record the connection each subscription holds its topic on")
	assert.ElementsMatch(t, subscription.List{btc, eth}, ex.Websocket.GetSubscriptions(), "recordSubscriptionsLocked should store the subscriptions")
	assert.Equal(t, subscription.SubscribedState, btc.State(), "recordSubscriptionsLocked should mark a subscription subscribed")
	ex.topicHolders[eth] = topicHolder{conn: conn, leaving: []uint64{1}}
	assert.ErrorIs(t, ex.recordSubscriptionsLocked(other, subscribeOperation, subscription.List{eth}), subscription.ErrDuplicate, "recordSubscriptionsLocked should report a subscription the manager already stores")
	assert.Equal(t, map[*subscription.Subscription]topicHolder{btc: {conn: conn}, eth: {conn: other}}, ex.topicHolders, "recordSubscriptionsLocked should record the connection a subscription was recorded on last, without the marks of its earlier record, and keep the other records")
	assert.Same(t, other, ex.topicHolders[eth].conn, "recordSubscriptionsLocked should record the connection a subscription was recorded on last")
	assert.ErrorIs(t, ex.recordSubscriptionsLocked(conn, unsubscribeOperation, subscription.List{spotTicker("XRP")}), subscription.ErrNotFound, "recordSubscriptionsLocked should report unsubscribing a subscription the manager does not store")
	assert.Contains(t, ex.topicHolders, btc, "recordSubscriptionsLocked should keep the record of a holder the subscriptions unsubscribed do not name")

	// An equal copy names the holder on its own connection, and the records of an equal holder on another connection and
	// of a holder sharing its topic under another asset stay
	elsewhere := spotTicker("BTC")
	ex.topicHolders[elsewhere] = topicHolder{conn: other}
	margin := spotTicker("BTC")
	margin.Asset = asset.Margin
	require.NoError(t, ex.recordSubscriptionsLocked(conn, subscribeOperation, subscription.List{margin}), "recordSubscriptionsLocked must not error")
	copied := btc.Clone()
	require.NoError(t, ex.recordSubscriptionsLocked(conn, unsubscribeOperation, subscription.List{copied}), "recordSubscriptionsLocked must not error when unsubscribing")
	assert.NotContains(t, ex.topicHolders, btc, "recordSubscriptionsLocked should drop the record of the holder an equal copy names")
	assert.Contains(t, ex.topicHolders, elsewhere, "recordSubscriptionsLocked should keep the record of an equal holder on another connection")
	assert.Contains(t, ex.topicHolders, margin, "recordSubscriptionsLocked should keep the record of a holder sharing the topic that the copy does not name")
	assert.Nil(t, ex.Websocket.GetSubscription(btc), "recordSubscriptionsLocked should remove the subscription the copy names")
	assert.Same(t, margin, ex.Websocket.GetSubscription(margin), "recordSubscriptionsLocked should keep a subscription the copy does not name")
	assert.Equal(t, subscription.UnsubscribedState, copied.State(), "recordSubscriptionsLocked should mark the subscription unsubscribed")
	assert.ErrorIs(t, ex.recordSubscriptionsLocked(conn, unsubscribeOperation, subscription.List{copied}), subscription.ErrNotFound, "recordSubscriptionsLocked should report a subscription the manager does not store")
	require.NoError(t, ex.recordSubscriptionsLocked(conn, unsubscribeOperation, subscription.List{margin}), "recordSubscriptionsLocked must not error when unsubscribing")
	delete(ex.topicHolders, elsewhere)
	require.NoError(t, ex.recordSubscriptionsLocked(other, unsubscribeOperation, subscription.List{eth}), "recordSubscriptionsLocked must not error when unsubscribing")
	assert.Empty(t, ex.topicHolders, "recordSubscriptionsLocked should drop the record of a holder unsubscribed on its own connection")

	t.Run("connection the manager tracks", func(t *testing.T) {
		t.Parallel()
		ex, conn := optionStreamConnection(t, func(testing.TB, []byte, *gws.Conn) error { return nil })
		btc, eth := spotTicker("BTC"), spotTicker("ETH")
		ex.topicMu.Lock()
		defer ex.topicMu.Unlock()
		require.NoError(t, ex.recordSubscriptionsLocked(conn, subscribeOperation, subscription.List{btc, eth}), "recordSubscriptionsLocked must not error")
		require.NoError(t, ex.recordSubscriptionsLocked(conn, unsubscribeOperation, subscription.List{btc.Clone(), eth.Clone()}), "recordSubscriptionsLocked must remove the subscriptions from the connection storing them")
		assert.Empty(t, ex.topicHolders, "recordSubscriptionsLocked should drop the record of each holder unsubscribed")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "recordSubscriptionsLocked should remove each subscription unsubscribed")
	})

	t.Run("key naming two holders", func(t *testing.T) {
		t.Parallel()
		ex := websocketTestInstance(t)
		conn := &FixtureConnection{}
		usdt, usdc := spotTicker("SOL"), spotTicker("SOL")
		usdc.Pairs = currency.Pairs{currency.NewPairWithDelimiter("SOL", "USDC", "")}
		ex.topicMu.Lock()
		defer ex.topicMu.Unlock()
		require.NoError(t, ex.recordSubscriptionsLocked(conn, subscribeOperation, subscription.List{usdt, usdc}), "recordSubscriptionsLocked must not error")
		named := spotTicker("SOL")
		named.Key = subscription.IgnoringPairsKey{Subscription: named}
		require.NoError(t, ex.recordSubscriptionsLocked(conn, unsubscribeOperation, subscription.List{named}), "recordSubscriptionsLocked must not error when unsubscribing")
		assert.Contains(t, ex.topicHolders, usdt, "recordSubscriptionsLocked should keep the records of every holder a key names")
		assert.Contains(t, ex.topicHolders, usdc, "recordSubscriptionsLocked should keep the records of every holder a key names")
		kept := slices.DeleteFunc(subscription.List{usdt, usdc}, func(s *subscription.Subscription) bool { return ex.Websocket.GetSubscription(s) != s })
		require.Len(t, kept, 1, "the manager must remove one of the holders the key names")
		assert.Equal(t, subscription.List{kept[0]}, ex.holdersLocked(conn), "holdersLocked should return the holder the manager kept")
		assert.Equal(t, map[*subscription.Subscription]topicHolder{kept[0]: {conn: conn}}, ex.topicHolders, "holdersLocked should drop the record of the holder the manager removed")
	})
}

func TestInvalidateUnsubscribedBooksLocked(t *testing.T) {
	t.Parallel()
	bitcoin, ether := currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)
	delisted := currency.NewPair(currency.NewCode("ZZOLD"), currency.USDT) // No longer an available pair
	// These have the symbols of BTC/USDT and ZZOLD/USDT
	split, delistedSplit := currency.NewPair(currency.NewCode("BT"), currency.NewCode("CUSDT")), currency.NewPair(currency.NewCode("ZZ"), currency.NewCode("OLDUSDT"))
	book := func(topic string, pairs ...currency.Pair) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: pairs, QualifiedChannel: topic}
	}
	type holding struct {
		stream string // The stream of the holder's connection, or empty for the connection unsubscribed on
		topic  string
		gone   bool // Whether the manager no longer stores the holder
	}
	for _, tc := range []struct {
		name  string
		subs  subscription.List
		held  *holding
		asked *bookDepth
		exp   currency.Pairs // The pairs whose books are invalidated
	}{
		{name: "one book of two, after a ticker topic, one whose pair is not known and one whose pair has no book", subs: subscription.List{book("tickers.ETHUSDT", ether), book("orderbook.50.ZZOLDUSDT"), book("orderbook.50.ZZNEWUSDT", currency.NewPair(currency.NewCode("ZZNEW"), currency.USDT)), book("orderbook.50.BTCUSDT", bitcoin)}, exp: currency.Pairs{bitcoin}},
		{name: "both books, one with a second subscription", subs: subscription.List{book("orderbook.50.BTCUSDT", bitcoin), book("orderbook.1.ETHUSDT", ether), book("orderbook.50.BTCUSDT", bitcoin)}, exp: currency.Pairs{bitcoin, ether}},
		{name: "a book another subscription on the connection holds, beside one none does", subs: subscription.List{book("orderbook.50.BTCUSDT"), book("orderbook.50.ETHUSDT", ether)}, held: &holding{topic: "orderbook.50.BTCUSDT"}, exp: currency.Pairs{ether}},
		{name: "a book of another symbol than the one still held", subs: subscription.List{book("orderbook.50.ETHUSDT", ether)}, held: &holding{topic: "orderbook.50.BTCUSDT"}, exp: currency.Pairs{ether}},
		{name: "one pair's book on a subscription that lists two", subs: subscription.List{book("orderbook.50.BTCUSDT", ether, bitcoin)}, exp: currency.Pairs{bitcoin}},
		{name: "books of pairs no longer available, on a subscription that lists another too", subs: subscription.List{book("orderbook.50.ZZOLDUSDT", bitcoin, delisted, delistedSplit)}, exp: currency.Pairs{delisted, delistedSplit}},
		{name: "books of the available pair and of a pair listed that splits its symbol elsewhere", subs: subscription.List{book("orderbook.50.BTCUSDT", split, ether)}, exp: currency.Pairs{bitcoin, split}},
		{name: "a book held on another connection to the stream", subs: subscription.List{book("orderbook.50.BTCUSDT", bitcoin)}, held: &holding{stream: spotPublic, topic: "orderbook.50.BTCUSDT"}},
		{name: "a book of the symbol held on another stream", subs: subscription.List{book("orderbook.50.BTCUSDT", bitcoin)}, held: &holding{stream: linearPublic, topic: "orderbook.50.BTCUSDT"}, exp: currency.Pairs{bitcoin}},
		{name: "a holder the websocket manager no longer stores", subs: subscription.List{book("orderbook.50.BTCUSDT", bitcoin)}, held: &holding{topic: "orderbook.50.BTCUSDT", gone: true}, exp: currency.Pairs{bitcoin}},
		{name: "another topic of the symbol still held", subs: subscription.List{book("orderbook.50.BTCUSDT", bitcoin)}, held: &holding{topic: "orderbook.rpi.BTCUSDT"}, exp: currency.Pairs{bitcoin}},
		{name: "a book a request in flight asks for, beside one it does not", subs: subscription.List{book("orderbook.50.BTCUSDT", bitcoin), book("orderbook.50.ETHUSDT", ether)}, asked: &bookDepth{stream: spotPublic, symbol: "BTCUSDT", depth: "50"}, exp: currency.Pairs{ether}},
		{name: "a book of the symbol a request in flight asks another stream for", subs: subscription.List{book("orderbook.50.BTCUSDT", bitcoin)}, asked: &bookDepth{stream: linearPublic, symbol: "BTCUSDT", depth: "50"}, exp: currency.Pairs{bitcoin}},
		{name: "topics that load no book", subs: subscription.List{book("orderbook.rpi.BTCUSDT", bitcoin), book("orderbook.full.BTCUSDT", bitcoin), book("tickers.ETHUSDT", ether)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			ex.Name = t.Name()
			conn := &FixtureConnection{url: spotPublic}
			books := currency.Pairs{bitcoin, ether, delisted, split, delistedSplit}
			for _, p := range books {
				require.NoErrorf(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{Exchange: ex.Name, Pair: p, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, Asks: orderbook.Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now()}), "LoadSnapshot must not error for %s", p)
			}
			ex.topicMu.Lock()
			defer ex.topicMu.Unlock()
			if tc.held != nil {
				holder := book(tc.held.topic, bitcoin)
				on := conn
				if tc.held.stream != "" {
					on = &FixtureConnection{url: tc.held.stream}
				}
				require.NoError(t, ex.recordSubscriptionsLocked(on, subscribeOperation, subscription.List{holder}), "recordSubscriptionsLocked must not error")
				if tc.held.gone {
					require.NoError(t, ex.Websocket.RemoveSubscriptions(on, holder), "RemoveSubscriptions must not error")
				}
			}
			if tc.asked != nil {
				ex.bookDepths = map[bookDepth]int{*tc.asked: 1}
			}

			ex.invalidateUnsubscribedBooksLocked(conn, tc.subs)
			for _, p := range books {
				_, err := orderbook.Get(ex.Name, p, asset.Spot)
				if tc.exp.Contains(p, true) {
					assert.ErrorIsf(t, err, errBookUnsubscribed, "invalidateUnsubscribedBooksLocked should invalidate the %s book, which nothing feeds", p)
				} else {
					assert.NoErrorf(t, err, "invalidateUnsubscribedBooksLocked should leave the %s book as it is", p)
				}
			}
		})
	}

	configured := websocketTestInstance(t)
	for _, tc := range unlistedSymbols {
		other, err := configured.matchSymbol(tc.available, tc.asset)
		require.NoErrorf(t, err, "matchSymbol must not error for %s", tc.available)
		otherSplit := currency.NewPair(currency.NewCode(tc.unlisted[:1]), currency.NewCode(tc.unlisted[1:]))
		for _, sub := range []struct {
			name      string
			available currency.Pair // The asset's only available pair, which is not enabled, unless empty
			pairs     currency.Pairs
			exp       currency.Pair // The pair whose book is invalidated
		}{
			{name: "lists no pair", available: tc.pair, exp: tc.pair},
			{name: "lists another symbol's pair", available: tc.pair, pairs: currency.Pairs{other}, exp: tc.pair},
			{name: "lists its own pair, no longer available, after another symbol's", pairs: currency.Pairs{other, tc.pair}, exp: tc.pair},
			{name: "lists no pair, the available one splitting the symbol elsewhere", available: otherSplit, exp: otherSplit},
		} {
			if sub.exp.Equal(otherSplit) && hasPotentialDelimiter(tc.asset) {
				continue // A dash shows where the symbol splits
			}
			t.Run(tc.asset.String()+" symbol "+tc.unlisted+", whose subscription "+sub.name, func(t *testing.T) {
				t.Parallel()
				ex := websocketTestInstance(t)
				ex.Name = t.Name()
				if !sub.available.IsEmpty() {
					require.NoError(t, ex.CurrencyPairs.StorePairs(tc.asset, currency.Pairs{sub.available}, false), "StorePairs must not error")
				}
				for _, p := range []currency.Pair{other, sub.exp} {
					require.NoErrorf(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{Exchange: ex.Name, Pair: p, Asset: tc.asset, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, LastUpdated: time.Now()}), "LoadSnapshot must not error for %s", p)
				}
				ex.topicMu.Lock()
				defer ex.topicMu.Unlock()
				topic := fmt.Sprintf("orderbook.%d.%s", orderbookLevels(new(subscription.Subscription), tc.asset), tc.unlisted)
				ex.invalidateUnsubscribedBooksLocked(&FixtureConnection{}, subscription.List{{Channel: subscription.OrderbookChannel, Asset: tc.asset, Pairs: sub.pairs, QualifiedChannel: topic}})
				_, err := orderbook.Get(ex.Name, sub.exp, tc.asset)
				assert.ErrorIs(t, err, errBookUnsubscribed, "invalidateUnsubscribedBooksLocked should invalidate the symbol's book")
				_, err = orderbook.Get(ex.Name, other, tc.asset)
				assert.NoError(t, err, "invalidateUnsubscribedBooksLocked should leave another symbol's book as it is")
			})
		}
	}

	t.Run("a subscription's list of pairs, part of a longer one", func(t *testing.T) {
		t.Parallel()
		ex := websocketTestInstance(t)
		ex.Name = t.Name()
		ex.topicMu.Lock()
		defer ex.topicMu.Unlock()
		pairs := currency.Pairs{split, ether}
		ex.invalidateUnsubscribedBooksLocked(&FixtureConnection{url: spotPublic}, subscription.List{book("orderbook.50.BTCUSDT", pairs[:1]...)})
		assert.Equal(t, currency.Pairs{split, ether}, pairs, "invalidateUnsubscribedBooksLocked should leave the pairs after the subscription's as they are")
	})

	t.Run("a book a REST snapshot replaced, and a pair without one", func(t *testing.T) {
		t.Parallel()
		ex := websocketTestInstance(t)
		ex.Name = t.Name()
		require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{Exchange: ex.Name, Pair: bitcoin, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, LastUpdated: time.Now()}), "LoadSnapshot must not error")
		require.NoError(t, (&orderbook.Book{Exchange: ex.Name, Pair: bitcoin, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: 2}}}).Process(), "Process must not error")
		ex.topicMu.Lock()
		defer ex.topicMu.Unlock()
		ex.invalidateUnsubscribedBooksLocked(&FixtureConnection{url: spotPublic}, subscription.List{book("orderbook.50.BTCUSDT", bitcoin), book("orderbook.50.ETHUSDT", ether)})
		_, err := orderbook.Get(ex.Name, bitcoin, asset.Spot)
		assert.NoError(t, err, "invalidateUnsubscribedBooksLocked should leave a REST snapshot as it is")
		_, err = orderbook.Get(ex.Name, ether, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookNotFound, "invalidateUnsubscribedBooksLocked should make no book for a pair without one")
	})
}

func TestHandleNoTopicWebsocketResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		frame    string
		match    string
		err      error
		relayed  bool
		consumed bool
	}{
		{name: "spot subscribe reply", frame: `{"success":true,"ret_msg":"subscribe","conn_id":"2324d924-aa4d-45b0-a858-7b8be29ab52b","req_id":"10001","op":"subscribe"}`, match: "10001", consumed: true},
		{name: "unsubscribe reply", frame: `{"success":true,"ret_msg":"","conn_id":"3cd84cb1-4d06-4a05-930a-2efe5fc70f0f","req_id":"10002","op":"unsubscribe"}`, match: "10002", consumed: true},
		{name: "auth reply", frame: `{"success":true,"ret_msg":"","op":"auth","conn_id":"cejreaspqfh3sjdnldmg-p","req_id":"10003"}`, match: "10003", consumed: true},
		{name: "unmatched reply", frame: `{"success":true,"ret_msg":"","op":"auth","conn_id":"cejreaspqfh3sjdnldmg-p","req_id":"noMatch"}`, err: websocket.ErrSignatureNotMatched},
		{name: "reply without request ID", frame: `{"success":true,"ret_msg":"","op":"subscribe","conn_id":"cejreassvfrsfvb9v1a0-2m"}`},
		{name: "option subscribe reply", frame: `{"success":true,"conn_id":"aa01fbfffe80af37-00000001-000b37b9-7147f432704fd28c-00e1c172","data":{"failTopics":[],"successTopics":["orderbook.100.BTC-6JAN23-18000-C"]},"type":"COMMAND_RESP"}`, match: "COMMAND_RESP orderbook.100.BTC-6JAN23-18000-C", consumed: true},
		{name: "option reply listing topics in another order", frame: `{"success":true,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":["publicTrade.BTC"],"successTopics":["tickers.BTC-24SEP27-170000-P-USDT"]},"type":"COMMAND_RESP"}`, match: "COMMAND_RESP publicTrade.BTC,tickers.BTC-24SEP27-170000-P-USDT", consumed: true},
		{name: "option reply to a request for other topics", frame: `{"success":true,"conn_id":"aa01fbfffe80af37-00000001-000b37b9-7147f432704fd28c-00e1c172","data":{"failTopics":[],"successTopics":["orderbook.100.BTC-6JAN23-18000-C"]},"type":"COMMAND_RESP"}`, match: "COMMAND_RESP tickers.BTC-24SEP27-170000-P-USDT"},
		{name: "unsolicited option reply", frame: `{"success":true,"conn_id":"aa01fbfffe80af37-00000001-000b37b9-7147f432704fd28c-00e1c172","data":{"failTopics":[],"successTopics":["orderbook.100.BTC-6JAN23-18000-C"]},"type":"COMMAND_RESP"}`},
		{name: "unsolicited option failure", frame: `{"success":true,"conn_id":"aa01fbfffe80af37-00000001-000b37b9-7147f432704fd28c-00e1c172","data":{"failTopics":["orderbook.100.BTC-6JAN23-18000-C"],"successTopics":[]},"type":"COMMAND_RESP"}`, err: websocket.ErrSubscriptionFailure},
		{name: "option failure naming no topics", frame: `{"success":false,"conn_id":"dcd4b71nk6o1e14aruv0-54m3","ret_msg":"10001","type":"COMMAND_RESP"}`, match: "COMMAND_RESP tickers.BTC-24SEP27-170000-P-USDT", err: websocket.ErrSubscriptionFailure},
		{name: "option success naming no topics", frame: `{"success":true,"conn_id":"dat43eb07optjqfk6030-1k2ih","data":{"failTopics":[],"successTopics":[]},"type":"COMMAND_RESP"}`, match: "COMMAND_RESP tickers.BTC-24SEP27-170000-P-USDT"},
		{name: "spot pong", frame: `{"success":true,"ret_msg":"pong","conn_id":"0970e817-426e-429a-a679-ff7f55e0b16a","op":"ping"}`},
		{name: "option pong", frame: `{"args":["1672916271846"],"op":"pong"}`},
		{name: "private pong", frame: `{"req_id":"test","op":"pong","args":["1675418560633"],"conn_id":"cfcb4ocsvfriu23r3er0-1b"}`},
		{name: "unknown", frame: `{"op":"welcome"}`, relayed: true},
		{name: "null", frame: `null`, relayed: true},
		{name: "undecodable", frame: `{"op":1}`, err: errors.New("op")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			conn := &FixtureConnection{match: websocket.NewMatch()}
			var ch <-chan []byte
			if tc.match != "" {
				var err error
				ch, err = conn.match.Set(tc.match, 1)
				require.NoError(t, err, "match.Set must not error")
			}
			err := ex.handleNoTopicWebsocketResponse(t.Context(), conn, []byte(tc.frame))
			switch {
			case tc.err == nil:
				require.NoError(t, err, "handleNoTopicWebsocketResponse must not error")
			case tc.err.Error() == "op":
				require.Error(t, err, "handleNoTopicWebsocketResponse must error for an undecodable frame")
			default:
				require.ErrorIs(t, err, tc.err, "handleNoTopicWebsocketResponse must return the expected error")
			}
			if tc.consumed {
				require.Len(t, ch, 1, "the reply must reach its request")
				assert.Equal(t, tc.frame, string(<-ch), "the reply should reach its request unchanged")
			} else if ch != nil {
				assert.Empty(t, ch, "the reply should not reach a request it does not answer")
			}
			if tc.relayed {
				require.Len(t, ex.Websocket.DataHandler.C, 1, "an unknown frame must be relayed")
				payload := <-ex.Websocket.DataHandler.C
				assert.Equal(t, websocket.UnhandledMessageWarning{Message: tc.frame}, payload.Data, "an unknown frame should be relayed as a warning")
			} else {
				assert.Empty(t, ex.Websocket.DataHandler.C, "nothing should be relayed")
			}
		})
	}
	t.Run("unknown with a full data handler", func(t *testing.T) {
		t.Parallel()
		ex := websocketTestInstance(t)
		errBufferFull := fillDataHandler(t, ex)
		require.ErrorIs(t, ex.handleNoTopicWebsocketResponse(t.Context(), &FixtureConnection{}, []byte(`{"op":"welcome"}`)), errBufferFull, "handleNoTopicWebsocketResponse must return the data handler's error")
	})
}

func TestUniqueTopics(t *testing.T) {
	t.Parallel()
	subs := subscription.List{{QualifiedChannel: "publicTrade.BTC"}, {QualifiedChannel: "tickers.BTC-24SEP27-170000-P-USDT"}, {QualifiedChannel: "publicTrade.BTC"}}
	assert.Equal(t, []string{"publicTrade.BTC", "tickers.BTC-24SEP27-170000-P-USDT"}, uniqueTopics(subs), "uniqueTopics should list each topic once in order")
}

func TestShareTopics(t *testing.T) {
	t.Parallel()
	optionTrades := func(contract string) *subscription.Subscription {
		return &subscription.Subscription{Channel: chanPublicTrade, Asset: asset.Options, Pairs: currency.Pairs{currency.NewPairWithDelimiter("BTC", contract, currency.DashDelimiter)}, QualifiedChannel: "publicTrade.BTC"}
	}
	ex := websocketTestInstance(t)
	optionConn, spotConn, linearConn := &FixtureConnection{}, &FixtureConnection{}, &FixtureConnection{}
	put, call := optionTrades("24SEP27-170000-P-USDT"), optionTrades("24SEP27-170000-C-USDT")
	require.NoError(t, ex.recordSubscriptions(optionConn, subscribeOperation, subscription.List{put}), "recordSubscriptions must not error")
	require.NoError(t, ex.recordSubscriptions(spotConn, subscribeOperation, subscription.List{{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "tickers.BTCUSDT"}}), "recordSubscriptions must not error")

	// The spot and linear streams name their topics alike, and only a subscription on the same connection shares one,
	// whatever asset either names. The cases share ex, so they run in order
	for _, linearTicker := range []*subscription.Subscription{
		{Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "tickers.BTCUSDT"},
		{Channel: chanPublicTicker, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "tickers.BTCUSDT"},
	} {
		t.Run(linearTicker.Channel, func(t *testing.T) {
			pending, leaving, err := ex.shareTopics(linearConn, subscribeOperation, subscription.List{linearTicker})
			require.NoError(t, err, "shareTopics must not error")
			assert.Equalf(t, subscription.List{linearTicker}, pending, "shareTopics should leave a topic another connection holds to be sent for a %s subscription", linearTicker.Asset)
			assert.Empty(t, leaving.holders, "shareTopics should mark nothing leaving for a subscribe")
		})
	}

	pending, _, err := ex.shareTopics(optionConn, subscribeOperation, subscription.List{call})
	require.NoError(t, err, "shareTopics must not error")
	assert.Empty(t, pending, "shareTopics should not send a topic another subscription on the connection holds")
	assert.Same(t, call, ex.Websocket.GetSubscription(call), "shareTopics should store a subscription to a topic another subscription holds")
	assert.Equal(t, subscription.SubscribedState, call.State(), "shareTopics should mark a subscription to a held topic subscribed")

	pending, leaving, err := ex.shareTopics(optionConn, unsubscribeOperation, subscription.List{put})
	require.NoError(t, err, "shareTopics must not error when unsubscribing")
	ex.keepHolders(leaving)
	assert.Empty(t, pending, "shareTopics should keep a topic another subscription still holds")
	assert.Empty(t, leaving.holders, "shareTopics should mark nothing leaving for an unsubscribe it records at once")
	assert.Nil(t, ex.Websocket.GetSubscription(put), "shareTopics should remove a subscription whose topic another still holds")
	assert.Equal(t, subscription.UnsubscribedState, put.State(), "shareTopics should mark that subscription unsubscribed")
	assert.Same(t, call, ex.Websocket.GetSubscription(call), "shareTopics should keep the subscription still holding the topic")

	_, _, err = ex.shareTopics(optionConn, unsubscribeOperation, subscription.List{put})
	assert.ErrorIs(t, err, subscription.ErrNotFound, "shareTopics should refuse to remove a subscription it does not hold")

	// An equal copy names the stored subscription, as the websocket manager's store does, and the holder it names is not
	// counted until its unsubscription is over
	copied := call.Clone()
	pending, leaving, err = ex.shareTopics(optionConn, unsubscribeOperation, subscription.List{copied})
	require.NoError(t, err, "shareTopics must not error when unsubscribing")
	assert.Equal(t, subscription.List{copied}, pending, "shareTopics should leave the last subscription to a topic, named by an equal copy, to be unsubscribed")
	assert.Equal(t, subscription.List{call}, leaving.holders, "shareTopics should mark the stored subscription the copy names leaving")
	other := optionTrades("31DEC27-170000-P-USDT")
	pending, _, err = ex.shareTopics(optionConn, subscribeOperation, subscription.List{other})
	require.NoError(t, err, "shareTopics must not error")
	assert.Equal(t, subscription.List{other}, pending, "shareTopics should send a topic whose only holder is being unsubscribed")
	// The unsubscription was never sent, so the holder is still stored and counts again once it is over
	ex.keepHolders(leaving)
	pending, _, err = ex.shareTopics(optionConn, subscribeOperation, subscription.List{other})
	require.NoError(t, err, "shareTopics must not error")
	assert.Empty(t, pending, "shareTopics should count a holder whose unsubscription is over and which is still stored")

	t.Run("one holder named twice", func(t *testing.T) {
		t.Parallel()
		own, conn := websocketTestInstance(t), &FixtureConnection{}
		twice, kept := optionTrades("24SEP27-170000-P-USDT"), optionTrades("24SEP27-170000-C-USDT")
		require.NoError(t, own.recordSubscriptions(conn, subscribeOperation, subscription.List{twice, kept}), "recordSubscriptions must not error")
		unsent, _, err := own.shareTopics(conn, unsubscribeOperation, subscription.List{twice, twice.Clone()})
		require.ErrorIs(t, err, subscription.ErrNotFound, "shareTopics must refuse to remove a subscription twice")
		assert.Empty(t, unsent, "shareTopics should keep a topic another subscription still holds")
	})

	t.Run("during another call", func(t *testing.T) {
		t.Parallel()
		own := websocketTestInstance(t)
		requireTopicLock(t, own, func() error {
			_, _, err := own.shareTopics(&FixtureConnection{}, subscribeOperation, subscription.List{spotTicker("BTC")})
			return err
		})
	})

	// Subscriptions unsubscribed together leave their shared topic to be unsubscribed
	pending, leaving, err = ex.shareTopics(optionConn, unsubscribeOperation, subscription.List{other, call})
	require.NoError(t, err, "shareTopics must not error when unsubscribing")
	assert.Equal(t, subscription.List{other, call}, pending, "shareTopics should leave a topic whose every subscription is unsubscribed to be unsubscribed")
	assert.ElementsMatch(t, subscription.List{other, call}, leaving.holders, "shareTopics should mark every subscription it unsubscribes leaving")
	require.NoError(t, ex.recordSubscriptions(optionConn, unsubscribeOperation, pending), "recordSubscriptions must not error")
	ex.keepHolders(leaving)

	// A subscription the manager no longer stores, as after a reconnect, which drops subscriptions without unsubscribing
	// them, holds no topic, even on the connection it was recorded on, and its record is dropped, as is that of one
	// recorded on a connection the reconnect replaced
	dropped, replaced := optionTrades("24SEP27-170000-C-USDT"), optionTrades("31DEC27-170000-C-USDT")
	oldConn := &FixtureConnection{}
	require.NoError(t, ex.recordSubscriptions(optionConn, subscribeOperation, subscription.List{dropped}), "recordSubscriptions must not error")
	require.NoError(t, ex.recordSubscriptions(oldConn, subscribeOperation, subscription.List{replaced}), "recordSubscriptions must not error")
	require.NoError(t, ex.Websocket.RemoveSubscriptions(optionConn, dropped), "RemoveSubscriptions must not error")
	require.NoError(t, ex.Websocket.RemoveSubscriptions(oldConn, replaced), "RemoveSubscriptions must not error")
	fresh := optionTrades("24SEP27-170000-P-USDT")
	pending, _, err = ex.shareTopics(optionConn, subscribeOperation, subscription.List{fresh})
	require.NoError(t, err, "shareTopics must not error")
	assert.Equal(t, subscription.List{fresh}, pending, "shareTopics should send a topic whose subscriptions the manager no longer stores")
	assert.NotContains(t, ex.topicHolders, dropped, "shareTopics should forget a subscription the manager no longer stores")
	assert.NotContains(t, ex.topicHolders, replaced, "shareTopics should forget a subscription the manager no longer stores on another connection")

	// A custom key names the stored subscription it matches, as the manager's store looks one up, so a subscription of
	// other pairs can name one keyed to ignore them; it takes one holder off the topic, and another keeps the topic
	broad := optionTrades("24SEP27-170000-P-USDT")
	broad.Key = subscription.IgnoringPairsKey{Subscription: broad}
	narrow := optionTrades("24SEP27-170000-C-USDT")
	narrow.Channel = chanPublicTicker
	narrow.Key = subscription.IgnoringPairsKey{Subscription: narrow}
	require.NoError(t, ex.recordSubscriptions(optionConn, subscribeOperation, subscription.List{broad, narrow}), "recordSubscriptions must not error")
	named := optionTrades("31DEC27-170000-C-USDT")
	named.Channel = chanPublicTicker
	named.Key = subscription.IgnoringPairsKey{Subscription: named}
	pending, leaving, err = ex.shareTopics(optionConn, unsubscribeOperation, subscription.List{named})
	require.NoError(t, err, "shareTopics must not error when unsubscribing")
	ex.keepHolders(leaving)
	assert.Empty(t, pending, "shareTopics should keep a topic another custom keyed subscription holds")
	assert.Empty(t, leaving.holders, "shareTopics should mark nothing leaving for an unsubscribe it records at once")
	assert.Nil(t, ex.Websocket.GetSubscription(narrow), "shareTopics should remove the subscription the custom key names")
	assert.Same(t, broad, ex.Websocket.GetSubscription(broad), "shareTopics should keep the other custom keyed subscription")
	last := optionTrades("31DEC27-170000-P-USDT")
	last.Key = subscription.IgnoringPairsKey{Subscription: last}
	pending, leaving, err = ex.shareTopics(optionConn, unsubscribeOperation, subscription.List{last})
	require.NoError(t, err, "shareTopics must not error when unsubscribing")
	ex.keepHolders(leaving)
	assert.Equal(t, subscription.List{last}, pending, "shareTopics should leave a topic whose last holder a custom key names to be unsubscribed")
	assert.Equal(t, subscription.List{broad}, leaving.holders, "shareTopics should mark the last holder the custom key names leaving")
	require.NoError(t, ex.recordSubscriptions(optionConn, unsubscribeOperation, pending), "recordSubscriptions must not error")

	// A key naming two holders leaves the manager to remove either, and the other still counts whichever it removes. The
	// removed holder's record no longer counts, though its key may still match the other's, so the topic is unsubscribed
	// once the other and a subscription sharing the topic go together
	for i := range 50 {
		wide := optionTrades("24SEP27-170000-C-USDT")
		wide.Key = subscription.IgnoringPairsKey{Subscription: wide}
		exact := optionTrades("24SEP27-170000-P-USDT")
		require.NoErrorf(t, ex.recordSubscriptions(optionConn, subscribeOperation, subscription.List{wide, exact}), "recordSubscriptions must not error, iteration %d", i)
		named := wide.Clone()
		named.Key = wide.Key
		pending, leaving, err = ex.shareTopics(optionConn, unsubscribeOperation, subscription.List{named})
		require.NoErrorf(t, err, "shareTopics must not error when unsubscribing, iteration %d", i)
		ex.keepHolders(leaving)
		require.Emptyf(t, pending, "shareTopics must keep a topic the other holder holds, iteration %d", i)
		sharer := optionTrades("31DEC27-170000-C-USDT")
		sharer.Channel = chanPublicTicker
		pending, _, err = ex.shareTopics(optionConn, subscribeOperation, subscription.List{sharer})
		require.NoErrorf(t, err, "shareTopics must not error, iteration %d", i)
		require.Emptyf(t, pending, "shareTopics must count the holder the manager kept, iteration %d", i)
		last := slices.DeleteFunc(ex.Websocket.GetSubscriptions(), func(s *subscription.Subscription) bool { return s.QualifiedChannel != "publicTrade.BTC" })
		require.Lenf(t, last, 2, "the manager must store the holder it kept and the sharer, iteration %d", i)
		pending, leaving, err = ex.shareTopics(optionConn, unsubscribeOperation, last)
		require.NoErrorf(t, err, "shareTopics must not error when unsubscribing, iteration %d", i)
		require.ElementsMatchf(t, last, pending, "shareTopics must unsubscribe a topic whose last holders go, iteration %d", i)
		require.NoErrorf(t, ex.recordSubscriptions(optionConn, unsubscribeOperation, pending), "recordSubscriptions must not error, iteration %d", i)
		ex.keepHolders(leaving)
		require.NoErrorf(t, ex.recordSubscriptions(optionConn, unsubscribeOperation, ex.Websocket.GetSubscriptions()), "recordSubscriptions must not error clearing iteration %d", i)
	}

	// Every orderbook depth of a symbol loads its one book, so a subscribe to another depth of a symbol the connection
	// holds is refused, while the same depth shares its topic and the RPI and full depth topics load no book
	book := func(base string, levels int, topic string) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter(base, "USDT", "")}, Levels: levels, QualifiedChannel: topic}
	}
	bookConn := &FixtureConnection{}
	held := book("BTC", 50, "orderbook.50.BTCUSDT")
	require.NoError(t, ex.recordSubscriptions(bookConn, subscribeOperation, subscription.List{held}), "recordSubscriptions must not error")
	level1, level200 := book("BTC", 1, "orderbook.1.BTCUSDT"), book("BTC", 200, "orderbook.200.BTCUSDT")
	sharer, otherSymbol := book("BTC", 0, "orderbook.50.BTCUSDT"), book("ETH", 1, "orderbook.1.ETHUSDT")
	retailPriceImprovement := &subscription.Subscription{Channel: chanRetailPriceImprovementOrderbook, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "orderbook.rpi.BTCUSDT"}
	full := &subscription.Subscription{Channel: chanFullOrderbook, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: "orderbook.full.BTCUSDT"}
	pending, asked, err := ex.shareTopics(bookConn, subscribeOperation, subscription.List{level1, sharer, otherSymbol, retailPriceImprovement, full, level200})
	ex.keepHolders(asked)
	require.ErrorIs(t, err, errOrderbookDepthConflict, "shareTopics must refuse another depth of a symbol the connection holds")
	assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "shareTopics should report a refusal as a subscription failure")
	assert.ErrorContains(t, err, "orderbook.1.BTCUSDT conflicts with depth 50", "error should name each refused topic and the depth held")
	assert.ErrorContains(t, err, "orderbook.200.BTCUSDT conflicts with depth 50", "error should name each refused topic and the depth held")
	assert.Equal(t, subscription.List{otherSymbol, retailPriceImprovement, full}, pending, "shareTopics should send another symbol's depth and the topics that load no book")
	assert.Same(t, sharer, ex.Websocket.GetSubscription(sharer), "shareTopics should store a subscription sharing the topic of the depth held")
	for _, refused := range []*subscription.Subscription{level1, level200} {
		assert.Nilf(t, ex.Websocket.GetSubscription(refused), "shareTopics should not store refused %s", refused.QualifiedChannel)
		assert.Equalf(t, subscription.InactiveState, refused.State(), "shareTopics should leave refused %s inactive", refused.QualifiedChannel)
	}

	// A request asking for two depths of a symbol keeps the first, and the subscriptions sharing its topic
	solDefault, sol1, sol50 := book("SOL", 0, "orderbook.50.SOLUSDT"), book("SOL", 1, "orderbook.1.SOLUSDT"), book("SOL", 50, "orderbook.50.SOLUSDT")
	pending, asked, err = ex.shareTopics(bookConn, subscribeOperation, subscription.List{solDefault, sol1, sol50})
	ex.keepHolders(asked)
	require.ErrorIs(t, err, errOrderbookDepthConflict, "shareTopics must refuse a second depth of a symbol asked for in one request")
	assert.ErrorContains(t, err, "orderbook.1.SOLUSDT conflicts with depth 50", "error should name the refused topic and the depth asked for first")
	assert.Equal(t, subscription.List{solDefault, sol50}, pending, "shareTopics should send the first depth of a symbol asked for")

	// A depth whose holders are being unsubscribed still counts, since the unsubscribe can fail
	pending, leaving, err = ex.shareTopics(bookConn, unsubscribeOperation, subscription.List{held, sharer})
	require.NoError(t, err, "shareTopics must not error when unsubscribing")
	require.Equal(t, subscription.List{held, sharer}, pending, "shareTopics must leave a depth whose every holder goes to be unsubscribed")
	pending, asked, err = ex.shareTopics(bookConn, subscribeOperation, subscription.List{level1})
	ex.keepHolders(asked)
	require.ErrorIs(t, err, errOrderbookDepthConflict, "shareTopics must refuse a depth while the holders of another are being unsubscribed")
	assert.Empty(t, pending, "shareTopics should not send a depth while the holders of another are being unsubscribed")
	ex.keepHolders(leaving)
	pending, asked, err = ex.shareTopics(bookConn, subscribeOperation, subscription.List{level1})
	ex.keepHolders(asked)
	assert.ErrorIs(t, err, errOrderbookDepthConflict, "shareTopics should refuse another depth once a failed unsubscribe leaves the depth held")
	assert.Empty(t, pending, "shareTopics should send nothing for a refused depth")

	// Two depths held at once, as concurrent requests can leave them, refuse a subscribe to either, but not an
	// unsubscribe from one
	require.NoError(t, ex.recordSubscriptions(bookConn, subscribeOperation, subscription.List{level1}), "recordSubscriptions must not error")
	// The cases share ex, so they run in order
	for _, s := range []*subscription.Subscription{
		{Channel: subscription.OrderbookChannel, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Levels: 1, QualifiedChannel: "orderbook.1.BTCUSDT"},
		{Channel: subscription.OrderbookChannel, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Levels: 50, QualifiedChannel: "orderbook.50.BTCUSDT"},
	} {
		t.Run(s.QualifiedChannel, func(t *testing.T) {
			pending, asked, err = ex.shareTopics(bookConn, subscribeOperation, subscription.List{s})
			ex.keepHolders(asked)
			assert.ErrorIsf(t, err, errOrderbookDepthConflict, "shareTopics should refuse %s while the connection holds two depths of its symbol", s.QualifiedChannel)
			assert.Emptyf(t, pending, "shareTopics should not send %s while the connection holds two depths of its symbol", s.QualifiedChannel)
		})
	}
	pending, leaving, err = ex.shareTopics(bookConn, unsubscribeOperation, subscription.List{level1})
	ex.keepHolders(leaving)
	require.NoError(t, err, "shareTopics must not refuse an unsubscribe from a depth")
	assert.Equal(t, subscription.List{level1}, pending, "shareTopics should leave the last holder of a depth to be unsubscribed")

	// Every connection to a stream loads the same books, so a depth another connection to the stream holds is refused,
	// while another stream's books are its own
	spotConn, sibling, linearConn := &FixtureConnection{url: "wss://spot"}, &FixtureConnection{url: "wss://spot"}, &FixtureConnection{url: "wss://linear"}
	require.NoError(t, ex.recordSubscriptions(spotConn, subscribeOperation, subscription.List{book("ADA", 50, "orderbook.50.ADAUSDT")}), "recordSubscriptions must not error")
	pending, asked, err = ex.shareTopics(sibling, subscribeOperation, subscription.List{book("ADA", 1, "orderbook.1.ADAUSDT")})
	ex.keepHolders(asked)
	require.ErrorIs(t, err, errOrderbookDepthConflict, "shareTopics must refuse a depth another connection to the stream holds")
	assert.Empty(t, pending, "shareTopics should not send a depth another connection to the stream holds another of")
	linearADA := book("ADA", 1, "orderbook.1.ADAUSDT")
	pending, asked, err = ex.shareTopics(linearConn, subscribeOperation, subscription.List{linearADA})
	ex.keepHolders(asked)
	require.NoError(t, err, "shareTopics must not refuse a depth of another stream's book")
	assert.Equal(t, subscription.List{linearADA}, pending, "shareTopics should send a depth of another stream's book")

	// A depth a request in flight asks for is held until the request is over, and then only by what it subscribed
	dot50, dot1 := book("DOT", 50, "orderbook.50.DOTUSDT"), book("DOT", 1, "orderbook.1.DOTUSDT")
	pending, inFlight, err := ex.shareTopics(spotConn, subscribeOperation, subscription.List{dot50})
	require.NoError(t, err, "shareTopics must not error")
	require.Equal(t, subscription.List{dot50}, pending, "shareTopics must send a depth no one holds")
	pending, asked, err = ex.shareTopics(sibling, subscribeOperation, subscription.List{dot1})
	ex.keepHolders(asked)
	require.ErrorIs(t, err, errOrderbookDepthConflict, "shareTopics must refuse a depth while a request in flight on the stream asks for another")
	assert.Empty(t, pending, "shareTopics should not send a depth while a request in flight on the stream asks for another")
	ex.keepHolders(inFlight)
	assert.Empty(t, ex.bookDepths, "keepHolders should release the depths a request asked for once it is over")
	pending, asked, err = ex.shareTopics(sibling, subscribeOperation, subscription.List{dot1})
	require.NoError(t, err, "shareTopics must not refuse a depth once a request for another fails")
	require.Equal(t, subscription.List{dot1}, pending, "shareTopics must send a depth once a request for another fails")
	require.NoError(t, ex.recordSubscriptions(sibling, subscribeOperation, pending), "recordSubscriptions must not error")
	ex.keepHolders(asked)
	pending, asked, err = ex.shareTopics(spotConn, subscribeOperation, subscription.List{dot50})
	ex.keepHolders(asked)
	assert.ErrorIs(t, err, errOrderbookDepthConflict, "shareTopics should refuse another depth once a request in flight subscribes its own")
	assert.Empty(t, pending, "shareTopics should not send another depth once a request in flight subscribes its own")

	// Two requests in flight asking for one depth hold it until both are over
	pending, first, err := ex.shareTopics(spotConn, subscribeOperation, subscription.List{book("XRP", 50, "orderbook.50.XRPUSDT")})
	require.NoError(t, err, "shareTopics must not error")
	require.Len(t, pending, 1, "shareTopics must send a depth no one holds")
	pending, second, err := ex.shareTopics(sibling, subscribeOperation, subscription.List{book("XRP", 50, "orderbook.50.XRPUSDT")})
	require.NoError(t, err, "shareTopics must not refuse the depth a request in flight asks for")
	require.Len(t, pending, 1, "shareTopics must send the depth a request in flight asks for")
	ex.keepHolders(first)
	pending, asked, err = ex.shareTopics(sibling, subscribeOperation, subscription.List{book("XRP", 1, "orderbook.1.XRPUSDT")})
	ex.keepHolders(asked)
	require.ErrorIs(t, err, errOrderbookDepthConflict, "shareTopics must refuse a depth while another request in flight still asks for another")
	assert.Empty(t, pending, "shareTopics should not send a depth while another request in flight still asks for another")
	ex.keepHolders(second)
	assert.Empty(t, ex.bookDepths, "keepHolders should release a depth once every request asking for it is over")
}

func TestBookDepthsLocked(t *testing.T) {
	t.Parallel()
	ex := websocketTestInstance(t)
	spotConn, sibling, linearConn := &FixtureConnection{url: "wss://spot"}, &FixtureConnection{url: "wss://spot"}, &FixtureConnection{url: "wss://linear"}
	topic := func(qualified string) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: qualified}
	}
	ex.topicHolders = map[*subscription.Subscription]topicHolder{
		topic("orderbook.50.BTCUSDT"):  {conn: spotConn},
		topic("orderbook.1.BTCUSDT"):   {conn: sibling},
		topic("orderbook.50.BTCUSDT"):  {conn: sibling},
		topic("orderbook.200.SOLUSDT"): {conn: spotConn, leaving: []uint64{1}},
		topic("orderbook.50.ETHUSDT"):  {conn: linearConn},
		topic("tickers.ADAUSDT"):       {conn: spotConn},
		topic("orderbook.rpi.DOTUSDT"): {conn: spotConn},
	}
	ex.bookDepths = map[bookDepth]int{
		{stream: "wss://spot", symbol: "XRPUSDT", depth: "25"}:  1,
		{stream: "wss://spot", symbol: "BTCUSDT", depth: "50"}:  1,
		{stream: "wss://linear", symbol: "ADAUSDT", depth: "1"}: 2,
	}
	got := ex.bookDepthsLocked("wss://spot")
	for _, depths := range got {
		slices.Sort(depths)
	}
	exp := map[string][]string{"BTCUSDT": {"1", "50"}, "SOLUSDT": {"200"}, "XRPUSDT": {"25"}}
	assert.Equal(t, exp, got, "bookDepthsLocked should return each depth the stream's connections hold or its requests in flight ask for, once")
}

func TestOrderbookDepthTopic(t *testing.T) {
	t.Parallel()
	type parsed struct {
		depth, symbol string
		ok            bool
	}
	for topic, exp := range map[string]parsed{
		"orderbook.50.BTCUSDT":                   {depth: "50", symbol: "BTCUSDT", ok: true},
		"orderbook.1.BTCUSDT":                    {depth: "1", symbol: "BTCUSDT", ok: true},
		"orderbook.25.BTC-24SEP27-170000-P-USDT": {depth: "25", symbol: "BTC-24SEP27-170000-P-USDT", ok: true},
		"orderbook.50.BTC.USDT":                  {depth: "50", symbol: "BTC.USDT", ok: true},
		"orderbook.rpi.BTCUSDT":                  {},
		"orderbook.full.BTCUSDT":                 {},
		"orderbook.-50.BTCUSDT":                  {},
		"orderbook..BTCUSDT":                     {},
		"orderbook.50.":                          {},
		"orderbook.50":                           {},
		"orderbook":                              {},
		"kline.1.BTCUSDT":                        {},
		"tickers.BTCUSDT":                        {},
		"":                                       {},
	} {
		t.Run(strconv.Quote(topic), func(t *testing.T) {
			t.Parallel()
			depth, symbol, ok := orderbookDepthTopic(topic)
			assert.Equalf(t, exp, parsed{depth: depth, symbol: symbol, ok: ok}, "orderbookDepthTopic should parse %q", topic)
		})
	}
}

// TestTopicHolderMarks checks that each request clears only its own leaving marks, and all of them
func TestTopicHolderMarks(t *testing.T) { //nolint:tparallel // cases share ex, so the subtests run in order
	t.Parallel()
	ticker := func(channel, base string) *subscription.Subscription {
		return &subscription.Subscription{Channel: channel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter(base, "USDT", "")}, QualifiedChannel: "tickers." + base + "USDT"}
	}
	ex := websocketTestInstance(t)
	conn := &FixtureConnection{}
	held := ticker(subscription.TickerChannel, "BTC")
	require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subscription.List{held}), "recordSubscriptions must not error")

	// Two requests unsubscribing one holder each mark it, so the first ending leaves it leaving for the second
	_, first, err := ex.shareTopics(conn, unsubscribeOperation, subscription.List{held})
	require.NoError(t, err, "shareTopics must not error when unsubscribing")
	_, second, err := ex.shareTopics(conn, unsubscribeOperation, subscription.List{held.Clone()})
	require.NoError(t, err, "shareTopics must not error when unsubscribing again")
	assert.Equal(t, subscription.List{held}, second.holders, "shareTopics should mark a holder another request is unsubscribing")
	ex.keepHolders(first)
	sharer := ticker(chanPublicTicker, "BTC")
	pending, _, err := ex.shareTopics(conn, subscribeOperation, subscription.List{sharer})
	require.NoError(t, err, "shareTopics must not error")
	assert.Equal(t, subscription.List{sharer}, pending, "shareTopics should not count a holder another request is still unsubscribing")
	ex.keepHolders(second)
	pending, _, err = ex.shareTopics(conn, subscribeOperation, subscription.List{sharer})
	require.NoError(t, err, "shareTopics must not error")
	assert.Empty(t, pending, "shareTopics should count a holder once no request is unsubscribing it")
	require.NoError(t, ex.recordSubscriptions(conn, unsubscribeOperation, subscription.List{sharer}), "recordSubscriptions must not error")

	// A request clears every mark it set, and a request's late clearing leaves a later request's mark
	other := ticker(subscription.TickerChannel, "ETH")
	require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subscription.List{other}), "recordSubscriptions must not error")
	_, both, err := ex.shareTopics(conn, unsubscribeOperation, subscription.List{held, other})
	require.NoError(t, err, "shareTopics must not error when unsubscribing")
	assert.ElementsMatch(t, subscription.List{held, other}, both.holders, "shareTopics should mark both holders it unsubscribes")
	ex.keepHolders(both)
	// The cases share ex, so they run in order
	for _, sub := range []*subscription.Subscription{ticker(chanPublicTicker, "BTC"), ticker(chanPublicTicker, "ETH")} {
		t.Run(sub.QualifiedChannel, func(t *testing.T) {
			pending, _, err = ex.shareTopics(conn, subscribeOperation, subscription.List{sub})
			require.NoError(t, err, "shareTopics must not error")
			assert.Emptyf(t, pending, "shareTopics should count %s's holder once its request clears its marks", sub.QualifiedChannel)
			require.NoError(t, ex.recordSubscriptions(conn, unsubscribeOperation, subscription.List{sub}), "recordSubscriptions must not error")
		})
	}
	_, earlier, err := ex.shareTopics(conn, unsubscribeOperation, subscription.List{other})
	require.NoError(t, err, "shareTopics must not error when unsubscribing")
	require.NoError(t, ex.recordSubscriptions(conn, unsubscribeOperation, subscription.List{other}), "recordSubscriptions must not error")
	assert.NotContains(t, ex.topicHolders, other, "recordSubscriptions should forget a holder unsubscribed from its connection")
	require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subscription.List{other}), "recordSubscriptions must not error for the subscription again")
	_, later, err := ex.shareTopics(conn, unsubscribeOperation, subscription.List{other})
	require.NoError(t, err, "shareTopics must not error when unsubscribing again")
	ex.keepHolders(earlier)
	fresh := ticker(chanPublicTicker, "ETH")
	pending, _, err = ex.shareTopics(conn, subscribeOperation, subscription.List{fresh})
	require.NoError(t, err, "shareTopics must not error")
	assert.Equal(t, subscription.List{fresh}, pending, "shareTopics should keep the mark of a later request when an earlier one clears its own")
	ex.keepHolders(later)

	// Three requests unsubscribing one holder each mark it, and their marks clear in any order
	triple := ticker(subscription.TickerChannel, "DOT")
	require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subscription.List{triple}), "recordSubscriptions must not error")
	_, one, err := ex.shareTopics(conn, unsubscribeOperation, subscription.List{triple})
	require.NoError(t, err, "shareTopics must not error when unsubscribing")
	_, two, err := ex.shareTopics(conn, unsubscribeOperation, subscription.List{triple.Clone()})
	require.NoError(t, err, "shareTopics must not error when unsubscribing again")
	_, three, err := ex.shareTopics(conn, unsubscribeOperation, subscription.List{triple.Clone()})
	require.NoError(t, err, "shareTopics must not error when unsubscribing a third time")
	assert.Equal(t, subscription.List{triple}, three.holders, "shareTopics should mark a holder two other requests are unsubscribing")
	ex.keepHolders(two)
	ex.keepHolders(one)
	dotSharer := ticker(chanPublicTicker, "DOT")
	pending, _, err = ex.shareTopics(conn, subscribeOperation, subscription.List{dotSharer})
	require.NoError(t, err, "shareTopics must not error")
	assert.Equal(t, subscription.List{dotSharer}, pending, "shareTopics should not count a holder whose third unsubscribing request is still in flight")
	ex.keepHolders(three)
	pending, _, err = ex.shareTopics(conn, subscribeOperation, subscription.List{dotSharer})
	require.NoError(t, err, "shareTopics must not error")
	assert.Empty(t, pending, "shareTopics should count a holder once every request unsubscribing it has cleared its mark")
	require.NoError(t, ex.recordSubscriptions(conn, unsubscribeOperation, subscription.List{dotSharer}), "recordSubscriptions must not error")

	// A holder being resubscribed is still stored, and holds its topic
	resubscribing := ticker(subscription.TickerChannel, "AVAX")
	require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subscription.List{resubscribing}), "recordSubscriptions must not error")
	require.NoError(t, resubscribing.SetState(subscription.ResubscribingState), "SetState must not error")
	pending, _, err = ex.shareTopics(conn, subscribeOperation, subscription.List{ticker(chanPublicTicker, "AVAX")})
	require.NoError(t, err, "shareTopics must not error")
	assert.Empty(t, pending, "shareTopics should count a holder being resubscribed")

	// The record follows a subscription to the connection it was recorded on last
	moved := ticker(subscription.TickerChannel, "LTC")
	latest := &FixtureConnection{}
	require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subscription.List{moved}), "recordSubscriptions must not error")
	assert.ErrorIs(t, ex.recordSubscriptions(latest, subscribeOperation, subscription.List{moved}), subscription.ErrDuplicate, "recordSubscriptions should report the subscription the manager already stores")
	ex.topicMu.Lock()
	recorded := ex.topicHolders[moved].conn
	ex.topicMu.Unlock()
	assert.Same(t, latest, recorded, "recordSubscriptions should record the connection a subscription was recorded on last")

	// A request naming a holder another request is unsubscribing does not count it again, so the topic stays for a
	// holder subscribed meanwhile
	leavingHolder := ticker(subscription.TickerChannel, "ADA")
	require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subscription.List{leavingHolder}), "recordSubscriptions must not error")
	_, inFlight, err := ex.shareTopics(conn, unsubscribeOperation, subscription.List{leavingHolder})
	require.NoError(t, err, "shareTopics must not error when unsubscribing")
	require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subscription.List{ticker(chanPublicTicker, "ADA")}), "recordSubscriptions must not error")
	pending, again, err := ex.shareTopics(conn, unsubscribeOperation, subscription.List{leavingHolder.Clone()})
	require.NoError(t, err, "shareTopics must not error when unsubscribing again")
	ex.keepHolders(again)
	ex.keepHolders(inFlight)
	assert.Empty(t, pending, "shareTopics should keep a topic a holder subscribed meanwhile holds")

	// A scalar key names the holder of an equal key
	scalar := ticker(subscription.TickerChannel, "SOL")
	scalar.Key = "sol ticker"
	require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subscription.List{scalar}), "recordSubscriptions must not error")
	copied := ticker(subscription.TickerChannel, "SOL")
	copied.Key = "sol ticker"
	pending, marks, err := ex.shareTopics(conn, unsubscribeOperation, subscription.List{copied})
	require.NoError(t, err, "shareTopics must not error when unsubscribing")
	ex.keepHolders(marks)
	assert.Equal(t, subscription.List{copied}, pending, "shareTopics should leave the last holder an equal scalar key names to be unsubscribed")
	assert.Equal(t, subscription.List{scalar}, marks.holders, "shareTopics should mark the holder an equal scalar key names")
	require.NoError(t, ex.recordSubscriptions(conn, unsubscribeOperation, pending), "recordSubscriptions must not error")
	assert.NotContains(t, ex.topicHolders, scalar, "recordSubscriptions should forget the holder an equal scalar key unsubscribed")
}

func TestKeepHolders(t *testing.T) {
	t.Parallel()
	ex := websocketTestInstance(t)
	conn := &FixtureConnection{}
	btc, eth, dropped := spotTicker("BTC"), spotTicker("ETH"), spotTicker("SOL")
	btcBook := bookDepth{stream: "wss://stream.bybit.com/v5/public/spot", symbol: "BTCUSDT", depth: "50"}
	ethBook := bookDepth{stream: "wss://stream.bybit.com/v5/public/spot", symbol: "ETHUSDT", depth: "200"}
	ex.topicHolders = map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{1, 2, 3}}, eth: {conn: conn, leaving: []uint64{1}}}
	ex.bookDepths = map[bookDepth]int{btcBook: 3, ethBook: 1}

	ex.keepHolders(topicMarks{request: 5})
	assert.Equal(t, map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{1, 2, 3}}, eth: {conn: conn, leaving: []uint64{1}}}, ex.topicHolders, "keepHolders should leave the records for a request that marked nothing")
	assert.Equal(t, map[bookDepth]int{btcBook: 3, ethBook: 1}, ex.bookDepths, "keepHolders should leave the depths for a request that asked for none")

	ex.keepHolders(topicMarks{request: 2, holders: subscription.List{btc, eth, dropped}})
	assert.Equal(t, topicHolder{conn: conn, leaving: []uint64{1, 3}}, ex.topicHolders[btc], "keepHolders should clear only the request's own mark and keep the holder's connection")
	assert.Equal(t, []uint64{1}, ex.topicHolders[eth].leaving, "keepHolders should leave the marks of a holder the request did not mark")
	assert.NotContains(t, ex.topicHolders, dropped, "keepHolders should not record a holder whose record was dropped")
	assert.Equal(t, map[bookDepth]int{btcBook: 3, ethBook: 1}, ex.bookDepths, "keepHolders should leave the depths for a request that asked for none")

	ex.keepHolders(topicMarks{request: 4, depths: []bookDepth{btcBook, ethBook}})
	assert.Equal(t, []uint64{1, 3}, ex.topicHolders[btc].leaving, "keepHolders should leave the marks for a request that marked no holders")
	assert.Equal(t, map[bookDepth]int{btcBook: 2}, ex.bookDepths, "keepHolders should release the depths the request asked for")

	ex.keepHolders(topicMarks{request: 6, depths: []bookDepth{btcBook}})
	assert.Equal(t, map[bookDepth]int{btcBook: 1}, ex.bookDepths, "keepHolders should release the one depth a request that marked no holders asked for")

	ex.keepHolders(topicMarks{request: 1, holders: subscription.List{btc, eth}, depths: []bookDepth{btcBook}})
	assert.Equal(t, []uint64{3}, ex.topicHolders[btc].leaving, "keepHolders should clear a holder's first mark when it is the request's")
	assert.Empty(t, ex.topicHolders[eth].leaving, "keepHolders should clear the last mark of a holder")
	assert.Len(t, ex.topicHolders, 2, "keepHolders should keep the record of a holder whose marks it clears")
	assert.Empty(t, ex.bookDepths, "keepHolders should release a depth no request asks for")

	ex.keepHolders(topicMarks{request: 3, holders: subscription.List{btc}})
	assert.Empty(t, ex.topicHolders[btc].leaving, "keepHolders should clear the last mark of a holder")

	ex.keepHolders(topicMarks{request: 1, holders: subscription.List{btc}})
	assert.Empty(t, ex.topicHolders[btc].leaving, "keepHolders should leave a holder its request no longer marks")
	assert.Same(t, conn, ex.topicHolders[btc].conn, "keepHolders should keep the record of a holder its request no longer marks, with its connection")

	linearBook := bookDepth{stream: "wss://stream.bybit.com/v5/public/linear", symbol: "BTCUSDT", depth: "50"}
	ethFiftyBook := bookDepth{stream: "wss://stream.bybit.com/v5/public/spot", symbol: "ETHUSDT", depth: "50"}
	solBook := bookDepth{stream: btcBook.stream, symbol: "SOLUSDT", depth: "50"}
	otherConn, spotConn := &FixtureConnection{}, &FixtureConnection{url: btcBook.stream}
	btcBookHolder := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Levels: 50, QualifiedChannel: "orderbook.50.BTCUSDT"}
	defaultBookHolder := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, QualifiedChannel: btcBookHolder.QualifiedChannel}
	for _, tc := range []struct {
		name          string
		holders       map[*subscription.Subscription]topicHolder
		depths        map[bookDepth]int
		marks         topicMarks
		expectHolders map[*subscription.Subscription]topicHolder
		expectDepths  map[bookDepth]int
	}{
		{
			name:          "a dropped holder ahead of a marked one",
			holders:       map[*subscription.Subscription]topicHolder{eth: {conn: conn, leaving: []uint64{7}}},
			marks:         topicMarks{request: 7, holders: subscription.List{dropped, eth}},
			expectHolders: map[*subscription.Subscription]topicHolder{eth: {conn: conn, leaving: []uint64{}}},
		},
		{
			name:          "a holder whose last mark it clears ahead of a marked one",
			holders:       map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{8}}, eth: {conn: conn, leaving: []uint64{8}}},
			marks:         topicMarks{request: 8, holders: subscription.List{btc, eth}},
			expectHolders: map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{}}, eth: {conn: conn, leaving: []uint64{}}},
		},
		{
			name:          "a holder another request marks ahead of a marked one",
			holders:       map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{10}}, eth: {conn: conn, leaving: []uint64{9}}},
			marks:         topicMarks{request: 9, holders: subscription.List{btc, eth}},
			expectHolders: map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{10}}, eth: {conn: conn, leaving: []uint64{}}},
		},
		{
			name:          "the newer of two requests finishes first",
			holders:       map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{11, 12}}},
			marks:         topicMarks{request: 12, holders: subscription.List{btc}},
			expectHolders: map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{11}}},
		},
		{
			name:          "a request whose mark is the newest of several",
			holders:       map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{13, 14, 15}}},
			marks:         topicMarks{request: 15, holders: subscription.List{btc}},
			expectHolders: map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{13, 14}}},
		},
		{
			name:          "the oldest of three requests finishes first",
			holders:       map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{16, 17, 18}}},
			marks:         topicMarks{request: 16, holders: subscription.List{btc}},
			expectHolders: map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{17, 18}}},
		},
		{
			name:          "a newer mark on the first of two holders",
			holders:       map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{19, 20}}, eth: {conn: conn, leaving: []uint64{20}}},
			marks:         topicMarks{request: 20, holders: subscription.List{btc, eth}},
			expectHolders: map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{19}}, eth: {conn: conn}},
		},
		{
			name:          "a holder the request does not list",
			holders:       map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{21}}, eth: {conn: conn, leaving: []uint64{22}}},
			marks:         topicMarks{request: 21, holders: subscription.List{btc}},
			expectHolders: map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{}}, eth: {conn: conn, leaving: []uint64{22}}},
		},
		{
			name:          "an idle holder the request does not list",
			holders:       map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{23}}, eth: {conn: conn}},
			marks:         topicMarks{request: 23, holders: subscription.List{btc}},
			expectHolders: map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{}}, eth: {conn: conn}},
		},
		{
			name:          "a holder resubscribed on another connection ahead of a marked one",
			holders:       map[*subscription.Subscription]topicHolder{btc: {conn: otherConn}, eth: {conn: conn, leaving: []uint64{24}}},
			marks:         topicMarks{request: 24, holders: subscription.List{btc, eth}},
			expectHolders: map[*subscription.Subscription]topicHolder{btc: {conn: otherConn}, eth: {conn: conn, leaving: []uint64{}}},
		},
		{
			name:          "a book holder whose unsubscribe failed",
			holders:       map[*subscription.Subscription]topicHolder{btcBookHolder: {conn: spotConn, leaving: []uint64{25}}},
			depths:        map[bookDepth]int{},
			marks:         topicMarks{request: 25, holders: subscription.List{btcBookHolder}},
			expectHolders: map[*subscription.Subscription]topicHolder{btcBookHolder: {conn: spotConn}},
		},
		{
			name:         "a depth the request reserved twice",
			depths:       map[bookDepth]int{btcBook: 3},
			marks:        topicMarks{request: 26, depths: []bookDepth{btcBook, btcBook}},
			expectDepths: map[bookDepth]int{btcBook: 1},
		},
		{
			name:   "a depth the request alone reserved twice",
			depths: map[bookDepth]int{btcBook: 2},
			marks:  topicMarks{request: 27, depths: []bookDepth{btcBook, btcBook}},
		},
		{
			name:   "another symbol separates two reservations of the same depth",
			depths: map[bookDepth]int{btcBook: 2, ethFiftyBook: 1},
			marks:  topicMarks{request: 28, depths: []bookDepth{btcBook, ethFiftyBook, btcBook}},
		},
		{
			name:   "a depth whose last reservation it releases ahead of another",
			depths: map[bookDepth]int{btcBook: 1, ethBook: 1},
			marks:  topicMarks{request: 29, depths: []bookDepth{btcBook, ethBook}},
		},
		{
			name:   "one request releases the same depth of two symbols",
			depths: map[bookDepth]int{btcBook: 1, ethFiftyBook: 1},
			marks:  topicMarks{request: 30, depths: []bookDepth{btcBook, ethFiftyBook}},
		},
		{
			name:         "the same depth on another stream",
			depths:       map[bookDepth]int{btcBook: 1, linearBook: 1},
			marks:        topicMarks{request: 31, depths: []bookDepth{btcBook}},
			expectDepths: map[bookDepth]int{linearBook: 1},
		},
		{
			name:         "the same depth of another symbol",
			depths:       map[bookDepth]int{btcBook: 1, ethFiftyBook: 1},
			marks:        topicMarks{request: 32, depths: []bookDepth{btcBook}},
			expectDepths: map[bookDepth]int{ethFiftyBook: 1},
		},
		{
			name:          "a book holder recorded as the request releases its depth",
			holders:       map[*subscription.Subscription]topicHolder{btcBookHolder: {conn: spotConn}},
			depths:        map[bookDepth]int{btcBook: 1},
			marks:         topicMarks{request: 33, depths: []bookDepth{btcBook}},
			expectHolders: map[*subscription.Subscription]topicHolder{btcBookHolder: {conn: spotConn}},
		},
		{
			name:          "another request still reserves a newly recorded book",
			holders:       map[*subscription.Subscription]topicHolder{btcBookHolder: {conn: spotConn}},
			depths:        map[bookDepth]int{btcBook: 2},
			marks:         topicMarks{request: 34, depths: []bookDepth{btcBook}},
			expectHolders: map[*subscription.Subscription]topicHolder{btcBookHolder: {conn: spotConn}},
			expectDepths:  map[bookDepth]int{btcBook: 1},
		},
		{
			name:          "the newer request after an intervening mark has cleared",
			holders:       map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{35, 37}}},
			marks:         topicMarks{request: 37, holders: subscription.List{btc}},
			expectHolders: map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{35}}},
		},
		{
			name:          "the second of four requests finishes first",
			holders:       map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{38, 39, 40, 41}}},
			marks:         topicMarks{request: 39, holders: subscription.List{btc}},
			expectHolders: map[*subscription.Subscription]topicHolder{btc: {conn: conn, leaving: []uint64{38, 40, 41}}},
		},
		{
			name:          "a failed unsubscribe of two holders sharing one book topic",
			holders:       map[*subscription.Subscription]topicHolder{defaultBookHolder: {conn: spotConn, leaving: []uint64{42}}, btcBookHolder: {conn: spotConn, leaving: []uint64{42}}},
			depths:        map[bookDepth]int{},
			marks:         topicMarks{request: 42, holders: subscription.List{defaultBookHolder, btcBookHolder}},
			expectHolders: map[*subscription.Subscription]topicHolder{defaultBookHolder: {conn: spotConn}, btcBookHolder: {conn: spotConn}},
		},
		{
			name:          "a failed unsubscribe while another request reserves the book",
			holders:       map[*subscription.Subscription]topicHolder{btcBookHolder: {conn: spotConn, leaving: []uint64{44}}},
			depths:        map[bookDepth]int{btcBook: 1},
			marks:         topicMarks{request: 44, holders: subscription.List{btcBookHolder}},
			expectHolders: map[*subscription.Subscription]topicHolder{btcBookHolder: {conn: spotConn}},
			expectDepths:  map[bookDepth]int{btcBook: 1},
		},
		{
			name:          "a reservation released while the holder is unsubscribing",
			holders:       map[*subscription.Subscription]topicHolder{btcBookHolder: {conn: spotConn, leaving: []uint64{47}}},
			depths:        map[bookDepth]int{btcBook: 1},
			marks:         topicMarks{request: 45, depths: []bookDepth{btcBook}},
			expectHolders: map[*subscription.Subscription]topicHolder{btcBookHolder: {conn: spotConn, leaving: []uint64{47}}},
		},
		{
			name:         "a batch releases two books while a third is reserved",
			depths:       map[bookDepth]int{btcBook: 1, ethBook: 1, solBook: 1},
			marks:        topicMarks{request: 49, depths: []bookDepth{btcBook, ethBook}},
			expectDepths: map[bookDepth]int{solBook: 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			ex.topicHolders, ex.bookDepths = tc.holders, tc.depths
			ex.keepHolders(tc.marks)
			require.Len(t, ex.topicHolders, len(tc.expectHolders), "keepHolders must keep each record")
			for s, expect := range tc.expectHolders {
				require.Contains(t, ex.topicHolders, s, "keepHolders must keep each record")
				assert.Same(t, expect.conn, ex.topicHolders[s].conn, "keepHolders should keep each record's connection")
				assert.ElementsMatch(t, expect.leaving, ex.topicHolders[s].leaving, "keepHolders should clear only the request's own mark")
			}
			assert.Len(t, ex.bookDepths, len(tc.expectDepths), "keepHolders should keep only the reservations the request did not release")
			for d, n := range tc.expectDepths {
				assert.Equalf(t, n, ex.bookDepths[d], "keepHolders should release a depth once each time the request reserved it, on its own stream and symbol, keeping %d of %v", n, d)
			}
		})
	}
}

func TestHoldersLocked(t *testing.T) {
	t.Parallel()
	ex := websocketTestInstance(t)
	conn, other := &FixtureConnection{}, &FixtureConnection{}
	assert.Nil(t, ex.holdersLocked(conn), "holdersLocked should return nothing without records")

	held, gone := spotTicker("BTC"), spotTicker("ETH")
	require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subscription.List{held}), "recordSubscriptions must not error")
	ex.topicMu.Lock()
	assert.Equal(t, subscription.List{held}, ex.holdersLocked(conn), "holdersLocked should return a connection's only recorded subscription")
	ex.topicMu.Unlock()

	// The replaced subscription shares its topic and its scalar key with the one replacing it
	heldElsewhere, goneElsewhere := spotTicker("SOL"), spotTicker("XRP")
	replaced, replacement := spotTicker("ADA"), spotTicker("ADA")
	replaced.Key, replacement.Key = "ada ticker", "ada ticker"
	require.NoError(t, ex.recordSubscriptions(conn, subscribeOperation, subscription.List{gone, replaced}), "recordSubscriptions must not error")
	require.NoError(t, ex.recordSubscriptions(other, subscribeOperation, subscription.List{heldElsewhere, goneElsewhere}), "recordSubscriptions must not error")
	// The manager removes a subscription an equal copy names without changing the stored one's state
	require.NoError(t, ex.Websocket.RemoveSubscriptions(conn, gone.Clone(), goneElsewhere, replaced), "RemoveSubscriptions must not error")
	require.Equal(t, subscription.SubscribedState, gone.State(), "a subscription removed through an equal copy must keep its state")
	require.NoError(t, ex.recordSubscriptions(other, subscribeOperation, subscription.List{replacement}), "recordSubscriptions must not error")
	ex.topicMu.Lock()
	t.Cleanup(ex.topicMu.Unlock)
	assert.Equal(t, subscription.List{held}, ex.holdersLocked(conn), "holdersLocked should return the stored subscriptions recorded on the connection")
	assert.Equal(t, map[*subscription.Subscription]topicHolder{held: {conn: conn}, heldElsewhere: {conn: other}, replacement: {conn: other}}, ex.topicHolders, "holdersLocked should drop the records of subscriptions the manager no longer stores on any connection, those it replaced included")
	assert.ElementsMatch(t, subscription.List{heldElsewhere, replacement}, ex.holdersLocked(other), "holdersLocked should return the stored subscriptions recorded on another connection")
	assert.Nil(t, ex.holdersLocked(&FixtureConnection{}), "holdersLocked should return nothing for a connection without records")

	t.Run("equal holders on two connections", func(t *testing.T) {
		t.Parallel()
		ex, tracked := optionStreamConnection(t, func(testing.TB, []byte, *gws.Conn) error { return nil })
		untracked := &FixtureConnection{}
		held, equal := spotTicker("BTC"), spotTicker("BTC")
		require.NoError(t, ex.recordSubscriptions(tracked, subscribeOperation, subscription.List{held}), "recordSubscriptions must not error")
		require.NoError(t, ex.recordSubscriptions(untracked, subscribeOperation, subscription.List{equal}), "recordSubscriptions must not error")
		ex.topicMu.Lock()
		defer ex.topicMu.Unlock()
		holders := ex.holdersLocked(untracked)
		require.Len(t, holders, 1, "holdersLocked must return the holder recorded on the connection")
		assert.Same(t, equal, holders[0], "holdersLocked should return a stored holder equal to one stored on another connection")
		holders = ex.holdersLocked(tracked)
		require.Len(t, holders, 1, "holdersLocked must return the holder recorded on the connection")
		assert.Same(t, held, holders[0], "holdersLocked should return the stored holder recorded on the connection")
		assert.Len(t, ex.topicHolders, 2, "holdersLocked should keep the records of both stored holders")
	})
}

// matchEveryKey is a custom key whose Match accepts every key, which the websocket manager's store never compares with a
// stored key that is not matchable
type matchEveryKey struct{}

func (matchEveryKey) Match(subscription.MatchableKey) bool { return true }

func (matchEveryKey) GetSubscription() *subscription.Subscription { return nil }

func (matchEveryKey) String() string { return "every key" }

func TestNamesSubscription(t *testing.T) {
	t.Parallel()
	keyed := func(s *subscription.Subscription, key any) *subscription.Subscription {
		s.Key = key
		return s
	}
	ignoringPairs := func(s *subscription.Subscription) *subscription.Subscription {
		return keyed(s, subscription.IgnoringPairsKey{Subscription: s})
	}
	ethTrades, _ := topicKeyed(t, ChannelEventPublicTrade, "publicTrade."+eventTestTargetSymbol)
	sameTopic, _ := topicKeyed(t, ChannelEventPublicTrade, "publicTrade."+eventTestTargetSymbol)
	otherTopic, _ := topicKeyed(t, ChannelEventPublicTrade, "publicTrade."+eventTestRangeSymbol)
	itself := keyed(spotTicker("BTC"), topicKey{})
	stored := spotTicker("BTC")
	for _, tc := range []struct {
		name   string
		s, h   *subscription.Subscription
		expect bool
	}{
		{name: "the holder itself, whatever its key", s: itself, h: itself, expect: true},
		{name: "an equal copy", s: stored.Clone(), h: stored, expect: true},
		{name: "a subscription to another pair", s: spotTicker("ETH"), h: stored, expect: false},
		{name: "an equal scalar key", s: keyed(spotTicker("ETH"), "ticker"), h: keyed(spotTicker("BTC"), "ticker"), expect: true},
		{name: "another scalar key", s: keyed(spotTicker("BTC"), "eth ticker"), h: keyed(spotTicker("BTC"), "btc ticker"), expect: false},
		{name: "a scalar key for a holder with a matchable key", s: keyed(spotTicker("BTC"), "ticker"), h: spotTicker("BTC"), expect: false},
		{name: "a matchable key for a holder with a scalar key", s: spotTicker("BTC"), h: keyed(spotTicker("BTC"), "ticker"), expect: false},
		{name: "a key ignoring pairs for a holder of another pair", s: ignoringPairs(spotTicker("ETH")), h: spotTicker("BTC"), expect: true},
		{name: "an exact key for a holder ignoring pairs", s: spotTicker("ETH"), h: ignoringPairs(spotTicker("BTC")), expect: false},
		{name: "a key ignoring pairs for a holder of another channel", s: ignoringPairs(spotTicker("ETH")), h: &subscription.Subscription{Channel: subscription.AllTradesChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}}, expect: false},
		{name: "a topic key for the same topic", s: sameTopic, h: ethTrades, expect: true},
		{name: "a topic key for another topic", s: otherTopic, h: ethTrades, expect: false},
		{name: "a key matching every key for a holder with a scalar key", s: keyed(spotTicker("BTC"), matchEveryKey{}), h: keyed(spotTicker("BTC"), "ticker"), expect: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expect, namesSubscription(tc.s, tc.h), "namesSubscription should report whether the subscription names the holder")
		})
	}
}

// TestShareTopicsWhileUnsubscribing holds the reply to a topic's last unsubscribe, and checks that a subscribe to the
// topic meanwhile is sent, as the topic is being unsubscribed, that a request on another connection does not wait for
// the reply, and that a holder whose unsubscribe fails holds its topic again
func TestShareTopicsWhileUnsubscribing(t *testing.T) {
	t.Parallel()
	ex := websocketTestInstance(t)
	ticker := func(channel, base string) *subscription.Subscription {
		return &subscription.Subscription{Channel: channel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter(base, "USDT", "")}, QualifiedChannel: "tickers." + base + "USDT"}
	}
	unsubscribing := make(chan struct{}, 1)
	release := make(chan struct{})
	held := &FixtureConnection{reply: func(r any) ([]byte, error) {
		req, ok := r.(*SubscriptionRequest)
		if !ok {
			return nil, errUnexpectedRequest
		}
		if req.Operation == unsubscribeOperation {
			unsubscribing <- struct{}{}
			<-release
		}
		return json.Marshal(&SubscriptionResponse{Success: true, RequestID: req.RequestID, Operation: req.Operation})
	}}
	first := ticker(subscription.TickerChannel, "BTC")
	require.NoError(t, ex.recordSubscriptions(held, subscribeOperation, subscription.List{first}), "recordSubscriptions must not error")
	errs := make(chan error, 1)
	go func() {
		errs <- ex.sendSubscriptions(t.Context(), held, unsubscribeOperation, subscription.List{first})
	}()
	select {
	case <-unsubscribing:
	case <-time.After(time.Minute):
		close(release)
		require.FailNow(t, "the unsubscribe must reach the connection")
	}
	other := &FixtureConnection{reply: func(r any) ([]byte, error) {
		req, ok := r.(*SubscriptionRequest)
		if !ok {
			return nil, errUnexpectedRequest
		}
		return json.Marshal(&SubscriptionResponse{Success: true, RequestID: req.RequestID, Operation: req.Operation})
	}}
	// A request that waited for the held reply would block until go test's timeout, so each is given a minute
	unheld := func(send func() error) error {
		done := make(chan error, 1)
		go func() { done <- send() }()
		select {
		case err := <-done:
			return err
		case <-time.After(time.Minute):
			close(release)
			require.FailNow(t, "a request must not wait for the reply to another request")
			return nil
		}
	}
	assert.NoError(t, unheld(func() error {
		return ex.sendSubscriptions(t.Context(), other, subscribeOperation, subscription.List{ticker(subscription.TickerChannel, "ETH")})
	}), "a request on another connection should not wait for the reply")
	second := ticker(chanPublicTicker, "BTC")
	assert.NoError(t, unheld(func() error {
		return ex.sendSubscriptions(t.Context(), held, subscribeOperation, subscription.List{second})
	}), "a subscribe to a topic being unsubscribed should not error")
	close(release)
	select {
	case err := <-errs:
		require.NoError(t, err, "the unsubscribe must not error once answered")
	case <-time.After(time.Minute):
		require.FailNow(t, "the unsubscribe must be answered")
	}
	operations := make([]string, 0, len(held.sent))
	for _, r := range held.sent {
		req, ok := r.(*SubscriptionRequest)
		require.True(t, ok, "sendSubscriptions must send SubscriptionRequests")
		operations = append(operations, req.Operation+" "+strings.Join(req.Arguments, ","))
	}
	assert.Equal(t, []string{"unsubscribe tickers.BTCUSDT", "subscribe tickers.BTCUSDT"}, operations, "a subscribe to a topic being unsubscribed should be sent")

	// A holder whose unsubscribe fails is still stored, and holds its topic for the next subscription to it
	failing := &FixtureConnection{reply: func(r any) ([]byte, error) {
		req, ok := r.(*SubscriptionRequest)
		if !ok {
			return nil, errUnexpectedRequest
		}
		if req.Operation == unsubscribeOperation {
			return nil, errFixtureSend
		}
		return json.Marshal(&SubscriptionResponse{Success: true, RequestID: req.RequestID, Operation: req.Operation})
	}}
	kept := ticker(subscription.TickerChannel, "SOL")
	require.NoError(t, ex.recordSubscriptions(failing, subscribeOperation, subscription.List{kept}), "recordSubscriptions must not error")
	require.ErrorIs(t, ex.sendSubscriptions(t.Context(), failing, unsubscribeOperation, subscription.List{kept}), errFixtureSend, "sendSubscriptions must return a failed unsubscribe")
	require.NoError(t, ex.sendSubscriptions(t.Context(), failing, subscribeOperation, subscription.List{ticker(chanPublicTicker, "SOL")}), "sendSubscriptions must not error")
	assert.Len(t, failing.sent, 1, "a subscribe to a topic a holder still holds after a failed unsubscribe should not be sent")
	// The option stream's sender does the same
	option := &subscription.Subscription{Channel: chanPublicTrade, Asset: asset.Options, Pairs: currency.Pairs{fixtureOptionPair}, QualifiedChannel: "publicTrade.BTC"}
	require.NoError(t, ex.recordSubscriptions(failing, subscribeOperation, subscription.List{option}), "recordSubscriptions must not error")
	require.ErrorIs(t, ex.sendCommandSubscriptions(t.Context(), failing, unsubscribeOperation, subscription.List{option}), errFixtureSend, "sendCommandSubscriptions must return a failed unsubscribe")
	optionSharer := &subscription.Subscription{Channel: chanPublicTrade, Asset: asset.Options, Pairs: currency.Pairs{currency.NewPairWithDelimiter("BTC", "24SEP27-170000-C-USDT", currency.DashDelimiter)}, QualifiedChannel: "publicTrade.BTC"}
	require.NoError(t, ex.sendCommandSubscriptions(t.Context(), failing, subscribeOperation, subscription.List{optionSharer}), "sendCommandSubscriptions must not error")
	assert.Len(t, failing.sent, 2, "a subscribe to an option topic a holder still holds after a failed unsubscribe should not be sent")

	// A subscription recorded at once that cannot be removed does not stop the rest of the request
	unstored := ticker(chanPublicTicker, "SOL")
	unstored.Channel = "orderbook"
	last := ticker(subscription.TickerChannel, "XRP")
	require.NoError(t, ex.recordSubscriptions(failing, subscribeOperation, subscription.List{last}), "recordSubscriptions must not error")
	sentBefore := len(failing.sent)
	err := ex.sendSubscriptions(t.Context(), failing, unsubscribeOperation, subscription.List{unstored, last})
	require.ErrorIs(t, err, subscription.ErrNotFound, "sendSubscriptions must report a subscription it does not hold")
	require.Len(t, failing.sent, sentBefore+1, "sendSubscriptions must still send the rest of the request")
	req, ok := failing.sent[sentBefore].(*SubscriptionRequest)
	require.True(t, ok, "sendSubscriptions must send a SubscriptionRequest")
	assert.Equal(t, []string{"tickers.XRPUSDT"}, req.Arguments, "sendSubscriptions should send the topic whose last holder it unsubscribes")
}

// TestSharedTopicsOnEveryStream shares a topic on the linear and private streams, which sendSubscriptions also serves
func TestSharedTopicsOnEveryStream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		subs        subscription.List
		subscribe   func(*Exchange) func(context.Context, websocket.Connection, subscription.List) error
		unsubscribe func(*Exchange) func(context.Context, websocket.Connection, subscription.List) error
	}{
		{
			name: "linear",
			subs: subscription.List{
				{Channel: subscription.TickerChannel, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{currency.NewBTCUSDT()}},
				{Channel: chanPublicTicker, Asset: asset.USDTMarginedFutures, Pairs: currency.Pairs{currency.NewBTCUSDT()}},
			},
			subscribe: func(ex *Exchange) func(context.Context, websocket.Connection, subscription.List) error {
				return func(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
					return ex.LinearSubscribe(ctx, conn, asset.USDTMarginedFutures, subs)
				}
			},
			unsubscribe: func(ex *Exchange) func(context.Context, websocket.Connection, subscription.List) error {
				return func(ctx context.Context, conn websocket.Connection, subs subscription.List) error {
					return ex.LinearUnsubscribe(ctx, conn, asset.USDTMarginedFutures, subs)
				}
			},
		},
		{
			// Private topics take no symbol, so subscriptions of different assets can share one
			name: "private",
			subs: subscription.List{
				{Channel: chanOrder, Asset: asset.Spot, Authenticated: true},
				{Channel: chanOrder, Asset: asset.USDTMarginedFutures, Authenticated: true},
			},
			subscribe: func(ex *Exchange) func(context.Context, websocket.Connection, subscription.List) error {
				return ex.authSubscribe
			},
			unsubscribe: func(ex *Exchange) func(context.Context, websocket.Connection, subscription.List) error {
				return ex.authUnsubscribe
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := websocketTestInstance(t)
			conn := &FixtureConnection{reply: func(r any) ([]byte, error) {
				req, ok := r.(*SubscriptionRequest)
				if !ok {
					return nil, errUnexpectedRequest
				}
				return json.Marshal(&SubscriptionResponse{Success: true, RequestID: req.RequestID, Operation: req.Operation})
			}}
			subscribe, unsubscribe := tc.subscribe(ex), tc.unsubscribe(ex)
			for _, s := range tc.subs {
				require.NoError(t, subscribe(t.Context(), conn, subscription.List{s}), "subscribing must not error")
			}
			require.Len(t, conn.sent, 1, "a topic subscriptions share must be subscribed once")
			require.NoError(t, unsubscribe(t.Context(), conn, tc.subs[:1]), "unsubscribing must not error")
			assert.Len(t, conn.sent, 1, "a topic another subscription holds should not be unsubscribed")
			require.NoError(t, unsubscribe(t.Context(), conn, tc.subs[1:]), "unsubscribing the last subscription must not error")
			require.Len(t, conn.sent, 2, "a topic's last subscription must unsubscribe it")
			req, ok := conn.sent[1].(*SubscriptionRequest)
			require.True(t, ok, "unsubscribing must send a SubscriptionRequest")
			assert.Equal(t, unsubscribeOperation, req.Operation, "the last request should unsubscribe")
			assert.Empty(t, ex.Websocket.GetSubscriptions(), "every subscription should be removed")
		})
	}
}

func TestTopicBatches(t *testing.T) {
	t.Parallel()
	a1 := &subscription.Subscription{Channel: "first", QualifiedChannel: "a"}
	b := &subscription.Subscription{Channel: "second", QualifiedChannel: "b"}
	a2 := &subscription.Subscription{Channel: "third", QualifiedChannel: "a"}
	c := &subscription.Subscription{Channel: "fourth", QualifiedChannel: "c"}
	d := &subscription.Subscription{Channel: "fifth", QualifiedChannel: "d"}
	subs := subscription.List{a1, b, a2, c, d}
	assert.Equal(t, []subscription.List{{a1, a2, b}, {c, d}}, topicBatches(subs, 2), "topicBatches should send at most size topics a batch, keeping the subscriptions that share one together")
	assert.Equal(t, []subscription.List{{a1, a2, b, c, d}}, topicBatches(subs, 0), "topicBatches should send every topic in one batch without a size")
	assert.Empty(t, topicBatches(nil, 2), "topicBatches should return no batches for no subscriptions")
}

func TestDedicatedConnectionChannel(t *testing.T) {
	t.Parallel()
	for _, channel := range []string{
		ChannelEventOrderbook, ChannelEventPublicTrade, ChannelEventPosition, ChannelEventExecution, ChannelEventOrder,
		ChannelRFQPublicTrades, ChannelRFQQuotes, ChannelRFQTrades, ChannelRFQInquiries,
		AdvancedEarnDualAssetsOffersChannel, AdvancedEarnSmartLeverageOffersChannel, AdvancedEarnDiscountBuyOffersChannel,
		AdvancedEarnDoubleWinOffersChannel,
	} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			assert.Truef(t, dedicatedConnectionChannel(channel), "dedicatedConnectionChannel should report %s as subscribed on a connection of its own", channel)
		})
	}
	for _, channel := range []string{chanOrderbook, chanRetailPriceImprovementOrderbook, chanPublicTrade, chanPublicTicker, chanKline, subscription.TickerChannel} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			assert.Falsef(t, dedicatedConnectionChannel(channel), "dedicatedConnectionChannel should leave %s to the spot connection", channel)
		})
	}
}

func TestGetSubscriptionTemplate(t *testing.T) {
	t.Parallel()
	tpl, err := e.GetSubscriptionTemplate(nil)
	require.NoError(t, err, "GetSubscriptionTemplate must not error")
	require.NotNil(t, tpl, "GetSubscriptionTemplate must return a template")
	// The context mirrors the one subscription.List.ExpandTemplates executes the template with
	templateContext := func(s *subscription.Subscription) map[string]any {
		return map[string]any{
			"S":              s,
			"AssetPairs":     map[asset.Item]currency.Pairs{asset.Spot: {currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}},
			"PairSeparator":  "|",
			"AssetSeparator": ";",
		}
	}
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		exp  string
	}{
		{name: "ticker", sub: &subscription.Subscription{Channel: subscription.TickerChannel}, exp: "tickers.BTCUSDT|tickers.ETHUSDT|;"},
		{name: "orderbook of 200 levels", sub: &subscription.Subscription{Channel: subscription.OrderbookChannel, Levels: 200}, exp: "orderbook.200.BTCUSDT|orderbook.200.ETHUSDT|;"},
		{name: "orderbook of default levels", sub: &subscription.Subscription{Channel: subscription.OrderbookChannel}, exp: "orderbook.50.BTCUSDT|orderbook.50.ETHUSDT|;"},
		{name: "RPI orderbook", sub: &subscription.Subscription{Channel: chanRetailPriceImprovementOrderbook}, exp: "orderbook.rpi.BTCUSDT|orderbook.rpi.ETHUSDT|;"},
		{name: "all trades", sub: &subscription.Subscription{Channel: subscription.AllTradesChannel}, exp: "publicTrade.BTCUSDT|publicTrade.ETHUSDT|;"},
		{name: "hourly candles", sub: &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.OneHour}, exp: "kline.60.BTCUSDT|kline.60.ETHUSDT|;"},
		{name: "wallet", sub: &subscription.Subscription{Channel: subscription.MyWalletChannel}, exp: ";"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			require.NoErrorf(t, tpl.Execute(&buf, templateContext(tc.sub)), "Execute must not error for %s", tc.sub.Channel)
			assert.Equalf(t, tc.exp, strings.TrimSpace(buf.String()), "GetSubscriptionTemplate should expand %s into one topic per pair", tc.sub.Channel)
		})
	}
	err = tpl.Execute(new(bytes.Buffer), templateContext(&subscription.Subscription{Channel: subscription.CandlesChannel}))
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval, "GetSubscriptionTemplate must refuse a candle subscription without an interval")
}

func TestChannelName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		channel string
		exp     string
	}{
		{channel: subscription.TickerChannel, exp: "tickers"},
		{channel: subscription.OrderbookChannel, exp: "orderbook"},
		{channel: subscription.AllTradesChannel, exp: "publicTrade"},
		{channel: subscription.CandlesChannel, exp: "kline"},
		{channel: subscription.MyOrdersChannel, exp: "order"},
		{channel: subscription.MyWalletChannel, exp: "wallet"},
		{channel: subscription.MyTradesChannel, exp: "execution"},
		{channel: chanRetailPriceImprovementOrderbook, exp: "orderbook.rpi"},
		{channel: "dcp.future", exp: "dcp.future"},
	} {
		t.Run(tc.channel, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, channelName(&subscription.Subscription{Channel: tc.channel}), "channelName should name %s by its Bybit topic", tc.channel)
		})
	}
}

func TestIsSymbolChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		exp  bool
	}{
		{name: chanPublicTicker, exp: true},
		{name: chanOrderbook, exp: true},
		{name: chanRetailPriceImprovementOrderbook, exp: true},
		{name: chanFullOrderbook, exp: true},
		{name: chanPublicTrade, exp: true},
		{name: chanKline, exp: true},
		{name: chanAllLiquidation, exp: true},
		{name: chanPriceLimit, exp: true},
		{name: chanPositions},
		{name: chanExecution},
		{name: chanOrder},
		{name: chanWallet},
		{name: chanInsurancePool},
		{name: chanAutoDeleveragingAlert},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isSymbolChannel(tc.name), "isSymbolChannel should report whether a %s topic names a symbol", tc.name)
		})
	}
}

func TestSymbol(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		pair  currency.Pair
		asset asset.Item
		exp   string
	}{
		{pair: currency.NewBTCUSDT(), asset: asset.Spot, exp: "BTCUSDT"},
		{pair: currency.NewPair(currency.BTC, currency.NewCode("USDT-16OCT26")), asset: asset.USDTMarginedFutures, exp: "BTCUSDT-16OCT26"},
		{pair: currency.NewPair(currency.BTC, currency.PERP), asset: asset.USDCMarginedFutures, exp: "BTCPERP"},
		{pair: currency.NewPair(currency.BTC, currency.NewCode("26DEC25")), asset: asset.USDCMarginedFutures, exp: "BTC-26DEC25"},
		{pair: currency.NewBTCUSD(), asset: asset.CoinMarginedFutures, exp: "BTCUSD"},
		{pair: currency.NewPair(currency.BTC, currency.NewCode("24SEP27-170000-P-USDT")), asset: asset.Options, exp: "BTC-24SEP27-170000-P-USDT"},
	} {
		t.Run(tc.exp, func(t *testing.T) {
			t.Parallel()
			symbol, err := e.symbol(tc.pair, tc.asset)
			require.NoErrorf(t, err, "symbol must not error for %s", tc.asset)
			assert.Equalf(t, tc.exp, symbol, "symbol should name %s as Bybit does", tc.asset)
		})
	}
	_, err := e.symbol(currency.NewBTCUSDT(), asset.Binary)
	require.ErrorIs(t, err, asset.ErrNotSupported, "symbol must error for an unsupported asset")
}

func TestMatchPairAssetFromResponse(t *testing.T) {
	t.Parallel()
	ensureTradablePairs(t)

	noDelim := currency.PairFormat{Uppercase: true}
	for _, tc := range []struct {
		pair          string
		category      string
		expectedAsset asset.Item
		expectedPair  currency.Pair
		err           error
	}{
		{pair: noDelim.Format(spotTradablePair), category: cSpot, expectedAsset: asset.Spot, expectedPair: spotTradablePair},
		{pair: noDelim.Format(usdtMarginedTradablePair), category: cLinear, expectedAsset: asset.USDTMarginedFutures, expectedPair: usdtMarginedTradablePair},
		{pair: noDelim.Format(usdcMarginedTradablePair), category: cLinear, expectedAsset: asset.USDCMarginedFutures, expectedPair: usdcMarginedTradablePair},
		{pair: noDelim.Format(inverseTradablePair), category: cInverse, expectedAsset: asset.CoinMarginedFutures, expectedPair: inverseTradablePair},
		{pair: optionsTradablePair.String(), category: cOption, expectedAsset: asset.Options, expectedPair: optionsTradablePair},
		{pair: optionsTradablePair.String(), category: "silly", err: errUnsupportedCategory, expectedAsset: 0},
		{pair: "bad pair", category: cSpot, err: currency.ErrPairNotFound},
		{pair: "", category: cSpot, err: currency.ErrSymbolStringEmpty},
	} {
		t.Run(fmt.Sprintf("pair: %s, category: %s", tc.pair, tc.category), func(t *testing.T) {
			t.Parallel()
			p, a, err := e.matchPairAssetFromResponse(tc.category, tc.pair)
			require.ErrorIs(t, err, tc.err, "matchPairAssetFromResponse must return the expected error")
			assert.Equal(t, tc.expectedAsset, a, "matchPairAssetFromResponse should return the expected asset")
			assert.True(t, tc.expectedPair.Equal(p), "matchPairAssetFromResponse should return the expected pair")
		})
	}
}

func TestHasPotentialDelimiter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		asset asset.Item
		exp   bool
	}{
		{asset: asset.Options, exp: true},             // BTC-24SEP27-170000-P-USDT
		{asset: asset.USDCMarginedFutures, exp: true}, // BTC-26DEC25
		{asset: asset.Spot},                           // BTCUSDT
		{asset: asset.USDTMarginedFutures},            // BTCUSDT-16OCT26, whose dash belongs to the quote
		{asset: asset.CoinMarginedFutures},            // BTCUSDH26
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, hasPotentialDelimiter(tc.asset), "hasPotentialDelimiter should report whether %s symbols separate base and quote with a dash", tc.asset)
		})
	}
}

func TestStringToInterval(t *testing.T) {
	t.Parallel()
	interval, err := stringToInterval("60")
	require.NoError(t, err, "stringToInterval must not error")
	assert.Equal(t, kline.OneHour, interval, "stringToInterval should parse minutes")
	interval, err = stringToInterval("720")
	require.NoError(t, err, "stringToInterval must not error")
	assert.Equal(t, kline.TwelveHour, interval, "stringToInterval should parse 720 minutes as 12 hours")
	_, err = stringToInterval("2")
	require.ErrorIs(t, err, kline.ErrInvalidInterval, "stringToInterval must reject an interval Bybit does not offer")
}

var errFixtureSend = errors.New("fixture send failure")

// publicConnectionSetup returns an exchange of its own, with subs configured when given, and the connection setup
// newSetup builds for streamURL
func publicConnectionSetup(t *testing.T, newSetup func(*Exchange, *config.Exchange, string) *websocket.ConnectionSetup, streamURL string, subs subscription.List) (*Exchange, *websocket.ConnectionSetup) {
	t.Helper()
	ex := testInstance(t)
	if subs != nil {
		ex.Features.Subscriptions = subs
	}
	setup := newSetup(ex, &config.Exchange{WebsocketResponseCheckTimeout: time.Second, WebsocketResponseMaxLimit: 2 * time.Second}, streamURL)
	require.NotNil(t, setup, "newSetup must return a setup")
	return ex, setup
}

// testPublicConnectionSetup checks what the event and RFQ connection setups share: the values each is built from, its
// heartbeat, and that sub, once configured, subscribes to topic
func testPublicConnectionSetup(t *testing.T, newSetup func(*Exchange, *config.Exchange, string) *websocket.ConnectionSetup, streamURL string, sub *subscription.Subscription, topic string, reply func(testing.TB) func(*SubscriptionRequest) []byte) {
	t.Helper()
	_, setup := publicConnectionSetup(t, newSetup, streamURL, nil)
	assert.Equal(t, streamURL, setup.URL, "the setup should connect to the URL given")
	assert.Equal(t, time.Second, setup.ResponseCheckTimeout, "the setup should use the configured response check timeout")
	assert.Equal(t, 2*time.Second, setup.ResponseMaxLimit, "the setup should use the configured response limit")
	for field, fn := range map[string]any{"Connector": setup.Connector, "GenerateSubscriptions": setup.GenerateSubscriptions, "Subscriber": setup.Subscriber, "Unsubscriber": setup.Unsubscriber, "Handler": setup.Handler} {
		require.NotNilf(t, fn, "the setup must hold %s", field)
	}

	t.Run("connector", func(t *testing.T) {
		t.Parallel()
		_, setup := publicConnectionSetup(t, newSetup, streamURL, nil)
		dialled := &pingConnection{FixtureConnection: &FixtureConnection{}}
		require.NoError(t, setup.Connector(t.Context(), dialled), "Connector must not error")
		assert.Len(t, dialled.handlers, 1, "Connector should start the connection's heartbeat")
		assert.Empty(t, dialled.sent, "Connector should connect without authenticating")
	})

	t.Run("failed dial", func(t *testing.T) {
		t.Parallel()
		_, setup := publicConnectionSetup(t, newSetup, streamURL, nil)
		exp := errors.New("dial error")
		failing := &pingConnection{FixtureConnection: &FixtureConnection{dialError: exp}}
		assert.ErrorIs(t, setup.Connector(t.Context(), failing), exp, "Connector should return the dial error")
		assert.Empty(t, failing.handlers, "Connector should start no heartbeat on a connection it could not dial")
	})

	t.Run("default subscriptions", func(t *testing.T) {
		t.Parallel()
		_, setup := publicConnectionSetup(t, newSetup, streamURL, nil)
		subs, err := setup.GenerateSubscriptions(t.Context())
		require.NoError(t, err, "GenerateSubscriptions must not error")
		assert.Empty(t, subs, "GenerateSubscriptions should generate no subscriptions by default")
	})

	t.Run("configured subscriptions", func(t *testing.T) {
		t.Parallel()
		ex, setup := publicConnectionSetup(t, newSetup, streamURL, subscription.List{sub.Clone()})
		subs, err := setup.GenerateSubscriptions(t.Context())
		require.NoError(t, err, "GenerateSubscriptions must not error")
		require.Equal(t, []string{topic}, subs.QualifiedChannels(), "GenerateSubscriptions must generate the configured topic")
		conn := &topicFixtureConnection{match: websocket.NewMatch(), reply: reply(t), handler: setup.Handler}
		require.NoError(t, setup.Subscriber(t.Context(), conn, subs), "Subscriber must not error")
		stored := ex.Websocket.GetSubscriptions()
		require.Len(t, stored, 1, "Subscriber must store the subscription")
		assert.Same(t, subs[0], stored[0], "Subscriber should store the subscription generated")
		assert.Equal(t, sub.Channel, stored[0].Channel, "Subscriber should store the subscription to the channel configured")
		assert.Equal(t, topic, stored[0].QualifiedChannel, "Subscriber should store the subscription to the topic generated")
		require.NoError(t, setup.Unsubscriber(t.Context(), conn, subs), "Unsubscriber must not error")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "Unsubscriber should remove the subscriptions")
		require.Len(t, conn.sent, 2, "Subscriber and Unsubscriber must each send a request")
		assert.Equal(t, subscribeOperation, conn.sent[0].Operation, "Subscriber should send a subscribe request")
		assert.Equal(t, []string{topic}, conn.sent[0].Arguments, "Subscriber should name the topic generated")
		assert.Equal(t, unsubscribeOperation, conn.sent[1].Operation, "Unsubscriber should send an unsubscribe request")
		assert.Equal(t, []string{topic}, conn.sent[1].Arguments, "Unsubscriber should name the topic generated")
	})
}

// topicFixtureConnection answers subscription requests as a Bybit topic connection does: reply builds the frame the
// server would send, and handler routes it through the connection's match to the request waiting for it, so a request
// whose signature the handler cannot derive fails. Without a handler the reply is returned as is
type topicFixtureConnection struct {
	websocket.Connection
	match   *websocket.Match
	reply   func(*SubscriptionRequest) []byte
	handler func(context.Context, websocket.Connection, []byte) error
	sent    []*SubscriptionRequest
	sendErr error
}

func (c *topicFixtureConnection) SendMessageReturnResponse(ctx context.Context, _ request.EndpointLimit, signature, payload any) ([]byte, error) {
	req, ok := payload.(*SubscriptionRequest)
	if !ok {
		return nil, fmt.Errorf("unexpected payload %T", payload)
	}
	c.sent = append(c.sent, req)
	if c.sendErr != nil {
		return nil, c.sendErr
	}
	if c.handler == nil {
		return c.reply(req), nil
	}
	ch, err := c.match.Set(signature, 1)
	if err != nil {
		return nil, err
	}
	if err := c.handler(ctx, c, c.reply(req)); err != nil {
		c.match.RemoveSignature(signature)
		return nil, err
	}
	select {
	case resp := <-ch:
		return resp, nil
	case <-time.After(time.Second):
		// A reply the handler never routes would otherwise keep the test waiting until go test times it out. A stall
		// can leave the timer and a routed reply both ready, and select picks either, so the reply is looked for again
		select {
		case resp := <-ch:
			return resp, nil
		default:
		}
		c.match.RemoveSignature(signature)
		return nil, fmt.Errorf("%w: %v", websocket.ErrSignatureTimeout, signature)
	}
}

func (c *topicFixtureConnection) RequireMatchWithData(signature any, data []byte) error {
	return c.match.RequireMatchWithData(signature, data)
}

func TestTopicFixtureConnectionSendMessageReturnResponse(t *testing.T) {
	t.Parallel()
	t.Run("unrouted reply", func(t *testing.T) {
		t.Parallel()
		conn := &topicFixtureConnection{match: websocket.NewMatch(), reply: func(*SubscriptionRequest) []byte { return []byte(`{}`) }, handler: func(context.Context, websocket.Connection, []byte) error { return nil }}
		// The fixture's own timeout is under test, so the wait for it is bounded here
		errs := make(chan error, 1)
		go func() {
			_, err := conn.SendMessageReturnResponse(t.Context(), wsSubscriptionEPL, "unrouted", &SubscriptionRequest{})
			errs <- err
		}()
		select {
		case err := <-errs:
			require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "SendMessageReturnResponse must time out waiting for a reply the handler did not route")
		case <-time.After(time.Minute):
			require.FailNow(t, "SendMessageReturnResponse must give up waiting for a reply the handler did not route")
		}
		_, err := conn.match.Set("unrouted", 1)
		assert.NoError(t, err, "SendMessageReturnResponse should give up the signature it timed out on")
	})
}

// commandReply returns a function building the COMMAND_RESP reply to a request; it lists the request's topics in
// reverse, as Bybit does not keep their order, and fails topics containing FAIL
func commandReply(tb testing.TB) func(*SubscriptionRequest) []byte {
	tb.Helper()
	return func(req *SubscriptionRequest) []byte {
		reply := CommandResponse{Success: true, ConnectionID: "dat42tru7geqm1secqg0-1k55h", Type: "COMMAND_RESP", Data: CommandResponseTopics{FailTopics: []string{}, SuccessTopics: []string{}}}
		for _, topic := range slices.Backward(req.Arguments) {
			if strings.Contains(topic, "FAIL") {
				reply.Data.FailTopics = append(reply.Data.FailTopics, topic)
			} else {
				reply.Data.SuccessTopics = append(reply.Data.SuccessTopics, topic)
			}
		}
		b, err := json.Marshal(reply)
		require.NoError(tb, err, "Marshal must not error")
		return b
	}
}

// liveWindowFrames subscribes to topics on a Bybit public stream and returns the frames received within window. Reads
// run in a goroutine, since a read deadline would break the connection
func liveWindowFrames(t *testing.T, streamURL string, topics []string, window time.Duration) [][]byte {
	t.Helper()
	conn, resp, err := gws.DefaultDialer.DialContext(t.Context(), streamURL, nil)
	require.NoError(t, err, "Dial must not error")
	if resp != nil && resp.Body != nil {
		require.NoError(t, resp.Body.Close(), "Closing the handshake body must not error")
	}
	defer conn.Close()
	require.NoError(t, conn.WriteJSON(&SubscriptionRequest{RequestID: "gct-live", Operation: "subscribe", Arguments: topics}), "WriteJSON must not error")
	frames := make(chan []byte)
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			select {
			case frames <- msg:
			case <-done:
				return
			}
		}
	}()
	var got [][]byte
	timeout := time.After(window)
	for {
		select {
		case msg := <-frames:
			got = append(got, msg)
		case <-timeout:
			return got
		}
	}
}

// livePrivateSubscribe authenticates on the private stream and subscribes to topics, returning Bybit's reply to the
// subscription. Reads run in a goroutine, since a read deadline would break the connection
func livePrivateSubscribe(t *testing.T, topics []string) *SubscriptionResponse {
	t.Helper()
	conn, resp, err := gws.DefaultDialer.DialContext(t.Context(), websocketPrivate, nil)
	require.NoError(t, err, "Dial must not error")
	if resp != nil && resp.Body != nil {
		require.NoError(t, resp.Body.Close(), "Closing the handshake body must not error")
	}
	defer conn.Close()
	auth, err := e.GetAuthenticationPayload(t.Context(), "gct-live-auth")
	require.NoError(t, err, "GetAuthenticationPayload must not error")
	require.NoError(t, conn.WriteJSON(auth), "WriteJSON must not error for the authentication")
	require.NoError(t, conn.WriteJSON(&SubscriptionRequest{RequestID: "gct-live-subscribe", Operation: "subscribe", Arguments: topics}), "WriteJSON must not error for the subscription")
	replies := make(chan *SubscriptionResponse)
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var reply SubscriptionResponse
			if json.Unmarshal(msg, &reply) != nil || reply.RequestID != "gct-live-subscribe" {
				continue
			}
			select {
			case replies <- &reply:
			case <-done:
			}
			return
		}
	}()
	select {
	case reply := <-replies:
		return reply
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the private stream must answer the subscription")
	}
	return nil
}

// relayedFrames returns the payloads ex relayed, in order
func relayedFrames(ex *Exchange) []any {
	var got []any
	for len(ex.Websocket.DataHandler.C) > 0 {
		got = append(got, (<-ex.Websocket.DataHandler.C).Data)
	}
	return got
}

func topicKeyed(t *testing.T, channel, topic string) (*subscription.Subscription, topicKey) {
	t.Helper()
	s := topicSubscription(&subscription.Subscription{Channel: channel}, topic)
	require.NotNil(t, s, "topicSubscription must return a subscription")
	key, ok := s.Key.(topicKey)
	require.True(t, ok, "topicSubscription must key the subscription by its topic")
	return s, key
}

func TestTopicKeyGetSubscription(t *testing.T) {
	t.Parallel()
	t.Run("keyed subscription", func(t *testing.T) {
		t.Parallel()
		s, key := topicKeyed(t, ChannelEventPublicTrade, "publicTrade."+eventTestTargetSymbol)
		assert.Same(t, s, key.GetSubscription(), "GetSubscription should return the keyed subscription")
	})

	t.Run("uninitialised key", func(t *testing.T) {
		t.Parallel()
		assert.Nil(t, topicKey{}.GetSubscription(), "GetSubscription should return no subscription for an uninitialised key")
	})
}

func TestTopicKeyString(t *testing.T) {
	t.Parallel()
	t.Run("keyed subscription", func(t *testing.T) {
		t.Parallel()
		_, key := topicKeyed(t, ChannelEventPublicTrade, "publicTrade."+eventTestTargetSymbol)
		assert.Equal(t, "event.publicTrade publicTrade.ETHUSDT-6NOV26-2200-BELOW", key.String(), "String should name the channel and topic")
	})

	t.Run("uninitialised key", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "Uninitialised topicKey", topicKey{}.String(), "String should describe an uninitialised key")
	})
}

func TestTopicKeyMatch(t *testing.T) {
	t.Parallel()
	_, key := topicKeyed(t, ChannelEventPublicTrade, "publicTrade."+eventTestTargetSymbol)
	_, sameTopic := topicKeyed(t, ChannelEventPublicTrade, "publicTrade."+eventTestTargetSymbol)
	_, otherTopic := topicKeyed(t, ChannelEventPublicTrade, "publicTrade."+eventTestRangeSymbol)
	_, otherChannel := topicKeyed(t, ChannelEventOrderbook, "publicTrade."+eventTestTargetSymbol)
	exact := &subscription.Subscription{Channel: ChannelEventPublicTrade, QualifiedChannel: "publicTrade." + eventTestTargetSymbol}
	for _, tc := range []struct {
		name   string
		key    topicKey
		other  subscription.MatchableKey
		expect bool
	}{
		{name: "same channel and topic", key: key, other: sameTopic, expect: true},
		{name: "exact key to the same channel and topic", key: key, other: subscription.ExactKey{Subscription: exact}, expect: true},
		{name: "exact key a subscription is given by default", key: key, other: &subscription.ExactKey{Subscription: exact}, expect: true},
		{name: "another topic", key: key, other: otherTopic},
		{name: "same topic on another channel", key: key, other: otherChannel},
		{name: "nil key", key: key},
		{name: "typed nil key", key: key, other: (*subscription.ExactKey)(nil)},
		{name: "key without a subscription", key: key, other: topicKey{}},
		{name: "exact key without a subscription", key: key, other: &subscription.ExactKey{}},
		{name: "uninitialised key", key: topicKey{}, other: key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expect, tc.key.Match(tc.other), "Match should match only a key to the same channel and topic")
		})
	}

	t.Run("manager store", func(t *testing.T) {
		t.Parallel()
		trade, _ := topicKeyed(t, ChannelEventPublicTrade, "publicTrade."+eventTestTargetSymbol)
		otherTrade, _ := topicKeyed(t, ChannelEventPublicTrade, "publicTrade."+eventTestRangeSymbol)
		book, _ := topicKeyed(t, ChannelEventOrderbook, "publicTrade."+eventTestTargetSymbol)
		duplicate, _ := topicKeyed(t, ChannelEventPublicTrade, "publicTrade."+eventTestTargetSymbol)
		store := subscription.NewStore()
		require.NoError(t, store.Add(trade), "Add must not error")
		require.NoError(t, store.Add(otherTrade), "Add must store a second topic of the same channel")
		require.NoError(t, store.Add(book), "Add must store a subscription to the same topic on another channel")
		assert.ErrorIs(t, store.Add(duplicate), subscription.ErrDuplicate, "Add should reject a second subscription to the same topic")
	})
}

func TestTopicSubscription(t *testing.T) {
	t.Parallel()
	configured := func(levels int) *subscription.Subscription {
		return &subscription.Subscription{
			Enabled:       true,
			Channel:       ChannelEventOrderbook,
			Pairs:         currency.Pairs{currency.NewBTCUSDT()},
			Asset:         asset.Spot,
			Params:        map[string]any{"symbol": eventTestTargetSymbol, "label": "weekly"},
			Interval:      kline.OneHour,
			Levels:        levels,
			Authenticated: true,
		}
	}
	subscribed := func(t *testing.T) *subscription.Subscription {
		t.Helper()
		s := &subscription.Subscription{
			Enabled:          true,
			Channel:          ChannelEventOrderbook,
			Pairs:            currency.Pairs{currency.NewBTCUSDT()},
			Params:           map[string]any{"symbol": eventTestTargetSymbol},
			Levels:           50,
			QualifiedChannel: "orderbook.25." + eventTestRangeSymbol,
		}
		s.SetKey(topicKey{s})
		require.NoError(t, s.SetState(subscription.SubscribedState), "SetState must not error")
		return s
	}
	topic := "orderbook.25." + eventTestTargetSymbol
	for _, tc := range []struct {
		name   string
		source func(*testing.T) *subscription.Subscription
	}{
		{name: "order book with explicit levels", source: func(*testing.T) *subscription.Subscription { return configured(25) }},
		{name: "order book with default levels", source: func(*testing.T) *subscription.Subscription { return configured(0) }},
		{name: "subscribed order book keyed by itself and an earlier topic", source: subscribed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := tc.source(t)
			s := topicSubscription(source, topic)
			require.NotNil(t, s, "topicSubscription must return a subscription")
			require.NotSame(t, source, s, "topicSubscription must return a copy")
			require.Equal(t, tc.source(t), source, "topicSubscription must leave the subscription it copies as it was")
			key, ok := s.Key.(topicKey)
			require.True(t, ok, "topicSubscription must key the copy by its topic")
			assert.Same(t, s, key.Subscription, "topicSubscription should key the copy by the copy itself")
			want := tc.source(t)
			want.Key = s.Key
			want.QualifiedChannel = topic
			assert.Equal(t, want, s, "topicSubscription should copy every field and qualify the copy by its topic")

			source.Params["symbol"] = eventTestRangeSymbol
			source.Pairs[0] = currency.NewBTCUSD()
			assert.Equal(t, want, s, "topicSubscription should give the copy params and pairs of its own")
		})
	}
}

func TestSubscriptionSymbol(t *testing.T) {
	t.Parallel()
	symbol, err := subscriptionSymbol(&subscription.Subscription{Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": eventTestTargetSymbol}})
	require.NoError(t, err, "subscriptionSymbol must not error")
	assert.Equal(t, eventTestTargetSymbol, symbol, "subscriptionSymbol should return the symbol param")
	for _, tc := range []struct {
		name   string
		params map[string]any
	}{
		{name: "no params"},
		{name: "an empty symbol", params: map[string]any{"symbol": ""}},
		{name: "a symbol that is not a string", params: map[string]any{"symbol": 1}},
		{name: "no symbol param", params: map[string]any{"pair": eventTestTargetSymbol}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := subscriptionSymbol(&subscription.Subscription{Channel: ChannelEventPublicTrade, Params: tc.params})
			require.ErrorIsf(t, err, errSubscriptionSymbolMissing, "subscriptionSymbol must refuse params %v", tc.params)
			assert.ErrorContainsf(t, err, ChannelEventPublicTrade, "subscriptionSymbol should name the channel missing a symbol for params %v", tc.params)
		})
	}
}

func TestDisableUnusableSubscriptions(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	symbol := map[string]any{"symbol": eventTestTargetSymbol}
	usable := subscription.List{
		{Enabled: true, Channel: subscription.TickerChannel},
		{Enabled: true, Channel: ChannelEventPublicTrade, Params: symbol},
	}
	unusable := subscription.List{
		{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": 1}},
		{Enabled: true, Channel: ChannelEventOrderbook},
		{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": ""}},
		// The private connection generates its own subscriptions, so a configured authenticated one is never used
		{Enabled: true, Channel: subscription.MyOrdersChannel, Asset: asset.Spot, Authenticated: true},
		{Enabled: true, Channel: ChannelEventPublicTrade, Params: symbol, Authenticated: true},
	}
	ex.Config.Features.Subscriptions = slices.Concat(usable, unusable)
	ex.SetSubscriptionsFromConfig()
	ex.disableUnusableSubscriptions()
	for _, s := range unusable {
		assert.Falsef(t, s.Enabled, "disableUnusableSubscriptions should disable %s with params %v", s.Channel, s.Params)
	}
	for _, s := range usable {
		assert.Truef(t, s.Enabled, "disableUnusableSubscriptions should leave %s with params %v enabled", s.Channel, s.Params)
	}
	assert.Equal(t, usable, ex.Features.Subscriptions, "disableUnusableSubscriptions should leave only the usable subscriptions enabled")

	// With nothing to disable, the enabled subscriptions are left as they are
	ex.Features.Subscriptions = slices.Clone(usable[:1])
	ex.disableUnusableSubscriptions()
	assert.Equal(t, usable[:1], ex.Features.Subscriptions, "disableUnusableSubscriptions should not take the subscriptions from the configuration again when it disables none")

	t.Run("event contract subscription without a symbol", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		ex.Config.Features.Subscriptions = subscription.List{usable[0], {Enabled: true, Channel: ChannelEventOrderbook}}
		ex.SetSubscriptionsFromConfig()
		ex.disableUnusableSubscriptions()
		assert.Equal(t, subscription.List{usable[0]}, ex.Features.Subscriptions, "disableUnusableSubscriptions should leave only the usable subscription enabled")
	})

	t.Run("candle subscriptions at intervals Bybit lacks", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		ex.Config.Features.Subscriptions = subscription.List{
			{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Interval: kline.OneMin},
			{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Interval: kline.TwelveHour},
			{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Interval: kline.OneMonth},
			{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Interval: kline.TenMin, QualifiedChannel: "kline.60.BTCUSDT"}, // A topic that is set needs no interval
			{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, QualifiedChannel: "kline.60.BTCUSDT"},
			{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot, Interval: kline.TenMin},
			{Channel: subscription.CandlesChannel, Asset: asset.Spot, Interval: kline.TenMin},
			{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.Spot, Interval: kline.SevenHour},
			{Enabled: true, Channel: subscription.CandlesChannel, Asset: asset.All},
			{Enabled: true, Channel: chanKline, Asset: asset.Spot, Interval: kline.TenMin},
			{Enabled: true, Channel: chanKline, Asset: asset.All, Interval: kline.TenMin},
			{Enabled: true, Channel: chanKline, Asset: asset.USDTMarginedFutures, Interval: kline.TenMin},
		}
		exp := ex.Config.Features.Subscriptions.Clone()
		kept := exp[:6]
		for _, s := range exp[len(kept):] {
			s.Enabled = false
		}
		ex.SetSubscriptionsFromConfig()
		ex.disableUnusableSubscriptions()
		assert.Equal(t, exp, ex.Config.Features.Subscriptions, "disableUnusableSubscriptions should only disable the candles that Bybit lacks in the configuration")
		assert.Equal(t, kept, ex.Features.Subscriptions, "disableUnusableSubscriptions should leave the others enabled")
	})

	// An authenticated subscription is disabled whether or not the websocket can authenticate, and alone is reason to
	// take the enabled subscriptions from the configuration again
	for _, wsAuth := range []bool{false, true} {
		t.Run(fmt.Sprintf("websocket authentication %t", wsAuth), func(t *testing.T) {
			t.Parallel()
			authEx := testInstance(t)
			authEx.API.AuthenticatedWebsocketSupport = wsAuth
			public := &subscription.Subscription{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot}
			authenticated := &subscription.Subscription{Enabled: true, Channel: ChannelEventPublicTrade, Params: symbol, Authenticated: true}
			authEx.Config.Features.Subscriptions = subscription.List{public, authenticated}
			authEx.SetSubscriptionsFromConfig()
			authEx.disableUnusableSubscriptions()
			assert.Falsef(t, authenticated.Enabled, "disableUnusableSubscriptions should disable an authenticated subscription with websocket authentication %t", wsAuth)
			assert.Equalf(t, subscription.List{public}, authEx.Features.Subscriptions, "disableUnusableSubscriptions should leave only the unauthenticated subscription enabled with websocket authentication %t", wsAuth)
		})
	}
}

func TestNeedsSymbol(t *testing.T) {
	t.Parallel()
	for _, channel := range []string{ChannelEventOrderbook, ChannelEventPublicTrade} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			assert.Truef(t, needsSymbol(channel), "needsSymbol should report that %s needs a symbol", channel)
		})
	}
	for _, channel := range []string{subscription.TickerChannel, ChannelEventOrder, ChannelEventExecution} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			assert.Falsef(t, needsSymbol(channel), "needsSymbol should report that %s needs no symbol", channel)
		})
	}
}

func TestManageCommandSubscriptions(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	bases := []string{"BTC", "ETH", "FAIL", "XRP", "DOGE", "ADA", "LTC", "DOT", "LINK", "TRX", "AVAX"}
	subs := make(subscription.List, len(bases))
	for i, base := range bases {
		symbol := base + "USDT-6NOV26-2200-BELOW"
		subs[i] = topicSubscription(&subscription.Subscription{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": symbol}}, "publicTrade."+symbol)
	}
	// The handler passes each reply to the request awaiting the topics it lists, in any order, so a request waiting on
	// anything else would not be answered
	conn := &topicFixtureConnection{match: websocket.NewMatch(), reply: commandReply(t), handler: ex.wsHandleEventPublicData}
	err := ex.manageCommandSubscriptions(t.Context(), conn, "subscribe", subs)
	require.ErrorIs(t, err, errTopicsRejected, "manageCommandSubscriptions must report the topics Bybit failed")
	assert.ErrorContains(t, err, "subscribe publicTrade.FAILUSDT-6NOV26-2200-BELOW", "manageCommandSubscriptions should name the failed topic")
	require.Len(t, conn.sent, 2, "manageCommandSubscriptions must send ten topics a request")
	assert.ElementsMatch(t, subs[:10].QualifiedChannels(), conn.sent[0].Arguments, "manageCommandSubscriptions should send the first ten topics together")
	assert.Equal(t, []string{"publicTrade.AVAXUSDT-6NOV26-2200-BELOW"}, conn.sent[1].Arguments, "manageCommandSubscriptions should send the rest in another request")
	for i, s := range subs {
		if i == 2 {
			assert.Nil(t, ex.Websocket.GetSubscription(s), "manageCommandSubscriptions should not store a failed topic")
			continue
		}
		stored := ex.Websocket.GetSubscription(s)
		require.NotNilf(t, stored, "manageCommandSubscriptions must store topic %s", s.QualifiedChannel)
		assert.Equalf(t, subscription.SubscribedState, stored.State(), "manageCommandSubscriptions should mark topic %s subscribed", s.QualifiedChannel)
	}

	conn.sent = nil
	require.NoError(t, ex.manageCommandSubscriptions(t.Context(), conn, "unsubscribe", subs[:2]), "manageCommandSubscriptions must not error when unsubscribing")
	require.Len(t, conn.sent, 1, "manageCommandSubscriptions must send one unsubscribe request")
	assert.Equal(t, "unsubscribe", conn.sent[0].Operation, "manageCommandSubscriptions should send the operation")
	for _, s := range subs[:2] {
		assert.Nilf(t, ex.Websocket.GetSubscription(s), "manageCommandSubscriptions should remove topic %s", s.QualifiedChannel)
	}

	conn.reply = func(req *SubscriptionRequest) []byte {
		b, err := json.Marshal(&CommandResponse{ConnectionID: "dat42tru7geqm1secqg0-1k55h", Type: "COMMAND_RESP", Data: CommandResponseTopics{FailTopics: []string{}, SuccessTopics: req.Arguments}})
		require.NoError(t, err, "Marshal must not error")
		return b
	}
	err = ex.manageCommandSubscriptions(t.Context(), conn, "subscribe", subs[:2])
	require.ErrorIs(t, err, errTopicsRejected, "manageCommandSubscriptions must fail every topic of an unsuccessful reply")
	for _, s := range subs[:2] {
		assert.ErrorContainsf(t, err, s.QualifiedChannel, "manageCommandSubscriptions should name failed topic %s", s.QualifiedChannel)
		assert.Nilf(t, ex.Websocket.GetSubscription(s), "manageCommandSubscriptions should not store failed topic %s", s.QualifiedChannel)
	}

	conn.sendErr = errFixtureSend
	conn.sent = nil
	err = ex.manageCommandSubscriptions(t.Context(), conn, "subscribe", subs[:2])
	require.ErrorIs(t, err, errFixtureSend, "manageCommandSubscriptions must return a failed send")
	assert.ErrorContains(t, err, "subscribe publicTrade.BTCUSDT-6NOV26-2200-BELOW, publicTrade.ETHUSDT-6NOV26-2200-BELOW", "manageCommandSubscriptions should name the topics it could not send")
	assert.Nil(t, ex.Websocket.GetSubscription(subs[0]), "manageCommandSubscriptions should not store a topic it could not send")

	nullReply := &topicFixtureConnection{match: websocket.NewMatch(), reply: func(*SubscriptionRequest) []byte { return []byte(`null`) }}
	require.ErrorIs(t, ex.manageCommandSubscriptions(t.Context(), nullReply, "subscribe", subs[:2]), errTopicsRejected, "manageCommandSubscriptions must fail every topic of a null reply")
	unrouted := &topicFixtureConnection{match: websocket.NewMatch(), reply: func(*SubscriptionRequest) []byte { return []byte(`{"success":`) }}
	require.Error(t, ex.manageCommandSubscriptions(t.Context(), unrouted, "subscribe", subs[:2]), "manageCommandSubscriptions must error for a reply that does not decode")
	assert.Nil(t, ex.Websocket.GetSubscription(subs[0]), "manageCommandSubscriptions should not store a topic whose reply does not decode")
	// Bybit lists a topic once in its reply however often a request names it, as an event orderbook's default depth and
	// an explicit 25 levels do
	ethBook := func(levels int) *subscription.Subscription {
		return topicSubscription(&subscription.Subscription{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": eventTestTargetSymbol}, Levels: levels}, "orderbook.25."+eventTestTargetSymbol)
	}
	once := &topicFixtureConnection{match: websocket.NewMatch(), handler: ex.wsHandleEventPublicData, reply: func(req *SubscriptionRequest) []byte {
		b, err := json.Marshal(&CommandResponse{Success: true, ConnectionID: "dat42tru7geqm1secqg0-1k55h", Type: "COMMAND_RESP", Data: CommandResponseTopics{FailTopics: []string{}, SuccessTopics: slices.Compact(slices.Sorted(slices.Values(req.Arguments)))}})
		require.NoError(t, err, "Marshal must not error")
		return b
	}}
	repeated := subscription.List{ethBook(0), ethBook(25)}
	err = ex.manageCommandSubscriptions(t.Context(), once, "subscribe", repeated)
	require.ErrorIs(t, err, subscription.ErrDuplicate, "manageCommandSubscriptions must report the repeated subscription as a duplicate")
	require.Len(t, once.sent, 1, "manageCommandSubscriptions must send one request")
	assert.Equal(t, []string{"orderbook.25." + eventTestTargetSymbol}, once.sent[0].Arguments, "manageCommandSubscriptions should name a repeated topic once")
	assert.NotNil(t, ex.Websocket.GetSubscription(repeated[0]), "manageCommandSubscriptions should store a topic its batch names twice")
	t.Run("repeated topics", func(t *testing.T) {
		t.Parallel()
		// B is this orderbook, first at its default depth and then at 25 levels, E this orderbook at 25 levels, C another
		// contract's orderbook, T this contract's trades and each other letter another contract's trades, so that the
		// batches repeat topics together and apart, at either end and in the middle of the sorted topics, three times
		// over, with either depth first, in a full batch alone and followed by another, and with the repeated topic or
		// another rejected
		subscriptionFor := func(letter rune, repeated bool) *subscription.Subscription {
			switch letter {
			case 'B':
				if repeated {
					return ethBook(25)
				}
				return ethBook(0)
			case 'E':
				return ethBook(25)
			case 'C':
				return topicSubscription(&subscription.Subscription{Enabled: true, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": eventTestRangeSymbol}, Levels: 25}, "orderbook.25."+eventTestRangeSymbol)
			}
			symbol := eventTestTargetSymbol
			if letter != 'T' {
				symbol = string(letter) + "USDT-6NOV26-2200-BELOW"
			}
			return topicSubscription(&subscription.Subscription{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": symbol}}, "publicTrade."+symbol)
		}
		// causes counts the errors err joins that wrap no other, one for each failure it reports
		causes := func(err error) map[error]int {
			n := make(map[error]int)
			for pending := []error{err}; len(pending) != 0; {
				e := pending[len(pending)-1]
				pending = pending[:len(pending)-1]
				switch e := e.(type) {
				case interface{ Unwrap() error }:
					pending = append(pending, e.Unwrap())
				case interface{ Unwrap() []error }:
					pending = append(pending, e.Unwrap()...)
				default:
					n[e]++
				}
			}
			return n
		}
		for _, tc := range []struct {
			batch    string
			rejected rune
		}{
			{batch: "BB"},
			{batch: "TT"},
			{batch: "BTB"},
			{batch: "TBT"},
			{batch: "BBT"},
			{batch: "BTBB"},
			{batch: "BTBT"},
			{batch: "BTBX"},
			{batch: "BTXT"},
			{batch: "BCB"},
			{batch: "ETB"},
			{batch: "BTXYZUVWQB"},
			{batch: "BTXYZUVWQBF"},
			{batch: "BTB", rejected: 'B'},
			{batch: "BTB", rejected: 'T'},
		} {
			name := tc.batch
			if tc.rejected != 0 {
				name += " rejecting " + string(tc.rejected)
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := testInstance(t)
				var rejected string
				if tc.rejected != 0 {
					rejected = subscriptionFor(tc.rejected, false).QualifiedChannel
				}
				var sent []*SubscriptionRequest
				conn := &topicFixtureConnection{match: websocket.NewMatch(), handler: ex.wsHandleEventPublicData, reply: func(req *SubscriptionRequest) []byte {
					// Each request is copied as it is sent, as the caller may change it once it has the reply
					sent = append(sent, &SubscriptionRequest{Operation: req.Operation, Arguments: slices.Clone(req.Arguments)})
					data := CommandResponseTopics{SuccessTopics: []string{}, FailTopics: []string{}}
					for _, topic := range slices.Compact(slices.Sorted(slices.Values(req.Arguments))) {
						if topic == rejected {
							data.FailTopics = append(data.FailTopics, topic)
						} else {
							data.SuccessTopics = append(data.SuccessTopics, topic)
						}
					}
					b, err := json.Marshal(&CommandResponse{Success: true, ConnectionID: "dat42tru7geqm1secqg0-1k55h", Type: "COMMAND_RESP", Data: data})
					require.NoError(t, err, "Marshal must not error")
					return b
				}}
				subs := make(subscription.List, len(tc.batch))
				first := make(map[string]*subscription.Subscription)
				keys := make(map[string]*subscription.Subscription)
				var topics []string
				var repeats int
				for i, letter := range tc.batch {
					subs[i] = subscriptionFor(letter, strings.ContainsRune(tc.batch[:i], letter))
					topic := subs[i].QualifiedChannel
					switch {
					case first[topic] == nil:
						first[topic] = subs[i]
						keys[topic] = topicSubscription(subs[i], topic)
						topics = append(topics, topic)
					case topic != rejected:
						repeats++
					}
				}
				before := subs.Clone()
				for _, step := range []struct {
					operation string
					state     subscription.State
					repeatErr error
				}{
					{operation: "subscribe", state: subscription.SubscribedState, repeatErr: subscription.ErrDuplicate},
					{operation: "unsubscribe", state: subscription.UnsubscribedState, repeatErr: subscription.ErrNotFound},
				} {
					sent = nil
					err := ex.manageCommandSubscriptions(t.Context(), conn, step.operation, subs)
					want := make(map[error]int)
					if repeats != 0 {
						want[step.repeatErr] = repeats
						assert.ErrorIsf(t, err, step.repeatErr, "manageCommandSubscriptions should report a repeat when it %ss", step.operation)
					}
					if rejected != "" {
						want[errTopicsRejected] = 1
						assert.ErrorIsf(t, err, errTopicsRejected, "manageCommandSubscriptions should report the rejection when it %ss", step.operation)
					}
					assert.Equalf(t, want, causes(err), "manageCommandSubscriptions should report each repeat and any rejection, and nothing else, when it %ss", step.operation)
					var arguments []string
					for _, req := range sent {
						assert.Equalf(t, step.operation, req.Operation, "manageCommandSubscriptions should send %s requests", step.operation)
						arguments = append(arguments, req.Arguments...)
					}
					assert.ElementsMatchf(t, topics, arguments, "manageCommandSubscriptions should %s each topic once", step.operation)
					for i, s := range subs {
						state := step.state
						if s.QualifiedChannel == rejected {
							state = subscription.InactiveState
						}
						assert.Equalf(t, state, s.State(), "manageCommandSubscriptions should leave subscription %d in the expected state when it %ss", i, step.operation)
						assert.Equalf(t, before[i].QualifiedChannel, s.QualifiedChannel, "manageCommandSubscriptions should keep the topic of subscription %d when it %ss", i, step.operation)
						assert.Equalf(t, before[i].Levels, s.Levels, "manageCommandSubscriptions should keep the depth of subscription %d when it %ss", i, step.operation)
						assert.Equalf(t, before[i].Params, s.Params, "manageCommandSubscriptions should keep the parameters of subscription %d when it %ss", i, step.operation)
					}
					var stored int
					for _, topic := range topics {
						if step.operation == "subscribe" && topic != rejected {
							stored++
							assert.Samef(t, first[topic], ex.Websocket.GetSubscription(keys[topic]), "manageCommandSubscriptions should store the first subscription to %s", topic)
						} else {
							assert.Nilf(t, ex.Websocket.GetSubscription(keys[topic]), "manageCommandSubscriptions should not hold %s after it %ss", topic, step.operation)
						}
					}
					assert.Lenf(t, ex.Websocket.GetSubscriptions(), stored, "manageCommandSubscriptions should hold nothing else after it %ss", step.operation)
				}
			})
		}
	})

	eventTrades := func(t *testing.T, symbols []string) subscription.List {
		t.Helper()
		subs := make(subscription.List, len(symbols))
		for i, symbol := range symbols {
			subs[i] = topicSubscription(&subscription.Subscription{Enabled: true, Channel: ChannelEventPublicTrade, Params: map[string]any{"symbol": symbol}}, "publicTrade."+symbol)
			require.NotNilf(t, subs[i], "topicSubscription must return a subscription for %s", symbol)
		}
		return subs
	}
	for _, failure := range []struct {
		name  string
		reply func(*testing.T) func(*SubscriptionRequest) []byte
		// routed replies reach the request through the connection's handler, as Bybit's do; a reply that does not
		// decode cannot be routed, so the fixture returns it as is
		routed bool
	}{
		{name: "unsuccessful reply", routed: true, reply: func(t *testing.T) func(*SubscriptionRequest) []byte {
			t.Helper()
			return func(req *SubscriptionRequest) []byte {
				b, err := json.Marshal(&CommandResponse{ConnectionID: "dat42tru7geqm1secqg0-1k55h", Type: "COMMAND_RESP", Data: CommandResponseTopics{FailTopics: []string{}, SuccessTopics: req.Arguments}})
				require.NoError(t, err, "Marshal must not error")
				return b
			}
		}},
		{name: "reply that does not decode", reply: func(*testing.T) func(*SubscriptionRequest) []byte {
			return func(*SubscriptionRequest) []byte { return []byte(`{"success":`) }
		}},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			for _, lifecycle := range subscriptionLifecycles {
				t.Run(lifecycle.name, func(t *testing.T) {
					t.Parallel()
					for _, size := range []struct {
						name    string
						symbols []string
					}{
						{name: "one topic", symbols: []string{eventTestTargetSymbol}},
						{name: "two topics", symbols: []string{eventTestRangeSymbol, eventTestTargetSymbol}},
					} {
						t.Run(size.name, func(t *testing.T) {
							t.Parallel()
							ex := testInstance(t)
							subs := eventTrades(t, size.symbols)
							conn := &topicFixtureConnection{match: websocket.NewMatch(), reply: failure.reply(t)}
							if failure.routed {
								conn.handler = ex.wsHandleEventPublicData
							}
							lifecycle.prepare(t, ex, conn, subs)
							before := recordBatch(subs)
							err := ex.manageCommandSubscriptions(t.Context(), conn, lifecycle.operation, subs)
							assertBatchFailed(t, ex, err, lifecycle, subs, before)
							if failure.routed {
								assert.ErrorIs(t, err, errTopicsRejected, "manageCommandSubscriptions should report the topics of an unsuccessful reply as rejected")
							} else {
								assertDecodeErrorKept(t, err, json.Unmarshal([]byte(`{"success":`), new(*CommandResponse)))
							}
						})
					}
				})
			}
		})
	}

	t.Run("reply that does not decode before a valid one", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		subs := eventTrades(t, []string{
			"BTCUSDT-6NOV26-2200-BELOW", "ETHUSDT-6NOV26-2200-BELOW", "SOLUSDT-6NOV26-2200-BELOW", "XRPUSDT-6NOV26-2200-BELOW",
			"DOGEUSDT-6NOV26-2200-BELOW", "ADAUSDT-6NOV26-2200-BELOW", "LTCUSDT-6NOV26-2200-BELOW", "DOTUSDT-6NOV26-2200-BELOW",
			"LINKUSDT-6NOV26-2200-BELOW", "TRXUSDT-6NOV26-2200-BELOW", "AVAXUSDT-6NOV26-2200-BELOW",
		})
		var replies int
		conn := &topicFixtureConnection{match: websocket.NewMatch(), reply: func(req *SubscriptionRequest) []byte {
			replies++
			if replies == 1 {
				return []byte(`{"success":`)
			}
			b, err := json.Marshal(&CommandResponse{Success: true, ConnectionID: "dat42tru7geqm1secqg0-1k55h", Type: "COMMAND_RESP", Data: CommandResponseTopics{FailTopics: []string{}, SuccessTopics: req.Arguments}})
			require.NoError(t, err, "Marshal must not error")
			return b
		}}
		before := recordBatch(subs)
		err := ex.manageCommandSubscriptions(t.Context(), conn, "subscribe", subs)
		assert.Equal(t, before.topics[10:], ex.Websocket.GetSubscriptions().QualifiedChannels(), "manageCommandSubscriptions should store only the topic of the request after one whose reply does not decode")
		assert.Equal(t, subscription.SubscribedState, subs[10].State(), "manageCommandSubscriptions should mark that topic subscribed")
		assertBatchFailed(t, ex, err, subscriptionLifecycle{operation: "subscribe"}, subs[:10], batchState{topics: before.topics[:10], states: before.states[:10]})
		assert.NotRegexp(t, wholeName(before.topics[10]), err.Error(), "manageCommandSubscriptions should not name the stored topic as failed")
		assertDecodeErrorKept(t, err, json.Unmarshal([]byte(`{"success":`), new(*CommandResponse)))
		require.Len(t, conn.sent, 2, "manageCommandSubscriptions must send the request after one whose reply does not decode")
		assert.Equal(t, "subscribe", conn.sent[1].Operation, "manageCommandSubscriptions should send the operation in that request")
		assert.Equal(t, before.topics[10:], conn.sent[1].Arguments, "manageCommandSubscriptions should send that batch's topic")
	})

	t.Run("requests failing in turn", func(t *testing.T) {
		t.Parallel()
		requireFailedRequestsReported(t, failingRequestManager{
			manage:           (*Exchange).manageCommandSubscriptions,
			steps:            slices.Concat(replySteps, []string{"partly failed reply"}),
			batch:            10,
			newSubscriptions: numberedTopics(ChannelEventPublicTrade, "publicTrade.BTCUSDT-6NOV26-2200-BELOW"),
			causes:           map[string][]error{"failed send": {errFixtureSend}, "timed-out send": {context.DeadlineExceeded}, "null reply": {errTopicsRejected}, "rejected reply": {errTopicsRejected}, "partly failed reply": {errTopicsRejected}},
			decodeErr:        json.Unmarshal([]byte(`{"success":`), new(*CommandResponse)),
		})
	})
}

// subscriptionLifecycle is a state a request can find a batch of subscriptions in: prepare puts the batch in it, and
// stored says whether that leaves the batch stored
type subscriptionLifecycle struct {
	name      string
	operation string
	stored    bool
	prepare   func(*testing.T, *Exchange, websocket.Connection, subscription.List)
}

// subscriptionLifecycles are the states a batch of subscriptions can be in when a request for it fails: never
// subscribed, subscribed and then unsubscribed, subscribed, or being resubscribed, which unsubscribes them first
var subscriptionLifecycles = []subscriptionLifecycle{
	{name: "subscribe", operation: "subscribe", prepare: func(*testing.T, *Exchange, websocket.Connection, subscription.List) {}},
	{name: "subscribe again after unsubscribing", operation: "subscribe", prepare: func(t *testing.T, ex *Exchange, conn websocket.Connection, subs subscription.List) {
		t.Helper()
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, ex.Websocket.RemoveSubscriptions(conn, subs...), "RemoveSubscriptions must not error")
	}},
	{name: "unsubscribe", operation: "unsubscribe", stored: true, prepare: func(t *testing.T, ex *Exchange, conn websocket.Connection, subs subscription.List) {
		t.Helper()
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
	}},
	{name: "unsubscribe while resubscribing", operation: "unsubscribe", stored: true, prepare: func(t *testing.T, ex *Exchange, conn websocket.Connection, subs subscription.List) {
		t.Helper()
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, subs.SetStates(subscription.ResubscribingState), "SetStates must not error")
	}},
}

// batchState holds the topic and state of each subscription of a batch
type batchState struct {
	topics []string
	states []subscription.State
}

// recordBatch returns the topic and state of each subscription before a request, so that checks after a failed
// request do not take them from subscriptions it may have changed
func recordBatch(subs subscription.List) batchState {
	b := batchState{topics: make([]string, len(subs)), states: make([]subscription.State, len(subs))}
	for i, s := range subs {
		b.topics[i], b.states[i] = s.QualifiedChannel, s.State()
	}
	return b
}

// assertBatchFailed checks that a failed request left the batch's subscriptions with the topics and states they had,
// stored as they were, and that err names the operation and every topic of the batch in full
func assertBatchFailed(t *testing.T, ex *Exchange, err error, lifecycle subscriptionLifecycle, subs subscription.List, before batchState) {
	t.Helper()
	for i, s := range subs {
		assert.Equalf(t, before.topics[i], s.QualifiedChannel, "topic %s should keep its topic", before.topics[i])
		assert.Equalf(t, before.states[i], s.State(), "topic %s should keep its state", before.topics[i])
		stored := ex.Websocket.GetSubscription(topicSubscription(&subscription.Subscription{Channel: s.Channel}, before.topics[i]))
		if lifecycle.stored {
			assert.Samef(t, s, stored, "topic %s should stay stored", before.topics[i])
		} else {
			assert.Nilf(t, stored, "topic %s should not be stored", before.topics[i])
		}
	}
	require.Error(t, err, "the request must error")
	assert.Regexpf(t, wholeName(lifecycle.operation), err.Error(), "the error should name the operation %s", lifecycle.operation)
	for _, topic := range before.topics {
		assert.Regexpf(t, wholeName(topic), err.Error(), "the error should name topic %s", topic)
	}
}

// wholeName matches name where no letter, digit, underscore, dot or dash adjoins it, so that subscribe is not found
// in unsubscribe, nor a topic in a longer one it begins
func wholeName(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[^\w.-])` + regexp.QuoteMeta(name) + `(?:$|[^\w.-])`)
}

// assertDecodeErrorKept checks that err holds decodeErr, matched by type and text, as each JSON backend returns its
// own type for a reply that does not decode
func assertDecodeErrorKept(t *testing.T, err, decodeErr error) {
	t.Helper()
	require.Error(t, decodeErr, "Unmarshal must error for a reply that does not decode")
	assert.Truef(t, holdsError(err, decodeErr), "the error should hold the decode error %q", decodeErr)
}

// holdsError reports whether err or an error it wraps has the type and text of want, looking past a wrapped error of
// that type with other text, which would stop errors.As, and past a nil pointer, whose Error method may panic
func holdsError(err, want error) bool {
	pending := []error{err}
	for steps := 0; len(pending) != 0 && steps < 100; steps++ {
		e := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if v := reflect.ValueOf(e); !v.IsValid() || v.Kind() == reflect.Pointer && v.IsNil() {
			continue
		}
		if reflect.TypeOf(e) == reflect.TypeOf(want) && e.Error() == want.Error() {
			return true
		}
		switch e := e.(type) {
		case interface{ Unwrap() error }:
			pending = append(pending, e.Unwrap())
		case interface{ Unwrap() []error }:
			pending = append(pending, e.Unwrap()...)
		}
	}
	return false
}

// stepConnection answers each subscription request with the next of its steps and records the request's operation and
// topics, so that a call's requests can fail in turn and each be checked for what it carried
type stepConnection struct {
	websocket.Connection
	steps        []string
	operations   []string
	topics       [][]string
	failedTopics []string
}

func (c *stepConnection) SendMessageReturnResponse(_ context.Context, _ request.EndpointLimit, _, payload any) ([]byte, error) {
	var operation string
	var arguments []string
	switch req := payload.(type) {
	case *SubscriptionRequest:
		operation, arguments = req.Operation, req.Arguments
	case *AdvancedEarnSubscriptionRequest:
		operation, arguments = req.Operation, req.Arguments
	default:
		return nil, errUnexpectedRequest
	}
	c.operations, c.topics = append(c.operations, operation), append(c.topics, slices.Clone(arguments))
	if len(c.topics) > len(c.steps) || len(arguments) == 0 {
		return nil, errUnexpectedRequest
	}
	switch c.steps[len(c.topics)-1] {
	case "failed send":
		return nil, errFixtureSend
	case "timed-out send":
		return nil, context.DeadlineExceeded
	case "undecodable reply":
		return []byte(`{"success":`), nil
	case "null reply":
		return []byte(`null`), nil
	case "rejected reply":
		return []byte(`{"success":false,"ret_msg":"Params Error"}`), nil
	case "accepted reply":
		return []byte(`{"success":true}`), nil
	case "partly failed reply":
		c.failedTopics = append(c.failedTopics, arguments[0])
		return json.Marshal(&CommandResponse{Success: true, Data: CommandResponseTopics{FailTopics: arguments[:1], SuccessTopics: arguments[1:]}})
	}
	return nil, errUnexpectedRequest
}

// replySteps are the steps a stepConnection takes for every manager's requests; it can also fail the first topic of a
// command request's reply, as only the command manager reads the topics a reply fails
var replySteps = []string{"failed send", "timed-out send", "undecodable reply", "null reply", "rejected reply", "accepted reply"}

// failingRequestSequences returns the steps of calls whose requests fail in turn: every pair of steps but two accepted
// replies, so that each kind of failure is followed by every kind of reply and an accepted request by each failure, and
// two calls of three requests, so that a manager is seen to carry on past a second failure
func failingRequestSequences(steps []string) [][]string {
	var sequences [][]string
	for _, first := range steps {
		for _, second := range steps {
			if first != "accepted reply" || second != "accepted reply" {
				sequences = append(sequences, []string{first, second})
			}
		}
	}
	return append(sequences, []string{"failed send", "failed send", "accepted reply"}, []string{"failed send", "failed send", "failed send"})
}

// failingRequestManager holds what differs between the managers requireFailedRequestsReported checks: how many topics
// a request carries, the subscriptions to call them with and the errors their failures wrap
type failingRequestManager struct {
	manage func(*Exchange, context.Context, websocket.Connection, string, subscription.List) error
	steps  []string
	// batch is the most topics a request carries
	batch int
	// newSubscriptions returns n subscriptions, copies of them to look them up in the store by the keys they have before
	// a call, and their topics
	newSubscriptions func(n int) (subs, keys subscription.List, topics []string)
	// causes are the errors a failure at each step must leave in the call's error
	causes    map[string][]error
	decodeErr error
}

// requireFailedRequestsReported runs m.manage to subscribe and to unsubscribe through each of failingRequestSequences,
// with a last request of two topics where a request carries more, so that batching at another size or cutting a request
// short changes the requests sent. It checks that each request the connection records carries the call's operation and
// its own topics, that the error names the operation and each failed topic in full, but no accepted one, and holds each
// kind of cause expected, that each topic keeps its channel, that a failed topic keeps its state and stays stored, or
// unstored, as it was while an accepted one is stored and subscribed, or removed and unsubscribed, and that the store
// holds nothing else
func requireFailedRequestsReported(t *testing.T, m failingRequestManager) {
	t.Helper()
	for _, operations := range [][2]string{{"subscribe", "unsubscribe"}, {"unsubscribe", "subscribe"}} {
		operation, other := operations[0], operations[1]
		for _, steps := range failingRequestSequences(m.steps) {
			t.Run(operation+": "+strings.Join(steps, ", then "), func(t *testing.T) {
				t.Parallel()
				ex := websocketTestInstance(t)
				count := (len(steps)-1)*m.batch + min(2, m.batch)
				subs, keys, topics := m.newSubscriptions(count)
				conn := &stepConnection{steps: steps}
				if operation == "unsubscribe" {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
				}
				before := recordBatch(subs)
				err := m.manage(ex, t.Context(), conn, operation, subs)
				require.Error(t, err, "a call with a failed request must error")
				require.Len(t, conn.topics, len(steps), "every request must be sent")
				assert.Regexpf(t, wholeName(operation), err.Error(), "the error should name the operation %s", operation)
				assert.NotRegexpf(t, wholeName(other), err.Error(), "the error should not name the operation %s", other)
				var held int
				for i, step := range steps {
					first, last := i*m.batch, min((i+1)*m.batch, count)
					assert.Equalf(t, operation, conn.operations[i], "request %d should carry the operation", i)
					assert.ElementsMatchf(t, topics[first:last], conn.topics[i], "request %d should carry its own topics", i)
					for _, cause := range m.causes[step] {
						assert.ErrorIsf(t, err, cause, "the error should hold the cause of request %d, %v", i, cause)
					}
					if step == "undecodable reply" {
						assertDecodeErrorKept(t, err, m.decodeErr)
					}
					for j := first; j < last; j++ {
						s, stored := subs[j], ex.Websocket.GetSubscription(keys[j])
						assert.Equalf(t, keys[j].Channel, s.Channel, "topic %s should keep its channel", topics[j])
						if step == "accepted reply" || step == "partly failed reply" && !slices.Contains(conn.failedTopics, topics[j]) {
							assert.NotRegexpf(t, wholeName(topics[j]), err.Error(), "the error should not name accepted topic %s", topics[j])
							if operation == "unsubscribe" {
								assert.Nilf(t, stored, "accepted topic %s should be removed", topics[j])
								assert.Equalf(t, subscription.UnsubscribedState, s.State(), "accepted topic %s should be unsubscribed", topics[j])
							} else {
								assert.Samef(t, s, stored, "accepted topic %s should be stored", topics[j])
								assert.Equalf(t, subscription.SubscribedState, s.State(), "accepted topic %s should be subscribed", topics[j])
								held++
							}
							continue
						}
						assert.Regexpf(t, wholeName(topics[j]), err.Error(), "the error should name failed topic %s", topics[j])
						assert.Equalf(t, before.states[j], s.State(), "failed topic %s should keep its state", topics[j])
						if operation == "unsubscribe" {
							assert.Samef(t, s, stored, "failed topic %s should stay stored", topics[j])
							held++
						} else {
							assert.Nilf(t, stored, "failed topic %s should not be stored", topics[j])
						}
					}
				}
				assert.Len(t, ex.Websocket.GetSubscriptions(), held, "the store should hold only the topics left subscribed")
			})
		}
	}
}

// numberedTopics returns a func making n subscriptions to channel, each to a topic of its own, so that the topics of
// each request, and an error naming them, tell its subscriptions apart
func numberedTopics(channel, prefix string) func(int) (subs, keys subscription.List, topics []string) {
	return func(n int) (subs, keys subscription.List, topics []string) {
		for i := range n {
			topic := fmt.Sprintf("%s.%02d", prefix, i)
			s := topicSubscription(&subscription.Subscription{Enabled: true, Channel: channel}, topic)
			subs, keys, topics = append(subs, s), append(keys, topicSubscription(s, topic)), append(topics, topic)
		}
		return subs, keys, topics
	}
}

func TestApplyTopicResults(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	conn := &FixtureConnection{}
	btc := topicSubscription(&subscription.Subscription{Enabled: true, Channel: ChannelEventPublicTrade}, "publicTrade.BTCUSDT-15MIN-DOWN")
	eth := topicSubscription(&subscription.Subscription{Enabled: true, Channel: ChannelEventPublicTrade}, "publicTrade.ETHUSDT-15MIN-DOWN")
	sol := topicSubscription(&subscription.Subscription{Enabled: true, Channel: ChannelEventPublicTrade}, "publicTrade.SOLUSDT-15MIN-DOWN")

	err := ex.applyTopicResults(conn, "subscribe", subscription.List{btc, eth, sol}, []string{"publicTrade.ETHUSDT-15MIN-DOWN"})
	require.ErrorIs(t, err, errTopicsRejected, "applyTopicResults must report a failed topic")
	assert.ErrorContains(t, err, "subscribe publicTrade.ETHUSDT-15MIN-DOWN", "applyTopicResults should name the failed topic")
	assert.ElementsMatch(t, []string{"publicTrade.BTCUSDT-15MIN-DOWN", "publicTrade.SOLUSDT-15MIN-DOWN"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "applyTopicResults should store the topics that did not fail")
	assert.Equal(t, subscription.SubscribedState, btc.State(), "applyTopicResults should mark a stored topic subscribed")

	require.NoError(t, ex.applyTopicResults(conn, "unsubscribe", subscription.List{btc}, nil), "applyTopicResults must not error when unsubscribing")
	assert.Equal(t, []string{"publicTrade.SOLUSDT-15MIN-DOWN"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "applyTopicResults should remove an unsubscribed topic")
	assert.Equal(t, subscription.UnsubscribedState, btc.State(), "applyTopicResults should mark a removed topic unsubscribed")

	err = ex.applyTopicResults(conn, "unsubscribe", subscription.List{sol}, []string{"publicTrade.SOLUSDT-15MIN-DOWN"})
	require.ErrorIs(t, err, errTopicsRejected, "applyTopicResults must report a topic that failed to unsubscribe")
	assert.ErrorContains(t, err, "unsubscribe publicTrade.SOLUSDT-15MIN-DOWN", "applyTopicResults should name the topic that failed to unsubscribe")
	assert.Equal(t, []string{"publicTrade.SOLUSDT-15MIN-DOWN"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "applyTopicResults should keep a topic that failed to unsubscribe")

	err = ex.applyTopicResults(conn, "subscribe", subscription.List{sol}, nil)
	require.ErrorIs(t, err, subscription.ErrDuplicate, "applyTopicResults must return a store error")

	t.Run("one of two topics failed", func(t *testing.T) {
		t.Parallel()
		const dogeTopic, xrpTopic = "publicTrade.DOGEUSDT-15MIN-DOWN", "publicTrade.XRPUSDT-15MIN-DOWN"
		for _, tc := range []struct {
			operation     string
			storedBefore  bool
			storedAfter   []string
			acceptedState subscription.State
			failedState   subscription.State
		}{
			{operation: "subscribe", storedAfter: []string{dogeTopic}, acceptedState: subscription.SubscribedState, failedState: subscription.InactiveState},
			{operation: "unsubscribe", storedBefore: true, storedAfter: []string{xrpTopic}, acceptedState: subscription.UnsubscribedState, failedState: subscription.SubscribedState},
		} {
			t.Run(tc.operation, func(t *testing.T) {
				t.Parallel()
				ex := testInstance(t)
				conn := &FixtureConnection{}
				doge := topicSubscription(&subscription.Subscription{Enabled: true, Channel: ChannelEventPublicTrade}, dogeTopic)
				xrp := topicSubscription(&subscription.Subscription{Enabled: true, Channel: ChannelEventPublicTrade}, xrpTopic)
				require.NotNil(t, doge, "topicSubscription must return a subscription")
				require.NotNil(t, xrp, "topicSubscription must return a subscription")
				if tc.storedBefore {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, doge, xrp), "AddSuccessfulSubscriptions must not error")
				}
				err := ex.applyTopicResults(conn, tc.operation, subscription.List{doge, xrp}, []string{xrpTopic})
				assert.Equal(t, tc.storedAfter, ex.Websocket.GetSubscriptions().QualifiedChannels(), "applyTopicResults should leave only the expected topic stored")
				assert.Equal(t, tc.acceptedState, doge.State(), "applyTopicResults should update the state of the topic that did not fail")
				assert.Equal(t, tc.failedState, xrp.State(), "applyTopicResults should leave the failed topic's state as it was")
				require.ErrorIs(t, err, errTopicsRejected, "applyTopicResults must report the failed topic")
				assert.Regexpf(t, wholeName(tc.operation), err.Error(), "applyTopicResults should name the operation %s", tc.operation)
				assert.Regexp(t, wholeName(xrpTopic), err.Error(), "applyTopicResults should name the failed topic")
				assert.NotRegexp(t, wholeName(dogeTopic), err.Error(), "applyTopicResults should not name the topic that did not fail")
			})
		}
	})
}

func TestCommandSignature(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		topics []string
		exp    string
	}{
		{name: "no topics", exp: "COMMAND_RESP "},
		{name: "one topic", topics: []string{"publicTrade.BTCUSDT-15MIN-DOWN"}, exp: "COMMAND_RESP publicTrade.BTCUSDT-15MIN-DOWN"},
		{name: "topics out of order", topics: []string{"publicTrade.BTCUSDT-15MIN-DOWN", "orderbook.25.FAILUSDT-15MIN-DOWN", "orderbook.25.BTCUSDT-15MIN-DOWN"}, exp: "COMMAND_RESP orderbook.25.BTCUSDT-15MIN-DOWN,orderbook.25.FAILUSDT-15MIN-DOWN,publicTrade.BTCUSDT-15MIN-DOWN"},
		{name: "topics with spare capacity", topics: []string{"publicTrade.BTCUSDT-15MIN-DOWN", "orderbook.25.BTCUSDT-15MIN-DOWN"}[:1], exp: "COMMAND_RESP publicTrade.BTCUSDT-15MIN-DOWN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			given := slices.Clone(tc.topics)
			assert.Equal(t, tc.exp, commandSignature(tc.topics), "commandSignature should list the topics in sorted order")
			assert.Equal(t, given, tc.topics, "commandSignature should leave the order of the topics given")
			reversed := slices.Clone(tc.topics)
			slices.Reverse(reversed)
			assert.Equal(t, tc.exp, commandSignature(reversed), "commandSignature should sign the topics alike in any order")
		})
	}
}

func TestHandleCommandFrame(t *testing.T) {
	t.Parallel()
	conn := &FixtureConnection{match: websocket.NewMatch()}
	replies, err := conn.match.Set(commandSignature([]string{"orderbook.25.BTCUSDT-15MIN-DOWN", "orderbook.25.FAILUSDT-15MIN-DOWN", "publicTrade.BTCUSDT-15MIN-DOWN"}), 1)
	require.NoError(t, err, "match.Set must not error")
	// The reply lists its topics in neither the order they were requested nor sorted order
	reply := []byte(`{"success":true,"conn_id":"dat42tru7geqm1secqg0-1k55h","data":{"failTopics":["orderbook.25.FAILUSDT-15MIN-DOWN"],"successTopics":["publicTrade.BTCUSDT-15MIN-DOWN","orderbook.25.BTCUSDT-15MIN-DOWN"]},"type":"COMMAND_RESP"}`)
	require.NoError(t, handleCommandFrame(conn, reply), "handleCommandFrame must pass a reply to the request awaiting its topics")
	require.Len(t, replies, 1, "handleCommandFrame must deliver the reply")
	assert.Equal(t, reply, <-replies, "handleCommandFrame should deliver the reply unchanged, whatever the order of its topics")

	for _, tc := range []struct {
		name  string
		frame string
		err   error
	}{
		{name: "a pong", frame: `{"args":["1791534256294"],"op":"pong"}`},
		{name: "a reply no request awaits", frame: `{"success":true,"conn_id":"dat42tru7geqm1secqg0-1k55h","data":{"failTopics":[],"successTopics":["publicTrade.ETHUSDT-15MIN-DOWN"]},"type":"COMMAND_RESP"}`, err: websocket.ErrSignatureNotMatched},
		{name: "a reply naming no topics", frame: `{"success":true,"conn_id":"dcbq13l29sobmnkb91n0-114x8","data":{"failTopics":[],"successTopics":[]},"type":"COMMAND_RESP"}`, err: websocket.ErrSignatureNotMatched},
		{name: "a frame that is not a command reply", frame: `{"success":true,"ret_msg":"","op":"auth","conn_id":"dat42tru7geqm1secqg0-1k55h"}`, err: errUnhandledStreamData},
		{name: "a null frame", frame: `null`, err: errUnhandledStreamData},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, handleCommandFrame(conn, []byte(tc.frame)), tc.err, "handleCommandFrame should handle %s", tc.name)
		})
	}
	require.Error(t, handleCommandFrame(conn, []byte(`{"success":`)), "handleCommandFrame must error for a frame that does not decode")
}

func TestRelayFrame(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	frames := fixtureFrames(t, "testdata/wsEventPublic.jsonl")
	require.Len(t, frames, 4, "the event fixture must hold three orderbook pushes and a trade push")
	require.NoError(t, ex.relayFrame(t.Context(), frames[2], new(WebsocketEventPublicTradeUpdate)), "relayFrame must not error")
	exp := []any{
		&eventPublicTrade,
	}
	assert.Equal(t, exp, relayedFrames(ex), "relayFrame should relay the frame decoded into the type given")

	require.Error(t, ex.relayFrame(t.Context(), []byte(`{"topic":"publicTrade.ETHUSDT-6NOV26-2200-BELOW","data":"bad"}`), new(WebsocketEventPublicTradeUpdate)), "relayFrame must error for a frame that does not decode")
	require.Error(t, ex.relayFrame(t.Context(), []byte(`{"topic":"orderbook.25.ETHUSDT-6NOV26-2200-BELOW","data":"bad"}`), new(WebsocketEventOrderbookUpdate)), "relayFrame must error for a frame whose object data does not decode")
	assert.Empty(t, relayedFrames(ex), "relayFrame should not relay a frame that does not decode")

	errBufferFull := fillDataHandler(t, ex)
	require.ErrorIs(t, ex.relayFrame(t.Context(), frames[2], new(WebsocketEventPublicTradeUpdate)), errBufferFull, "relayFrame must return the data handler's error")
	require.ErrorIs(t, ex.relayFrame(t.Context(), frames[0], new(WebsocketEventOrderbookUpdate)), errBufferFull, "relayFrame must return the data handler's error for a push whose data is an object")
}
