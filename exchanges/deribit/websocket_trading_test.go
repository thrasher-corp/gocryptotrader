package deribit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestWebsocketAPIBuy(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().Buy(t.Context(), newLiveTradingOrderRequest(t, DirectionBuy))
		require.NoError(t, err, "WebsocketAPI.Buy must not error")
		assert.Equal(t, "open", result.Order.OrderState, "WebsocketAPI.Buy should place a resting order")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().Buy(t.Context(), mockBuyRequest())
		require.NoError(t, err, "WebsocketAPI.Buy must not error")
		assert.Equal(t, testPlacedOrderResponse(), result, "WebsocketAPI.Buy should decode every field")
	})

	t.Run("one order cancelling the other", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket answers with the pair of orders in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/buy", `{"result":`+mockOneCancelsOtherResult+`}`)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().Buy(t.Context(), mockOneCancelsOtherRequest())
		require.NoError(t, err, "WebsocketAPI.Buy must not error")
		assert.Equal(t, testOneCancelsOtherResponse(), result, "WebsocketAPI.Buy should return both of the orders placed and their trades")
		assert.Equal(t, []string{"private/buy " + mockOneCancelsOtherParams}, venue.sentSince(before), "WebsocketAPI.Buy should send the pair once")
	})

	_, err := newTestExchange(t).WebsocketAPI().Buy(t.Context(), mockBuyRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.Buy should error without an authenticated connection")
}

func TestWebsocketAPICancelOrderByID(t *testing.T) {
	t.Parallel()
	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/cancel", orderNotFoundReply)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().CancelOrderByID(t.Context(), "1")
		requireOrderNotFound(t, err, "WebsocketAPI.CancelOrderByID")
		assert.Nil(t, result, "WebsocketAPI.CancelOrderByID should return no order with the refusal")
		if mockTests {
			requests := venue.received("private/cancel")
			require.Len(t, requests, 1, "WebsocketAPI.CancelOrderByID must send one cancel")
			assert.JSONEq(t, `{"order_id":"1"}`, string(requests[0].Params), "WebsocketAPI.CancelOrderByID should cancel order ID 1")
			assert.Equal(t, before+1, venue.requestCount(), "WebsocketAPI.CancelOrderByID should send no other request")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().CancelOrderByID(t.Context(), mockCancelOrderID)
		require.NoError(t, err, "WebsocketAPI.CancelOrderByID must not error")
		assert.Equal(t, testCancelledOrder(), result, "WebsocketAPI.CancelOrderByID should decode every field")
		requests := venue.received("private/cancel")
		require.Len(t, requests, 1, "WebsocketAPI.CancelOrderByID must send one cancel")
		assert.JSONEq(t, `{"order_id":"`+mockCancelOrderID+`"}`, string(requests[0].Params), "WebsocketAPI.CancelOrderByID should cancel the order")
		assert.Equal(t, before+1, venue.requestCount(), "WebsocketAPI.CancelOrderByID should send no other request")
	})

	_, err := newTestExchange(t).WebsocketAPI().CancelOrderByID(t.Context(), mockCancelOrderID)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.CancelOrderByID should error without an authenticated connection")
}

// Not parallel: its live case cancels every open order in its scope, including those other live tests place and then cancel themselves
func TestWebsocketAPICancelAll(t *testing.T) {
	t.Run("live API", func(t *testing.T) {
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().CancelAll(t.Context(), &CancelAllRequest{})
		assert.NoError(t, err, "WebsocketAPI.CancelAll should not error")
	})

	for name, tc := range map[string]struct {
		req *CancelAllRequest
		exp *CancelAllResponse
	}{
		"mocked":           {req: &CancelAllRequest{}, exp: &CancelAllResponse{CancelledCount: 4}},
		"mocked, detailed": {req: &CancelAllRequest{Detailed: true}, exp: testDetailedCancelAllResponse()},
	} {
		t.Run(name, func(t *testing.T) {
			if !mockTests {
				t.Skip("the recorded replies are checked in mock mode")
			}
			ex, _ := newWebsocketTestExchange(t)
			result, err := ex.WebsocketAPI().CancelAll(t.Context(), tc.req)
			require.NoError(t, err, "WebsocketAPI.CancelAll must not error")
			assert.Equal(t, tc.exp, result, "WebsocketAPI.CancelAll should decode the count or the execution reports")
		})
	}

	_, err := newTestExchange(t).WebsocketAPI().CancelAll(t.Context(), &CancelAllRequest{})
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.CancelAll should error without an authenticated connection")
}

// Not parallel: its live case cancels every open order in its scope, including those other live tests place and then cancel themselves
func TestWebsocketAPICancelAllByCurrency(t *testing.T) {
	t.Run("live API", func(t *testing.T) {
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().CancelAllByCurrency(t.Context(), &CancelAllByCurrencyRequest{Currency: currency.BTC, Kind: KindFuture})
		assert.NoError(t, err, "WebsocketAPI.CancelAllByCurrency should not error")
	})

	t.Run("mocked", func(t *testing.T) {
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().CancelAllByCurrency(t.Context(), mockCancelAllByCurrencyRequest())
		require.NoError(t, err, "WebsocketAPI.CancelAllByCurrency must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "WebsocketAPI.CancelAllByCurrency should decode the count")
	})

	_, err := newTestExchange(t).WebsocketAPI().CancelAllByCurrency(t.Context(), mockCancelAllByCurrencyRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.CancelAllByCurrency should error without an authenticated connection")
}

// Not parallel: its live case cancels every open order in its scope, including those other live tests place and then cancel themselves
func TestWebsocketAPICancelAllByCurrencyPair(t *testing.T) {
	t.Run("live API", func(t *testing.T) {
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().CancelAllByCurrencyPair(t.Context(), &CancelAllByCurrencyPairRequest{CurrencyPair: liveTradingIndexName, Kind: KindFuture})
		assert.NoError(t, err, "WebsocketAPI.CancelAllByCurrencyPair should not error")
	})

	t.Run("mocked", func(t *testing.T) {
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().CancelAllByCurrencyPair(t.Context(), mockCancelAllByCurrencyPairRequest())
		require.NoError(t, err, "WebsocketAPI.CancelAllByCurrencyPair must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "WebsocketAPI.CancelAllByCurrencyPair should decode the count")
	})

	_, err := newTestExchange(t).WebsocketAPI().CancelAllByCurrencyPair(t.Context(), mockCancelAllByCurrencyPairRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.CancelAllByCurrencyPair should error without an authenticated connection")
}

// Not parallel: its live case cancels every open order in its scope, including those other live tests place and then cancel themselves
func TestWebsocketAPICancelAllByInstrument(t *testing.T) {
	t.Run("live API", func(t *testing.T) {
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().CancelAllByInstrument(t.Context(), &CancelAllByInstrumentRequest{InstrumentName: liveTradingInstrument})
		assert.NoError(t, err, "WebsocketAPI.CancelAllByInstrument should not error")
	})

	t.Run("mocked", func(t *testing.T) {
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().CancelAllByInstrument(t.Context(), mockCancelAllByInstrumentRequest())
		require.NoError(t, err, "WebsocketAPI.CancelAllByInstrument must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "WebsocketAPI.CancelAllByInstrument should decode the count")
	})

	_, err := newTestExchange(t).WebsocketAPI().CancelAllByInstrument(t.Context(), mockCancelAllByInstrumentRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.CancelAllByInstrument should error without an authenticated connection")
}

// Not parallel: its live case cancels every open order in its scope, including those other live tests place and then cancel themselves
func TestWebsocketAPICancelAllByKindOrType(t *testing.T) {
	t.Run("live API", func(t *testing.T) {
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().CancelAllByKindOrType(t.Context(), &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC}, Kind: KindFuture})
		assert.NoError(t, err, "WebsocketAPI.CancelAllByKindOrType should not error")
	})

	t.Run("mocked", func(t *testing.T) {
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().CancelAllByKindOrType(t.Context(), mockCancelAllByKindOrTypeRequest())
		require.NoError(t, err, "WebsocketAPI.CancelAllByKindOrType must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "WebsocketAPI.CancelAllByKindOrType should decode the count")
	})

	_, err := newTestExchange(t).WebsocketAPI().CancelAllByKindOrType(t.Context(), mockCancelAllByKindOrTypeRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.CancelAllByKindOrType should error without an authenticated connection")
}

func TestWebsocketAPICancelByLabel(t *testing.T) {
	t.Parallel()
	t.Run("a label no order has", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newWebsocketTestExchange(t)
		// Deribit's documentation gives the number of orders cancelled as its answer, so a label no order has is taken to
		// cancel none rather than be refused; this has not been checked against Deribit itself
		venue.answerNext("private/cancel_by_label", `{"result":0}`)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().CancelByLabel(t.Context(), &CancelByLabelRequest{Label: liveForeignName, Currency: currency.BTC})
		require.NoError(t, err, "WebsocketAPI.CancelByLabel must not error for a label no order has")
		assert.Equal(t, &CancelAllResponse{}, result, "WebsocketAPI.CancelByLabel should cancel nothing for a label no order has")
		if mockTests {
			requests := venue.received("private/cancel_by_label")
			require.Len(t, requests, 1, "WebsocketAPI.CancelByLabel must send one cancel")
			assert.JSONEq(t, `{"label":"`+liveForeignName+`","currency":"BTC"}`, string(requests[0].Params), "WebsocketAPI.CancelByLabel should cancel the label's BTC orders")
			assert.Equal(t, before+1, venue.requestCount(), "WebsocketAPI.CancelByLabel should send no other request")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().CancelByLabel(t.Context(), mockCancelByLabelRequest())
		require.NoError(t, err, "WebsocketAPI.CancelByLabel must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "WebsocketAPI.CancelByLabel should decode the count")
		requests := venue.received("private/cancel_by_label")
		require.Len(t, requests, 1, "WebsocketAPI.CancelByLabel must send one cancel")
		assert.JSONEq(t, `{"label":"label"}`, string(requests[0].Params), "WebsocketAPI.CancelByLabel should cancel the label's orders")
		assert.Equal(t, before+1, venue.requestCount(), "WebsocketAPI.CancelByLabel should send no other request")
	})

	_, err := newTestExchange(t).WebsocketAPI().CancelByLabel(t.Context(), mockCancelByLabelRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.CancelByLabel should error without an authenticated connection")
}

func TestWebsocketAPICancelQuotes(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().CancelQuotes(t.Context(), &CancelQuotesRequest{CancelType: "quote_set_id", QuoteSetID: liveForeignName, Currency: currency.BTC})
		if requireAnsweredOnMerits(t, err, "WebsocketAPI.CancelQuotes") {
			assert.Zero(t, result.CancelledCount, "WebsocketAPI.CancelQuotes should cancel nothing in a quote set no account has")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().CancelQuotes(t.Context(), mockCancelQuotesRequest())
		require.NoError(t, err, "WebsocketAPI.CancelQuotes must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "WebsocketAPI.CancelQuotes should decode the count")
	})

	_, err := newTestExchange(t).WebsocketAPI().CancelQuotes(t.Context(), mockCancelQuotesRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.CancelQuotes should error without an authenticated connection")
}

func TestWebsocketAPIClosePosition(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().ClosePosition(t.Context(), newLiveTradingClosePositionRequest(t))
		requireAnsweredOnMerits(t, err, "WebsocketAPI.ClosePosition")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().ClosePosition(t.Context(), mockClosePositionRequest())
		require.NoError(t, err, "WebsocketAPI.ClosePosition must not error")
		assert.Equal(t, testPlacedOrderResponse(), result, "WebsocketAPI.ClosePosition should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().ClosePosition(t.Context(), mockClosePositionRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.ClosePosition should error without an authenticated connection")
}

func TestWebsocketAPIEditOrder(t *testing.T) {
	t.Parallel()
	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/edit", orderNotFoundReply)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().EditOrder(t.Context(), &EditOrderRequest{OrderID: "1", Amount: liveTradingOrderAmount, Price: 1000})
		requireOrderNotFound(t, err, "WebsocketAPI.EditOrder")
		assert.Nil(t, result, "WebsocketAPI.EditOrder should return no order with the refusal")
		if mockTests {
			requests := venue.received("private/edit")
			require.Len(t, requests, 1, "WebsocketAPI.EditOrder must send one edit")
			assert.JSONEq(t, `{"order_id":"1","amount":10,"price":1000}`, string(requests[0].Params), "WebsocketAPI.EditOrder should edit order ID 1")
			assert.Equal(t, before+1, venue.requestCount(), "WebsocketAPI.EditOrder should send no other request")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().EditOrder(t.Context(), mockEditOrderRequest())
		require.NoError(t, err, "WebsocketAPI.EditOrder must not error")
		assert.Equal(t, testEditedOrderResponse(), result, "WebsocketAPI.EditOrder should decode every field")
		requests := venue.received("private/edit")
		require.Len(t, requests, 1, "WebsocketAPI.EditOrder must send one edit")
		assert.JSONEq(t, `{"order_id":"438994","amount":4,"price":222,"advanced":"implv"}`, string(requests[0].Params), "WebsocketAPI.EditOrder should edit the order, priced in implied volatility")
		assert.Equal(t, before+1, venue.requestCount(), "WebsocketAPI.EditOrder should send no other request")
	})

	t.Run("post only setting", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue is checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		// The edits run in turn, as they share the mock websocket
		for _, tc := range []struct {
			name           string
			postOnly       *bool
			rejectPostOnly bool
			exp            string
			// reply is the edited order's post-only setting, which Deribit keeps when post_only is left out
			reply                          string
			expPostOnly, expRejectPostOnly bool
		}{
			{name: "left out", exp: `{"order_id":"94166","amount":1,"price":30100}`, reply: `"post_only":true,"reject_post_only":false`, expPostOnly: true},
			{name: "set to true", postOnly: new(true), exp: `{"order_id":"94166","amount":1,"price":30100,"post_only":true}`, reply: `"post_only":true,"reject_post_only":false`, expPostOnly: true},
			{name: "set to true in reject mode", postOnly: new(true), rejectPostOnly: true, exp: `{"order_id":"94166","amount":1,"price":30100,"post_only":true,"reject_post_only":true}`, reply: `"post_only":true,"reject_post_only":true`, expPostOnly: true, expRejectPostOnly: true},
			{name: "set to false", postOnly: new(false), exp: `{"order_id":"94166","amount":1,"price":30100,"post_only":false}`, reply: `"post_only":false`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				venue.answerNext("private/edit", `{"result":{"order":{"order_id":"94166",`+tc.reply+`},"trades":[]}}`)
				before := venue.received("private/edit")
				result, err := ex.WebsocketAPI().EditOrder(t.Context(), &EditOrderRequest{OrderID: "94166", Amount: 1, Price: 30100, PostOnly: tc.postOnly, RejectPostOnly: tc.rejectPostOnly})
				require.NoError(t, err, "WebsocketAPI.EditOrder must not error")
				sent := venue.received("private/edit")
				require.Len(t, sent, len(before)+1, "WebsocketAPI.EditOrder must send one private/edit over the websocket")
				assert.JSONEqf(t, tc.exp, string(sent[len(sent)-1].Params), "WebsocketAPI.EditOrder should send post_only only as set, for post_only %s", tc.name)
				assert.Equalf(t, tc.expPostOnly, result.Order.PostOnly, "WebsocketAPI.EditOrder should return the post-only setting Deribit reports, for post_only %s", tc.name)
				assert.Equalf(t, tc.expRejectPostOnly, result.Order.RejectPostOnly, "WebsocketAPI.EditOrder should return the reject mode Deribit reports, for post_only %s", tc.name)
			})
		}
	})

	_, err := newTestExchange(t).WebsocketAPI().EditOrder(t.Context(), mockEditOrderRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.EditOrder should error without an authenticated connection")
}

func TestWebsocketAPIEditOrderByLabel(t *testing.T) {
	t.Parallel()
	t.Run("a label no order has", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/edit_by_label", orderNotFoundReply)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().EditOrderByLabel(t.Context(), &EditOrderByLabelRequest{InstrumentName: liveTradingInstrument, Label: liveForeignName, Amount: liveTradingOrderAmount, Price: 1000})
		requireOrderNotFound(t, err, "WebsocketAPI.EditOrderByLabel")
		assert.Nil(t, result, "WebsocketAPI.EditOrderByLabel should return no order with the refusal")
		if mockTests {
			requests := venue.received("private/edit_by_label")
			require.Len(t, requests, 1, "WebsocketAPI.EditOrderByLabel must send one edit")
			exp := `{"label":"` + liveForeignName + `","instrument_name":"BTC-PERPETUAL","amount":10,"price":1000}`
			assert.JSONEq(t, exp, string(requests[0].Params), "WebsocketAPI.EditOrderByLabel should edit the label's BTC-PERPETUAL order")
			assert.Equal(t, before+1, venue.requestCount(), "WebsocketAPI.EditOrderByLabel should send no other request")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().EditOrderByLabel(t.Context(), mockEditOrderByLabelRequest())
		require.NoError(t, err, "WebsocketAPI.EditOrderByLabel must not error")
		assert.Equal(t, testEditedOrderResponse(), result, "WebsocketAPI.EditOrderByLabel should decode every field")
		requests := venue.received("private/edit_by_label")
		require.Len(t, requests, 1, "WebsocketAPI.EditOrderByLabel must send one edit")
		exp := `{"label":"i_love_deribit","instrument_name":"BTC-PERPETUAL","amount":150,"price":50111}`
		assert.JSONEq(t, exp, string(requests[0].Params), "WebsocketAPI.EditOrderByLabel should edit the label's BTC-PERPETUAL order")
		assert.Equal(t, before+1, venue.requestCount(), "WebsocketAPI.EditOrderByLabel should send no other request")
	})

	t.Run("post only setting", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue is checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		// The edits run in turn, as they share the mock websocket
		for _, tc := range []struct {
			name           string
			postOnly       *bool
			rejectPostOnly bool
			exp            string
			// reply is the edited order's post-only setting, which Deribit keeps when post_only is left out
			reply                          string
			expPostOnly, expRejectPostOnly bool
		}{
			{name: "left out", exp: `{"instrument_name":"BTC-PERPETUAL","label":"gct","amount":20,"price":30100}`, reply: `"post_only":true,"reject_post_only":false`, expPostOnly: true},
			{name: "set to true", postOnly: new(true), exp: `{"instrument_name":"BTC-PERPETUAL","label":"gct","amount":20,"price":30100,"post_only":true}`, reply: `"post_only":true,"reject_post_only":false`, expPostOnly: true},
			{name: "set to true in reject mode", postOnly: new(true), rejectPostOnly: true, exp: `{"instrument_name":"BTC-PERPETUAL","label":"gct","amount":20,"price":30100,"post_only":true,"reject_post_only":true}`, reply: `"post_only":true,"reject_post_only":true`, expPostOnly: true, expRejectPostOnly: true},
			{name: "set to false", postOnly: new(false), exp: `{"instrument_name":"BTC-PERPETUAL","label":"gct","amount":20,"price":30100,"post_only":false}`, reply: `"post_only":false`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				venue.answerNext("private/edit_by_label", `{"result":{"order":{"label":"gct","instrument_name":"BTC-PERPETUAL",`+tc.reply+`},"trades":[]}}`)
				before := venue.received("private/edit_by_label")
				result, err := ex.WebsocketAPI().EditOrderByLabel(t.Context(), &EditOrderByLabelRequest{InstrumentName: "BTC-PERPETUAL", Label: "gct", Amount: 20, Price: 30100, PostOnly: tc.postOnly, RejectPostOnly: tc.rejectPostOnly})
				require.NoError(t, err, "WebsocketAPI.EditOrderByLabel must not error")
				sent := venue.received("private/edit_by_label")
				require.Len(t, sent, len(before)+1, "WebsocketAPI.EditOrderByLabel must send one private/edit_by_label over the websocket")
				assert.JSONEqf(t, tc.exp, string(sent[len(sent)-1].Params), "WebsocketAPI.EditOrderByLabel should send post_only only as set, for post_only %s", tc.name)
				assert.Equalf(t, tc.expPostOnly, result.Order.PostOnly, "WebsocketAPI.EditOrderByLabel should return the post-only setting Deribit reports, for post_only %s", tc.name)
				assert.Equalf(t, tc.expRejectPostOnly, result.Order.RejectPostOnly, "WebsocketAPI.EditOrderByLabel should return the reject mode Deribit reports, for post_only %s", tc.name)
			})
		}
	})

	_, err := newTestExchange(t).WebsocketAPI().EditOrderByLabel(t.Context(), mockEditOrderByLabelRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.EditOrderByLabel should error without an authenticated connection")
}

func TestWebsocketAPIGetMargins(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetMargins(t.Context(), &MarginsRequest{InstrumentName: liveTradingInstrument, Amount: liveTradingOrderAmount, Price: getLiveTradingTicker(t).MarkPrice})
		require.NoError(t, err, "WebsocketAPI.GetMargins must not error")
		assert.Positive(t, result.MaxPrice, "WebsocketAPI.GetMargins should return the highest buy price")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetMargins(t.Context(), mockMarginsRequest())
		require.NoError(t, err, "WebsocketAPI.GetMargins must not error")
		assert.Equal(t, testMarginsResponse(), result, "WebsocketAPI.GetMargins should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetMargins(t.Context(), mockMarginsRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetMargins should error without an authenticated connection")
}

func TestWebsocketAPIGetMarketMakerProtectionConfig(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().GetMarketMakerProtectionConfig(t.Context(), &MarketMakerProtectionGroupRequest{})
		require.NoError(t, err, "WebsocketAPI.GetMarketMakerProtectionConfig must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetMarketMakerProtectionConfig(t.Context(), mockMarketMakerProtectionGroupRequest())
		require.NoError(t, err, "WebsocketAPI.GetMarketMakerProtectionConfig must not error")
		assert.Equal(t, testMarketMakerProtectionConfigs(), result, "WebsocketAPI.GetMarketMakerProtectionConfig should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetMarketMakerProtectionConfig(t.Context(), mockMarketMakerProtectionGroupRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetMarketMakerProtectionConfig should error without an authenticated connection")
}

func TestWebsocketAPIGetMarketMakerProtectionStatus(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().GetMarketMakerProtectionStatus(t.Context(), &MarketMakerProtectionGroupRequest{})
		require.NoError(t, err, "WebsocketAPI.GetMarketMakerProtectionStatus must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetMarketMakerProtectionStatus(t.Context(), mockMarketMakerProtectionGroupRequest())
		require.NoError(t, err, "WebsocketAPI.GetMarketMakerProtectionStatus must not error")
		assert.Equal(t, testMarketMakerProtectionStatuses(), result, "WebsocketAPI.GetMarketMakerProtectionStatus should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetMarketMakerProtectionStatus(t.Context(), mockMarketMakerProtectionGroupRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetMarketMakerProtectionStatus should error without an authenticated connection")
}

func TestWebsocketAPIGetOpenOrders(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().GetOpenOrders(t.Context(), &OpenOrdersRequest{})
		require.NoError(t, err, "WebsocketAPI.GetOpenOrders must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOpenOrders(t.Context(), &OpenOrdersRequest{})
		require.NoError(t, err, "WebsocketAPI.GetOpenOrders must not error")
		assert.Equal(t, testOpenOrders(), result, "WebsocketAPI.GetOpenOrders should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetOpenOrders(t.Context(), &OpenOrdersRequest{})
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetOpenOrders should error without an authenticated connection")
}

func TestWebsocketAPIGetOpenOrdersByCurrency(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().GetOpenOrdersByCurrency(t.Context(), mockOpenOrdersByCurrencyRequest())
		require.NoError(t, err, "WebsocketAPI.GetOpenOrdersByCurrency must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOpenOrdersByCurrency(t.Context(), mockOpenOrdersByCurrencyRequest())
		require.NoError(t, err, "WebsocketAPI.GetOpenOrdersByCurrency must not error")
		assert.Equal(t, testOpenOrders(), result, "WebsocketAPI.GetOpenOrdersByCurrency should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetOpenOrdersByCurrency(t.Context(), mockOpenOrdersByCurrencyRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetOpenOrdersByCurrency should error without an authenticated connection")
}

func TestWebsocketAPIGetOpenOrdersByInstrument(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().GetOpenOrdersByInstrument(t.Context(), &OpenOrdersByInstrumentRequest{InstrumentName: liveTradingInstrument})
		require.NoError(t, err, "WebsocketAPI.GetOpenOrdersByInstrument must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOpenOrdersByInstrument(t.Context(), mockOpenOrdersByInstrumentRequest())
		require.NoError(t, err, "WebsocketAPI.GetOpenOrdersByInstrument must not error")
		assert.Equal(t, testOpenOrders(), result, "WebsocketAPI.GetOpenOrdersByInstrument should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetOpenOrdersByInstrument(t.Context(), mockOpenOrdersByInstrumentRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetOpenOrdersByInstrument should error without an authenticated connection")
}

func TestWebsocketAPIGetOpenOrdersByLabel(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().GetOpenOrdersByLabel(t.Context(), mockOpenOrdersByLabelRequest())
		require.NoError(t, err, "WebsocketAPI.GetOpenOrdersByLabel must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOpenOrdersByLabel(t.Context(), mockOpenOrdersByLabelRequest())
		require.NoError(t, err, "WebsocketAPI.GetOpenOrdersByLabel must not error")
		assert.Equal(t, testOpenOrders(), result, "WebsocketAPI.GetOpenOrdersByLabel should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetOpenOrdersByLabel(t.Context(), mockOpenOrdersByLabelRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetOpenOrdersByLabel should error without an authenticated connection")
}

func TestWebsocketAPIGetOrderHistoryByCurrency(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOrderHistoryByCurrency(t.Context(), mockOrderHistoryByCurrencyRequest())
		require.NoError(t, err, "WebsocketAPI.GetOrderHistoryByCurrency must not error")
		assert.LessOrEqual(t, len(result.Orders), 1, "WebsocketAPI.GetOrderHistoryByCurrency should return at most the count of orders")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOrderHistoryByCurrency(t.Context(), mockOrderHistoryByCurrencyRequest())
		require.NoError(t, err, "WebsocketAPI.GetOrderHistoryByCurrency must not error")
		assert.Equal(t, testOrderHistoryResponse(), result, "WebsocketAPI.GetOrderHistoryByCurrency should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetOrderHistoryByCurrency(t.Context(), mockOrderHistoryByCurrencyRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetOrderHistoryByCurrency should error without an authenticated connection")
}

func TestWebsocketAPIGetOrderHistoryByInstrument(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOrderHistoryByInstrument(t.Context(), mockOrderHistoryByInstrumentRequest())
		require.NoError(t, err, "WebsocketAPI.GetOrderHistoryByInstrument must not error")
		assert.LessOrEqual(t, len(result.Orders), 1, "WebsocketAPI.GetOrderHistoryByInstrument should return at most the count of orders")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOrderHistoryByInstrument(t.Context(), mockOrderHistoryByInstrumentRequest())
		require.NoError(t, err, "WebsocketAPI.GetOrderHistoryByInstrument must not error")
		assert.Equal(t, testOrderHistoryResponse(), result, "WebsocketAPI.GetOrderHistoryByInstrument should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetOrderHistoryByInstrument(t.Context(), mockOrderHistoryByInstrumentRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetOrderHistoryByInstrument should error without an authenticated connection")
}

func TestWebsocketAPIGetOrderMarginByIDs(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		// liveTestOrderID is the order ID of an open order of the account's; please supply your own for live testing
		liveTestOrderID := ""
		if liveTestOrderID == "" {
			t.Skip("liveTestOrderID names no order of the account's to look up")
		}
		if canManipulateRealOrders {
			t.Skip("the cancel-all tests cancel the account's open orders when canManipulateRealOrders is set")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOrderMarginByIDs(t.Context(), []string{liveTestOrderID})
		require.NoError(t, err, "WebsocketAPI.GetOrderMarginByIDs must not error")
		require.Len(t, result, 1, "WebsocketAPI.GetOrderMarginByIDs must return the order's margin")
		assert.Equal(t, liveTestOrderID, result[0].OrderID, "WebsocketAPI.GetOrderMarginByIDs should return the margin of the order asked for")
	})

	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/get_order_margin_by_ids", orderNotFoundReply)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().GetOrderMarginByIDs(t.Context(), []string{"1"})
		if mockTests {
			requests := venue.received("private/get_order_margin_by_ids")
			require.Len(t, requests, 1, "WebsocketAPI.GetOrderMarginByIDs must send one request")
			assert.JSONEq(t, `{"ids":["1"]}`, string(requests[0].Params), "WebsocketAPI.GetOrderMarginByIDs should ask for order ID 1's margin")
			assert.Equal(t, before+1, venue.requestCount(), "WebsocketAPI.GetOrderMarginByIDs should send no other request")
		} else if err == nil {
			// The method's documentation gives no refusal, so Deribit may answer with no margin instead
			assert.Empty(t, result, "WebsocketAPI.GetOrderMarginByIDs should return no margin for an order Deribit does not know")
			return
		}
		requireOrderNotFound(t, err, "WebsocketAPI.GetOrderMarginByIDs")
		assert.Nil(t, result, "WebsocketAPI.GetOrderMarginByIDs should return no margin with the refusal")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOrderMarginByIDs(t.Context(), mockOrderMarginIDs)
		require.NoError(t, err, "WebsocketAPI.GetOrderMarginByIDs must not error")
		assert.Equal(t, testOrderMargins(), result, "WebsocketAPI.GetOrderMarginByIDs should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetOrderMarginByIDs(t.Context(), mockOrderMarginIDs)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetOrderMarginByIDs should error without an authenticated connection")
}

func TestWebsocketAPIGetOrderState(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		// liveTestOrderID is the order ID of an order of the account's, other than a quote, that is open or closed within
		// the last 30 minutes; please supply your own for live testing
		liveTestOrderID := ""
		if liveTestOrderID == "" {
			t.Skip("liveTestOrderID names no order of the account's to look up")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOrderState(t.Context(), liveTestOrderID)
		require.NoError(t, err, "WebsocketAPI.GetOrderState must not error")
		assert.Equal(t, liveTestOrderID, result.OrderID, "WebsocketAPI.GetOrderState should return the order asked for")
		assert.NotEmpty(t, result.InstrumentName, "WebsocketAPI.GetOrderState should return the order's instrument")
		assert.NotEmpty(t, result.OrderState, "WebsocketAPI.GetOrderState should return the order's state")
		assert.NotEmpty(t, result.OrderType, "WebsocketAPI.GetOrderState should return the order's type")
		assert.NotEmpty(t, result.Direction, "WebsocketAPI.GetOrderState should return the order's direction")
		assert.False(t, result.CreationTimestamp.Time().IsZero(), "WebsocketAPI.GetOrderState should return the order's creation time")
	})

	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/get_order_state", orderNotFoundReply)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().GetOrderState(t.Context(), "1")
		requireOrderNotFound(t, err, "WebsocketAPI.GetOrderState")
		assert.Nil(t, result, "WebsocketAPI.GetOrderState should return no order with the refusal")
		if mockTests {
			requests := venue.received("private/get_order_state")
			require.Len(t, requests, 1, "WebsocketAPI.GetOrderState must send one request")
			assert.JSONEq(t, `{"order_id":"1"}`, string(requests[0].Params), "WebsocketAPI.GetOrderState should ask for order ID 1's state")
			assert.Equal(t, before+1, venue.requestCount(), "WebsocketAPI.GetOrderState should send no other request")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOrderState(t.Context(), mockOrderStateID)
		require.NoError(t, err, "WebsocketAPI.GetOrderState must not error")
		assert.Equal(t, testOrderState(""), result, "WebsocketAPI.GetOrderState should decode every field")
	})

	t.Run("a quote's remaining amount", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket answers with the quote's order state in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/get_order_state", `{"result":{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":60,"price":3886.5,"average_price":3659.8,"label":"","post_only":false,"api":true,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`)
		quote, err := ex.WebsocketAPI().GetOrderState(t.Context(), "146475")
		require.NoError(t, err, "WebsocketAPI.GetOrderState must not error for a quote")
		assert.Equal(t, 40.0, quote.Amount, "WebsocketAPI.GetOrderState should return the amount Deribit reports still open for a quote")
		assert.Equal(t, 60.0, quote.FilledAmount, "WebsocketAPI.GetOrderState should return a quote's filled amount")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetOrderState(t.Context(), mockOrderStateID)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetOrderState should error without an authenticated connection")
}

func TestWebsocketAPIGetOrderStateByLabel(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().GetOrderStateByLabel(t.Context(), mockOrderStateByLabelRequest())
		require.NoError(t, err, "WebsocketAPI.GetOrderStateByLabel must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetOrderStateByLabel(t.Context(), mockOrderStateByLabelRequest())
		require.NoError(t, err, "WebsocketAPI.GetOrderStateByLabel must not error")
		assert.Equal(t, []OrderResponse{*testOrderState("fooBar")}, result, "WebsocketAPI.GetOrderStateByLabel should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetOrderStateByLabel(t.Context(), mockOrderStateByLabelRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetOrderStateByLabel should error without an authenticated connection")
}

func TestWebsocketAPIGetSettlementHistoryByCurrency(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetSettlementHistoryByCurrency(t.Context(), &SettlementHistoryByCurrencyRequest{Currency: currency.BTC, Count: 1})
		require.NoError(t, err, "WebsocketAPI.GetSettlementHistoryByCurrency must not error")
		assert.LessOrEqual(t, len(result.Settlements), 1, "WebsocketAPI.GetSettlementHistoryByCurrency should return at most the count of events")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetSettlementHistoryByCurrency(t.Context(), mockSettlementHistoryByCurrencyRequest())
		require.NoError(t, err, "WebsocketAPI.GetSettlementHistoryByCurrency must not error")
		assert.Equal(t, testSettlementHistoryResponse(), result, "WebsocketAPI.GetSettlementHistoryByCurrency should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetSettlementHistoryByCurrency(t.Context(), mockSettlementHistoryByCurrencyRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetSettlementHistoryByCurrency should error without an authenticated connection")
}

func TestWebsocketAPIGetSettlementHistoryByInstrument(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetSettlementHistoryByInstrument(t.Context(), &SettlementHistoryByInstrumentRequest{InstrumentName: liveTradingInstrument, Count: 1})
		require.NoError(t, err, "WebsocketAPI.GetSettlementHistoryByInstrument must not error")
		assert.LessOrEqual(t, len(result.Settlements), 1, "WebsocketAPI.GetSettlementHistoryByInstrument should return at most the count of events")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetSettlementHistoryByInstrument(t.Context(), mockSettlementHistoryByInstrumentRequest())
		require.NoError(t, err, "WebsocketAPI.GetSettlementHistoryByInstrument must not error")
		assert.Equal(t, testSettlementHistoryResponse(), result, "WebsocketAPI.GetSettlementHistoryByInstrument should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetSettlementHistoryByInstrument(t.Context(), mockSettlementHistoryByInstrumentRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetSettlementHistoryByInstrument should error without an authenticated connection")
}

func TestWebsocketAPIGetTriggerOrderHistory(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetTriggerOrderHistory(t.Context(), &TriggerOrderHistoryRequest{Currency: currency.BTC, Count: 1})
		require.NoError(t, err, "WebsocketAPI.GetTriggerOrderHistory must not error")
		assert.LessOrEqual(t, len(result.Entries), 1, "WebsocketAPI.GetTriggerOrderHistory should return at most the count of entries")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetTriggerOrderHistory(t.Context(), mockTriggerOrderHistoryRequest())
		require.NoError(t, err, "WebsocketAPI.GetTriggerOrderHistory must not error")
		assert.Equal(t, testTriggerOrderHistoryResponse(), result, "WebsocketAPI.GetTriggerOrderHistory should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetTriggerOrderHistory(t.Context(), mockTriggerOrderHistoryRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetTriggerOrderHistory should error without an authenticated connection")
}

func TestWebsocketAPIGetUserTradesByCurrency(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetUserTradesByCurrency(t.Context(), &UserTradesByCurrencyRequest{Currency: currency.BTC, Count: 1})
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByCurrency must not error")
		assert.LessOrEqual(t, len(result.Trades), 1, "WebsocketAPI.GetUserTradesByCurrency should return at most the count of trades")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetUserTradesByCurrency(t.Context(), mockUserTradesByCurrencyRequest())
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByCurrency must not error")
		assert.Equal(t, testUserTradesResponse(), result, "WebsocketAPI.GetUserTradesByCurrency should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetUserTradesByCurrency(t.Context(), mockUserTradesByCurrencyRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetUserTradesByCurrency should error without an authenticated connection")
}

func TestWebsocketAPIGetUserTradesByCurrencyAndTime(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetUserTradesByCurrencyAndTime(t.Context(), &UserTradesByCurrencyAndTimeRequest{Currency: currency.BTC, StartTime: time.Now().Add(-24 * time.Hour), EndTime: time.Now(), Count: 1})
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByCurrencyAndTime must not error")
		assert.LessOrEqual(t, len(result.Trades), 1, "WebsocketAPI.GetUserTradesByCurrencyAndTime should return at most the count of trades")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetUserTradesByCurrencyAndTime(t.Context(), mockUserTradesByCurrencyAndTimeRequest())
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByCurrencyAndTime must not error")
		assert.Equal(t, testUserTradesResponse(), result, "WebsocketAPI.GetUserTradesByCurrencyAndTime should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetUserTradesByCurrencyAndTime(t.Context(), mockUserTradesByCurrencyAndTimeRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetUserTradesByCurrencyAndTime should error without an authenticated connection")
}

func TestWebsocketAPIGetUserTradesByInstrument(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetUserTradesByInstrument(t.Context(), &UserTradesByInstrumentRequest{InstrumentName: liveTradingInstrument, Count: 1})
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByInstrument must not error")
		assert.LessOrEqual(t, len(result.Trades), 1, "WebsocketAPI.GetUserTradesByInstrument should return at most the count of trades")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetUserTradesByInstrument(t.Context(), mockUserTradesByInstrumentRequest())
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByInstrument must not error")
		assert.Equal(t, testUserTradesResponse(), result, "WebsocketAPI.GetUserTradesByInstrument should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetUserTradesByInstrument(t.Context(), mockUserTradesByInstrumentRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetUserTradesByInstrument should error without an authenticated connection")
}

func TestWebsocketAPIGetUserTradesByInstrumentAndTime(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetUserTradesByInstrumentAndTime(t.Context(), &UserTradesByInstrumentAndTimeRequest{InstrumentName: liveTradingInstrument, StartTime: time.Now().Add(-24 * time.Hour), EndTime: time.Now(), Count: 1})
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByInstrumentAndTime must not error")
		assert.LessOrEqual(t, len(result.Trades), 1, "WebsocketAPI.GetUserTradesByInstrumentAndTime should return at most the count of trades")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetUserTradesByInstrumentAndTime(t.Context(), mockUserTradesByInstrumentAndTimeRequest())
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByInstrumentAndTime must not error")
		assert.Equal(t, testUserTradesResponse(), result, "WebsocketAPI.GetUserTradesByInstrumentAndTime should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetUserTradesByInstrumentAndTime(t.Context(), mockUserTradesByInstrumentAndTimeRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetUserTradesByInstrumentAndTime should error without an authenticated connection")
}

func TestWebsocketAPIGetUserTradesByOrder(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		// liveTestOrderID is the order ID of an order of the account's that has filled at least in part within the last
		// 24 hours; please supply your own for live testing
		liveTestOrderID := ""
		if liveTestOrderID == "" {
			t.Skip("liveTestOrderID names no order of the account's to look up")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetUserTradesByOrder(t.Context(), &UserTradesByOrderRequest{OrderID: liveTestOrderID})
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByOrder must not error")
		require.NotEmpty(t, result, "WebsocketAPI.GetUserTradesByOrder must return the order's trades")
		for i := range result {
			assert.Equalf(t, liveTestOrderID, result[i].OrderID, "WebsocketAPI.GetUserTradesByOrder should return only the order's trades, not trade %s", result[i].TradeID)
			assert.NotEmptyf(t, result[i].TradeID, "WebsocketAPI.GetUserTradesByOrder should return the ID of trade %d", i)
			assert.NotEmptyf(t, result[i].InstrumentName, "WebsocketAPI.GetUserTradesByOrder should return the instrument of trade %s", result[i].TradeID)
			assert.Falsef(t, result[i].Timestamp.Time().IsZero(), "WebsocketAPI.GetUserTradesByOrder should return the time of trade %s", result[i].TradeID)
			assert.Positivef(t, result[i].Amount, "WebsocketAPI.GetUserTradesByOrder should return the amount of trade %s", result[i].TradeID)
		}
	})

	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/get_user_trades_by_order", orderNotFoundReply)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().GetUserTradesByOrder(t.Context(), &UserTradesByOrderRequest{OrderID: "1"})
		if mockTests {
			requests := venue.received("private/get_user_trades_by_order")
			require.Len(t, requests, 1, "WebsocketAPI.GetUserTradesByOrder must send one request")
			assert.JSONEq(t, `{"order_id":"1"}`, string(requests[0].Params), "WebsocketAPI.GetUserTradesByOrder should ask for order ID 1's trades")
			assert.Equal(t, before+1, venue.requestCount(), "WebsocketAPI.GetUserTradesByOrder should send no other request")
		} else if err == nil {
			// The method's documentation gives no refusal, so Deribit may answer with no trades instead
			assert.Empty(t, result, "WebsocketAPI.GetUserTradesByOrder should return no trades for an order Deribit does not know")
			return
		}
		requireOrderNotFound(t, err, "WebsocketAPI.GetUserTradesByOrder")
		assert.Nil(t, result, "WebsocketAPI.GetUserTradesByOrder should return no trades with the refusal")
	})

	arg := &UserTradesByOrderRequest{OrderID: mockUserTradesOrderID}
	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetUserTradesByOrder(t.Context(), arg)
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByOrder must not error")
		assert.Equal(t, testUserTradesByOrder(), result, "WebsocketAPI.GetUserTradesByOrder should decode every field")
	})

	t.Run("an order without trades", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket answers with no trades in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/get_user_trades_by_order", `{"result":[]}`)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().GetUserTradesByOrder(t.Context(), arg)
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByOrder must not error for an order without trades")
		assert.Empty(t, result, "WebsocketAPI.GetUserTradesByOrder should return no trades for an order without trades")
		requests := venue.received("private/get_user_trades_by_order")
		require.Len(t, requests, 1, "WebsocketAPI.GetUserTradesByOrder must send one request")
		assert.JSONEq(t, `{"order_id":"`+mockUserTradesOrderID+`"}`, string(requests[0].Params), "WebsocketAPI.GetUserTradesByOrder should ask for the order's trades")
		assert.Equal(t, before+1, venue.requestCount(), "WebsocketAPI.GetUserTradesByOrder should send no other request")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetUserTradesByOrder(t.Context(), arg)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetUserTradesByOrder should error without an authenticated connection")
}

func TestWebsocketAPIMassQuote(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]MassQuoteResponse{
		`"errors_count":1`: {ErrorsCount: 1},
		`"pending_requests":[{"instrument_name":"BTC-PERPETUAL","side":"bid"}]`: {PendingRequests: []MassQuotePendingRequest{{InstrumentName: "BTC-PERPETUAL", Side: "bid"}}},
		`"pending_requests_count":2`: {PendingRequestsCount: 2},
	})
	_, err := newTestExchange(t).WebsocketAPI().MassQuote(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketAPI.MassQuote must reject a nil request")
	_, err = newTestExchange(t).WebsocketAPI().MassQuote(t.Context(), &MassQuoteRequest{MarketMakerProtectionGroup: "default"})
	require.ErrorIs(t, err, errMassQuoteIDRequired, "WebsocketAPI.MassQuote must reject an empty quote ID")

	t.Run("params", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue's requests are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/mass_quote", `{"result":{"orders":[]}}`)
		_, err := ex.WebsocketAPI().MassQuote(t.Context(), &MassQuoteRequest{
			WaitForResponse:            new(false),
			QuoteID:                    "2",
			MarketMakerProtectionGroup: "default",
			ValidUntil:                 time.UnixMilli(1700000000000),
			Quotes: []MassQuoteEntry{
				{InstrumentName: "BTC-PERPETUAL", Bid: &MassQuoteSide{Amount: new(0.0)}, Ask: &MassQuoteSide{Price: new(43800.0), PostOnly: true}},
				{InstrumentName: "ETH-PERPETUAL", QuoteSetID: "futures", Bid: &MassQuoteSide{Price: new(3900.0), Amount: new(10.0), PostOnly: true, RejectPostOnly: true}},
			},
		})
		require.NoError(t, err, "WebsocketAPI.MassQuote must not error")
		sent := venue.received("private/mass_quote")
		require.Len(t, sent, 1, "WebsocketAPI.MassQuote must send one private/mass_quote over the websocket")
		exp := `{"wait_for_response":false,"quote_id":"2","mmp_group":"default","valid_until":1700000000000,"quotes":[{"instrument_name":"BTC-PERPETUAL","bid":{"amount":0},"ask":{"price":43800,"post_only":true}},{"instrument_name":"ETH-PERPETUAL","quote_set_id":"futures","bid":{"price":3900,"amount":10,"post_only":true,"reject_post_only":true}}]}`
		assert.JSONEq(t, exp, string(sent[0].Params), "WebsocketAPI.MassQuote should send every setting of a side, a false wait_for_response and a zero amount, which cancels the side, and leave out an unset price")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().MassQuote(t.Context(), newLiveTradingMassQuoteRequest())
		cancelLiveTradingQuoteIfPlaced(t, err)
		requireRefusedOnMerits(t, err, "WebsocketAPI.MassQuote")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().MassQuote(t.Context(), mockMassQuoteRequest())
		require.NoError(t, err, "WebsocketAPI.MassQuote must not error")
		assert.Equal(t, testMassQuoteResponse(), result, "WebsocketAPI.MassQuote should decode every field")
	})

	t.Run("a partly filled quote", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket answers with the partly filled quote in mock mode")
		}
		reply := `{"orders":[` + testPartlyFilledQuote + `],"trades":[]}`
		var exp *MassQuoteResponse
		require.NoError(t, json.Unmarshal([]byte(reply), &exp), "Unmarshal must not error")
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/mass_quote", `{"result":`+reply+`}`)
		result, err := ex.WebsocketAPI().MassQuote(t.Context(), mockMassQuoteRequest())
		require.NoError(t, err, "WebsocketAPI.MassQuote must not error for a partly filled quote")
		assert.Equal(t, exp, result, "WebsocketAPI.MassQuote should return a quote's amount as Deribit gives it")
	})

	t.Run("an error with its code and message beside it", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket answers with the error in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/mass_quote", `{"result":{"orders":[],"trades":[],"errors":[{"instrument_name":"BTC-PERPETUAL","side":"ask","error":{"data":{"reason":"price"}},"code":10007,"message":"price_too_high 43666.4288"}]}}`)
		result, err := ex.WebsocketAPI().MassQuote(t.Context(), mockMassQuoteRequest())
		require.NoError(t, err, "WebsocketAPI.MassQuote must not error for a quote side Deribit rejected")
		exp := &MassQuoteResponse{
			Orders: []OrderResponse{},
			Trades: []UserTradeResponse{},
			Errors: []MassQuoteError{{InstrumentName: "BTC-PERPETUAL", Side: "ask", Error: &APIError{Data: json.RawMessage(`{"reason":"price"}`)}, Code: 10007, Message: "price_too_high 43666.4288"}},
		}
		assert.Equal(t, exp, result, "WebsocketAPI.MassQuote should decode an error's code and message sent beside it")
	})

	_, err = newTestExchange(t).WebsocketAPI().MassQuote(t.Context(), mockMassQuoteRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.MassQuote should error without an authenticated connection")
}

func TestWebsocketAPIMovePositions(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().MovePositions(t.Context(), newLiveTradingMovePositionsRequest(t))
		requireRefusedOnMerits(t, err, "WebsocketAPI.MovePositions")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().MovePositions(t.Context(), mockMovePositionsRequest())
		require.NoError(t, err, "WebsocketAPI.MovePositions must not error")
		assert.Equal(t, testPositionMoveTrades(), result, "WebsocketAPI.MovePositions should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().MovePositions(t.Context(), mockMovePositionsRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.MovePositions should error without an authenticated connection")
}

func TestWebsocketAPIResetMarketMakerProtection(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		setLiveTradingMarketMakerProtectionConfig(t, e.SetMarketMakerProtectionConfig)
		arg := &MarketMakerProtectionGroupRequest{IndexName: liveTradingIndexName}
		require.NoError(t, ex.WebsocketAPI().ResetMarketMakerProtection(t.Context(), arg), "WebsocketAPI.ResetMarketMakerProtection must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		arg := mockMarketMakerProtectionGroupRequest()
		require.NoError(t, ex.WebsocketAPI().ResetMarketMakerProtection(t.Context(), arg), "WebsocketAPI.ResetMarketMakerProtection must not error")
	})

	err := newTestExchange(t).WebsocketAPI().ResetMarketMakerProtection(t.Context(), mockMarketMakerProtectionGroupRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.ResetMarketMakerProtection should error without an authenticated connection")
}

func TestWebsocketAPISell(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().Sell(t.Context(), newLiveTradingOrderRequest(t, DirectionSell))
		require.NoError(t, err, "WebsocketAPI.Sell must not error")
		assert.Equal(t, "open", result.Order.OrderState, "WebsocketAPI.Sell should place a resting order")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().Sell(t.Context(), mockSellRequest())
		require.NoError(t, err, "WebsocketAPI.Sell must not error")
		assert.Equal(t, testPlacedOrderResponse(), result, "WebsocketAPI.Sell should decode every field")
	})

	t.Run("one order cancelling the other", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket answers with the pair of orders in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/sell", `{"result":`+mockOneCancelsOtherResult+`}`)
		before := venue.requestCount()
		result, err := ex.WebsocketAPI().Sell(t.Context(), mockOneCancelsOtherRequest())
		require.NoError(t, err, "WebsocketAPI.Sell must not error")
		assert.Equal(t, testOneCancelsOtherResponse(), result, "WebsocketAPI.Sell should return both of the orders placed and their trades")
		assert.Equal(t, []string{"private/sell " + mockOneCancelsOtherParams}, venue.sentSince(before), "WebsocketAPI.Sell should send the pair once")
	})

	_, err := newTestExchange(t).WebsocketAPI().Sell(t.Context(), mockSellRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.Sell should error without an authenticated connection")
}

func TestWebsocketAPISetMarketMakerProtectionConfig(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		result := setLiveTradingMarketMakerProtectionConfig(t, ex.WebsocketAPI().SetMarketMakerProtectionConfig)
		assert.NotEmpty(t, result, "WebsocketAPI.SetMarketMakerProtectionConfig should return the configuration")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().SetMarketMakerProtectionConfig(t.Context(), mockSetMarketMakerProtectionConfigRequest())
		require.NoError(t, err, "WebsocketAPI.SetMarketMakerProtectionConfig must not error")
		assert.Equal(t, testSetMarketMakerProtectionConfigs(), result, "WebsocketAPI.SetMarketMakerProtectionConfig should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().SetMarketMakerProtectionConfig(t.Context(), mockSetMarketMakerProtectionConfigRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.SetMarketMakerProtectionConfig should error without an authenticated connection")
}
