package mexc

import (
	"cmp"
	"context"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// The replies below are the venue's documented examples, as no credentials were available to record live ones. Some
// values are changed from the examples' zeros, so that more fields' decoding is checked

func TestValidateFuturesOrder(t *testing.T) {
	t.Parallel()
	valid := func() *FuturesOrderRequest {
		return &FuturesOrderRequest{Symbol: "BTC_USDT", Price: 50000, Volume: 1, Leverage: 20, Side: FuturesSideOpenLong, Type: FuturesOrderTypeLimit, OpenType: FuturesOpenTypeIsolated}
	}
	require.NoError(t, validateFuturesOrder(valid()), "a priced isolated open with leverage must be valid")
	require.ErrorIs(t, validateFuturesOrder(nil), common.ErrNilPointer, "validateFuturesOrder must refuse a nil order")
	for name, tc := range map[string]struct {
		change func(*FuturesOrderRequest)
		err    error
	}{
		"no symbol":            {func(o *FuturesOrderRequest) { o.Symbol = "" }, currency.ErrSymbolStringEmpty},
		"no side":              {func(o *FuturesOrderRequest) { o.Side = 0 }, errInvalidOrderSide},
		"unknown side":         {func(o *FuturesOrderRequest) { o.Side = 5 }, errInvalidOrderSide},
		"unknown side type":    {func(o *FuturesOrderRequest) { o.SideType = "BUY" }, errInvalidSideType},
		"suffixed side type":   {func(o *FuturesOrderRequest) { o.SideType = "buyer" }, errInvalidSideType},
		"side type of a close": {func(o *FuturesOrderRequest) { o.Side, o.SideType = FuturesSideCloseLong, "sold" }, errInvalidSideType},
		"no type":              {func(o *FuturesOrderRequest) { o.Type = 0 }, order.ErrUnsupportedOrderType},
		"unknown type":         {func(o *FuturesOrderRequest) { o.Type = 7 }, order.ErrUnsupportedOrderType},
		"no open type":         {func(o *FuturesOrderRequest) { o.OpenType = 0 }, errInvalidOpenType},
		"unknown open type":    {func(o *FuturesOrderRequest) { o.OpenType = 3 }, errInvalidOpenType},
		"no volume":            {func(o *FuturesOrderRequest) { o.Volume = 0 }, limits.ErrAmountBelowMin},
		"negative volume":      {func(o *FuturesOrderRequest) { o.Volume = -1 }, limits.ErrAmountBelowMin},
		"unpriced limit":       {func(o *FuturesOrderRequest) { o.Price = 0 }, limits.ErrPriceBelowMin},
		"unpriced FOK limit":   {func(o *FuturesOrderRequest) { o.Type, o.Price = FuturesOrderTypeFillOrKill, 0 }, limits.ErrPriceBelowMin},
		"negative limit price": {func(o *FuturesOrderRequest) { o.Price = -1 }, limits.ErrPriceBelowMin},
		"short no leverage":    {func(o *FuturesOrderRequest) { o.Side, o.Leverage = FuturesSideOpenShort, 0 }, errInvalidLeverage},
		"isolated no leverage": {func(o *FuturesOrderRequest) { o.Leverage = 0 }, errInvalidLeverage},
		"long external ID":     {func(o *FuturesOrderRequest) { o.ExternalOrderID = strings.Repeat("x", 33) }, errExternalOrderIDTooLong},
		"unknown BBO":          {func(o *FuturesOrderRequest) { o.BestBidOfferTypeNumber = 5 }, order.ErrUnsupportedOrderType},
		"BBO with external ID": {func(o *FuturesOrderRequest) { o.BestBidOfferTypeNumber, o.ExternalOrderID = 1, "gct-1" }, order.ErrClientOrderIDNotSupported},
		"unknown loss trend":   {func(o *FuturesOrderRequest) { o.LossTrend = 4 }, errInvalidPriceType},
		"unknown profit trend": {func(o *FuturesOrderRequest) { o.ProfitTrend = 4 }, errInvalidPriceType},
		"unknown mode":         {func(o *FuturesOrderRequest) { o.PositionMode = 3 }, errInvalidPositionMode},
		"unknown STP mode":     {func(o *FuturesOrderRequest) { o.SelfTradePreventionMode = 4 }, errInvalidSelfTradePrevention},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := valid()
			tc.change(o)
			assert.ErrorIsf(t, validateFuturesOrder(o), tc.err, "an order with %s should be refused", name)
		})
	}
	for name, change := range map[string]func(*FuturesOrderRequest){
		"limit priced below one":  func(o *FuturesOrderRequest) { o.Symbol, o.Price = "MNT_USDT", 0.19 },
		"unpriced market":         func(o *FuturesOrderRequest) { o.Type, o.Price = FuturesOrderTypeMarket, 0 },
		"BBO limit":               func(o *FuturesOrderRequest) { o.BestBidOfferTypeNumber, o.Price = 1, 0 },
		"last BBO type":           func(o *FuturesOrderRequest) { o.BestBidOfferTypeNumber, o.Price = 4, 0 },
		"market to limit":         func(o *FuturesOrderRequest) { o.Type, o.Price = FuturesOrderTypeMarketToLimit, 0 },
		"cross open":              func(o *FuturesOrderRequest) { o.OpenType, o.Leverage = FuturesOpenTypeCross, 0 },
		"isolated close":          func(o *FuturesOrderRequest) { o.Side, o.Leverage = FuturesSideCloseLong, 0 },
		"longest external ID":     func(o *FuturesOrderRequest) { o.ExternalOrderID = strings.Repeat("x", 32) },
		"take-profit at fair":     func(o *FuturesOrderRequest) { o.ProfitTrend = FuturesPriceTypeFair },
		"one-way mode":            func(o *FuturesOrderRequest) { o.PositionMode = FuturesPositionModeOneWay },
		"cancel taker on a cross": func(o *FuturesOrderRequest) { o.SelfTradePreventionMode = 3 },
		"buy side type":           func(o *FuturesOrderRequest) { o.SideType = FuturesSideTypeBuy },
		"sell side type":          func(o *FuturesOrderRequest) { o.SideType = FuturesSideTypeSell },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := valid()
			change(o)
			assert.NoErrorf(t, validateFuturesOrder(o), "an order with %s should be valid", name)
		})
	}
}

// testUint8Validator checks accepts over every uint8 value, one to a subtest, expecting it to accept only those listed
func testUint8Validator(t *testing.T, accepts func(uint8) bool, accepted ...uint8) {
	t.Helper()
	for v := range math.MaxUint8 + 1 {
		value := uint8(v)
		t.Run(strconv.Itoa(v), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, slices.Contains(accepted, value), accepts(value), "%d should be accepted only if it is one of %v", value, accepted)
		})
	}
}

func TestValidFuturesSide(t *testing.T) {
	t.Parallel()
	testUint8Validator(t, validFuturesSide, FuturesSideOpenLong, FuturesSideCloseShort, FuturesSideOpenShort, FuturesSideCloseLong)
}

func TestValidFuturesOpenType(t *testing.T) {
	t.Parallel()
	testUint8Validator(t, validFuturesOpenType, FuturesOpenTypeIsolated, FuturesOpenTypeCross)
}

func TestValidFuturesPriceType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		optional bool
		accepted []uint8
	}{
		{name: "required", accepted: []uint8{FuturesPriceTypeLatest, FuturesPriceTypeFair, FuturesPriceTypeIndex}},
		{name: "optional", optional: true, accepted: []uint8{0, FuturesPriceTypeLatest, FuturesPriceTypeFair, FuturesPriceTypeIndex}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testUint8Validator(t, func(priceType uint8) bool { return validFuturesPriceType(priceType, tc.optional) }, tc.accepted...)
		})
	}
}

func TestIsFuturesLimitOrderType(t *testing.T) {
	t.Parallel()
	testUint8Validator(t, isFuturesLimitOrderType, FuturesOrderTypeLimit, FuturesOrderTypePostOnly, FuturesOrderTypeImmediateOrCancel, FuturesOrderTypeFillOrKill)
}

func TestParseFuturesOrderID(t *testing.T) {
	t.Parallel()
	_, err := parseFuturesOrderID("")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "parseFuturesOrderID must refuse an empty ID")
	for _, id := range []string{"0", "-1", "1.5", "abc", "18446744073709551616"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			_, err := parseFuturesOrderID(id)
			assert.ErrorIsf(t, err, errInvalidFuturesID, "%q should be refused", id)
		})
	}
	id, err := parseFuturesOrderID("18446744073709551615")
	require.NoError(t, err, "parseFuturesOrderID must not error for the largest ID")
	assert.Equal(t, uint64(18446744073709551615), id, "the largest ID should be read exactly")
}

func TestJoinFuturesStates(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "3,4,5", joinFuturesStates([]uint8{FuturesOrderStateFilled, FuturesOrderStateCancelled, FuturesOrderStateInvalid}), "the states should be comma separated")
	assert.Empty(t, joinFuturesStates(nil), "no states should join to nothing")
}

func TestPlaceFuturesOrder(t *testing.T) {
	t.Parallel()
	testRequestNames(t, &FuturesOrderRequest{
		Symbol: "BTC_USDT", Price: 1, Volume: 2, Leverage: 3, Side: 4, SideType: "5", Type: 6, OpenType: 7, ExternalOrderID: "8", PositionID: 9, StopLossPrice: 10,
		TakeProfitPrice: 11, LossTrend: 12, ProfitTrend: 13, PriceProtect: 14, PositionMode: 15, ReduceOnly: true, MarketCeiling: true, FlashClose: true,
		BestBidOfferTypeNumber: 16, SelfTradePreventionMode: 17,
	}, `{"symbol":"BTC_USDT","price":1,"vol":2,"leverage":3,"side":4,"sideType":"5","type":6,"openType":7,"externalOid":"8","positionId":9,"stopLossPrice":10,`+
		`"takeProfitPrice":11,"lossTrend":12,"profitTrend":13,"priceProtect":14,"positionMode":15,"reduceOnly":true,"marketCeiling":true,"flashClose":true,`+
		`"bboTypeNum":16,"stpMode":17}`)
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		openType, leverage := liveLongLeverage(t, ex)
		ctx := context.WithoutCancel(t.Context())
		// A post-only buy far below the market cannot take an offer, so it rests or is refused
		sent := time.Now()
		result, err := ex.PlaceFuturesOrder(t.Context(), &FuturesOrderRequest{
			Symbol:   futuresTradablePair.String(),
			Price:    liveRestingBuyPrice,
			Volume:   1,
			Leverage: leverage,
			Side:     FuturesSideOpenLong,
			SideType: FuturesSideTypeBuy,
			Type:     FuturesOrderTypePostOnly,
			OpenType: openType,
		})
		require.NoError(t, answeredOnMerits(err), "PlaceFuturesOrder must be answered on its merits")
		if err != nil {
			return
		}
		require.NotNil(t, result, "PlaceFuturesOrder must return the placed order")
		id, err := parseFuturesOrderID(result.OrderID.String())
		require.NoError(t, err, "the placed order must have a valid ID")
		t.Cleanup(func() {
			_, err := ex.CancelFuturesOrders(ctx, []uint64{id})
			assert.NoError(t, answeredOnMerits(err), "CancelFuturesOrders should be answered on its merits")
			assertLiveOrdersGone(ctx, t, ex, id)
		})
		assert.WithinRange(t, result.Timestamp.Time(), sent.Add(-10*time.Second), time.Now().Add(10*time.Second), "the order should be timed within 10 seconds of its placement")
	})

	_, err := e.PlaceFuturesOrder(t.Context(), &FuturesOrderRequest{})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "PlaceFuturesOrder must refuse an order without a symbol")
	// A side type is optional, as neither order endpoint lists it now, so an order without one is sent without one
	for _, side := range []uint8{FuturesSideOpenLong, FuturesSideCloseShort, FuturesSideOpenShort, FuturesSideCloseLong} {
		t.Run("side "+strconv.FormatUint(uint64(side), 10)+" without a side type", func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(futuresHandler(t, futuresRoute{
				method: http.MethodPost,
				path:   "private/order/create",
				body:   `{"symbol":"BTC_USDT","vol":1,"side":` + strconv.FormatUint(uint64(side), 10) + `,"type":5,"openType":2,"stpMode":0}`,
				data:   `{"orderId":"739113577038255617","ts":1761888808840}`,
			}))
			ex := testExchangeFor(t, handler, liveUnavailable)
			result, err := ex.PlaceFuturesOrder(t.Context(), &FuturesOrderRequest{Symbol: "BTC_USDT", Volume: 1, Side: side, Type: FuturesOrderTypeMarket, OpenType: FuturesOpenTypeCross})
			require.NoErrorf(t, err, "an order of side %d without a side type must be placed", side)
			exp := &FuturesOrderPlacementResponse{OrderID: "739113577038255617", Timestamp: types.Time(time.UnixMilli(1761888808840))}
			assert.Equalf(t, exp, result, "an order of side %d without a side type should be placed", side)
			assert.EqualValuesf(t, 1, requests.Load(), "an order of side %d without a side type should be sent once", side)
		})
	}

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/order/create",
		body:   `{"symbol":"BTC_USDT","vol":1,"leverage":20,"side":3,"sideType":"sell","type":5,"openType":1,"stopLossPrice":120000,"lossTrend":2,"stpMode":1}`,
		data:   `{"orderId":"739113577038255616","ts":1761888808839}`,
	}), liveUnavailable)
	result, err := ex.PlaceFuturesOrder(t.Context(), &FuturesOrderRequest{
		Symbol:                  "BTC_USDT",
		Volume:                  1,
		Leverage:                20,
		Side:                    FuturesSideOpenShort,
		SideType:                FuturesSideTypeSell,
		Type:                    FuturesOrderTypeMarket,
		OpenType:                FuturesOpenTypeIsolated,
		StopLossPrice:           120000,
		LossTrend:               FuturesPriceTypeFair,
		SelfTradePreventionMode: 1,
	})
	require.NoError(t, err, "PlaceFuturesOrder must not error")
	assert.Equal(t, &FuturesOrderPlacementResponse{OrderID: "739113577038255616", Timestamp: types.Time(time.UnixMilli(1761888808839))}, result,
		"PlaceFuturesOrder should decode the order ID and the venue's time")
}

func TestPlaceFuturesBatchOrders(t *testing.T) {
	t.Parallel()
	// The switches are set one at a time, as their values can't tell them apart
	testRequestNames(t, []FuturesOrderRequest{{ReduceOnly: true}, {MarketCeiling: true}, {FlashClose: true}},
		`[{"symbol":"","vol":0,"side":0,"type":0,"openType":0,"reduceOnly":true,"stpMode":0},{"symbol":"","vol":0,"side":0,"type":0,"openType":0,"marketCeiling":true,"stpMode":0},`+
			`{"symbol":"","vol":0,"side":0,"type":0,"openType":0,"flashClose":true,"stpMode":0}]`)
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipUnlessMarketMaker(t)
		openType, leverage := liveLongLeverage(t, ex)
		ctx := context.WithoutCancel(t.Context())
		// Post-only buys far below the market cannot take an offer, so they rest or are refused
		result, err := ex.PlaceFuturesBatchOrders(t.Context(), []FuturesOrderRequest{
			{Symbol: futuresTradablePair.String(), Price: liveRestingBuyPrice, Volume: 1, Leverage: leverage, Side: FuturesSideOpenLong, Type: FuturesOrderTypePostOnly, OpenType: openType},
			{Symbol: futuresTradablePair.String(), Price: liveRestingBuyPrice, Volume: 2, Leverage: leverage, Side: FuturesSideOpenLong, Type: FuturesOrderTypePostOnly, OpenType: openType},
		})
		require.NoError(t, answeredOnMerits(err), "PlaceFuturesBatchOrders must be answered on its merits")
		if err != nil {
			return
		}
		placed := make([]uint64, 0, len(result))
		for _, o := range result {
			if !assert.NotNil(t, o, "each order's outcome should be decoded") {
				continue
			}
			assert.Truef(t, outcomeOnMerits(o.ErrorCode), "each order should be placed or refused on its merits, not refused with %d: %s", o.ErrorCode, o.ErrorMessage)
			if id, err := parseFuturesOrderID(o.OrderID.String()); err == nil {
				placed = append(placed, id)
			}
		}
		if len(placed) > 0 {
			t.Cleanup(func() {
				_, err := ex.CancelFuturesOrders(ctx, placed)
				assert.NoError(t, answeredOnMerits(err), "CancelFuturesOrders should be answered on its merits")
				assertLiveOrdersGone(ctx, t, ex, placed...)
			})
		}
		assert.Len(t, result, 2, "each order sent should have an outcome")
	})

	_, err := e.PlaceFuturesBatchOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrEmptyParams, "PlaceFuturesBatchOrders must refuse an empty batch")
	market := FuturesOrderRequest{Symbol: "BTC_USDT", Volume: 1, Side: FuturesSideOpenShort, Type: FuturesOrderTypeMarket, OpenType: FuturesOpenTypeCross}
	for name, tc := range map[string]struct {
		orders []FuturesOrderRequest
		err    error
	}{
		"more than 50 orders":              {make([]FuturesOrderRequest, futuresBatchLimit+1), errTooManyOrders},
		"an order without a side":          {[]FuturesOrderRequest{{Symbol: "BTC_USDT"}}, errInvalidOrderSide},
		"a second order without a side":    {[]FuturesOrderRequest{market, {Symbol: "BTC_USDT"}, market}, errInvalidOrderSide},
		"a 50th order without a side":      {append(slices.Repeat([]FuturesOrderRequest{market}, futuresBatchLimit-1), FuturesOrderRequest{Symbol: "BTC_USDT"}), errInvalidOrderSide},
		"an order of an unknown side type": {[]FuturesOrderRequest{{Symbol: "BTC_USDT", Volume: 1, Side: FuturesSideOpenShort, SideType: "short", Type: FuturesOrderTypeMarket, OpenType: FuturesOpenTypeCross}}, errInvalidSideType},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).PlaceFuturesBatchOrders(t.Context(), tc.orders)
			assert.ErrorIsf(t, err, tc.err, "a batch of %s should be refused", name)
		})
	}

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/order/submit_batch",
		body: `[{"symbol":"BTC_USDT","price":50000,"vol":1,"side":1,"type":1,"openType":2,"externalOid":"gct-1","stpMode":0},` +
			`{"symbol":"BTC_USDT","price":150000,"vol":1,"side":3,"type":2,"openType":2,"stpMode":0}]`,
		data: `[{"orderId":768116802038827520,"externalOid":"gct-1","errorCode":0},{"orderId":0,"errorCode":2009,"errorMsg":"insufficient balance"}]`,
	}), liveUnavailable)
	result, err := ex.PlaceFuturesBatchOrders(t.Context(), []FuturesOrderRequest{
		{Symbol: "BTC_USDT", Price: 50000, Volume: 1, Side: FuturesSideOpenLong, Type: FuturesOrderTypeLimit, OpenType: FuturesOpenTypeCross, ExternalOrderID: "gct-1"},
		{Symbol: "BTC_USDT", Price: 150000, Volume: 1, Side: FuturesSideOpenShort, Type: FuturesOrderTypePostOnly, OpenType: FuturesOpenTypeCross},
	})
	require.NoError(t, err, "PlaceFuturesBatchOrders must not error when an order is refused")
	// A numeric order ID above 2^53 keeps every digit, and a refused order carries its error
	exp := []*FuturesBatchOrderResponse{
		{OrderID: "768116802038827520", ExternalOrderID: "gct-1"},
		{ErrorCode: 2009, ErrorMessage: "insufficient balance"},
	}
	assert.Equal(t, exp, result, "every order's outcome should be decoded")

	t.Run("50 orders sent, 51 refused", func(t *testing.T) {
		t.Parallel()
		orders := make([]FuturesOrderRequest, 51)
		sent := make([]string, 50)
		for i := range orders {
			orders[i] = FuturesOrderRequest{Symbol: "BTC_USDT", Price: 50000, Volume: float64(i + 1), Side: FuturesSideOpenLong, Type: FuturesOrderTypeLimit, OpenType: FuturesOpenTypeCross}
		}
		for i := range sent {
			sent[i] = `{"symbol":"BTC_USDT","price":50000,"vol":` + strconv.Itoa(i+1) + `,"side":1,"type":1,"openType":2,"stpMode":0}`
		}
		handler, requests := countRequests(futuresHandler(t, futuresRoute{
			method: http.MethodPost,
			path:   "private/order/submit_batch",
			body:   "[" + strings.Join(sent, ",") + "]",
			data:   "[]",
		}))
		ex := testExchangeFor(t, handler, liveUnavailable)
		result, err := ex.PlaceFuturesBatchOrders(t.Context(), orders[:50])
		require.NoError(t, err, "PlaceFuturesBatchOrders must send the 50 orders MEXC takes in one request")
		assert.Equal(t, []*FuturesBatchOrderResponse{}, result, "PlaceFuturesBatchOrders should decode a reply of no outcomes")
		_, err = ex.PlaceFuturesBatchOrders(t.Context(), orders)
		require.ErrorIs(t, err, errTooManyOrders, "PlaceFuturesBatchOrders must refuse a 51st order before sending")
		assert.EqualValues(t, 1, requests.Load(), "the 50 should go in one request, and the 51 in none")
	})
}

func TestChaseFuturesOrder(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			_, err := ex.ChaseFuturesOrder(t.Context(), 739204819784386560)
			return err
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfOrderOpen(t, ex, 739204819784386560)
		// The account holds the example's order finished or not at all, checked above, so there is nothing to reprice
		_, err := ex.ChaseFuturesOrder(t.Context(), 739204819784386560)
		require.ErrorIs(t, err, errFuturesRequestFailed, "ChaseFuturesOrder must return the venue's refusal")
		assert.NoError(t, answeredOnMerits(err), "ChaseFuturesOrder should be refused on its merits")
	})

	_, err := e.ChaseFuturesOrder(t.Context(), 0)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "ChaseFuturesOrder must refuse a request without an order ID")
	testFuturesRequest(t, "an order ID of 1", &futuresRoute{method: http.MethodPost, path: "private/order/chase_limit_order", body: `{"orderId":1}`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.ChaseFuturesOrder(ctx, 1)
		return err
	})

	for _, tc := range []struct {
		name, data string
		exp        FuturesID
	}{
		{name: "the documented example's reply, carrying no data"},
		{name: "a reply carrying the order ID, as the response table documents", data: `739204819784386560`, exp: "739204819784386560"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(futuresHandler(t, futuresRoute{
				method: http.MethodPost,
				path:   "private/order/chase_limit_order",
				body:   `{"orderId":739204819784386560}`,
				data:   tc.data,
			}))
			ex := testExchangeFor(t, handler, liveUnavailable)
			result, err := ex.ChaseFuturesOrder(t.Context(), 739204819784386560)
			require.NoError(t, err, "ChaseFuturesOrder must not error")
			assert.Equal(t, tc.exp, result, "ChaseFuturesOrder should return the order ID a reply carries, and none from a reply without one")
			assert.EqualValues(t, 1, requests.Load(), "ChaseFuturesOrder should send one request")
		})
	}
}

func TestModifyFuturesOrder(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfOrderOpen(t, ex, 739204819784386560)
		// The account holds the example's order finished or not at all, checked above, so there is nothing to change
		_, err := ex.ModifyFuturesOrder(t.Context(), &FuturesModifyOrderRequest{OrderID: 739204819784386560, Price: 51000, Volume: 2})
		require.ErrorIs(t, err, errFuturesRequestFailed, "ModifyFuturesOrder must return the venue's refusal")
		assert.NoError(t, answeredOnMerits(err), "ModifyFuturesOrder should be refused on its merits")
	})

	_, err := e.ModifyFuturesOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ModifyFuturesOrder must refuse a nil request")
	_, err = e.ModifyFuturesOrder(t.Context(), &FuturesModifyOrderRequest{Price: 1, Volume: 1})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "ModifyFuturesOrder must refuse a request without an order ID")
	_, err = e.ModifyFuturesOrder(t.Context(), &FuturesModifyOrderRequest{OrderID: 1, Volume: 1})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin, "ModifyFuturesOrder must refuse a request without a price")
	_, err = e.ModifyFuturesOrder(t.Context(), &FuturesModifyOrderRequest{OrderID: 1, Price: 1})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "ModifyFuturesOrder must refuse a request without a volume")
	for name, tc := range map[string]struct {
		req *FuturesModifyOrderRequest
		err error
	}{
		"negative price":  {&FuturesModifyOrderRequest{OrderID: 1, Price: -1, Volume: 1}, limits.ErrPriceBelowMin},
		"negative volume": {&FuturesModifyOrderRequest{OrderID: 1, Price: 1, Volume: -1}, limits.ErrAmountBelowMin},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).ModifyFuturesOrder(t.Context(), tc.req)
			assert.ErrorIs(t, err, tc.err, "ModifyFuturesOrder should refuse the request")
		})
	}

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/order/change_limit_order",
		body:   `{"orderId":739204819784386560,"price":51000,"vol":2}`,
		data:   `"739204819784386560"`,
	}), liveUnavailable)
	result, err := ex.ModifyFuturesOrder(t.Context(), &FuturesModifyOrderRequest{OrderID: 739204819784386560, Price: 51000, Volume: 2})
	require.NoError(t, err, "ModifyFuturesOrder must not error")
	assert.Equal(t, FuturesID("739204819784386560"), result, "the order's ID should be returned")

	testFuturesRequest(t, "one contract", &futuresRoute{
		method: http.MethodPost, path: "private/order/change_limit_order", body: `{"orderId":739204819784386560,"price":51000,"vol":1}`, data: `"739204819784386560"`,
	}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.ModifyFuturesOrder(ctx, &FuturesModifyOrderRequest{OrderID: 739204819784386560, Price: 51000, Volume: 1})
		return err
	})
}

func TestCancelFuturesOrders(t *testing.T) {
	t.Parallel()
	// Both orders are assumed unused. MEXC documents outcome 2040 for an order it does not hold, not verified live
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		result, err := ex.CancelFuturesOrders(t.Context(), []uint64{101716841474621953, 108886241042563584})
		require.NoError(t, err, "CancelFuturesOrders must not error when orders are refused")
		require.Len(t, result, 2, "each order must have one outcome")
		outcomes := make(map[FuturesID]uint64, len(result))
		for _, o := range result {
			require.NotNil(t, o, "each outcome must be decoded")
			outcomes[o.OrderID] = o.ErrorCode
		}
		assert.Equal(t, map[FuturesID]uint64{"101716841474621953": 2040, "108886241042563584": 2040}, outcomes, "each order should be refused as one MEXC does not hold")
	})

	_, err := e.CancelFuturesOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelFuturesOrders must refuse a request without order IDs")
	_, err = e.CancelFuturesOrders(t.Context(), make([]uint64, futuresBatchLimit+1))
	require.ErrorIs(t, err, errTooManyOrders, "CancelFuturesOrders must refuse more than 50 orders")
	for name, ids := range map[string][]uint64{"first": {0, 1}, "last": {1, 0}} {
		t.Run("an order ID of 0 "+name, func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).CancelFuturesOrders(t.Context(), ids)
			assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelFuturesOrders should refuse an order ID of 0")
		})
	}

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/order/cancel",
		body:   `[101716841474621953,108886241042563584]`,
		data: `[{"orderId":101716841474621953,"errorCode":2040,"errorMsg":"order not exist"},` +
			`{"orderId":108886241042563584,"errorCode":0,"errorMsg":"success"}]`,
	}), liveUnavailable)
	result, err := ex.CancelFuturesOrders(t.Context(), []uint64{101716841474621953, 108886241042563584})
	require.NoError(t, err, "CancelFuturesOrders must not error when an order is refused")
	exp := []*FuturesCancelOrderResponse{
		{OrderID: "101716841474621953", ErrorCode: 2040, ErrorMessage: "order not exist"},
		{OrderID: "108886241042563584", ErrorMessage: "success"},
	}
	assert.Equal(t, exp, result, "every order's outcome should be decoded")
}

func TestValidateExternalOrders(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, validateExternalOrders(nil), errExternalOrderIDRequired, "validateExternalOrders must refuse an empty list")
	require.ErrorIs(t, validateExternalOrders(make([]FuturesExternalOrderRequest, futuresBatchLimit+1)), errTooManyOrders, "validateExternalOrders must refuse more than 50 orders")
	require.ErrorIs(t, validateExternalOrders([]FuturesExternalOrderRequest{{ExternalOrderID: "gct-1"}}), currency.ErrSymbolStringEmpty, "validateExternalOrders must refuse an order without a symbol")
	require.ErrorIs(t, validateExternalOrders([]FuturesExternalOrderRequest{{Symbol: "BTC_USDT"}}), errExternalOrderIDRequired, "validateExternalOrders must refuse an order without an external ID")
	named := FuturesExternalOrderRequest{Symbol: "BTC_USDT", ExternalOrderID: "gct-1"}
	require.NoError(t, validateExternalOrders([]FuturesExternalOrderRequest{named}), "a named order must be valid")
	for name, tc := range map[string]struct {
		orders []FuturesExternalOrderRequest
		err    error
	}{
		"a second order without a symbol":       {[]FuturesExternalOrderRequest{named, {ExternalOrderID: "gct-2"}, named}, currency.ErrSymbolStringEmpty},
		"a second order without an external ID": {[]FuturesExternalOrderRequest{named, {Symbol: "BTC_USDT"}, named}, errExternalOrderIDRequired},
		"a 50th order without an external ID":   {append(slices.Repeat([]FuturesExternalOrderRequest{named}, futuresBatchLimit-1), FuturesExternalOrderRequest{Symbol: "BTC_USDT"}), errExternalOrderIDRequired},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, validateExternalOrders(tc.orders), tc.err, "validateExternalOrders should refuse the orders")
		})
	}
}

func TestCancelFuturesOrdersByExternalID(t *testing.T) {
	t.Parallel()
	// External order ID ext_11 is assumed unused. MEXC documents outcome 2040 for an order it does not hold, not verified
	// live
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		result, err := ex.CancelFuturesOrdersByExternalID(t.Context(), []FuturesExternalOrderRequest{{Symbol: futuresTradablePair.String(), ExternalOrderID: "ext_11"}})
		require.NoError(t, err, "CancelFuturesOrdersByExternalID must not error when the order is refused")
		require.Len(t, result, 1, "the order must have one outcome")
		require.NotNil(t, result[0], "the outcome must be decoded")
		assert.EqualValues(t, 2040, result[0].ErrorCode, "the order should be refused as one MEXC does not hold")
		// The venue documents outcomes naming orders by their order IDs alone
		if result[0].ExternalOrderID != "" {
			assert.Equal(t, "ext_11", result[0].ExternalOrderID, "the outcome should name the order sent")
		}
	})

	_, err := e.CancelFuturesOrdersByExternalID(t.Context(), nil)
	require.ErrorIs(t, err, errExternalOrderIDRequired, "CancelFuturesOrdersByExternalID must refuse an empty list")

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/order/batch_cancel_with_external",
		body:   `[{"symbol":"BTC_USDT","externalOid":"ext_11"}]`,
		data:   `[{"orderId":108886241042563584,"externalOid":"ext_11","errorCode":0,"errorMsg":"success"}]`,
	}), liveUnavailable)
	result, err := ex.CancelFuturesOrdersByExternalID(t.Context(), []FuturesExternalOrderRequest{{Symbol: "BTC_USDT", ExternalOrderID: "ext_11"}})
	require.NoError(t, err, "CancelFuturesOrdersByExternalID must not error")
	assert.Equal(t, []*FuturesCancelOrderResponse{{OrderID: "108886241042563584", ExternalOrderID: "ext_11", ErrorMessage: "success"}}, result,
		"the order's outcome should be decoded")

	t.Run("50 external IDs cancelled, 51 refused", func(t *testing.T) {
		t.Parallel()
		orders := make([]FuturesExternalOrderRequest, 51)
		sent := make([]string, 50)
		for i := range orders {
			orders[i] = FuturesExternalOrderRequest{Symbol: "BTC_USDT", ExternalOrderID: "ext_" + strconv.Itoa(i+1)}
		}
		for i := range sent {
			sent[i] = `{"symbol":"BTC_USDT","externalOid":"ext_` + strconv.Itoa(i+1) + `"}`
		}
		handler, requests := countRequests(futuresHandler(t, futuresRoute{
			method: http.MethodPost,
			path:   "private/order/batch_cancel_with_external",
			body:   "[" + strings.Join(sent, ",") + "]",
			data:   "[]",
		}))
		ex := testExchangeFor(t, handler, liveUnavailable)
		result, err := ex.CancelFuturesOrdersByExternalID(t.Context(), orders[:50])
		require.NoError(t, err, "CancelFuturesOrdersByExternalID must send 50 orders in one request")
		assert.Equal(t, []*FuturesCancelOrderResponse{}, result, "CancelFuturesOrdersByExternalID should decode a reply of no outcomes")
		_, err = ex.CancelFuturesOrdersByExternalID(t.Context(), orders)
		require.ErrorIs(t, err, errTooManyOrders, "CancelFuturesOrdersByExternalID must refuse a 51st order before sending")
		assert.EqualValues(t, 1, requests.Load(), "the 50 should go in one request, and the 51 in none")
	})
}

func TestCancelFuturesOrderByExternalID(t *testing.T) {
	t.Parallel()
	// External order ID gct-1 is assumed unused. MEXC documents outcome 2040 for an order it does not hold, not verified
	// live
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		result, err := ex.CancelFuturesOrderByExternalID(t.Context(), futuresTradablePair, "gct-1")
		require.NoError(t, err, "CancelFuturesOrderByExternalID must not error when the order is refused")
		require.Len(t, result, 1, "the order must have one outcome")
		require.NotNil(t, result[0], "the outcome must be decoded")
		assert.EqualValues(t, 2040, result[0].ErrorCode, "the order should be refused as one MEXC does not hold")
		// The venue documents outcomes naming orders by their order IDs alone
		if result[0].ExternalOrderID != "" {
			assert.Equal(t, "gct-1", result[0].ExternalOrderID, "the outcome should name the order sent")
		}
	})

	_, err := e.CancelFuturesOrderByExternalID(t.Context(), currency.EMPTYPAIR, "gct-1")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "CancelFuturesOrderByExternalID must refuse an empty pair")
	_, err = e.CancelFuturesOrderByExternalID(t.Context(), futuresTradablePair, "")
	require.ErrorIs(t, err, errExternalOrderIDRequired, "CancelFuturesOrderByExternalID must refuse an empty external ID")

	// The venue documents a list reply to a request naming one order, so an object is read as well
	for name, data := range map[string]string{
		"list reply":   `[{"orderId":108886241042563584,"errorCode":0,"errorMsg":"success"}]`,
		"object reply": `{"orderId":108886241042563584,"errorCode":0,"errorMsg":"success"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodPost,
				path:   "private/order/cancel_with_external",
				body:   `{"symbol":"BTC_USDT","externalOid":"gct-1"}`,
				data:   data,
			}), liveUnavailable)
			result, err := ex.CancelFuturesOrderByExternalID(t.Context(), futuresTradablePair, "gct-1")
			require.NoErrorf(t, err, "CancelFuturesOrderByExternalID must not error for %s", data)
			assert.Equalf(t, []*FuturesCancelOrderResponse{{OrderID: "108886241042563584", ErrorMessage: "success"}}, result, "the outcome should be decoded from %s", data)
		})
	}
}

func TestCancelAllFuturesOrders(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.CancelAllFuturesOrders(t.Context(), futuresTradablePair)
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		require.NoError(t, answeredOnMerits(ex.CancelAllFuturesOrders(t.Context(), futuresTradablePair)), "CancelAllFuturesOrders must be answered on its merits")
	})

	for pair, body := range map[currency.Pair]string{futuresTradablePair: `{"symbol":"BTC_USDT"}`, currency.EMPTYPAIR: `{"symbol":""}`} {
		testFuturesRequest(t, cmp.Or(pair.String(), "empty pair"), &futuresRoute{method: http.MethodPost, path: "private/order/cancel_all", body: body}, func(ctx context.Context, ex *Exchange) error {
			return ex.CancelAllFuturesOrders(ctx, pair)
		})
	}
}

func TestReverseFuturesPosition(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.ReverseFuturesPosition(t.Context(), &FuturesReversePositionRequest{Symbol: "BTC_USDT", PositionID: 1109973831, Volume: 5})
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfExamplePositionHeld(t, ex)
		// The account holds no position of the example's ID, checked above, so there is none to reverse
		err := ex.ReverseFuturesPosition(t.Context(), &FuturesReversePositionRequest{Symbol: futuresTradablePair.String(), PositionID: futuresExamplePositionID, Volume: 5})
		require.NoError(t, answeredOnMerits(err), "ReverseFuturesPosition must be answered on its merits")
	})

	require.ErrorIs(t, e.ReverseFuturesPosition(t.Context(), nil), common.ErrNilPointer, "ReverseFuturesPosition must refuse a nil request")
	require.ErrorIs(t, e.ReverseFuturesPosition(t.Context(), &FuturesReversePositionRequest{PositionID: 1, Volume: 1}), currency.ErrSymbolStringEmpty, "ReverseFuturesPosition must refuse a request without a symbol")
	require.ErrorIs(t, e.ReverseFuturesPosition(t.Context(), &FuturesReversePositionRequest{Symbol: "BTC_USDT", Volume: 1}), errPositionIDRequired, "ReverseFuturesPosition must refuse a request without a position ID")
	require.ErrorIs(t, e.ReverseFuturesPosition(t.Context(), &FuturesReversePositionRequest{Symbol: "BTC_USDT", PositionID: 1}), limits.ErrAmountBelowMin, "ReverseFuturesPosition must refuse a request without a volume")
	t.Run("negative volume", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, newUnsentTestExchange(t).ReverseFuturesPosition(t.Context(), &FuturesReversePositionRequest{Symbol: "BTC_USDT", PositionID: 1, Volume: -1}), limits.ErrAmountBelowMin, "ReverseFuturesPosition should refuse a negative volume")
	})

	for name, tc := range map[string]struct {
		volume float64
		body   string
	}{
		"one contract":   {1, `{"symbol":"BTC_USDT","positionId":1109973831,"vol":1}`},
		"five contracts": {5, `{"symbol":"BTC_USDT","positionId":1109973831,"vol":5}`},
	} {
		testFuturesRequest(t, name, &futuresRoute{method: http.MethodPost, path: "private/position/reverse", body: tc.body}, func(ctx context.Context, ex *Exchange) error {
			return ex.ReverseFuturesPosition(ctx, &FuturesReversePositionRequest{Symbol: "BTC_USDT", PositionID: 1109973831, Volume: tc.volume})
		})
	}
}

func TestCloseAllFuturesPositions(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.CloseAllFuturesPositions(t.Context())
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		positions, err := ex.GetFuturesOpenPositions(t.Context(), currency.EMPTYPAIR, "")
		require.NoError(t, err, "GetFuturesOpenPositions must not error")
		if len(positions) > 0 {
			t.Skip("the account holds open positions, which this would close")
		}
		require.NoError(t, answeredOnMerits(ex.CloseAllFuturesPositions(t.Context())), "CloseAllFuturesPositions must be answered on its merits")
	})

	testFuturesRequest(t, "every position", &futuresRoute{method: http.MethodPost, path: "private/position/close_all", body: `{}`, data: `[]`}, func(ctx context.Context, ex *Exchange) error {
		return ex.CloseAllFuturesPositions(ctx)
	})
}

func TestGetFuturesOpenOrderCounts(t *testing.T) {
	t.Parallel()
	testReplyNames(t, `{"limitOrderCount":1,"stopOrderCount":2,"planOrderCount":3,"trackOrderCount":4}`, FuturesOpenOrderCountsResponse{
		LimitOrderCount: 1, StopOrderCount: 2, PlanOrderCount: 3, TrackOrderCount: 4,
	})
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/order/open_order_total_count",
		data:   `{"sumCount":3,"limitOrderCount":1,"stopOrderCount":1,"planOrderCount":1,"trackOrderCount":0}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesOpenOrderCounts(t.Context())
	require.NoError(t, err, "GetFuturesOpenOrderCounts must not error")
	if !mockTests {
		require.NotNil(t, result, "the counts must be returned")
		assert.Equal(t, result.LimitOrderCount+result.StopOrderCount+result.PlanOrderCount+result.TrackOrderCount, result.SumCount, "the total should sum the counts of each kind")
		return
	}
	assert.Equal(t, &FuturesOpenOrderCountsResponse{SumCount: 3, LimitOrderCount: 1, StopOrderCount: 1, PlanOrderCount: 1}, result, "the counts should be decoded")
}

// futuresDocumentedSides are the four sides the venue documents for orders and fills
var futuresDocumentedSides = []uint8{FuturesSideOpenLong, FuturesSideCloseShort, FuturesSideOpenShort, FuturesSideCloseLong}

// futuresDocumentedCategories are the order categories the venue documents for orders and fills
var futuresDocumentedCategories = []uint8{
	FuturesOrderCategoryLimit, FuturesOrderCategoryLiquidationCustody, FuturesOrderCategoryCustodyClose, FuturesOrderCategoryAutoDeleverage,
	FuturesOrderCategoryDelivery, FuturesOrderCategoryLiquidationReduction,
}

// assertLiveFuturesOrder checks a live order's ID, contract, documented enums, fill and times
func assertLiveFuturesOrder(t *testing.T, o *FuturesOrderResponse) {
	t.Helper()
	require.NotNil(t, o, "each order must be returned")
	assert.NotEmpty(t, o.OrderID, "each order should carry its ID")
	assert.NotEmptyf(t, o.Symbol, "order %s should name its contract", o.OrderID)
	assert.Containsf(t, futuresDocumentedSides, o.Side, "order %s should be on a documented side", o.OrderID)
	assert.Containsf(t, []uint8{
		FuturesOrderTypeLimit, FuturesOrderTypePostOnly, FuturesOrderTypeImmediateOrCancel, FuturesOrderTypeFillOrKill, FuturesOrderTypeMarket, FuturesOrderTypeMarketToLimit,
	}, o.OrderType, "order %s should be of a documented type", o.OrderID)
	assert.Containsf(t, futuresDocumentedCategories, o.Category, "order %s should be of a documented category", o.OrderID)
	assert.Containsf(t, []uint8{FuturesOpenTypeIsolated, FuturesOpenTypeCross}, o.OpenType, "order %s should be isolated or cross", o.OrderID)
	assert.Containsf(t, []uint8{
		FuturesOrderStatePending, FuturesOrderStateUnfilled, FuturesOrderStateFilled, FuturesOrderStateCancelled, FuturesOrderStateInvalid,
	}, o.State, "order %s should be in a documented state", o.OrderID)
	assert.Positivef(t, o.Volume, "order %s should be for a volume", o.OrderID)
	assert.LessOrEqualf(t, o.DealVolume, o.Volume, "order %s should fill no more than its volume", o.OrderID)
	assert.Falsef(t, o.CreateTime.Time().After(time.Now()), "order %s should not be made in the future", o.OrderID)
	assert.Falsef(t, o.UpdateTime.Time().Before(o.CreateTime.Time()), "order %s should not be updated before it was made", o.OrderID)
}

func TestGetFuturesOrderByExternalID(t *testing.T) {
	t.Parallel()
	t.Run("an order of the account's", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		// liveTestExternalOrderID is the external order ID of a BTC_USDT futures order the account placed; please supply
		// your own for live testing
		liveTestExternalOrderID := ""
		if liveTestExternalOrderID == "" {
			t.Skip("liveTestExternalOrderID names no futures order of the account's to look up")
		}
		result, err := ex.GetFuturesOrderByExternalID(t.Context(), futuresTradablePair, liveTestExternalOrderID)
		require.NoError(t, err, "GetFuturesOrderByExternalID must read the order back")
		assertLiveFuturesOrder(t, result)
		assert.Equal(t, liveTestExternalOrderID, result.ExternalOrderID, "the order returned should be the one asked for")
		assert.Equal(t, futuresTradablePair.String(), result.Symbol, "the order returned should be of the contract asked for")
	})

	// External order ID gct-1 is assumed unused. MEXC documents code 2040 for an order it does not hold; its refusal of a
	// lookup is not verified live
	t.Run("an order MEXC does not hold", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method:   http.MethodGet,
			path:     "private/order/external/BTC_USDT/gct-1",
			envelope: `"success":false,"code":2040,"message":"Order does not exist"`,
		}), liveReadOnly)
		result, err := ex.GetFuturesOrderByExternalID(t.Context(), futuresTradablePair, "gct-1")
		require.ErrorIs(t, err, errFuturesRequestFailed, "GetFuturesOrderByExternalID must return the venue's refusal")
		assert.Truef(t, refusedAsAbsentOrder(err), "GetFuturesOrderByExternalID should be refused with code 2040 for an order the account does not hold, not %v", err)
		assert.Nil(t, result, "GetFuturesOrderByExternalID should return no order when refused")
	})

	_, err := e.GetFuturesOrderByExternalID(t.Context(), currency.EMPTYPAIR, "gct-1")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetFuturesOrderByExternalID must refuse an empty pair")
	_, err = e.GetFuturesOrderByExternalID(t.Context(), futuresTradablePair, "")
	require.ErrorIs(t, err, errExternalOrderIDRequired, "GetFuturesOrderByExternalID must refuse an empty external ID")

	testFuturesRequest(t, "an external ID to escape", &futuresRoute{method: http.MethodGet, path: "private/order/external/BTC_USDT/gct?1# x", data: futuresFilledOrderReply}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesOrderByExternalID(ctx, futuresTradablePair, "gct?1# x")
		return err
	})

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/order/external/BTC_USDT/gct-1",
		data:   futuresFilledOrderReply,
	}), liveUnavailable)
	result, err := ex.GetFuturesOrderByExternalID(t.Context(), futuresTradablePair, "gct-1")
	require.NoError(t, err, "GetFuturesOrderByExternalID must not error")
	assert.Equal(t, futuresFilledOrder(), result, "the order named should be decoded")
}

func TestGetFuturesOrder(t *testing.T) {
	t.Parallel()
	testReplyNames(t, `{"priceStr":"1","dealAvgPriceStr":"2","remainVol":3,"orderMargin":5,"usedMargin":6,"totalFee":7,"profit":8,"errorCode":9,"reduceOnly":true,`+
		`"showCancelReason":10,"showProfitRateShare":11,"bboTypeNum":12,"stopLossPrice":13,"takeProfitPrice":14,"lossTrend":15,"profitTrend":16,"pnlRate":17,`+
		`"openAvgPrice":18,"makerFeeRate":19,"takerFeeRate":20,"zeroSaveTotalFeeBinance":21,"zeroTradeTotalFeeBinance":22,"category":4}`, FuturesOrderResponse{
		PriceExact: 1, DealAveragePriceExact: 2, RemainVolume: 3, OrderMargin: 5, UsedMargin: 6, TotalFee: 7, Profit: 8, ErrorCode: 9, ReduceOnly: true,
		ShowCancelReason: 10, ShowProfitRateShare: 11, BestBidOfferTypeNumber: 12, StopLossPrice: 13, TakeProfitPrice: 14, LossTrend: 15, ProfitTrend: 16,
		PNLRate: 17, OpenAveragePrice: 18, MakerFeeRate: 19, TakerFeeRate: 20, ZeroSaveTotalFeeBinance: 21, ZeroTradeTotalFeeBinance: 22,
		Category: FuturesOrderCategoryAutoDeleverage,
	})
	t.Run("an order of the account's", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		// liveTestOrderID is the order ID of a futures order the account placed; please supply your own for live testing
		liveTestOrderID := ""
		if liveTestOrderID == "" {
			t.Skip("liveTestOrderID names no futures order of the account's to look up")
		}
		result, err := ex.GetFuturesOrder(t.Context(), liveTestOrderID)
		require.NoError(t, err, "GetFuturesOrder must read the order back")
		assertLiveFuturesOrder(t, result)
		assert.Equal(t, FuturesID(liveTestOrderID), result.OrderID, "the order returned should be the one asked for")
	})

	// Order 739106551624717312, the documented example's, is assumed unused. MEXC documents code 2040 for an order it
	// does not hold; its refusal of a lookup is not verified live
	t.Run("an order MEXC does not hold", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method:   http.MethodGet,
			path:     "private/order/get/739106551624717312",
			envelope: `"success":false,"code":2040,"message":"Order does not exist"`,
		}), liveReadOnly)
		result, err := ex.GetFuturesOrder(t.Context(), "739106551624717312")
		require.ErrorIs(t, err, errFuturesRequestFailed, "GetFuturesOrder must return the venue's refusal")
		assert.Truef(t, refusedAsAbsentOrder(err), "GetFuturesOrder should be refused with code 2040 for an order the account does not hold, not %v", err)
		assert.Nil(t, result, "GetFuturesOrder should return no order when refused")
	})

	t.Run("order ID above float precision", func(t *testing.T) {
		t.Parallel()
		// Order IDs pass 2^53, where a float64 would round 739106551624717313 to 739106551624717312
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/get/739106551624717313",
			data:   strings.Replace(futuresFilledOrderReply, `"orderId":"739106551624717312"`, `"orderId":739106551624717313`, 1),
		}), liveUnavailable)
		result, err := ex.GetFuturesOrder(t.Context(), strconv.FormatUint(739106551624717313, 10))
		require.NoError(t, err, "GetFuturesOrder must not error")
		exp := futuresFilledOrder()
		exp.OrderID = "739106551624717313"
		assert.Equal(t, exp, result, "an order ID sent as a number should keep every digit")
	})

	_, err := e.GetFuturesOrder(t.Context(), "x")
	require.ErrorIs(t, err, errInvalidFuturesID, "GetFuturesOrder must refuse an order ID that is not a number")

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/order/get/739106551624717312",
		data:   futuresFilledOrderReply,
	}), liveUnavailable)
	result, err := ex.GetFuturesOrder(t.Context(), "739106551624717312")
	require.NoError(t, err, "GetFuturesOrder must not error")
	assert.Equal(t, futuresFilledOrder(), result, "GetFuturesOrder should decode every field")

	t.Run("price protection sent as 1", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/get/739106551624717312",
			data:   `{"orderId":"739106551624717312","priceProtect":1}`,
		}), liveUnavailable)
		result, err := ex.GetFuturesOrder(t.Context(), "739106551624717312")
		require.NoError(t, err, "GetFuturesOrder must not error")
		assert.Equal(t, &FuturesOrderResponse{OrderID: "739106551624717312", PriceProtect: true}, result, "GetFuturesOrder should decode a priceProtect of 1 as true")
	})
}

func TestGetFuturesOrdersByID(t *testing.T) {
	t.Parallel()
	t.Run("an order of the account's", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		// liveTestOrderID is the order ID of a futures order the account placed; please supply your own for live testing
		liveTestOrderID := ""
		if liveTestOrderID == "" {
			t.Skip("liveTestOrderID names no futures order of the account's to look up")
		}
		result, err := ex.GetFuturesOrdersByID(t.Context(), []string{liveTestOrderID})
		require.NoError(t, err, "GetFuturesOrdersByID must read the order back")
		require.Len(t, result, 1, "the order asked for must be returned alone")
		assertLiveFuturesOrder(t, result[0])
		assert.Equal(t, FuturesID(liveTestOrderID), result[0].OrderID, "the order returned should be the one asked for")
	})

	// Both orders are assumed unused. MEXC's docs don't say whether it refuses a lookup naming only orders it does not hold
	// or returns none, so either passes
	t.Run("orders MEXC does not hold", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetFuturesOrdersByID(t.Context(), []string{"743829153601634818", "739106551624717312"})
		require.NoError(t, answeredOnMerits(err), "GetFuturesOrdersByID must be answered on its merits")
		assert.Empty(t, result, "no order should be returned for IDs the account does not hold")
	})

	_, err := e.GetFuturesOrdersByID(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetFuturesOrdersByID must refuse a request without order IDs")
	_, err = e.GetFuturesOrdersByID(t.Context(), make([]string, futuresBatchLimit+1))
	require.ErrorIs(t, err, errTooManyOrders, "GetFuturesOrdersByID must refuse more than 50 order IDs")
	_, err = e.GetFuturesOrdersByID(t.Context(), []string{"1", "x"})
	require.ErrorIs(t, err, errInvalidFuturesID, "GetFuturesOrdersByID must refuse an order ID that is not a number")
	t.Run("a first order ID that is not a number", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetFuturesOrdersByID(t.Context(), []string{"x", "1"})
		assert.ErrorIs(t, err, errInvalidFuturesID, "GetFuturesOrdersByID should refuse the order IDs")
	})
	testFuturesRequest(t, "one order", &futuresRoute{method: http.MethodGet, path: "private/order/batch_query", query: "order_ids=739106551624717312", data: "[]"}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesOrdersByID(ctx, []string{"739106551624717312"})
		return err
	})

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/order/batch_query",
		query:  "order_ids=743829153601634818%2C739106551624717312",
		data:   "[" + futuresFilledOrderReply + "]",
	}), liveUnavailable)
	result, err := ex.GetFuturesOrdersByID(t.Context(), []string{"743829153601634818", "739106551624717312"})
	require.NoError(t, err, "GetFuturesOrdersByID must not error")
	assert.Equal(t, []*FuturesOrderResponse{futuresFilledOrder()}, result, "the orders found should be decoded")

	t.Run("50 IDs queried, 51 refused", func(t *testing.T) {
		t.Parallel()
		ids := make([]string, 51)
		for i := range ids {
			ids[i] = strconv.FormatUint(739106551624717312+uint64(i), 10)
		}
		handler, requests := countRequests(futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/batch_query",
			query:  "order_ids=" + strings.Join(ids[:50], "%2C"),
			data:   "[]",
		}))
		ex := testExchangeFor(t, handler, liveUnavailable)
		result, err := ex.GetFuturesOrdersByID(t.Context(), ids[:50])
		require.NoError(t, err, "GetFuturesOrdersByID must query the 50 orders MEXC takes in one request")
		assert.Equal(t, []*FuturesOrderResponse{}, result, "GetFuturesOrdersByID should decode a reply of no orders")
		_, err = ex.GetFuturesOrdersByID(t.Context(), ids)
		require.ErrorIs(t, err, errTooManyOrders, "GetFuturesOrdersByID must refuse a 51st order before sending")
		assert.EqualValues(t, 1, requests.Load(), "the 50 should go in one request, and the 51 in none")
	})
}

func TestGetFuturesOrdersByExternalID(t *testing.T) {
	t.Parallel()
	t.Run("an order of the account's", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		// liveTestExternalOrderID is the external order ID of a BTC_USDT futures order the account placed; please supply
		// your own for live testing
		liveTestExternalOrderID := ""
		if liveTestExternalOrderID == "" {
			t.Skip("liveTestExternalOrderID names no futures order of the account's to look up")
		}
		result, err := ex.GetFuturesOrdersByExternalID(t.Context(), []FuturesExternalOrderRequest{{Symbol: futuresTradablePair.String(), ExternalOrderID: liveTestExternalOrderID}})
		require.NoError(t, err, "GetFuturesOrdersByExternalID must read the order back")
		require.Len(t, result, 1, "the order asked for must be returned alone")
		assertLiveFuturesOrder(t, result[0])
		assert.Equal(t, liveTestExternalOrderID, result[0].ExternalOrderID, "the order returned should be the one asked for")
		assert.Equal(t, futuresTradablePair.String(), result[0].Symbol, "the order returned should be of the contract asked for")
	})

	// External order ID gct-1 is assumed unused. MEXC's docs don't say whether it refuses a lookup naming only orders it
	// does not hold or returns none, so either passes
	t.Run("an order MEXC does not hold", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetFuturesOrdersByExternalID(t.Context(), []FuturesExternalOrderRequest{{Symbol: futuresTradablePair.String(), ExternalOrderID: "gct-1"}})
		require.NoError(t, answeredOnMerits(err), "GetFuturesOrdersByExternalID must be answered on its merits")
		assert.Empty(t, result, "no order should be returned for an external ID the account does not hold")
	})

	_, err := e.GetFuturesOrdersByExternalID(t.Context(), []FuturesExternalOrderRequest{{Symbol: "BTC_USDT"}})
	require.ErrorIs(t, err, errExternalOrderIDRequired, "GetFuturesOrdersByExternalID must refuse an order without an external ID")

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/order/batch_query_with_external",
		body:   `[{"symbol":"BTC_USDT","externalOid":"gct-1"}]`,
		data:   "[" + futuresFilledOrderReply + "]",
	}), liveUnavailable)
	result, err := ex.GetFuturesOrdersByExternalID(t.Context(), []FuturesExternalOrderRequest{{Symbol: "BTC_USDT", ExternalOrderID: "gct-1"}})
	require.NoError(t, err, "GetFuturesOrdersByExternalID must not error")
	assert.Equal(t, []*FuturesOrderResponse{futuresFilledOrder()}, result, "the order named should be decoded")

	t.Run("50 external IDs queried, 51 refused", func(t *testing.T) {
		t.Parallel()
		orders := make([]FuturesExternalOrderRequest, 51)
		sent := make([]string, 50)
		for i := range orders {
			orders[i] = FuturesExternalOrderRequest{Symbol: "BTC_USDT", ExternalOrderID: "ext_" + strconv.Itoa(i+1)}
		}
		for i := range sent {
			sent[i] = `{"symbol":"BTC_USDT","externalOid":"ext_` + strconv.Itoa(i+1) + `"}`
		}
		handler, requests := countRequests(futuresHandler(t, futuresRoute{
			method: http.MethodPost,
			path:   "private/order/batch_query_with_external",
			body:   "[" + strings.Join(sent, ",") + "]",
			data:   "[]",
		}))
		ex := testExchangeFor(t, handler, liveUnavailable)
		result, err := ex.GetFuturesOrdersByExternalID(t.Context(), orders[:50])
		require.NoError(t, err, "GetFuturesOrdersByExternalID must query 50 orders in one request")
		assert.Equal(t, []*FuturesOrderResponse{}, result, "GetFuturesOrdersByExternalID should decode a reply of no orders")
		_, err = ex.GetFuturesOrdersByExternalID(t.Context(), orders)
		require.ErrorIs(t, err, errTooManyOrders, "GetFuturesOrdersByExternalID must refuse a 51st order before sending")
		assert.EqualValues(t, 1, requests.Load(), "the 50 should go in one request, and the 51 in none")
	})
}

func TestGetFuturesOpenOrders(t *testing.T) {
	t.Parallel()
	testPageSizeRefused(t, 100, func(ctx context.Context, ex *Exchange, size uint64) error {
		_, err := ex.GetFuturesOpenOrders(ctx, &FuturesPageRequest{PageSize: size})
		return err
	})

	t.Run("a page number above 2^63 sent exactly", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/list/open_orders",
			query:  "page_num=18446744073709551615",
			data:   `{"pageSize":20,"totalCount":1,"totalPage":1,"currentPage":18446744073709551615,"resultList":[]}`,
		}), liveUnavailable)
		result, err := ex.GetFuturesOpenOrders(t.Context(), &FuturesPageRequest{PageNumber: math.MaxUint64})
		require.NoError(t, err, "GetFuturesOpenOrders must send the page number's exact decimal")
		assert.Equal(t, []*FuturesOrderResponse{}, result, "GetFuturesOpenOrders should decode the page past the last")
	})

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/order/list/open_orders",
		query:  "page_num=2&page_size=10",
		data:   `{"pageSize":10,"totalCount":11,"totalPage":2,"currentPage":2,"resultList":[` + futuresFilledOrderReply + `]}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesOpenOrders(t.Context(), &FuturesPageRequest{PageNumber: 2, PageSize: 10})
	require.NoError(t, err, "GetFuturesOpenOrders must not error")
	if !mockTests {
		assert.LessOrEqual(t, len(result), 10, "no more orders should be returned than the page size asked for")
		for _, o := range result {
			assertLiveFuturesOrder(t, o)
			assert.Containsf(t, []uint8{FuturesOrderStatePending, FuturesOrderStateUnfilled}, o.State, "order %s should be open", o.OrderID)
		}
		return
	}
	assert.Equal(t, []*FuturesOrderResponse{futuresFilledOrder()}, result, "the page's orders should be decoded")
}

func TestGetFuturesOrderHistory(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		states := []uint8{FuturesOrderStateFilled, FuturesOrderStateCancelled}
		now := time.Now().UTC()
		start := now.AddDate(0, 0, -7)
		result, err := ex.GetFuturesOrderHistory(t.Context(), &FuturesOrderHistoryRequest{Symbol: futuresTradablePair, States: states, StartTime: start, EndTime: now})
		require.NoError(t, err, "GetFuturesOrderHistory must not error")
		assert.LessOrEqual(t, len(result), 20, "no more orders should be returned than a default page holds")
		for _, o := range result {
			assertLiveFuturesOrder(t, o)
			assert.Equalf(t, futuresTradablePair.String(), o.Symbol, "order %s should be of the contract asked for", o.OrderID)
			assert.Containsf(t, states, o.State, "order %s should be in a state asked for", o.OrderID)
			assert.WithinRangef(t, o.CreateTime.Time(), start.Add(-time.Minute), now.Add(time.Minute), "order %s should be made within the window asked for", o.OrderID)
		}
	})

	start := time.UnixMilli(1761800000000)
	_, err := e.GetFuturesOrderHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesOrderHistory must refuse a nil request")
	_, err = e.GetFuturesOrderHistory(t.Context(), &FuturesOrderHistoryRequest{States: []uint8{FuturesOrderStateFilled}})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetFuturesOrderHistory must refuse a request without a symbol")
	_, err = e.GetFuturesOrderHistory(t.Context(), &FuturesOrderHistoryRequest{Symbol: futuresTradablePair})
	require.ErrorIs(t, err, errOrderStatesRequired, "GetFuturesOrderHistory must refuse a request without order states")
	testPageSizeRefused(t, 100, func(ctx context.Context, ex *Exchange, size uint64) error {
		_, err := ex.GetFuturesOrderHistory(ctx, &FuturesOrderHistoryRequest{Symbol: futuresTradablePair, States: []uint8{FuturesOrderStateFilled}, PageSize: size})
		return err
	})
	testFuturesWindowRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetFuturesOrderHistory(ctx, &FuturesOrderHistoryRequest{Symbol: futuresTradablePair, States: []uint8{FuturesOrderStateFilled}, StartTime: start, EndTime: end})
		return err
	})
	for name, tc := range map[string]struct {
		req   FuturesOrderHistoryRequest
		query string
	}{
		"an order ID without a category": {FuturesOrderHistoryRequest{OrderID: "739106551624717312"}, "orderId=739106551624717312&page_num=1&states=3&symbol=BTC_USDT"},
		"a category without an order ID": {FuturesOrderHistoryRequest{Category: FuturesOrderCategoryLimit}, "category=1&page_num=1&states=3&symbol=BTC_USDT"},
	} {
		tc.req.Symbol, tc.req.States = futuresTradablePair, []uint8{FuturesOrderStateFilled}
		testFuturesRequest(t, name, &futuresRoute{method: http.MethodGet, path: "private/order/list/history_orders", query: tc.query, data: "[]"}, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetFuturesOrderHistory(ctx, &tc.req)
			return err
		})
	}

	t.Run("a page number above 2^63 sent exactly", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/list/history_orders",
			query:  "page_num=18446744073709551615&states=3&symbol=BTC_USDT",
			data:   "[]",
		}), liveUnavailable)
		result, err := ex.GetFuturesOrderHistory(t.Context(), &FuturesOrderHistoryRequest{Symbol: futuresTradablePair, States: []uint8{FuturesOrderStateFilled}, PageNumber: math.MaxUint64})
		require.NoError(t, err, "GetFuturesOrderHistory must send the page number's exact decimal")
		assert.Equal(t, []*FuturesOrderResponse{}, result, "GetFuturesOrderHistory should decode a page past the last")
	})

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/order/list/history_orders",
		query:  "category=1&end_time=1761886400000&orderId=739106551624717312&page_num=1&page_size=5&start_time=1761800000000&states=3&symbol=BTC_USDT",
		data:   "[" + futuresFilledOrderReply + "]",
	}), liveUnavailable)
	result, err := ex.GetFuturesOrderHistory(t.Context(), &FuturesOrderHistoryRequest{
		Symbol:    futuresTradablePair,
		States:    []uint8{FuturesOrderStateFilled},
		Category:  FuturesOrderCategoryLimit,
		OrderID:   "739106551624717312",
		StartTime: start,
		EndTime:   start.Add(24 * time.Hour),
		PageSize:  5,
	})
	require.NoError(t, err, "GetFuturesOrderHistory must not error")
	assert.Equal(t, []*FuturesOrderResponse{futuresFilledOrder()}, result, "the order should be decoded")
}

func TestFuturesDealsParams(t *testing.T) {
	t.Parallel()
	_, err := futuresDealsParams(nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "futuresDealsParams must refuse a nil request")
	_, err = futuresDealsParams(&FuturesOrderDealsRequest{})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "futuresDealsParams must refuse a request without a symbol")
	_, err = futuresDealsParams(&FuturesOrderDealsRequest{Symbol: futuresTradablePair, PageSize: futuresDealsPageSizeLimit + 1})
	require.ErrorIs(t, err, errInvalidLimit, "futuresDealsParams must refuse a page size over 1000")
	_, err = futuresDealsParams(&FuturesOrderDealsRequest{Symbol: futuresTradablePair, PageSize: math.MaxUint64})
	require.ErrorIs(t, err, errInvalidLimit, "futuresDealsParams must refuse a page size above 2^63")
	for name, tc := range map[string]struct {
		req *FuturesOrderDealsRequest
		err error
	}{
		"a start before 1970": {&FuturesOrderDealsRequest{Symbol: futuresTradablePair, StartTime: time.UnixMilli(-1)}, common.ErrTimeBeforeUnixEpoch},
		"an end before 1970":  {&FuturesOrderDealsRequest{Symbol: futuresTradablePair, EndTime: time.UnixMilli(-1)}, common.ErrTimeBeforeUnixEpoch},
		"a start too late":    {&FuturesOrderDealsRequest{Symbol: futuresTradablePair, StartTime: lateTime}, common.ErrTimeTooLate},
		"an end too late":     {&FuturesOrderDealsRequest{Symbol: futuresTradablePair, EndTime: lateTime}, common.ErrTimeTooLate},
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := futuresDealsParams(tc.req)
			assert.ErrorIsf(t, err, tc.err, "futuresDealsParams should refuse %s", name)
		})
	}
	params, err := futuresDealsParams(&FuturesOrderDealsRequest{Symbol: futuresTradablePair, PageSize: futuresDealsPageSizeLimit})
	require.NoError(t, err, "a page of 1000 deals must be accepted")
	assert.Equal(t, "page_num=1&page_size=1000&symbol=BTC_USDT", params.Encode(), "the page should be sent")

	t.Run("a page number above 2^63 sent exactly", func(t *testing.T) {
		t.Parallel()
		params, err := futuresDealsParams(&FuturesOrderDealsRequest{Symbol: futuresTradablePair, PageNumber: math.MaxUint64})
		require.NoError(t, err, "futuresDealsParams must not error")
		assert.Equal(t, "page_num=18446744073709551615&symbol=BTC_USDT", params.Encode(), "the page number should be sent exactly")
	})
}

// assertLiveFuturesDeal checks a live fill's ID, order, contract, documented enums, amounts and time
func assertLiveFuturesDeal(t *testing.T, d *FuturesOrderDealResponse) {
	t.Helper()
	require.NotNil(t, d, "each fill must be returned")
	assert.NotEmpty(t, d.ID, "each fill should carry its ID")
	assert.NotEmptyf(t, d.OrderID, "fill %s should name its order", d.ID)
	assert.NotEmptyf(t, d.Symbol, "fill %s should name its contract", d.ID)
	assert.Containsf(t, futuresDocumentedSides, d.Side, "fill %s should be on a documented side", d.ID)
	assert.Containsf(t, futuresDocumentedCategories, d.Category, "fill %s should be of a documented category", d.ID)
	assert.Positivef(t, d.Volume, "fill %s should be for a volume", d.ID)
	assert.Positivef(t, d.Price, "fill %s should be at a price", d.ID)
	assert.NotEqualf(t, currency.EMPTYCODE, d.FeeCurrency, "fill %s should name its fee currency", d.ID)
	assert.Falsef(t, d.Timestamp.Time().After(time.Now()), "fill %s should not be made in the future", d.ID)
}

func TestGetFuturesOrderDeals(t *testing.T) {
	t.Parallel()
	testReplyNames(t, `[{"profit":1,"reduceOnly":true,"category":5},{"isSelf":true},{"category":2},{"category":3},{"category":6}]`, []FuturesOrderDealResponse{
		{Profit: 1, ReduceOnly: true, Category: FuturesOrderCategoryDelivery},
		{IsSelf: true},
		{Category: FuturesOrderCategoryLiquidationCustody},
		{Category: FuturesOrderCategoryCustodyClose},
		{Category: FuturesOrderCategoryLiquidationReduction},
	})
	testFuturesWindowRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetFuturesOrderDeals(ctx, &FuturesOrderDealsRequest{Symbol: futuresTradablePair, StartTime: start, EndTime: end})
		return err
	})
	testFuturesFilters(t, (*Exchange).GetFuturesOrderDeals,
		&FuturesOrderDealsRequest{Symbol: futuresTradablePair, StartTime: requestFieldsStart, EndTime: requestFieldsEnd, PageNumber: 3, PageSize: 10},
		"private/order/list/order_deals/v3", "end_time=1793577600456&page_num=3&page_size=10&start_time=1793491200123&symbol=BTC_USDT")

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/order/list/order_deals/v3",
		query:  "page_num=1&symbol=BTC_USDT",
		data: `[{"id":"9466823344","symbol":"BTC_USDT","side":3,"vol":1,"price":0.18695,"fee":0.0001,"feeCurrency":"USDT",` +
			`"profit":0,"category":1,"orderId":"739211854408619008","timestamp":1761912240000,"positionMode":1,"taker":true}]`,
	}), liveReadOnly)
	result, err := ex.GetFuturesOrderDeals(t.Context(), &FuturesOrderDealsRequest{Symbol: futuresTradablePair})
	require.NoError(t, err, "GetFuturesOrderDeals must not error")
	if !mockTests {
		assert.LessOrEqual(t, len(result), 20, "no more fills should be returned than a default page holds")
		for _, d := range result {
			assertLiveFuturesDeal(t, d)
			assert.Equalf(t, futuresTradablePair.String(), d.Symbol, "fill %s should be of the contract asked for", d.ID)
		}
		return
	}
	// The venue's examples name a taker fill taker
	exp := []*FuturesOrderDealResponse{{
		ID:           "9466823344",
		Symbol:       "BTC_USDT",
		Side:         FuturesSideOpenShort,
		Volume:       1,
		Price:        0.18695,
		Fee:          0.0001,
		FeeCurrency:  currency.USDT,
		Taker:        true,
		Category:     FuturesOrderCategoryLimit,
		OrderID:      "739211854408619008",
		PositionMode: FuturesPositionModeHedge,
		Timestamp:    types.Time(time.UnixMilli(1761912240000)),
	}}
	assert.Equal(t, exp, result, "GetFuturesOrderDeals should decode every field")
}

func TestFuturesOrderDealResponseWasTaker(t *testing.T) {
	t.Parallel()
	assert.True(t, (&FuturesOrderDealResponse{IsTaker: true}).WasTaker(), "a fill sent as isTaker should be a taker's")
	assert.True(t, (&FuturesOrderDealResponse{Taker: true}).WasTaker(), "a fill sent as taker should be a taker's")
	assert.False(t, (&FuturesOrderDealResponse{}).WasTaker(), "a maker fill should not be a taker's")
}

func TestFuturesOrderDealResponseDecodesOpponentUID(t *testing.T) {
	t.Parallel()
	var frame *WebsocketFuturesResponse
	require.NoError(t, json.Unmarshal([]byte(futuresFillFrame), &frame), "Unmarshal must not error for the fill frame")
	require.NotNil(t, frame, "the fill frame must decode")
	for _, tc := range []struct {
		name            string
		data            string
		opponentUID     string
		opponentOrderID string
	}{
		{name: "the documented fill", data: string(frame.Data), opponentUID: "987654321"},
		{name: "a user ID past 2^53", data: strings.Replace(string(frame.Data), `"opponentUid":987654321`, `"opponentUid":9007199254740993`, 1), opponentUID: "9007199254740993"},
		{name: "a user ID beside the counterparty's order ID", data: `{"opponentOrderId":"739106551624717312","opponentUid":9007199254740993}`, opponentUID: "9007199254740993", opponentOrderID: "739106551624717312"},
		{name: "no user ID", data: `{"id":987654321,"orderId":123456789}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var d *FuturesOrderDealResponse
			require.NoError(t, json.Unmarshal([]byte(tc.data), &d), "Unmarshal must not error")
			require.NotNil(t, d, "the fill must decode")
			assert.Equal(t, tc.opponentUID, d.OpponentUID.String(), "the counterparty's user ID should keep every digit")
			assert.Equal(t, tc.opponentOrderID, d.OpponentOrderID.String(), "the counterparty's order ID should decode apart from its user ID")
		})
	}
}

func TestGetFuturesOrderDealDetails(t *testing.T) {
	t.Parallel()
	t.Run("an order of the account's", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		// liveTestOrderID is the order ID of a futures order of the account's that filled, at least in part; please supply
		// your own for live testing
		liveTestOrderID := ""
		if liveTestOrderID == "" {
			t.Skip("liveTestOrderID names no filled futures order of the account's to look up")
		}
		result, err := ex.GetFuturesOrderDealDetails(t.Context(), liveTestOrderID)
		require.NoError(t, err, "GetFuturesOrderDealDetails must read the order's fills")
		require.NotEmpty(t, result, "the order's fills must be returned")
		for _, d := range result {
			assertLiveFuturesDeal(t, d)
			assert.Equalf(t, FuturesID(liveTestOrderID), d.OrderID, "fill %s should be of the order asked for", d.ID)
		}
	})

	// Order 102015012431820288, the documented example's, is assumed unused. MEXC's docs don't say whether it refuses a
	// lookup of an order it does not hold or returns no fills, so either passes
	t.Run("an order MEXC does not hold", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetFuturesOrderDealDetails(t.Context(), "102015012431820288")
		require.NoError(t, answeredOnMerits(err), "GetFuturesOrderDealDetails must be answered on its merits")
		assert.Empty(t, result, "no fill should be returned for an order the account does not hold")
	})

	_, err := e.GetFuturesOrderDealDetails(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetFuturesOrderDealDetails must refuse an empty order ID")

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/order/deal_details/102015012431820288",
		data: `[{"id":"159274416","symbol":"ETH_USDT","side":2,"vol":1,"price":1208.35,"feeCurrency":"USDT","fee":0.0072501,` +
			`"timestamp":1609992674000,"profit":0,"category":1,"orderId":"102015012431820288","isTaker":true}]`,
	}), liveUnavailable)
	result, err := ex.GetFuturesOrderDealDetails(t.Context(), "102015012431820288")
	require.NoError(t, err, "GetFuturesOrderDealDetails must not error")
	// The reply names a taker fill isTaker, as the venue's field table does
	exp := []*FuturesOrderDealResponse{{
		ID:          "159274416",
		Symbol:      "ETH_USDT",
		Side:        FuturesSideCloseShort,
		Volume:      1,
		Price:       1208.35,
		Fee:         0.0072501,
		FeeCurrency: currency.USDT,
		IsTaker:     true,
		Category:    FuturesOrderCategoryLimit,
		OrderID:     "102015012431820288",
		Timestamp:   types.Time(time.UnixMilli(1609992674000)),
	}}
	assert.Equal(t, exp, result, "GetFuturesOrderDealDetails should decode every field")
}

func TestGetFuturesClosedOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesClosedOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesClosedOrders must refuse a nil request")
	testFuturesWindowRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetFuturesClosedOrders(ctx, &FuturesOrderDealsRequest{Symbol: futuresTradablePair, StartTime: start, EndTime: end})
		return err
	})
	testFuturesFilters(t, (*Exchange).GetFuturesClosedOrders,
		&FuturesOrderDealsRequest{Symbol: futuresTradablePair, StartTime: requestFieldsStart, EndTime: requestFieldsEnd, PageNumber: 3, PageSize: 10},
		"private/order/list/close_orders", "end_time=1793577600456&page_num=3&page_size=10&start_time=1793491200123&symbol=BTC_USDT")

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/order/list/close_orders",
		query:  "page_num=1&page_size=20&symbol=BTC_USDT",
		data:   "[" + futuresFilledOrderReply + "]",
	}), liveReadOnly)
	result, err := ex.GetFuturesClosedOrders(t.Context(), &FuturesOrderDealsRequest{Symbol: futuresTradablePair, PageSize: 20})
	require.NoError(t, err, "GetFuturesClosedOrders must not error")
	if !mockTests {
		assert.LessOrEqual(t, len(result), 20, "no more orders should be returned than the page size asked for")
		for _, o := range result {
			assertLiveFuturesOrder(t, o)
			assert.Equalf(t, futuresTradablePair.String(), o.Symbol, "order %s should be of the contract asked for", o.OrderID)
			assert.Containsf(t, futuresOrderFinishedStates, o.State, "order %s should be finished", o.OrderID)
		}
		return
	}
	assert.Equal(t, []*FuturesOrderResponse{futuresFilledOrder()}, result, "the finished order should be decoded")
}

func TestGetFuturesPlanOrders(t *testing.T) {
	t.Parallel()
	testReplyNames(t, `{"leverage":1,"side":2,"triggerPrice":3,"price":4,"vol":5,"openType":6,"triggerType":7,"state":8,"trend":9,"errorCode":10,"orderId":"11",`+
		`"orderType":12,"marketOrderLevel":13,"positionMode":14,"lossTrend":15,"profitTrend":16,"stopLossPrice":17,"takeProfitPrice":18,"reduceOnly":true,`+
		`"createTime":1761888808839,"updateTime":1761888808840}`, FuturesPlanOrderResponse{
		Leverage: 1, Side: 2, TriggerPrice: 3, Price: 4, Volume: 5, OpenType: 6, TriggerType: 7, State: 8, Trend: 9, ErrorCode: 10, OrderID: "11", OrderType: 12,
		MarketOrderLevel: 13, PositionMode: 14, LossTrend: 15, ProfitTrend: 16, StopLossPrice: 17, TakeProfitPrice: 18, ReduceOnly: true,
		CreateTime: types.Time(time.UnixMilli(1761888808839)), UpdateTime: types.Time(time.UnixMilli(1761888808840)),
	})
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		now := time.Now().UTC()
		start := now.AddDate(0, 0, -7)
		result, err := ex.GetFuturesPlanOrders(t.Context(), &FuturesPlanOrdersRequest{Symbol: futuresTradablePair, StartTime: start, EndTime: now})
		require.NoError(t, err, "GetFuturesPlanOrders must not error")
		assert.LessOrEqual(t, len(result), 20, "no more plan orders should be returned than a default page holds")
		for _, o := range result {
			require.NotNil(t, o, "each plan order must be decoded")
			assert.NotEmpty(t, o.ID, "each plan order should have an ID")
			assert.Equalf(t, futuresTradablePair.String(), o.Symbol, "plan order %s should be of the contract asked for", o.ID)
			assert.Containsf(t, futuresDocumentedSides, o.Side, "plan order %s should be on a documented side", o.ID)
			assert.Containsf(t, []uint8{FuturesOpenTypeIsolated, FuturesOpenTypeCross}, o.OpenType, "plan order %s should be isolated or cross", o.ID)
			assert.Containsf(t, []uint8{FuturesTriggerGreaterOrEqual, FuturesTriggerLessOrEqual}, o.TriggerType, "plan order %s should have a documented trigger", o.ID)
			assert.Containsf(t, []uint8{FuturesPriceTypeLatest, FuturesPriceTypeFair, FuturesPriceTypeIndex}, o.Trend, "plan order %s should trigger on a documented price", o.ID)
			// Plan order states: 1 untriggered, 2 cancelled, 3 executed, 4 invalid and 5 failed
			assert.Containsf(t, []uint8{1, 2, 3, 4, 5}, o.State, "plan order %s should be in a documented state", o.ID)
			assert.Positivef(t, o.TriggerPrice, "plan order %s should have a trigger price", o.ID)
			assert.Positivef(t, o.Volume, "plan order %s should be for a volume", o.ID)
			assert.WithinRangef(t, o.CreateTime.Time(), start.Add(-time.Minute), now.Add(time.Minute), "plan order %s should be made within the window asked for", o.ID)
		}
	})

	start := time.UnixMilli(1761800000000)
	_, err := e.GetFuturesPlanOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesPlanOrders must refuse a nil request")
	_, err = e.GetFuturesPlanOrders(t.Context(), &FuturesPlanOrdersRequest{})
	require.ErrorIs(t, err, common.ErrDateUnset, "GetFuturesPlanOrders must refuse a window without both bounds, which the venue requires")
	_, err = e.GetFuturesPlanOrders(t.Context(), &FuturesPlanOrdersRequest{StartTime: start, EndTime: start.Add(time.Hour), Side: 9})
	require.ErrorIs(t, err, errInvalidOrderSide, "GetFuturesPlanOrders must refuse an unknown side")
	testPageSizeRefused(t, 100, func(ctx context.Context, ex *Exchange, size uint64) error {
		_, err := ex.GetFuturesPlanOrders(ctx, &FuturesPlanOrdersRequest{StartTime: start, EndTime: start.Add(time.Hour), PageSize: size})
		return err
	})
	testFuturesRequest(t, "a full page of closes of longs", &futuresRoute{method: http.MethodGet, path: "private/planorder/list/orders", query: "end_time=1761803600000&page_num=1&page_size=100&side=4&start_time=1761800000000", data: "[]"}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesPlanOrders(ctx, &FuturesPlanOrdersRequest{Side: FuturesSideCloseLong, StartTime: start, EndTime: start.Add(time.Hour), PageSize: futuresDefaultPageSizeLimit})
		return err
	})
	testFuturesRequest(t, "a contract without states or a side", &futuresRoute{method: http.MethodGet, path: "private/planorder/list/orders", query: "end_time=1761803600000&page_num=1&start_time=1761800000000&symbol=BTC_USDT", data: "[]"}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesPlanOrders(ctx, &FuturesPlanOrdersRequest{Symbol: futuresTradablePair, StartTime: start, EndTime: start.Add(time.Hour)})
		return err
	})
	for name, tc := range map[string]struct {
		start, end time.Time
		err        error
	}{
		"a window wider than 90 days": {start: start, end: lateTime, err: errHistoryWindowTooWide},
		"a start ahead of now":        {start: time.Now().Add(time.Hour), end: time.Now().Add(2 * time.Hour), err: common.ErrStartAfterTimeNow},
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).GetFuturesPlanOrders(t.Context(), &FuturesPlanOrdersRequest{StartTime: tc.start, EndTime: tc.end})
			assert.ErrorIs(t, err, tc.err, "GetFuturesPlanOrders should refuse the window before sending it")
		})
	}
	testWindowBefore1970Refused(t, "futures", func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetFuturesPlanOrders(ctx, &FuturesPlanOrdersRequest{StartTime: start, EndTime: end})
		return err
	})

	t.Run("a page number above 2^63 sent exactly", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/planorder/list/orders",
			query:  "end_time=1761803600000&page_num=18446744073709551615&start_time=1761800000000",
			data:   "[]",
		}), liveUnavailable)
		result, err := ex.GetFuturesPlanOrders(t.Context(), &FuturesPlanOrdersRequest{StartTime: start, EndTime: start.Add(time.Hour), PageNumber: math.MaxUint64})
		require.NoError(t, err, "GetFuturesPlanOrders must send the page number's exact decimal")
		assert.Equal(t, []*FuturesPlanOrderResponse{}, result, "GetFuturesPlanOrders should decode a page past the last")
	})

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/planorder/list/orders",
		query:  "end_time=1761886400000&page_num=1&side=1&start_time=1761800000000&states=1%2C3&symbol=DOGE_USD",
		data: `[{"id":"739114860879304259","symbol":"DOGE_USD","leverage":2,"side":1,"triggerPrice":0.00001,"price":0.00001,` +
			`"vol":1,"openType":1,"triggerType":2,"state":1,"executeCycle":87600,"trend":1,"orderType":1,"errorCode":0,` +
			`"priceProtect":0,"createTime":1761889115000,"updateTime":1761889115000,"positionMode":1,"lossTrend":1,"profitTrend":1,` +
			`"reduceOnly":false}]`,
	}), liveUnavailable)
	result, err := ex.GetFuturesPlanOrders(t.Context(), &FuturesPlanOrdersRequest{
		Symbol:    currency.NewPairWithDelimiter("DOGE", "USD", currency.UnderscoreDelimiter),
		States:    []uint8{1, 3},
		Side:      FuturesSideOpenLong,
		StartTime: start,
		EndTime:   start.Add(24 * time.Hour),
	})
	require.NoError(t, err, "GetFuturesPlanOrders must not error")
	exp := []*FuturesPlanOrderResponse{{
		ID:                "739114860879304259",
		Symbol:            "DOGE_USD",
		Leverage:          2,
		Side:              FuturesSideOpenLong,
		TriggerPrice:      0.00001,
		Price:             0.00001,
		Volume:            1,
		OpenType:          FuturesOpenTypeIsolated,
		TriggerType:       FuturesTriggerLessOrEqual,
		State:             1,
		ExecuteCycleHours: 87600,
		Trend:             FuturesPriceTypeLatest,
		OrderType:         FuturesOrderTypeLimit,
		PositionMode:      FuturesPositionModeHedge,
		LossTrend:         FuturesPriceTypeLatest,
		ProfitTrend:       FuturesPriceTypeLatest,
		CreateTime:        types.Time(time.UnixMilli(1761889115000)),
		UpdateTime:        types.Time(time.UnixMilli(1761889115000)),
	}}
	assert.Equal(t, exp, result, "GetFuturesPlanOrders should decode every field")

	testFuturesRequest(t, "one state", &futuresRoute{
		method: http.MethodGet, path: "private/planorder/list/orders", query: "end_time=1761803600000&page_num=1&start_time=1761800000000&states=3", data: "[]",
	}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesPlanOrders(ctx, &FuturesPlanOrdersRequest{States: []uint8{3}, StartTime: start, EndTime: start.Add(time.Hour)})
		return err
	})
	t.Run("price protection sent as 1", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/planorder/list/orders",
			query:  "end_time=1761803600000&page_num=1&start_time=1761800000000",
			data:   `[{"id":"739114860879304259","priceProtect":1}]`,
		}), liveUnavailable)
		result, err := ex.GetFuturesPlanOrders(t.Context(), &FuturesPlanOrdersRequest{StartTime: start, EndTime: start.Add(time.Hour)})
		require.NoError(t, err, "GetFuturesPlanOrders must not error")
		assert.Equal(t, []*FuturesPlanOrderResponse{{ID: "739114860879304259", PriceProtect: true}}, result, "GetFuturesPlanOrders should decode a priceProtect of 1 as true")
	})
}

// liveLongLeverage returns the margin mode and leverage the live account sets for BTC_USDT longs, which a live order
// that must name a leverage sends, so that it changes neither
func liveLongLeverage(t *testing.T, ex *Exchange) (openType uint8, leverage uint64) {
	t.Helper()
	leverages, err := ex.GetFuturesLeverage(t.Context(), futuresTradablePair)
	require.NoError(t, err, "GetFuturesLeverage must not error")
	i := slices.IndexFunc(leverages, func(l *FuturesLeverageResponse) bool {
		return l != nil && l.PositionType == FuturesPositionTypeLong && l.Leverage > 0
	})
	require.NotEqual(t, -1, i, "the account must set a leverage for BTC_USDT longs")
	return leverages[i].OpenType, leverages[i].Leverage
}

func TestPlaceFuturesPlanOrder(t *testing.T) {
	t.Parallel()
	testRequestNames(t, &FuturesPlanOrderRequest{
		Symbol: "BTC_USDT", Price: 1, Volume: 2, Leverage: 3, Side: 4, OpenType: 5, TriggerPrice: 6, TriggerType: 7, ExecuteCycle: 8, OrderType: 9, Trend: 10,
		PriceProtect: 11, PositionMode: 12, LossTrend: 13, ProfitTrend: 14, StopLossPrice: 15, TakeProfitPrice: 16, ReduceOnly: true,
	}, `{"symbol":"BTC_USDT","price":1,"vol":2,"leverage":3,"side":4,"openType":5,"triggerPrice":6,"triggerType":7,"executeCycle":8,"orderType":9,"trend":10,`+
		`"priceProtect":11,"positionMode":12,"lossTrend":13,"profitTrend":14,"stopLossPrice":15,"takeProfitPrice":16,"reduceOnly":true}`)
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		openType, leverage := liveLongLeverage(t, ex)
		ctx := context.WithoutCancel(t.Context())
		// The buy is placed only once the latest price is at most liveRestingBuyPrice, far below the market
		result, err := ex.PlaceFuturesPlanOrder(t.Context(), &FuturesPlanOrderRequest{
			Symbol:       futuresTradablePair.String(),
			Price:        liveRestingBuyPrice,
			Volume:       1,
			Leverage:     leverage,
			Side:         FuturesSideOpenLong,
			OpenType:     openType,
			TriggerPrice: liveRestingBuyPrice,
			TriggerType:  FuturesTriggerLessOrEqual,
			ExecuteCycle: FuturesExecuteCycle24Hours,
			OrderType:    FuturesOrderTypeLimit,
			Trend:        FuturesPriceTypeLatest,
		})
		require.NoError(t, answeredOnMerits(err), "PlaceFuturesPlanOrder must be answered on its merits")
		if err != nil {
			return
		}
		require.NotEmpty(t, result, "PlaceFuturesPlanOrder must return the plan order's ID")
		t.Cleanup(func() {
			err := ex.CancelFuturesPlanOrders(ctx, []FuturesCancelPlanOrderRequest{{Symbol: futuresTradablePair.String(), OrderID: result.String()}})
			assert.NoError(t, answeredOnMerits(err), "CancelFuturesPlanOrders should be answered on its merits")
		})
	})

	valid := func() *FuturesPlanOrderRequest {
		return &FuturesPlanOrderRequest{
			Symbol: "BTC_USDT", Volume: 1, Leverage: 20, Side: FuturesSideOpenLong, OpenType: FuturesOpenTypeIsolated, TriggerPrice: 100000,
			TriggerType: FuturesTriggerGreaterOrEqual, ExecuteCycle: FuturesExecuteCycle24Hours, OrderType: FuturesOrderTypeMarket, Trend: FuturesPriceTypeLatest,
		}
	}
	_, err := e.PlaceFuturesPlanOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "PlaceFuturesPlanOrder must refuse a nil request")
	for name, tc := range map[string]struct {
		change func(*FuturesPlanOrderRequest)
		err    error
	}{
		"no symbol":               {func(o *FuturesPlanOrderRequest) { o.Symbol = "" }, currency.ErrSymbolStringEmpty},
		"no side":                 {func(o *FuturesPlanOrderRequest) { o.Side = 0 }, errInvalidOrderSide},
		"no open type":            {func(o *FuturesPlanOrderRequest) { o.OpenType = 0 }, errInvalidOpenType},
		"unknown open type":       {func(o *FuturesPlanOrderRequest) { o.OpenType = 3 }, errInvalidOpenType},
		"no volume":               {func(o *FuturesPlanOrderRequest) { o.Volume = 0 }, limits.ErrAmountBelowMin},
		"negative volume":         {func(o *FuturesPlanOrderRequest) { o.Volume = -1 }, limits.ErrAmountBelowMin},
		"no leverage":             {func(o *FuturesPlanOrderRequest) { o.Leverage = 0 }, errInvalidLeverage},
		"no trigger price":        {func(o *FuturesPlanOrderRequest) { o.TriggerPrice = 0 }, limits.ErrPriceBelowMin},
		"negative trigger price":  {func(o *FuturesPlanOrderRequest) { o.TriggerPrice = -1 }, limits.ErrPriceBelowMin},
		"no trigger type":         {func(o *FuturesPlanOrderRequest) { o.TriggerType = 0 }, errInvalidTriggerType},
		"no execution cycle":      {func(o *FuturesPlanOrderRequest) { o.ExecuteCycle = 0 }, errInvalidExecutionCycle},
		"unknown execution cycle": {func(o *FuturesPlanOrderRequest) { o.ExecuteCycle = 3 }, errInvalidExecutionCycle},
		"no order type":           {func(o *FuturesPlanOrderRequest) { o.OrderType = 0 }, order.ErrUnsupportedOrderType},
		"market to limit":         {func(o *FuturesPlanOrderRequest) { o.OrderType = FuturesOrderTypeMarketToLimit }, order.ErrUnsupportedOrderType},
		"unpriced limit":          {func(o *FuturesPlanOrderRequest) { o.OrderType = FuturesOrderTypeLimit }, limits.ErrPriceBelowMin},
		"unpriced FOK limit":      {func(o *FuturesPlanOrderRequest) { o.OrderType = FuturesOrderTypeFillOrKill }, limits.ErrPriceBelowMin},
		"negative limit price":    {func(o *FuturesPlanOrderRequest) { o.OrderType, o.Price = FuturesOrderTypeLimit, -1 }, limits.ErrPriceBelowMin},
		"no trend":                {func(o *FuturesPlanOrderRequest) { o.Trend = 0 }, errInvalidPriceType},
		"unknown loss trend":      {func(o *FuturesPlanOrderRequest) { o.LossTrend = 4 }, errInvalidPriceType},
		"unknown profit trend":    {func(o *FuturesPlanOrderRequest) { o.ProfitTrend = 4 }, errInvalidPriceType},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := valid()
			tc.change(o)
			_, err := newUnsentTestExchange(t).PlaceFuturesPlanOrder(t.Context(), o)
			assert.ErrorIsf(t, err, tc.err, "a plan order with %s should be refused", name)
		})
	}

	testFuturesRequest(t, "a close of a long", &futuresRoute{
		method: http.MethodPost, path: "private/planorder/place/v2", data: `"739206374277809664"`,
		body: `{"symbol":"BTC_USDT","vol":1,"leverage":20,"side":4,"openType":1,"triggerPrice":100000,"triggerType":1,"executeCycle":1,"orderType":5,"trend":1}`,
	}, func(ctx context.Context, ex *Exchange) error {
		o := valid()
		o.Side = FuturesSideCloseLong
		_, err := ex.PlaceFuturesPlanOrder(ctx, o)
		return err
	})
	testFuturesRequest(t, "a limit order priced below one", &futuresRoute{
		method: http.MethodPost, path: "private/planorder/place/v2", data: `"739206374277809664"`,
		body: `{"symbol":"DOGE_USDT","price":0.18,"vol":1,"leverage":20,"side":1,"openType":1,"triggerPrice":0.19,"triggerType":1,"executeCycle":1,"orderType":1,"trend":1}`,
	}, func(ctx context.Context, ex *Exchange) error {
		o := valid()
		o.Symbol, o.OrderType, o.Price, o.TriggerPrice = "DOGE_USDT", FuturesOrderTypeLimit, 0.18, 0.19
		_, err := ex.PlaceFuturesPlanOrder(ctx, o)
		return err
	})
	testFuturesRequest(t, "at 1x leverage", &futuresRoute{
		method: http.MethodPost, path: "private/planorder/place/v2", data: `"739206374277809664"`,
		body: `{"symbol":"BTC_USDT","vol":1,"leverage":1,"side":1,"openType":1,"triggerPrice":100000,"triggerType":1,"executeCycle":1,"orderType":5,"trend":1}`,
	}, func(ctx context.Context, ex *Exchange) error {
		o := valid()
		o.Leverage = 1
		_, err := ex.PlaceFuturesPlanOrder(ctx, o)
		return err
	})
	t.Run("for seven days", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodPost,
			path:   "private/planorder/place/v2",
			body: `{"symbol":"BTC_USDT","vol":1,"leverage":20,"side":1,"openType":1,"triggerPrice":100000,"triggerType":1,` +
				`"executeCycle":2,"orderType":5,"trend":1}`,
			data: `"739206374277809664"`,
		}), liveUnavailable)
		o := valid()
		o.ExecuteCycle = FuturesExecuteCycle7Days
		result, err := ex.PlaceFuturesPlanOrder(t.Context(), o)
		require.NoError(t, err, "PlaceFuturesPlanOrder must not error")
		assert.Equal(t, FuturesID("739206374277809664"), result, "the plan order's ID should be returned")
	})

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/planorder/place/v2",
		body: `{"symbol":"BTC_USDT","vol":1,"leverage":20,"side":1,"openType":1,"triggerPrice":100000,"triggerType":1,` +
			`"executeCycle":1,"orderType":5,"trend":1}`,
		data: `"739206374277809664"`,
	}), liveUnavailable)
	result, err := ex.PlaceFuturesPlanOrder(t.Context(), valid())
	require.NoError(t, err, "PlaceFuturesPlanOrder must not error")
	assert.Equal(t, FuturesID("739206374277809664"), result, "the plan order's ID should be returned")
}

func TestModifyFuturesPlanOrder(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfOrdersOpen(t, ex, "plan", func(c *FuturesOpenOrderCountsResponse) uint64 { return c.PlanOrderCount })
		err := ex.ModifyFuturesPlanOrder(t.Context(), &FuturesModifyPlanOrderRequest{
			Symbol: futuresTradablePair.String(), OrderID: 739206374277809664, TriggerPrice: 101000, Price: 101500, OrderType: FuturesOrderTypeLimit, TriggerType: FuturesTriggerGreaterOrEqual, Trend: FuturesPriceTypeFair,
		})
		require.ErrorIs(t, err, errFuturesRequestFailed, "ModifyFuturesPlanOrder must return the venue's refusal")
		assert.NoError(t, answeredOnMerits(err), "ModifyFuturesPlanOrder should be refused on its merits")
	})

	valid := func() *FuturesModifyPlanOrderRequest {
		return &FuturesModifyPlanOrderRequest{Symbol: "BTC_USDT", OrderID: 739206374277809664, TriggerPrice: 101000, Price: 101500, OrderType: FuturesOrderTypeLimit, TriggerType: FuturesTriggerGreaterOrEqual, Trend: FuturesPriceTypeFair}
	}
	require.ErrorIs(t, e.ModifyFuturesPlanOrder(t.Context(), nil), common.ErrNilPointer, "ModifyFuturesPlanOrder must refuse a nil request")
	for name, tc := range map[string]struct {
		change func(*FuturesModifyPlanOrderRequest)
		err    error
	}{
		"no symbol":        {func(o *FuturesModifyPlanOrderRequest) { o.Symbol = "" }, currency.ErrSymbolStringEmpty},
		"no order ID":      {func(o *FuturesModifyPlanOrderRequest) { o.OrderID = 0 }, order.ErrOrderIDNotSet},
		"no trigger price": {func(o *FuturesModifyPlanOrderRequest) { o.TriggerPrice = 0 }, limits.ErrPriceBelowMin},
		"no order type":    {func(o *FuturesModifyPlanOrderRequest) { o.OrderType = 0 }, order.ErrUnsupportedOrderType},
		"unpriced limit":   {func(o *FuturesModifyPlanOrderRequest) { o.Price = 0 }, limits.ErrPriceBelowMin},
		"no trigger type":  {func(o *FuturesModifyPlanOrderRequest) { o.TriggerType = 0 }, errInvalidTriggerType},
		"no trend":         {func(o *FuturesModifyPlanOrderRequest) { o.Trend = 0 }, errInvalidPriceType},
		"negative volume":  {func(o *FuturesModifyPlanOrderRequest) { o.Volume = -1 }, limits.ErrAmountBelowMin},
		"fractional negative volume": {
			func(o *FuturesModifyPlanOrderRequest) { o.Volume = -0.5 },
			limits.ErrAmountBelowMin,
		},
		"negative trigger price": {
			func(o *FuturesModifyPlanOrderRequest) { o.TriggerPrice = -1 },
			limits.ErrPriceBelowMin,
		},
		"negative limit price": {
			func(o *FuturesModifyPlanOrderRequest) { o.Price = -1 },
			limits.ErrPriceBelowMin,
		},
		"unpriced FOK limit": {
			func(o *FuturesModifyPlanOrderRequest) { o.OrderType, o.Price = FuturesOrderTypeFillOrKill, 0 },
			limits.ErrPriceBelowMin,
		},
		"a market-to-limit order type": {
			func(o *FuturesModifyPlanOrderRequest) { o.OrderType = FuturesOrderTypeMarketToLimit },
			order.ErrUnsupportedOrderType,
		},
		"order list change without volume": {
			func(o *FuturesModifyPlanOrderRequest) { o.From = FuturesModifyPlanOrderFromOrderList },
			limits.ErrAmountBelowMin,
		},
		"order list post-only change without volume": {
			func(o *FuturesModifyPlanOrderRequest) {
				o.From, o.OrderType = FuturesModifyPlanOrderFromOrderList, FuturesOrderTypePostOnly
			},
			limits.ErrAmountBelowMin,
		},
		"order list immediate-or-cancel change without volume": {
			func(o *FuturesModifyPlanOrderRequest) {
				o.From, o.OrderType = FuturesModifyPlanOrderFromOrderList, FuturesOrderTypeImmediateOrCancel
			},
			limits.ErrAmountBelowMin,
		},
		"order list fill-or-kill change without volume": {
			func(o *FuturesModifyPlanOrderRequest) {
				o.From, o.OrderType = FuturesModifyPlanOrderFromOrderList, FuturesOrderTypeFillOrKill
			},
			limits.ErrAmountBelowMin,
		},
		"order list market change without volume": {
			func(o *FuturesModifyPlanOrderRequest) {
				o.From, o.OrderType, o.Price = FuturesModifyPlanOrderFromOrderList, FuturesOrderTypeMarket, 0
			},
			limits.ErrAmountBelowMin,
		},
		"order list change with negative volume": {
			func(o *FuturesModifyPlanOrderRequest) { o.From, o.Volume = FuturesModifyPlanOrderFromOrderList, -1 },
			limits.ErrAmountBelowMin,
		},
		"trade list change with negative volume": {
			func(o *FuturesModifyPlanOrderRequest) { o.From, o.Volume = FuturesModifyPlanOrderFromTradeList, -1 },
			limits.ErrAmountBelowMin,
		},
		"trade list change with a fractional negative volume": {
			func(o *FuturesModifyPlanOrderRequest) { o.From, o.Volume = FuturesModifyPlanOrderFromTradeList, -0.5 },
			limits.ErrAmountBelowMin,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := valid()
			tc.change(o)
			assert.ErrorIsf(t, newUnsentTestExchange(t).ModifyFuturesPlanOrder(t.Context(), o), tc.err, "a plan order change with %s should be refused", name)
		})
	}

	for name, tc := range map[string]struct {
		change func(*FuturesModifyPlanOrderRequest)
		body   string
	}{
		"change without volume or from": {
			change: func(*FuturesModifyPlanOrderRequest) {},
			body:   `{"symbol":"BTC_USDT","orderId":739206374277809664,"triggerPrice":101000,"price":101500,"orderType":1,"triggerType":1,"trend":2}`,
		},
		"change of order ID 1": {
			change: func(o *FuturesModifyPlanOrderRequest) { o.OrderID = 1 },
			body:   `{"symbol":"BTC_USDT","orderId":1,"triggerPrice":101000,"price":101500,"orderType":1,"triggerType":1,"trend":2}`,
		},
		"order list change with volume": {
			change: func(o *FuturesModifyPlanOrderRequest) { o.From, o.Volume = FuturesModifyPlanOrderFromOrderList, 3 },
			body:   `{"symbol":"BTC_USDT","orderId":739206374277809664,"triggerPrice":101000,"price":101500,"vol":3,"orderType":1,"triggerType":1,"trend":2,"from":2}`,
		},
		"order list change with a fractional volume": {
			change: func(o *FuturesModifyPlanOrderRequest) { o.From, o.Volume = FuturesModifyPlanOrderFromOrderList, 0.5 },
			body:   `{"symbol":"BTC_USDT","orderId":739206374277809664,"triggerPrice":101000,"price":101500,"vol":0.5,"orderType":1,"triggerType":1,"trend":2,"from":2}`,
		},
		"order list market change with volume": {
			change: func(o *FuturesModifyPlanOrderRequest) {
				o.From, o.OrderType, o.Price, o.Volume = FuturesModifyPlanOrderFromOrderList, FuturesOrderTypeMarket, 0, 0.5
			},
			body: `{"symbol":"BTC_USDT","orderId":739206374277809664,"triggerPrice":101000,"price":0,"vol":0.5,"orderType":5,"triggerType":1,"trend":2,"from":2}`,
		},
		"trade list change with volume": {
			change: func(o *FuturesModifyPlanOrderRequest) { o.From, o.Volume = FuturesModifyPlanOrderFromTradeList, 3 },
			body:   `{"symbol":"BTC_USDT","orderId":739206374277809664,"triggerPrice":101000,"price":101500,"vol":3,"orderType":1,"triggerType":1,"trend":2,"from":1}`,
		},
		"trade list change without volume": {
			change: func(o *FuturesModifyPlanOrderRequest) { o.From = FuturesModifyPlanOrderFromTradeList },
			body:   `{"symbol":"BTC_USDT","orderId":739206374277809664,"triggerPrice":101000,"price":101500,"orderType":1,"triggerType":1,"trend":2,"from":1}`,
		},
		"change to prices below one": {
			change: func(o *FuturesModifyPlanOrderRequest) { o.Symbol, o.TriggerPrice, o.Price = "DOGE_USDT", 0.19, 0.18 },
			body:   `{"symbol":"DOGE_USDT","orderId":739206374277809664,"triggerPrice":0.19,"price":0.18,"orderType":1,"triggerType":1,"trend":2}`,
		},
		"change to a less-or-equal trigger": {
			change: func(o *FuturesModifyPlanOrderRequest) { o.TriggerType = FuturesTriggerLessOrEqual },
			body:   `{"symbol":"BTC_USDT","orderId":739206374277809664,"triggerPrice":101000,"price":101500,"orderType":1,"triggerType":2,"trend":2}`,
		},
		"change with volume and no from": {
			change: func(o *FuturesModifyPlanOrderRequest) { o.Volume = 3 },
			body:   `{"symbol":"BTC_USDT","orderId":739206374277809664,"triggerPrice":101000,"price":101500,"vol":3,"orderType":1,"triggerType":1,"trend":2}`,
		},
	} {
		testFuturesRequest(t, name+" sent", &futuresRoute{method: http.MethodPost, path: "private/planorder/change_price", body: tc.body}, func(ctx context.Context, ex *Exchange) error {
			o := valid()
			tc.change(o)
			return ex.ModifyFuturesPlanOrder(ctx, o)
		})
	}
}

func TestCancelFuturesPlanOrders(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		err := ex.CancelFuturesPlanOrders(t.Context(), []FuturesCancelPlanOrderRequest{{Symbol: "BTC_USDT", OrderID: "1"}, {Symbol: "ETH_USDT", OrderID: "2"}})
		require.ErrorIs(t, err, errFuturesRequestFailed, "CancelFuturesPlanOrders must return the venue's refusal")
		assert.NoError(t, answeredOnMerits(err), "CancelFuturesPlanOrders should be refused on its merits")
	})

	require.ErrorIs(t, e.CancelFuturesPlanOrders(t.Context(), nil), order.ErrOrderIDNotSet, "CancelFuturesPlanOrders must refuse an empty list")
	require.ErrorIs(t, e.CancelFuturesPlanOrders(t.Context(), make([]FuturesCancelPlanOrderRequest, futuresBatchLimit+1)), errTooManyOrders, "CancelFuturesPlanOrders must refuse more than 50 plan orders")
	require.ErrorIs(t, e.CancelFuturesPlanOrders(t.Context(), []FuturesCancelPlanOrderRequest{{OrderID: "1"}}), currency.ErrSymbolStringEmpty, "CancelFuturesPlanOrders must refuse a plan order without a symbol")
	require.ErrorIs(t, e.CancelFuturesPlanOrders(t.Context(), []FuturesCancelPlanOrderRequest{{Symbol: "BTC_USDT"}}), order.ErrOrderIDNotSet, "CancelFuturesPlanOrders must refuse a plan order without an order ID")
	named := FuturesCancelPlanOrderRequest{Symbol: "BTC_USDT", OrderID: "1"}
	for name, tc := range map[string]struct {
		orders []FuturesCancelPlanOrderRequest
		err    error
	}{
		"a second plan order without a symbol":    {[]FuturesCancelPlanOrderRequest{named, {OrderID: "2"}, named}, currency.ErrSymbolStringEmpty},
		"a second plan order without an order ID": {[]FuturesCancelPlanOrderRequest{named, {Symbol: "BTC_USDT"}, named}, order.ErrOrderIDNotSet},
		"a 50th plan order without an order ID":   {append(slices.Repeat([]FuturesCancelPlanOrderRequest{named}, futuresBatchLimit-1), FuturesCancelPlanOrderRequest{Symbol: "BTC_USDT"}), order.ErrOrderIDNotSet},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, newUnsentTestExchange(t).CancelFuturesPlanOrders(t.Context(), tc.orders), tc.err, "CancelFuturesPlanOrders should refuse the plan orders")
		})
	}

	testFuturesRequest(t, "two plan orders", &futuresRoute{
		method: http.MethodPost, path: "private/planorder/cancel", body: `[{"symbol":"BTC_USDT","orderId":"1"},{"symbol":"ETH_USDT","orderId":"2"}]`,
	}, func(ctx context.Context, ex *Exchange) error {
		return ex.CancelFuturesPlanOrders(ctx, []FuturesCancelPlanOrderRequest{{Symbol: "BTC_USDT", OrderID: "1"}, {Symbol: "ETH_USDT", OrderID: "2"}})
	})

	t.Run("50 plan orders cancelled, 51 refused", func(t *testing.T) {
		t.Parallel()
		orders := make([]FuturesCancelPlanOrderRequest, 51)
		sent := make([]string, 50)
		for i := range orders {
			orders[i] = FuturesCancelPlanOrderRequest{Symbol: "BTC_USDT", OrderID: strconv.FormatUint(739114860879304259+uint64(i), 10)}
		}
		for i := range sent {
			sent[i] = `{"symbol":"BTC_USDT","orderId":"` + orders[i].OrderID + `"}`
		}
		handler, requests := countRequests(futuresHandler(t, futuresRoute{
			method: http.MethodPost,
			path:   "private/planorder/cancel",
			body:   "[" + strings.Join(sent, ",") + "]",
		}))
		ex := testExchangeFor(t, handler, liveUnavailable)
		require.NoError(t, ex.CancelFuturesPlanOrders(t.Context(), orders[:50]), "CancelFuturesPlanOrders must send the 50 cancels MEXC takes in one request")
		require.EqualValues(t, 1, requests.Load(), "the 50 cancels must go in one request")
		require.ErrorIs(t, ex.CancelFuturesPlanOrders(t.Context(), orders), errTooManyOrders, "CancelFuturesPlanOrders must refuse a 51st cancel before sending")
		assert.EqualValues(t, 1, requests.Load(), "the 51 cancels should send nothing")
	})
}

func TestCancelAllFuturesPlanOrders(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.CancelAllFuturesPlanOrders(t.Context(), futuresTradablePair)
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		require.NoError(t, answeredOnMerits(ex.CancelAllFuturesPlanOrders(t.Context(), futuresTradablePair)), "CancelAllFuturesPlanOrders must be answered on its merits")
	})

	for pair, body := range map[currency.Pair]string{futuresTradablePair: `{"symbol":"BTC_USDT"}`, currency.EMPTYPAIR: `{}`} {
		testFuturesRequest(t, cmp.Or(pair.String(), "empty pair"), &futuresRoute{method: http.MethodPost, path: "private/planorder/cancel_all", body: body}, func(ctx context.Context, ex *Exchange) error {
			return ex.CancelAllFuturesPlanOrders(ctx, pair)
		})
	}
}

func TestPlaceFuturesTakeProfitStopLossOrder(t *testing.T) {
	t.Parallel()
	testRequestNames(t, &FuturesTakeProfitStopLossRequest{
		PositionID: 1, Volume: 2, LossTrend: 3, ProfitTrend: 4, StopLossPrice: 5, TakeProfitPrice: 6, PriceProtect: 7, ProfitLossVolumeType: "SEPARATE",
		TakeProfitVolume: 8, StopLossVolume: 9, VolumeType: 10, TakeProfitReverse: 11, StopLossReverse: 12, TakeProfitType: 13, TakeProfitOrderPrice: 14,
		StopLossType: 15, StopLossOrderPrice: 16,
	}, `{"positionId":1,"vol":2,"lossTrend":3,"profitTrend":4,"stopLossPrice":5,"takeProfitPrice":6,"priceProtect":7,"profitLossVolType":"SEPARATE",`+
		`"takeProfitVol":8,"stopLossVol":9,"volType":10,"takeProfitReverse":11,"stopLossReverse":12,"takeProfitType":13,"takeProfitOrderPrice":14,`+
		`"stopLossType":15,"stopLossOrderPrice":16}`)
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfExamplePositionHeld(t, ex)
		ctx := context.WithoutCancel(t.Context())
		// The account holds no position of the example's ID, checked above, so there is none to close
		result, err := ex.PlaceFuturesTakeProfitStopLossOrder(t.Context(), &FuturesTakeProfitStopLossRequest{
			PositionID: futuresExamplePositionID, Volume: 5, LossTrend: FuturesPriceTypeLatest, ProfitTrend: FuturesPriceTypeFair, StopLossPrice: 100000, TakeProfitPrice: 120000,
		})
		require.NoError(t, answeredOnMerits(err), "PlaceFuturesTakeProfitStopLossOrder must be answered on its merits")
		if err != nil || result == "" {
			return
		}
		id, err := parseFuturesOrderID(result.String())
		require.NoError(t, err, "the placed order must have a valid ID")
		t.Cleanup(func() {
			// The placement returns no contract; the case's prices are for the tradable one
			err := ex.CancelFuturesTakeProfitStopLossOrders(ctx, []FuturesCancelTakeProfitStopLossRequest{{Symbol: futuresTradablePair.String(), StopPlanOrderID: id}})
			assert.NoError(t, answeredOnMerits(err), "CancelFuturesTakeProfitStopLossOrders should be answered on its merits")
		})
	})

	_, err := e.PlaceFuturesTakeProfitStopLossOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "PlaceFuturesTakeProfitStopLossOrder must refuse a nil request")
	for _, tc := range []struct {
		name string
		edit func(*FuturesTakeProfitStopLossRequest)
		err  error
	}{
		{"no position ID", func(r *FuturesTakeProfitStopLossRequest) { r.PositionID, r.TakeProfitPrice = 0, 0 }, errPositionIDRequired},
		{"no volume", func(r *FuturesTakeProfitStopLossRequest) { r.Volume, r.TakeProfitPrice = 0, 0 }, limits.ErrAmountBelowMin},
		{"a negative volume", func(r *FuturesTakeProfitStopLossRequest) { r.Volume = -1 }, limits.ErrAmountBelowMin},
		{"no take-profit or stop-loss price", func(r *FuturesTakeProfitStopLossRequest) { r.TakeProfitPrice, r.StopLossPrice = 0, 0 }, errInvalidTakeProfitStopLoss},
		{"a negative take-profit price alone", func(r *FuturesTakeProfitStopLossRequest) { r.TakeProfitPrice, r.StopLossPrice = -1, 0 }, errInvalidTakeProfitStopLoss},
		{"a negative stop-loss price alone", func(r *FuturesTakeProfitStopLossRequest) { r.TakeProfitPrice, r.StopLossPrice = 0, -1 }, errInvalidTakeProfitStopLoss},
		{"a stop-loss alone without its price type", func(r *FuturesTakeProfitStopLossRequest) { r.LossTrend, r.TakeProfitPrice = 0, 0 }, errInvalidPriceType},
		{"a stop-loss alone without the take-profit's price type", func(r *FuturesTakeProfitStopLossRequest) { r.ProfitTrend, r.TakeProfitPrice = 0, 0 }, errInvalidPriceType},
		{"an unknown take-profit price type", func(r *FuturesTakeProfitStopLossRequest) { r.ProfitTrend = 4 }, errInvalidPriceType},
		{"an unknown take-profit type", func(r *FuturesTakeProfitStopLossRequest) { r.TakeProfitType = 2 }, order.ErrUnsupportedOrderType},
		{"an unknown stop-loss type", func(r *FuturesTakeProfitStopLossRequest) { r.StopLossType = 2 }, order.ErrUnsupportedOrderType},
		{"a limit take-profit without an order price", func(r *FuturesTakeProfitStopLossRequest) { r.TakeProfitType, r.StopLossOrderPrice = 1, 1 }, limits.ErrPriceBelowMin},
		{"a limit stop-loss without an order price", func(r *FuturesTakeProfitStopLossRequest) { r.StopLossType, r.TakeProfitOrderPrice = 1, 1 }, limits.ErrPriceBelowMin},
		{"a limit take-profit with a negative order price", func(r *FuturesTakeProfitStopLossRequest) { r.TakeProfitType, r.TakeProfitOrderPrice = 1, -1 }, limits.ErrPriceBelowMin},
		{"a limit stop-loss with a negative order price", func(r *FuturesTakeProfitStopLossRequest) { r.StopLossType, r.StopLossOrderPrice = 1, -1 }, limits.ErrPriceBelowMin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := &FuturesTakeProfitStopLossRequest{PositionID: 1, Volume: 1, LossTrend: 1, ProfitTrend: 1, StopLossPrice: 1, TakeProfitPrice: 3}
			tc.edit(req)
			_, err := newUnsentTestExchange(t).PlaceFuturesTakeProfitStopLossOrder(t.Context(), req)
			assert.ErrorIs(t, err, tc.err, "PlaceFuturesTakeProfitStopLossOrder should refuse the request")
		})
	}

	const position = `{"positionId":1109973831,"vol":5,"lossTrend":1,"profitTrend":2,"stopLossPrice":100000,"takeProfitPrice":120000,`
	for _, tc := range []struct {
		name, body string
		edit       func(*FuturesTakeProfitStopLossRequest)
	}{
		{"market orders", position + `"stopLossType":0}`, nil},
		{
			"a take-profit alone", `{"positionId":1109973831,"vol":5,"lossTrend":1,"profitTrend":2,"takeProfitPrice":120000,"stopLossType":0}`,
			func(r *FuturesTakeProfitStopLossRequest) { r.StopLossPrice = 0 },
		},
		{
			"limit orders", position + `"takeProfitType":1,"takeProfitOrderPrice":119000,"stopLossType":1,"stopLossOrderPrice":99000}`,
			func(r *FuturesTakeProfitStopLossRequest) {
				r.TakeProfitType, r.TakeProfitOrderPrice, r.StopLossType, r.StopLossOrderPrice = 1, 119000, 1, 99000
			},
		},
		{
			"a limit take-profit beside a market stop-loss", position + `"takeProfitType":1,"takeProfitOrderPrice":119000,"stopLossType":0}`,
			func(r *FuturesTakeProfitStopLossRequest) { r.TakeProfitType, r.TakeProfitOrderPrice = 1, 119000 },
		},
		{
			"a limit stop-loss beside a market take-profit", position + `"stopLossType":1,"stopLossOrderPrice":99000}`,
			func(r *FuturesTakeProfitStopLossRequest) { r.StopLossType, r.StopLossOrderPrice = 1, 99000 },
		},
		{
			"a limit take-profit alone, priced below one",
			`{"positionId":1109973831,"vol":5,"lossTrend":1,"profitTrend":2,"takeProfitPrice":0.2,"takeProfitType":1,"takeProfitOrderPrice":0.19,"stopLossType":0}`,
			func(r *FuturesTakeProfitStopLossRequest) {
				r.StopLossPrice, r.TakeProfitPrice, r.TakeProfitType, r.TakeProfitOrderPrice = 0, 0.2, 1, 0.19
			},
		},
		{
			"a limit stop-loss alone, priced below one",
			`{"positionId":1109973831,"vol":5,"lossTrend":1,"profitTrend":2,"stopLossPrice":0.18,"stopLossType":1,"stopLossOrderPrice":0.17}`,
			func(r *FuturesTakeProfitStopLossRequest) {
				r.TakeProfitPrice, r.StopLossPrice, r.StopLossType, r.StopLossOrderPrice = 0, 0.18, 1, 0.17
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodPost, path: "private/stoporder/place", body: tc.body, data: `"357859177"`}), liveUnavailable)
			req := &FuturesTakeProfitStopLossRequest{
				PositionID: 1109973831, Volume: 5, LossTrend: FuturesPriceTypeLatest, ProfitTrend: FuturesPriceTypeFair, StopLossPrice: 100000, TakeProfitPrice: 120000,
			}
			if tc.edit != nil {
				tc.edit(req)
			}
			result, err := ex.PlaceFuturesTakeProfitStopLossOrder(t.Context(), req)
			require.NoError(t, err, "PlaceFuturesTakeProfitStopLossOrder must not error")
			assert.Equal(t, FuturesID("357859177"), result, "the order's ID should be returned")
		})
	}

	for _, tc := range []struct {
		name, data, quoted string
		exp                FuturesID
		err                error
	}{
		{name: "no order", data: "null"},
		{name: "the order itself", data: `{"id":357859177,"symbol":"BTC_USDT","orderId":0,"errorCode":0}`, exp: "357859177"},
		{name: "the order listed", data: `[{"id":357859177,"symbol":"BTC_USDT","orderId":0,"errorCode":0}]`, exp: "357859177"},
		{name: "the order listed with an error code", data: `[{"id":357859177,"symbol":"BTC_USDT","orderId":0,"errorCode":2009}]`, err: errFuturesRequestFailed, quoted: `order "357859177", code 2009`},
		{name: "an error code without an order ID", data: `{"id":0,"errorCode":2009}`, err: errFuturesRequestFailed, quoted: `order "", code 2009`},
		{name: "two orders listed", data: `[{"id":357859177,"errorCode":0},{"id":357859178,"errorCode":2009}]`, err: errInvalidFuturesID, quoted: "357859178"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(futuresHandler(t, futuresRoute{method: http.MethodPost, path: "private/stoporder/place", anyBody: true, data: tc.data}))
			ex := testExchangeFor(t, handler, liveUnavailable)
			result, err := ex.PlaceFuturesTakeProfitStopLossOrder(t.Context(), &FuturesTakeProfitStopLossRequest{PositionID: 1, Volume: 1, LossTrend: 1, ProfitTrend: 1, StopLossPrice: 1})
			assert.EqualValues(t, 1, requests.Load(), "the request should be sent once")
			assert.ErrorIs(t, err, tc.err, "PlaceFuturesTakeProfitStopLossOrder should return the error expected")
			if tc.quoted != "" {
				assert.ErrorContains(t, err, tc.quoted, "the error should name the order")
			}
			assert.Equal(t, tc.exp, result, "the order's ID should be returned")
		})
	}
}

func TestFuturesTakeProfitStopLossPlacementResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, data string
		exp        futuresTakeProfitStopLossPlacementResponse
		err        error
	}{
		{name: "an ID", data: `"357859177"`, exp: futuresTakeProfitStopLossPlacementResponse{ID: "357859177"}},
		{name: "a numeric ID", data: `357859177`, exp: futuresTakeProfitStopLossPlacementResponse{ID: "357859177"}},
		{name: "an order", data: `{"id":357859177,"errorCode":0}`, exp: futuresTakeProfitStopLossPlacementResponse{ID: "357859177"}},
		{name: "an order with a quoted ID", data: `{"id":"357859177","errorCode":0}`, exp: futuresTakeProfitStopLossPlacementResponse{ID: "357859177"}},
		{name: "an order with an error code", data: `{"id":0,"errorCode":2009}`, exp: futuresTakeProfitStopLossPlacementResponse{ErrorCode: 2009}},
		{name: "an order with neither an ID nor an error code", data: `{"id":0,"errorCode":0}`, err: errInvalidFuturesID},
		{name: "a list", data: `[{"id":357859177,"errorCode":0}]`, exp: futuresTakeProfitStopLossPlacementResponse{ID: "357859177"}},
		{name: "a list with an error code", data: `[{"id":0,"errorCode":2009}]`, exp: futuresTakeProfitStopLossPlacementResponse{ErrorCode: 2009}},
		{name: "a list of two orders", data: `[{"id":357859177,"errorCode":0},{"id":357859178,"errorCode":0}]`, err: errInvalidFuturesID},
		{name: "null", data: `null`},
		{name: "an empty list", data: `[]`, err: errInvalidFuturesID},
		{name: "a list of a null order", data: `[null]`, err: errInvalidFuturesID},
		{name: "a list with neither an ID nor an error code", data: `[{"id":0,"errorCode":0}]`, err: errInvalidFuturesID},
		{name: "a list of an ID", data: `[1]`, err: errInvalidFuturesID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var result futuresTakeProfitStopLossPlacementResponse
			assert.ErrorIs(t, json.Unmarshal([]byte(tc.data), &result), tc.err, "Unmarshal should return the error expected")
			assert.Equal(t, tc.exp, result, "the order's ID and error code should be decoded")
		})
	}
}

func TestCancelFuturesTakeProfitStopLossOrders(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		err := ex.CancelFuturesTakeProfitStopLossOrders(t.Context(), []FuturesCancelTakeProfitStopLossRequest{{Symbol: "BTC_USDT", StopPlanOrderID: 1}, {Symbol: "ETH_USDT", StopPlanOrderID: 2}})
		require.ErrorIs(t, err, errFuturesRequestFailed, "CancelFuturesTakeProfitStopLossOrders must return the venue's refusal")
		assert.NoError(t, answeredOnMerits(err), "CancelFuturesTakeProfitStopLossOrders should be refused on its merits")
	})

	tooMany := make([]FuturesCancelTakeProfitStopLossRequest, futuresBatchLimit+1)
	for i := range tooMany {
		tooMany[i] = FuturesCancelTakeProfitStopLossRequest{Symbol: "BTC_USDT", StopPlanOrderID: uint64(i) + 1}
	}
	tooManyLastWithoutID := slices.Clone(tooMany)
	tooManyLastWithoutID[futuresBatchLimit].StopPlanOrderID = 0
	for name, tc := range map[string]struct {
		orders []FuturesCancelTakeProfitStopLossRequest
		err    error
	}{
		"an empty list":                   {nil, errStopPlanOrderIDRequired},
		"an empty list that is not nil":   {[]FuturesCancelTakeProfitStopLossRequest{}, errStopPlanOrderIDRequired},
		"a first order without a symbol":  {[]FuturesCancelTakeProfitStopLossRequest{{StopPlanOrderID: 1}, {Symbol: "ETH_USDT", StopPlanOrderID: 2}}, currency.ErrSymbolStringEmpty},
		"a second order without a symbol": {[]FuturesCancelTakeProfitStopLossRequest{{Symbol: "BTC_USDT", StopPlanOrderID: 1}, {StopPlanOrderID: 2}}, currency.ErrSymbolStringEmpty},
		"a middle order without a symbol": {[]FuturesCancelTakeProfitStopLossRequest{{Symbol: "BTC_USDT", StopPlanOrderID: 1}, {StopPlanOrderID: 2}, {Symbol: "ETH_USDT", StopPlanOrderID: 3}}, currency.ErrSymbolStringEmpty},
		"a first order without an ID":     {[]FuturesCancelTakeProfitStopLossRequest{{Symbol: "BTC_USDT"}, {Symbol: "ETH_USDT", StopPlanOrderID: 2}}, errStopPlanOrderIDRequired},
		"a second order without an ID":    {[]FuturesCancelTakeProfitStopLossRequest{{Symbol: "BTC_USDT", StopPlanOrderID: 1}, {Symbol: "ETH_USDT"}}, errStopPlanOrderIDRequired},
		"a middle order without an ID": {
			[]FuturesCancelTakeProfitStopLossRequest{{Symbol: "BTC_USDT", StopPlanOrderID: 1}, {Symbol: "ETH_USDT"}, {Symbol: "BTC_USDT", StopPlanOrderID: 3}},
			errStopPlanOrderIDRequired,
		},
		"a first order without an ID before a second without a symbol": {
			[]FuturesCancelTakeProfitStopLossRequest{{Symbol: "BTC_USDT"}, {StopPlanOrderID: 2}},
			errStopPlanOrderIDRequired,
		},
		"an order without a symbol or an ID": {[]FuturesCancelTakeProfitStopLossRequest{{}}, currency.ErrSymbolStringEmpty},
		"51 orders":                          {tooMany, errTooManyOrders},
		"51 orders, the last without an ID":  {tooManyLastWithoutID, errTooManyOrders},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, newUnsentTestExchange(t).CancelFuturesTakeProfitStopLossOrders(t.Context(), tc.orders), tc.err, "%s should be refused", name)
		})
	}

	for name, tc := range map[string]struct {
		orders []FuturesCancelTakeProfitStopLossRequest
		body   string
	}{
		"two orders": {
			orders: []FuturesCancelTakeProfitStopLossRequest{{Symbol: "BTC_USDT", StopPlanOrderID: 1}, {Symbol: "ETH_USDT", StopPlanOrderID: 2}},
			body:   `[{"symbol":"BTC_USDT","stopPlanOrderId":1},{"symbol":"ETH_USDT","stopPlanOrderId":2}]`,
		},
		"one order": {
			orders: []FuturesCancelTakeProfitStopLossRequest{{Symbol: "BTC_USDT", StopPlanOrderID: 357859177}},
			body:   `[{"symbol":"BTC_USDT","stopPlanOrderId":357859177}]`,
		},
	} {
		testFuturesRequest(t, name+" sent", &futuresRoute{method: http.MethodPost, path: "private/stoporder/cancel", body: tc.body}, func(ctx context.Context, ex *Exchange) error {
			return ex.CancelFuturesTakeProfitStopLossOrders(ctx, tc.orders)
		})
	}

	t.Run("50 take-profit and stop-loss orders cancelled, 51 refused", func(t *testing.T) {
		t.Parallel()
		orders := make([]FuturesCancelTakeProfitStopLossRequest, 51)
		sent := make([]string, 50)
		for i := range orders {
			orders[i] = FuturesCancelTakeProfitStopLossRequest{Symbol: "BTC_USDT", StopPlanOrderID: 357859177 + uint64(i)}
		}
		for i := range sent {
			sent[i] = `{"symbol":"BTC_USDT","stopPlanOrderId":` + strconv.FormatUint(orders[i].StopPlanOrderID, 10) + `}`
		}
		handler, requests := countRequests(futuresHandler(t, futuresRoute{
			method: http.MethodPost,
			path:   "private/stoporder/cancel",
			body:   "[" + strings.Join(sent, ",") + "]",
		}))
		ex := testExchangeFor(t, handler, liveUnavailable)
		require.NoError(t, ex.CancelFuturesTakeProfitStopLossOrders(t.Context(), orders[:50]), "CancelFuturesTakeProfitStopLossOrders must send the 50 cancels MEXC takes in one request")
		require.EqualValues(t, 1, requests.Load(), "the 50 must go in one request")
		require.ErrorIs(t, ex.CancelFuturesTakeProfitStopLossOrders(t.Context(), orders), errTooManyOrders, "CancelFuturesTakeProfitStopLossOrders must refuse a 51st cancel before sending")
		assert.EqualValues(t, 1, requests.Load(), "the 51 should go in no request")
	})
}

func TestCancelAllFuturesTakeProfitStopLossOrders(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.CancelAllFuturesTakeProfitStopLossOrders(t.Context(), 0, futuresTradablePair)
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		// No position ID, so the request names the contract
		require.NoError(t, answeredOnMerits(ex.CancelAllFuturesTakeProfitStopLossOrders(t.Context(), 0, futuresTradablePair)), "CancelAllFuturesTakeProfitStopLossOrders must be answered on its merits")
	})

	for name, tc := range map[string]struct {
		positionID uint64
		pair       currency.Pair
		body       string
	}{
		"position":              {positionID: 1109973831, body: `{"positionId":1109973831}`},
		"contract":              {pair: futuresTradablePair, body: `{"symbol":"BTC_USDT"}`},
		"position and contract": {positionID: 1109973831, pair: futuresTradablePair, body: `{"positionId":1109973831,"symbol":"BTC_USDT"}`},
		"account":               {body: `{}`},
	} {
		testFuturesRequest(t, name, &futuresRoute{method: http.MethodPost, path: "private/stoporder/cancel_all", body: tc.body}, func(ctx context.Context, ex *Exchange) error {
			return ex.CancelAllFuturesTakeProfitStopLossOrders(ctx, tc.positionID, tc.pair)
		})
	}
}

func TestModifyFuturesLimitOrderTakeProfitStopLoss(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.ModifyFuturesLimitOrderTakeProfitStopLoss(t.Context(), &FuturesModifyTakeProfitStopLossRequest{OrderID: 739204819784386560, StopLossPrice: 100000})
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfOrderOpen(t, ex, 739204819784386560)
		err := ex.ModifyFuturesLimitOrderTakeProfitStopLoss(t.Context(), &FuturesModifyTakeProfitStopLossRequest{OrderID: 739204819784386560, StopLossPrice: 100000})
		require.ErrorIs(t, err, errFuturesRequestFailed, "ModifyFuturesLimitOrderTakeProfitStopLoss must return the venue's refusal")
		assert.NoError(t, answeredOnMerits(err), "ModifyFuturesLimitOrderTakeProfitStopLoss should be refused on its merits")
	})

	require.ErrorIs(t, e.ModifyFuturesLimitOrderTakeProfitStopLoss(t.Context(), nil), common.ErrNilPointer, "ModifyFuturesLimitOrderTakeProfitStopLoss must refuse a nil request")
	require.ErrorIs(t, e.ModifyFuturesLimitOrderTakeProfitStopLoss(t.Context(), &FuturesModifyTakeProfitStopLossRequest{}), order.ErrOrderIDNotSet, "ModifyFuturesLimitOrderTakeProfitStopLoss must refuse a request without an order ID")
	require.ErrorIs(t, e.ModifyFuturesLimitOrderTakeProfitStopLoss(t.Context(), &FuturesModifyTakeProfitStopLossRequest{OrderID: 1, LossTrend: 4}), errInvalidPriceType, "ModifyFuturesLimitOrderTakeProfitStopLoss must refuse an unknown stop-loss price type")
	t.Run("an unknown take-profit price type", func(t *testing.T) {
		t.Parallel()
		err := newUnsentTestExchange(t).ModifyFuturesLimitOrderTakeProfitStopLoss(t.Context(), &FuturesModifyTakeProfitStopLossRequest{OrderID: 1, ProfitTrend: 4})
		assert.ErrorIs(t, err, errInvalidPriceType, "ModifyFuturesLimitOrderTakeProfitStopLoss should refuse an unknown take-profit price type")
	})

	// The limit order is named by its order ID alone, so a take-profit and stop-loss order ID is not sent
	for name, tc := range map[string]struct {
		req  *FuturesModifyTakeProfitStopLossRequest
		body string
	}{
		"a stop-loss alone": {&FuturesModifyTakeProfitStopLossRequest{OrderID: 739204819784386560, StopPlanOrderID: 9, StopLossPrice: 100000}, `{"orderId":739204819784386560,"stopLossPrice":100000}`},
		"both prices": {
			&FuturesModifyTakeProfitStopLossRequest{OrderID: 739204819784386560, StopLossPrice: 100000, TakeProfitPrice: 125000, LossTrend: FuturesPriceTypeFair, ProfitTrend: FuturesPriceTypeIndex},
			`{"orderId":739204819784386560,"stopLossPrice":100000,"takeProfitPrice":125000,"lossTrend":2,"profitTrend":3}`,
		},
	} {
		testFuturesRequest(t, name, &futuresRoute{method: http.MethodPost, path: "private/stoporder/change_price", body: tc.body}, func(ctx context.Context, ex *Exchange) error {
			return ex.ModifyFuturesLimitOrderTakeProfitStopLoss(ctx, tc.req)
		})
	}
}

func TestModifyFuturesTakeProfitStopLossOrder(t *testing.T) {
	t.Parallel()
	testRequestNames(t, &FuturesModifyTakeProfitStopLossRequest{
		OrderID: 1, StopPlanOrderID: 2, StopLossPrice: 3, TakeProfitPrice: 4, LossTrend: 5, ProfitTrend: 6, TakeProfitReverse: 7, StopLossReverse: 8,
	}, `{"orderId":1,"stopPlanOrderId":2,"stopLossPrice":3,"takeProfitPrice":4,"lossTrend":5,"profitTrend":6,"takeProfitReverse":7,"stopLossReverse":8}`)
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.ModifyFuturesTakeProfitStopLossOrder(t.Context(), &FuturesModifyTakeProfitStopLossRequest{StopPlanOrderID: 357859177, TakeProfitPrice: 125000, ProfitTrend: FuturesPriceTypeIndex})
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfOrdersOpen(t, ex, "take-profit and stop-loss", func(c *FuturesOpenOrderCountsResponse) uint64 { return c.StopOrderCount })
		err := ex.ModifyFuturesTakeProfitStopLossOrder(t.Context(), &FuturesModifyTakeProfitStopLossRequest{StopPlanOrderID: 357859177, TakeProfitPrice: 125000, ProfitTrend: FuturesPriceTypeIndex})
		require.ErrorIs(t, err, errFuturesRequestFailed, "ModifyFuturesTakeProfitStopLossOrder must return the venue's refusal")
		assert.NoError(t, answeredOnMerits(err), "ModifyFuturesTakeProfitStopLossOrder should be refused on its merits")
	})

	require.ErrorIs(t, e.ModifyFuturesTakeProfitStopLossOrder(t.Context(), nil), common.ErrNilPointer, "ModifyFuturesTakeProfitStopLossOrder must refuse a nil request")
	require.ErrorIs(t, e.ModifyFuturesTakeProfitStopLossOrder(t.Context(), &FuturesModifyTakeProfitStopLossRequest{StopLossPrice: 1}), errStopPlanOrderIDRequired, "ModifyFuturesTakeProfitStopLossOrder must refuse a request without a stop plan order ID")
	require.ErrorIs(t, e.ModifyFuturesTakeProfitStopLossOrder(t.Context(), &FuturesModifyTakeProfitStopLossRequest{StopPlanOrderID: 1}), errInvalidTakeProfitStopLoss, "ModifyFuturesTakeProfitStopLossOrder must refuse a request without a take-profit or stop-loss price")
	for name, req := range map[string]*FuturesModifyTakeProfitStopLossRequest{
		"negative take-profit price": {StopPlanOrderID: 1, TakeProfitPrice: -1},
		"negative stop-loss price":   {StopPlanOrderID: 1, StopLossPrice: -1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, newUnsentTestExchange(t).ModifyFuturesTakeProfitStopLossOrder(t.Context(), req), errInvalidTakeProfitStopLoss, "ModifyFuturesTakeProfitStopLossOrder should refuse the request")
		})
	}
	require.ErrorIs(t, e.ModifyFuturesTakeProfitStopLossOrder(t.Context(), &FuturesModifyTakeProfitStopLossRequest{StopPlanOrderID: 1, StopLossPrice: 1, ProfitTrend: 4}), errInvalidPriceType, "ModifyFuturesTakeProfitStopLossOrder must refuse an unknown take-profit price type")
	t.Run("an unknown stop-loss price type", func(t *testing.T) {
		t.Parallel()
		err := newUnsentTestExchange(t).ModifyFuturesTakeProfitStopLossOrder(t.Context(), &FuturesModifyTakeProfitStopLossRequest{StopPlanOrderID: 1, StopLossPrice: 1, LossTrend: 4})
		assert.ErrorIs(t, err, errInvalidPriceType, "ModifyFuturesTakeProfitStopLossOrder should refuse an unknown stop-loss price type")
	})

	for name, tc := range map[string]struct {
		req  *FuturesModifyTakeProfitStopLossRequest
		body string
	}{
		"a take-profit on the index price, its order ID unsent": {
			&FuturesModifyTakeProfitStopLossRequest{OrderID: 7, StopPlanOrderID: 357859177, TakeProfitPrice: 125000, ProfitTrend: FuturesPriceTypeIndex},
			`{"stopPlanOrderId":357859177,"takeProfitPrice":125000,"profitTrend":3}`,
		},
		"both prices": {
			&FuturesModifyTakeProfitStopLossRequest{StopPlanOrderID: 357859177, StopLossPrice: 95000, TakeProfitPrice: 125000, LossTrend: FuturesPriceTypeFair, ProfitTrend: FuturesPriceTypeIndex},
			`{"stopPlanOrderId":357859177,"stopLossPrice":95000,"takeProfitPrice":125000,"lossTrend":2,"profitTrend":3}`,
		},
		"a stop-loss alone":                     {&FuturesModifyTakeProfitStopLossRequest{StopPlanOrderID: 357859177, StopLossPrice: 95000}, `{"stopPlanOrderId":357859177,"stopLossPrice":95000}`},
		"a take-profit alone, priced below one": {&FuturesModifyTakeProfitStopLossRequest{StopPlanOrderID: 357859177, TakeProfitPrice: 0.19}, `{"stopPlanOrderId":357859177,"takeProfitPrice":0.19}`},
	} {
		testFuturesRequest(t, name, &futuresRoute{method: http.MethodPost, path: "private/stoporder/change_plan_price", body: tc.body}, func(ctx context.Context, ex *Exchange) error {
			return ex.ModifyFuturesTakeProfitStopLossOrder(ctx, tc.req)
		})
	}
}

func TestModifyFuturesPlanOrderTakeProfitStopLoss(t *testing.T) {
	t.Parallel()
	testRequestNames(t, &FuturesModifyPlanOrderTakeProfitStopLossRequest{Symbol: "BTC_USDT", OrderID: 1, LossTrend: 2, ProfitTrend: 3, StopLossPrice: 4, TakeProfitPrice: 5},
		`{"symbol":"BTC_USDT","orderId":1,"lossTrend":2,"profitTrend":3,"stopLossPrice":4,"takeProfitPrice":5}`)
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.ModifyFuturesPlanOrderTakeProfitStopLoss(t.Context(), &FuturesModifyPlanOrderTakeProfitStopLossRequest{Symbol: "BTC_USDT", OrderID: 739206374277809664, LossTrend: FuturesPriceTypeLatest, StopLossPrice: 95000})
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfOrdersOpen(t, ex, "plan", func(c *FuturesOpenOrderCountsResponse) uint64 { return c.PlanOrderCount })
		err := ex.ModifyFuturesPlanOrderTakeProfitStopLoss(t.Context(), &FuturesModifyPlanOrderTakeProfitStopLossRequest{
			Symbol: futuresTradablePair.String(), OrderID: 739206374277809664, LossTrend: FuturesPriceTypeLatest, StopLossPrice: 95000,
		})
		require.ErrorIs(t, err, errFuturesRequestFailed, "ModifyFuturesPlanOrderTakeProfitStopLoss must return the venue's refusal")
		assert.NoError(t, answeredOnMerits(err), "ModifyFuturesPlanOrderTakeProfitStopLoss should be refused on its merits")
	})

	require.ErrorIs(t, e.ModifyFuturesPlanOrderTakeProfitStopLoss(t.Context(), nil), common.ErrNilPointer, "ModifyFuturesPlanOrderTakeProfitStopLoss must refuse a nil request")
	require.ErrorIs(t, e.ModifyFuturesPlanOrderTakeProfitStopLoss(t.Context(), &FuturesModifyPlanOrderTakeProfitStopLossRequest{OrderID: 1}), currency.ErrSymbolStringEmpty, "ModifyFuturesPlanOrderTakeProfitStopLoss must refuse a request without a symbol")
	require.ErrorIs(t, e.ModifyFuturesPlanOrderTakeProfitStopLoss(t.Context(), &FuturesModifyPlanOrderTakeProfitStopLossRequest{Symbol: "BTC_USDT"}), order.ErrOrderIDNotSet, "ModifyFuturesPlanOrderTakeProfitStopLoss must refuse a request without an order ID")
	require.ErrorIs(t, e.ModifyFuturesPlanOrderTakeProfitStopLoss(t.Context(), &FuturesModifyPlanOrderTakeProfitStopLossRequest{Symbol: "BTC_USDT", OrderID: 1, LossTrend: 9}), errInvalidPriceType, "ModifyFuturesPlanOrderTakeProfitStopLoss must refuse an unknown stop-loss price type")
	t.Run("an unknown take-profit price type", func(t *testing.T) {
		t.Parallel()
		err := newUnsentTestExchange(t).ModifyFuturesPlanOrderTakeProfitStopLoss(t.Context(), &FuturesModifyPlanOrderTakeProfitStopLossRequest{Symbol: "BTC_USDT", OrderID: 1, ProfitTrend: 9})
		assert.ErrorIs(t, err, errInvalidPriceType, "ModifyFuturesPlanOrderTakeProfitStopLoss should refuse an unknown take-profit price type")
	})

	for name, tc := range map[string]struct {
		req  *FuturesModifyPlanOrderTakeProfitStopLossRequest
		body string
	}{
		"a stop-loss alone": {
			&FuturesModifyPlanOrderTakeProfitStopLossRequest{Symbol: "BTC_USDT", OrderID: 739206374277809664, LossTrend: FuturesPriceTypeLatest, StopLossPrice: 95000},
			`{"symbol":"BTC_USDT","orderId":739206374277809664,"lossTrend":1,"stopLossPrice":95000}`,
		},
		"a take-profit alone": {
			&FuturesModifyPlanOrderTakeProfitStopLossRequest{Symbol: "BTC_USDT", OrderID: 739206374277809664, ProfitTrend: FuturesPriceTypeLatest, TakeProfitPrice: 125000},
			`{"symbol":"BTC_USDT","orderId":739206374277809664,"profitTrend":1,"takeProfitPrice":125000}`,
		},
		"both prices": {
			&FuturesModifyPlanOrderTakeProfitStopLossRequest{Symbol: "BTC_USDT", OrderID: 739206374277809664, LossTrend: FuturesPriceTypeFair, ProfitTrend: FuturesPriceTypeIndex, StopLossPrice: 95000, TakeProfitPrice: 125000},
			`{"symbol":"BTC_USDT","orderId":739206374277809664,"lossTrend":2,"profitTrend":3,"stopLossPrice":95000,"takeProfitPrice":125000}`,
		},
	} {
		testFuturesRequest(t, name, &futuresRoute{method: http.MethodPost, path: "private/planorder/change_stop_order", body: tc.body}, func(ctx context.Context, ex *Exchange) error {
			return ex.ModifyFuturesPlanOrderTakeProfitStopLoss(ctx, tc.req)
		})
	}
}

func TestGetFuturesTakeProfitStopLossOrders(t *testing.T) {
	t.Parallel()
	testReplyNames(t, `{"lossTrend":1,"profitTrend":2,"triggerSide":3,"realityVol":4,"errorCode":5,"version":6,"takeProfitVol":7,"stopLossVol":8,"volType":9,`+
		`"takeProfitReverse":10,"stopLossReverse":11,"closeTryTimes":12,"reverseTryTimes":13,"reverseErrorCode":14,"takeProfitType":15,"takeProfitOrderPrice":16,`+
		`"stopLossType":17,"stopLossOrderPrice":18}`, FuturesTakeProfitStopLossOrderResponse{
		LossTrend: 1, ProfitTrend: 2, TriggerSide: 3, RealityVolume: 4, ErrorCode: 5, Version: 6, TakeProfitVolume: 7, StopLossVolume: 8, VolumeType: 9,
		TakeProfitReverse: 10, StopLossReverse: 11, CloseTryTimes: 12, ReverseTryTimes: 13, ReverseErrorCode: 14, TakeProfitType: 15, TakeProfitOrderPrice: 16,
		StopLossType: 17, StopLossOrderPrice: 18,
	})
	_, err := e.GetFuturesTakeProfitStopLossOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesTakeProfitStopLossOrders must refuse a nil request")
	_, err = e.GetFuturesTakeProfitStopLossOrders(t.Context(), &FuturesTakeProfitStopLossOrdersRequest{PositionType: 3})
	require.ErrorIs(t, err, errInvalidPositionType, "GetFuturesTakeProfitStopLossOrders must refuse an unknown position type")
	testPageSizeRefused(t, 100, func(ctx context.Context, ex *Exchange, size uint64) error {
		_, err := ex.GetFuturesTakeProfitStopLossOrders(ctx, &FuturesTakeProfitStopLossOrdersRequest{PageSize: size})
		return err
	})
	testFuturesWindowRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetFuturesTakeProfitStopLossOrders(ctx, &FuturesTakeProfitStopLossOrdersRequest{StartTime: start, EndTime: end})
		return err
	})
	testFuturesFilters(t, (*Exchange).GetFuturesTakeProfitStopLossOrders,
		&FuturesTakeProfitStopLossOrdersRequest{Symbol: futuresTradablePair, IsFinished: new(true), State: 4, PositionType: FuturesPositionTypeShort, StartTime: requestFieldsStart, EndTime: requestFieldsEnd, PageNumber: 3, PageSize: 10},
		"private/stoporder/list/orders", "end_time=1793577600456&is_finished=1&page_num=3&page_size=10&start_time=1793491200123&state=4&symbol=BTC_USDT&type=2")
	for name, tc := range map[string]struct {
		req   *FuturesTakeProfitStopLossOrdersRequest
		query string
	}{
		"a full page":           {&FuturesTakeProfitStopLossOrdersRequest{PageSize: futuresDefaultPageSizeLimit}, "page_num=1&page_size=100"},
		"a contract alone":      {&FuturesTakeProfitStopLossOrdersRequest{Symbol: futuresTradablePair}, "page_num=1&symbol=BTC_USDT"},
		"unfinished alone":      {&FuturesTakeProfitStopLossOrdersRequest{IsFinished: new(false)}, "is_finished=0&page_num=1"},
		"a state alone":         {&FuturesTakeProfitStopLossOrdersRequest{State: 4}, "page_num=1&state=4"},
		"a position type alone": {&FuturesTakeProfitStopLossOrdersRequest{PositionType: FuturesPositionTypeShort}, "page_num=1&type=2"},
		"longs alone":           {&FuturesTakeProfitStopLossOrdersRequest{PositionType: FuturesPositionTypeLong}, "page_num=1&type=1"},
	} {
		testFuturesRequest(t, name, &futuresRoute{method: http.MethodGet, path: "private/stoporder/list/orders", query: tc.query, data: "[]"}, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetFuturesTakeProfitStopLossOrders(ctx, tc.req)
			return err
		})
	}

	t.Run("a page number above 2^63 sent exactly", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/stoporder/list/orders",
			query:  "page_num=18446744073709551615",
			data:   "[]",
		}), liveUnavailable)
		result, err := ex.GetFuturesTakeProfitStopLossOrders(t.Context(), &FuturesTakeProfitStopLossOrdersRequest{PageNumber: math.MaxUint64})
		require.NoError(t, err, "GetFuturesTakeProfitStopLossOrders must send the page number's exact decimal")
		assert.Equal(t, []*FuturesTakeProfitStopLossOrderResponse{}, result, "GetFuturesTakeProfitStopLossOrders should decode a page past the last")
	})

	finished := false
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/stoporder/list/orders",
		query:  "is_finished=0&page_num=1&state=1&symbol=BTC_USDT&type=2",
		data: `{"pageSize":20,"totalCount":1,"totalPage":1,"currentPage":1,"resultList":[{"id":357859177,"orderId":0,"symbol":"BTC_USDT",` +
			`"positionId":"1027177055","stopLossPrice":0.0,"takeProfitPrice":0.0,"state":1,"triggerSide":0,"positionType":2,"vol":2,` +
			`"realityVol":0.0,"placeOrderId":0,"errorCode":0,"version":0,"isFinished":0,"createTime":"","updateTime":""}]}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesTakeProfitStopLossOrders(t.Context(), &FuturesTakeProfitStopLossOrdersRequest{Symbol: futuresTradablePair, IsFinished: &finished, State: 1, PositionType: FuturesPositionTypeShort})
	require.NoError(t, err, "GetFuturesTakeProfitStopLossOrders must not error")
	if !mockTests {
		assert.LessOrEqual(t, len(result), 20, "no more orders should be returned than a default page holds")
		for _, o := range result {
			require.NotNil(t, o, "each take-profit and stop-loss order must be decoded")
			assert.NotEmpty(t, o.ID, "each take-profit and stop-loss order should have an ID")
			assert.Equalf(t, futuresTradablePair.String(), o.Symbol, "take-profit and stop-loss order %s should be of the contract asked for", o.ID)
			assert.Equalf(t, uint8(1), o.State, "take-profit and stop-loss order %s should be in the state asked for", o.ID)
			assert.Equalf(t, uint8(FuturesPositionTypeShort), o.PositionType, "take-profit and stop-loss order %s should be of the position type asked for", o.ID)
			assert.Falsef(t, bool(o.IsFinished), "take-profit and stop-loss order %s should not be finished", o.ID)
			assert.Positivef(t, o.Volume, "take-profit and stop-loss order %s should be for a volume", o.ID)
		}
		return
	}
	// The position ID is sent as a string, and the order IDs of 0 and the empty times are read as unset
	exp := []*FuturesTakeProfitStopLossOrderResponse{{ID: "357859177", Symbol: "BTC_USDT", PositionID: "1027177055", State: 1, PositionType: FuturesPositionTypeShort, Volume: 2}}
	assert.Equal(t, exp, result, "GetFuturesTakeProfitStopLossOrders should decode every field")
}

func TestGetFuturesOpenTakeProfitStopLossOrders(t *testing.T) {
	t.Parallel()
	testFuturesRequest(t, "every contract", &futuresRoute{method: http.MethodGet, path: "private/stoporder/open_orders", data: `[]`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesOpenTakeProfitStopLossOrders(ctx, currency.EMPTYPAIR)
		return err
	})
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/stoporder/open_orders",
		query:  "symbol=BTC_USDT",
		data: `[{"id":357859177,"orderId":"720733527158642176","symbol":"BTC_USDT","positionId":"1027177055","lossTrend":1,` +
			`"profitTrend":1,"stopLossPrice":111325,"takeProfitPrice":113573.9,"state":3,"triggerSide":2,"positionType":1,"vol":2,` +
			`"realityVol":2,"placeOrderId":"720744238723187712","errorCode":0,"version":2,"isFinished":1,"priceProtect":0,` +
			`"profitLossVolType":"SEPARATE","takeProfitVol":2,"stopLossVol":2,"createTime":1757506663000,"updateTime":1757509217000,` +
			`"volType":1,"takeProfitReverse":2,"stopLossReverse":2,"closeTryTimes":0,"reverseTryTimes":0,"reverseErrorCode":0,"takeProfitType":0,` +
			`"profit_LOSS_VOL_TYPE_SAME":"SAME","profit_LOSS_VOL_TYPE_DIFFERENT":"SEPARATE"}]`,
	}), liveReadOnly)
	result, err := ex.GetFuturesOpenTakeProfitStopLossOrders(t.Context(), futuresTradablePair)
	require.NoError(t, err, "GetFuturesOpenTakeProfitStopLossOrders must not error")
	if !mockTests {
		for _, o := range result {
			require.NotNil(t, o, "each take-profit and stop-loss order must be decoded")
			assert.NotEmpty(t, o.ID, "each take-profit and stop-loss order should have an ID")
			assert.Equalf(t, futuresTradablePair.String(), o.Symbol, "take-profit and stop-loss order %s should be of the contract asked for", o.ID)
			assert.Containsf(t, []uint8{FuturesPositionTypeLong, FuturesPositionTypeShort}, o.PositionType, "take-profit and stop-loss order %s should be of a documented position type", o.ID)
			assert.Falsef(t, bool(o.IsFinished), "take-profit and stop-loss order %s should be open", o.ID)
			assert.Positivef(t, o.Volume, "take-profit and stop-loss order %s should be for a volume", o.ID)
		}
		return
	}
	// The example's profit_LOSS_VOL_TYPE fields name the volume types profitLossVolType takes, so they are not decoded
	exp := []*FuturesTakeProfitStopLossOrderResponse{{
		ID:                   "357859177",
		OrderID:              "720733527158642176",
		Symbol:               "BTC_USDT",
		PositionID:           "1027177055",
		LossTrend:            FuturesPriceTypeLatest,
		ProfitTrend:          FuturesPriceTypeLatest,
		StopLossPrice:        111325,
		TakeProfitPrice:      113573.9,
		State:                3,
		TriggerSide:          2,
		PositionType:         FuturesPositionTypeLong,
		Volume:               2,
		RealityVolume:        2,
		PlaceOrderID:         "720744238723187712",
		IsFinished:           true,
		Version:              2,
		ProfitLossVolumeType: "SEPARATE",
		TakeProfitVolume:     2,
		StopLossVolume:       2,
		VolumeType:           1,
		TakeProfitReverse:    2,
		StopLossReverse:      2,
		CreateTime:           types.Time(time.UnixMilli(1757506663000)),
		UpdateTime:           types.Time(time.UnixMilli(1757509217000)),
	}}
	assert.Equal(t, exp, result, "GetFuturesOpenTakeProfitStopLossOrders should decode every field")

	t.Run("price protection sent as 1", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/stoporder/open_orders",
			query:  "symbol=BTC_USDT",
			data:   `[{"id":357859177,"priceProtect":1}]`,
		}), liveUnavailable)
		result, err := ex.GetFuturesOpenTakeProfitStopLossOrders(t.Context(), futuresTradablePair)
		require.NoError(t, err, "GetFuturesOpenTakeProfitStopLossOrders must not error")
		assert.Equal(t, []*FuturesTakeProfitStopLossOrderResponse{{ID: "357859177", PriceProtect: true}}, result, "GetFuturesOpenTakeProfitStopLossOrders should decode a priceProtect of 1 as true")
	})
}

func TestValidateTrailing(t *testing.T) {
	t.Parallel()
	require.NoError(t, validateTrailing(FuturesPriceTypeLatest, FuturesCallbackPercentage, 0.02), "a percentage callback must be valid")
	assert.ErrorIs(t, validateTrailing(0, FuturesCallbackPercentage, 0.02), errInvalidPriceType, "validateTrailing should refuse a request without a price type")
	assert.ErrorIs(t, validateTrailing(FuturesPriceTypeLatest, 3, 0.02), errInvalidCallbackType, "validateTrailing should refuse an unknown callback type")
	assert.ErrorIs(t, validateTrailing(FuturesPriceTypeLatest, FuturesCallbackAbsolute, 0), limits.ErrPriceBelowMin, "validateTrailing should refuse a callback of 0")
	t.Run("negative callback", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, validateTrailing(FuturesPriceTypeLatest, FuturesCallbackAbsolute, -1), limits.ErrPriceBelowMin, "validateTrailing should refuse a negative callback")
	})
}

func TestPlaceFuturesTrailingOrder(t *testing.T) {
	t.Parallel()
	testRequestNames(t, &FuturesTrailingOrderRequest{
		Symbol: "BTC_USDT", Leverage: 1, Side: 2, Volume: 3, OpenType: 4, Trend: 5, ActivePrice: 6, BackType: 7, BackValue: 8, PositionMode: 9, ReduceOnly: true,
	}, `{"symbol":"BTC_USDT","leverage":1,"side":2,"vol":3,"openType":4,"trend":5,"activePrice":6,"backType":7,"backValue":8,"positionMode":9,"reduceOnly":true}`)
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		positions, err := ex.GetFuturesOpenPositions(t.Context(), futuresTradablePair, "")
		require.NoError(t, err, "GetFuturesOpenPositions must not error")
		if len(positions) > 0 {
			t.Skip("the account holds BTC_USDT positions, which this would trade")
		}
		mode, err := ex.GetFuturesPositionMode(t.Context())
		require.NoError(t, err, "GetFuturesPositionMode must not error")
		openType, leverage := liveLongLeverage(t, ex)
		ctx := context.WithoutCancel(t.Context())
		// A close of a long the account doesn't hold, reduce-only in one-way mode, where a sell would open a short
		result, err := ex.PlaceFuturesTrailingOrder(t.Context(), &FuturesTrailingOrderRequest{
			Symbol:       futuresTradablePair.String(),
			Leverage:     leverage,
			Side:         FuturesSideCloseLong,
			Volume:       1,
			OpenType:     openType,
			Trend:        FuturesPriceTypeLatest,
			BackType:     FuturesCallbackPercentage,
			BackValue:    0.02,
			PositionMode: mode,
			ReduceOnly:   mode == FuturesPositionModeOneWay,
		})
		require.NoError(t, answeredOnMerits(err), "PlaceFuturesTrailingOrder must be answered on its merits")
		if err != nil || result == "" {
			return
		}
		id, err := parseFuturesOrderID(result.String())
		require.NoError(t, err, "the placed trailing order must have a valid ID")
		t.Cleanup(func() {
			assert.NoError(t, answeredOnMerits(ex.CancelFuturesTrailingOrder(ctx, futuresTradablePair, id)), "CancelFuturesTrailingOrder should be answered on its merits")
		})
	})

	valid := func() *FuturesTrailingOrderRequest {
		return &FuturesTrailingOrderRequest{
			Symbol: "DOGE_USDT", Leverage: 2, Side: FuturesSideOpenLong, Volume: 100, OpenType: FuturesOpenTypeIsolated,
			Trend: FuturesPriceTypeLatest, BackType: FuturesCallbackPercentage, BackValue: 0.02, PositionMode: FuturesPositionModeHedge,
		}
	}
	_, err := e.PlaceFuturesTrailingOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "PlaceFuturesTrailingOrder must refuse a nil request")
	for name, tc := range map[string]struct {
		change func(*FuturesTrailingOrderRequest)
		err    error
	}{
		"no symbol":       {func(o *FuturesTrailingOrderRequest) { o.Symbol = "" }, currency.ErrSymbolStringEmpty},
		"no leverage":     {func(o *FuturesTrailingOrderRequest) { o.Leverage = 0 }, errInvalidLeverage},
		"no side":         {func(o *FuturesTrailingOrderRequest) { o.Side = 0 }, errInvalidOrderSide},
		"no volume":       {func(o *FuturesTrailingOrderRequest) { o.Volume = 0 }, limits.ErrAmountBelowMin},
		"negative volume": {func(o *FuturesTrailingOrderRequest) { o.Volume = -1 }, limits.ErrAmountBelowMin},
		"no open type":    {func(o *FuturesTrailingOrderRequest) { o.OpenType = 0 }, errInvalidOpenType},
		"open type 3":     {func(o *FuturesTrailingOrderRequest) { o.OpenType = 3 }, errInvalidOpenType},
		"no mode":         {func(o *FuturesTrailingOrderRequest) { o.PositionMode = 0 }, errInvalidPositionMode},
		"no callback":     {func(o *FuturesTrailingOrderRequest) { o.BackType = 0 }, errInvalidCallbackType},
		"no price type":   {func(o *FuturesTrailingOrderRequest) { o.Trend = 0 }, errInvalidPriceType},
		"no callback gap": {func(o *FuturesTrailingOrderRequest) { o.BackValue = 0 }, limits.ErrPriceBelowMin},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := valid()
			tc.change(o)
			_, err := newUnsentTestExchange(t).PlaceFuturesTrailingOrder(t.Context(), o)
			assert.ErrorIsf(t, err, tc.err, "a trailing order with %s should be refused", name)
		})
	}

	testFuturesRequest(t, "at 1x leverage", &futuresRoute{
		method: http.MethodPost, path: "private/trackorder/place", data: `"739218627261666816"`,
		body: `{"symbol":"DOGE_USDT","leverage":1,"side":1,"vol":100,"openType":1,"trend":1,"backType":1,"backValue":0.02,"positionMode":1}`,
	}, func(ctx context.Context, ex *Exchange) error {
		o := valid()
		o.Leverage = 1
		_, err := ex.PlaceFuturesTrailingOrder(ctx, o)
		return err
	})
	for name, tc := range map[string]struct {
		change func(*FuturesTrailingOrderRequest)
		sent   string
	}{
		"an opening order in a hedge-mode account": {func(*FuturesTrailingOrderRequest) {}, `"side":1,"positionMode":1`},
		"an opening order in a one-way account":    {func(o *FuturesTrailingOrderRequest) { o.PositionMode = FuturesPositionModeOneWay }, `"side":1,"positionMode":2`},
		"a reduce-only close in a one-way account": {
			func(o *FuturesTrailingOrderRequest) {
				o.Side, o.PositionMode, o.ReduceOnly = FuturesSideCloseLong, FuturesPositionModeOneWay, true
			}, `"side":4,"positionMode":2,"reduceOnly":true`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodPost,
				path:   "private/trackorder/place",
				body:   `{"symbol":"DOGE_USDT","leverage":2,"vol":100,"openType":1,"trend":1,"backType":1,"backValue":0.02,` + tc.sent + `}`,
				data:   `"739218627261666816"`,
			}), liveUnavailable)
			o := valid()
			tc.change(o)
			result, err := ex.PlaceFuturesTrailingOrder(t.Context(), o)
			require.NoError(t, err, "PlaceFuturesTrailingOrder must not error")
			assert.Equal(t, FuturesID("739218627261666816"), result, "the trailing order's ID should be returned")
		})
	}
}

func TestCancelFuturesTrailingOrder(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.CancelFuturesTrailingOrder(t.Context(), currency.NewPairWithDelimiter("DOGE", "USDT", currency.UnderscoreDelimiter), 739628779353703936)
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		err := ex.CancelFuturesTrailingOrder(t.Context(), currency.NewPairWithDelimiter("DOGE", "USDT", currency.UnderscoreDelimiter), 739628779353703936)
		require.ErrorIs(t, err, errFuturesRequestFailed, "CancelFuturesTrailingOrder must return the venue's refusal")
		assert.NoError(t, answeredOnMerits(err), "CancelFuturesTrailingOrder should be refused on its merits")
	})

	require.ErrorIs(t, e.CancelFuturesTrailingOrder(t.Context(), futuresTradablePair, 0), errTrailingOrderIDRequired, "CancelFuturesTrailingOrder must refuse a request without a trailing order ID")

	testFuturesRequest(t, "one trailing order", &futuresRoute{
		method: http.MethodPost, path: "private/trackorder/cancel", body: `{"symbol":"DOGE_USDT","trackOrderId":739628779353703936}`,
	}, func(ctx context.Context, ex *Exchange) error {
		return ex.CancelFuturesTrailingOrder(ctx, currency.NewPairWithDelimiter("DOGE", "USDT", currency.UnderscoreDelimiter), 739628779353703936)
	})
	testFuturesRequest(t, "a trailing order ID of 1", &futuresRoute{
		method: http.MethodPost, path: "private/trackorder/cancel", body: `{"symbol":"BTC_USDT","trackOrderId":1}`,
	}, func(ctx context.Context, ex *Exchange) error {
		return ex.CancelFuturesTrailingOrder(ctx, futuresTradablePair, 1)
	})
}

func TestModifyFuturesTrailingOrder(t *testing.T) {
	t.Parallel()
	testRequestNames(t, &FuturesModifyTrailingOrderRequest{Symbol: "BTC_USDT", TrackOrderID: 1, Trend: 2, ActivePrice: 3, BackType: 4, BackValue: 5, Volume: 6},
		`{"symbol":"BTC_USDT","trackOrderId":1,"trend":2,"activePrice":3,"backType":4,"backValue":5,"vol":6}`)
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.ModifyFuturesTrailingOrder(t.Context(), &FuturesModifyTrailingOrderRequest{Symbol: "DOGE_USDT", TrackOrderID: 739628779353703936, Trend: FuturesPriceTypeFair, ActivePrice: 0.19, BackType: FuturesCallbackAbsolute, BackValue: 0.001, Volume: 50})
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfOrdersOpen(t, ex, "trailing", func(c *FuturesOpenOrderCountsResponse) uint64 { return c.TrackOrderCount })
		err := ex.ModifyFuturesTrailingOrder(t.Context(), &FuturesModifyTrailingOrderRequest{
			Symbol: "DOGE_USDT", TrackOrderID: 739628779353703936, Trend: FuturesPriceTypeFair, ActivePrice: 0.19, BackType: FuturesCallbackAbsolute, BackValue: 0.001, Volume: 50,
		})
		require.ErrorIs(t, err, errFuturesRequestFailed, "ModifyFuturesTrailingOrder must return the venue's refusal")
		assert.NoError(t, answeredOnMerits(err), "ModifyFuturesTrailingOrder should be refused on its merits")
	})

	require.ErrorIs(t, e.ModifyFuturesTrailingOrder(t.Context(), nil), common.ErrNilPointer, "ModifyFuturesTrailingOrder must refuse a nil request")
	require.ErrorIs(t, e.ModifyFuturesTrailingOrder(t.Context(), &FuturesModifyTrailingOrderRequest{TrackOrderID: 1}), currency.ErrSymbolStringEmpty, "ModifyFuturesTrailingOrder must refuse a request without a symbol")
	require.ErrorIs(t, e.ModifyFuturesTrailingOrder(t.Context(), &FuturesModifyTrailingOrderRequest{Symbol: "DOGE_USDT"}), errTrailingOrderIDRequired, "ModifyFuturesTrailingOrder must refuse a request without a trailing order ID")
	require.ErrorIs(t, e.ModifyFuturesTrailingOrder(t.Context(), &FuturesModifyTrailingOrderRequest{Symbol: "DOGE_USDT", TrackOrderID: 1}), limits.ErrAmountBelowMin, "ModifyFuturesTrailingOrder must refuse a request without a volume")
	t.Run("negative volume", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, newUnsentTestExchange(t).ModifyFuturesTrailingOrder(t.Context(), &FuturesModifyTrailingOrderRequest{Symbol: "DOGE_USDT", TrackOrderID: 1, Volume: -1}), limits.ErrAmountBelowMin, "ModifyFuturesTrailingOrder should refuse a negative volume")
	})
	require.ErrorIs(t, e.ModifyFuturesTrailingOrder(t.Context(), &FuturesModifyTrailingOrderRequest{Symbol: "DOGE_USDT", TrackOrderID: 1, Volume: 1}), errInvalidPriceType, "ModifyFuturesTrailingOrder must refuse a request without a price type")
	t.Run("missing callback type with a valid price type", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, e.ModifyFuturesTrailingOrder(t.Context(), &FuturesModifyTrailingOrderRequest{Symbol: "DOGE_USDT", TrackOrderID: 1, Volume: 1, Trend: FuturesPriceTypeIndex}), errInvalidCallbackType, "ModifyFuturesTrailingOrder must refuse a request without a callback type")
	})
	t.Run("missing callback value", func(t *testing.T) {
		t.Parallel()
		err := newUnsentTestExchange(t).ModifyFuturesTrailingOrder(t.Context(), &FuturesModifyTrailingOrderRequest{
			Symbol: "DOGE_USDT", TrackOrderID: 1, Trend: FuturesPriceTypeFair, ActivePrice: 0.19, BackType: FuturesCallbackAbsolute, Volume: 50,
		})
		assert.ErrorIs(t, err, limits.ErrPriceBelowMin, "ModifyFuturesTrailingOrder should refuse a request without a callback value")
	})

	for name, tc := range map[string]struct {
		req  *FuturesModifyTrailingOrderRequest
		body string
	}{
		"percentage callback on the index price": {
			&FuturesModifyTrailingOrderRequest{Symbol: "DOGE_USDT", TrackOrderID: 1, Trend: FuturesPriceTypeIndex, BackType: FuturesCallbackPercentage, BackValue: 0.02, Volume: 50},
			`{"symbol":"DOGE_USDT","trackOrderId":1,"trend":3,"backType":1,"backValue":0.02,"vol":50}`,
		},
		"absolute callback on the fair price, from an activation price": {
			&FuturesModifyTrailingOrderRequest{Symbol: "DOGE_USDT", TrackOrderID: 739628779353703936, Trend: FuturesPriceTypeFair, ActivePrice: 0.19, BackType: FuturesCallbackAbsolute, BackValue: 0.001, Volume: 50},
			`{"symbol":"DOGE_USDT","trackOrderId":739628779353703936,"trend":2,"activePrice":0.19,"backType":2,"backValue":0.001,"vol":50}`,
		},
	} {
		testFuturesRequest(t, name, &futuresRoute{method: http.MethodPost, path: "private/trackorder/change_order", body: tc.body}, func(ctx context.Context, ex *Exchange) error {
			return ex.ModifyFuturesTrailingOrder(ctx, tc.req)
		})
	}
}

func TestGetFuturesTrailingOrders(t *testing.T) {
	t.Parallel()
	testReplyNames(t, `{"side":1,"openType":2,"trend":3,"activePrice":4,"backType":5,"triggerType":6,"orderId":"7","errorCode":8,"state":9,"positionMode":10,`+
		`"reduceOnly":true,"createTime":1761888808839,"updateTime":1761888808840}`, FuturesTrailingOrderResponse{
		Side: 1, OpenType: 2, Trend: 3, ActivePrice: 4, BackType: 5, TriggerType: 6, OrderID: "7", ErrorCode: 8, State: 9, PositionMode: 10, ReduceOnly: true,
		CreateTime: types.Time(time.UnixMilli(1761888808839)), UpdateTime: types.Time(time.UnixMilli(1761888808840)),
	})
	_, err := e.GetFuturesTrailingOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesTrailingOrders must refuse a nil request")
	_, err = e.GetFuturesTrailingOrders(t.Context(), &FuturesTrailingOrdersRequest{})
	require.ErrorIs(t, err, errOrderStatesRequired, "GetFuturesTrailingOrders must refuse a request without order states")
	_, err = e.GetFuturesTrailingOrders(t.Context(), &FuturesTrailingOrdersRequest{States: []uint8{0}, Side: 7})
	require.ErrorIs(t, err, errInvalidOrderSide, "GetFuturesTrailingOrders must refuse an unknown side")
	testFuturesWindowRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetFuturesTrailingOrders(ctx, &FuturesTrailingOrdersRequest{States: []uint8{0}, StartTime: start, EndTime: end})
		return err
	})
	testFuturesFilters(t, (*Exchange).GetFuturesTrailingOrders,
		&FuturesTrailingOrdersRequest{Symbol: futuresTradablePair, States: []uint8{0, 1}, Side: FuturesSideCloseShort, StartTime: requestFieldsStart, EndTime: requestFieldsEnd, PageIndex: 3, PageSize: 10},
		"private/trackorder/list/orders", "end_time=1793577600456&pageIndex=3&pageSize=10&side=2&start_time=1793491200123&states=0%2C1&symbol=BTC_USDT")

	t.Run("a page index and size above 2^63 sent exactly", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/trackorder/list/orders",
			query:  "pageIndex=18446744073709551615&pageSize=18446744073709551615&states=0",
			data:   "[]",
		}), liveUnavailable)
		result, err := ex.GetFuturesTrailingOrders(t.Context(), &FuturesTrailingOrdersRequest{States: []uint8{0}, PageIndex: math.MaxUint64, PageSize: math.MaxUint64})
		require.NoError(t, err, "GetFuturesTrailingOrders must send the page index and size's exact decimals")
		assert.Equal(t, []*FuturesTrailingOrderResponse{}, result, "GetFuturesTrailingOrders should decode a page past the last")
	})

	for name, tc := range map[string]struct {
		req   FuturesTrailingOrdersRequest
		query string
	}{
		"without a page index or size": {FuturesTrailingOrdersRequest{}, "states=0"},
		"of a contract":                {FuturesTrailingOrdersRequest{Symbol: futuresTradablePair}, "states=0&symbol=BTC_USDT"},
		"closes of longs":              {FuturesTrailingOrdersRequest{Side: FuturesSideCloseLong}, "side=4&states=0"},
		"opens of longs":               {FuturesTrailingOrdersRequest{Side: FuturesSideOpenLong}, "side=1&states=0"},
		"with a page index alone":      {FuturesTrailingOrdersRequest{PageIndex: 2}, "pageIndex=2&states=0"},
		"with a page size alone":       {FuturesTrailingOrdersRequest{PageSize: 10}, "pageSize=10&states=0"},
		"with a page size of 1":        {FuturesTrailingOrdersRequest{PageSize: 1}, "pageSize=1&states=0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/trackorder/list/orders", query: tc.query, data: `[{"id":"739628779353703936"}]`}), liveUnavailable)
			tc.req.States = []uint8{0}
			result, err := ex.GetFuturesTrailingOrders(t.Context(), &tc.req)
			require.NoError(t, err, "GetFuturesTrailingOrders must not error")
			assert.Equal(t, []*FuturesTrailingOrderResponse{{ID: "739628779353703936"}}, result, "the order listed should be returned")
		})
	}

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/trackorder/list/orders",
		query:  "pageIndex=1&pageSize=10&states=0%2C1",
		data: `[{"id":"739628779353703936","symbol":"DOGE_USDT","leverage":2,"side":1,"vol":100,"openType":1,"trend":1,` +
			`"activePrice":0,"markPrice":0.18657,"backType":1,"backValue":0.02,"triggerPrice":0.1903,"orderId":0,"errorCode":0,` +
			`"state":1,"createTime":1762011642623,"updateTime":1762011642623,"positionMode":1,"reduceOnly":false,"triggerType":1}]`,
	}), liveReadOnly)
	result, err := ex.GetFuturesTrailingOrders(t.Context(), &FuturesTrailingOrdersRequest{States: []uint8{0, 1}, PageIndex: 1, PageSize: 10})
	require.NoError(t, err, "GetFuturesTrailingOrders must not error")
	if !mockTests {
		assert.LessOrEqual(t, len(result), 10, "no more trailing orders should be returned than the page size asked for")
		for _, o := range result {
			require.NotNil(t, o, "each trailing order must be decoded")
			assert.NotEmpty(t, o.ID, "each trailing order should have an ID")
			assert.NotEmptyf(t, o.Symbol, "trailing order %s should name its contract", o.ID)
			assert.Containsf(t, []uint8{0, 1}, o.State, "trailing order %s should be in a state asked for", o.ID)
			assert.Containsf(t, futuresDocumentedSides, o.Side, "trailing order %s should be on a documented side", o.ID)
			assert.Containsf(t, []uint8{FuturesOpenTypeIsolated, FuturesOpenTypeCross}, o.OpenType, "trailing order %s should be isolated or cross", o.ID)
			assert.Containsf(t, []uint8{FuturesPriceTypeLatest, FuturesPriceTypeFair, FuturesPriceTypeIndex}, o.Trend, "trailing order %s should trail a documented price", o.ID)
			assert.Containsf(t, []uint8{FuturesCallbackPercentage, FuturesCallbackAbsolute}, o.BackType, "trailing order %s should have a documented callback", o.ID)
			assert.Positivef(t, o.BackValue, "trailing order %s should have a callback", o.ID)
			assert.Positivef(t, o.Volume, "trailing order %s should be for a volume", o.ID)
			assert.Falsef(t, o.CreateTime.Time().After(time.Now()), "trailing order %s should not be made in the future", o.ID)
		}
		return
	}
	// An untriggered order carries no placed order
	exp := []*FuturesTrailingOrderResponse{{
		ID:           "739628779353703936",
		Symbol:       "DOGE_USDT",
		Leverage:     2,
		Side:         FuturesSideOpenLong,
		Volume:       100,
		OpenType:     FuturesOpenTypeIsolated,
		Trend:        FuturesPriceTypeLatest,
		MarkPrice:    0.18657,
		BackType:     FuturesCallbackPercentage,
		BackValue:    0.02,
		TriggerPrice: 0.1903,
		TriggerType:  FuturesTriggerGreaterOrEqual,
		State:        1,
		PositionMode: FuturesPositionModeHedge,
		CreateTime:   types.Time(time.UnixMilli(1762011642623)),
		UpdateTime:   types.Time(time.UnixMilli(1762011642623)),
	}}
	assert.Equal(t, exp, result, "GetFuturesTrailingOrders should decode every field")
}
