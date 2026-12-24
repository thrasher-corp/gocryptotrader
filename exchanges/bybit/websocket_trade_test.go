package bybit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// mockTradeRequest is a request the mock trade and private streams receive
type mockTradeRequest struct {
	RequestID       string            `json:"reqId"`
	StreamRequestID string            `json:"req_id"`
	Header          map[string]string `json:"header"`
	Operation       string            `json:"op"`
	Arguments       []json.RawMessage `json:"args"`
}

// tradeStreamMock serves the trade and private streams: it answers authentication, records order requests and answers
// each with the reply its reply func returns, after pushing the order update that reply returns on the private stream.
// An order request over a connection that has not authenticated fails the test
type tradeStreamMock struct {
	mu       sync.Mutex
	trade    []*gws.Conn
	private  *gws.Conn
	requests []*mockTradeRequest
	reply    func(req *mockTradeRequest) (reply, push string)
}

func (m *tradeStreamMock) handle(_ testing.TB, msg []byte, c *gws.Conn) error {
	var req mockTradeRequest
	if err := json.Unmarshal(msg, &req); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch req.Operation {
	case authOperation:
		if req.StreamRequestID != "" {
			m.private = c
			return c.WriteMessage(gws.TextMessage, []byte(`{"success":true,"ret_msg":"","op":"auth","conn_id":"cejreaspqfh3sjdnldmg-p","req_id":"`+req.StreamRequestID+`"}`))
		}
		m.trade = append(m.trade, c)
		return c.WriteMessage(gws.TextMessage, []byte(`{"retCode":0,"retMsg":"OK","op":"auth","connId":"cnt5leec0hvan15eukcg-2t"}`))
	case "ping":
		// Bybit answers every heartbeat; without the answer a connection the test leaves idle for a whole traffic timeout
		// is shut down and redialled by the websocket manager
		return c.WriteMessage(gws.TextMessage, []byte(`{"op":"pong","args":["1711001595209"],"conn_id":"cnt5leec0hvan15eukcg-2v"}`))
	}
	if !slices.Contains(m.trade, c) {
		return errors.New("trade stream not authenticated")
	}
	m.requests = append(m.requests, &req)
	reply, push := m.reply(&req)
	if push != "" {
		if m.private == nil {
			return errors.New("private stream not authenticated")
		}
		if err := m.private.WriteMessage(gws.TextMessage, []byte(push)); err != nil {
			return err
		}
	}
	return c.WriteMessage(gws.TextMessage, []byte(reply))
}

// setReply changes how the mock answers order requests
func (m *tradeStreamMock) setReply(reply func(req *mockTradeRequest) (reply, push string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reply = reply
}

// received returns the order requests the mock received
func (m *tradeStreamMock) received() []*mockTradeRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}

// newTradeStreamExchange returns an exchange whose websocket connections, including the authenticated trade and private
// connections, are served by m
func newTradeStreamExchange(t *testing.T, m *tradeStreamMock) *Exchange {
	t.Helper()
	ex := withMockCredentials(websocketTestInstance(t))
	for a, pairs := range map[asset.Item]currency.Pairs{
		asset.Spot:                {currency.NewBTCUSDT()},
		asset.USDTMarginedFutures: {currency.NewBTCUSDT()},
		asset.Options:             {fixtureOptionPair},
	} {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, false), "StorePairs must not error for %s", a)
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, true), "StorePairs must not error for %s", a)
	}
	ex.Features.Subscriptions = subscription.List{}
	s := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, m.handle))
	s.Start()
	require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(s.URL, "http")), "SetAllConnectionURLs must not error")
	ex.Websocket.SetSubscriptionsNotRequired()
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	t.Cleanup(func() { stopWebsocket(t, ex) })
	// The connections outlive the test context until the cleanup stops them, so its end sets off no reconnection
	require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
	return ex
}

// newTradeOnlyExchange returns an exchange whose websocket holds only an authenticated trade connection, which m serves.
// configure changes the exchange, or the connection's setup, before it connects
func newTradeOnlyExchange(t *testing.T, m *tradeStreamMock, configure func(*Exchange, *websocket.ConnectionSetup)) *Exchange {
	t.Helper()
	s := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, m.handle))
	s.Start()
	ex := newStreamInstance(t, func(ex *Exchange) *websocket.ConnectionSetup {
		setup := &websocket.ConnectionSetup{
			URL:              "ws" + strings.TrimPrefix(s.URL, "http"),
			ResponseMaxLimit: ex.WebsocketResponseMaxLimit,
			Connector:        ex.WebsocketConnect,
			Handler: func(_ context.Context, conn websocket.Connection, resp []byte) error {
				return ex.wsHandleTradeData(conn, resp)
			},
			Authenticate:             ex.WebsocketAuthenticateTradeConnection,
			MessageFilter:            OutboundTradeConnection,
			SubscriptionsNotRequired: true,
		}
		configure(ex, setup)
		return setup
	}, nil)
	withMockCredentials(ex).Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
	return ex
}

// orderReply returns a successful reply to an order request
func orderReply(req *mockTradeRequest, data string) string {
	return `{"reqId":"` + req.RequestID + `","retCode":0,"retMsg":"OK","op":"` + req.Operation + `","data":` + data + `,"retExtInfo":{},"header":{"X-Bapi-Limit":"10","X-Bapi-Limit-Status":"9","X-Bapi-Limit-Reset-Timestamp":"1711001595208","Traceid":"38b7977b430f9bd228f4b19724794dfd","Timenow":"1711001595209"},"connId":"cnt5leec0hvan15eukcg-2v"}`
}

// requestArgument decodes the order a mock request carries
func requestArgument(t *testing.T, req *mockTradeRequest) map[string]any {
	t.Helper()
	require.Len(t, req.Arguments, 1, "an order request must carry one argument")
	var arg map[string]any
	require.NoError(t, json.Unmarshal(req.Arguments[0], &arg), "order argument must decode")
	return arg
}

func TestWebsocketAuthenticateTradeConnection(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	err := ex.WebsocketAuthenticateTradeConnection(t.Context(), &FixtureConnection{})
	require.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled, "WebsocketAuthenticateTradeConnection must error without authentication support")

	ex.API.AuthenticatedSupport = true
	ex.API.AuthenticatedWebsocketSupport = true
	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	conn := &FixtureConnection{sendMessageReturnResponseOverride: []byte(`{"retCode":0,"retMsg":"OK","op":"auth","connId":"d2a641kgcg7ab33b7mdg-4x6a"}`)}
	require.NoError(t, ex.WebsocketAuthenticateTradeConnection(ctx, conn), "WebsocketAuthenticateTradeConnection must not error")
	require.Len(t, conn.sent, 1, "WebsocketAuthenticateTradeConnection must send one request")
	req, ok := conn.sent[0].(*WebsocketTradeRequest)
	require.True(t, ok, "WebsocketAuthenticateTradeConnection must send a WebsocketTradeRequest")
	assert.Equal(t, authOperation, req.Operation, "request operation should be auth")
	assert.Empty(t, req.RequestID, "request should carry no request ID, so the reply is matched on its operation")
	assert.Len(t, req.Arguments, 3, "request should carry the key, expiry and signature")

	err = ex.WebsocketAuthenticateTradeConnection(ctx, &FixtureConnection{sendMessageReturnResponseOverride: []byte(`{"retCode":10004,"retMsg":"Invalid sign","op":"auth","connId":"d2a63t6p49kk82nefh90-4ye8"}`)})
	require.ErrorIs(t, err, errWebsocketAuthFailed, "WebsocketAuthenticateTradeConnection must report a rejected authentication")
	require.ErrorIs(t, err, errAPIResponse, "WebsocketAuthenticateTradeConnection must report Bybit's error")
	assert.ErrorContains(t, err, "code 10004 msg Invalid sign", "error should carry Bybit's code and message")
	err = ex.WebsocketAuthenticateTradeConnection(ctx, &FixtureConnection{sendMessageReturnResponseOverride: []byte(`{"retCode":"0"}`)})
	require.Error(t, err, "WebsocketAuthenticateTradeConnection must error for an undecodable reply")
	// A null reply carries no return code, so it does not confirm the connection authenticated
	err = ex.WebsocketAuthenticateTradeConnection(ctx, &FixtureConnection{sendMessageReturnResponseOverride: []byte(`null`)})
	require.ErrorIs(t, err, errWebsocketAuthFailed, "WebsocketAuthenticateTradeConnection must not accept a null reply")
	assert.ErrorIs(t, err, common.ErrNoResponse, "WebsocketAuthenticateTradeConnection should report a null reply")
	err = ex.WebsocketAuthenticateTradeConnection(ctx, &FixtureConnection{reply: func(any) ([]byte, error) { return nil, errors.New("connection lost") }})
	require.ErrorContains(t, err, "connection lost", "WebsocketAuthenticateTradeConnection must return a failed send")
}

func TestWebsocketHandleTradeData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		input string
		match string
		err   error
		text  string
	}{
		{name: "an order reply", input: `{"reqId":"test-005","retCode":0,"retMsg":"OK","op":"order.create","data":{"orderId":"a4c1718e-fe53-4659-a118-1f6ecce04ad9","orderLinkId":""}}`, match: "test-005"},
		{name: "an auth reply", input: `{"retCode":0,"retMsg":"OK","op":"auth","connId":"cnt5leec0hvan15eukcg-2t"}`, match: "auth"},
		{name: "a pong", input: `{"retCode":0,"retMsg":"OK","op":"pong","data":["1711002002529"],"connId":"cnt5leec0hvan15eukcg-2v"}`},
		{name: "an unknown operation", input: `{"op":"pewpewpew"}`, err: errUnhandledStreamData},
		{name: "neither a request ID nor an operation", input: `{"retCode":10001,"retMsg":"params error"}`, err: errUnhandledStreamData},
		{name: "a reply no request awaits", input: `{"reqId":"noMatch","retCode":0,"op":"order.create"}`, err: websocket.ErrSignatureNotMatched},
		{name: "an auth reply no request awaits", input: `{"retCode":0,"retMsg":"OK","op":"auth","connId":"cnt5leec0hvan15eukcg-2t"}`, err: websocket.ErrSignatureNotMatched},
		{name: "a request ID that is not a string", input: `{"reqId":1}`, text: "not a string"},
		{name: "an operation that is not a string", input: `{"op":1}`, text: "not a string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn := &FixtureConnection{match: websocket.NewMatch()}
			var ch <-chan []byte
			if tc.match != "" {
				var err error
				ch, err = conn.match.Set(tc.match, 1)
				require.NoError(t, err, "match.Set must not error")
			}
			err := e.wsHandleTradeData(conn, []byte(tc.input))
			if tc.text != "" {
				require.ErrorContains(t, err, tc.text, "wsHandleTradeData must report a field it cannot read")
			} else {
				require.ErrorIs(t, err, tc.err, "wsHandleTradeData must return the expected error")
			}
			if tc.match != "" {
				require.Len(t, ch, 1, "the reply must reach its request")
				assert.Equal(t, tc.input, string(<-ch), "the reply should reach its request unchanged")
			}
		})
	}
}

func TestWebsocketCreateOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketCreateOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketCreateOrder must reject a nil request")
	_, err = e.WebsocketCreateOrder(t.Context(), &PlaceOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "WebsocketCreateOrder must require a category")
	_, err = e.WebsocketCreateOrder(t.Context(), &PlaceOrderRequest{Category: "spread"})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketCreateOrder must refuse a category websocket order entry does not support")
	_, err = e.WebsocketCreateOrder(t.Context(), &PlaceOrderRequest{Category: cSpot})
	require.ErrorIs(t, err, errSymbolMissing, "WebsocketCreateOrder must validate the request")
	t.Run("limit order without a price", func(t *testing.T) {
		t.Parallel()
		_, err := e.WebsocketCreateOrder(t.Context(), &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.0001})
		assert.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder, "WebsocketCreateOrder should reject a limit order without a price")
	})
	_, err = e.WebsocketCreateOrder(t.Context(), &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.0001, Price: 55000})
	require.ErrorIs(t, err, websocket.ErrNotConnected, "WebsocketCreateOrder must not fall back to REST without a trade connection")

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ex := getWebsocketInstance(t)
		got, err := ex.WebsocketCreateOrder(t.Context(), &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Price: 55000, Quantity: 0.0001, TimeInForce: "PostOnly"})
		require.NoError(t, err, "WebsocketCreateOrder must not error")
		assert.NotEmpty(t, got.OrderID, "WebsocketCreateOrder should return the order ID")
		return
	}
	m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
		return orderReply(req, `{"orderId":"c1956690-b731-4191-97c0-94b00422231b","orderLinkId":"linear-tp-001"}`), ""
	}}
	ex := newTradeStreamExchange(t, m)
	got, err := ex.WebsocketCreateOrder(t.Context(), &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Sell", OrderType: "Limit", Quantity: 0.5, Price: 82600, TimeInForce: "GTC", OrderLinkID: "linear-tp-001"})
	require.NoError(t, err, "WebsocketCreateOrder must not error")
	assert.Equal(t, &OrderResponse{OrderID: "c1956690-b731-4191-97c0-94b00422231b", OrderLinkID: "linear-tp-001"}, got, "WebsocketCreateOrder should return the order IDs Bybit accepted")
	requests := m.received()
	require.Len(t, requests, 1, "WebsocketCreateOrder must send one request")
	assert.Equal(t, "order.create", requests[0].Operation, "request operation should be order.create")
	assert.NotEmpty(t, requests[0].RequestID, "request should carry a request ID")
	assert.NotEmpty(t, requests[0].Header["X-BAPI-TIMESTAMP"], "request should carry a timestamp header")
	exp := map[string]any{"category": cLinear, "symbol": "BTCUSDT", "side": "Sell", "orderType": "Limit", "qty": "0.5", "price": "82600", "timeInForce": "GTC", "orderLinkId": "linear-tp-001"}
	assert.Equal(t, exp, requestArgument(t, requests[0]), "request should carry the Place Order body")

	m.setReply(func(req *mockTradeRequest) (string, string) {
		return orderReply(req, `{"orderId":"c1956690-b731-4191-97c0-94b00422231c","orderLinkId":""}`), ""
	})
	got, err = ex.WebsocketCreateOrder(t.Context(), &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Sell", OrderType: "Limit", Quantity: 0.5, Price: 82600})
	require.NoError(t, err, "WebsocketCreateOrder must not error without a client order ID")
	assert.Equal(t, &OrderResponse{OrderID: "c1956690-b731-4191-97c0-94b00422231c"}, got, "WebsocketCreateOrder should return the order ID Bybit accepted")
	assert.NotContains(t, requestArgument(t, m.received()[1]), "orderLinkId", "WebsocketCreateOrder should not invent a client order ID")

	m.setReply(func(req *mockTradeRequest) (string, string) {
		return `{"reqId":"` + req.RequestID + `","retCode":10404,"retMsg":"category is not correct/supported","op":"order.create","connId":"cnt5leec0hvan15eukcg-2v"}`, ""
	})
	_, err = ex.WebsocketCreateOrder(t.Context(), &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Sell", OrderType: "Limit", Quantity: 0.5, Price: 82600, OrderLinkID: "linear-tp-002"})
	require.ErrorIs(t, err, errAPIResponse, "WebsocketCreateOrder must report Bybit's error")
	assert.ErrorContains(t, err, "10404", "error should carry Bybit's code")
}

func TestWebsocketAmendOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketAmendOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketAmendOrder must reject a nil request")
	_, err = e.WebsocketAmendOrder(t.Context(), &AmendOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "WebsocketAmendOrder must require a category")
	_, err = e.WebsocketAmendOrder(t.Context(), &AmendOrderRequest{Category: "spread"})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketAmendOrder must refuse a category websocket order entry does not support")
	_, err = e.WebsocketAmendOrder(t.Context(), &AmendOrderRequest{Category: cSpot, Symbol: "BTCUSDT"})
	require.ErrorIs(t, err, errEitherOrderIDOROrderLinkIDRequired, "WebsocketAmendOrder must validate the request")

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ex := getWebsocketInstance(t)
		_, err = ex.WebsocketAmendOrder(t.Context(), &AmendOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderID: "1793353687809485568", Quantity: 0.0002})
		require.ErrorIs(t, err, order.ErrOrderNotFound, "WebsocketAmendOrder must report an unknown order as not found")
		return
	}
	m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
		return orderReply(req, `{"orderId":"c1956690-b731-4191-97c0-94b00422231b","orderLinkId":"linear-tp-001"}`), ""
	}}
	ex := newTradeStreamExchange(t, m)
	got, err := ex.WebsocketAmendOrder(t.Context(), &AmendOrderRequest{Category: cLinear, Symbol: "BTCUSDT", OrderID: "c1956690-b731-4191-97c0-94b00422231b", Quantity: 0.5})
	require.NoError(t, err, "WebsocketAmendOrder must not error")
	assert.Equal(t, &OrderResponse{OrderID: "c1956690-b731-4191-97c0-94b00422231b", OrderLinkID: "linear-tp-001"}, got, "WebsocketAmendOrder should return the order IDs Bybit accepted")
	requests := m.received()
	require.Len(t, requests, 1, "WebsocketAmendOrder must send one request")
	assert.Equal(t, "order.amend", requests[0].Operation, "request operation should be order.amend")
	exp := map[string]any{"category": cLinear, "symbol": "BTCUSDT", "orderId": "c1956690-b731-4191-97c0-94b00422231b", "qty": "0.5"}
	assert.Equal(t, exp, requestArgument(t, requests[0]), "request should carry the Amend Order body")

	m.setReply(func(req *mockTradeRequest) (string, string) {
		return `{"reqId":"` + req.RequestID + `","retCode":110001,"retMsg":"Order does not exist","op":"order.amend","connId":"cnt5leec0hvan15eukcg-2v"}`, ""
	})
	_, err = ex.WebsocketAmendOrder(t.Context(), &AmendOrderRequest{Category: cLinear, Symbol: "BTCUSDT", OrderID: "c1956690-b731-4191-97c0-94b00422231c", Quantity: 0.5})
	require.ErrorIs(t, err, order.ErrOrderNotFound, "WebsocketAmendOrder must map Bybit's order not found code")
}

func TestWebsocketCancelTradeOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketCancelTradeOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketCancelTradeOrder must reject a nil request")
	_, err = e.WebsocketCancelTradeOrder(t.Context(), &CancelOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "WebsocketCancelTradeOrder must require a category")
	_, err = e.WebsocketCancelTradeOrder(t.Context(), &CancelOrderRequest{Category: "spread"})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketCancelTradeOrder must refuse a category websocket order entry does not support")
	_, err = e.WebsocketCancelTradeOrder(t.Context(), &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT"})
	require.ErrorIs(t, err, errEitherOrderIDOROrderLinkIDRequired, "WebsocketCancelTradeOrder must validate the request")

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ex := getWebsocketInstance(t)
		_, err = ex.WebsocketCancelTradeOrder(t.Context(), &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderID: "1793353687809485568"})
		require.ErrorIs(t, err, order.ErrOrderNotFound, "WebsocketCancelTradeOrder must report an unknown order as not found")
		return
	}
	m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
		return orderReply(req, `{"orderId":"2290000000123456789","orderLinkId":"spot-buy-001"}`), ""
	}}
	ex := newTradeStreamExchange(t, m)
	got, err := ex.WebsocketCancelTradeOrder(t.Context(), &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderLinkID: "spot-buy-001"})
	require.NoError(t, err, "WebsocketCancelTradeOrder must not error")
	assert.Equal(t, &OrderResponse{OrderID: "2290000000123456789", OrderLinkID: "spot-buy-001"}, got, "WebsocketCancelTradeOrder should return the order IDs Bybit accepted")
	requests := m.received()
	require.Len(t, requests, 1, "WebsocketCancelTradeOrder must send one request")
	assert.Equal(t, "order.cancel", requests[0].Operation, "request operation should be order.cancel")
	exp := map[string]any{"category": cSpot, "symbol": "BTCUSDT", "orderLinkId": "spot-buy-001"}
	assert.Equal(t, exp, requestArgument(t, requests[0]), "request should carry the Cancel Order body")

	m.setReply(func(req *mockTradeRequest) (string, string) {
		return `{"reqId":"` + req.RequestID + `","retCode":110001,"retMsg":"Order does not exist","op":"order.cancel","connId":"cnt5leec0hvan15eukcg-2v"}`, ""
	})
	_, err = ex.WebsocketCancelTradeOrder(t.Context(), &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderLinkID: "spot-buy-002"})
	require.ErrorIs(t, err, order.ErrOrderNotFound, "WebsocketCancelTradeOrder must map Bybit's order not found code")
}

func TestSendWebsocketCancelRequest(t *testing.T) {
	t.Parallel()
	ex := websocketTestInstance(t)
	_, err := ex.sendWebsocketCancelRequest(t.Context(), nil, &CancelOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "sendWebsocketCancelRequest must require a category")
	_, err = ex.sendWebsocketCancelRequest(t.Context(), nil, &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT"})
	require.ErrorIs(t, err, errEitherOrderIDOROrderLinkIDRequired, "sendWebsocketCancelRequest must validate the request")
	cancel := &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderLinkID: "spot-buy-001"}
	_, err = ex.sendWebsocketCancelRequest(t.Context(), nil, cancel)
	require.ErrorIs(t, err, websocket.ErrNotConnected, "sendWebsocketCancelRequest must look for the trade connection when it is given none")

	conn := &FixtureConnection{sendMessageReturnResponseOverride: []byte(`{"reqId":"1","retCode":0,"retMsg":"OK","op":"order.cancel","data":{"orderId":"2290000000123456789","orderLinkId":"spot-buy-001"}}`)}
	got, err := ex.sendWebsocketCancelRequest(t.Context(), conn, cancel)
	require.NoError(t, err, "sendWebsocketCancelRequest must send over the connection it is given")
	assert.Equal(t, &OrderResponse{OrderID: "2290000000123456789", OrderLinkID: "spot-buy-001"}, got, "sendWebsocketCancelRequest should return the order IDs Bybit accepted")
	require.Len(t, conn.sent, 1, "sendWebsocketCancelRequest must send one request")
	req, ok := conn.sent[0].(timedTradeRequest)
	require.True(t, ok, "the request must be stamped when it is sent")
	assert.Equal(t, "order.cancel", req.Operation, "request operation should be order.cancel")
	assert.Equal(t, []any{map[string]any{"category": cSpot, "symbol": "BTCUSDT", "orderLinkId": "spot-buy-001"}}, req.Arguments, "request should carry the Cancel Order body")

	conn.sendMessageReturnResponseOverride = []byte(`{"reqId":"2","retCode":170213,"retMsg":"Order does not exist.","op":"order.cancel"}`)
	_, err = ex.sendWebsocketCancelRequest(t.Context(), conn, cancel)
	require.ErrorIs(t, err, order.ErrOrderNotFound, "sendWebsocketCancelRequest must return Bybit's refusal")
}

// batchReply returns a reply to a batch order request listing two orders, the second rejected
func batchReply(req *mockTradeRequest, createAt string) string {
	return `{"reqId":"` + req.RequestID + `","retCode":0,"retMsg":"OK","op":"` + req.Operation + `","data":{"list":[{"category":"linear","symbol":"BTCUSDT","orderId":"0f2a4c6e-8b1d-4f3a-9c5e-7d9b1f3a5c7e","orderLinkId":"batch-000","createAt":"` + createAt + `"},{"category":"linear","symbol":"BTCUSDT","orderId":"","orderLinkId":"batch-001","createAt":""}]},"retExtInfo":{"list":[{"code":0,"msg":"OK"},{"code":10001,"msg":"position idx not match position mode"}]},"header":{"Timenow":"1740453408556","X-Bapi-Limit":"150","X-Bapi-Limit-Status":"147","X-Bapi-Limit-Reset-Timestamp":"1740453408555","Traceid":"0e32b551b3e17aae77651aadf6a5be80"},"connId":"cupviqn88smf24t2kpb0-536o"}`
}

// refusedBatchReply returns a reply refusing a batch order request, and no push
func refusedBatchReply(req *mockTradeRequest) (reply, push string) {
	return `{"reqId":"` + req.RequestID + `","retCode":10404,"retMsg":"category is not correct/supported","op":"` + req.Operation + `","connId":"cupviqn88smf24t2kpb0-536o"}`, ""
}

// batchResults returns the results batchReply holds
func batchResults(createAt time.Time) []WebsocketBatchOrderResult {
	return []WebsocketBatchOrderResult{
		{Category: cLinear, Symbol: "BTCUSDT", OrderID: "0f2a4c6e-8b1d-4f3a-9c5e-7d9b1f3a5c7e", OrderLinkID: "batch-000", CreateAt: createAt, Message: "OK"},
		{Category: cLinear, Symbol: "BTCUSDT", OrderLinkID: "batch-001", Code: 10001, Message: "position idx not match position mode"},
	}
}

func TestWebsocketCreateBatchOrders(t *testing.T) {
	t.Parallel()
	item := BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.001, Price: 82000, OrderLinkID: "batch-000"}
	_, err := e.WebsocketCreateBatchOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketCreateBatchOrders must reject a nil request")
	_, err = e.WebsocketCreateBatchOrders(t.Context(), &BatchPlaceOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "WebsocketCreateBatchOrders must require a category")
	_, err = e.WebsocketCreateBatchOrders(t.Context(), &BatchPlaceOrderRequest{Category: "spread"})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketCreateBatchOrders must refuse a category websocket order entry does not support")
	_, err = e.WebsocketCreateBatchOrders(t.Context(), &BatchPlaceOrderRequest{Category: cLinear})
	require.ErrorIs(t, err, errNoOrderPassed, "WebsocketCreateBatchOrders must require orders")
	ctx := t.Context()
	for _, tc := range []struct {
		name   string
		mutate func(*BatchPlaceOrderItem)
		err    error
	}{
		{name: "an order without a symbol", mutate: func(i *BatchPlaceOrderItem) { i.Symbol = "" }, err: errSymbolMissing},
		{name: "an order without a side", mutate: func(i *BatchPlaceOrderItem) { i.Side = "" }, err: order.ErrSideIsInvalid},
		{name: "an order without an order type", mutate: func(i *BatchPlaceOrderItem) { i.OrderType = "" }, err: order.ErrTypeIsInvalid},
		{name: "an order without a quantity", mutate: func(i *BatchPlaceOrderItem) { i.Quantity = 0 }, err: limits.ErrAmountBelowMin},
		{name: "an order with a limit take profit but no TP/SL mode", mutate: func(i *BatchPlaceOrderItem) { i.TakeProfit, i.TPOrderType = 90000, "Limit" }, err: errPartialModeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bad := item
			tc.mutate(&bad)
			_, err := e.WebsocketCreateBatchOrders(ctx, &BatchPlaceOrderRequest{Category: cLinear, Request: []BatchPlaceOrderItem{item, bad}})
			require.ErrorIs(t, err, tc.err, "WebsocketCreateBatchOrders must validate every order")
		})
	}
	_, err = e.WebsocketCreateBatchOrders(t.Context(), &BatchPlaceOrderRequest{Category: cLinear, Request: []BatchPlaceOrderItem{item}})
	require.ErrorIs(t, err, websocket.ErrNotConnected, "WebsocketCreateBatchOrders must not fall back to REST without a trade connection")

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ex := getWebsocketInstance(t)
		got, err := ex.WebsocketCreateBatchOrders(t.Context(), &BatchPlaceOrderRequest{Category: cLinear, Request: []BatchPlaceOrderItem{item}})
		require.NoError(t, err, "WebsocketCreateBatchOrders must not error")
		assert.Len(t, got, 1, "WebsocketCreateBatchOrders should return each order's result")
		return
	}
	m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) { return batchReply(req, "1740453408555"), "" }}
	ex := newTradeStreamExchange(t, m)
	second := item
	second.OrderLinkID = "batch-001"
	got, err := ex.WebsocketCreateBatchOrders(t.Context(), &BatchPlaceOrderRequest{Category: cLinear, Request: []BatchPlaceOrderItem{item, second}})
	require.NoError(t, err, "WebsocketCreateBatchOrders must not error")
	assert.Equal(t, batchResults(time.UnixMilli(1740453408555)), got, "WebsocketCreateBatchOrders should return each order's result and outcome")
	requests := m.received()
	require.Len(t, requests, 1, "WebsocketCreateBatchOrders must send one request")
	assert.Equal(t, "order.create-batch", requests[0].Operation, "request operation should be order.create-batch")
	arg := requestArgument(t, requests[0])
	assert.Equal(t, cLinear, arg["category"], "request should carry the category")
	assert.Len(t, arg["request"], 2, "request should carry both orders")

	m.setReply(func(req *mockTradeRequest) (string, string) {
		return strings.Replace(batchReply(req, ""), `{"code":0,"msg":"OK"},`, "", 1), ""
	})
	_, err = ex.WebsocketCreateBatchOrders(t.Context(), &BatchPlaceOrderRequest{Category: cLinear, Request: []BatchPlaceOrderItem{item, second}})
	require.ErrorIs(t, err, errBatchOutcomeMismatch, "WebsocketCreateBatchOrders must not report results it cannot pair with outcomes")
	// Nor can a reply holding two orders' results be matched to a batch of one
	m.setReply(func(req *mockTradeRequest) (string, string) { return batchReply(req, "1740453408555"), "" })
	_, err = ex.WebsocketCreateBatchOrders(t.Context(), &BatchPlaceOrderRequest{Category: cLinear, Request: []BatchPlaceOrderItem{item}})
	require.ErrorIs(t, err, errBatchOutcomeMismatch, "WebsocketCreateBatchOrders must reject a reply for more orders than it sent")

	m.setReply(refusedBatchReply)
	_, err = ex.WebsocketCreateBatchOrders(t.Context(), &BatchPlaceOrderRequest{Category: cLinear, Request: []BatchPlaceOrderItem{item}})
	require.ErrorIs(t, err, errAPIResponse, "WebsocketCreateBatchOrders must report Bybit's error")
}

func TestWebsocketAmendBatchOrders(t *testing.T) {
	t.Parallel()
	item := BatchAmendOrderItem{Symbol: "BTCUSDT", OrderLinkID: "batch-000", Price: 82100}
	_, err := e.WebsocketAmendBatchOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketAmendBatchOrders must reject a nil request")
	_, err = e.WebsocketAmendBatchOrders(t.Context(), &BatchAmendOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "WebsocketAmendBatchOrders must require a category")
	_, err = e.WebsocketAmendBatchOrders(t.Context(), &BatchAmendOrderRequest{Category: "spread"})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketAmendBatchOrders must refuse a category websocket order entry does not support")
	_, err = e.WebsocketAmendBatchOrders(t.Context(), &BatchAmendOrderRequest{Category: cLinear})
	require.ErrorIs(t, err, errNoOrderPassed, "WebsocketAmendBatchOrders must require orders")
	_, err = e.WebsocketAmendBatchOrders(t.Context(), &BatchAmendOrderRequest{Category: cLinear, Request: []BatchAmendOrderItem{item, {OrderID: "1"}}})
	require.ErrorIs(t, err, errSymbolMissing, "WebsocketAmendBatchOrders must require each order's symbol")
	_, err = e.WebsocketAmendBatchOrders(t.Context(), &BatchAmendOrderRequest{Category: cLinear, Request: []BatchAmendOrderItem{item, {Symbol: "BTCUSDT"}}})
	require.ErrorIs(t, err, errEitherOrderIDOROrderLinkIDRequired, "WebsocketAmendBatchOrders must require each order's ID")

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ex := getWebsocketInstance(t)
		got, err := ex.WebsocketAmendBatchOrders(t.Context(), &BatchAmendOrderRequest{Category: cLinear, Request: []BatchAmendOrderItem{item}})
		require.NoError(t, err, "WebsocketAmendBatchOrders must not error")
		assert.Len(t, got, 1, "WebsocketAmendBatchOrders should return each order's result")
		return
	}
	m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) { return batchReply(req, ""), "" }}
	ex := newTradeStreamExchange(t, m)
	second := item
	second.OrderLinkID = "batch-001"
	got, err := ex.WebsocketAmendBatchOrders(t.Context(), &BatchAmendOrderRequest{Category: cLinear, Request: []BatchAmendOrderItem{item, second}})
	require.NoError(t, err, "WebsocketAmendBatchOrders must not error")
	assert.Equal(t, batchResults(time.Time{}), got, "WebsocketAmendBatchOrders should return each order's result and outcome")
	requests := m.received()
	require.Len(t, requests, 1, "WebsocketAmendBatchOrders must send one request")
	assert.Equal(t, "order.amend-batch", requests[0].Operation, "request operation should be order.amend-batch")
	// The reply holds two orders' results, which cannot be matched to a batch of one
	_, err = ex.WebsocketAmendBatchOrders(t.Context(), &BatchAmendOrderRequest{Category: cLinear, Request: []BatchAmendOrderItem{item}})
	require.ErrorIs(t, err, errBatchOutcomeMismatch, "WebsocketAmendBatchOrders must reject a reply for more orders than it sent")

	m.setReply(refusedBatchReply)
	_, err = ex.WebsocketAmendBatchOrders(t.Context(), &BatchAmendOrderRequest{Category: cLinear, Request: []BatchAmendOrderItem{item}})
	require.ErrorIs(t, err, errAPIResponse, "WebsocketAmendBatchOrders must report Bybit's error")
}

func TestWebsocketCancelBatchTradeOrders(t *testing.T) {
	t.Parallel()
	item := BatchCancelOrderItem{Symbol: "BTCUSDT", OrderLinkID: "batch-000"}
	_, err := e.WebsocketCancelBatchTradeOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketCancelBatchTradeOrders must reject a nil request")
	_, err = e.WebsocketCancelBatchTradeOrders(t.Context(), &BatchCancelOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "WebsocketCancelBatchTradeOrders must require a category")
	_, err = e.WebsocketCancelBatchTradeOrders(t.Context(), &BatchCancelOrderRequest{Category: "spread"})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketCancelBatchTradeOrders must refuse a category websocket order entry does not support")
	_, err = e.WebsocketCancelBatchTradeOrders(t.Context(), &BatchCancelOrderRequest{Category: cLinear})
	require.ErrorIs(t, err, errNoOrderPassed, "WebsocketCancelBatchTradeOrders must require orders")
	_, err = e.WebsocketCancelBatchTradeOrders(t.Context(), &BatchCancelOrderRequest{Category: cLinear, Request: []BatchCancelOrderItem{item, {OrderID: "1"}}})
	require.ErrorIs(t, err, errSymbolMissing, "WebsocketCancelBatchTradeOrders must require each order's symbol")
	_, err = e.WebsocketCancelBatchTradeOrders(t.Context(), &BatchCancelOrderRequest{Category: cLinear, Request: []BatchCancelOrderItem{item, {Symbol: "BTCUSDT"}}})
	require.ErrorIs(t, err, errEitherOrderIDOROrderLinkIDRequired, "WebsocketCancelBatchTradeOrders must require each order's ID")

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ex := getWebsocketInstance(t)
		got, err := ex.WebsocketCancelBatchTradeOrders(t.Context(), &BatchCancelOrderRequest{Category: cLinear, Request: []BatchCancelOrderItem{item}})
		require.NoError(t, err, "WebsocketCancelBatchTradeOrders must not error")
		assert.Len(t, got, 1, "WebsocketCancelBatchTradeOrders should return each order's result")
		return
	}
	m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) { return batchReply(req, ""), "" }}
	ex := newTradeStreamExchange(t, m)
	second := item
	second.OrderLinkID = "batch-001"
	got, err := ex.WebsocketCancelBatchTradeOrders(t.Context(), &BatchCancelOrderRequest{Category: cLinear, Request: []BatchCancelOrderItem{item, second}})
	require.NoError(t, err, "WebsocketCancelBatchTradeOrders must not error")
	assert.Equal(t, batchResults(time.Time{}), got, "WebsocketCancelBatchTradeOrders should return each order's result and outcome")
	requests := m.received()
	require.Len(t, requests, 1, "WebsocketCancelBatchTradeOrders must send one request")
	assert.Equal(t, "order.cancel-batch", requests[0].Operation, "request operation should be order.cancel-batch")
	// The reply holds two orders' results, which cannot be matched to a batch of one
	_, err = ex.WebsocketCancelBatchTradeOrders(t.Context(), &BatchCancelOrderRequest{Category: cLinear, Request: []BatchCancelOrderItem{item}})
	require.ErrorIs(t, err, errBatchOutcomeMismatch, "WebsocketCancelBatchTradeOrders must reject a reply for more orders than it sent")

	m.setReply(refusedBatchReply)
	_, err = ex.WebsocketCancelBatchTradeOrders(t.Context(), &BatchCancelOrderRequest{Category: cLinear, Request: []BatchCancelOrderItem{item}})
	require.ErrorIs(t, err, errAPIResponse, "WebsocketCancelBatchTradeOrders must report Bybit's error")
}

func TestWebsocketOrderEPL(t *testing.T) {
	t.Parallel()
	for category, exp := range map[string]any{cSpot: wsCreateSpotOrderEPL, cLinear: wsCreateOrderEPL, cInverse: wsCreateOrderEPL, cOption: wsCreateOptionOrderEPL} {
		t.Run(category, func(t *testing.T) {
			t.Parallel()
			epl, err := websocketOrderEPL("order.create", category)
			require.NoErrorf(t, err, "websocketOrderEPL must not error for %s", category)
			assert.Equalf(t, exp, epl, "websocketOrderEPL should return the %s limit", category)
		})
	}
	_, err := websocketOrderEPL("order.create", "")
	require.ErrorIs(t, err, errCategoryNotSet, "websocketOrderEPL must require a category")
	_, err = websocketOrderEPL("order.create", "spread")
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "websocketOrderEPL must refuse spread trading")
	_, err = websocketOrderEPL("order.replace", cLinear)
	require.ErrorIs(t, err, errUnknownOrderOperation, "websocketOrderEPL must refuse an unknown operation")
}

func TestSendWebsocketOrderRequest(t *testing.T) {
	t.Parallel()
	payload := map[string]any{"category": cLinear, "symbol": "BTCUSDT", "orderId": "c1956690-b731-4191-97c0-94b00422231b"}
	disconnected := websocketTestInstance(t)
	for name, conn := range map[string]websocket.Connection{"nil": nil, "typed nil": (*FixtureConnection)(nil)} {
		t.Run(name+" connection", func(t *testing.T) {
			t.Parallel()
			_, err := disconnected.sendWebsocketOrderRequest(t.Context(), conn, "order.cancel", payload, wsCancelOrderEPL)
			require.ErrorIs(t, err, websocket.ErrNotConnected, "sendWebsocketOrderRequest must look for the trade connection when it is given none")
		})
	}
	conn := &FixtureConnection{sendMessageReturnResponseOverride: []byte(`{"reqId":"1","retCode":0,"retMsg":"OK","op":"order.cancel","data":{"orderId":"c1956690-b731-4191-97c0-94b00422231b"}}`)}
	got, err := disconnected.sendWebsocketOrderRequest(t.Context(), conn, "order.cancel", payload, wsCancelOrderEPL)
	require.NoError(t, err, "sendWebsocketOrderRequest must send over the connection it is given")
	assert.Equal(t, &OrderResponse{OrderID: "c1956690-b731-4191-97c0-94b00422231b"}, got, "sendWebsocketOrderRequest should return the order ID accepted over the connection it is given")

	m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
		return orderReply(req, `{"orderId":"c1956690-b731-4191-97c0-94b00422231b","orderLinkId":"linear-tp-001"}`), ""
	}}
	ex := newTradeStreamExchange(t, m)
	got, err = ex.sendWebsocketOrderRequest(t.Context(), nil, "order.cancel", payload, wsCancelOrderEPL)
	require.NoError(t, err, "sendWebsocketOrderRequest must not error")
	assert.Equal(t, &OrderResponse{OrderID: "c1956690-b731-4191-97c0-94b00422231b", OrderLinkID: "linear-tp-001"}, got, "sendWebsocketOrderRequest should return the order IDs Bybit accepted")
	requests := m.received()
	require.Len(t, requests, 1, "sendWebsocketOrderRequest must send one request over the trade connection")
	assert.Equal(t, "order.cancel", requests[0].Operation, "sendWebsocketOrderRequest should send the operation")
	assert.Equal(t, map[string]any{"category": cLinear, "symbol": "BTCUSDT", "orderId": "c1956690-b731-4191-97c0-94b00422231b"}, requestArgument(t, requests[0]), "sendWebsocketOrderRequest should send the payload as the request's argument")

	m.setReply(func(req *mockTradeRequest) (string, string) {
		return `{"reqId":"` + req.RequestID + `","retCode":110001,"retMsg":"Order does not exist","op":"order.cancel","connId":"cnt5leec0hvan15eukcg-2v"}`, ""
	})
	got, err = ex.sendWebsocketOrderRequest(t.Context(), nil, "order.cancel", payload, wsCancelOrderEPL)
	require.ErrorIs(t, err, errAPIResponse, "sendWebsocketOrderRequest must report Bybit's error")
	require.ErrorIs(t, err, order.ErrOrderNotFound, "sendWebsocketOrderRequest must map Bybit's order not found code")
	assert.Nil(t, got, "sendWebsocketOrderRequest should return no order IDs for a refused request")
}

func TestSendWebsocketBatchOrderRequest(t *testing.T) { //nolint:tparallel // Subtests share ex and its mock, so they run in order
	t.Parallel()
	payload := map[string]any{"category": cLinear, "request": []any{
		map[string]any{"symbol": "BTCUSDT", "side": "Buy", "orderType": "Limit", "qty": "0.001", "price": "82000", "orderLinkId": "batch-000"},
		map[string]any{"symbol": "BTCUSDT", "side": "Buy", "orderType": "Limit", "qty": "0.001", "price": "82000", "orderLinkId": "batch-001"},
	}}
	_, err := websocketTestInstance(t).sendWebsocketBatchOrderRequest(t.Context(), "order.create-batch", cLinear, 2, payload, wsCreateBatchOrderEPL)
	require.ErrorIs(t, err, websocket.ErrNotConnected, "sendWebsocketBatchOrderRequest must error without a trade connection")

	m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) { return batchReply(req, "1740453408555"), "" }}
	ex := newTradeStreamExchange(t, m)
	got, err := ex.sendWebsocketBatchOrderRequest(t.Context(), "order.create-batch", cLinear, 2, payload, wsCreateBatchOrderEPL)
	require.NoError(t, err, "sendWebsocketBatchOrderRequest must not error")
	assert.Equal(t, batchResults(time.UnixMilli(1740453408555)), got, "sendWebsocketBatchOrderRequest should pair each order's result with its outcome")
	requests := m.received()
	require.Len(t, requests, 1, "sendWebsocketBatchOrderRequest must send one request over the trade connection")
	assert.Equal(t, "order.create-batch", requests[0].Operation, "sendWebsocketBatchOrderRequest should send the operation")
	assert.Equal(t, payload, requestArgument(t, requests[0]), "sendWebsocketBatchOrderRequest should send the payload as the request's argument")

	// Bybit counts each order of a linear batch against a budget of 10 a second, so a batch of 11 never fits it
	_, err = ex.sendWebsocketBatchOrderRequest(t.Context(), "order.create-batch", cLinear, 11, payload, wsCreateBatchOrderEPL)
	require.ErrorIs(t, err, request.ErrWeightExceedsBudget, "sendWebsocketBatchOrderRequest must not send a batch of more orders than its budget admits")
	assert.Len(t, m.received(), 1, "sendWebsocketBatchOrderRequest should send nothing when the rate limit refuses the batch's orders")

	m.setReply(func(req *mockTradeRequest) (string, string) {
		return strings.Replace(batchReply(req, "1740453408555"), `{"code":0,"msg":"OK"},`, "", 1), ""
	})
	got, err = ex.sendWebsocketBatchOrderRequest(t.Context(), "order.create-batch", cLinear, 2, payload, wsCreateBatchOrderEPL)
	require.ErrorIs(t, err, errBatchOutcomeMismatch, "sendWebsocketBatchOrderRequest must not report results it cannot pair with outcomes")
	assert.Nil(t, got, "sendWebsocketBatchOrderRequest should return no results it cannot pair with outcomes")
	m.setReply(func(req *mockTradeRequest) (string, string) {
		return strings.Replace(batchReply(req, "1740453408555"), `{"code":0,"msg":"OK"},`, `{"code":0,"msg":"OK"},{"code":0,"msg":"OK"},`, 1), ""
	})
	got, err = ex.sendWebsocketBatchOrderRequest(t.Context(), "order.create-batch", cLinear, 2, payload, wsCreateBatchOrderEPL)
	require.ErrorIs(t, err, errBatchOutcomeMismatch, "sendWebsocketBatchOrderRequest must not report results when Bybit sends more outcomes than results")
	assert.Nil(t, got, "sendWebsocketBatchOrderRequest should return no results when Bybit sends more outcomes than results")
	// An outcome for each order does not make up for a missing result
	m.setReply(func(req *mockTradeRequest) (string, string) {
		return strings.Replace(batchReply(req, "1740453408555"), `,{"category":"linear","symbol":"BTCUSDT","orderId":"","orderLinkId":"batch-001","createAt":""}`, "", 1), ""
	})
	got, err = ex.sendWebsocketBatchOrderRequest(t.Context(), "order.create-batch", cLinear, 2, payload, wsCreateBatchOrderEPL)
	require.ErrorIs(t, err, errBatchOutcomeMismatch, "sendWebsocketBatchOrderRequest must not report results when Bybit sends fewer results than orders")
	assert.Nil(t, got, "sendWebsocketBatchOrderRequest should return no results when Bybit sends fewer results than orders")
	// The reply holds two results and two outcomes, which cannot be matched to a batch of any other size. Cases share ex
	// and its mock, which the calls after the loop use too, so they run in order
	m.setReply(func(req *mockTradeRequest) (string, string) { return batchReply(req, "1740453408555"), "" })
	ctx := t.Context()
	for _, orders := range []int{1, 6} {
		t.Run("a batch of "+strconv.Itoa(orders), func(t *testing.T) {
			got, err = ex.sendWebsocketBatchOrderRequest(ctx, "order.create-batch", cLinear, orders, payload, wsCreateBatchOrderEPL)
			require.ErrorIsf(t, err, errBatchOutcomeMismatch, "sendWebsocketBatchOrderRequest must not report two results for a batch of %d orders", orders)
			assert.Nilf(t, got, "sendWebsocketBatchOrderRequest should return no results for a batch of %d orders", orders)
		})
	}
	// An options batch counts once against a budget, whatever its size
	t.Run("an options batch of more orders than the budget", func(t *testing.T) {
		batch := map[string]any{"category": cOption, "request": slices.Repeat([]any{map[string]any{"symbol": "BTC-26NOV24-92000-C", "side": "Buy", "orderType": "Market", "qty": "1"}}, 11)}
		_, err := ex.sendWebsocketBatchOrderRequest(ctx, "order.create-batch", cOption, 11, batch, wsCreateBatchOrderEPL)
		require.ErrorIs(t, err, errBatchOutcomeMismatch, "sendWebsocketBatchOrderRequest must send the batch, and find too few results in the reply")
	})

	m.setReply(refusedBatchReply)
	got, err = ex.sendWebsocketBatchOrderRequest(t.Context(), "order.create-batch", cLinear, 2, payload, wsCreateBatchOrderEPL)
	require.ErrorIs(t, err, errAPIResponse, "sendWebsocketBatchOrderRequest must report Bybit's error")
	assert.Nil(t, got, "sendWebsocketBatchOrderRequest should return no results for a refused request")
}

func TestWebsocketTradeRequestHeaderJSON(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(&WebsocketTradeRequestHeader{TimestampInMilliseconds: "1711001595207", ReceiveWindowInMilliseconds: "8000", Referer: "broker-001"})
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{"X-BAPI-TIMESTAMP":"1711001595207","X-BAPI-RECV-WINDOW":"8000","Referer":"broker-001"}`, string(data), "WebsocketTradeRequestHeader should marshal to Bybit's header names")
	data, err = json.Marshal(&WebsocketTradeRequestHeader{TimestampInMilliseconds: "1711001595207"})
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{"X-BAPI-TIMESTAMP":"1711001595207"}`, string(data), "WebsocketTradeRequestHeader should leave out an unset receive window and referer")
}

func TestTimedTradeRequestStampSendTime(t *testing.T) {
	t.Parallel()
	newRequest := func(timestamp string) *WebsocketTradeRequest {
		return &WebsocketTradeRequest{
			RequestID: "test-001",
			Header:    &WebsocketTradeRequestHeader{TimestampInMilliseconds: timestamp, ReceiveWindowInMilliseconds: "8000"},
			Operation: "order.create",
			Arguments: []any{map[string]any{"category": cLinear}},
		}
	}
	r := newRequest("1711001595207")
	assert.Equal(t, newRequest("1711001600123"), timedTradeRequest{r}.StampSendTime(time.Unix(0, 1711001600123456789)), "StampSendTime should return the request stamped with its send time in milliseconds")
	assert.Equal(t, newRequest("1711001595207"), r, "StampSendTime should leave the request unchanged")
	// A connection that does not stamp requests sends the timed request as it is
	timed, err := json.Marshal(timedTradeRequest{r})
	require.NoError(t, err, "Marshal must not error")
	plain, err := json.Marshal(r)
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, string(plain), string(timed), "a timed request should marshal as the request it holds")
	_, stamped := any(r).(websocket.SendTimeStamper)
	assert.False(t, stamped, "WebsocketTradeRequest should not implement SendTimeStamper, so that a type embedding it is sent whole")
}

func TestSendWebsocketTradeRequest(t *testing.T) {
	t.Parallel()
	t.Run("stamps when sent", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		stamps := make(map[string]string)
		m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
			mu.Lock()
			stamps[string(req.Arguments[0])] = req.Header["X-BAPI-TIMESTAMP"]
			mu.Unlock()
			return orderReply(req, `{"orderId":"c1956690-b731-4191-97c0-94b00422231b","orderLinkId":""}`), ""
		}}
		ex := newTradeStreamExchange(t, m)
		conn, err := ex.Websocket.GetConnection(OutboundTradeConnection)
		require.NoError(t, err, "GetConnection must not error")
		// A rate limit barrier holds the first request back until the second joins it, as a rate limit wait would. Their
		// endpoint has no budget, so they take nothing from the order budgets other tests draw on. The deadline ends both
		// requests should the barrier never admit them
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		contexts, err := request.NewRateLimitBarrierContexts(ctx, 2)
		require.NoError(t, err, "NewRateLimitBarrierContexts must not error")
		held := make(chan error, 1)
		go func() {
			_, err := sendWebsocketTradeRequest[OrderResponse](contexts[0], ex, conn, "order.create", "held", wsSubscriptionEPL)
			held <- err
		}()
		time.Sleep(100 * time.Millisecond)
		joined := time.Now()
		_, err = sendWebsocketTradeRequest[OrderResponse](contexts[1], ex, conn, "order.create", "joining", wsSubscriptionEPL)
		require.NoError(t, err, "sendWebsocketTradeRequest must not error")
		require.NoError(t, awaitError(t, held, "the held request must return within a minute"), "sendWebsocketTradeRequest must not error for the held request")
		mu.Lock()
		defer mu.Unlock()
		stamp, err := strconv.ParseInt(stamps[`"held"`], 10, 64)
		require.NoError(t, err, "the held request's timestamp must be Unix milliseconds")
		assert.GreaterOrEqual(t, stamp, joined.UnixMilli(), "a request held back by its rate limit should be stamped when it is sent, not when it was made")
	})
	conn := &FixtureConnection{sendMessageReturnResponseOverride: []byte(`{"reqId":"1","retCode":0,"retMsg":"OK","op":"order.create","data":{"orderId":"a4c1718e-fe53-4659-a118-1f6ecce04ad9","orderLinkId":"test-005"},"retExtInfo":{},"header":{"X-Bapi-Limit":"10","X-Bapi-Limit-Status":"9","X-Bapi-Limit-Reset-Timestamp":"1711001595208","Traceid":"38b7977b430f9bd228f4b19724794dfd","Timenow":"1711001595209"},"connId":"cnt5leec0hvan15eukcg-2v"}`)}
	resp, err := sendWebsocketTradeRequest[OrderResponse](t.Context(), e, conn, "order.create", map[string]any{"category": cLinear}, wsCreateOrderEPL)
	require.NoError(t, err, "sendWebsocketTradeRequest must not error")
	exp := &WebsocketTradeResponse[OrderResponse]{
		RequestID:     "1",
		ReturnMessage: "OK",
		Operation:     "order.create",
		Data:          OrderResponse{OrderID: "a4c1718e-fe53-4659-a118-1f6ecce04ad9", OrderLinkID: "test-005"},
		Header: WebsocketTradeResponseHeader{
			TraceID:             "38b7977b430f9bd228f4b19724794dfd",
			TimeNow:             types.Time(time.UnixMilli(1711001595209)),
			Limit:               10,
			LimitStatus:         9,
			LimitResetTimestamp: types.Time(time.UnixMilli(1711001595208)),
		},
		ConnectionID: "cnt5leec0hvan15eukcg-2v",
	}
	assert.Equal(t, exp, resp, "sendWebsocketTradeRequest should decode every reply field")
	require.Len(t, conn.sent, 1, "sendWebsocketTradeRequest must send one request")
	sent, ok := conn.sent[0].(timedTradeRequest)
	require.True(t, ok, "sendWebsocketTradeRequest must send a request the trade connection stamps when it sends it")
	req := sent.WebsocketTradeRequest
	assert.Equal(t, "order.create", req.Operation, "request operation should be kept")
	assert.NotEmpty(t, req.RequestID, "request should carry a request ID")
	require.NotNil(t, req.Header, "request must carry headers")
	assert.NotEmpty(t, req.Header.TimestampInMilliseconds, "request should carry a timestamp header")
	assert.Equal(t, []any{map[string]any{"category": cLinear}}, req.Arguments, "request should carry its argument")

	_, err = sendWebsocketTradeRequest[OrderResponse](t.Context(), e, &FixtureConnection{reply: func(any) ([]byte, error) { return nil, errors.New("connection lost") }}, "order.create", nil, wsCreateOrderEPL)
	require.ErrorContains(t, err, "connection lost", "sendWebsocketTradeRequest must return a failed send")
	_, err = sendWebsocketTradeRequest[OrderResponse](t.Context(), e, &FixtureConnection{sendMessageReturnResponseOverride: []byte(`{"retCode":"0"}`)}, "order.create", nil, wsCreateOrderEPL)
	require.Error(t, err, "sendWebsocketTradeRequest must error for an undecodable reply")
	// A null reply carries no return code, so it does not confirm the order was accepted
	_, err = sendWebsocketTradeRequest[OrderResponse](t.Context(), e, &FixtureConnection{sendMessageReturnResponseOverride: []byte(`null`)}, "order.create", nil, wsCreateOrderEPL)
	require.ErrorIs(t, err, common.ErrNoResponse, "sendWebsocketTradeRequest must not accept a null reply")
}

func TestWebsocketSubmitOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketSubmitOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketSubmitOrder must reject a nil order")
	_, err = e.WebsocketSubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Margin, Side: order.Buy, Type: order.Limit, Amount: 1, Price: 1})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketSubmitOrder must refuse an asset websocket order entry does not trade before sending")
	s := &order.Submit{Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 0.0001}
	_, err = e.WebsocketSubmitOrder(t.Context(), s)
	require.ErrorIs(t, err, order.ErrAmountMustBeSet, "WebsocketSubmitOrder must require a quote amount for a spot market buy")
	_, err = e.WebsocketSubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Market, Amount: 0.0001, TimeInForce: order.FillOrKill})
	require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "WebsocketSubmitOrder must refuse a time in force Bybit cannot honour before sending")
	_, err = e.WebsocketSubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 82650, Amount: 0.0001})
	require.ErrorIs(t, err, websocket.ErrNotConnected, "WebsocketSubmitOrder must not fall back to REST without a trade connection")
	// An order naming a margin type or a leverage Bybit cannot apply is refused before anything goes over the trade
	// connection, while the orders it can apply are placed
	refusing := newTradeStreamExchange(t, &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
		assert.Failf(t, "nothing should be sent", "%s was sent for an order WebsocketSubmitOrder refuses", req.Operation)
		return orderReply(req, `{"orderId":"2290000000123456790","orderLinkId":""}`), ""
	}})
	accepting := newTradeStreamExchange(t, &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
		return orderReply(req, `{"orderId":"2290000000123456791","orderLinkId":""}`), ""
	}})
	for _, a := range []struct {
		asset asset.Item
		pair  currency.Pair
	}{
		{asset.Spot, currency.NewBTCUSDT()},
		{asset.USDTMarginedFutures, currency.NewBTCUSDT()},
		{asset.USDCMarginedFutures, currency.NewPair(currency.BTC, currency.PERP)},
		{asset.CoinMarginedFutures, currency.NewBTCUSD()},
		{asset.Options, fixtureOptionPair},
	} {
		for name, tc := range unappliedSubmissions(refusing.Name, a.asset, a.pair) {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, err := refusing.WebsocketSubmitOrder(t.Context(), tc.submit)
				assert.ErrorIs(t, err, tc.err, "WebsocketSubmitOrder should refuse an order Bybit cannot apply")
			})
		}
		for name, submit := range appliedSubmissions(accepting.Name, a.asset, a.pair) {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, err := accepting.WebsocketSubmitOrder(t.Context(), submit)
				assert.NoError(t, err, "WebsocketSubmitOrder should place an order Bybit can apply")
			})
		}
	}
	for name, side := range sidesBothWays {
		t.Run("spot market order sided "+name, func(t *testing.T) {
			t.Parallel()
			_, err := refusing.WebsocketSubmitOrder(t.Context(), &order.Submit{Exchange: refusing.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: side, Type: order.Market, Amount: 25})
			assert.ErrorIs(t, err, order.ErrSideIsInvalid, "WebsocketSubmitOrder should refuse a side that trades both ways")
		})
	}
	for name, modes := range limitExitsWithoutPrice {
		t.Run("spot order with "+name, func(t *testing.T) {
			t.Parallel()
			_, err := refusing.WebsocketSubmitOrder(t.Context(), &order.Submit{Exchange: refusing.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 82650, Amount: 0.0001, RiskManagementModes: modes})
			assert.ErrorIs(t, err, errLimitPriceRequired, "WebsocketSubmitOrder should refuse a limit take profit or stop loss without its limit price")
		})
	}
	t.Run("spot stop limit order without a price", func(t *testing.T) {
		t.Parallel()
		_, err := refusing.WebsocketSubmitOrder(t.Context(), &order.Submit{Exchange: refusing.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.StopLimit, TriggerPrice: 75000, Amount: 0.0001})
		assert.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder, "WebsocketSubmitOrder should refuse a stop limit order without a price")
	})
	sizedMock := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
		return orderReply(req, `{"orderId":"2290000000123456792","orderLinkId":""}`), ""
	}}
	sized := newTradeStreamExchange(t, sizedMock)
	for _, tc := range sizedSubmissions(sized.Name) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, err := sized.WebsocketSubmitOrder(t.Context(), tc.submit)
			require.NoError(t, err, "WebsocketSubmitOrder must not error")
			var placed map[string]any
			for _, req := range sizedMock.received() {
				if arg := requestArgument(t, req); arg["orderLinkId"] == tc.submit.ClientOrderID {
					placed = arg
				}
			}
			require.NotNil(t, placed, "WebsocketSubmitOrder must send the order")
			tc.assertSent(t, placed)
			assert.Equal(t, tc.amount, resp.Amount, "WebsocketSubmitOrder should report only the base amount it sent")
			assert.Equal(t, tc.quoteAmount, resp.QuoteAmount, "WebsocketSubmitOrder should report the quote amount")
		})
	}

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ex := getWebsocketInstance(t)
		s.Type = order.Limit
		s.Price = 55000
		got, err := ex.WebsocketSubmitOrder(t.Context(), s)
		require.NoError(t, err, "WebsocketSubmitOrder must not error")
		assert.NotEmpty(t, got.OrderID, "WebsocketSubmitOrder should return the order ID")
		return
	}
	m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
		return orderReply(req, `{"orderId":"2290000000123456789","orderLinkId":"spot-buy-001"}`), ""
	}}
	ex := newTradeStreamExchange(t, m)
	s.Exchange = ex.Name
	s.Type = order.Limit
	s.Price = 82650
	s.ClientOrderID = "spot-buy-001"
	got, err := ex.WebsocketSubmitOrder(t.Context(), s)
	require.NoError(t, err, "WebsocketSubmitOrder must not error")
	assert.Equal(t, "2290000000123456789", got.OrderID, "WebsocketSubmitOrder should return the order ID")
	assert.Equal(t, "spot-buy-001", got.ClientOrderID, "WebsocketSubmitOrder should return the client order ID")
	assert.Equal(t, order.New, got.Status, "WebsocketSubmitOrder should report a new order, as SubmitOrder does")
	requests := m.received()
	require.Len(t, requests, 1, "WebsocketSubmitOrder must send one request over the trade connection")
	assert.Equal(t, "order.create", requests[0].Operation, "WebsocketSubmitOrder should create the order over the trade connection")
	// A limit order with a trigger price is placed as a conditional order, and reported as the stop limit order it is
	conditional := *s
	conditional.TriggerPrice = 90000
	got, err = ex.WebsocketSubmitOrder(t.Context(), &conditional)
	require.NoError(t, err, "WebsocketSubmitOrder must not error for a limit order with a trigger price")
	assert.Equal(t, order.StopLimit, got.Type, "WebsocketSubmitOrder should report a limit order with a trigger price as a stop limit order")
	// A market order is not filled when Bybit accepts it, so it is reported as a new order too
	market := *s
	market.Type = order.Market
	market.Side = order.Sell
	market.Price = 0
	got, err = ex.WebsocketSubmitOrder(t.Context(), &market)
	require.NoError(t, err, "WebsocketSubmitOrder must not error for a market order")
	assert.Equal(t, order.New, got.Status, "WebsocketSubmitOrder should report a market order as a new order")
	// Bybit requires a client order ID on every options order, so WebsocketSubmitOrder returns the one it generated and sent
	option := &order.Submit{Exchange: ex.Name, Pair: currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"), AssetType: asset.Options, Side: order.Sell, Type: order.Limit, Price: 500, Amount: 0.01}
	got, err = ex.WebsocketSubmitOrder(t.Context(), option)
	require.NoError(t, err, "WebsocketSubmitOrder must not error for an options order without a client order ID")
	requests = m.received()
	sent := requestArgument(t, requests[len(requests)-1])["orderLinkId"]
	assert.NotEmpty(t, sent, "WebsocketSubmitOrder should send a client order ID with an options order")
	assert.Equal(t, sent, got.ClientOrderID, "WebsocketSubmitOrder should return the client order ID it sent")

	// Bybit refuses an order the account cannot pay for
	m.setReply(func(req *mockTradeRequest) (string, string) {
		return `{"reqId":"` + req.RequestID + `","retCode":170131,"retMsg":"Balance insufficient","op":"order.create","connId":"cnt5leec0hvan15eukcg-2v"}`, ""
	})
	_, err = ex.WebsocketSubmitOrder(t.Context(), s)
	require.ErrorIs(t, err, errAPIResponse, "WebsocketSubmitOrder must return Bybit's refusal")
	assert.ErrorContains(t, err, "Balance insufficient", "WebsocketSubmitOrder should return Bybit's reason")
	m.setReply(func(req *mockTradeRequest) (string, string) {
		return orderReply(req, `{"orderId":"","orderLinkId":"spot-buy-001"}`), ""
	})
	_, err = ex.WebsocketSubmitOrder(t.Context(), s)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "WebsocketSubmitOrder must not report an order accepted without Bybit's order ID")
}

func TestWebsocketModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketModifyOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketModifyOrder must reject a nil modification")
	_, err = e.WebsocketModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.Margin, OrderID: "1"})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketModifyOrder must refuse an asset websocket order entry does not trade before sending")
	mod := &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Amount: 0.5, OrderID: "c1956690-b731-4191-97c0-94b00422231b"}
	_, err = e.WebsocketModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Amount: 0.5})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "WebsocketModifyOrder must require an order ID or client order ID")
	_, err = e.WebsocketModifyOrder(t.Context(), mod)
	require.ErrorIs(t, err, websocket.ErrNotConnected, "WebsocketModifyOrder must not fall back to REST without a trade connection")
	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ex := getWebsocketInstance(t)
		_, err = ex.WebsocketModifyOrder(t.Context(), mod)
		require.ErrorIs(t, err, order.ErrOrderNotFound, "WebsocketModifyOrder must report an unknown order as not found")
		return
	}
	m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
		return orderReply(req, `{"orderId":"c1956690-b731-4191-97c0-94b00422231b","orderLinkId":"linear-tp-001"}`), ""
	}}
	ex := newTradeStreamExchange(t, m)
	got, err := ex.WebsocketModifyOrder(t.Context(), mod)
	require.NoError(t, err, "WebsocketModifyOrder must not error")
	assert.Equal(t, "c1956690-b731-4191-97c0-94b00422231b", got.OrderID, "WebsocketModifyOrder should return the order ID")
	assert.Equal(t, 0.5, got.Amount, "WebsocketModifyOrder should return the requested amount")
	requests := m.received()
	require.Len(t, requests, 1, "WebsocketModifyOrder must send one request over the trade connection")
	assert.Equal(t, "order.amend", requests[0].Operation, "WebsocketModifyOrder should amend the order over the trade connection")

	for name, tc := range unpricedChanges() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			accepting := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
				return orderReply(req, `{"orderId":"c1956690-b731-4191-97c0-94b00422231b","orderLinkId":""}`), ""
			}}
			amending := newTradeStreamExchange(t, accepting)
			for _, change := range []*order.Modify{tc.change, mod, tc.change} {
				_, err := amending.WebsocketModifyOrder(t.Context(), change)
				require.NoError(t, err, "WebsocketModifyOrder must not error")
			}
			requests := accepting.received()
			require.Len(t, requests, 3, "WebsocketModifyOrder must send one request for each change")
			assert.Equal(t, tc.sent, requestArgument(t, requests[0]), "WebsocketModifyOrder should send the mode and trigger types without their prices")
			assert.Equal(t, tc.sent, requestArgument(t, requests[2]), "WebsocketModifyOrder should send nothing of the order's previous change")
		})
	}

	// An amendment by client order ID alone takes the order ID from Bybit's acceptance
	got, err = ex.WebsocketModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Amount: 0.5, ClientOrderID: "linear-tp-001"})
	require.NoError(t, err, "WebsocketModifyOrder must not error for an amendment by client order ID")
	assert.Equal(t, "c1956690-b731-4191-97c0-94b00422231b", got.OrderID, "WebsocketModifyOrder should return the order ID Bybit amended")

	// A filled order can no longer be amended
	m.setReply(func(req *mockTradeRequest) (string, string) {
		return `{"reqId":"` + req.RequestID + `","retCode":110001,"retMsg":"Order does not exist","op":"order.amend","connId":"cnt5leec0hvan15eukcg-2v"}`, ""
	})
	_, err = ex.WebsocketModifyOrder(t.Context(), mod)
	require.ErrorIs(t, err, order.ErrOrderNotFound, "WebsocketModifyOrder must report an order Bybit cannot find")
}

func TestWebsocketCancelOrder(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.WebsocketCancelOrder(t.Context(), nil), common.ErrNilPointer, "WebsocketCancelOrder must reject a nil cancellation")
	err := e.WebsocketCancelOrder(t.Context(), &order.Cancel{OrderID: "1", Pair: currency.NewBTCUSDT(), AssetType: asset.Margin})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "WebsocketCancelOrder must refuse an asset websocket order entry does not trade before sending")
	cancel := &order.Cancel{OrderID: "2290000000123456789", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot}
	err = e.WebsocketCancelOrder(t.Context(), &order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "WebsocketCancelOrder must require an order ID or client order ID")
	require.ErrorIs(t, e.WebsocketCancelOrder(t.Context(), cancel), websocket.ErrNotConnected, "WebsocketCancelOrder must not fall back to REST without a trade connection")
	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ex := getWebsocketInstance(t)
		require.ErrorIs(t, ex.WebsocketCancelOrder(t.Context(), cancel), order.ErrOrderNotFound, "WebsocketCancelOrder must report an unknown order as not found")
		return
	}
	m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
		return orderReply(req, `{"orderId":"2290000000123456789","orderLinkId":"spot-buy-001"}`), ""
	}}
	ex := newTradeStreamExchange(t, m)
	require.NoError(t, ex.WebsocketCancelOrder(t.Context(), cancel), "WebsocketCancelOrder must not error")
	requests := m.received()
	require.Len(t, requests, 1, "WebsocketCancelOrder must send one request over the trade connection")
	assert.Equal(t, "order.cancel", requests[0].Operation, "WebsocketCancelOrder should cancel the order over the trade connection")

	// A filled order can no longer be cancelled
	m.setReply(func(req *mockTradeRequest) (string, string) {
		return `{"reqId":"` + req.RequestID + `","retCode":110001,"retMsg":"Order does not exist","op":"order.cancel","connId":"cnt5leec0hvan15eukcg-2v"}`, ""
	})
	require.ErrorIs(t, ex.WebsocketCancelOrder(t.Context(), cancel), order.ErrOrderNotFound, "WebsocketCancelOrder must report an order Bybit cannot find")

	// A spot stop order Bybit cannot find among TP/SL orders is looked for among conditional orders, and then among
	// ordinary orders, which either joins when it triggers
	var mu sync.Mutex
	var found string
	var filters []string
	m.setReply(func(req *mockTradeRequest) (string, string) {
		var arg struct {
			OrderFilter string `json:"orderFilter"`
		}
		assert.NoError(t, json.Unmarshal(req.Arguments[0], &arg), "decoding the cancellation should not error")
		mu.Lock()
		defer mu.Unlock()
		filters = append(filters, arg.OrderFilter)
		if arg.OrderFilter == found {
			return orderReply(req, `{"orderId":"2290000000123456790","orderLinkId":""}`), ""
		}
		return `{"reqId":"` + req.RequestID + `","retCode":170213,"retMsg":"Order does not exist.","op":"order.cancel","connId":"cnt5leec0hvan15eukcg-2v"}`, ""
	})
	stop := &order.Cancel{OrderID: "2290000000123456790", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Type: order.StopMarket}
	for _, exp := range [][]string{{"tpslOrder"}, {"tpslOrder", "StopOrder"}, {"tpslOrder", "StopOrder", "Order"}} {
		mu.Lock()
		found, filters = exp[len(exp)-1], nil
		mu.Unlock()
		require.NoErrorf(t, ex.WebsocketCancelOrder(t.Context(), stop), "WebsocketCancelOrder must cancel a spot stop order Bybit finds under %s", exp[len(exp)-1])
		mu.Lock()
		assert.Equal(t, exp, filters, "WebsocketCancelOrder should look for a spot stop order under each filter in turn")
		mu.Unlock()
	}

	for _, sent := range []int32{1, 2} {
		t.Run(fmt.Sprintf("a spot stop order whose trade connection is replaced after cancellation %d", sent), func(t *testing.T) {
			t.Parallel()
			m := &tradeStreamMock{reply: func(req *mockTradeRequest) (string, string) {
				return `{"reqId":"` + req.RequestID + `","retCode":170213,"retMsg":"Order does not exist.","op":"order.cancel"}`, ""
			}}
			ex := newTradeOnlyExchange(t, m, func(ex *Exchange, setup *websocket.ConnectionSetup) {
				var replies atomic.Int32
				setup.ConnectionLevelReporter = replyReporter(func(req []byte) {
					if bytes.Contains(req, []byte("order.cancel")) && replies.Add(1) == sent {
						assert.NoError(t, ex.Websocket.Shutdown(), "Shutdown should not error")
						assert.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect should not error")
					}
				})
			})
			err := ex.WebsocketCancelOrder(t.Context(), stop)
			require.ErrorContains(t, err, "websocket connection is disconnected", "WebsocketCancelOrder must report that the connection it began with is gone")
			assert.Len(t, m.received(), int(sent), "WebsocketCancelOrder should send nothing over the new connection, which another account may be logged in to")
		})
	}
}

// replyReporter is a websocket.Reporter that is called with a request once its reply is in, before its sender goes on
type replyReporter func(req []byte)

func (r replyReporter) Latency(_ string, req []byte, _ time.Duration) { r(req) }

// getWebsocketInstance returns a websocket instance copy for live bi-directional testing
func getWebsocketInstance(t *testing.T) *Exchange {
	t.Helper()
	pairs := &e.CurrencyPairs
	ex := new(Exchange)
	require.NoError(t, testexch.SetupWithConfig(ex, func(c *config.Exchange) {
		c.API.AuthenticatedSupport = true
		c.API.AuthenticatedWebsocketSupport = true
		c.API.Credentials.Key = apiCredentials.Key
		c.API.Credentials.Secret = apiCredentials.Secret
	}), "SetupWithConfig must not error")
	ex.CurrencyPairs.Load(pairs)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	return ex
}
