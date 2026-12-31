package binance

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// testMarginListenKey is the margin user data stream's listen key in the mock REST replies and websocket fixtures
const testMarginListenKey = "T3ee22BIYuWqmvne0HNq2A2WsFlEtLhvWCtItw6ffhhd"

// streamCommandConnection stands in for a private connection, recording the stream requests sent over it and
// acknowledging each, so a test can tell which connection a request went to
type streamCommandConnection struct {
	websocket.Connection
	mu       sync.Mutex
	requests []any
}

func (c *streamCommandConnection) SendMessageReturnResponse(_ context.Context, _ request.EndpointLimit, signature, payload any) ([]byte, error) {
	c.mu.Lock()
	c.requests = append(c.requests, payload)
	c.mu.Unlock()
	return fmt.Appendf(nil, `{"result":null,"id":%v}`, signature), nil
}

func (c *streamCommandConnection) sent() []any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

func TestGenerateMarginUserDataSubscriptions(t *testing.T) { //nolint:tparallel // the cases share ex, so they run in order while the test runs in parallel
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	// The cases share ex, which each changes for the next, so they run in order
	t.Run("unauthenticated", func(t *testing.T) {
		subs, err := ex.generateMarginUserDataSubscriptions(t.Context())
		require.NoError(t, err, "generateMarginUserDataSubscriptions must not error")
		assert.Empty(t, subs, "margin user data should not be subscribed without authenticated websocket use")
	})
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	t.Run("authenticated", func(t *testing.T) {
		subs, err := ex.generateMarginUserDataSubscriptions(t.Context())
		require.NoError(t, err, "generateMarginUserDataSubscriptions must not error")
		require.Len(t, subs, 1, "generateMarginUserDataSubscriptions must return one subscription")
		testsubs.EqualLists(t, subscription.List{{Channel: userDataStreamChannel, QualifiedChannel: userDataStreamChannel, Asset: asset.Margin}}, subs)
		assert.True(t, subs[0].Authenticated, "the margin user data subscription should be authenticated")
	})
	t.Run("margin disabled", func(t *testing.T) {
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Margin, false), "SetAssetEnabled must not error")
		subs, err := ex.generateMarginUserDataSubscriptions(t.Context())
		require.NoError(t, err, "generateMarginUserDataSubscriptions must not error")
		assert.Empty(t, subs, "a disabled margin asset should not subscribe its user data")
	})
}

func TestWebsocketHandleMarginUserData(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	frames := slices.DeleteFunc(fixtureFrames(t, "testdata/wsMarginUserData.jsonl"), func(frame []byte) bool {
		return isEventFrame(frame, "listenKeyExpired") || isEventFrame(frame, "eventStreamTerminated") // The cases at the end renew the stream over a connection
	})
	for _, frame := range frames {
		require.NoErrorf(t, ex.wsHandleMarginUserData(t.Context(), nil, frame), "wsHandleMarginUserData must not error for %s", frame)
	}
	pair := currency.NewPairWithDelimiter("BTC", "USDT", "-")
	exp := []any{
		&WebsocketAccountPosition{
			EventType:             "outboundAccountPosition",
			EventTime:             types.Time(time.UnixMilli(1791285058231)),
			LastAccountUpdateTime: types.Time(time.UnixMilli(1791285058230)),
			Balances:              []WebsocketAccountBalance{{Asset: currency.BTC, Free: 0.5, Locked: 0.02}},
		},
		&MarginBalanceUpdate{
			EventType:    "balanceUpdate",
			EventTime:    types.Time(time.UnixMilli(1573200697110)),
			Asset:        currency.BTC,
			BalanceDelta: 100,
			ClearTime:    types.Time(time.UnixMilli(1573200697068)),
		},
		&order.Detail{
			Price: 87000, Amount: 0.02, RemainingAmount: 0.02, CostAsset: currency.USDT, Exchange: ex.Name, OrderID: "5340845960",
			ClientOrderID: "web_1a2b3c", Type: order.LimitMaker, Side: order.Sell, Status: order.Cancelled, AssetType: asset.Margin,
			Date: time.UnixMilli(1791285050000), LastUpdated: time.UnixMilli(1791285060999), CloseTime: time.UnixMilli(1791285060999),
			Pair: pair, TimeInForce: order.PostOnly,
		},
		&WebsocketListStatus{
			EventType: "listStatus", EventTime: types.Time(time.UnixMilli(1564035303637)), Symbol: "BTCUSDT", OrderListID: 2,
			ContingencyType: "OCO", ListStatusType: "EXEC_STARTED", ListOrderStatus: "EXECUTING", ListRejectReason: "NONE",
			ListClientOrderID: "F4QN4G8DlFATFlIUQ0cjdD", TransactionTime: types.Time(time.UnixMilli(1564035303625)),
			Orders: []WebsocketListStatusOrder{
				{Symbol: "BTCUSDT", OrderID: 17, ClientOrderID: "AJYsMjErWJesZvqlJCTUgL"},
				{Symbol: "BTCUSDT", OrderID: 18, ClientOrderID: "bfYPSQdLoqAJeNrOr9adzq"},
			},
		},
		&order.Detail{
			Exchange: ex.Name, OrderID: "list-2", ClientOrderID: "F4QN4G8DlFATFlIUQ0cjdD", Type: order.OCO, Status: order.Active,
			AssetType: asset.Margin, Date: time.UnixMilli(1564035303625), LastUpdated: time.UnixMilli(1564035303625), Pair: pair,
		},
		&MarginLevelChange{EventType: "marginLevelChange", EventTime: types.Time(time.UnixMilli(1789055758837)), MarginLevel: 1.2, MarginLevelStatus: "MARGIN_CALL"},
		&MarginLiabilityChange{
			EventType: "liabilityChange", EventTime: types.Time(time.UnixMilli(1789024038062)), ChangeType: "BORROW",
			Liabilities: []MarginLiability{
				{Asset: currency.USDT, Principal: 520.000547},
				{Asset: currency.BNB, Interest: 0.00000568},
			},
		},
	}
	assert.Equal(t, exp, relayedPayloads(ex), "wsHandleMarginUserData should relay every margin user data event as the margin account's")
	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	_, err = ex.Accounts.GetBalance("", creds, asset.Margin, currency.BTC)
	assert.ErrorIs(t, err, accounts.ErrNoBalances, "a margin account position should not be stored, as it carries no borrowing")

	conn := &matchRecordingConnection{}
	require.NoError(t, ex.wsHandleMarginUserData(t.Context(), conn, []byte(`{"result":null,"id":3}`)), "a request reply must be routed")
	assert.Equal(t, []any{int64(3)}, conn.signatures, "a request reply should be routed by its id")
	assert.ErrorIs(t, ex.wsHandleMarginUserData(t.Context(), &matchRecordingConnection{err: websocket.ErrSignatureNotMatched}, []byte(`{"result":null,"id":4}`)), websocket.ErrSignatureNotMatched, "a request reply no request awaits should be reported")
	// The cases share ex, whose relayed payloads are checked after them, so they run in order
	for data, wantErr := range map[string]error{
		``:                           errUnhandledStreamEvent,
		`{"E":1}`:                    errUnhandledStreamEvent,
		`{"e":"externalLockUpdate"}`: errUnhandledStreamEvent,
		`{"e":"executionReport","E":1791285059000,"s":"BTCXYZ","i":1}`: currency.ErrPairNotFound,
	} {
		t.Run(subtestName(data), func(t *testing.T) {
			frame := `{"stream":"` + testMarginListenKey + `"}`
			if data != "" {
				frame = `{"stream":"` + testMarginListenKey + `","data":` + data + `}`
			}
			err := ex.wsHandleMarginUserData(t.Context(), conn, []byte(frame))
			require.ErrorIsf(t, err, wantErr, "wsHandleMarginUserData must reject %s", data)
			assert.NotContains(t, err.Error(), testMarginListenKey, "margin user data errors should never quote the listen key")
		})
	}
	// The cases share ex, as the cases above do, so they run in order
	for _, data := range []string{
		`{"e":"outboundAccountPosition","B":"invalid"}`,
		`{"e":"balanceUpdate","d":true}`,
		`{"e":"executionReport","s":"BTCUSDT","i":"invalid","X":"NEW","o":"LIMIT","S":"BUY","f":"GTC"}`,
		`{"e":"listStatus","O":"invalid"}`,
		`{"e":"marginLevelChange","l":true}`,
		`{"e":"liabilityChange","L":"invalid"}`,
		`{"e":"listenKeyExpired","E":"invalid"}`,
		`{"e":"eventStreamTerminated","E":"invalid"}`,
	} {
		t.Run(subtestName(data), func(t *testing.T) {
			err := ex.wsHandleMarginUserData(t.Context(), conn, []byte(`{"stream":"`+testMarginListenKey+`","data":`+data+`}`))
			require.Errorf(t, err, "wsHandleMarginUserData must reject %s", data)
			assert.NotErrorIsf(t, err, errUnhandledStreamEvent, "wsHandleMarginUserData should decode %s as its event", data)
			assert.NotContains(t, err.Error(), testMarginListenKey, "margin user data errors should never quote the listen key")
		})
	}
	assert.Empty(t, relayedPayloads(ex), "nothing should be relayed for rejected frames")
	testFramesOnFullRelay(t, ex, frames, ex.wsHandleMarginUserData)

	for _, tc := range []struct {
		event string
		exp   any
	}{
		{"listenKeyExpired", &ListenKeyExpired{EventType: "listenKeyExpired", EventTime: fixtureTime(1736996475556), ListenKey: testMarginListenKey, Asset: asset.Margin}},
		{"eventStreamTerminated", &ListenKeyExpired{EventType: "eventStreamTerminated", EventTime: fixtureTime(1793646860552), ListenKey: testMarginListenKey, Asset: asset.Margin}},
	} {
		t.Run(tc.event+" renews the stream once on its connection", func(t *testing.T) {
			t.Parallel()
			recorder := &streamRequestRecorder{}
			ex := newDerivativesWsTestExchange(t, recorder)
			// A renewal asks for a listen key as it starts, so the requests count the renewals however long the replies take
			var listenKeyRequests atomic.Int32
			listenKeys := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				listenKeyRequests.Add(1)
				_, err := w.Write([]byte(`{"listenKey":"` + testMarginListenKey + `"}`))
				assert.NoError(t, err, "Write should not error")
			}))
			listenKeys.Start()
			require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpotSupplementary.String(), listenKeys.URL), "SetRunningURL must not error")
			private, err := ex.Websocket.GetConnection(marginPrivateFilter)
			require.NoError(t, err, "GetConnection must not error")
			s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.Margin, Authenticated: true}
			require.NoError(t, ex.Websocket.AddSubscriptions(private, s), "AddSubscriptions must not error")
			require.NoError(t, s.SetState(subscription.SubscribedState), "SetState must not error")
			conn := &streamCommandConnection{Connection: private}
			require.NoErrorf(t, ex.wsHandleMarginUserData(t.Context(), conn, fixtureFrame(t, "testdata/wsMarginUserData.jsonl", tc.event)), "wsHandleMarginUserData must not error for %s", tc.event)
			// The renewal runs in the background, so its ListenKeyRenewed may already be relayed
			relayed := slices.DeleteFunc(relayedPayloads(ex), func(p any) bool { _, ok := p.(ListenKeyRenewed); return ok })
			assert.Equalf(t, []any{tc.exp}, relayed, "%s should be relayed", tc.event)
			require.Eventuallyf(t, func() bool { return len(conn.sent()) > 0 }, 30*time.Second, 10*time.Millisecond, "%s must renew the stream on the connection it arrived on", tc.event)
			assert.Neverf(t, func() bool { return len(conn.sent()) > 1 || listenKeyRequests.Load() > 1 }, 200*time.Millisecond, 10*time.Millisecond, "%s should renew the stream once", tc.event)
			assert.Emptyf(t, recorder.recorded(), "%s should renew the stream on its connection alone", tc.event)
			req, ok := conn.sent()[0].(*DerivativesStreamRequest)
			require.True(t, ok, "the renewal must send a stream request")
			assert.Equal(t, &DerivativesStreamRequest{Method: "SUBSCRIBE", Params: []any{testMarginListenKey}, ID: req.ID}, req, "the renewal should subscribe the margin listen key")
		})
	}

	t.Run("relays a withdrawal as a margin balance update", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			asset currency.Code
			delta string
			want  types.Number
		}{
			{currency.BTC, "-12.34567891", -12.34567891},
			{currency.ETH, "-0.00000029", -0.00000029},
		} {
			t.Run(tc.delta+" "+tc.asset.String(), func(t *testing.T) {
				t.Parallel()
				ex := newDerivativesTestExchange(t)
				frame := `{"stream":"` + testMarginListenKey + `","data":{"e":"balanceUpdate","E":1791285058331,"a":"` + tc.asset.String() + `","d":"` + tc.delta + `","T":1791285058329}}`
				require.NoError(t, ex.wsHandleMarginUserData(t.Context(), nil, []byte(frame)), "wsHandleMarginUserData must not error")
				payloads := relayedPayloads(ex)
				require.Len(t, payloads, 1, "wsHandleMarginUserData must relay the balance update")
				assert.Equal(t, &MarginBalanceUpdate{
					EventType:    "balanceUpdate",
					EventTime:    types.Time(time.UnixMilli(1791285058331)),
					Asset:        tc.asset,
					BalanceDelta: tc.want,
					ClearTime:    types.Time(time.UnixMilli(1791285058329)),
				}, payloads[0], "a margin withdrawal should be relayed with its asset and negative delta")
				assert.IsNotType(t, &WebsocketBalanceUpdate{}, payloads[0], "a margin balance update should not share the spot account's type")
			})
		}
	})
}

func TestMarginStreamTerminated(t *testing.T) {
	t.Parallel()
	recorder := &streamRequestRecorder{}
	ex := newDerivativesWsTestExchange(t, recorder)
	// A failed renewal of a subscribed stream is tried again, which the test's counts leave out by waiting longer than
	// the test lasts
	ex.userDataRetry.mu.Lock()
	ex.userDataRetry.delay = time.Hour
	ex.userDataRetry.mu.Unlock()
	conn, err := ex.Websocket.GetConnection(marginPrivateFilter)
	require.NoError(t, err, "GetConnection must not error")
	data := fixtureFrame(t, "testdata/wsMarginUserData.jsonl", "eventStreamTerminated")
	terminated := &ListenKeyExpired{EventType: "eventStreamTerminated", EventTime: types.Time(time.UnixMilli(1793646860552)), ListenKey: testMarginListenKey, Asset: asset.Margin}
	// requireRenewed waits for the end of the stream and then the answers of its renewal to be relayed, as the renewal
	// starts once the end has been relayed, and answers each end its key replaces once, an earlier one left awaiting too
	requireRenewed := func(t *testing.T, answered int) {
		t.Helper()
		expected := append([]any{terminated}, slices.Repeat([]any{ListenKeyRenewed{Asset: asset.Margin, ExpiredListenKey: testMarginListenKey}}, answered)...)
		var relayed []any
		require.Eventually(t, func() bool {
			relayed = append(relayed, relayedPayloads(ex)...)
			return len(relayed) >= len(expected)
		}, 30*time.Second, 10*time.Millisecond, "the end of the stream and its answers must be relayed")
		assert.Equal(t, expected, relayed, "the end of the stream and then its renewal's answers should be relayed")
	}
	// The renewal outlives the case that starts it, so the cases give the handler the test's context
	ctx := t.Context()

	// The cases share ex, its relayed payloads and the recorder, so they run in order
	t.Run("undecodable event", func(t *testing.T) {
		assert.Error(t, ex.wsHandleMarginUserData(ctx, conn, []byte(`{"data":{"e":"eventStreamTerminated","E":"invalid"}}`)), "wsHandleMarginUserData should reject an undecodable event")
		assert.Empty(t, relayedPayloads(ex), "an undecodable event should relay nothing")
	})
	s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.Margin, Authenticated: true}
	require.NoError(t, ex.Websocket.AddSubscriptions(conn, s), "AddSubscriptions must not error")
	require.NoError(t, s.SetState(subscription.SubscribedState), "SetState must not error")
	returnListenKey(t, ex, asset.Margin, testMarginListenKey)
	serveRenewedListenKeys(t, ex)
	renewedKey := renewedListenKeys["/sapi/v2/margin/listen-key"]
	t.Run("subscribed stream", func(t *testing.T) {
		before := len(recorder.recorded())
		require.NoError(t, ex.wsHandleMarginUserData(ctx, conn, data), "wsHandleMarginUserData must not error")
		requireRenewed(t, 1)
		require.Len(t, recorder.recorded(), before+1, "the stream must be renewed")
		req := recorder.recorded()[before]
		assert.Equal(t, DerivativesStreamRequest{Method: "SUBSCRIBE", Params: []any{renewedKey}, ID: req.ID}, req, "the renewal should subscribe the new margin listen key")
	})
	t.Run("renewal fails", func(t *testing.T) {
		before := len(recorder.recorded())
		failing := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, err := w.Write([]byte(`{"code":-1001,"msg":"Internal error; unable to process your request. Please try again."}`))
			assert.NoError(t, err, "Write should not error")
		}))
		failing.Start()
		require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpotSupplementary.String(), failing.URL), "SetRunningURL must not error")
		require.NoError(t, ex.wsHandleMarginUserData(ctx, conn, data), "wsHandleMarginUserData must not error")
		var relayed []any
		require.Eventually(t, func() bool {
			relayed = append(relayed, relayedPayloads(ex)...)
			return len(relayed) >= 2
		}, 30*time.Second, 10*time.Millisecond, "the end of the stream and its failed renewal must be relayed")
		require.Len(t, relayed, 2, "the end of the stream and its failed renewal must be relayed alone")
		var failed, ended int
		for _, p := range relayed {
			if err, ok := p.(error); ok {
				failed++
				assert.ErrorIs(t, err, errListenKeyExpired, "a failed renewal should relay its error as the listen key expiry's")
				var apiErr *APIError
				if assert.ErrorAs(t, err, &apiErr, "a failed renewal should relay the listen key request's refusal") {
					assert.Equal(t, int64(-1001), apiErr.Code, "a failed renewal should relay Binance's error code")
				}
				continue
			}
			ended++
			assert.Equal(t, terminated, p, "the end of the stream should be relayed beside its failed renewal")
		}
		assert.Equal(t, 1, failed, "the failed renewal should relay its error once")
		assert.Equal(t, 1, ended, "the end of the stream should be relayed once")
		assert.Len(t, recorder.recorded(), before, "a failed renewal should subscribe nothing")
	})
	t.Run("returns before its renewal ends", func(t *testing.T) {
		// In production the handler runs on the reader, which has to deliver the renewal's reply
		before := len(recorder.recorded())
		held, release := make(chan struct{}, 1), make(chan struct{})
		holding := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case held <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			case <-time.After(30 * time.Second):
			}
			_, err := w.Write([]byte(`{"listenKey":"` + renewedKey + `"}`))
			assert.NoError(t, err, "Write should not error")
		}))
		holding.Start()
		require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpotSupplementary.String(), holding.URL), "SetRunningURL must not error")
		returned := make(chan error, 1)
		go func() { returned <- ex.wsHandleMarginUserData(ctx, conn, data) }()
		select {
		case <-held:
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the renewal must request a listen key")
		}
		select {
		case err := <-returned:
			close(release)
			require.NoError(t, err, "wsHandleMarginUserData must not error")
		case <-time.After(5 * time.Second):
			close(release)
			require.FailNow(t, "wsHandleMarginUserData must return while its renewal waits for the listen key")
		}
		// The end the failed renewal left awaiting is answered too
		requireRenewed(t, 2)
		require.Len(t, recorder.recorded(), before+1, "the stream must be renewed once the listen key arrives")
		req := recorder.recorded()[before]
		assert.Equal(t, DerivativesStreamRequest{Method: "SUBSCRIBE", Params: []any{renewedKey}, ID: req.ID}, req, "the renewal should subscribe the new margin listen key")
	})
	t.Run("stream not subscribed", func(t *testing.T) {
		t.Parallel()
		// It shuts its websocket down to wait for its renewal, so it has an exchange of its own, whose stream is never
		// subscribed
		recorder := &streamRequestRecorder{}
		ex := newDerivativesWsTestExchange(t, recorder)
		private, err := ex.Websocket.GetConnection(marginPrivateFilter)
		require.NoError(t, err, "GetConnection must not error")
		conn := &streamCommandConnection{Connection: private}
		require.NoError(t, ex.wsHandleMarginUserData(t.Context(), conn, data), "wsHandleMarginUserData must not error")
		// Shutting down waits for the renewal, so a subscription it makes has been sent by the time it returns
		disableWebsocket(t, ex)
		assert.Empty(t, conn.sent(), "a stream no longer subscribed should not be renewed")
		assert.Empty(t, recorder.recorded(), "a stream no longer subscribed should not be renewed on any stream connection")
		assert.Equal(t, []any{terminated}, relayedPayloads(ex), "the end of the stream alone should be relayed")
	})
	t.Run("renewal refused by the stream", func(t *testing.T) {
		t.Parallel()
		refusing := &streamRequestRecorder{reply: func(req *DerivativesStreamRequest) []byte {
			return fmt.Appendf(nil, `{"error":{"code":2,"msg":"Invalid request"},"id":%d}`, req.ID)
		}}
		ex := newDerivativesWsTestExchange(t, refusing)
		ex.userDataRetry.mu.Lock()
		ex.userDataRetry.delay = time.Hour
		ex.userDataRetry.mu.Unlock()
		conn, err := ex.Websocket.GetConnection(marginPrivateFilter)
		require.NoError(t, err, "GetConnection must not error")
		s := &subscription.Subscription{Channel: userDataStreamChannel, Asset: asset.Margin, Authenticated: true}
		require.NoError(t, ex.Websocket.AddSubscriptions(conn, s), "AddSubscriptions must not error")
		require.NoError(t, s.SetState(subscription.SubscribedState), "SetState must not error")
		require.NoError(t, ex.wsHandleMarginUserData(t.Context(), conn, data), "wsHandleMarginUserData must not error")
		var relayed []any
		require.Eventually(t, func() bool {
			relayed = append(relayed, relayedPayloads(ex)...)
			return len(relayed) >= 2
		}, 30*time.Second, 10*time.Millisecond, "the end of the stream and its refused renewal must be relayed")
		require.Len(t, relayed, 2, "the end of the stream and its refused renewal must be relayed alone")
		var failed, ended int
		for _, p := range relayed {
			if err, ok := p.(error); ok {
				failed++
				assert.ErrorIs(t, err, errListenKeyExpired, "a refused renewal should relay its error as the listen key expiry's")
				assert.ErrorIs(t, err, errStreamRequestRejected, "a refused renewal should relay the refusal")
				continue
			}
			ended++
			assert.Equal(t, terminated, p, "the end of the stream should be relayed beside its refused renewal")
		}
		assert.Equal(t, 1, failed, "the refused renewal should relay its error once")
		assert.Equal(t, 1, ended, "the end of the stream should be relayed once")
		assert.Len(t, refusing.recorded(), 1, "the renewal should subscribe once before it is tried again")
	})
}
