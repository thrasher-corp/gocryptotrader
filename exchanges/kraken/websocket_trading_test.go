package kraken

import (
	"context"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
)

// wsTradingTestToken is the websocket token the trading tests hold
const wsTradingTestToken = "G38a1tGFzqGiUCmnegBcm8d4nfP3tytiNQz6tkCBYXY"

// liveUnknownOrderID is a made-up order ID in Kraken's format, which live cases ask Kraken to change or cancel,
// expecting its refusal
const liveUnknownOrderID = "OAAAAA-AAAAA-AAAAAA"

// newLiveWsTradingTestExchange returns an exchange whose private connection is connected to Kraken with ctx, for a
// websocket trading method's live case. It skips mock tests, whose local servers answer these methods, and live tests
// without credentials or permission to manipulate real orders
func newLiveWsTradingTestExchange(ctx context.Context, t *testing.T) *Exchange {
	t.Helper()
	if mockTests {
		t.Skip("Local servers answer the websocket trading methods in mock tests")
	}
	ex := newTestExchange(t)
	sharedtestvalues.SkipTestIfCredentialsUnset(t, ex, canManipulateRealOrders)
	ex.Features.Subscriptions = subscription.List{}
	useTestWebsocket(t, ex, "", wsPrivateConnection)
	ex.Websocket.SetSubscriptionsNotRequired()
	require.NoError(t, ex.Websocket.Connect(ctx), "Connect must not error")
	return ex
}

// newWsTradingTestExchange returns an exchange whose private connection is served by a mock server, which checks that
// each request has an ID of its own and, unless exp is empty, is exp without its req_id, and answers with replies, setting
// their req_id to the request's
func newWsTradingTestExchange(t *testing.T, exp string, replies ...string) *Exchange {
	t.Helper()
	var ids sync.Map
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	useTestWebsocketToken(ex)
	mock := func(tb testing.TB, msg []byte, w *gws.Conn) error {
		tb.Helper()
		reqID, err := jsonparser.GetInt(msg, "req_id")
		if err != nil {
			return err
		}
		assert.NotZero(tb, reqID, "request should have an ID")
		_, used := ids.LoadOrStore(reqID, true)
		assert.False(tb, used, "request should have an ID of its own, which tells its replies from another request's")
		if exp != "" {
			assert.JSONEq(tb, exp, string(jsonparser.Delete(slices.Clone(msg), "req_id")), "request should be the expected one")
		}
		for _, r := range replies {
			reply, err := jsonparser.Set([]byte(r), []byte(strconv.FormatInt(reqID, 10)), "req_id")
			if err != nil {
				return err
			}
			if err := w.WriteMessage(gws.TextMessage, reply); err != nil {
				return err
			}
		}
		return nil
	}
	connectTestWebsocket(t, ex, wsPrivateConnection, mock)
	return ex
}

// testRefusedWebsocketRequest checks that call returns the error of a request refused in a reply naming method
func testRefusedWebsocketRequest(t *testing.T, method string, call func(*Exchange) error) {
	t.Helper()
	ex := newWsTradingTestExchange(t, "", `{"method":"`+method+`","success":false,"error":"EGeneral:Permission denied"}`)
	assert.ErrorIs(t, call(ex), request.ErrAuthRequestFailed, "a refused request's error should be returned")
}

// wsTestTime parses an RFC3339 time
func wsTestTime(tb testing.TB, s string) time.Time {
	tb.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	require.NoErrorf(tb, err, "Parse must not error for %s", s)
	return v
}

func TestWebsocketAddOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketAddOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketAddOrder must reject a nil request")
	valid := WebsocketOrder{OrderType: "limit", Side: "buy", Quantity: 1, LimitPrice: 26500}
	// Serial, so the cases run before the calls below to the same method
	for _, tc := range []struct {
		name string
		req  *WebsocketAddOrderRequest
		err  error
	}{
		{"pair", &WebsocketAddOrderRequest{Order: valid}, currency.ErrCurrencyPairEmpty},
		{"pair without a quote", &WebsocketAddOrderRequest{Pair: partialTestPairs[0], Order: valid}, currency.ErrCurrencyPairEmpty},
		{"pair without a base", &WebsocketAddOrderRequest{Pair: partialTestPairs[1], Order: valid}, currency.ErrCurrencyPairEmpty},
		{"pair with a pair name", &WebsocketAddOrderRequest{Pair: spotTestPair, PairName: "AAPLx/USD", Order: valid}, errPairNameConflict},
		{"order type", &WebsocketAddOrderRequest{Pair: spotTestPair, Order: WebsocketOrder{Side: "buy", Quantity: 1}}, order.ErrTypeIsInvalid},
		{"side", &WebsocketAddOrderRequest{Pair: spotTestPair, Order: WebsocketOrder{OrderType: "market", Quantity: 1}}, order.ErrSideIsInvalid},
		{"quantity", &WebsocketAddOrderRequest{Pair: spotTestPair, Order: WebsocketOrder{OrderType: "market", Side: "buy"}}, order.ErrAmountIsInvalid},
		{"identifiers", &WebsocketAddOrderRequest{Pair: spotTestPair, Order: WebsocketOrder{OrderType: "market", Side: "buy", Quantity: 1, ClientOrderID: "a", UserReference: 1}}, errClientOrderIDWithUserReference},
		{"expiry", &WebsocketAddOrderRequest{Pair: spotTestPair, Order: WebsocketOrder{OrderType: "limit", Side: "buy", Quantity: 1, LimitPrice: 26500, TimeInForce: "gtd"}}, order.ErrInvalidTimeInForce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.WebsocketAddOrder(t.Context(), tc.req)
			assert.ErrorIsf(t, err, tc.err, "WebsocketAddOrder should reject the %s", tc.name)
		})
	}

	ex := newWsTradingTestExchange(t,
		`{"method":"add_order","params":{"order_type":"stop-loss-limit","side":"buy","order_qty":1.2,"limit_price":28400,"limit_price_type":"static","triggers":{"reference":"last","price":28410,"price_type":"static"},"time_in_force":"gtd","margin":true,"post_only":true,"reduce_only":true,"effective_time":"2026-10-09T10:00:00Z","expire_time":"2026-10-10T10:00:00Z","cl_ord_id":"2c6be801-1f53-4f79-a0bb-4ea1c95dfae9","conditional":{"order_type":"take-profit-limit","limit_price":30000,"limit_price_type":"static","trigger_price":29900,"trigger_price_type":"static"},"display_qty":0.5,"fee_preference":"quote","stp_type":"cancel_newest","cash_order_qty":34000,"sender_sub_id":"trader-7","symbol":"BTC/USD","deadline":"2026-10-09T09:59:59.5Z","validate":true,"token":"`+wsTradingTestToken+`"}}`,
		`{"method":"add_order","result":{"order_id":"AA5JGQ-SBMRC-SCJ7J7","cl_ord_id":"2c6be801-1f53-4f79-a0bb-4ea1c95dfae9","warnings":["Order validated but not placed"]},"success":true,"time_in":"2023-09-21T14:15:07.197274Z","time_out":"2023-09-21T14:15:07.205301Z"}`,
	)
	sydney := time.FixedZone("AEST", 10*60*60)
	result, err := ex.WebsocketAddOrder(t.Context(), &WebsocketAddOrderRequest{
		Pair: spotTestPair,
		Order: WebsocketOrder{
			OrderType:           "stop-loss-limit",
			Side:                "buy",
			Quantity:            1.2,
			LimitPrice:          28400,
			LimitPriceType:      "static",
			Triggers:            &WebsocketOrderTriggers{Reference: "last", Price: 28410, PriceType: "static"},
			TimeInForce:         "gtd",
			Margin:              true,
			PostOnly:            true,
			ReduceOnly:          true,
			EffectiveTime:       time.Date(2026, 10, 9, 20, 0, 0, 0, sydney),
			ExpireTime:          time.Date(2026, 10, 10, 10, 0, 0, 0, time.UTC),
			ClientOrderID:       "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9",
			Conditional:         &WebsocketConditionalOrder{OrderType: "take-profit-limit", LimitPrice: 30000, LimitPriceType: "static", TriggerPrice: 29900, TriggerPriceType: "static"},
			DisplayQuantity:     0.5,
			FeePreference:       "quote",
			SelfTradePrevention: "cancel_newest",
			CashOrderQuantity:   34000,
			SenderSubID:         "trader-7",
		},
		Deadline: time.Date(2026, 10, 9, 19, 59, 59, 500000000, sydney),
		Validate: true,
	})
	require.NoError(t, err, "WebsocketAddOrder must not error")
	assert.Equal(t, &WebsocketAddOrderResponse{
		OrderID:       "AA5JGQ-SBMRC-SCJ7J7",
		ClientOrderID: "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9",
		Warnings:      []string{"Order validated but not placed"},
		TimeIn:        wsTestTime(t, "2023-09-21T14:15:07.197274Z"),
		TimeOut:       wsTestTime(t, "2023-09-21T14:15:07.205301Z"),
	}, result, "WebsocketAddOrder should decode every field")

	ex = newWsTradingTestExchange(t,
		`{"method":"add_order","params":{"order_type":"limit","side":"buy","limit_price":26500.4,"order_userref":100054,"order_qty":1.2,"symbol":"BTC/USD","token":"`+wsTradingTestToken+`"}}`,
		`{"error":"EOrder:Insufficient funds","method":"add_order","success":false,"time_in":"2023-09-21T14:15:07.197274Z","time_out":"2023-09-21T14:15:07.205301Z"}`,
	)
	_, err = ex.WebsocketAddOrder(t.Context(), &WebsocketAddOrderRequest{Pair: spotTestPair, Order: WebsocketOrder{OrderType: "limit", Side: "buy", Quantity: 1.2, LimitPrice: 26500.4, UserReference: 100054}})
	require.ErrorIs(t, err, errAPIResponse, "WebsocketAddOrder must return a rejection as an API error")
	assert.ErrorContains(t, err, "EOrder:Insufficient funds", "the error should carry Kraken's reason")

	t.Run("pair name", func(t *testing.T) {
		t.Parallel()
		ex := newWsTradingTestExchange(t,
			`{"method":"add_order","params":{"order_type":"limit","side":"buy","order_qty":0.5,"limit_price":230.5,"symbol":"AAPLx/USD","validate":true,"token":"`+wsTradingTestToken+`"}}`,
			`{"method":"add_order","result":{"order_id":"AA5JGQ-SBMRC-SCJ7J7","warnings":["Order validated but not placed"]},"success":true,"time_in":"2023-09-21T14:15:07.197274Z","time_out":"2023-09-21T14:15:07.205301Z"}`,
		)
		result, err := ex.WebsocketAddOrder(t.Context(), &WebsocketAddOrderRequest{
			PairName: "AAPLx/USD",
			Order:    WebsocketOrder{OrderType: "limit", Side: "buy", Quantity: 0.5, LimitPrice: 230.5},
			Validate: true,
		})
		require.NoError(t, err, "WebsocketAddOrder must not error with a pair name")
		assert.Equal(t, &WebsocketAddOrderResponse{
			OrderID:  "AA5JGQ-SBMRC-SCJ7J7",
			Warnings: []string{"Order validated but not placed"},
			TimeIn:   wsTestTime(t, "2023-09-21T14:15:07.197274Z"),
			TimeOut:  wsTestTime(t, "2023-09-21T14:15:07.205301Z"),
		}, result, "WebsocketAddOrder should decode the reply")
	})

	for _, tc := range []struct {
		name, params string
		order        WebsocketOrder
	}{
		{
			name:   "limit price offset of 0",
			params: `"order_type":"trailing-stop-limit","side":"sell","order_qty":0.5,"limit_price":0,"limit_price_type":"quote","triggers":{"price":500,"price_type":"quote"},"conditional":{"order_type":"stop-loss","trigger_price":5,"trigger_price_type":"pct"}`,
			order: WebsocketOrder{
				OrderType: "trailing-stop-limit", Side: "sell", Quantity: 0.5, LimitPriceType: "quote",
				Triggers:    &WebsocketOrderTriggers{Price: 500, PriceType: "quote"},
				Conditional: &WebsocketConditionalOrder{OrderType: "stop-loss", TriggerPrice: 5, TriggerPriceType: "pct"},
			},
		},
		{
			name:   "limit price offset of 0 on its close order",
			params: `"order_type":"market","side":"buy","order_qty":0.5,"conditional":{"order_type":"trailing-stop-limit","limit_price":0,"limit_price_type":"pct","trigger_price":2,"trigger_price_type":"pct"}`,
			order: WebsocketOrder{
				OrderType: "market", Side: "buy", Quantity: 0.5,
				Conditional: &WebsocketConditionalOrder{OrderType: "trailing-stop-limit", LimitPriceType: "pct", TriggerPrice: 2, TriggerPriceType: "pct"},
			},
		},
		{
			name:   "limit close order",
			params: `"order_type":"limit","side":"buy","order_qty":0.5,"limit_price":28400,"conditional":{"order_type":"limit","limit_price":30000}`,
			order: WebsocketOrder{
				OrderType: "limit", Side: "buy", Quantity: 0.5, LimitPrice: 28400,
				Conditional: &WebsocketConditionalOrder{OrderType: "limit", LimitPrice: 30000},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWsTradingTestExchange(t,
				`{"method":"add_order","params":{`+tc.params+`,"symbol":"BTC/USD","token":"`+wsTradingTestToken+`"}}`,
				`{"method":"add_order","result":{"order_id":"AA5JGQ-SBMRC-SCJ7J7"},"success":true}`,
			)
			_, err := ex.WebsocketAddOrder(t.Context(), &WebsocketAddOrderRequest{Pair: spotTestPair, Order: tc.order})
			assert.NoError(t, err, "WebsocketAddOrder should not error")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		ex := newLiveWsTradingTestExchange(t.Context(), t)
		_, err := ex.WebsocketAddOrder(t.Context(), &WebsocketAddOrderRequest{
			Pair:     spotTestPair,
			Order:    WebsocketOrder{OrderType: "limit", Side: "buy", Quantity: 0.0001, LimitPrice: 10000},
			Validate: true,
		})
		assert.NoError(t, err, "WebsocketAddOrder should validate the order without placing it")
	})
}

func TestWebsocketEditOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketEditOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketEditOrder must reject a nil request")
	_, err = e.WebsocketEditOrder(t.Context(), &WebsocketEditOrderRequest{Pair: spotTestPair})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "WebsocketEditOrder must reject a missing order ID")
	_, err = e.WebsocketEditOrder(t.Context(), &WebsocketEditOrderRequest{OrderID: "ORDERX-IDXXX-XXXXX1"})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketEditOrder must reject a missing pair")
	t.Run("pair with a pair name", func(t *testing.T) {
		t.Parallel()
		_, err := e.WebsocketEditOrder(t.Context(), &WebsocketEditOrderRequest{OrderID: "ORDERX-IDXXX-XXXXX1", Pair: spotTestPair, PairName: "AAPLx/USD"})
		assert.ErrorIs(t, err, errPairNameConflict, "WebsocketEditOrder should reject a pair together with a pair name")
	})
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		testRefusedWebsocketRequest(t, "edit_order", func(ex *Exchange) error {
			_, err := ex.WebsocketEditOrder(t.Context(), &WebsocketEditOrderRequest{OrderID: "ORDERX-IDXXX-XXXXX1", Pair: spotTestPair})
			return err
		})
	})
	// Serial, so the cases run before the calls below to the same method
	for _, pair := range partialTestPairs {
		t.Run(pair.String(), func(t *testing.T) {
			_, err = e.WebsocketEditOrder(t.Context(), &WebsocketEditOrderRequest{OrderID: "ORDERX-IDXXX-XXXXX1", Pair: pair})
			require.ErrorIsf(t, err, currency.ErrCurrencyPairEmpty, "WebsocketEditOrder must reject %q, which lacks a base or a quote", pair)
		})
	}
	// Serial, so the cases run before the calls below to the same method
	for _, quantity := range []float64{-1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run(strconv.FormatFloat(quantity, 'g', -1, 64), func(t *testing.T) {
			_, err = e.WebsocketEditOrder(t.Context(), &WebsocketEditOrderRequest{OrderID: "ORDERX-IDXXX-XXXXX1", Pair: spotTestPair, Quantity: quantity})
			require.ErrorIsf(t, err, order.ErrAmountIsInvalid, "WebsocketEditOrder must reject a quantity of %v", quantity)
			_, err = e.WebsocketEditOrder(t.Context(), &WebsocketEditOrderRequest{OrderID: "ORDERX-IDXXX-XXXXX1", Pair: spotTestPair, DisplayQuantity: quantity})
			require.ErrorIsf(t, err, order.ErrAmountIsInvalid, "WebsocketEditOrder must reject a display quantity of %v", quantity)
		})
	}
	_, err = newTestExchange(t).WebsocketEditOrder(t.Context(), &WebsocketEditOrderRequest{OrderID: "ORDERX-IDXXX-XXXXX1", Pair: spotTestPair})
	require.ErrorIs(t, err, websocket.ErrNotConnected, "WebsocketEditOrder must return the error sending the request")
	for _, tc := range []struct {
		param string
		req   *WebsocketEditOrderRequest
	}{
		{"post_only", &WebsocketEditOrderRequest{PostOnly: true}},
		{"reduce_only", &WebsocketEditOrderRequest{ReduceOnly: true}},
		{"validate", &WebsocketEditOrderRequest{Validate: true}},
	} {
		t.Run(tc.param, func(t *testing.T) {
			t.Parallel()
			tc.req.OrderID, tc.req.Pair, tc.req.LimitPrice = "ORDERX-IDXXX-XXXXX1", spotTestPair, 80000
			ex := newWsTradingTestExchange(t,
				`{"method":"edit_order","params":{"order_id":"ORDERX-IDXXX-XXXXX1","symbol":"BTC/USD","limit_price":80000,"`+tc.param+`":true,"token":"`+wsTradingTestToken+`"}}`,
				`{"method":"edit_order","result":{"order_id":"ORDERX-IDXXX-XXXXX2","original_order_id":"ORDERX-IDXXX-XXXXX1"},"success":true}`,
			)
			_, err := ex.WebsocketEditOrder(t.Context(), tc.req)
			assert.NoError(t, err, "WebsocketEditOrder should not error")
		})
	}

	ex := newWsTradingTestExchange(t,
		`{"method":"edit_order","params":{"order_id":"ORDERX-IDXXX-XXXXX1","symbol":"BTC/USD","order_qty":0.2123456789,"limit_price":26500.5,"display_qty":0.1,"fee_preference":"base","post_only":true,"reduce_only":true,"triggers":{"reference":"index","price":-2,"price_type":"pct"},"order_userref":7,"validate":true,"deadline":"2026-10-09T09:59:59Z","token":"`+wsTradingTestToken+`"}}`,
		`{"method":"edit_order","result":{"order_id":"ORDERX-IDXXX-XXXXX2","original_order_id":"ORDERX-IDXXX-XXXXX1","warnings":["Order validated but not placed"]},"success":true,"time_in":"2022-07-15T12:56:09.876488Z","time_out":"2022-07-15T12:56:09.923422Z"}`,
	)
	result, err := ex.WebsocketEditOrder(t.Context(), &WebsocketEditOrderRequest{
		OrderID:         "ORDERX-IDXXX-XXXXX1",
		Pair:            spotTestPair,
		Quantity:        0.2123456789,
		LimitPrice:      26500.5,
		DisplayQuantity: 0.1,
		FeePreference:   "base",
		PostOnly:        true,
		ReduceOnly:      true,
		Triggers:        &WebsocketOrderTriggers{Reference: "index", Price: -2, PriceType: "pct"},
		UserReference:   7,
		Validate:        true,
		Deadline:        time.Date(2026, 10, 9, 9, 59, 59, 0, time.UTC),
	})
	require.NoError(t, err, "WebsocketEditOrder must not error")
	assert.Equal(t, &WebsocketEditOrderResponse{
		OrderID:         "ORDERX-IDXXX-XXXXX2",
		OriginalOrderID: "ORDERX-IDXXX-XXXXX1",
		Warnings:        []string{"Order validated but not placed"},
		TimeIn:          wsTestTime(t, "2022-07-15T12:56:09.876488Z"),
		TimeOut:         wsTestTime(t, "2022-07-15T12:56:09.923422Z"),
	}, result, "WebsocketEditOrder should decode every field")

	t.Run("pair name", func(t *testing.T) {
		t.Parallel()
		ex := newWsTradingTestExchange(t,
			`{"method":"edit_order","params":{"order_id":"ORDERX-IDXXX-XXXXX1","symbol":"AAPLx/USD","order_qty":2,"token":"`+wsTradingTestToken+`"}}`,
			`{"method":"edit_order","result":{"order_id":"ORDERX-IDXXX-XXXXX2","original_order_id":"ORDERX-IDXXX-XXXXX1"},"success":true,"time_in":"2022-07-15T12:56:09.876488Z","time_out":"2022-07-15T12:56:09.923422Z"}`,
		)
		result, err := ex.WebsocketEditOrder(t.Context(), &WebsocketEditOrderRequest{OrderID: "ORDERX-IDXXX-XXXXX1", PairName: "AAPLx/USD", Quantity: 2})
		require.NoError(t, err, "WebsocketEditOrder must not error with a pair name")
		assert.Equal(t, &WebsocketEditOrderResponse{
			OrderID:         "ORDERX-IDXXX-XXXXX2",
			OriginalOrderID: "ORDERX-IDXXX-XXXXX1",
			TimeIn:          wsTestTime(t, "2022-07-15T12:56:09.876488Z"),
			TimeOut:         wsTestTime(t, "2022-07-15T12:56:09.923422Z"),
		}, result, "WebsocketEditOrder should decode the reply")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		ex := newLiveWsTradingTestExchange(t.Context(), t)
		_, err := ex.WebsocketEditOrder(t.Context(), &WebsocketEditOrderRequest{OrderID: liveUnknownOrderID, Pair: spotTestPair, Quantity: 0.0001, LimitPrice: 10000})
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "WebsocketEditOrder should report an order Kraken does not know as not found")
	})
}

func TestWebsocketAmendOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketAmendOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketAmendOrder must reject a nil request")
	_, err = e.WebsocketAmendOrder(t.Context(), &WebsocketAmendOrderRequest{LimitPrice: 1})
	require.ErrorIs(t, err, errOrderIdentifierRequired, "WebsocketAmendOrder must reject a request without an identifier")
	_, err = e.WebsocketAmendOrder(t.Context(), &WebsocketAmendOrderRequest{OrderID: "OAIYAU-LGI3M-PFM5VW", ClientOrderID: "a", LimitPrice: 1})
	require.ErrorIs(t, err, errOrderIdentifierRequired, "WebsocketAmendOrder must reject a request with both identifiers")
	t.Run("pair with a pair name", func(t *testing.T) {
		t.Parallel()
		_, err := e.WebsocketAmendOrder(t.Context(), &WebsocketAmendOrderRequest{OrderID: "OAIYAU-LGI3M-PFM5VW", LimitPrice: 1, Pair: spotTestPair, PairName: "TSLAx/USD"})
		assert.ErrorIs(t, err, errPairNameConflict, "WebsocketAmendOrder should reject a pair together with a pair name")
	})
	// Serial, so the cases run before the calls below to the same method
	for _, pair := range partialTestPairs {
		t.Run(pair.String(), func(t *testing.T) {
			_, err = e.WebsocketAmendOrder(t.Context(), &WebsocketAmendOrderRequest{OrderID: "OAIYAU-LGI3M-PFM5VW", LimitPrice: 1, Pair: pair})
			require.ErrorIsf(t, err, currency.ErrCurrencyCodeEmpty, "WebsocketAmendOrder must reject %q, which lacks a base or a quote", pair)
		})
	}
	// Serial, so the cases run before the calls below to the same method
	for _, quantity := range []float64{-1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run(strconv.FormatFloat(quantity, 'g', -1, 64), func(t *testing.T) {
			_, err = e.WebsocketAmendOrder(t.Context(), &WebsocketAmendOrderRequest{OrderID: "OAIYAU-LGI3M-PFM5VW", Quantity: quantity})
			require.ErrorIsf(t, err, order.ErrAmountIsInvalid, "WebsocketAmendOrder must reject a quantity of %v", quantity)
			_, err = e.WebsocketAmendOrder(t.Context(), &WebsocketAmendOrderRequest{OrderID: "OAIYAU-LGI3M-PFM5VW", DisplayQuantity: quantity})
			require.ErrorIsf(t, err, order.ErrAmountIsInvalid, "WebsocketAmendOrder must reject a display quantity of %v", quantity)
		})
	}

	ex := newWsTradingTestExchange(t,
		`{"method":"amend_order","params":{"order_id":"OAIYAU-LGI3M-PFM5VW","symbol":"BTC/USD","order_qty":1.2,"display_qty":0.2,"limit_price":61031.3,"limit_price_type":"static","post_only":true,"trigger_price":61000,"trigger_price_type":"static","deadline":"2024-07-21T09:53:59.05Z","token":"`+wsTradingTestToken+`"}}`,
		`{"method":"amend_order","result":{"amend_id":"TTW6PD-RC36L-ZZSWNU","order_id":"OAIYAU-LGI3M-PFM5VW","cl_ord_id":"2c6be801-1f53-4f79-a0bb-4ea1c95dfae9","warnings":["Display quantity rounded"]},"success":true,"time_in":"2024-07-26T13:39:04.922699Z","time_out":"2024-07-26T13:39:04.924912Z"}`,
	)
	result, err := ex.WebsocketAmendOrder(t.Context(), &WebsocketAmendOrderRequest{
		OrderID:          "OAIYAU-LGI3M-PFM5VW",
		Pair:             spotTestPair,
		Quantity:         1.2,
		DisplayQuantity:  0.2,
		LimitPrice:       61031.3,
		LimitPriceType:   "static",
		PostOnly:         true,
		TriggerPrice:     61000,
		TriggerPriceType: "static",
		Deadline:         time.Date(2024, 7, 21, 9, 53, 59, 50000000, time.UTC),
	})
	require.NoError(t, err, "WebsocketAmendOrder must not error")
	assert.Equal(t, &WebsocketAmendOrderResponse{
		AmendID:       "TTW6PD-RC36L-ZZSWNU",
		OrderID:       "OAIYAU-LGI3M-PFM5VW",
		ClientOrderID: "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9",
		Warnings:      []string{"Display quantity rounded"},
		TimeIn:        wsTestTime(t, "2024-07-26T13:39:04.922699Z"),
		TimeOut:       wsTestTime(t, "2024-07-26T13:39:04.924912Z"),
	}, result, "WebsocketAmendOrder should decode every field")

	ex = newWsTradingTestExchange(t,
		`{"method":"amend_order","params":{"cl_ord_id":"2c6be801-1f53-4f79-a0bb-4ea1c95dfae9","limit_price":490795,"order_qty":1.2,"token":"`+wsTradingTestToken+`"}}`,
		`{"method":"amend_order","result":{"amend_id":"TTW6PD-RC36L-ZZSWNU","cl_ord_id":"2c6be801-1f53-4f79-a0bb-4ea1c95dfae9"},"success":true,"time_in":"2024-07-26T13:39:04.922699Z","time_out":"2024-07-26T13:39:04.924912Z"}`,
	)
	_, err = ex.WebsocketAmendOrder(t.Context(), &WebsocketAmendOrderRequest{ClientOrderID: "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9", LimitPrice: 490795, Quantity: 1.2})
	assert.NoError(t, err, "WebsocketAmendOrder should amend by client order ID")

	for _, tc := range []struct {
		name    string
		req     *WebsocketAmendOrderRequest
		request string
	}{
		{
			name:    "a limit price type alone",
			req:     &WebsocketAmendOrderRequest{OrderID: "OAIYAU-LGI3M-PFM5VW", LimitPrice: 5, LimitPriceType: "pct"},
			request: `{"method":"amend_order","params":{"order_id":"OAIYAU-LGI3M-PFM5VW","limit_price":5,"limit_price_type":"pct","token":"` + wsTradingTestToken + `"}}`,
		},
		{
			name:    "pair name",
			req:     &WebsocketAmendOrderRequest{OrderID: "OAIYAU-LGI3M-PFM5VW", LimitPrice: 412.5, PairName: "TSLAx/USD"},
			request: `{"method":"amend_order","params":{"order_id":"OAIYAU-LGI3M-PFM5VW","limit_price":412.5,"symbol":"TSLAx/USD","token":"` + wsTradingTestToken + `"}}`,
		},
		{
			name:    "empty pair with a delimiter",
			req:     &WebsocketAmendOrderRequest{OrderID: "OAIYAU-LGI3M-PFM5VW", LimitPrice: 412.5, Pair: currency.EMPTYPAIR.Format(currency.PairFormat{Delimiter: "/"})},
			request: `{"method":"amend_order","params":{"order_id":"OAIYAU-LGI3M-PFM5VW","limit_price":412.5,"token":"` + wsTradingTestToken + `"}}`,
		},
		{
			name:    "limit price offset of 0",
			req:     &WebsocketAmendOrderRequest{OrderID: "OAIYAU-LGI3M-PFM5VW", LimitPriceType: "quote"},
			request: `{"method":"amend_order","params":{"order_id":"OAIYAU-LGI3M-PFM5VW","limit_price":0,"limit_price_type":"quote","token":"` + wsTradingTestToken + `"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWsTradingTestExchange(t, tc.request,
				`{"method":"amend_order","result":{"amend_id":"TTW6PD-RC36L-ZZSWNU","order_id":"OAIYAU-LGI3M-PFM5VW"},"success":true,"time_in":"2024-07-26T13:39:04.922699Z","time_out":"2024-07-26T13:39:04.924912Z"}`,
			)
			result, err := ex.WebsocketAmendOrder(t.Context(), tc.req)
			require.NoError(t, err, "WebsocketAmendOrder must not error")
			assert.Equal(t, &WebsocketAmendOrderResponse{
				AmendID: "TTW6PD-RC36L-ZZSWNU",
				OrderID: "OAIYAU-LGI3M-PFM5VW",
				TimeIn:  wsTestTime(t, "2024-07-26T13:39:04.922699Z"),
				TimeOut: wsTestTime(t, "2024-07-26T13:39:04.924912Z"),
			}, result, "WebsocketAmendOrder should decode the reply")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		ex := newLiveWsTradingTestExchange(t.Context(), t)
		_, err := ex.WebsocketAmendOrder(t.Context(), &WebsocketAmendOrderRequest{OrderID: liveUnknownOrderID, LimitPrice: 10000})
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "WebsocketAmendOrder should report an order Kraken does not know as not found")
	})
}

func TestWebsocketPairSymbol(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	for _, tc := range []struct {
		name, pairName, exp string
		pair                currency.Pair
	}{
		{name: "pair", pair: spotTestPair, exp: "BTC/USD"},
		{name: "pair with an aliased quote", pair: currency.NewPair(currency.ETH, currency.XBT), exp: "ETH/BTC"},
		{name: "pair with two aliases", pair: currency.NewPair(currency.XDG, currency.XBT), exp: "DOGE/BTC"},
		{name: "lower case pair", pair: currency.NewPairWithDelimiter("xdg", "usd", "_"), exp: "DOGE/USD"},
		{name: "xStock pair name", pairName: "AAPLx/USD", exp: "AAPLx/USD"},
		{name: "pair name beside an empty pair with a delimiter", pair: currency.EMPTYPAIR.Format(currency.PairFormat{Delimiter: "/"}), pairName: "AAPLx/USD", exp: "AAPLx/USD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			symbol, err := ex.websocketPairSymbol(tc.pair, tc.pairName)
			require.NoError(t, err, "websocketPairSymbol must not error")
			assert.Equal(t, tc.exp, symbol, "websocketPairSymbol should return the symbol Kraken takes")
		})
	}
	t.Run("empty pair", func(t *testing.T) {
		t.Parallel()
		_, err := ex.websocketPairSymbol(currency.EMPTYPAIR, "")
		assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "websocketPairSymbol should reject an empty pair")
	})
	for _, pair := range partialTestPairs {
		t.Run(pair.String(), func(t *testing.T) {
			t.Parallel()
			_, err := ex.websocketPairSymbol(pair, "")
			assert.ErrorIsf(t, err, currency.ErrCurrencyPairEmpty, "websocketPairSymbol should reject %q, which lacks a base or a quote", pair)
		})
	}
	for _, pair := range append([]currency.Pair{spotTestPair}, partialTestPairs...) {
		t.Run(pair.String()+" with a pair name", func(t *testing.T) {
			t.Parallel()
			_, err := ex.websocketPairSymbol(pair, "AAPLx/USD")
			assert.ErrorIsf(t, err, errPairNameConflict, "websocketPairSymbol should reject %q together with a pair name", pair)
		})
	}
	t.Run("pair with its own symbol as a pair name", func(t *testing.T) {
		t.Parallel()
		_, err := ex.websocketPairSymbol(spotTestPair, "BTC/USD")
		assert.ErrorIs(t, err, errPairNameConflict, "websocketPairSymbol should reject a pair together with its own symbol as a pair name")
	})
}

func TestWebsocketCancelOrders(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketCancelOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketCancelOrders must reject a nil request")
	_, err = e.WebsocketCancelOrders(t.Context(), &WebsocketCancelOrdersRequest{})
	require.ErrorIs(t, err, errOrderIdentifierRequired, "WebsocketCancelOrders must reject a request without identifiers")
	_, err = e.WebsocketCancelOrders(t.Context(), &WebsocketCancelOrdersRequest{OrderIDs: []string{"a"}, ClientOrderIDs: []string{"b"}})
	require.ErrorIs(t, err, errOrderIdentifierRequired, "WebsocketCancelOrders must reject a request with two kinds of identifier")

	ex := newWsTradingTestExchange(t,
		`{"method":"cancel_order","params":{"order_id":["OM5CRX-N2HAL-GFGWE9","OLUMT4-UTEGU-ZYM7E9"],"token":"`+wsTradingTestToken+`"}}`,
		`{"error":"EOrder:Unknown order","method":"cancel_order","success":false,"time_in":"2023-09-21T14:36:57.428972Z","time_out":"2023-09-21T14:36:57.437952Z"}`,
		`{"method":"cancel_order","result":{"order_id":"OLUMT4-UTEGU-ZYM7E9","cl_ord_id":"6d1b345e-2821-40e2-ad83-4ecb18a06876","warnings":["Order already pending cancel"]},"success":true,"time_in":"2023-09-21T14:36:57.428972Z","time_out":"2023-09-21T14:36:57.437952Z"}`,
	)
	result, err := ex.WebsocketCancelOrders(t.Context(), &WebsocketCancelOrdersRequest{OrderIDs: []string{"OM5CRX-N2HAL-GFGWE9", "OLUMT4-UTEGU-ZYM7E9"}})
	require.NoError(t, err, "WebsocketCancelOrders must not error")
	require.Len(t, result, 2, "WebsocketCancelOrders must return a result for each order")
	assert.ErrorIs(t, result[0].Error, order.ErrOrderNotFound, "an order Kraken does not know should be reported as not found")
	result[0].Error = nil
	inTime, outTime := wsTestTime(t, "2023-09-21T14:36:57.428972Z"), wsTestTime(t, "2023-09-21T14:36:57.437952Z")
	assert.Equal(t, []WebsocketCancelOrderResponse{
		{TimeIn: inTime, TimeOut: outTime},
		{OrderID: "OLUMT4-UTEGU-ZYM7E9", ClientOrderID: "6d1b345e-2821-40e2-ad83-4ecb18a06876", Warnings: []string{"Order already pending cancel"}, TimeIn: inTime, TimeOut: outTime},
	}, result, "WebsocketCancelOrders should decode every field")

	for _, tc := range []struct {
		name string
		req  *WebsocketCancelOrdersRequest
		exp  string
	}{
		{"client order IDs", &WebsocketCancelOrdersRequest{ClientOrderIDs: []string{"6d1b345e-2821-40e2-ad83-4ecb18a06876"}}, `{"cl_ord_id":["6d1b345e-2821-40e2-ad83-4ecb18a06876"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWsTradingTestExchange(t,
				`{"method":"cancel_order","params":`+tc.exp+`,"token":"`+wsTradingTestToken+`"}}`,
				`{"method":"cancel_order","result":{"order_id":"OLUMT4-UTEGU-ZYM7E9"},"success":true}`,
			)
			_, err := ex.WebsocketCancelOrders(t.Context(), tc.req)
			assert.NoErrorf(t, err, "WebsocketCancelOrders should cancel by %s", tc.name)
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		ex := newLiveWsTradingTestExchange(t.Context(), t)
		result, err := ex.WebsocketCancelOrders(t.Context(), &WebsocketCancelOrdersRequest{OrderIDs: []string{liveUnknownOrderID}})
		require.NoError(t, err, "WebsocketCancelOrders must not error")
		require.Len(t, result, 1, "WebsocketCancelOrders must return a result for the order")
		assert.ErrorIs(t, result[0].Error, order.ErrOrderNotFound, "an order Kraken does not know should be reported as not found")
	})
}

func TestWebsocketCancelOrderParamsTakeNoUserReferences(t *testing.T) {
	t.Parallel()
	for field := range reflect.TypeFor[wsCancelOrderParams]().Fields() {
		tag := field.Tag.Get("json")
		assert.Falsef(t, strings.HasPrefix(tag, "order_userref"), "wsCancelOrderParams should not send %s, as a user reference's replies cannot be counted", tag)
	}
}

func TestWebsocketCancelAllOpenOrders(t *testing.T) {
	// Serial, the live case included, so cancelling every open order cannot cancel one that a parallel test placed
	ex := newWsTradingTestExchange(t,
		`{"method":"cancel_all","params":{"token":"`+wsTradingTestToken+`"}}`,
		`{"method":"cancel_all","result":{"count":1,"warnings":["Untriggered orders cancelled"]},"success":true,"time_in":"2023-09-26T13:09:48.463201Z","time_out":"2023-09-26T13:09:48.471419Z"}`,
	)
	result, err := ex.WebsocketCancelAllOpenOrders(t.Context())
	require.NoError(t, err, "WebsocketCancelAllOpenOrders must not error")
	assert.Equal(t, &WebsocketCancelAllOpenOrdersResponse{
		Count:    1,
		Warnings: []string{"Untriggered orders cancelled"},
		TimeIn:   wsTestTime(t, "2023-09-26T13:09:48.463201Z"),
		TimeOut:  wsTestTime(t, "2023-09-26T13:09:48.471419Z"),
	}, result, "WebsocketCancelAllOpenOrders should decode every field")

	t.Run("live API", func(t *testing.T) {
		ex := newLiveWsTradingTestExchange(t.Context(), t)
		_, err := ex.WebsocketCancelAllOpenOrders(t.Context())
		assert.NoError(t, err, "WebsocketCancelAllOpenOrders should cancel every open order")
	})
}

func TestWebsocketCancelAllOrdersAfter(t *testing.T) {
	// Serial, the live case included, so the parallel tests' requests cannot delay disabling the switch past the minute
	// it is armed for
	for _, timeout := range []time.Duration{-time.Second, time.Millisecond, 24 * time.Hour} {
		t.Run(timeout.String(), func(t *testing.T) {
			_, err := e.WebsocketCancelAllOrdersAfter(t.Context(), timeout)
			assert.ErrorIsf(t, err, errInvalidTimeout, "WebsocketCancelAllOrdersAfter should reject a timeout of %s", timeout)
		})
	}
	t.Run("a refused request", func(t *testing.T) {
		testRefusedWebsocketRequest(t, "cancel_all_orders_after", func(ex *Exchange) error {
			_, err := ex.WebsocketCancelAllOrdersAfter(t.Context(), 0)
			return err
		})
	})
	t.Run("the shortest timeout", func(t *testing.T) {
		ex := newWsTradingTestExchange(t,
			`{"method":"cancel_all_orders_after","params":{"timeout":1,"token":"`+wsTradingTestToken+`"}}`,
			`{"method":"cancel_all_orders_after","result":{"currentTime":"2023-09-21T15:49:29Z","triggerTime":"2023-09-21T15:49:30Z"},"success":true}`,
		)
		_, err := ex.WebsocketCancelAllOrdersAfter(t.Context(), time.Second)
		assert.NoError(t, err, "WebsocketCancelAllOrdersAfter should accept a one-second timeout")
	})
	ex := newWsTradingTestExchange(t,
		`{"method":"cancel_all_orders_after","params":{"timeout":100,"token":"`+wsTradingTestToken+`"}}`,
		`{"method":"cancel_all_orders_after","result":{"currentTime":"2023-09-21T15:49:29Z","triggerTime":"2023-09-21T15:51:09Z"},"success":true,"time_in":"2023-09-21T15:49:28.627900Z","time_out":"2023-09-21T15:49:28.649057Z"}`,
	)
	result, err := ex.WebsocketCancelAllOrdersAfter(t.Context(), 100*time.Second+time.Millisecond)
	require.NoError(t, err, "WebsocketCancelAllOrdersAfter must not error")
	assert.Equal(t, &WebsocketCancelAllOrdersAfterResponse{
		CurrentTime: wsTestTime(t, "2023-09-21T15:49:29Z"),
		TriggerTime: wsTestTime(t, "2023-09-21T15:51:09Z"),
		TimeIn:      wsTestTime(t, "2023-09-21T15:49:28.6279Z"),
		TimeOut:     wsTestTime(t, "2023-09-21T15:49:28.649057Z"),
	}, result, "WebsocketCancelAllOrdersAfter should decode every field")

	ex = newWsTradingTestExchange(t,
		`{"method":"cancel_all_orders_after","params":{"timeout":0,"token":"`+wsTradingTestToken+`"}}`,
		`{"method":"cancel_all_orders_after","result":{"currentTime":"2023-09-21T15:49:29Z","triggerTime":"2023-09-21T15:49:29Z"},"success":true}`,
	)
	_, err = ex.WebsocketCancelAllOrdersAfter(t.Context(), 0)
	assert.NoError(t, err, "WebsocketCancelAllOrdersAfter should send a zero timeout to disable the switch")

	t.Run("live API", func(t *testing.T) {
		ex := newLiveWsTradingTestExchange(t.Context(), t)
		// Registered before arming, so the switch is disabled after a failure too. The switch is the account's, so should
		// this connection fail, a new one disables it
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), testWaitTimeout)
			defer cancel()
			result, err := ex.WebsocketCancelAllOrdersAfter(ctx, 0)
			if err != nil {
				result, err = newLiveWsTradingTestExchange(ctx, t).WebsocketCancelAllOrdersAfter(ctx, 0)
			}
			require.NoError(t, err, "WebsocketCancelAllOrdersAfter must disable the switch")
			assert.False(t, result.TriggerTime.After(result.CurrentTime), "the disabled switch should have no trigger time ahead")
		})
		result, err := ex.WebsocketCancelAllOrdersAfter(t.Context(), time.Minute)
		require.NoError(t, err, "WebsocketCancelAllOrdersAfter must not error arming the switch")
		assert.WithinDuration(t, result.CurrentTime.Add(time.Minute), result.TriggerTime, time.Second, "the switch should trigger a minute after Kraken's current time")
	})
}

func TestWebsocketCancelAllOrdersAfterResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	currentTime, inTime, outTime := wsTestTime(t, "2023-09-21T15:49:29Z"), wsTestTime(t, "2023-09-21T15:49:28.6279Z"), wsTestTime(t, "2023-09-21T15:49:28.649057Z")
	for _, tc := range []struct {
		name, data string
		exp        WebsocketCancelAllOrdersAfterResponse
	}{
		{
			name: "armed",
			data: `{"currentTime":"2023-09-21T15:49:29Z","triggerTime":"2023-09-21T15:51:09Z"}`,
			exp:  WebsocketCancelAllOrdersAfterResponse{CurrentTime: currentTime, TriggerTime: wsTestTime(t, "2023-09-21T15:51:09Z"), TimeIn: inTime, TimeOut: outTime},
		},
		{
			name: "disabled",
			data: `{"currentTime":"2023-09-21T15:49:29Z","triggerTime":"0"}`,
			exp:  WebsocketCancelAllOrdersAfterResponse{CurrentTime: currentTime, TimeIn: inTime, TimeOut: outTime},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// WebsocketCancelAllOrdersAfter sets the reply's times before decoding, and an earlier trigger time must go
			got := WebsocketCancelAllOrdersAfterResponse{TriggerTime: wsTestTime(t, "2023-09-21T15:40:00Z"), TimeIn: inTime, TimeOut: outTime}
			require.NoError(t, got.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.exp, got, "UnmarshalJSON should decode the timer's times and keep the reply's")
		})
	}
	t.Run("invalid trigger time", func(t *testing.T) {
		t.Parallel()
		var got WebsocketCancelAllOrdersAfterResponse
		assert.Error(t, got.UnmarshalJSON([]byte(`{"currentTime":"2023-09-21T15:49:29Z","triggerTime":"soon"}`)), "UnmarshalJSON should reject a trigger time that is neither RFC3339 nor 0")
	})
}

func TestWebsocketBatchAddOrders(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketBatchAddOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketBatchAddOrders must reject a nil request")
	valid := WebsocketOrder{OrderType: "limit", Side: "buy", Quantity: 1, LimitPrice: 1010.1}
	// Serial, so the cases run before the calls below to the same method
	for _, n := range []int{1, 16} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			_, err = e.WebsocketBatchAddOrders(t.Context(), &WebsocketBatchAddOrdersRequest{Pair: spotTestPair, Orders: slices.Repeat([]WebsocketOrder{valid}, n)})
			assert.ErrorIsf(t, err, errBatchSize, "WebsocketBatchAddOrders should reject %d orders", n)
		})
	}
	_, err = e.WebsocketBatchAddOrders(t.Context(), &WebsocketBatchAddOrdersRequest{Orders: []WebsocketOrder{valid, valid}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "WebsocketBatchAddOrders must reject a missing pair")
	// Serial, so the cases run before the calls below to the same method
	for _, pair := range partialTestPairs {
		t.Run(pair.String(), func(t *testing.T) {
			_, err = e.WebsocketBatchAddOrders(t.Context(), &WebsocketBatchAddOrdersRequest{Pair: pair, Orders: []WebsocketOrder{valid, valid}})
			require.ErrorIsf(t, err, currency.ErrCurrencyPairEmpty, "WebsocketBatchAddOrders must reject %q, which lacks a base or a quote", pair)
		})
	}
	_, err = e.WebsocketBatchAddOrders(t.Context(), &WebsocketBatchAddOrdersRequest{Pair: spotTestPair, Orders: []WebsocketOrder{valid, {OrderType: "limit", Side: "sell"}}})
	require.ErrorIs(t, err, order.ErrAmountIsInvalid, "WebsocketBatchAddOrders must reject an invalid order")
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		testRefusedWebsocketRequest(t, "batch_add", func(ex *Exchange) error {
			_, err := ex.WebsocketBatchAddOrders(t.Context(), &WebsocketBatchAddOrdersRequest{Pair: spotTestPair, Orders: []WebsocketOrder{valid, valid}})
			return err
		})
	})
	t.Run("15 orders", func(t *testing.T) {
		t.Parallel()
		orders, sent, results := slices.Repeat([]WebsocketOrder{valid}, 15), make([]string, 15), make([]string, 15)
		exp := make([]WebsocketAddOrderResponse, 15)
		for i := range int32(15) {
			ref := strconv.Itoa(int(i) + 1)
			orders[i].UserReference = i + 1
			exp[i] = WebsocketAddOrderResponse{OrderID: "ORDERX-IDXXX-XXXX" + ref, OrderUserReference: i + 1}
			sent[i] = `{"limit_price":1010.1,"order_qty":1,"order_type":"limit","order_userref":` + ref + `,"side":"buy"}`
			results[i] = `{"order_id":"` + exp[i].OrderID + `","order_userref":` + ref + `}`
		}
		ex := newWsTradingTestExchange(t,
			`{"method":"batch_add","params":{"orders":[`+strings.Join(sent, ",")+`],"symbol":"BTC/USD","token":"`+wsTradingTestToken+`"}}`,
			`{"method":"batch_add","result":[`+strings.Join(results, ",")+`],"success":true}`,
		)
		result, err := ex.WebsocketBatchAddOrders(t.Context(), &WebsocketBatchAddOrdersRequest{Pair: spotTestPair, Orders: orders})
		require.NoError(t, err, "WebsocketBatchAddOrders must accept 15 orders")
		assert.Equal(t, exp, result, "WebsocketBatchAddOrders should return each order's result")
	})
	t.Run("pair with a pair name", func(t *testing.T) {
		t.Parallel()
		_, err := e.WebsocketBatchAddOrders(t.Context(), &WebsocketBatchAddOrdersRequest{Pair: spotTestPair, PairName: "AAPLx/USD", Orders: []WebsocketOrder{valid, valid}})
		assert.ErrorIs(t, err, errPairNameConflict, "WebsocketBatchAddOrders should reject a pair together with a pair name")
	})
	t.Run("pair name", func(t *testing.T) {
		t.Parallel()
		ex := newWsTradingTestExchange(t,
			`{"method":"batch_add","params":{"orders":[{"limit_price":230.5,"order_qty":0.5,"order_type":"limit","side":"buy"},{"limit_price":245,"order_qty":0.5,"order_type":"limit","side":"sell"}],"symbol":"AAPLx/USD","validate":true,"token":"`+wsTradingTestToken+`"}}`,
			`{"method":"batch_add","result":[{"order_id":"ORDERX-IDXXX-XXXXX1"},{"order_id":"ORDERX-IDXXX-XXXXX2"}],"success":true,"time_in":"2022-06-13T08:09:10.123456Z","time_out":"2022-06-13T08:09:10.7890123Z"}`,
		)
		result, err := ex.WebsocketBatchAddOrders(t.Context(), &WebsocketBatchAddOrdersRequest{
			PairName: "AAPLx/USD",
			Orders: []WebsocketOrder{
				{OrderType: "limit", Side: "buy", Quantity: 0.5, LimitPrice: 230.5},
				{OrderType: "limit", Side: "sell", Quantity: 0.5, LimitPrice: 245},
			},
			Validate: true,
		})
		require.NoError(t, err, "WebsocketBatchAddOrders must not error with a pair name")
		inTime, outTime := wsTestTime(t, "2022-06-13T08:09:10.123456Z"), wsTestTime(t, "2022-06-13T08:09:10.7890123Z")
		assert.Equal(t, []WebsocketAddOrderResponse{
			{OrderID: "ORDERX-IDXXX-XXXXX1", TimeIn: inTime, TimeOut: outTime},
			{OrderID: "ORDERX-IDXXX-XXXXX2", TimeIn: inTime, TimeOut: outTime},
		}, result, "WebsocketBatchAddOrders should decode the reply")
	})

	ex := newWsTradingTestExchange(t,
		`{"method":"batch_add","params":{"deadline":"2022-06-13T08:09:10.123456Z","orders":[{"limit_price":1010.1,"order_qty":0.123456789,"order_type":"limit","order_userref":1,"side":"buy"},{"limit_price":2020.2,"order_qty":0.987654321,"order_type":"limit","order_userref":2,"side":"sell","stp_type":"cancel_both"}],"symbol":"BTC/USD","token":"`+wsTradingTestToken+`"}}`,
		`{"method":"batch_add","result":[{"order_id":"ORDERX-IDXXX-XXXXX1","order_userref":1},{"order_id":"ORDERX-IDXXX-XXXXX2","order_userref":2,"cl_ord_id":"","warnings":["Self trade prevention applied"]}],"success":true,"time_in":"2022-06-13T08:09:10.123456Z","time_out":"2022-06-13T08:09:10.7890123Z"}`,
	)
	result, err := ex.WebsocketBatchAddOrders(t.Context(), &WebsocketBatchAddOrdersRequest{
		Pair: spotTestPair,
		Orders: []WebsocketOrder{
			{OrderType: "limit", Side: "buy", Quantity: 0.123456789, LimitPrice: 1010.1, UserReference: 1},
			{OrderType: "limit", Side: "sell", Quantity: 0.987654321, LimitPrice: 2020.2, UserReference: 2, SelfTradePrevention: "cancel_both"},
		},
		Deadline: time.Date(2022, 6, 13, 8, 9, 10, 123456000, time.UTC),
	})
	require.NoError(t, err, "WebsocketBatchAddOrders must not error")
	inTime, outTime := wsTestTime(t, "2022-06-13T08:09:10.123456Z"), wsTestTime(t, "2022-06-13T08:09:10.7890123Z")
	assert.Equal(t, []WebsocketAddOrderResponse{
		{OrderID: "ORDERX-IDXXX-XXXXX1", OrderUserReference: 1, TimeIn: inTime, TimeOut: outTime},
		{OrderID: "ORDERX-IDXXX-XXXXX2", OrderUserReference: 2, Warnings: []string{"Self trade prevention applied"}, TimeIn: inTime, TimeOut: outTime},
	}, result, "WebsocketBatchAddOrders should decode every order's result")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		ex := newLiveWsTradingTestExchange(t.Context(), t)
		result, err := ex.WebsocketBatchAddOrders(t.Context(), &WebsocketBatchAddOrdersRequest{
			Pair: spotTestPair,
			Orders: []WebsocketOrder{
				{OrderType: "limit", Side: "buy", Quantity: 0.0001, LimitPrice: 10000},
				{OrderType: "limit", Side: "buy", Quantity: 0.0001, LimitPrice: 10000.1},
			},
			Validate: true,
		})
		require.NoError(t, err, "WebsocketBatchAddOrders must validate the orders without placing them")
		assert.Len(t, result, 2, "WebsocketBatchAddOrders should return a result for each order")
	})
}

func TestWebsocketBatchCancelOrders(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketBatchCancelOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketBatchCancelOrders must reject a nil request")
	// Serial, so the cases run before the calls below to the same method
	for _, n := range []int{1, 51} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			_, err = e.WebsocketBatchCancelOrders(t.Context(), &WebsocketBatchCancelOrdersRequest{Orders: slices.Repeat([]string{"1"}, n)})
			assert.ErrorIsf(t, err, errBatchSize, "WebsocketBatchCancelOrders should reject %d orders", n)
		})
	}
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		testRefusedWebsocketRequest(t, "batch_cancel", func(ex *Exchange) error {
			_, err := ex.WebsocketBatchCancelOrders(t.Context(), &WebsocketBatchCancelOrdersRequest{Orders: []string{"1", "2"}})
			return err
		})
	})
	ids := make([]string, 50)
	for i := range ids {
		ids[i] = strconv.Itoa(i + 1)
	}
	for _, tc := range []struct {
		name   string
		req    *WebsocketBatchCancelOrdersRequest
		params string
		count  uint64
	}{
		{"an order ID and a client order ID", &WebsocketBatchCancelOrdersRequest{Orders: ids[:1], ClientOrderIDs: []string{"6d1b345e-2821-40e2-ad83-4ecb18a06876"}}, `"orders":["1"],"cl_ord_id":["6d1b345e-2821-40e2-ad83-4ecb18a06876"]`, 2},
		{"50 order IDs", &WebsocketBatchCancelOrdersRequest{Orders: ids}, `"orders":["` + strings.Join(ids, `","`) + `"]`, 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWsTradingTestExchange(t,
				`{"method":"batch_cancel","params":{`+tc.params+`,"token":"`+wsTradingTestToken+`"}}`,
				`{"method":"batch_cancel","result":{"count":`+strconv.FormatUint(tc.count, 10)+`},"success":true}`,
			)
			result, err := ex.WebsocketBatchCancelOrders(t.Context(), tc.req)
			require.NoErrorf(t, err, "WebsocketBatchCancelOrders must accept %s", tc.name)
			assert.Equalf(t, tc.count, result.Count, "WebsocketBatchCancelOrders should return the number of orders cancelled for %s", tc.name)
		})
	}
	ex := newWsTradingTestExchange(t,
		`{"method":"batch_cancel","params":{"orders":["1","2","ORDERX-IDXXX-XXXXX3"],"cl_ord_id":["6d1b345e-2821-40e2-ad83-4ecb18a06876"],"token":"`+wsTradingTestToken+`"}}`,
		`{"method":"batch_cancel","result":{"count":4,"warnings":["Order already pending cancel"]},"success":true,"time_in":"2022-06-13T08:09:10.123456Z","time_out":"2022-06-13T08:09:10.7890123Z"}`,
	)
	result, err := ex.WebsocketBatchCancelOrders(t.Context(), &WebsocketBatchCancelOrdersRequest{
		Orders:         []string{"1", "2", "ORDERX-IDXXX-XXXXX3"},
		ClientOrderIDs: []string{"6d1b345e-2821-40e2-ad83-4ecb18a06876"},
	})
	require.NoError(t, err, "WebsocketBatchCancelOrders must not error")
	assert.Equal(t, &WebsocketBatchCancelOrdersResponse{
		Count:    4,
		Warnings: []string{"Order already pending cancel"},
		TimeIn:   wsTestTime(t, "2022-06-13T08:09:10.123456Z"),
		TimeOut:  wsTestTime(t, "2022-06-13T08:09:10.7890123Z"),
	}, result, "WebsocketBatchCancelOrders should decode every field")

	for name, orders := range map[string][]string{"nil": nil, "empty": {}} {
		t.Run("client order IDs alone, with "+name+" orders", func(t *testing.T) {
			t.Parallel()
			ex := newWsTradingTestExchange(t,
				`{"method":"batch_cancel","params":{"orders":[],"cl_ord_id":["6d1b345e-2821-40e2-ad83-4ecb18a06876","6d1b345e-2821-40e2-ad83-4ecb18a06877"],"token":"`+wsTradingTestToken+`"}}`,
				`{"method":"batch_cancel","result":{"count":2},"success":true}`,
			)
			req := &WebsocketBatchCancelOrdersRequest{Orders: orders, ClientOrderIDs: []string{"6d1b345e-2821-40e2-ad83-4ecb18a06876", "6d1b345e-2821-40e2-ad83-4ecb18a06877"}}
			exp := &WebsocketBatchCancelOrdersRequest{Orders: slices.Clone(orders), ClientOrderIDs: slices.Clone(req.ClientOrderIDs)}
			result, err := ex.WebsocketBatchCancelOrders(t.Context(), req)
			require.NoError(t, err, "WebsocketBatchCancelOrders must not error")
			assert.EqualValues(t, 2, result.Count, "WebsocketBatchCancelOrders should return the number of orders cancelled")
			assert.Equal(t, exp, req, "WebsocketBatchCancelOrders should leave the caller's request as it was")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		ex := newLiveWsTradingTestExchange(t.Context(), t)
		result, err := ex.WebsocketBatchCancelOrders(t.Context(), &WebsocketBatchCancelOrdersRequest{Orders: []string{liveUnknownOrderID, "OBBBBB-BBBBB-BBBBBB"}})
		// Kraken may refuse orders it does not know or report none of them cancelled; either way it cancels nothing
		if err != nil {
			assert.ErrorIs(t, err, order.ErrOrderNotFound, "WebsocketBatchCancelOrders should report orders Kraken does not know as not found")
			return
		}
		assert.Zero(t, result.Count, "WebsocketBatchCancelOrders should cancel no order Kraken does not know")
	})
}

func TestWebsocketOrderParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		order WebsocketOrder
		err   error
	}{
		{name: "order type", order: WebsocketOrder{Side: "buy", Quantity: 1}, err: order.ErrTypeIsInvalid},
		{name: "side", order: WebsocketOrder{OrderType: "limit", Quantity: 1}, err: order.ErrSideIsInvalid},
		{name: "quantity", order: WebsocketOrder{OrderType: "limit", Side: "buy"}, err: order.ErrAmountIsInvalid},
		{name: "client order ID beside a user reference", order: WebsocketOrder{OrderType: "limit", Side: "buy", Quantity: 1, ClientOrderID: "a", UserReference: 1}, err: errClientOrderIDWithUserReference},
		{name: "GTD without an expiry", order: WebsocketOrder{OrderType: "limit", Side: "buy", Quantity: 1, TimeInForce: "gtd"}, err: order.ErrInvalidTimeInForce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.order.params()
			assert.ErrorIsf(t, err, tc.err, "params should reject an order by its %s", tc.name)
		})
	}
	for _, v := range []float64{-1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run(strconv.FormatFloat(v, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			for name, o := range map[string]WebsocketOrder{
				"quantity":            {OrderType: "limit", Side: "buy", Quantity: v},
				"display quantity":    {OrderType: "iceberg", Side: "buy", Quantity: 1, DisplayQuantity: v},
				"cash order quantity": {OrderType: "market", Side: "buy", Quantity: 1, CashOrderQuantity: v},
			} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					_, err := o.params()
					assert.ErrorIsf(t, err, order.ErrAmountIsInvalid, "params should reject a %s of %v", name, v)
				})
			}
		})
	}
	aest := time.FixedZone("AEST", 10*60*60)
	triggers := &WebsocketOrderTriggers{Reference: "last", Price: 28410, PriceType: "static"}
	o := WebsocketOrder{
		OrderType:           "stop-loss-limit",
		Side:                "buy",
		Quantity:            1.2,
		LimitPrice:          28400,
		LimitPriceType:      "static",
		Triggers:            triggers,
		TimeInForce:         "gtd",
		Margin:              true,
		PostOnly:            true,
		ReduceOnly:          true,
		EffectiveTime:       time.Date(2026, 10, 9, 20, 0, 0, 0, aest),
		ExpireTime:          time.Date(2026, 10, 10, 20, 0, 0, 0, aest),
		ClientOrderID:       "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9",
		DisplayQuantity:     0.5,
		FeePreference:       "quote",
		SelfTradePrevention: "cancel_newest",
		CashOrderQuantity:   34000,
		SenderSubID:         "trader-7",
	}
	params, err := o.params()
	require.NoError(t, err, "params must not error")
	exp := &wsOrderParams{
		OrderType:           "stop-loss-limit",
		Side:                "buy",
		OrderQuantity:       1.2,
		LimitPrice:          new(28400.0),
		LimitPriceType:      "static",
		Triggers:            triggers,
		TimeInForce:         "gtd",
		Margin:              true,
		PostOnly:            true,
		ReduceOnly:          true,
		EffectiveTime:       "2026-10-09T10:00:00Z",
		ExpireTime:          "2026-10-10T10:00:00Z",
		ClientOrderID:       "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9",
		DisplayQuantity:     0.5,
		FeePreference:       "quote",
		SelfTradePrevention: "cancel_newest",
		CashOrderQuantity:   34000,
		SenderSubID:         "trader-7",
	}
	assert.Equal(t, exp, params, "params should send every field set, with times in UTC")
}

func TestWebsocketLimitPrice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		price     float64
		priceType string
		exp       *float64
	}{
		{name: "unset"},
		{name: "unset with a type", priceType: "static"},
		{name: "price", price: 26500.4, exp: new(26500.4)},
		{name: "offset", price: -150, priceType: "quote", exp: new(-150.0)},
		{name: "offset of 0", priceType: "quote", exp: new(0.0)},
		{name: "percentage of 0", priceType: "pct", exp: new(0.0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, wsLimitPrice(tc.price, tc.priceType), "wsLimitPrice should return the limit price to send")
		})
	}
}

func TestWebsocketPrivateRequest(t *testing.T) {
	t.Parallel()
	cancelAll := `{"method":"cancel_all","params":{"token":"` + wsTradingTestToken + `"}}`
	ex := newWsTradingTestExchange(t, cancelAll, `{"method":"cancel_all","result":{"count":1},"success":true,"time_in":"2023-09-26T13:09:48.463201Z","time_out":"2023-09-26T13:09:48.471419Z"}`)
	resp, err := ex.wsPrivateRequest(t.Context(), "cancel_all", &wsTokenParams{})
	require.NoError(t, err, "wsPrivateRequest must not error")
	require.NotNil(t, resp, "wsPrivateRequest must return the reply")
	assert.True(t, resp.Success, "wsPrivateRequest should return a successful reply")
	assert.JSONEq(t, `{"count":1}`, string(resp.Result), "wsPrivateRequest should return the reply's result")

	ex = newWsTradingTestExchange(t, cancelAll, `{"error":"EGeneral:Internal error","method":"cancel_all","success":false,"time_in":"2023-09-26T13:09:48.463201Z","time_out":"2023-09-26T13:09:48.471419Z"}`)
	_, err = ex.wsPrivateRequest(t.Context(), "cancel_all", &wsTokenParams{})
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "wsPrivateRequest must return a failed reply's error")
	assert.Equal(t, []string{"EGeneral:Internal error"}, apiErr.Errors, "wsPrivateRequest should return the error Kraken replies with")

	t.Run("fails without a private connection", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		_, err := ex.WebsocketCancelAllOpenOrders(t.Context())
		assert.ErrorIs(t, err, websocket.ErrNotConnected, "a private request should fail without a private connection")
	})

	t.Run("fails when the token cannot be fetched", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write([]byte(`{"error":["EAPI:Invalid key"]}`))
			assert.NoError(t, err, "Write should not error")
		})
		seedTestAssetNames(ex)
		mock := func(tb testing.TB, msg []byte, _ *gws.Conn) error {
			tb.Helper()
			assert.Failf(tb, "no request should be sent without a token", "%s", msg)
			return nil
		}
		connectTestWebsocket(t, ex, wsPrivateConnection, mock)
		_, err := ex.WebsocketCancelAllOpenOrders(t.Context())
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "a private request should fail when its token cannot be fetched")
	})
}

func TestWebsocketPrivateRequests(t *testing.T) {
	t.Parallel()
	_, err := newTestExchange(t).wsPrivateRequests(t.Context(), "cancel_all", &wsTokenParams{}, 1)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "wsPrivateRequests should reject a request without a private connection")
	ex := newWsTradingTestExchange(t,
		`{"method":"cancel_all","params":{"token":"`+wsTradingTestToken+`"}}`,
		`{"method":"cancel_all","result":{"count":1},"success":true,"time_in":"2023-09-26T13:09:48.463201Z","time_out":"2023-09-26T13:09:48.471419Z"}`,
		`{"error":"EGeneral:Internal error","method":"cancel_all","success":false,"time_in":"2023-09-26T13:09:48.463201Z","time_out":"2023-09-26T13:09:48.471419Z"}`,
	)
	params := &wsTokenParams{}
	resps, err := ex.wsPrivateRequests(t.Context(), "cancel_all", params, 2)
	require.NoError(t, err, "wsPrivateRequests must not error")
	assert.Equal(t, wsTradingTestToken, params.Token, "wsPrivateRequests should add the token to the request")
	require.Len(t, resps, 2, "wsPrivateRequests must return the replies expected")
	assert.True(t, resps[0].Success, "wsPrivateRequests should decode a successful reply")
	assert.Equal(t, "EGeneral:Internal error", resps[1].Error, "wsPrivateRequests should decode a failed reply without erroring")
	resps, err = ex.wsPrivateRequests(t.Context(), "cancel_all", params, 2)
	require.NoError(t, err, "wsPrivateRequests must not error for a second request")
	require.Len(t, resps, 2, "wsPrivateRequests must return two replies to the second request")
	assert.Equal(t, "EGeneral:Internal error", resps[1].Error, "wsPrivateRequests should return the second request's replies in order")
	for _, tc := range []struct {
		name      string
		cancelled bool
		err       error
	}{
		{"an unanswered request", false, context.DeadlineExceeded},
		{"an unanswered request its caller cancels", true, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				ex := newTestExchange(t)
				useTestWebsocketToken(ex)
				var requests []string
				useBubbleWebsocket(t, ex, wsPrivateConnection, func(_ testing.TB, msg []byte, _ *gws.Conn) error {
					requests = append(requests, string(jsonparser.Delete(slices.Clone(msg), "req_id")))
					if tc.cancelled {
						cancel()
					}
					return nil
				})
				_, err := ex.wsPrivateRequests(ctx, "cancel_all", &wsTokenParams{}, 1)
				assert.ErrorIs(t, err, tc.err, "wsPrivateRequests should return the error of a request that ends without a reply")
				synctest.Wait()
				assert.Equal(t, []string{`{"method":"cancel_all","params":{"token":"` + wsTradingTestToken + `"}}`}, requests, "wsPrivateRequests should have sent the request")
			})
		})
	}
	o := WebsocketOrder{OrderType: "limit", Side: "buy", Quantity: 1, LimitPrice: 26500}
	for name, call := range map[string]func(context.Context, *Exchange) (any, error){
		"WebsocketAddOrder": func(ctx context.Context, ex *Exchange) (any, error) {
			return ex.WebsocketAddOrder(ctx, &WebsocketAddOrderRequest{Pair: spotTestPair, Order: o})
		},
		"WebsocketEditOrder": func(ctx context.Context, ex *Exchange) (any, error) {
			return ex.WebsocketEditOrder(ctx, &WebsocketEditOrderRequest{Pair: spotTestPair, OrderID: "a"})
		},
		"WebsocketAmendOrder": func(ctx context.Context, ex *Exchange) (any, error) {
			return ex.WebsocketAmendOrder(ctx, &WebsocketAmendOrderRequest{OrderID: "a"})
		},
		"WebsocketCancelOrders": func(ctx context.Context, ex *Exchange) (any, error) {
			return ex.WebsocketCancelOrders(ctx, &WebsocketCancelOrdersRequest{OrderIDs: []string{"a"}})
		},
		"WebsocketCancelAllOpenOrders": func(ctx context.Context, ex *Exchange) (any, error) {
			return ex.WebsocketCancelAllOpenOrders(ctx)
		},
		"WebsocketCancelAllOrdersAfter": func(ctx context.Context, ex *Exchange) (any, error) {
			return ex.WebsocketCancelAllOrdersAfter(ctx, time.Minute)
		},
		"WebsocketBatchAddOrders": func(ctx context.Context, ex *Exchange) (any, error) {
			return ex.WebsocketBatchAddOrders(ctx, &WebsocketBatchAddOrdersRequest{Pair: spotTestPair, Orders: []WebsocketOrder{o, o}})
		},
		"WebsocketBatchCancelOrders": func(ctx context.Context, ex *Exchange) (any, error) {
			return ex.WebsocketBatchCancelOrders(ctx, &WebsocketBatchCancelOrdersRequest{Orders: []string{"a", "b"}})
		},
	} {
		t.Run(name+" for another account", func(t *testing.T) {
			t.Parallel()
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "another-key /0/private/GetWebSocketsToken", r.Header.Get("API-Key")+" "+r.URL.Path, "a token alone should be asked for, with the caller's key")
				_, err := w.Write([]byte(`{"error":["EGeneral:Permission denied"]}`))
				assert.NoError(t, err, "Write should not error")
			})
			// It holds the configured account's token and expects no request
			useOrdersTestWebsocket(t, ex)
			_, err := call(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "another-key", Secret: testSecret}), ex)
			assert.ErrorIsf(t, err, request.ErrAuthRequestFailed, "%s should send nothing without a token of its caller's", name)
		})
	}
}

func TestWebsocketTokenParamsSetToken(t *testing.T) {
	t.Parallel()
	for name, p := range map[string]*wsTokenParams{
		"unset token":                      {},
		"earlier token":                    {Token: "earlier-token"},
		"earlier token of the same length": {Token: "tTCO6Tox2I0uhyI5ezQkh9NNbAicAOUUgSjV43tC2uo"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p.setToken(wsTradingTestToken)
			assert.Equal(t, wsTradingTestToken, p.Token, "setToken should set the token")
		})
	}
}
