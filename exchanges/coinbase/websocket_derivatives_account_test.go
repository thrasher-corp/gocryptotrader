package coinbase

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
)

var testSOLUSDCPerpetual = currency.NewPairWithDelimiter("SOL", "USDC-PERPETUAL", currency.UnderscoreDelimiter)

func TestWebsocketHandleDerivativesAccount(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	ex.Features.Enabled.FillsFeed = true
	ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
	conn, err := ex.Websocket.CreateTestConnection(derivativesPrivateConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	require.Empty(t, replayDerivativesFixture(t, ex, conn, "wsDerivativesAccount.jsonl"), "replaying the gateway's account fixture must not error")

	var gotOrders [][]order.Detail
	var gotFills [][]fill.Data
	relays := map[string]any{}
	for {
		var p any
		select {
		case payload := <-ex.Websocket.DataHandler.C:
			p = payload.Data
		default:
		}
		if p == nil {
			break
		}
		switch v := p.(type) {
		case []order.Detail:
			gotOrders = append(gotOrders, v)
		case []fill.Data:
			gotFills = append(gotFills, v)
		case *DerivativesAccountSummary:
			relays["portfolio"] = v
		case *DerivativesWebsocketUserChanges:
			relays["changes"] = v
		case *DerivativesAccessLogEntry:
			relays["access log"] = v
		case *DerivativesWebsocketUserLock:
			relays["lock"] = v
		case *DerivativesWebsocketPositionLock:
			relays["position lock"] = v
		case *DerivativesWebsocketIsolatedPortfolio:
			relays["isolated portfolio"] = v
		case *DerivativesWebsocketUserLiquidation:
			relays["isolated liquidation"] = v
		case *DerivativesWebsocketTrailingTriggerPrices:
			relays["trailing trigger prices"] = v
		}
	}

	expOrders := [][]order.Detail{
		{{
			Exchange: ex.Name, OrderID: "USDC-1234567", ClientOrderID: "gct-1", Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures,
			Side: order.Buy, Type: order.Limit, Status: order.Open, TimeInForce: order.GoodTillCancel | order.PostOnly, Price: 80000, Amount: 0.01,
			RemainingAmount: 0.01, MarginType: margin.Multi, Date: time.UnixMilli(1792374000000), LastUpdated: time.UnixMilli(1792374000000),
		}},
		{{
			Exchange: ex.Name, OrderID: "7654321", Pair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, Side: order.Sell, Type: order.Market,
			Status: order.PartiallyFilledCancelled, TimeInForce: order.ImmediateOrCancel, ReduceOnly: true, Price: 82000, Amount: 100,
			ExecutedAmount: 40, RemainingAmount: 60, AverageExecutedPrice: 82400.5, MarginType: margin.Multi, Date: time.UnixMilli(1792374001000),
			LastUpdated: time.UnixMilli(1792374002000),
		}},
		// An isolated subaccount's order arrives alone, and without its type as the docs show it
		{{
			Exchange: ex.Name, OrderID: "12345678", Pair: testSOLUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Side: order.Buy,
			Status: order.Open, Price: 100, Amount: 10, RemainingAmount: 10, MarginType: margin.Isolated,
		}},
	}
	assert.Equal(t, expOrders, gotOrders, "the order notifications should be relayed as order details")
	expFills := [][]fill.Data{
		{{
			ID: "USDC-80635730", TradeID: "USDC-80635730", Timestamp: time.UnixMilli(1792374003000), Exchange: ex.Name, AssetType: asset.USDCMarginedFutures,
			CurrencyPair: testUSDCPerpetual, Side: order.Buy, OrderID: "USDC-1234567", ClientOrderID: "gct-1", Price: 80000, Amount: 0.004,
		}},
		{{
			ID: "T-998811", TradeID: "T-998811", Timestamp: time.UnixMilli(1787109600000), Exchange: ex.Name, AssetType: asset.USDCMarginedFutures,
			CurrencyPair: testSOLUSDCPerpetual, Side: order.Buy, OrderID: "12345678", Price: 100, Amount: 10,
		}},
	}
	assert.Equal(t, expFills, gotFills, "the trade notifications should be relayed as fills")

	trailing := DerivativesWebsocketTrailingTriggerPrices{"eth-usdt-buy-98765": 3450.75}
	expRelays := map[string]any{
		"portfolio": &DerivativesAccountSummary{
			Currency: currency.USDC, Balance: 2000, Equity: 2001.25, MarginBalance: 2001.25, AvailableFunds: 1960.5, AvailableWithdrawalFunds: 1950.25,
			InitialMargin: 40.75, MaintenanceMargin: 20.4, TotalProfitLoss: 1.25, SessionUnrealisedProfitLoss: 1.25, MarginModel: "cross_sm",
		},
		"changes": &DerivativesWebsocketUserChanges{
			InstrumentName: "BTC-PERPETUAL",
			Orders: []DerivativesOrderResponse{{
				OrderID: "7654321", OrderState: DerivativesOrderStateCancelled, OrderType: DerivativesOrderTypeMarket, TimeInForce: DerivativesTimeInForceImmediateOrCancel,
				InstrumentName: "BTC-PERPETUAL", CreationTimestamp: testMarketDataMilli(1792374001000), LastUpdateTimestamp: testMarketDataMilli(1792374002000),
				Direction: DerivativesDirectionSell, Price: DerivativesOrderPrice{Value: 82000}, ReduceOnly: true, Amount: 100, FilledAmount: 40, AveragePrice: 82400.5,
			}},
			Trades: []DerivativesUserTradeResponse{{
				TradeID: "453630200", TradeSequence: 307194900, InstrumentName: "BTC-PERPETUAL", Timestamp: testMarketDataMilli(1792374001500), OrderType: "market",
				OrderID: "7654321", Direction: DerivativesDirectionSell, IndexPrice: 82380.1, Price: 82400.5, MarkPrice: 82390.4, Amount: 40, Liquidity: "T",
				Fee: 0.00000024, FeeCurrency: currency.BTC, State: DerivativesOrderStateCancelled,
			}},
			Positions: []DerivativesPositionResponse{{
				InstrumentName: "BTC-PERPETUAL", Kind: DerivativesKindFuture, Direction: DerivativesDirectionSell, Size: -40, SizeCurrency: -0.000485,
				AveragePrice: 82400.5, MarkPrice: 82390.4, IndexPrice: 82380.1, Delta: -0.000485, InitialMargin: 0.0000097, MaintenanceMargin: 0.0000049,
				Leverage: 50, TotalProfitLoss: 0.00000006,
			}},
		},
		"access log":         &DerivativesAccessLogEntry{ID: 45, Timestamp: testMarketDataMilli(1792374004000), IP: "203.0.113.7", Country: "Australia", City: "Sydney", Log: "success"},
		"lock":               &DerivativesWebsocketUserLock{Currency: currency.USDC, Locked: true},
		"position lock":      &DerivativesWebsocketPositionLock{Locked: true},
		"isolated portfolio": &DerivativesWebsocketIsolatedPortfolio{Currency: currency.USDC, Equity: 50, MarginBalance: 50, AvailableFunds: 40, InitialMargin: 10, MaintenanceMargin: 5, MainUserID: 1000, UserID: 123456},
		"isolated liquidation": &DerivativesWebsocketUserLiquidation{
			State: "liquidation_started", UserID: 123456, Isolated: true, Currency: currency.USDC, MarginBalance: 50, MaintenanceMargin: 45,
			InitialMargin: 60, CloseOutMargin: 30, Equity: 50, Timestamp: testMarketDataMilli(1792374005000),
		},
		"trailing trigger prices": &trailing,
	}
	assert.Equal(t, expRelays, relays, "every other account notification should be relayed decoded")

	t.Run("errors for notifications it cannot convert", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.Features.Enabled.FillsFeed = true
		ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
		conn, err := ex.Websocket.CreateTestConnection(derivativesPrivateConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		// The cases share ex and conn, so they run one at a time
		for name, tc := range map[string]struct {
			message string
			err     error
		}{
			"orders data":      {`{"method":"subscription","params":{"channel":"user.orders.BTC-PERPETUAL.100ms","data":"x"}}`, errDerivativesMalformedNotification},
			"order list":       {`{"method":"subscription","params":{"channel":"user.orders.BTC-PERPETUAL.100ms","data":[1]}}`, errDerivativesMalformedNotification},
			"order":            {`{"method":"subscription","params":{"channel":"user.orders.BTC-PERPETUAL.raw","data":{"amount":"x"}}}`, errDerivativesMalformedNotification},
			"order instrument": {`{"method":"subscription","params":{"channel":"user.orders.BTC-PERPETUAL.raw","data":{"instrument_name":"BTC-26DEC26"}}}`, errDerivativesUnknownInstrument},
			"order direction":  {`{"method":"subscription","params":{"channel":"user.orders.BTC-PERPETUAL.raw","data":{"instrument_name":"BTC-PERPETUAL","direction":"hold"}}}`, order.ErrSideIsInvalid},
			"order type":       {`{"method":"subscription","params":{"channel":"user.orders.BTC-PERPETUAL.raw","data":{"instrument_name":"BTC-PERPETUAL","direction":"buy","order_type":"iceberg"}}}`, order.ErrUnrecognisedOrderType},
			"order state":      {`{"method":"subscription","params":{"channel":"user.orders.BTC-PERPETUAL.raw","data":{"instrument_name":"BTC-PERPETUAL","direction":"buy","order_type":"limit","order_state":"lost"}}}`, errDerivativesUnknownOrderState},
			"order tif":        {`{"method":"subscription","params":{"channel":"user.orders.BTC-PERPETUAL.raw","data":{"instrument_name":"BTC-PERPETUAL","direction":"buy","order_type":"limit","order_state":"open","time_in_force":"forever"}}}`, order.ErrInvalidTimeInForce},
			"trades data":      {`{"method":"subscription","params":{"channel":"user.trades.BTC-PERPETUAL.100ms","data":{}}}`, errDerivativesMalformedNotification},
			"trade instrument": {`{"method":"subscription","params":{"channel":"user.trades.BTC-PERPETUAL.100ms","data":[{"instrument_name":"BTC-26DEC26"}]}}`, errDerivativesUnknownInstrument},
			"trade direction":  {`{"method":"subscription","params":{"channel":"user.trades.BTC-PERPETUAL.100ms","data":[{"instrument_name":"BTC-PERPETUAL","direction":"hold"}]}}`, order.ErrSideIsInvalid},
		} {
			t.Run(name, func(t *testing.T) {
				assert.ErrorIsf(t, ex.wsHandleDerivatives(t.Context(), conn, []byte(tc.message)), tc.err, "wsHandleDerivatives should error for a bad %s", name)
			})
		}
		assert.Empty(t, relayed[[]order.Detail](ex), "nothing should be relayed for orders that cannot be converted")

		ex.Features.Enabled.FillsFeed = false
		assert.NoError(t, ex.wsHandleDerivatives(t.Context(), conn, []byte(`{"method":"subscription","params":{"channel":"user.trades.BTC-PERPETUAL.100ms","data":[{"instrument_name":"BTC-26DEC26"}]}}`)), "trades should be ignored with the fills feed off")
	})
}

func TestWebsocketHandleDerivativesOrders(t *testing.T) {
	t.Parallel()
	const (
		channel = "user.orders.BTC-PERPETUAL.raw"
		first   = `{"order_id":"1","instrument_name":"BTC-PERPETUAL","direction":"buy","order_type":"limit","order_state":"open","amount":10}`
		second  = `{"order_id":"2","instrument_name":"BTC-PERPETUAL","direction":"sell","order_type":"market","order_state":"filled","amount":20,"filled_amount":20}`
		unknown = `{"order_id":"3","instrument_name":"BTC-26DEC26"}`
	)
	exp := func(ex *Exchange) []order.Detail {
		return []order.Detail{
			{Exchange: ex.Name, OrderID: "1", Pair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Limit, Status: order.Open, MarginType: margin.Multi, Amount: 10, RemainingAmount: 10},
			{Exchange: ex.Name, OrderID: "2", Pair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, Side: order.Sell, Type: order.Market, Status: order.Filled, MarginType: margin.Multi, Amount: 20, ExecutedAmount: 20},
		}
	}
	for _, tc := range []struct {
		name string
		data string
		// orders is how many of exp's orders the notification relays
		orders int
		err    error
	}{
		{name: "an order sent alone", data: first, orders: 1},
		{name: "a list of orders", data: " [" + first + "," + second + "]", orders: 2},
		{name: "an empty list", data: `[]`},
		{name: "an order it cannot convert", data: unknown, err: errDerivativesUnknownInstrument},
		{name: "an order it cannot convert among others", data: `[` + first + `,` + unknown + `,` + second + `]`, orders: 2, err: errDerivativesUnknownInstrument},
		{name: "data of another shape", data: `"x"`, err: errDerivativesMalformedNotification},
		{name: "a malformed list", data: `[1]`, err: errDerivativesMalformedNotification},
		{name: "a malformed order", data: `{"amount":"x"}`, err: errDerivativesMalformedNotification},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			require.ErrorIsf(t, ex.wsHandleDerivativesOrders(t.Context(), testDerivativesNotification(channel, tc.data)), tc.err, "wsHandleDerivativesOrders must report only what it cannot convert for %s", tc.name)
			var relays []any
			if tc.orders != 0 {
				relays = []any{exp(ex)[:tc.orders]}
			}
			assert.Equalf(t, relays, relayed[any](ex), "wsHandleDerivativesOrders should relay the orders it converts together for %s", tc.name)
		})
	}
	t.Run("orders it cannot relay", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		fillDataHandler(t, ex)
		assert.ErrorContains(t, ex.wsHandleDerivativesOrders(t.Context(), testDerivativesNotification(channel, first)), "channel buffer is full", "wsHandleDerivativesOrders should report orders it cannot relay")
	})
	t.Run("every order it cannot convert or relay", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		notification := testDerivativesNotification(channel, `[`+unknown+`,{"order_id":"4","instrument_name":"BTC-PERPETUAL","direction":"hold"},`+first+`]`)
		err := ex.wsHandleDerivativesOrders(t.Context(), notification)
		assert.ErrorIs(t, err, errDerivativesUnknownInstrument, "wsHandleDerivativesOrders should report an order's unknown instrument beside another order's error")
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "wsHandleDerivativesOrders should report an order's unknown direction beside another order's error")
		assert.Equal(t, []any{exp(ex)[:1]}, relayed[any](ex), "wsHandleDerivativesOrders should relay the order it converts beside those it cannot")
		fillDataHandler(t, ex)
		err = ex.wsHandleDerivativesOrders(t.Context(), notification)
		assert.ErrorContains(t, err, "channel buffer is full", "wsHandleDerivativesOrders should report orders it cannot relay beside those it cannot convert")
		assert.ErrorIs(t, err, errDerivativesUnknownInstrument, "wsHandleDerivativesOrders should report an order it cannot convert beside those it cannot relay")
	})
	for name, message := range map[string]string{
		"no JSON":                     `{`,
		"no data":                     `{"params":{"channel":"` + channel + `"}}`,
		"a channel of another shape":  `{"params":{"channel":42,"data":[` + first + `]}}`,
		"parameters of another shape": `{"params":[` + first + `]}`,
	} {
		t.Run("a notification with "+name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			assert.ErrorIsf(t, ex.wsHandleDerivativesOrders(t.Context(), []byte(message)), errDerivativesMalformedNotification, "wsHandleDerivativesOrders should error for a notification with %s", name)
			assert.Emptyf(t, relayed[any](ex), "wsHandleDerivativesOrders should relay nothing for a notification with %s", name)
		})
	}
}

func TestWebsocketHandleDerivativesUserTrades(t *testing.T) {
	t.Parallel()
	const (
		channel = "user.trades.BTC-PERPETUAL.100ms"
		first   = `{"trade_id":"1","instrument_name":"BTC-PERPETUAL","direction":"sell","order_id":"2","price":100,"amount":10}`
		second  = `{"trade_id":"4","instrument_name":"BTC-PERPETUAL","direction":"buy","order_id":"5","price":99,"amount":20}`
		unknown = `{"trade_id":"3","instrument_name":"BTC-26DEC26"}`
	)
	for _, tc := range []struct {
		name     string
		data     string
		fillsOff bool
		// fills is how many of the first and second trades' fills are passed on
		fills int
		err   error
	}{
		{name: "a trade", data: `[` + first + `]`, fills: 1},
		{name: "a trade it cannot convert", data: `[` + unknown + `]`, err: errDerivativesUnknownInstrument},
		{name: "a trade it cannot convert among others", data: `[` + first + `,` + unknown + `,` + second + `]`, fills: 2, err: errDerivativesUnknownInstrument},
		{name: "a trade with the fills feed off", data: `[` + first + `]`, fillsOff: true},
		{name: "a trade it cannot convert with the fills feed off", data: `[` + unknown + `]`, fillsOff: true},
		{name: "malformed data", data: `{}`, err: errDerivativesMalformedNotification},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			ex.Features.Enabled.FillsFeed = !tc.fillsOff
			ex.Websocket.Fills.Setup(!tc.fillsOff, ex.Websocket.DataHandler)
			require.ErrorIsf(t, ex.wsHandleDerivativesUserTrades(testDerivativesNotification(channel, tc.data)), tc.err, "wsHandleDerivativesUserTrades must report only what it cannot convert for %s", tc.name)
			var relays []any
			if tc.fills != 0 {
				relays = []any{[]fill.Data{
					{ID: "1", TradeID: "1", Exchange: ex.Name, AssetType: asset.CoinMarginedFutures, CurrencyPair: testCoinPerpetual, Side: order.Sell, OrderID: "2", Price: 100, Amount: 10},
					{ID: "4", TradeID: "4", Exchange: ex.Name, AssetType: asset.CoinMarginedFutures, CurrencyPair: testCoinPerpetual, Side: order.Buy, OrderID: "5", Price: 99, Amount: 20},
				}[:tc.fills]}
			}
			assert.Equalf(t, relays, relayed[any](ex), "wsHandleDerivativesUserTrades should pass the trades it converts to the fills feed for %s", tc.name)
		})
	}
	t.Run("every trade it cannot convert or pass on", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.Features.Enabled.FillsFeed = true
		ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
		fillDataHandler(t, ex)
		err := ex.wsHandleDerivativesUserTrades(testDerivativesNotification(channel, `[`+unknown+`,{"trade_id":"6","instrument_name":"BTC-PERPETUAL","direction":"hold"},`+first+`]`))
		assert.ErrorIs(t, err, errDerivativesUnknownInstrument, "wsHandleDerivativesUserTrades should report a trade's unknown instrument beside another trade's error")
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "wsHandleDerivativesUserTrades should report a trade's unknown direction beside another trade's error")
		assert.ErrorContains(t, err, "channel buffer is full", "wsHandleDerivativesUserTrades should report trades the fills feed cannot take")
	})
}

func TestDerivativesOrderDetail(t *testing.T) {
	t.Parallel()
	ex := &Exchange{Name: "Coinbase"}
	placed := DerivativesOrderResponse{
		OrderID: "USDC-1", Label: "gct-1", InstrumentName: "BTC_USDC-PERPETUAL", Direction: DerivativesDirectionBuy, OrderType: DerivativesOrderTypeStopLimit, OrderState: DerivativesOrderStateCancelled,
		TimeInForce: DerivativesTimeInForceGoodTilDay, PostOnly: true, ReduceOnly: true, Isolated: true, Price: DerivativesOrderPrice{Value: 80000}, TriggerPrice: 81000, Amount: 5, FilledAmount: 2,
		AveragePrice: 80001, CreationTimestamp: testMarketDataMilli(1792374000000), LastUpdateTimestamp: testMarketDataMilli(1792374001000),
	}
	placedDetail := order.Detail{
		Exchange: "Coinbase", OrderID: "USDC-1", ClientOrderID: "gct-1", Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, Side: order.Buy, Type: order.StopLimit,
		Status: order.PartiallyFilledCancelled, TimeInForce: order.GoodTillDay | order.PostOnly, ReduceOnly: true, MarginType: margin.Isolated, Price: 80000, TriggerPrice: 81000,
		Amount: 5, ExecutedAmount: 2, RemainingAmount: 3, AverageExecutedPrice: 80001, Date: time.UnixMilli(1792374000000), LastUpdated: time.UnixMilli(1792374001000),
	}
	for name, tc := range map[string]struct {
		change func(*DerivativesOrderResponse)
		expect func(*order.Detail)
	}{
		"every field": {func(*DerivativesOrderResponse) {}, func(*order.Detail) {}},
		"a main account's order as cross margined and as the type placed": {
			func(o *DerivativesOrderResponse) {
				o.Isolated, o.PostOnly, o.OriginalOrderType = false, false, DerivativesOrderTypeMarket
			},
			func(d *order.Detail) {
				d.MarginType, d.TimeInForce, d.Type = margin.Multi, order.GoodTillDay, order.Market
			},
		},
		"an open order without a fill": {
			func(o *DerivativesOrderResponse) {
				o.PostOnly, o.OrderState, o.FilledAmount = false, DerivativesOrderStateOpen, 0
			},
			func(d *order.Detail) {
				d.TimeInForce, d.Status, d.ExecutedAmount, d.RemainingAmount = order.GoodTillDay, order.Open, 0, 5
			},
		},
		"an order without a label": {
			func(o *DerivativesOrderResponse) { o.Label = "" },
			func(d *order.Detail) { d.ClientOrderID = "" },
		},
		"a coin margined sell": {
			func(o *DerivativesOrderResponse) {
				o.InstrumentName, o.Direction = "BTC-PERPETUAL", DerivativesDirectionSell
			},
			func(d *order.Detail) {
				d.Pair, d.AssetType, d.Side = testCoinPerpetual, asset.CoinMarginedFutures, order.Sell
			},
		},
	} {
		t.Run("converts "+name, func(t *testing.T) {
			t.Parallel()
			o, exp := placed, placedDetail
			tc.change(&o)
			tc.expect(&exp)
			detail, err := ex.derivativesOrderDetail(&o)
			require.NoErrorf(t, err, "derivativesOrderDetail must not error for %s", name)
			assert.Equalf(t, &exp, detail, "derivativesOrderDetail should convert %s", name)
		})
	}

	for name, tc := range map[string]struct {
		change func(*DerivativesOrderResponse)
		err    error
	}{
		"instrument":    {func(o *DerivativesOrderResponse) { o.InstrumentName = "BTC-26DEC26" }, errDerivativesUnknownInstrument},
		"direction":     {func(o *DerivativesOrderResponse) { o.Direction = "hold" }, order.ErrSideIsInvalid},
		"type":          {func(o *DerivativesOrderResponse) { o.OrderType = "iceberg" }, order.ErrUnrecognisedOrderType},
		"state":         {func(o *DerivativesOrderResponse) { o.OrderState = "lost" }, errDerivativesUnknownOrderState},
		"time in force": {func(o *DerivativesOrderResponse) { o.TimeInForce = "forever" }, order.ErrInvalidTimeInForce},
	} {
		t.Run("errors for an unknown "+name, func(t *testing.T) {
			t.Parallel()
			o := placed
			tc.change(&o)
			detail, err := ex.derivativesOrderDetail(&o)
			assert.ErrorIsf(t, err, tc.err, "derivativesOrderDetail should error for an unknown %s", name)
			assert.Nilf(t, detail, "derivativesOrderDetail should return no order for an unknown %s", name)
		})
	}
}

func TestDerivativesTradeFill(t *testing.T) {
	t.Parallel()
	ex := &Exchange{Name: "Coinbase"}
	made := DerivativesUserTradeResponse{TradeID: "USDC-2", OrderID: "USDC-1", Label: "gct-1", InstrumentName: "BTC_USDC-PERPETUAL", Direction: DerivativesDirectionSell, Price: 80000, Amount: 0.5, Timestamp: testMarketDataMilli(1792374003000)}
	madeFill := fill.Data{
		ID: "USDC-2", TradeID: "USDC-2", Timestamp: time.UnixMilli(1792374003000), Exchange: "Coinbase", AssetType: asset.USDCMarginedFutures, CurrencyPair: testUSDCPerpetual,
		Side: order.Sell, OrderID: "USDC-1", ClientOrderID: "gct-1", Price: 80000, Amount: 0.5,
	}
	for name, tc := range map[string]struct {
		change func(*DerivativesUserTradeResponse)
		expect func(*fill.Data)
	}{
		"every field": {func(*DerivativesUserTradeResponse) {}, func(*fill.Data) {}},
		"a trade of an order without a label": {
			func(d *DerivativesUserTradeResponse) { d.Label = "" },
			func(f *fill.Data) { f.ClientOrderID = "" },
		},
		// The gateway gives an inverse trade's amount in US dollars beside its number of contracts
		"a coin margined trade": {
			func(d *DerivativesUserTradeResponse) {
				d.InstrumentName, d.Amount, d.Contracts = "BTC-PERPETUAL", 100, 10
			},
			func(f *fill.Data) {
				f.CurrencyPair, f.AssetType, f.Amount = testCoinPerpetual, asset.CoinMarginedFutures, 100
			},
		},
	} {
		t.Run("converts "+name, func(t *testing.T) {
			t.Parallel()
			d, exp := made, madeFill
			tc.change(&d)
			tc.expect(&exp)
			data, err := ex.derivativesTradeFill(&d)
			require.NoErrorf(t, err, "derivativesTradeFill must not error for %s", name)
			assert.Equalf(t, &exp, data, "derivativesTradeFill should convert %s", name)
		})
	}

	for name, tc := range map[string]struct {
		change func(*DerivativesUserTradeResponse)
		err    error
	}{
		"instrument": {func(d *DerivativesUserTradeResponse) { d.InstrumentName = "BTC-26DEC26" }, errDerivativesUnknownInstrument},
		"direction":  {func(d *DerivativesUserTradeResponse) { d.Direction = "hold" }, order.ErrSideIsInvalid},
	} {
		t.Run("errors for an unknown "+name, func(t *testing.T) {
			t.Parallel()
			d := made
			tc.change(&d)
			data, err := ex.derivativesTradeFill(&d)
			assert.ErrorIsf(t, err, tc.err, "derivativesTradeFill should error for an unknown %s", name)
			assert.Nilf(t, data, "derivativesTradeFill should return no fill for an unknown %s", name)
		})
	}
}

func TestDerivativesOrderType(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[string]order.Type{
		"": order.UnknownType, DerivativesOrderTypeLimit: order.Limit, DerivativesOrderTypeMarket: order.Market, DerivativesOrderTypeMarketLimit: order.Market,
		DerivativesOrderTypeStopLimit: order.StopLimit, DerivativesOrderTypeStopMarket: order.StopMarket, DerivativesOrderTypeTakeLimit: order.TakeProfitLimit,
		DerivativesOrderTypeTakeMarket: order.TakeProfitMarket, DerivativesOrderTypeTrailingStop: order.TrailingStop, "liquidation": order.Liquidation,
	} {
		t.Run(subtestName(orderType), func(t *testing.T) {
			t.Parallel()
			got, err := derivativesOrderType(orderType)
			require.NoErrorf(t, err, "derivativesOrderType must not error for %q", orderType)
			assert.Equalf(t, exp, got, "derivativesOrderType should convert %q", orderType)
		})
	}
	_, err := derivativesOrderType("iceberg")
	assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "derivativesOrderType should error for an unknown order type")
}

func TestDerivativesOriginalOrderType(t *testing.T) { //nolint:tparallel // the cases share ex in order
	t.Parallel()
	ex := &Exchange{}
	// The cases share ex in order, so each also checks that a conversion keeps nothing from the last
	for _, tc := range []struct {
		name                         string
		orderType, originalOrderType string
		exp                          order.Type
	}{
		{"limit", DerivativesOrderTypeLimit, "", order.Limit},
		{"limit placed as market", DerivativesOrderTypeLimit, DerivativesOrderTypeMarket, order.Market},
		{"limit placed as market limit", DerivativesOrderTypeLimit, DerivativesOrderTypeMarketLimit, order.Market},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail, err := ex.derivativesOrderDetail(&DerivativesOrderResponse{OrderID: "USDC-1", InstrumentName: "BTC_USDC-PERPETUAL", Direction: DerivativesDirectionBuy, OrderState: DerivativesOrderStateFilled, OrderType: tc.orderType, OriginalOrderType: tc.originalOrderType, Amount: 1, FilledAmount: 1})
			require.NoErrorf(t, err, "derivativesOrderDetail must not error for %s placed as %q", tc.orderType, tc.originalOrderType)
			assert.Equalf(t, tc.exp, detail.Type, "derivativesOrderDetail should report a %s order placed as %q as %s", tc.orderType, tc.originalOrderType, tc.exp)
			trade, err := ex.derivativesTradeHistory(&DerivativesUserTradeResponse{TradeID: "USDC-2", Direction: DerivativesDirectionBuy, OrderType: tc.orderType, OriginalOrderType: tc.originalOrderType})
			require.NoErrorf(t, err, "derivativesTradeHistory must not error for %s placed as %q", tc.orderType, tc.originalOrderType)
			assert.Equalf(t, tc.exp, trade.Type, "derivativesTradeHistory should report a trade of a %s order placed as %q as %s", tc.orderType, tc.originalOrderType, tc.exp)
		})
	}
}

func TestDerivativesOrderStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		state  string
		filled float64
		exp    order.Status
	}{
		{"open", DerivativesOrderStateOpen, 0, order.Open},
		{"open with a fill", DerivativesOrderStateOpen, 1, order.PartiallyFilled},
		{"speed bumped", DerivativesOrderStateSpeedBumped, 0, order.Open},
		{"speed bumped with a fill", DerivativesOrderStateSpeedBumped, 1, order.PartiallyFilled},
		{"triggered", DerivativesOrderStateTriggered, 0, order.Closed},
		{"triggered with a fill", DerivativesOrderStateTriggered, 1, order.Closed},
		{"untriggered", DerivativesOrderStateUntriggered, 0, order.Pending},
		{"filled", DerivativesOrderStateFilled, 1, order.Filled},
		{"cancelled", DerivativesOrderStateCancelled, 0, order.Cancelled},
		{"cancelled with a fill", DerivativesOrderStateCancelled, 1, order.PartiallyFilledCancelled},
		{"rejected", DerivativesOrderStateRejected, 0, order.Rejected},
		{"archived", "archive", 1, order.Closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := derivativesOrderStatus(tc.state, tc.filled)
			require.NoErrorf(t, err, "derivativesOrderStatus must not error for %s", tc.state)
			assert.Equalf(t, tc.exp, got, "derivativesOrderStatus should convert %s with %v filled", tc.state, tc.filled)
		})
	}
	_, err := derivativesOrderStatus("lost", 0)
	assert.ErrorIs(t, err, errDerivativesUnknownOrderState, "derivativesOrderStatus should error for an unknown state")
}
