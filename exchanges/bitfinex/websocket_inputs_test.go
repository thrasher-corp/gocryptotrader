package bitfinex

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// mockOrderRequest is the order the mock websocket places and the mock tests place, an EXCHANGE LIMIT buy
var mockOrderRequest = PlaceOrderRequest{Type: ExchangeOrderTypePrefix + OrderTypeLimit, Symbol: "tBTCUSD", Amount: 0.0002, Price: 40000}

const (
	// venueSilentSymbol is an order the mock websocket does not answer
	venueSilentSymbol = "tSILENT"
	// venueUnreadableSymbol is an order the mock websocket answers with a notification whose order cannot be read
	venueUnreadableSymbol = "tUNREAD"
)

// wsTestOrderRequest returns the order a websocket test places: the mock's, or live a buy far from the market
func wsTestOrderRequest(t *testing.T) *PlaceOrderRequest {
	t.Helper()
	if mockTests {
		req := mockOrderRequest
		return &req
	}
	return liveTestOrderRequest(t)
}

// newUnauthenticatedWebsocketExchange returns an exchange whose websocket cannot send authenticated inputs
func newUnauthenticatedWebsocketExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := newTestExchange(t)
	// A live test without credentials reaches the websocket's own check too
	ex.SkipAuthCheck = true
	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	return ex
}

// contextInTurn returns a context for sending an input while the other kind's turn is taken, and checks that the input
// held its own kind's turn when it last read a value from the context, and gave it back. It ends after
// mockRequestTimeout, so an input waiting for the other turn fails
func contextInTurn(t *testing.T, own, other chan struct{}) context.Context {
	t.Helper()
	other <- struct{}{}
	held := false
	ctx, cancel := context.WithTimeout(t.Context(), mockRequestTimeout)
	t.Cleanup(func() {
		cancel()
		assert.True(t, held, "an input should hold its kind's turn while it is sent")
		assert.Empty(t, own, "an input should give its turn back once it is answered")
	})
	return &hookedContext{Context: ctx, hook: func() { held = len(own) == cap(own) }}
}

func TestWebsocketInputMarshalJSON(t *testing.T) {
	t.Parallel()
	input := &wsInput{Type: wsOrderCancel, Data: &cancelOrderBody{ID: 5}}
	out, err := input.MarshalJSON()
	require.NoError(t, err, "MarshalJSON must not error")
	assert.JSONEq(t, `[0,"oc",null,{"id":5}]`, string(out), "an input request should be the channel, type, a placeholder and the data")
	sent, err := json.Marshal(input)
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, string(out), string(sent), "Marshal should encode an input request with its MarshalJSON")
}

func TestWebsocketPlaceOrder(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits

	// Serial, so the scenario runs before this test's own calls, as it could when it was a test of its own
	t.Run("failed request and unreadable notification", func(t *testing.T) {
		if !mockTests {
			t.Skip("these replies need the mock")
		}
		ex, _ := newWebsocketTestExchange(t, nil)
		req := mockOrderRequest
		req.Symbol = venueSilentSymbol
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := ex.WebsocketPlaceOrder(ctx, &req)
		assert.ErrorIs(t, err, context.Canceled, "WebsocketPlaceOrder should return why its request failed")
		req.Symbol = venueUnreadableSymbol
		_, err = ex.WebsocketPlaceOrder(t.Context(), &req)
		assert.ErrorIs(t, err, json.ErrTupleElementType, "WebsocketPlaceOrder should report a notification it cannot read")
	})

	_, err := e.WebsocketPlaceOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketPlaceOrder must reject a nil request")
	_, err = e.WebsocketPlaceOrder(t.Context(), &PlaceOrderRequest{Type: "NOVEL", Symbol: "tBTCUSD", Amount: 1})
	require.ErrorIs(t, err, errInvalidOrderType, "WebsocketPlaceOrder must validate the order")
	_, err = newUnauthenticatedWebsocketExchange(t).WebsocketPlaceOrder(t.Context(), &mockOrderRequest)
	require.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketPlaceOrder must need an authenticated websocket")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ex, venue := newWebsocketTestExchange(t, nil)
	req := wsTestOrderRequest(t)
	placed, err := ex.WebsocketPlaceOrder(t.Context(), req)
	require.NoError(t, err, "WebsocketPlaceOrder must not error")
	require.NotNil(t, placed, "WebsocketPlaceOrder must return the order placed")
	if !mockTests {
		cancelLiveTestOrderOnCleanup(t, placed.ID)
		assert.Equal(t, req.Symbol, placed.Symbol, "WebsocketPlaceOrder should return the order placed")
		return
	}
	assert.Zero(t, req.ClientOrderID, "WebsocketPlaceOrder should leave the request unchanged")
	now := time.Now()
	assert.Less(t, placed.ClientOrderID, uint64(now.AddDate(-10, 0, 0).UnixMilli()), "a generated client order ID should be far from the clock, which callers can take theirs from")
	assert.Greater(t, placed.ClientOrderID, uint64(now.AddDate(-20, 0, 0).UnixMilli()), "a generated client order ID should still follow the clock, as a fixed start would repeat them after a restart")
	inputs := venue.inputs(wsOrderNew)
	require.Len(t, inputs, 1, "WebsocketPlaceOrder must send one order")
	var body map[string]any
	require.NoError(t, json.Unmarshal(inputs[0], &body), "the order must decode")
	clientOrderID, ok := body["cid"].(float64)
	require.True(t, ok, "WebsocketPlaceOrder must give the order a client order ID to match its notification by")
	assert.Equal(t, map[string]any{"type": "EXCHANGE LIMIT", "symbol": "tBTCUSD", "amount": "0.0002", "price": "40000", "cid": clientOrderID}, body, "WebsocketPlaceOrder should send the order's fields")
	assert.Equal(t, uint64(clientOrderID), placed.ClientOrderID, "WebsocketPlaceOrder should return the order its notification carries")
	assert.Equal(t, uint64(1185815098), placed.ID, "WebsocketPlaceOrder should return the ID Bitfinex gave the order")

	again, err := ex.WebsocketPlaceOrder(t.Context(), req)
	require.NoError(t, err, "WebsocketPlaceOrder must not error for a second order")
	assert.Greater(t, again.ClientOrderID, placed.ClientOrderID, "each order should get its own client order ID")

	// Serial, as another order is placed after these
	t.Run("orders placed at once", func(t *testing.T) {
		before := len(venue.inputs(wsOrderNew))
		returned := make([]uint64, 8)
		var wg sync.WaitGroup
		for i := range returned {
			wg.Go(func() {
				own := *req
				own.Price += float64(i) // which tells the callers' orders apart
				o, err := ex.WebsocketPlaceOrder(t.Context(), &own)
				if assert.NoError(t, err, "WebsocketPlaceOrder should not error") && assert.NotNil(t, o, "WebsocketPlaceOrder should return the order placed") {
					returned[i] = o.ClientOrderID
				}
			})
		}
		wg.Wait()
		inputs := venue.inputs(wsOrderNew)[before:]
		require.Len(t, inputs, len(returned), "WebsocketPlaceOrder must send each order once")
		for _, input := range inputs {
			var body struct {
				ClientOrderID uint64       `json:"cid"`
				Price         types.Number `json:"price"`
			}
			require.NoError(t, json.Unmarshal(input, &body), "each order must decode")
			caller := slices.Index(returned, body.ClientOrderID)
			assert.Equal(t, req.Price+float64(caller), body.Price.Float64(), "WebsocketPlaceOrder should return each order to the call that placed it")
		}
		slices.Sort(returned)
		assert.Len(t, slices.Compact(returned), len(inputs), "orders placed at once should not share a client order ID")
	})
	// Serial, as each counts the orders sent before it, and another is placed after them
	for _, tc := range []struct {
		name string
		req  PlaceOrderRequest
		body string
	}{
		{name: "every field", req: testFullOrder, body: testFullOrderBody},
		{
			name: "every digit of an amount and a price",
			req:  PlaceOrderRequest{Type: OrderTypeLimit, Symbol: "tBTCUSD", Amount: 1234567.1234567892, Price: 0.000012345678912345678, ClientOrderID: 9},
			body: `{"type":"LIMIT","symbol":"tBTCUSD","amount":"1234567.1234567892","price":"0.000012345678912345678","cid":9}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, given := len(venue.inputs(wsOrderNew)), tc.req
			_, err := ex.WebsocketPlaceOrder(t.Context(), &tc.req)
			require.NoError(t, err, "WebsocketPlaceOrder must not error")
			assert.Equal(t, given, tc.req, "WebsocketPlaceOrder should leave the order it is given unchanged")
			inputs := venue.inputs(wsOrderNew)[before:]
			require.Len(t, inputs, 1, "WebsocketPlaceOrder must send the order once")
			assert.JSONEq(t, tc.body, string(inputs[0]), "WebsocketPlaceOrder should send every field of an order")
		})
	}

	_, err = ex.WebsocketPlaceOrder(t.Context(), &PlaceOrderRequest{Type: OrderTypeLimit, Symbol: "tNOPEUSD", Amount: 1, Price: 1, ClientOrderID: 77})
	assert.ErrorIs(t, err, errNotificationFailed, "WebsocketPlaceOrder should return a refused order's notification as an error")
}

func TestWebsocketUpdateOrder(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	_, err := e.WebsocketUpdateOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketUpdateOrder must reject a nil request")
	_, err = e.WebsocketUpdateOrder(t.Context(), &UpdateOrderRequest{})
	require.ErrorIs(t, err, errOrderIDRequired, "WebsocketUpdateOrder must validate the update")
	_, err = newUnauthenticatedWebsocketExchange(t).WebsocketUpdateOrder(t.Context(), &UpdateOrderRequest{ID: 1, Price: 1})
	require.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketUpdateOrder must need an authenticated websocket")

	for _, tc := range []struct {
		name string
		req  *UpdateOrderRequest
		body string
	}{
		{name: "an order updated", req: &UpdateOrderRequest{ID: 1185815100, Amount: 0.0003, Price: 41000}, body: `{"id":1185815100,"amount":"0.0003","price":"41000"}`},
		{name: "every field", req: &testFullUpdate, body: testFullUpdateBody},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("The mock's order is not the account's, so Bitfinex would refuse to update it")
			}
			ex, venue := newWebsocketTestExchange(t, nil)
			updated, err := ex.WebsocketUpdateOrder(t.Context(), tc.req)
			require.NoError(t, err, "WebsocketUpdateOrder must not error")
			assert.Equal(t, tc.req.ID, updated.ID, "WebsocketUpdateOrder should return the order updated")
			require.Equal(t, []string{wsOrderUpdate}, venue.inputTypes(), "WebsocketUpdateOrder must send one update and no other input")
			inputs := venue.inputs(wsOrderUpdate)
			assert.JSONEq(t, tc.body, string(inputs[0]), "WebsocketUpdateOrder should send the update's fields")
		})
	}
	t.Run("an order Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newWebsocketTestExchange(t, nil, withUnknownIDs(liveForeignID))
		_, err := ex.WebsocketUpdateOrder(t.Context(), &UpdateOrderRequest{ID: liveForeignID, Price: 25000})
		requireRefusedAsUnknownOrder(t, err, "WebsocketUpdateOrder")
		if mockTests {
			require.Equal(t, []string{wsOrderUpdate}, venue.inputTypes(), "WebsocketUpdateOrder must send one update and no other input")
			inputs := venue.inputs(wsOrderUpdate)
			assert.JSONEq(t, `{"id":4503599627370496,"price":"25000"}`, string(inputs[0]), "WebsocketUpdateOrder should send the update of the order named")
		}
	})
}

func TestWebsocketCancelExistingOrder(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	_, err := e.WebsocketCancelExistingOrder(t.Context(), 0)
	require.ErrorIs(t, err, errOrderIDRequired, "WebsocketCancelExistingOrder must need an order ID")
	_, err = newUnauthenticatedWebsocketExchange(t).WebsocketCancelExistingOrder(t.Context(), 1)
	require.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketCancelExistingOrder must need an authenticated websocket")

	t.Run("an order cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("The mock's order is not the account's, so Bitfinex would refuse to cancel it")
		}
		ex, venue := newWebsocketTestExchange(t, nil)
		cancelled, err := ex.WebsocketCancelExistingOrder(t.Context(), 1185815100)
		require.NoError(t, err, "WebsocketCancelExistingOrder must not error")
		assert.Equal(t, uint64(1185815100), cancelled.ID, "WebsocketCancelExistingOrder should return the order submitted for cancellation")
		require.Equal(t, []string{wsOrderCancel}, venue.inputTypes(), "WebsocketCancelExistingOrder must send one cancellation and no other input")
		inputs := venue.inputs(wsOrderCancel)
		assert.JSONEq(t, `{"id":1185815100}`, string(inputs[0]), "WebsocketCancelExistingOrder should cancel the order by its ID")
	})
	t.Run("an order Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newWebsocketTestExchange(t, nil, withUnknownIDs(liveForeignID))
		_, err := ex.WebsocketCancelExistingOrder(t.Context(), liveForeignID)
		requireRefusedAsUnknownOrder(t, err, "WebsocketCancelExistingOrder")
		if mockTests {
			require.Equal(t, []string{wsOrderCancel}, venue.inputTypes(), "WebsocketCancelExistingOrder must send one cancellation and no other input")
			inputs := venue.inputs(wsOrderCancel)
			assert.JSONEq(t, `{"id":4503599627370496}`, string(inputs[0]), "WebsocketCancelExistingOrder should cancel the order by its ID")
		}
	})
}

func TestWebsocketCancelOrders(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	require.ErrorIs(t, e.WebsocketCancelOrders(t.Context(), nil), common.ErrNilPointer, "WebsocketCancelOrders must reject a nil request")
	require.ErrorIs(t, e.WebsocketCancelOrders(t.Context(), &CancelOrdersRequest{}), errOrdersToCancelRequired, "WebsocketCancelOrders must need orders to cancel")

	t.Run("a websocket that is not authenticated", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, newUnauthenticatedWebsocketExchange(t).WebsocketCancelOrders(t.Context(), &CancelOrdersRequest{IDs: []uint64{1}}), errWebsocketNotAuthenticated, "WebsocketCancelOrders should need an authenticated websocket")
	})
	for _, tc := range []struct {
		name string
		req  *CancelOrdersRequest
		body string
	}{
		{name: "orders cancelled", req: &CancelOrdersRequest{IDs: []uint64{1185815100, 1185815101}}, body: `{"id":[1185815100,1185815101]}`},
		{name: "every field", req: &testFullCancellation, body: testFullCancellationBody},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("The mock's orders are not the account's, so Bitfinex would refuse to cancel them")
			}
			ex, venue := newWebsocketTestExchange(t, nil)
			ctx := contextInTurn(t, ex.wsCancelTurn, ex.wsOfferTurn)
			require.NoError(t, ex.WebsocketCancelOrders(ctx, tc.req), "WebsocketCancelOrders must not error")
			require.Equal(t, []string{wsOrderCancelMulti}, venue.inputTypes(), "WebsocketCancelOrders must send one cancellation and no other input")
			inputs := venue.inputs(wsOrderCancelMulti)
			assert.JSONEq(t, tc.body, string(inputs[0]), "WebsocketCancelOrders should send the orders to cancel as given")
		})
	}
	// Cancel Orders (multiple) names only the orders it cancels, so a cancellation of orders Bitfinex does not know is
	// expected to succeed naming none, which is not verified live
	t.Run("orders Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newWebsocketTestExchange(t, nil)
		require.NoError(t, ex.WebsocketCancelOrders(t.Context(), &CancelOrdersRequest{IDs: []uint64{liveForeignID, liveForeignID + 1}}), "WebsocketCancelOrders must not error for orders Bitfinex does not know")
		if mockTests {
			require.Equal(t, []string{wsOrderCancelMulti}, venue.inputTypes(), "WebsocketCancelOrders must send one cancellation and no other input")
			inputs := venue.inputs(wsOrderCancelMulti)
			assert.JSONEq(t, `{"id":[4503599627370496,4503599627370497]}`, string(inputs[0]), "WebsocketCancelOrders should cancel the orders by their IDs")
		}
	})
}

func TestWebsocketSubmitFundingOffer(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	_, err := e.WebsocketSubmitFundingOffer(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketSubmitFundingOffer must reject a nil request")
	_, err = e.WebsocketSubmitFundingOffer(t.Context(), &SubmitFundingOfferRequest{Type: "NOVEL"})
	require.ErrorIs(t, err, errInvalidFundingOfferType, "WebsocketSubmitFundingOffer must validate the offer")
	_, err = newUnauthenticatedWebsocketExchange(t).WebsocketSubmitFundingOffer(t.Context(), &SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUST", Amount: 150, Rate: 0.02, Period: 2})
	require.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketSubmitFundingOffer must need an authenticated websocket")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ex, venue := newWebsocketTestExchange(t, nil)
	req := &SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUST", Amount: 500, Rate: 0.02, Period: 2}
	if !mockTests {
		// Offering funding at 2% a day is far above the market, so the offer rests until cancelled
		req.Amount = 150
	}
	offer, err := ex.WebsocketSubmitFundingOffer(contextInTurn(t, ex.wsOfferTurn, ex.wsCancelTurn), req)
	require.NoError(t, err, "WebsocketSubmitFundingOffer must not error")
	require.NotZero(t, offer.ID, "WebsocketSubmitFundingOffer must return the offer's ID")
	if !mockTests {
		t.Cleanup(func() { _, _ = e.CancelFundingOffer(context.WithoutCancel(t.Context()), offer.ID) })
		return
	}
	assert.Equal(t, &FundingOfferResponse{ID: 41238934, Amount: 500, Rate: 0.02, Period: 2}, offer, "WebsocketSubmitFundingOffer should return the offer its notification carries")
	inputs := venue.inputs(wsFundingOfferNew)
	require.Len(t, inputs, 1, "WebsocketSubmitFundingOffer must send one offer")
	assert.JSONEq(t, `{"type":"LIMIT","symbol":"fUST","amount":"500","rate":"0.02","period":2}`, string(inputs[0]), "WebsocketSubmitFundingOffer should send the offer's fields")

	t.Run("a hidden offer", func(t *testing.T) {
		req.Flags = FundingOfferFlagHidden
		_, err := ex.WebsocketSubmitFundingOffer(t.Context(), req)
		require.NoError(t, err, "WebsocketSubmitFundingOffer must not error for a hidden offer")
		inputs := venue.inputs(wsFundingOfferNew)
		require.Len(t, inputs, 2, "WebsocketSubmitFundingOffer must send the hidden offer once")
		assert.JSONEq(t, `{"type":"LIMIT","symbol":"fUST","amount":"500","rate":"0.02","period":2,"flags":64}`, string(inputs[1]), "WebsocketSubmitFundingOffer should send the offer's flags")
	})
}

func TestWebsocketCancelFundingOffer(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	_, err := e.WebsocketCancelFundingOffer(t.Context(), 0)
	require.ErrorIs(t, err, errFundingOfferIDRequired, "WebsocketCancelFundingOffer must need an offer ID")
	_, err = newUnauthenticatedWebsocketExchange(t).WebsocketCancelFundingOffer(t.Context(), 1)
	require.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketCancelFundingOffer must need an authenticated websocket")

	t.Run("an offer cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("The mock's offer is not the account's, so Bitfinex would refuse to cancel it")
		}
		ex, venue := newWebsocketTestExchange(t, nil)
		offer, err := ex.WebsocketCancelFundingOffer(t.Context(), 41238934)
		require.NoError(t, err, "WebsocketCancelFundingOffer must not error")
		assert.Equal(t, uint64(41238934), offer.ID, "WebsocketCancelFundingOffer should return the offer submitted for cancellation")
		require.Equal(t, []string{wsFundingOfferCancel}, venue.inputTypes(), "WebsocketCancelFundingOffer must send one cancellation and no other input")
		inputs := venue.inputs(wsFundingOfferCancel)
		assert.JSONEq(t, `{"id":41238934}`, string(inputs[0]), "WebsocketCancelFundingOffer should cancel the offer by its ID")
	})
	// Bitfinex's page for cancelling an offer gives no reply for one it does not know, so its refusal is checked only to
	// be on its merits
	t.Run("an offer Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newWebsocketTestExchange(t, nil, withUnknownIDs(liveForeignID))
		_, err := ex.WebsocketCancelFundingOffer(t.Context(), liveForeignID)
		requireRefusedOnMerits(t, err, "WebsocketCancelFundingOffer")
		if mockTests {
			require.Equal(t, []string{wsFundingOfferCancel}, venue.inputTypes(), "WebsocketCancelFundingOffer must send one cancellation and no other input")
			inputs := venue.inputs(wsFundingOfferCancel)
			assert.JSONEq(t, `{"id":4503599627370496}`, string(inputs[0]), "WebsocketCancelFundingOffer should cancel the offer by its ID")
		}
	})
}

func TestWebsocketCalc(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	require.ErrorIs(t, e.WebsocketCalc(t.Context()), errCalcRequestsRequired, "WebsocketCalc must need a calculation")
	tooMany := make([]string, wsMaxCalcRequests+1)
	require.ErrorIs(t, e.WebsocketCalc(t.Context(), tooMany...), errTooManyCalcRequests, "WebsocketCalc must refuse more calculations than a request takes")
	requireOneCalc := func(t *testing.T, venue *websocketVenue, exp string) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			inputs := venue.inputs(wsCalc)
			if assert.Len(c, inputs, 1, "WebsocketCalc should send one request") {
				assert.JSONEq(c, exp, string(inputs[0]), "WebsocketCalc should send every calculation it takes, each in its own array")
			}
		}, 5*time.Second, 10*time.Millisecond, "the calc request must reach the mock")
	}
	for _, tc := range []struct {
		name         string
		calculations int
		refused      bool
	}{
		{name: "29 calculations are sent in one request", calculations: 29},
		{name: "30 calculations, the most Bitfinex takes, are sent in one request", calculations: 30},
		{name: "31 calculations are refused without a request", calculations: 31, refused: true},
		{name: "60 calculations are refused without a request", calculations: 60, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("The mock websocket records the calc requests sent")
			}
			ex, venue := newWebsocketTestExchange(t, nil)
			calcs := make([]string, tc.calculations)
			sent := make([][1]string, tc.calculations)
			for i := range calcs {
				calcs[i] = "wallet_exchange_TEST" + strconv.Itoa(100+i*7%tc.calculations)
				sent[i] = [1]string{calcs[i]}
			}
			err := ex.WebsocketCalc(t.Context(), calcs...)
			if tc.refused {
				require.ErrorIsf(t, err, errTooManyCalcRequests, "WebsocketCalc must refuse %d calculations", tc.calculations)
				// A request sent after the refusal is the only one the mock should then receive
				sent = [][1]string{{"balance"}}
				err = ex.WebsocketCalc(t.Context(), "balance")
			}
			require.NoError(t, err, "WebsocketCalc must not error")
			exp, err := json.Marshal(sent)
			require.NoError(t, err, "Marshal must encode the calculations sent")
			requireOneCalc(t, venue, string(exp))
		})
	}
	require.ErrorIs(t, newUnauthenticatedWebsocketExchange(t).WebsocketCalc(t.Context(), "balance"), errWebsocketNotAuthenticated, "WebsocketCalc must need an authenticated websocket")
	t.Run("a request it cannot send", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, venue := newWebsocketTestExchange(t, nil)
		// A peer giving up its place in a rate limit barrier stops the request before it is written
		contexts, err := request.NewRateLimitBarrierContexts(t.Context(), 2)
		require.NoError(t, err, "NewRateLimitBarrierContexts must not error")
		request.AbortRateLimitBarrier(contexts[1])
		assert.ErrorIs(t, ex.WebsocketCalc(contexts[0], "balance"), request.ErrRateLimitBarrierRejected, "WebsocketCalc should return the error sending its request")
		if mockTests {
			other := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other", Secret: "other-secret"})
			assert.ErrorIs(t, ex.WebsocketCalc(other, "balance"), errWebsocketNotAuthenticated, "WebsocketCalc should need a connection logged in as the call's account")
			// The mock reads a connection's requests in turn, so it has any sent before this one
			require.NoError(t, ex.WebsocketCalc(t.Context(), "margin_base"), "WebsocketCalc must not error")
			requireOneCalc(t, venue, `[["margin_base"]]`)
		}
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, venue := newWebsocketTestExchange(t, nil)
	require.NoError(t, ex.WebsocketCalc(t.Context(), "margin_base", "wallet_exchange_BTC"), "WebsocketCalc must not error")
	if mockTests {
		requireOneCalc(t, venue, `[["margin_base"],["wallet_exchange_BTC"]]`)
	}
}

func TestWebsocketSendInput(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	const known, unknown = 1185815100, 1185815101
	send := func(ctx context.Context, ex *Exchange, id uint64) (*Notification[OrderResponse], error) {
		return wsSendInput[OrderResponse](ctx, ex, wsOrderCancel, wsInputSignature(wsOrderCancelRequest, strconv.FormatUint(id, 10)), &cancelOrderBody{ID: id})
	}
	_, err := send(t.Context(), newUnauthenticatedWebsocketExchange(t), known)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "wsSendInput should need an authenticated websocket")

	t.Run("a connected websocket", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("The mock's orders are not the account's, so Bitfinex would refuse to cancel them")
		}
		ex, venue := newWebsocketTestExchange(t, nil, withUnknownIDs(unknown))
		n, err := send(t.Context(), ex, known)
		require.NoError(t, err, "wsSendInput must not error")
		assert.Equal(t, uint64(known), n.Data.ID, "wsSendInput should return the notification answering its request")
		assert.Equal(t, wsOrderCancelRequest, n.Type, "wsSendInput should return the notification's type")
		n, err = send(t.Context(), ex, unknown)
		assert.ErrorIs(t, err, errNotificationFailed, "wsSendInput should report a request Bitfinex refuses")
		assert.Nil(t, n, "wsSendInput should return no notification for a request Bitfinex refuses")
		assert.ErrorContains(t, err, "Order not found.", "wsSendInput should report why Bitfinex refuses a request")
		_, err = wsSendInput[float64](t.Context(), ex, wsOrderCancel, wsInputSignature(wsOrderCancelRequest, "1185815102"), &cancelOrderBody{ID: 1185815102})
		assert.ErrorIs(t, err, json.ErrTupleElementType, "wsSendInput should report a notification it cannot read")
		inputs := venue.inputs(wsOrderCancel)
		require.Len(t, inputs, 3, "wsSendInput must send each request once")
		assert.JSONEq(t, `{"id":1185815100}`, string(inputs[0]), "wsSendInput should send the request's data")

		silent := mockOrderRequest
		silent.Symbol = venueSilentSymbol
		body, err := silent.body()
		require.NoError(t, err, "body must not error")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = wsSendInput[OrderResponse](ctx, ex, wsOrderNew, "unanswered", body)
		assert.ErrorIs(t, err, context.Canceled, "wsSendInput should not wait for a reply once its context ends")
		ctx, cancel = context.WithCancel(t.Context())
		_, err = wsSendInput[OrderResponse](&hookedContext{Context: ctx, hook: cancel}, ex, wsOrderNew, "unanswered", body)
		assert.ErrorIs(t, err, context.Canceled, "wsSendInput should report a context that ends during its credential lookup, before sending")
		_, err = send(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other", Secret: "other-secret"}), ex, known)
		assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "wsSendInput should need a connection logged in as the call's account")
		// The mock reads a connection's requests in turn, so it has any sent before this one
		_, err = send(t.Context(), ex, known)
		require.NoError(t, err, "wsSendInput must not error")
		assert.Empty(t, venue.inputs(wsOrderNew), "wsSendInput should send nothing once its context has ended")
		assert.Len(t, venue.inputs(wsOrderCancel), 4, "wsSendInput should send nothing for another account")

		ctx, cancel = context.WithCancel(t.Context())
		errs := make(chan error, 1)
		go func() {
			_, err := wsSendInput[OrderResponse](ctx, ex, wsOrderNew, "unanswered", body)
			errs <- err
		}()
		assert.Eventually(t, func() bool { return len(venue.inputs(wsOrderNew)) == 1 }, mockRequestTimeout, time.Millisecond, "wsSendInput should send a request whose context has not ended")
		_, err = send(t.Context(), ex, known)
		assert.NoError(t, err, "wsSendInput should send a request while another awaits its reply")
		cancel()
		assert.ErrorIs(t, <-errs, context.Canceled, "wsSendInput should stop waiting for a reply once its context ends")
	})
}

func TestWebsocketSendInputInTurn(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newWebsocketTestExchange(t, nil)
	synctest.Test(t, func(t *testing.T) {
		const wait = 300 * time.Millisecond
		turn := make(chan struct{}, 1)
		withDeadline := func() context.Context {
			ctx, cancel := context.WithTimeout(t.Context(), 2*wait)
			t.Cleanup(cancel)
			return ctx
		}
		// No notification answers a calculation, so one that is sent waits until its context ends
		send := func(ctx context.Context, meanwhile func()) (waited time.Duration, err error) {
			start := time.Now()
			time.AfterFunc(wait, meanwhile)
			_, err = wsSendInputInTurn[json.RawMessage](ctx, ex, turn, wsCalc, "unanswered", [][1]string{{"balance"}})
			return time.Since(start), err
		}
		waited, err := send(withDeadline(), func() {})
		require.ErrorIs(t, err, context.DeadlineExceeded, "an input must stop waiting for its answer at its deadline")
		assert.Equal(t, 2*wait, waited, "an input should wait for its answer until its deadline")
		require.Empty(t, turn, "an input must give its turn back when it is not answered")
		turn <- struct{}{}
		waited, err = send(withDeadline(), func() {})
		require.ErrorIs(t, err, context.DeadlineExceeded, "an input must stop waiting for its turn at its deadline")
		assert.Equal(t, 2*wait, waited, "an input should wait for its turn until its deadline, and not be sent after it")
		login := ex.GetDefaultCredentials()
		ex.SetCredentials(&accounts.Credentials{Key: "other", Secret: "other-secret"})
		ctx, cancel := context.WithCancel(t.Context())
		waited, err = send(ctx, cancel)
		require.ErrorIs(t, err, context.Canceled, "an input must stop waiting for its turn once its context is cancelled")
		assert.Equal(t, wait, waited, "an input should wait for its turn until its context is cancelled")
		// The account logged in is configured again before the turn comes, so an input that looked its account up then
		// would pass the login check
		waited, err = send(withDeadline(), func() {
			ex.SetCredentials(login)
			<-turn
		})
		require.ErrorIs(t, err, errWebsocketNotAuthenticated, "an input must keep the account it was made for while it waits")
		assert.Equal(t, wait, waited, "an input should wait no longer than for its turn")
		require.Empty(t, turn, "an input must give its turn back when it cannot be sent")
		turn <- struct{}{}
		ex.SkipAuthCheck = false
		ex.SetCredentials(nil)
		waited, err = send(withDeadline(), func() {})
		require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "an input must have an account")
		assert.Zero(t, waited, "an input without an account should not wait for its turn")
	})
}

// callDuringFlush runs a call while a flush of an exchange connected with other channels waits for it, holding the lock
// GetConnection waits for, so a call that waits for the flush fails the test
func callDuringFlush(t *testing.T, ex *Exchange, call func()) {
	t.Helper()
	called := false
	returned := make(chan struct{})
	// A flush reads its context once it holds the lock and has channels to subscribe to
	flush := &hookedContext{Context: t.Context(), hook: sync.OnceFunc(func() {
		called = true
		go func() {
			defer close(returned)
			call()
		}()
		select {
		case <-returned:
		case <-time.After(mockRequestTimeout):
			assert.Fail(t, "the call should return during a flush rather than wait for its end")
		}
	})}
	ex.Features.Subscriptions = enabledFixtureSubscriptions(t, "ticker:tBTCUSD", "trades:tBTCUSD")
	require.NoError(t, ex.Websocket.FlushChannels(flush), "FlushChannels must not error")
	require.True(t, called, "the flush must subscribe to a channel, which makes the call")
	// A call that waited for the flush must not outlive the test it reports to
	<-returned
}

func TestWebsocketAccountConn(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	_, err := newUnauthenticatedWebsocketExchange(t).wsAccountConn(t.Context())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "wsAccountConn should need authenticated websocket use")
	ex := newTestExchange(t)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	_, err = ex.wsAccountConn(t.Context())
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "wsAccountConn should report a websocket that is not connected")

	t.Run("an authenticated connection", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t, nil)
		conn, err := ex.wsAccountConn(t.Context())
		require.NoError(t, err, "wsAccountConn must not error")
		exp, err := ex.Websocket.GetConnection(wsAccountConnection)
		require.NoError(t, err, "GetConnection must not error")
		assert.Same(t, exp, conn, "wsAccountConn should return the account connection")

		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		_, err = ex.wsAccountConn(t.Context())
		assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "wsAccountConn should refuse a call while authenticated websocket use is off, though the connection is logged in")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)

		login, other := ex.wsLogin.credentials(conn), &accounts.Credentials{Key: "other", Secret: "other-secret"}
		_, err = ex.wsAccountConn(accounts.DeployCredentialsToContext(t.Context(), other))
		assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "wsAccountConn should refuse a call whose context holds another account's credentials")
		_, err = ex.wsAccountConn(accounts.DeploySubAccountOverrideToContext(t.Context(), login.SubAccount+"-other"))
		assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "wsAccountConn should refuse a call for another sub account")
		client := *login
		client.ClientID += "-other"
		_, err = ex.wsAccountConn(accounts.DeployCredentialsToContext(t.Context(), &client))
		assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "wsAccountConn should refuse a call for another client ID")
		ex.SetCredentials(other)
		_, err = ex.wsAccountConn(t.Context())
		assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "wsAccountConn should refuse a call once another account is configured")
		same := *login
		if same.SubAccount == "" {
			same.SubAccount = "main" // which names the same sub account
		}
		conn, err = ex.wsAccountConn(accounts.DeployCredentialsToContext(t.Context(), &same))
		require.NoError(t, err, "wsAccountConn must take a call whose context holds the account's credentials")
		assert.Same(t, exp, conn, "wsAccountConn should return the account connection to the account logged in")
		ex.SkipAuthCheck = false
		ex.SetCredentials(nil)
		_, err = ex.wsAccountConn(t.Context())
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "wsAccountConn should report missing credentials")
	})

	t.Run("no account connection", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex := newTestExchange(t)
		// Only a flush or the next connect opens the account connection once authenticated websocket use is turned on
		ex.API.AuthenticatedWebsocketSupport = false
		connectWebsocketTestExchange(t, ex, enabledFixtureSubscriptions(t, "ticker:tBTCUSD"))
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		_, err := ex.wsAccountConn(t.Context())
		assert.ErrorIs(t, err, websocket.ErrNotConnected, "wsAccountConn should report that the account connection is not open, though the websocket is connected")
	})

	t.Run("a flush under way", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t, enabledFixtureSubscriptions(t, "ticker:tBTCUSD"))
		exp, err := ex.Websocket.GetConnection(wsAccountConnection)
		require.NoError(t, err, "GetConnection must not error")
		callDuringFlush(t, ex, func() {
			_, err := ex.wsAccountConn(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other", Secret: "other-secret"}))
			assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "wsAccountConn should refuse another account's call during a flush")
			conn, err := ex.wsAccountConn(t.Context())
			assert.NoError(t, err, "wsAccountConn should not error during a flush")
			assert.Same(t, exp, conn, "wsAccountConn should return the account connection during a flush")
		})
	})

	t.Run("a connect under way", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the tests cannot have a live login refused, nor run anything before Bitfinex answers it")
		}
		ex := newTestExchange(t)
		connectWebsocketTestExchange(t, ex, nil, withRefusedAuthNonces(wsAuthNonceAttempts), withAuthHook(func() {
			_, err := ex.wsAccountConn(t.Context())
			assert.ErrorIs(t, err, websocket.ErrNotConnected, "wsAccountConn should report a websocket that is still connecting")
			assert.True(t, ex.Websocket.IsConnecting(), "wsAccountConn should not wait for the end of a connect")
		}))
		_, err := ex.wsAccountConn(t.Context())
		assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "wsAccountConn should refuse a call on a connection whose login Bitfinex refused")
	})
}
