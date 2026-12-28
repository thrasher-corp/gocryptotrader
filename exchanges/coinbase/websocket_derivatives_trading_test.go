package coinbase

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestWebsocketAPIBuy(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesBuyRequest()
	if !mockTests {
		req = newDerivativesTradingLiveOrderRequest(t, DerivativesDirectionBuy)
	}
	resp, err := ex.WebsocketAPI().Buy(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.Buy must not error")
	if mockTests {
		assert.Equal(t, testDerivativesPlacedOrderResponse(), resp, "WebsocketAPI.Buy should decode every field")
	} else {
		assert.Equal(t, DerivativesOrderStateOpen, resp.Order.OrderState, "WebsocketAPI.Buy should place a resting order")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().Buy(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.Buy should refuse an unauthenticated connection")
}

// assertDerivativesVenueRequest checks that the requests the mock has received, beside those whose methods
// derivativesVenueSessionMethods lists, are one JSON-RPC 2.0 request for method, with params when they are given, so no
// other request came before it, or after it by the time of the check
func assertDerivativesVenueRequest(t *testing.T, venue *derivativesVenue, method, params string) {
	t.Helper()
	requests := venue.testRequests()
	methods := make([]string, len(requests))
	for i := range requests {
		methods[i] = requests[i].Method
	}
	if !assert.Equalf(t, []string{method}, methods, "the mock should receive a %s request and no other beside the session's", method) {
		return
	}
	assert.Equalf(t, "2.0", requests[0].JSONRPC, "the mock should receive the %s request as JSON-RPC 2.0", method)
	if params != "" {
		assert.JSONEqf(t, params, string(requests[0].Params), "the mock should receive the %s request's params", method)
	}
}

func TestWebsocketAPICancelOrderByID(t *testing.T) {
	t.Parallel()
	t.Run("cancels the order", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock's order is not the account's, so the gateway would refuse to cancel it")
		}
		ex, venue := newDerivativesWebsocketTestExchange(t)
		resp, err := ex.WebsocketAPI().CancelOrderByID(t.Context(), mockDerivativesCancelOrderByIDRequest())
		require.NoError(t, err, "WebsocketAPI.CancelOrderByID must not error")
		assert.Equal(t, testDerivativesCancelledOrder(), resp, "WebsocketAPI.CancelOrderByID should decode every field")
		assertDerivativesVenueRequest(t, venue, "private/cancel", "")
	})
	t.Run("refuses an order the gateway does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		if mockTests {
			venue.override("private/cancel", []byte(derivativesTradingOrderNotFound))
		}
		_, err := ex.WebsocketAPI().CancelOrderByID(t.Context(), &DerivativesCancelOrderByIDRequest{OrderID: derivativesTradingUnknownOrderID})
		assertDerivativesOrderNotFound(t, err, "WebsocketAPI.CancelOrderByID")
		if mockTests {
			assertDerivativesVenueRequest(t, venue, "private/cancel", `{"order_id":"1"}`)
		}
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().CancelOrderByID(t.Context(), mockDerivativesCancelOrderByIDRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.CancelOrderByID should refuse an unauthenticated connection")
}

func TestWebsocketAPICancelAll(t *testing.T) {
	// Serial, as the live case cancels every open order in its scope, which would cancel the live orders of the tests
	// running beside it
	t.Run("cancels every order", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		if !mockTests {
			testDerivativesTradingLiveCancelAll(t, func(ctx context.Context) (*DerivativesCancelAllResponse, error) {
				return ex.WebsocketAPI().CancelAll(ctx, &DerivativesCancelAllRequest{})
			})
			return
		}
		resp, err := ex.WebsocketAPI().CancelAll(t.Context(), mockDerivativesCancelAllRequest())
		require.NoError(t, err, "WebsocketAPI.CancelAll must not error")
		assert.Equal(t, &DerivativesCancelAllResponse{CancelledCount: 4}, resp, "WebsocketAPI.CancelAll should decode the count")
		assertDerivativesVenueRequest(t, venue, "private/cancel_all", "")
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().CancelAll(t.Context(), mockDerivativesCancelAllRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.CancelAll should refuse an unauthenticated connection")
}

func TestWebsocketAPICancelAllByCurrency(t *testing.T) {
	// Serial, as the live case cancels every open order in its scope, which would cancel the live orders of the tests
	// running beside it
	t.Run("cancels the currency's orders", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		if !mockTests {
			testDerivativesTradingLiveCancelAll(t, func(ctx context.Context) (*DerivativesCancelAllResponse, error) {
				return ex.WebsocketAPI().CancelAllByCurrency(ctx, &DerivativesCancelAllByCurrencyRequest{Currency: derivativesTradingLiveCurrency, Kind: DerivativesKindFuture, Type: DerivativesCancelOrderTypeLimit})
			})
			return
		}
		resp, err := ex.WebsocketAPI().CancelAllByCurrency(t.Context(), mockDerivativesCancelAllByCurrencyRequest())
		require.NoError(t, err, "WebsocketAPI.CancelAllByCurrency must not error")
		assert.Equal(t, &DerivativesCancelAllResponse{CancelledCount: 4}, resp, "WebsocketAPI.CancelAllByCurrency should decode the count")
		assertDerivativesVenueRequest(t, venue, "private/cancel_all_by_currency", "")
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().CancelAllByCurrency(t.Context(), mockDerivativesCancelAllByCurrencyRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.CancelAllByCurrency should refuse an unauthenticated connection")
}

func TestWebsocketAPICancelAllByCurrencyPair(t *testing.T) {
	// Serial, as the live case cancels every open order in its scope, which would cancel the live orders of the tests
	// running beside it
	t.Run("cancels the currency pair's orders", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		if !mockTests {
			testDerivativesTradingLiveCancelAll(t, func(ctx context.Context) (*DerivativesCancelAllResponse, error) {
				return ex.WebsocketAPI().CancelAllByCurrencyPair(ctx, &DerivativesCancelAllByCurrencyPairRequest{CurrencyPair: derivativesTradingLiveCurrencyPair, Kind: DerivativesKindFuture, Type: DerivativesCancelOrderTypeLimit})
			})
			return
		}
		resp, err := ex.WebsocketAPI().CancelAllByCurrencyPair(t.Context(), mockDerivativesCancelAllByCurrencyPairRequest())
		require.NoError(t, err, "WebsocketAPI.CancelAllByCurrencyPair must not error")
		assert.Equal(t, &DerivativesCancelAllResponse{CancelledCount: 4}, resp, "WebsocketAPI.CancelAllByCurrencyPair should decode the count")
		assertDerivativesVenueRequest(t, venue, "private/cancel_all_by_currency_pair", "")
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().CancelAllByCurrencyPair(t.Context(), mockDerivativesCancelAllByCurrencyPairRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.CancelAllByCurrencyPair should refuse an unauthenticated connection")
}

func TestWebsocketAPICancelAllByInstrument(t *testing.T) {
	// Serial, as the live case cancels every open order in its scope, which would cancel the live orders of the tests
	// running beside it
	t.Run("cancels the instrument's orders", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		if !mockTests {
			testDerivativesTradingLiveCancelAll(t, func(ctx context.Context) (*DerivativesCancelAllResponse, error) {
				return ex.WebsocketAPI().CancelAllByInstrument(ctx, &DerivativesCancelAllByInstrumentRequest{InstrumentName: derivativesTradingLiveInstrument, Type: DerivativesCancelOrderTypeLimit})
			})
			return
		}
		resp, err := ex.WebsocketAPI().CancelAllByInstrument(t.Context(), mockDerivativesCancelAllByInstrumentRequest())
		require.NoError(t, err, "WebsocketAPI.CancelAllByInstrument must not error")
		assert.Equal(t, &DerivativesCancelAllResponse{CancelledCount: 4}, resp, "WebsocketAPI.CancelAllByInstrument should decode the count")
		assertDerivativesVenueRequest(t, venue, "private/cancel_all_by_instrument", "")
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().CancelAllByInstrument(t.Context(), mockDerivativesCancelAllByInstrumentRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.CancelAllByInstrument should refuse an unauthenticated connection")
}

func TestWebsocketAPICancelAllByKindOrType(t *testing.T) {
	// Serial, as the live case cancels every open order in its scope, which would cancel the live orders of the tests
	// running beside it
	t.Run("cancels orders by kind or type", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		if !mockTests {
			testDerivativesTradingLiveCancelAll(t, func(ctx context.Context) (*DerivativesCancelAllResponse, error) {
				return ex.WebsocketAPI().CancelAllByKindOrType(ctx, &DerivativesCancelAllByKindOrTypeRequest{Currencies: []currency.Code{derivativesTradingLiveCurrency}, Kind: DerivativesKindFuture, Type: DerivativesCancelOrderTypeLimit})
			})
			return
		}
		resp, err := ex.WebsocketAPI().CancelAllByKindOrType(t.Context(), mockDerivativesCancelAllByKindOrTypeRequest())
		require.NoError(t, err, "WebsocketAPI.CancelAllByKindOrType must not error")
		assert.Equal(t, &DerivativesCancelAllResponse{CancelledCount: 4}, resp, "WebsocketAPI.CancelAllByKindOrType should decode the count")
		assertDerivativesVenueRequest(t, venue, "private/cancel_all_by_kind_or_type", "")
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().CancelAllByKindOrType(t.Context(), mockDerivativesCancelAllByKindOrTypeRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.CancelAllByKindOrType should refuse an unauthenticated connection")
}

func TestWebsocketAPICancelByLabel(t *testing.T) {
	t.Parallel()
	t.Run("cancels the orders with the label", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock's orders are not the account's, so the gateway would cancel none of them")
		}
		ex, venue := newDerivativesWebsocketTestExchange(t)
		resp, err := ex.WebsocketAPI().CancelByLabel(t.Context(), mockDerivativesCancelByLabelRequest())
		require.NoError(t, err, "WebsocketAPI.CancelByLabel must not error")
		assert.Equal(t, &DerivativesCancelAllResponse{CancelledCount: 4}, resp, "WebsocketAPI.CancelByLabel should decode the count")
		assertDerivativesVenueRequest(t, venue, "private/cancel_by_label", "")
	})
	// The gateway's docs give the count of the orders a cancel by label cancels, so a label no order holds is answered
	// with none cancelled rather than refused; that has not been checked against the gateway itself
	t.Run("cancels no order for a label the gateway does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		if mockTests {
			venue.override("private/cancel_by_label", []byte(`{"result":0}`))
		}
		resp, err := ex.WebsocketAPI().CancelByLabel(t.Context(), &DerivativesCancelByLabelRequest{Label: derivativesTradingUnknownLabel, Currency: derivativesTradingLiveCurrency})
		require.NoError(t, err, "WebsocketAPI.CancelByLabel must not error")
		assert.Equal(t, &DerivativesCancelAllResponse{}, resp, "WebsocketAPI.CancelByLabel should cancel no order")
		if mockTests {
			assertDerivativesVenueRequest(t, venue, "private/cancel_by_label", `{"label":"gct-no-orders","currency":"USDC"}`)
		}
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().CancelByLabel(t.Context(), mockDerivativesCancelByLabelRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.CancelByLabel should refuse an unauthenticated connection")
}

func TestWebsocketAPIClosePosition(t *testing.T) {
	t.Parallel()
	t.Run("closes nothing without a position", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mock records the close of a position the account holds, which the next case checks")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, _ := newDerivativesWebsocketTestExchange(t)
		testDerivativesTradingLiveClosePosition(t, func(ctx context.Context, req *DerivativesClosePositionRequest) (*DerivativesOrderTradesResponse, error) {
			return ex.WebsocketAPI().ClosePosition(ctx, req)
		})
	})
	t.Run("closes the position", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("live tests close no position the account holds, so the case before runs live instead")
		}
		ex, _ := newDerivativesWebsocketTestExchange(t)
		resp, err := ex.WebsocketAPI().ClosePosition(t.Context(), mockDerivativesClosePositionRequest())
		require.NoError(t, err, "WebsocketAPI.ClosePosition must not error")
		assert.Equal(t, testDerivativesPlacedOrderResponse(), resp, "WebsocketAPI.ClosePosition should decode every field")
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().ClosePosition(t.Context(), mockDerivativesClosePositionRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.ClosePosition should refuse an unauthenticated connection")
}

func TestWebsocketAPIEditOrder(t *testing.T) {
	t.Parallel()
	t.Run("reprices the order", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock's order is not the account's, so the gateway would refuse to edit it")
		}
		ex, venue := newDerivativesWebsocketTestExchange(t)
		resp, err := ex.WebsocketAPI().EditOrder(t.Context(), mockDerivativesEditOrderRequest())
		require.NoError(t, err, "WebsocketAPI.EditOrder must not error")
		assert.Equal(t, testDerivativesEditedOrderResponse(), resp, "WebsocketAPI.EditOrder should decode every field")
		assertDerivativesVenueRequest(t, venue, "private/edit", "")
	})
	t.Run("refuses an order the gateway does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		if mockTests {
			venue.override("private/edit", []byte(derivativesTradingOrderNotFound))
		}
		// Post only, refused rather than repriced should it cross, so the edit takes no liquidity whatever order holds the ID
		_, err := ex.WebsocketAPI().EditOrder(t.Context(), &DerivativesEditOrderRequest{OrderID: derivativesTradingUnknownOrderID, Amount: derivativesTradingLiveAmount, Price: 1000, PostOnly: true, RejectPostOnly: true})
		assertDerivativesOrderNotFound(t, err, "WebsocketAPI.EditOrder")
		if mockTests {
			assertDerivativesVenueRequest(t, venue, "private/edit", `{"order_id":"1","amount":0.0001,"price":1000,"post_only":true,"reject_post_only":true}`)
		}
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().EditOrder(t.Context(), mockDerivativesEditOrderRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.EditOrder should refuse an unauthenticated connection")
}

func TestWebsocketAPIEditOrderByLabel(t *testing.T) {
	t.Parallel()
	t.Run("reprices the order with the label", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock's order is not the account's, so the gateway would refuse to edit it")
		}
		ex, venue := newDerivativesWebsocketTestExchange(t)
		resp, err := ex.WebsocketAPI().EditOrderByLabel(t.Context(), mockDerivativesEditOrderByLabelRequest())
		require.NoError(t, err, "WebsocketAPI.EditOrderByLabel must not error")
		assert.Equal(t, testDerivativesEditedOrderResponse(), resp, "WebsocketAPI.EditOrderByLabel should decode every field")
		assertDerivativesVenueRequest(t, venue, "private/edit_by_label", "")
	})
	t.Run("refuses a label the gateway does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		if mockTests {
			venue.override("private/edit_by_label", []byte(derivativesTradingOrderNotFound))
		}
		// Post only, refused rather than repriced should it cross, so the edit takes no liquidity whatever order holds the
		// label
		_, err := ex.WebsocketAPI().EditOrderByLabel(t.Context(), &DerivativesEditOrderByLabelRequest{InstrumentName: derivativesTradingLiveInstrument, Label: derivativesTradingUnknownLabel, Amount: derivativesTradingLiveAmount, Price: 1000, PostOnly: true, RejectPostOnly: true})
		assertDerivativesLabelNotFound(t, err, "WebsocketAPI.EditOrderByLabel")
		if mockTests {
			assertDerivativesVenueRequest(t, venue, "private/edit_by_label", `{"instrument_name":"BTC_USDC-PERPETUAL","label":"gct-no-orders","amount":0.0001,"price":1000,"post_only":true,"reject_post_only":true}`)
		}
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().EditOrderByLabel(t.Context(), mockDerivativesEditOrderByLabelRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.EditOrderByLabel should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetMargins(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesMarginsRequest()
	if !mockTests {
		req = &DerivativesMarginsRequest{InstrumentName: derivativesTradingLiveInstrument, Amount: derivativesTradingLiveAmount, Price: getDerivativesTradingLiveTicker(t).MarkPrice}
	}
	resp, err := ex.WebsocketAPI().GetMargins(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetMargins must not error")
	if mockTests {
		assert.Equal(t, testDerivativesMarginsResponse(), resp, "WebsocketAPI.GetMargins should decode every field")
	} else {
		assert.Positive(t, resp.MaximumPrice, "WebsocketAPI.GetMargins should return the highest buy price")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetMargins(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetMargins should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetMaxOrderSize(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesMaxOrderSizeRequest()
	if !mockTests {
		req = &DerivativesMaxOrderSizeRequest{InstrumentName: derivativesTradingLiveInstrument}
	}
	resp, err := ex.WebsocketAPI().GetMaxOrderSize(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetMaxOrderSize must not error")
	if mockTests {
		assert.Equal(t, testDerivativesMaxOrderSizeResponse(), resp, "WebsocketAPI.GetMaxOrderSize should decode every field")
	} else {
		assert.Positive(t, resp.BuyPrice, "WebsocketAPI.GetMaxOrderSize should return the reference buy price")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetMaxOrderSize(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetMaxOrderSize should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesOpenOrdersRequest()
	if !mockTests {
		req = &DerivativesOpenOrdersRequest{}
	}
	resp, err := ex.WebsocketAPI().GetOpenOrders(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetOpenOrders must not error")
	if mockTests {
		assert.Equal(t, testDerivativesOpenOrders(), resp, "WebsocketAPI.GetOpenOrders should decode every field")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetOpenOrders(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetOpenOrders should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetOpenOrdersByCurrency(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesOpenOrdersByCurrencyRequest()
	if !mockTests {
		req = &DerivativesOpenOrdersByCurrencyRequest{Currency: derivativesTradingLiveCurrency}
	}
	resp, err := ex.WebsocketAPI().GetOpenOrdersByCurrency(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetOpenOrdersByCurrency must not error")
	if mockTests {
		assert.Equal(t, testDerivativesOpenOrders(), resp, "WebsocketAPI.GetOpenOrdersByCurrency should decode every field")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetOpenOrdersByCurrency(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetOpenOrdersByCurrency should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetOpenOrdersByInstrument(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesOpenOrdersByInstrumentRequest()
	if !mockTests {
		req = &DerivativesOpenOrdersByInstrumentRequest{InstrumentName: derivativesTradingLiveInstrument}
	}
	resp, err := ex.WebsocketAPI().GetOpenOrdersByInstrument(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetOpenOrdersByInstrument must not error")
	if mockTests {
		assert.Equal(t, testDerivativesOpenOrders(), resp, "WebsocketAPI.GetOpenOrdersByInstrument should decode every field")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetOpenOrdersByInstrument(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetOpenOrdersByInstrument should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetOpenOrdersByLabel(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesOpenOrdersByLabelRequest()
	if !mockTests {
		req = &DerivativesOpenOrdersByLabelRequest{Currency: derivativesTradingLiveCurrency, Label: derivativesTradingUnknownLabel}
	}
	resp, err := ex.WebsocketAPI().GetOpenOrdersByLabel(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetOpenOrdersByLabel must not error")
	if mockTests {
		assert.Equal(t, testDerivativesOpenOrders(), resp, "WebsocketAPI.GetOpenOrdersByLabel should decode every field")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetOpenOrdersByLabel(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetOpenOrdersByLabel should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetOrderHistoryByCurrency(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesOrderHistoryByCurrencyRequest()
	if !mockTests {
		req = &DerivativesOrderHistoryByCurrencyRequest{Currency: derivativesTradingLiveCurrency, Count: 1}
	}
	resp, err := ex.WebsocketAPI().GetOrderHistoryByCurrency(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetOrderHistoryByCurrency must not error")
	if mockTests {
		assert.Equal(t, testDerivativesOrderHistoryResponse(), resp, "WebsocketAPI.GetOrderHistoryByCurrency should decode every field")
	} else {
		assert.LessOrEqual(t, len(resp.Orders), 1, "WebsocketAPI.GetOrderHistoryByCurrency should return at most the count of orders")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetOrderHistoryByCurrency(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetOrderHistoryByCurrency should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetOrderHistoryByInstrument(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesOrderHistoryByInstrumentRequest()
	if !mockTests {
		req = &DerivativesOrderHistoryByInstrumentRequest{InstrumentName: derivativesTradingLiveInstrument, Count: 1}
	}
	resp, err := ex.WebsocketAPI().GetOrderHistoryByInstrument(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetOrderHistoryByInstrument must not error")
	if mockTests {
		assert.Equal(t, testDerivativesOrderHistoryResponse(), resp, "WebsocketAPI.GetOrderHistoryByInstrument should decode every field")
	} else {
		assert.LessOrEqual(t, len(resp.Orders), 1, "WebsocketAPI.GetOrderHistoryByInstrument should return at most the count of orders")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetOrderHistoryByInstrument(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetOrderHistoryByInstrument should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetOrderMarginByIDs(t *testing.T) {
	t.Parallel()
	t.Run("returns the orders' margins", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		req := mockDerivativesOrderMarginByIDsRequest()
		if !mockTests {
			// liveTestOrderID is the order ID of an open order of the account's main account; please supply your own for
			// live testing
			liveTestOrderID := ""
			if liveTestOrderID == "" {
				t.Skip("liveTestOrderID names no order of the account's to look up")
			}
			req.OrderIDs = []string{liveTestOrderID}
		}
		ex, venue := newDerivativesWebsocketTestExchange(t)
		resp, err := ex.WebsocketAPI().GetOrderMarginByIDs(t.Context(), req)
		require.NoError(t, err, "WebsocketAPI.GetOrderMarginByIDs must not error")
		if mockTests {
			assert.Equal(t, testDerivativesOrderMargins(), resp, "WebsocketAPI.GetOrderMarginByIDs should decode every field")
			assertDerivativesVenueRequest(t, venue, "private/get_order_margin_by_ids", "")
			return
		}
		require.Len(t, resp, 1, "WebsocketAPI.GetOrderMarginByIDs must return the order's margin")
		assert.Equal(t, req.OrderIDs[0], resp[0].OrderID, "WebsocketAPI.GetOrderMarginByIDs should return the order's margin")
		assert.False(t, resp[0].InitialMarginCurrency.IsEmpty(), "WebsocketAPI.GetOrderMarginByIDs should return the margin's currency")
	})
	t.Run("refuses orders the gateway does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		if mockTests {
			venue.override("private/get_order_margin_by_ids", []byte(derivativesTradingOrderNotFound))
		}
		_, err := ex.WebsocketAPI().GetOrderMarginByIDs(t.Context(), &DerivativesOrderMarginByIDsRequest{OrderIDs: []string{derivativesTradingUnknownOrderID, derivativesTradingSecondUnknownOrderID}})
		assertDerivativesOrderNotFound(t, err, "WebsocketAPI.GetOrderMarginByIDs")
		if mockTests {
			assertDerivativesVenueRequest(t, venue, "private/get_order_margin_by_ids", `{"ids":["1","2"]}`)
		}
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().GetOrderMarginByIDs(t.Context(), mockDerivativesOrderMarginByIDsRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetOrderMarginByIDs should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetOrderState(t *testing.T) {
	t.Parallel()
	t.Run("returns the order's state", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		req := mockDerivativesOrderStateRequest()
		if !mockTests {
			// liveTestOrderID is the order ID of an order of the account's main account, open or closed within the last 30
			// minutes, as the gateway reports an order's state no longer; please supply your own for live testing
			liveTestOrderID := ""
			if liveTestOrderID == "" {
				t.Skip("liveTestOrderID names no order of the account's to look up")
			}
			req.OrderID = liveTestOrderID
		}
		ex, venue := newDerivativesWebsocketTestExchange(t)
		resp, err := ex.WebsocketAPI().GetOrderState(t.Context(), req)
		require.NoError(t, err, "WebsocketAPI.GetOrderState must not error")
		if mockTests {
			assert.Equal(t, testDerivativesOrderState(""), resp, "WebsocketAPI.GetOrderState should decode every field")
			assertDerivativesVenueRequest(t, venue, "private/get_order_state", "")
			return
		}
		assert.Equal(t, req.OrderID, resp.OrderID, "WebsocketAPI.GetOrderState should return the order")
		assert.NotEmpty(t, resp.InstrumentName, "WebsocketAPI.GetOrderState should return the order's instrument")
		assert.NotEmpty(t, resp.OrderState, "WebsocketAPI.GetOrderState should return the order's state")
		assert.NotEmpty(t, resp.Direction, "WebsocketAPI.GetOrderState should return the order's direction")
		assert.Positive(t, resp.Amount, "WebsocketAPI.GetOrderState should return the order's amount")
		assert.False(t, resp.CreationTimestamp.Time().IsZero(), "WebsocketAPI.GetOrderState should return the order's creation time")
	})
	t.Run("refuses an order the gateway does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		if mockTests {
			venue.override("private/get_order_state", []byte(derivativesTradingOrderNotFound))
		}
		_, err := ex.WebsocketAPI().GetOrderState(t.Context(), &DerivativesOrderStateRequest{OrderID: derivativesTradingUnknownOrderID})
		assertDerivativesOrderNotFound(t, err, "WebsocketAPI.GetOrderState")
		if mockTests {
			assertDerivativesVenueRequest(t, venue, "private/get_order_state", `{"order_id":"1"}`)
		}
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().GetOrderState(t.Context(), mockDerivativesOrderStateRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetOrderState should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetOrderStateByLabel(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesOrderStateByLabelRequest()
	if !mockTests {
		req = &DerivativesOrderStateByLabelRequest{Currency: derivativesTradingLiveCurrency, Label: derivativesTradingUnknownLabel}
	}
	resp, err := ex.WebsocketAPI().GetOrderStateByLabel(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetOrderStateByLabel must not error")
	if mockTests {
		assert.Equal(t, []DerivativesOrderResponse{*testDerivativesOrderState("fooBar")}, resp, "WebsocketAPI.GetOrderStateByLabel should decode every field")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetOrderStateByLabel(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetOrderStateByLabel should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetSettlementHistoryByCurrency(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesSettlementHistoryByCurrencyRequest()
	if !mockTests {
		req = &DerivativesSettlementHistoryByCurrencyRequest{Currency: derivativesTradingLiveCurrency, Count: 1}
	}
	resp, err := ex.WebsocketAPI().GetSettlementHistoryByCurrency(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetSettlementHistoryByCurrency must not error")
	if mockTests {
		assert.Equal(t, testDerivativesSettlementHistoryResponse(), resp, "WebsocketAPI.GetSettlementHistoryByCurrency should decode every field")
	} else {
		assert.LessOrEqual(t, len(resp.Settlements), 1, "WebsocketAPI.GetSettlementHistoryByCurrency should return at most the count of events")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetSettlementHistoryByCurrency(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetSettlementHistoryByCurrency should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetSettlementHistoryByInstrument(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesSettlementHistoryByInstrumentRequest()
	if !mockTests {
		req = &DerivativesSettlementHistoryByInstrumentRequest{InstrumentName: derivativesTradingLiveInstrument, Count: 1}
	}
	resp, err := ex.WebsocketAPI().GetSettlementHistoryByInstrument(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetSettlementHistoryByInstrument must not error")
	if mockTests {
		assert.Equal(t, testDerivativesSettlementHistoryResponse(), resp, "WebsocketAPI.GetSettlementHistoryByInstrument should decode every field")
	} else {
		assert.LessOrEqual(t, len(resp.Settlements), 1, "WebsocketAPI.GetSettlementHistoryByInstrument should return at most the count of events")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetSettlementHistoryByInstrument(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetSettlementHistoryByInstrument should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetTriggerOrderHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesTriggerOrderHistoryRequest()
	if !mockTests {
		req = &DerivativesTriggerOrderHistoryRequest{Currency: derivativesTradingLiveCurrency, Count: 1}
	}
	resp, err := ex.WebsocketAPI().GetTriggerOrderHistory(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetTriggerOrderHistory must not error")
	if mockTests {
		assert.Equal(t, testDerivativesTriggerOrderHistoryResponse(), resp, "WebsocketAPI.GetTriggerOrderHistory should decode every field")
	} else {
		assert.LessOrEqual(t, len(resp.Entries), 1, "WebsocketAPI.GetTriggerOrderHistory should return at most the count of entries")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetTriggerOrderHistory(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetTriggerOrderHistory should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetUserTradesByCurrency(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesUserTradesByCurrencyRequest()
	if !mockTests {
		req = &DerivativesUserTradesByCurrencyRequest{Currency: derivativesTradingLiveCurrency, Count: 1}
	}
	resp, err := ex.WebsocketAPI().GetUserTradesByCurrency(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetUserTradesByCurrency must not error")
	if mockTests {
		assert.Equal(t, testDerivativesUserTradesResponse(), resp, "WebsocketAPI.GetUserTradesByCurrency should decode every field")
	} else {
		assert.LessOrEqual(t, len(resp.Trades), 1, "WebsocketAPI.GetUserTradesByCurrency should return at most the count of trades")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetUserTradesByCurrency(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetUserTradesByCurrency should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetUserTradesByCurrencyAndTime(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesUserTradesByCurrencyAndTimeRequest()
	if !mockTests {
		req = &DerivativesUserTradesByCurrencyAndTimeRequest{Currency: derivativesTradingLiveCurrency, StartTime: time.Now().Add(-24 * time.Hour), EndTime: time.Now(), Count: 1}
	}
	resp, err := ex.WebsocketAPI().GetUserTradesByCurrencyAndTime(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetUserTradesByCurrencyAndTime must not error")
	if mockTests {
		assert.Equal(t, testDerivativesUserTradesResponse(), resp, "WebsocketAPI.GetUserTradesByCurrencyAndTime should decode every field")
	} else {
		assert.LessOrEqual(t, len(resp.Trades), 1, "WebsocketAPI.GetUserTradesByCurrencyAndTime should return at most the count of trades")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetUserTradesByCurrencyAndTime(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetUserTradesByCurrencyAndTime should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetUserTradesByInstrument(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesUserTradesByInstrumentRequest()
	if !mockTests {
		req = &DerivativesUserTradesByInstrumentRequest{InstrumentName: derivativesTradingLiveInstrument, Count: 1}
	}
	resp, err := ex.WebsocketAPI().GetUserTradesByInstrument(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetUserTradesByInstrument must not error")
	if mockTests {
		assert.Equal(t, testDerivativesUserTradesResponse(), resp, "WebsocketAPI.GetUserTradesByInstrument should decode every field")
	} else {
		assert.LessOrEqual(t, len(resp.Trades), 1, "WebsocketAPI.GetUserTradesByInstrument should return at most the count of trades")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetUserTradesByInstrument(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetUserTradesByInstrument should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetUserTradesByInstrumentAndTime(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesUserTradesByInstrumentAndTimeRequest()
	if !mockTests {
		req = &DerivativesUserTradesByInstrumentAndTimeRequest{InstrumentName: derivativesTradingLiveInstrument, StartTime: time.Now().Add(-24 * time.Hour), EndTime: time.Now(), Count: 1}
	}
	resp, err := ex.WebsocketAPI().GetUserTradesByInstrumentAndTime(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.GetUserTradesByInstrumentAndTime must not error")
	if mockTests {
		assert.Equal(t, testDerivativesUserTradesResponse(), resp, "WebsocketAPI.GetUserTradesByInstrumentAndTime should decode every field")
	} else {
		assert.LessOrEqual(t, len(resp.Trades), 1, "WebsocketAPI.GetUserTradesByInstrumentAndTime should return at most the count of trades")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().GetUserTradesByInstrumentAndTime(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetUserTradesByInstrumentAndTime should refuse an unauthenticated connection")
}

func TestWebsocketAPIGetUserTradesByOrder(t *testing.T) {
	t.Parallel()
	t.Run("returns the order's trades", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		req := mockDerivativesUserTradesByOrderRequest()
		if !mockTests {
			// liveTestOrderID is the order ID of an order of the account's main account that traded within the last 24
			// hours, as the gateway's recent store keeps trades no longer; please supply your own for live testing
			liveTestOrderID := ""
			if liveTestOrderID == "" {
				t.Skip("liveTestOrderID names no order of the account's to look up")
			}
			req.OrderID = liveTestOrderID
		}
		ex, venue := newDerivativesWebsocketTestExchange(t)
		resp, err := ex.WebsocketAPI().GetUserTradesByOrder(t.Context(), req)
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByOrder must not error")
		if mockTests {
			assert.Equal(t, testDerivativesUserTradesByOrder(), resp, "WebsocketAPI.GetUserTradesByOrder should decode every field")
			assertDerivativesVenueRequest(t, venue, "private/get_user_trades_by_order", "")
			return
		}
		require.NotEmpty(t, resp, "WebsocketAPI.GetUserTradesByOrder must return the order's trades")
		for i := range resp {
			assert.Equal(t, req.OrderID, resp[i].OrderID, "WebsocketAPI.GetUserTradesByOrder should return the order's trades alone")
			assert.NotEmpty(t, resp[i].TradeID, "WebsocketAPI.GetUserTradesByOrder should return each trade's ID")
			assert.Positive(t, resp[i].Amount, "WebsocketAPI.GetUserTradesByOrder should return each trade's amount")
			assert.Positive(t, resp[i].Price, "WebsocketAPI.GetUserTradesByOrder should return each trade's price")
		}
	})
	t.Run("returns no trades for an order without any", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("a live order without trades would have to be placed first")
		}
		ex, venue := newDerivativesWebsocketTestExchange(t)
		venue.override("private/get_user_trades_by_order", []byte(`{"jsonrpc":"2.0","result":[]}`))
		resp, err := ex.WebsocketAPI().GetUserTradesByOrder(t.Context(), mockDerivativesUserTradesByOrderRequest())
		require.NoError(t, err, "WebsocketAPI.GetUserTradesByOrder must not error")
		assert.Empty(t, resp, "WebsocketAPI.GetUserTradesByOrder should return no trades for an order without any")
		assertDerivativesVenueRequest(t, venue, "private/get_user_trades_by_order", `{"order_id":"ETH-584830574","sorting":"asc"}`)
	})
	t.Run("refuses an order the gateway does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		if mockTests {
			venue.override("private/get_user_trades_by_order", []byte(derivativesTradingOrderNotFound))
		}
		_, err := ex.WebsocketAPI().GetUserTradesByOrder(t.Context(), &DerivativesUserTradesByOrderRequest{OrderID: derivativesTradingUnknownOrderID, Sorting: DerivativesSortingAscending})
		assertDerivativesOrderNotFound(t, err, "WebsocketAPI.GetUserTradesByOrder")
		if mockTests {
			assertDerivativesVenueRequest(t, venue, "private/get_user_trades_by_order", `{"order_id":"1","sorting":"asc"}`)
		}
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err := unauthenticated.WebsocketAPI().GetUserTradesByOrder(t.Context(), mockDerivativesUserTradesByOrderRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.GetUserTradesByOrder should refuse an unauthenticated connection")
}

func TestWebsocketAPISell(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	req := mockDerivativesSellRequest()
	if !mockTests {
		req = newDerivativesTradingLiveOrderRequest(t, DerivativesDirectionSell)
	}
	resp, err := ex.WebsocketAPI().Sell(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.Sell must not error")
	if mockTests {
		assert.Equal(t, testDerivativesPlacedOrderResponse(), resp, "WebsocketAPI.Sell should decode every field")
	} else {
		assert.Equal(t, DerivativesOrderStateOpen, resp.Order.OrderState, "WebsocketAPI.Sell should place a resting order")
	}

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().Sell(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.Sell should refuse an unauthenticated connection")
}

func TestWebsocketAPISetLeverage(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ex, _ := newDerivativesWebsocketTestExchange(t)
	if !mockTests {
		assert.Equal(t, 2.0, setDerivativesTradingLiveLeverage(t, ex.WebsocketAPI().SetLeverage), "WebsocketAPI.SetLeverage should return the leverage set")
		return
	}
	leverage, err := ex.WebsocketAPI().SetLeverage(t.Context(), mockDerivativesSetLeverageRequest())
	require.NoError(t, err, "WebsocketAPI.SetLeverage must not error")
	assert.Equal(t, 50.0, leverage, "WebsocketAPI.SetLeverage should return the leverage stored")
	leverage, err = ex.WebsocketAPI().SetLeverage(t.Context(), mockDerivativesRemoveLeverageRequest())
	require.NoError(t, err, "WebsocketAPI.SetLeverage must not error removing the custom leverage")
	assert.Zero(t, leverage, "WebsocketAPI.SetLeverage should return zero once the custom leverage is removed")

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().SetLeverage(t.Context(), mockDerivativesSetLeverageRequest())
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.SetLeverage should refuse an unauthenticated connection")

	t.Run("returns no response for a null result to setting a leverage", func(t *testing.T) {
		t.Parallel()
		answered, venue := newDerivativesWebsocketTestExchange(t)
		venue.override("private/set_leverage", []byte(`{"result":null}`))
		_, err := answered.WebsocketAPI().SetLeverage(t.Context(), mockDerivativesSetLeverageRequest())
		assert.ErrorIs(t, err, common.ErrNoResponse, "WebsocketAPI.SetLeverage should error for a null result to setting a leverage")
	})
}
