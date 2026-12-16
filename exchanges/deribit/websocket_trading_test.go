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

	_, err := newTestExchange(t).WebsocketAPI().Buy(t.Context(), mockBuyRequest())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.Buy should error without an authenticated connection")
}

func TestWebsocketAPICancelOrderByID(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		_, order := placeLiveTradingOrder(t)
		result, err := ex.WebsocketAPI().CancelOrderByID(t.Context(), order.OrderID)
		require.NoError(t, err, "WebsocketAPI.CancelOrderByID must not error")
		assert.Equal(t, "cancelled", result.OrderState, "WebsocketAPI.CancelOrderByID should cancel the order")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().CancelOrderByID(t.Context(), mockCancelOrderID)
		require.NoError(t, err, "WebsocketAPI.CancelOrderByID must not error")
		assert.Equal(t, testCancelledOrder(), result, "WebsocketAPI.CancelOrderByID should decode every field")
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
		placeLiveTradingOrder(t)
		result, err := ex.WebsocketAPI().CancelAll(t.Context(), &CancelAllRequest{})
		require.NoError(t, err, "WebsocketAPI.CancelAll must not error")
		assert.Positive(t, result.CancelledCount, "WebsocketAPI.CancelAll should cancel the test's order")
	})

	t.Run("mocked", func(t *testing.T) {
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().CancelAll(t.Context(), &CancelAllRequest{})
		require.NoError(t, err, "WebsocketAPI.CancelAll must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "WebsocketAPI.CancelAll should decode the count")
	})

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
		placeLiveTradingOrder(t)
		result, err := ex.WebsocketAPI().CancelAllByCurrency(t.Context(), &CancelAllByCurrencyRequest{Currency: currency.BTC, Kind: KindFuture})
		require.NoError(t, err, "WebsocketAPI.CancelAllByCurrency must not error")
		assert.Positive(t, result.CancelledCount, "WebsocketAPI.CancelAllByCurrency should cancel the test's order")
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
		placeLiveTradingOrder(t)
		result, err := ex.WebsocketAPI().CancelAllByCurrencyPair(t.Context(), &CancelAllByCurrencyPairRequest{CurrencyPair: liveTradingIndexName, Kind: KindFuture})
		require.NoError(t, err, "WebsocketAPI.CancelAllByCurrencyPair must not error")
		assert.Positive(t, result.CancelledCount, "WebsocketAPI.CancelAllByCurrencyPair should cancel the test's order")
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
		placeLiveTradingOrder(t)
		result, err := ex.WebsocketAPI().CancelAllByInstrument(t.Context(), &CancelAllByInstrumentRequest{InstrumentName: liveTradingInstrument})
		require.NoError(t, err, "WebsocketAPI.CancelAllByInstrument must not error")
		assert.Positive(t, result.CancelledCount, "WebsocketAPI.CancelAllByInstrument should cancel the test's order")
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
		placeLiveTradingOrder(t)
		result, err := ex.WebsocketAPI().CancelAllByKindOrType(t.Context(), &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC}, Kind: KindFuture})
		require.NoError(t, err, "WebsocketAPI.CancelAllByKindOrType must not error")
		assert.Positive(t, result.CancelledCount, "WebsocketAPI.CancelAllByKindOrType should cancel the test's order")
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
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		placed, _ := placeLiveTradingOrder(t)
		result, err := ex.WebsocketAPI().CancelByLabel(t.Context(), &CancelByLabelRequest{Label: placed.Label, Currency: currency.BTC})
		require.NoError(t, err, "WebsocketAPI.CancelByLabel must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 1}, result, "WebsocketAPI.CancelByLabel should cancel the order with the label")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().CancelByLabel(t.Context(), mockCancelByLabelRequest())
		require.NoError(t, err, "WebsocketAPI.CancelByLabel must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "WebsocketAPI.CancelByLabel should decode the count")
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
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		placed, order := placeLiveTradingOrder(t)
		arg := &EditOrderRequest{OrderID: order.OrderID, Amount: placed.Amount, Price: placed.Price - 10, PostOnly: new(true), RejectPostOnly: true}
		result, err := ex.WebsocketAPI().EditOrder(t.Context(), arg)
		require.NoError(t, err, "WebsocketAPI.EditOrder must not error")
		assert.Equal(t, arg.Price, result.Order.Price.Value, "WebsocketAPI.EditOrder should reprice the order")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().EditOrder(t.Context(), mockEditOrderRequest())
		require.NoError(t, err, "WebsocketAPI.EditOrder must not error")
		assert.Equal(t, testEditedOrderResponse(), result, "WebsocketAPI.EditOrder should decode every field")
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
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		placed, _ := placeLiveTradingOrder(t)
		arg := &EditOrderByLabelRequest{InstrumentName: placed.InstrumentName, Label: placed.Label, Amount: placed.Amount, Price: placed.Price - 10, PostOnly: new(true), RejectPostOnly: true}
		result, err := ex.WebsocketAPI().EditOrderByLabel(t.Context(), arg)
		require.NoError(t, err, "WebsocketAPI.EditOrderByLabel must not error")
		assert.Equal(t, arg.Price, result.Order.Price.Value, "WebsocketAPI.EditOrderByLabel should reprice the order")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().EditOrderByLabel(t.Context(), mockEditOrderByLabelRequest())
		require.NoError(t, err, "WebsocketAPI.EditOrderByLabel must not error")
		assert.Equal(t, testEditedOrderResponse(), result, "WebsocketAPI.EditOrderByLabel should decode every field")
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
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		_, order := placeLiveTradingOrder(t)
		result, err := ex.WebsocketAPI().GetOrderMarginByIDs(t.Context(), []string{order.OrderID})
		require.NoError(t, err, "WebsocketAPI.GetOrderMarginByIDs must not error")
		assert.Len(t, result, 1, "WebsocketAPI.GetOrderMarginByIDs should return the order's margin")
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
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		_, order := placeLiveTradingOrder(t)
		orderID := order.OrderID
		result, err := ex.WebsocketAPI().GetOrderState(t.Context(), orderID)
		require.NoError(t, err, "WebsocketAPI.GetOrderState must not error")
		assert.Equal(t, orderID, result.OrderID, "WebsocketAPI.GetOrderState should return the order")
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
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newWebsocketTestExchange(t)
		_, order := placeLiveTradingOrder(t)
		result, err := ex.WebsocketAPI().GetUserTradesByOrder(t.Context(), &UserTradesByOrderRequest{OrderID: order.OrderID})
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByOrder must not error")
		assert.Empty(t, result, "WebsocketAPI.GetUserTradesByOrder should return no trades for an unfilled order")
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

	_, err := newTestExchange(t).WebsocketAPI().GetUserTradesByOrder(t.Context(), arg)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetUserTradesByOrder should error without an authenticated connection")
}

func TestWebsocketAPIMassQuote(t *testing.T) {
	t.Parallel()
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
			Quotes:                     []MassQuoteEntry{{InstrumentName: "BTC-PERPETUAL", Bid: &MassQuoteSide{Amount: new(0.0)}, Ask: &MassQuoteSide{Price: new(43800.0), PostOnly: true}}},
		})
		require.NoError(t, err, "WebsocketAPI.MassQuote must not error")
		sent := venue.received("private/mass_quote")
		require.Len(t, sent, 1, "WebsocketAPI.MassQuote must send one private/mass_quote over the websocket")
		exp := `{"wait_for_response":false,"quote_id":"2","mmp_group":"default","valid_until":1700000000000,"quotes":[{"instrument_name":"BTC-PERPETUAL","bid":{"amount":0},"ask":{"price":43800,"post_only":true}}]}`
		assert.JSONEq(t, exp, string(sent[0].Params), "WebsocketAPI.MassQuote should send a false wait_for_response and a zero amount, which cancels the side, and leave out an unset price")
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
