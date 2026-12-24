package deribit

import (
	"context"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

const (
	// liveTradingInstrument is the instrument live trading tests place orders in and query
	liveTradingInstrument = "BTC-PERPETUAL"
	// liveTradingOrderAmount is the smallest BTC-PERPETUAL order, in USD
	liveTradingOrderAmount = 10
	// liveTradingIndexName is liveTradingInstrument's index, which live MMP tests configure and query
	liveTradingIndexName = "btc_usd"

	// mockCancelOrderID, mockOrderStateID and mockUserTradesOrderID are the orders of Deribit's documented examples
	mockCancelOrderID     = "ETH-SLIS-12"
	mockOrderStateID      = "ETH-331562"
	mockUserTradesOrderID = "ETH-584830574"

	// mockOneCancelsOtherResult answers mockOneCancelsOtherRequest, whose params are mockOneCancelsOtherParams, with the two
	// orders it places
	mockOneCancelsOtherResult = `{"oco_orders":[{"order_id":"1","order_type":"limit","instrument_name":"BTC-PERPETUAL","oco_ref":"3"},{"order_id":"2","order_type":"stop_market","instrument_name":"BTC-PERPETUAL","oco_ref":"3"}],"trades":[{"trade_id":"4","order_id":"1"}]}`
	mockOneCancelsOtherParams = `{"instrument_name":"BTC-PERPETUAL","amount":10,"type":"limit","price":10,"post_only":false,"linked_order_type":"one_cancels_other","trigger_fill_condition":"first_hit","otoco_config":[{"amount":10,"direction":"sell","type":"stop_market","trigger_price":5,"trigger":"last_price"}]}`
)

// mockOrderMarginIDs are the orders of Deribit's documented private/get_order_margin_by_ids example
var mockOrderMarginIDs = []string{"ETH-349280", "ETH-349279", "ETH-349278"}

// The mock requests are Deribit's documented examples, whose documented responses testdata/http.json records

// mockBuyRequest is the market buy order of Deribit's documented example
func mockBuyRequest() *OrderRequest {
	return &OrderRequest{InstrumentName: "ETH-PERPETUAL", Amount: 40, Type: "market", Label: "market0000234"}
}

// mockSellRequest is the stop limit sell order of Deribit's documented example
func mockSellRequest() *OrderRequest {
	return &OrderRequest{InstrumentName: "ETH-PERPETUAL", Amount: 123, Type: "stop_limit", Price: 145.61, TriggerPrice: 145, Trigger: "last_price"}
}

// mockOneCancelsOtherRequest places a limit order and a stop market order, each cancelling the other
func mockOneCancelsOtherRequest() *OrderRequest {
	return &OrderRequest{
		InstrumentName: "BTC-PERPETUAL", Amount: 10, Type: "limit", Price: 10, LinkedOrderType: "one_cancels_other", TriggerFillCondition: "first_hit",
		OTOCOConfig: []SecondaryOrder{{Amount: 10, Direction: DirectionSell, Type: "stop_market", TriggerPrice: 5, Trigger: "last_price"}},
	}
}

func mockCancelAllByCurrencyRequest() *CancelAllByCurrencyRequest {
	return &CancelAllByCurrencyRequest{Currency: currency.BTC, Kind: KindOption}
}

// mockCancelAllByCurrencyPairRequest uses the documented example's currency pair in the documented lower case form
func mockCancelAllByCurrencyPairRequest() *CancelAllByCurrencyPairRequest {
	return &CancelAllByCurrencyPairRequest{CurrencyPair: "btc_usd", Kind: KindOption}
}

func mockCancelAllByInstrumentRequest() *CancelAllByInstrumentRequest {
	return &CancelAllByInstrumentRequest{InstrumentName: "ETH-22FEB19-120-P", Type: "all"}
}

func mockCancelAllByKindOrTypeRequest() *CancelAllByKindOrTypeRequest {
	return &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC, currency.ETH}, Kind: KindFuture}
}

func mockCancelByLabelRequest() *CancelByLabelRequest {
	return &CancelByLabelRequest{Label: "label"}
}

func mockCancelQuotesRequest() *CancelQuotesRequest {
	return &CancelQuotesRequest{CancelType: "delta", MinDelta: 0.4, MaxDelta: 0.6}
}

func mockClosePositionRequest() *ClosePositionRequest {
	return &ClosePositionRequest{InstrumentName: "ETH-PERPETUAL", Type: "limit", Price: 145.17}
}

func mockEditOrderRequest() *EditOrderRequest {
	return &EditOrderRequest{OrderID: "438994", Amount: 4, Price: 222, Advanced: "implv"}
}

func mockEditOrderByLabelRequest() *EditOrderByLabelRequest {
	return &EditOrderByLabelRequest{InstrumentName: "BTC-PERPETUAL", Label: "i_love_deribit", Amount: 150, Price: 50111}
}

func mockMarginsRequest() *MarginsRequest {
	return &MarginsRequest{InstrumentName: "BTC-PERPETUAL", Amount: 10000, Price: 3725}
}

// mockMarketMakerProtectionGroupRequest selects the MMP group of Deribit's documented MMP configuration, status and
// reset examples
func mockMarketMakerProtectionGroupRequest() *MarketMakerProtectionGroupRequest {
	return &MarketMakerProtectionGroupRequest{IndexName: "btc_usd", MarketMakerProtectionGroup: "MassQuoteBot7"}
}

// testPartlyFilledQuote is a resting quote with part of it filled
const testPartlyFilledQuote = `{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","mmp":true,"order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":100,"filled_amount":60,"price":3886.5,"average_price":3659.8,"label":"","post_only":false,"api":true,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}`

func mockOpenOrdersByCurrencyRequest() *OpenOrdersByCurrencyRequest {
	return &OpenOrdersByCurrencyRequest{Currency: currency.BTC}
}

func mockOpenOrdersByInstrumentRequest() *OpenOrdersByInstrumentRequest {
	return &OpenOrdersByInstrumentRequest{InstrumentName: "ETH-22FEB19-120-C"}
}

func mockOpenOrdersByLabelRequest() *OrdersByLabelRequest {
	return &OrdersByLabelRequest{Currency: currency.BTC, Label: "fooBar"}
}

func mockOrderHistoryByCurrencyRequest() *OrderHistoryByCurrencyRequest {
	return &OrderHistoryByCurrencyRequest{Currency: currency.BTC, Kind: KindFuture, Count: 1}
}

func mockOrderHistoryByInstrumentRequest() *OrderHistoryByInstrumentRequest {
	return &OrderHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Count: 1}
}

func mockOrderStateByLabelRequest() *OrdersByLabelRequest {
	return &OrdersByLabelRequest{Currency: currency.ETH, Label: "fooBar"}
}

func mockSettlementHistoryByCurrencyRequest() *SettlementHistoryByCurrencyRequest {
	return &SettlementHistoryByCurrencyRequest{Currency: currency.BTC, Type: "delivery", Count: 1}
}

func mockSettlementHistoryByInstrumentRequest() *SettlementHistoryByInstrumentRequest {
	return &SettlementHistoryByInstrumentRequest{InstrumentName: "ETH-22FEB19", Type: "settlement", Count: 1}
}

func mockTriggerOrderHistoryRequest() *TriggerOrderHistoryRequest {
	return &TriggerOrderHistoryRequest{Currency: currency.ETH, Count: 10}
}

func mockUserTradesByCurrencyRequest() *UserTradesByCurrencyRequest {
	return &UserTradesByCurrencyRequest{Currency: currency.ETH, StartID: "ETH-34066", Count: 2}
}

// mockUserTradesByCurrencyAndTimeRequest swaps the documented example's times, whose start follows its end
func mockUserTradesByCurrencyAndTimeRequest() *UserTradesByCurrencyAndTimeRequest {
	return &UserTradesByCurrencyAndTimeRequest{Currency: currency.BTC, StartTime: time.UnixMilli(1510480630731), EndTime: time.UnixMilli(1590480630731), Count: 2}
}

func mockUserTradesByInstrumentRequest() *UserTradesByInstrumentRequest {
	return &UserTradesByInstrumentRequest{InstrumentName: "ETH-PERPETUAL", StartSequence: 1966042, Count: 2}
}

func mockUserTradesByInstrumentAndTimeRequest() *UserTradesByInstrumentAndTimeRequest {
	return &UserTradesByInstrumentAndTimeRequest{InstrumentName: "BTC-PERPETUAL", StartTime: time.UnixMilli(1590470872894), EndTime: time.UnixMilli(1590480872894), Count: 2}
}

func mockMassQuoteRequest() *MassQuoteRequest {
	return &MassQuoteRequest{
		Detailed:                   true,
		QuoteID:                    "1",
		MarketMakerProtectionGroup: "default",
		Quotes: []MassQuoteEntry{
			{InstrumentName: "BTC-PERPETUAL", QuoteSetID: "futures", Ask: &MassQuoteSide{Price: new(43800.0), Amount: new(10.0)}, Bid: &MassQuoteSide{Price: new(43700.0), Amount: new(10.0)}},
			{InstrumentName: "BTC-22DEC23-41600-C", QuoteSetID: "options", Ask: &MassQuoteSide{Price: new(0.05), Amount: new(1.0)}, Bid: &MassQuoteSide{Price: new(0.04), Amount: new(1.0)}},
		},
	}
}

// mockMovePositionsRequest sends the documented example's prices and amounts as the numbers Deribit documents, where
// the example sends strings
func mockMovePositionsRequest() *MovePositionsRequest {
	return &MovePositionsRequest{
		Currency:  currency.BTC,
		SourceUID: 3,
		TargetUID: 23,
		Trades:    []PositionMove{{InstrumentName: "BTC-PERPETUAL", Price: 35800, Amount: 110}, {InstrumentName: "BTC-28JAN22-32500-C", Amount: 0.1}},
	}
}

func mockSetMarketMakerProtectionConfigRequest() *SetMarketMakerProtectionConfigRequest {
	return &SetMarketMakerProtectionConfigRequest{IndexName: "btc_usd", MarketMakerProtectionGroup: "MassQuoteBot7", Interval: time.Minute, QuantityLimit: 3, MaxQuoteQuantity: 2.5}
}

// tradingTime returns a Unix millisecond timestamp as Deribit's responses decode it
func tradingTime(milliseconds int64) types.Time {
	return types.Time(time.UnixMilli(milliseconds))
}

// testPlacedOrderResponse is the documented buy, sell and close position response the mock requests return
func testPlacedOrderResponse() *OrderWithTradesResponse {
	return &OrderWithTradesResponse{
		Order: OrderResponse{
			OrderID:             "ETH-584864807",
			OrderState:          "filled",
			OrderType:           "limit",
			TimeInForce:         "good_til_cancelled",
			InstrumentName:      "ETH-PERPETUAL",
			CreationTimestamp:   tradingTime(1590486335742),
			LastUpdateTimestamp: tradingTime(1590486335742),
			Direction:           DirectionSell,
			Price:               OrderPrice{Value: 198.75},
			ReduceOnly:          true,
			API:                 true,
			Amount:              21,
			FilledAmount:        21,
			AveragePrice:        202.8,
		},
		Trades: []UserTradeResponse{{
			TradeID:        "ETH-2696097",
			TradeSequence:  1966068,
			InstrumentName: "ETH-PERPETUAL",
			Timestamp:      tradingTime(1590486335742),
			OrderType:      "limit",
			OrderID:        "ETH-584864807",
			Direction:      DirectionSell,
			IndexPrice:     202.86,
			Price:          202.8,
			Amount:         21,
			Liquidity:      "T",
			Fee:            7.766e-05,
			FeeCurrency:    currency.ETH,
			State:          "filled",
			ReduceOnly:     true,
			MarkPrice:      202.79,
		}},
	}
}

// testOneCancelsOtherResponse is mockOneCancelsOtherResult decoded
func testOneCancelsOtherResponse() *OrderWithTradesResponse {
	return &OrderWithTradesResponse{
		OCOOrders: []OrderResponse{
			{OrderID: "1", OrderType: "limit", InstrumentName: "BTC-PERPETUAL", OCOReference: "3"},
			{OrderID: "2", OrderType: "stop_market", InstrumentName: "BTC-PERPETUAL", OCOReference: "3"},
		},
		Trades: []UserTradeResponse{{TradeID: "4", OrderID: "1"}},
	}
}

// testEditedOrderResponse is the documented edit and edit by label response the mock requests return
func testEditedOrderResponse() *OrderWithTradesResponse {
	return &OrderWithTradesResponse{
		Order: OrderResponse{
			OrderID:             "94166",
			OrderState:          "open",
			OrderType:           "limit",
			TimeInForce:         "good_til_cancelled",
			InstrumentName:      "BTC-PERPETUAL",
			CreationTimestamp:   tradingTime(1616155547764),
			LastUpdateTimestamp: tradingTime(1616155550773),
			Direction:           DirectionBuy,
			Price:               OrderPrice{Value: 50111},
			Label:               "i_love_deribit",
			API:                 true,
			Amount:              150,
			Replaced:            true,
		},
		Trades: []UserTradeResponse{},
	}
}

// testCancelledOrder is the documented cancel response the mock request returns, an untriggered stop market order
func testCancelledOrder() *OrderResponse {
	return &OrderResponse{
		OrderID:             mockCancelOrderID,
		OrderState:          "untriggered",
		OrderType:           "stop_market",
		TimeInForce:         "good_til_cancelled",
		InstrumentName:      "ETH-PERPETUAL",
		CreationTimestamp:   tradingTime(1550575961291),
		LastUpdateTimestamp: tradingTime(1550575961291),
		Direction:           DirectionSell,
		Price:               OrderPrice{Market: true},
		Amount:              5,
		Trigger:             "index_price",
		TriggerPrice:        144.73,
	}
}

// testDetailedCancelAllResponse is the detailed cancel all response the mock request returns, recorded from Deribit by
// GoCryptoTrader's earlier implementation, as Deribit documents only the count
func testDetailedCancelAllResponse() *CancelAllResponse {
	return &CancelAllResponse{
		CancelledCount: 1,
		ExecutionReports: []CancelExecutionReport{{
			InstrumentName: "BTC_USDC",
			Currency:       "BTC_USDC",
			Type:           "limit",
			Result: []OrderResponse{{
				OrderID:             "BTC_USDC-13133482",
				OrderState:          "cancelled",
				OrderType:           "limit",
				TimeInForce:         "good_til_cancelled",
				InstrumentName:      "BTC_USDC",
				CreationTimestamp:   tradingTime(1715302998260),
				LastUpdateTimestamp: tradingTime(1715303041949),
				Direction:           DirectionBuy,
				Price:               OrderPrice{Value: 30},
				Label:               "test",
				API:                 true,
				Amount:              30,
				Contracts:           300000,
				CancelReason:        "user_request",
			}},
		}},
	}
}

// testOpenOrders is the documented open orders response the mock requests return
func testOpenOrders() []OrderResponse {
	return []OrderResponse{{
		OrderID:             "146062",
		OrderState:          "open",
		OrderType:           "limit",
		TimeInForce:         "good_til_cancelled",
		InstrumentName:      "BTC-15FEB19-3250-P",
		CreationTimestamp:   tradingTime(1550050597036),
		LastUpdateTimestamp: tradingTime(1550050597036),
		Direction:           DirectionBuy,
		Price:               OrderPrice{Value: 0.0028},
		Label:               "fooBar",
		API:                 true,
		Amount:              10,
	}}
}

// testOrderHistoryResponse is the documented order history response the mock requests return
func testOrderHistoryResponse() *OrderHistoryResponse {
	return &OrderHistoryResponse{Orders: []OrderResponse{{
		OrderID:             "146475",
		OrderState:          "filled",
		OrderType:           "limit",
		TimeInForce:         "good_til_cancelled",
		InstrumentName:      "BTC-PERPETUAL",
		CreationTimestamp:   tradingTime(1550661808761),
		LastUpdateTimestamp: tradingTime(1550661808761),
		Direction:           DirectionBuy,
		Price:               OrderPrice{Value: 3886.5},
		API:                 true,
		Amount:              40,
		FilledAmount:        40,
		AveragePrice:        3659.8,
	}}}
}

// testOrderMargins is the documented order margins response the mock requests return
func testOrderMargins() []OrderMarginResponse {
	return []OrderMarginResponse{
		{OrderID: "ETH-349278", InitialMargin: 0.00091156, InitialMarginCurrency: currency.ETH},
		{OrderID: "ETH-349279", InitialMarginCurrency: currency.ETH},
		{OrderID: "ETH-349280", InitialMarginCurrency: currency.ETH},
	}
}

// testOrderState is the documented order state response the mock requests return, with the label the by label
// response carries
func testOrderState(label string) *OrderResponse {
	return &OrderResponse{
		OrderID:             mockOrderStateID,
		OrderState:          "filled",
		OrderType:           "limit",
		TimeInForce:         "good_til_cancelled",
		InstrumentName:      "ETH-PERPETUAL",
		CreationTimestamp:   tradingTime(1550219749176),
		LastUpdateTimestamp: tradingTime(1550219810944),
		Direction:           DirectionSell,
		Price:               OrderPrice{Value: 118.94},
		Label:               label,
		Amount:              37,
		FilledAmount:        37,
		AveragePrice:        118.94,
	}
}

// testSettlementHistoryResponse is the documented settlement history response the mock requests return
func testSettlementHistoryResponse() *SettlementsResponse {
	return &SettlementsResponse{
		Settlements: []Settlement{{
			Type:              "settlement",
			Timestamp:         tradingTime(1550475692526),
			InstrumentName:    "ETH-22FEB19",
			IndexPrice:        119.8,
			MarkPrice:         121.67,
			Position:          -66,
			ProfitLoss:        -0.001783937,
			SessionProfitLoss: 0.038358299,
		}},
		Continuation: "xY7T6cusbMBNpH9SNmKb94jXSBxUPojJEdCPL4YociHBUgAhWQvEP",
	}
}

// testTriggerOrderHistoryResponse is the documented trigger order history response the mock requests return; its
// example sends the trailing offset as offset, which the schema names trigger_offset
func testTriggerOrderHistoryResponse() *TriggerOrderHistoryResponse {
	return &TriggerOrderHistoryResponse{
		Entries: []TriggerOrderHistoryEntry{{
			Timestamp:      tradingTime(1555918941451),
			Trigger:        "index",
			TriggerPrice:   5285,
			TriggerOrderID: "SLIS-103",
			OrderID:        "671473",
			OrderState:     "new",
			InstrumentName: "BTC-PERPETUAL",
			Request:        "trigger:order",
			Direction:      DirectionBuy,
			Price:          OrderPrice{Value: 5179.28},
			Amount:         10,
		}},
		Continuation: "1555918941451.SLIS-103",
	}
}

// testUserTradesResponse is the documented user trades response the mock requests return
func testUserTradesResponse() *UserTradesResponse {
	return &UserTradesResponse{Trades: []UserTradeResponse{
		{
			TradeID:           "48078936",
			TradeSequence:     1,
			InstrumentName:    "BTC-27MAY20-8750-C",
			Timestamp:         tradingTime(1590480620145),
			OrderType:         "limit",
			OrderID:           "4008699030",
			Direction:         DirectionSell,
			TickDirection:     1,
			IndexPrice:        8993.47,
			Price:             0.028,
			Amount:            1,
			ImpliedVolatility: 38.51,
			UnderlyingPrice:   8994.95,
			Liquidity:         "M",
			Fee:               0.0004,
			FeeCurrency:       currency.BTC,
			State:             "filled",
			MarkPrice:         0.03135383,
		},
		{
			TradeID:        "47958936",
			TradeSequence:  299513,
			InstrumentName: "BTC-26JUN20",
			Timestamp:      tradingTime(1589923311862),
			OrderType:      "limit",
			OrderID:        "3993343822",
			Direction:      DirectionBuy,
			TickDirection:  2,
			IndexPrice:     9679.48,
			Price:          9681.5,
			Amount:         10,
			Liquidity:      "M",
			Fee:            -2.1e-07,
			FeeCurrency:    currency.BTC,
			State:          "filled",
			MarkPrice:      9684,
		},
	}}
}

// testUserTradesByOrder is the documented order trades response the mock requests return
func testUserTradesByOrder() []UserTradeResponse {
	return []UserTradeResponse{{
		TradeID:        "ETH-2696068",
		TradeSequence:  1966042,
		InstrumentName: "ETH-PERPETUAL",
		Timestamp:      tradingTime(1590480712800),
		OrderType:      "market",
		OrderID:        mockUserTradesOrderID,
		Direction:      DirectionBuy,
		TickDirection:  3,
		IndexPrice:     203.89,
		Price:          203.8,
		Amount:         100,
		Liquidity:      "T",
		Fee:            0.00036801,
		FeeCurrency:    currency.ETH,
		State:          "filled",
		MarkPrice:      203.78,
	}}
}

// testMassQuoteResponse is the documented detailed mass quote response the mock requests return
func testMassQuoteResponse() *MassQuoteResponse {
	quoteOrder := func(orderID, instrument, quoteSetID, direction string, price, amount float64) OrderResponse {
		return OrderResponse{
			OrderID:                    orderID,
			OrderState:                 "open",
			OrderType:                  "limit",
			TimeInForce:                "good_til_cancelled",
			InstrumentName:             instrument,
			CreationTimestamp:          tradingTime(1703162478689),
			LastUpdateTimestamp:        tradingTime(1703162550180),
			Direction:                  direction,
			Price:                      OrderPrice{Value: price},
			Amount:                     amount,
			MarketMakerProtection:      true,
			Quote:                      true,
			MarketMakerProtectionGroup: "default",
			QuoteSetID:                 quoteSetID,
			QuoteID:                    "1",
		}
	}
	return &MassQuoteResponse{
		Orders: []OrderResponse{
			quoteOrder("6653852", "BTC-22DEC23-41600-C", "options", DirectionBuy, 0.04, 1),
			quoteOrder("6653853", "BTC-22DEC23-41600-C", "options", DirectionSell, 0.05, 1),
			quoteOrder("6653855", "BTC-PERPETUAL", "futures", DirectionSell, 43800, 10),
		},
		Trades: []UserTradeResponse{},
		Errors: []MassQuoteError{{
			InstrumentName: "BTC-PERPETUAL",
			Side:           "bid",
			Error:          &APIError{Code: 10007, Message: "price_too_high 43666.4288"},
		}},
	}
}

// testPositionMoveTrades is the documented position move response the mock requests return
func testPositionMoveTrades() []PositionMoveTradeResponse {
	return []PositionMoveTradeResponse{
		{SourceUID: 3, TargetUID: 23, InstrumentName: "BTC-28JAN22-32500-C", Direction: DirectionSell, Price: 0.1223, Amount: 0.1},
		{SourceUID: 3, TargetUID: 23, InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy, Price: 35800, Amount: 110},
	}
}

// testMarginsResponse is the documented margins response the mock requests return
func testMarginsResponse() *MarginsResponse {
	return &MarginsResponse{
		Buy:          0.0219949,
		BuyTakerFee:  8.5e-05,
		BuyMakerFee:  1.7e-05,
		SellTakerFee: 8.5e-05,
		SellMakerFee: 1.7e-05,
		MinPrice:     3684.8,
		MaxPrice:     3759.24,
	}
}

// testMarketMakerProtectionConfigs is the documented MMP configuration response the mock requests return
func testMarketMakerProtectionConfigs() []MarketMakerProtectionConfigResponse {
	return []MarketMakerProtectionConfigResponse{{
		IndexName:                  "btc_usd",
		Interval:                   types.DurationSeconds(60 * time.Second),
		MarketMakerProtectionGroup: "MassQuoteBot7",
		QuantityLimit:              0.5,
		DeltaLimit:                 0.3,
		VegaLimit:                  0.1,
		MaxQuoteQuantity:           0.4,
	}}
}

// testSetMarketMakerProtectionConfigs is the documented set MMP configuration response the mock requests return, a
// single configuration where the schema documents a list
func testSetMarketMakerProtectionConfigs() []MarketMakerProtectionConfigResponse {
	return []MarketMakerProtectionConfigResponse{{IndexName: "btc_usd", Interval: types.DurationSeconds(60 * time.Second), MarketMakerProtectionGroup: "MassQuoteBot7", QuantityLimit: 3, MaxQuoteQuantity: 2.5}}
}

// testMarketMakerProtectionStatuses is the documented MMP status response the mock requests return
func testMarketMakerProtectionStatuses() []MarketMakerProtectionStatusResponse {
	return []MarketMakerProtectionStatusResponse{{IndexName: "btc_usd", FrozenUntil: tradingTime(1744275841861), MarketMakerProtectionGroup: "MassQuoteBot7"}}
}

// newTradingParamsCaptureExchange returns an exchange whose REST requests all receive one fixed response body, and a
// function returning the params of the last request, so tests can check what a method sends against Deribit's
// documentation rather than a recording of the method itself
func newTradingParamsCaptureExchange(t *testing.T, body string) (ex *Exchange, lastParams func() string) {
	t.Helper()
	var mu sync.Mutex
	var params json.RawMessage
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if assert.NoError(t, err, "Reading the request body should not error") {
			var req websocketVenueRequest
			if assert.NoError(t, json.Unmarshal(raw, &req), "Decoding the request body should not error") {
				mu.Lock()
				params = req.Params
				mu.Unlock()
			}
		}
		_, err = w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	return ex, func() string {
		mu.Lock()
		defer mu.Unlock()
		return string(params)
	}
}

// liveTradingTicker contains the BTC-PERPETUAL prices live tests price their orders from
type liveTradingTicker struct {
	MarkPrice float64 `json:"mark_price"`
	MinPrice  float64 `json:"min_price"`
	MaxPrice  float64 `json:"max_price"`
}

// getLiveTradingTicker returns BTC-PERPETUAL's mark price and the prices Deribit clamps sell and buy orders to
func getLiveTradingTicker(t *testing.T) *liveTradingTicker {
	t.Helper()
	var ticker *liveTradingTicker
	err := e.SendHTTPRequest(t.Context(), nonMatchingEPL, "public/ticker", &InstrumentNameRequest{InstrumentName: liveTradingInstrument}, &ticker)
	require.NoError(t, err, "public/ticker must not error")
	require.NotNil(t, ticker, "public/ticker must return the ticker")
	return ticker
}

// liveTradingBuyPrice returns half the lowest sell price Deribit accepts for BTC-PERPETUAL, a price far enough below the
// market that no market move reaches it while the test runs
func liveTradingBuyPrice(ticker *liveTradingTicker) float64 {
	return math.Floor(ticker.MinPrice/20) * 10
}

// liveTradingOrderLabel returns the label of a live test's orders, the time ahead of the test's name, cut at the 64
// characters Deribit takes
func liveTradingOrderLabel(testName string, now time.Time) string {
	label := "gct-" + strconv.FormatInt(now.UnixNano(), 36) + "-" + testName
	return label[:min(len(label), 64)]
}

func TestLiveTradingOrderLabel(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 123456789)
	timePrefix := "gct-" + strconv.FormatInt(now.UnixNano(), 36) + "-"
	for _, tc := range []struct {
		name     string
		testName string
		exp      string
	}{
		{name: "below the limit", testName: strings.Repeat("a", 63-len(timePrefix)), exp: timePrefix + strings.Repeat("a", 63-len(timePrefix))},
		{name: "at the limit", testName: strings.Repeat("a", 64-len(timePrefix)), exp: timePrefix + strings.Repeat("a", 64-len(timePrefix))},
		{name: "above the limit", testName: strings.Repeat("a", 65-len(timePrefix)), exp: timePrefix + strings.Repeat("a", 64-len(timePrefix))},
		{name: "the longest live test's name", testName: "TestWebsocketAPISell/live_API", exp: timePrefix + "TestWebsocketAPISell/live_API"},
		{name: "a short live test's name", testName: "TestBuy/live_API", exp: timePrefix + "TestBuy/live_API"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, liveTradingOrderLabel(tc.testName, now), "liveTradingOrderLabel should put the time ahead of the test's name and cut the label at 64 characters")
		})
	}
}

// newLiveTradingOrderRequest returns a post only limit order of the smallest BTC-PERPETUAL amount, a buy at half the
// lowest sell price Deribit accepts or a sell at double the highest buy price, so no market move fills it while the
// test runs; orders with its label are cancelled when the test ends
func newLiveTradingOrderRequest(t *testing.T, direction string) *OrderRequest {
	t.Helper()
	ticker := getLiveTradingTicker(t)
	price := liveTradingBuyPrice(ticker)
	if direction == DirectionSell {
		price = math.Ceil(ticker.MaxPrice/5) * 10
	}
	label := liveTradingOrderLabel(t.Name(), time.Now())
	t.Cleanup(func() {
		_, err := e.CancelByLabel(context.WithoutCancel(t.Context()), &CancelByLabelRequest{Label: label, Currency: currency.BTC})
		assert.NoError(t, err, "CancelByLabel should cancel the test's orders")
	})
	return &OrderRequest{InstrumentName: liveTradingInstrument, Amount: liveTradingOrderAmount, Type: "limit", Label: label, Price: price, PostOnly: true, RejectPostOnly: true}
}

// newLiveTradingClosePositionRequest returns a limit order closing the account's BTC-PERPETUAL position at a price far
// below the market, and skips the test when the account holds a position there, so the request has nothing to close
func newLiveTradingClosePositionRequest(t *testing.T) *ClosePositionRequest {
	t.Helper()
	position, err := e.GetPosition(t.Context(), liveTradingInstrument)
	require.NoError(t, err, "GetPosition must not error")
	if position.Size != 0 {
		t.Skip("the account holds a position in " + liveTradingInstrument + ", which the live case would close")
	}
	return &ClosePositionRequest{InstrumentName: liveTradingInstrument, Type: "limit", Price: liveTradingBuyPrice(getLiveTradingTicker(t))}
}

// newLiveTradingMassQuoteRequest returns a mass quote in an MMP group of the test run's own name, which the account
// should not have configured, so that Deribit refuses it; its one quote, in a quote set of the same name, is a post
// only bid for the smallest BTC-PERPETUAL amount far below the market
func newLiveTradingMassQuoteRequest() *MassQuoteRequest {
	return &MassQuoteRequest{
		QuoteID:                    liveForeignName,
		MarketMakerProtectionGroup: liveForeignName,
		Quotes:                     []MassQuoteEntry{{InstrumentName: liveTradingInstrument, QuoteSetID: liveForeignName, Bid: &MassQuoteSide{Price: new(10.0), Amount: new(float64(liveTradingOrderAmount)), PostOnly: true}}},
	}
}

// cancelLiveTradingQuoteIfPlaced cancels the live mass quote's quote set when the test ends, should Deribit have taken
// the quote it is expected to refuse
func cancelLiveTradingQuoteIfPlaced(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		return
	}
	t.Cleanup(func() {
		_, err := e.CancelQuotes(context.WithoutCancel(t.Context()), &CancelQuotesRequest{CancelType: "quote_set_id", QuoteSetID: liveForeignName, Currency: currency.BTC})
		assert.NoError(t, err, "CancelQuotes should cancel the quote Deribit took")
	})
}

// newLiveTradingMovePositionsRequest returns a position move between the users liveForeignID and liveForeignID+1, so
// that Deribit refuses it; it moves the smallest BTC-PERPETUAL amount at a price far below the market
func newLiveTradingMovePositionsRequest(t *testing.T) *MovePositionsRequest {
	t.Helper()
	return &MovePositionsRequest{
		Currency:  currency.BTC,
		SourceUID: liveForeignID,
		TargetUID: liveForeignID + 1,
		Trades:    []PositionMove{{InstrumentName: liveTradingInstrument, Amount: liveTradingOrderAmount, Price: liveTradingBuyPrice(getLiveTradingTicker(t))}},
	}
}

// liveTradingMarketMakerProtectionConfigMu serialises the live tests that set the account's MMP configuration, so each
// restores the configuration it found
var liveTradingMarketMakerProtectionConfigMu sync.Mutex

// setLiveTradingMarketMakerProtectionConfig sets a test MMP configuration on the orders MMP group of the btc_usd index
// with set, and restores the configuration it found, or removes the test's, when the test ends
func setLiveTradingMarketMakerProtectionConfig(t *testing.T, set func(context.Context, *SetMarketMakerProtectionConfigRequest) ([]MarketMakerProtectionConfigResponse, error)) []MarketMakerProtectionConfigResponse {
	t.Helper()
	liveTradingMarketMakerProtectionConfigMu.Lock()
	configs, err := e.GetMarketMakerProtectionConfig(t.Context(), &MarketMakerProtectionGroupRequest{IndexName: liveTradingIndexName})
	if err != nil {
		liveTradingMarketMakerProtectionConfigMu.Unlock()
		require.NoError(t, err, "GetMarketMakerProtectionConfig must not error")
	}
	restore := &SetMarketMakerProtectionConfigRequest{IndexName: liveTradingIndexName}
	for i := range configs {
		if configs[i].MarketMakerProtectionGroup == "" && !configs[i].BlockRFQ && configs[i].Interval != 0 {
			restore = &SetMarketMakerProtectionConfigRequest{
				IndexName:        liveTradingIndexName,
				Interval:         configs[i].Interval.Duration(),
				FrozenTime:       configs[i].FrozenTime.Duration(),
				QuantityLimit:    configs[i].QuantityLimit,
				DeltaLimit:       configs[i].DeltaLimit,
				VegaLimit:        configs[i].VegaLimit,
				MaxQuoteQuantity: configs[i].MaxQuoteQuantity,
			}
		}
	}
	t.Cleanup(func() {
		defer liveTradingMarketMakerProtectionConfigMu.Unlock()
		_, err := e.SetMarketMakerProtectionConfig(context.WithoutCancel(t.Context()), restore)
		assert.NoError(t, err, "SetMarketMakerProtectionConfig should restore the account's MMP configuration")
	})
	result, err := set(t.Context(), &SetMarketMakerProtectionConfigRequest{IndexName: liveTradingIndexName, Interval: time.Minute, FrozenTime: 10 * time.Second, QuantityLimit: 1, MaxQuoteQuantity: 0.1})
	require.NoError(t, err, "SetMarketMakerProtectionConfig must not error")
	return result
}

func TestBuy(t *testing.T) {
	t.Parallel()
	_, err := e.Buy(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "Buy must reject a nil request")
	_, err = e.Buy(t.Context(), &OrderRequest{Amount: 1, Type: OrderTypeLimit, Label: "gct", Price: 50000, TimeInForce: "good_til_day", TriggerPrice: 49000, TriggerOffset: 10, Trigger: "mark_price", Advanced: "usd", LinkedOrderType: "one_triggers_other", TriggerFillCondition: "first_hit"})
	require.ErrorIs(t, err, errInstrumentNameRequired, "Buy must reject an empty instrument name")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		result, err := e.Buy(t.Context(), newLiveTradingOrderRequest(t, DirectionBuy))
		require.NoError(t, err, "Buy must not error")
		assert.Equal(t, "open", result.Order.OrderState, "Buy should place a resting order")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.Buy(t.Context(), mockBuyRequest())
		require.NoError(t, err, "Buy must not error")
		assert.Equal(t, testPlacedOrderResponse(), result, "Buy should decode every field")
	})

	testSentRequests(t, (*Exchange).Buy, WebsocketAPI.Buy, `{"order":{},"trades":[]}`, []sentRequest[OrderRequest]{
		{
			"an iceberg order",
			&OrderRequest{InstrumentName: "BTC-PERPETUAL", Amount: 100, Contracts: 10, Type: OrderTypeLimit, Label: "gct", Price: 50000, TimeInForce: "good_til_day", DisplayAmount: 20, PostOnly: true, RejectPostOnly: true, MarketMakerProtection: true, ValidUntil: time.UnixMilli(1700000000123)},
			`private/buy {"instrument_name":"BTC-PERPETUAL","amount":100,"contracts":10,"type":"limit","label":"gct","price":50000,"time_in_force":"good_til_day","display_amount":20,"post_only":true,"reject_post_only":true,"mmp":true,"valid_until":1700000000123}`,
		},
		{
			"an option order priced in implied volatility",
			&OrderRequest{InstrumentName: "BTC-27NOV26-90000-C", Amount: 1, Type: OrderTypeLimit, Price: 45, ReduceOnly: true, Advanced: "implv"},
			`private/buy {"instrument_name":"BTC-27NOV26-90000-C","amount":1,"type":"limit","price":45,"post_only":false,"reduce_only":true,"advanced":"implv"}`,
		},
		{
			"an option order priced in USD",
			&OrderRequest{InstrumentName: "BTC-27NOV26-90000-C", Amount: 1, Type: OrderTypeLimit, Price: 500, Advanced: "usd", MarketMakerProtection: true},
			`private/buy {"instrument_name":"BTC-27NOV26-90000-C","amount":1,"type":"limit","price":500,"post_only":false,"advanced":"usd","mmp":true}`,
		},
		{
			"a stop limit order",
			&OrderRequest{InstrumentName: "BTC-PERPETUAL", Amount: 100, Type: OrderTypeStopLimit, Price: 51000, ReduceOnly: true, TriggerPrice: 50500, Trigger: "index_price"},
			`private/buy {"instrument_name":"BTC-PERPETUAL","amount":100,"type":"stop_limit","price":51000,"post_only":false,"reduce_only":true,"trigger_price":50500,"trigger":"index_price"}`,
		},
		{
			"a market order",
			&OrderRequest{InstrumentName: "BTC-PERPETUAL", Amount: 100, Type: OrderTypeMarket},
			`private/buy {"instrument_name":"BTC-PERPETUAL","amount":100,"type":"market","post_only":false}`,
		},
		{
			"a market limit order",
			&OrderRequest{InstrumentName: "BTC-PERPETUAL", Amount: 100, Type: OrderTypeMarketLimit},
			`private/buy {"instrument_name":"BTC-PERPETUAL","amount":100,"type":"market_limit","post_only":false}`,
		},
		{
			"a stop market order",
			&OrderRequest{InstrumentName: "BTC-PERPETUAL", Amount: 100, Type: OrderTypeStopMarket, TriggerPrice: 50500, Trigger: "mark_price"},
			`private/buy {"instrument_name":"BTC-PERPETUAL","amount":100,"type":"stop_market","post_only":false,"trigger_price":50500,"trigger":"mark_price"}`,
		},
		{
			"a take limit order",
			&OrderRequest{InstrumentName: "BTC-PERPETUAL", Amount: 100, Type: OrderTypeTakeLimit, Price: 51000, TriggerPrice: 50500, Trigger: "last_price"},
			`private/buy {"instrument_name":"BTC-PERPETUAL","amount":100,"type":"take_limit","price":51000,"post_only":false,"trigger_price":50500,"trigger":"last_price"}`,
		},
		{
			"a take market order",
			&OrderRequest{InstrumentName: "BTC-PERPETUAL", Amount: 100, Type: OrderTypeTakeMarket, TriggerPrice: 50500, Trigger: "index_price"},
			`private/buy {"instrument_name":"BTC-PERPETUAL","amount":100,"type":"take_market","post_only":false,"trigger_price":50500,"trigger":"index_price"}`,
		},
		{
			"a linked trailing stop",
			&OrderRequest{
				InstrumentName: "BTC-PERPETUAL", Contracts: 2, Type: OrderTypeTrailingStop, TriggerOffset: 50, Trigger: "mark_price", ValidUntil: time.UnixMilli(1700000000000),
				LinkedOrderType: "one_triggers_one_cancels_other", TriggerFillCondition: "incremental",
				OTOCOConfig: []SecondaryOrder{{Amount: 20, Direction: DirectionSell, Type: OrderTypeTakeLimit, Price: 90000, TriggerPrice: 89000, Trigger: "last_price", ReduceOnly: true}},
			},
			`private/buy {"instrument_name":"BTC-PERPETUAL","contracts":2,"type":"trailing_stop","post_only":false,"trigger_offset":50,"trigger":"mark_price","linked_order_type":"one_triggers_one_cancels_other","trigger_fill_condition":"incremental","otoco_config":[{"amount":20,"direction":"sell","type":"take_limit","price":90000,"reduce_only":true,"trigger_price":89000,"trigger":"last_price"}],"valid_until":1700000000000}`,
		},
		{
			"a linked order's secondary orders",
			&OrderRequest{
				InstrumentName: "BTC-PERPETUAL", Amount: 20, Price: 50000, LinkedOrderType: "one_triggers_other", TriggerFillCondition: "complete_fill",
				OTOCOConfig: []SecondaryOrder{
					{Amount: 10, Direction: DirectionSell, Type: OrderTypeTakeLimit, Label: "take", Price: 90000, ReduceOnly: true, TimeInForce: "good_til_day", PostOnly: true, RejectPostOnly: true, TriggerPrice: 89000, Trigger: "last_price"},
					{Amount: 5, Direction: DirectionSell, Type: OrderTypeTrailingStop, Label: "trail", ReduceOnly: true, TriggerOffset: 500, Trigger: "mark_price"},
					{Amount: 5, Direction: DirectionBuy, Label: "dip", Price: 40000, PostOnly: true},
				},
			},
			`private/buy {"instrument_name":"BTC-PERPETUAL","amount":20,"price":50000,"post_only":false,"linked_order_type":"one_triggers_other","trigger_fill_condition":"complete_fill","otoco_config":[` +
				`{"amount":10,"direction":"sell","type":"take_limit","label":"take","price":90000,"reduce_only":true,"time_in_force":"good_til_day","post_only":true,"reject_post_only":true,"trigger_price":89000,"trigger":"last_price"},` +
				`{"amount":5,"direction":"sell","type":"trailing_stop","label":"trail","reduce_only":true,"trigger_offset":500,"trigger":"mark_price"},` +
				`{"amount":5,"direction":"buy","label":"dip","price":40000,"post_only":true}]}`,
		},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).Buy(t.Context(), mockBuyRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "Buy should reject a null result")
	_, err = newUnavailableServerExchange(t).Buy(t.Context(), mockBuyRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "Buy should return the request failure")
}

func TestPlaceOrder(t *testing.T) {
	t.Parallel()
	_, err := e.placeOrder(t.Context(), "private/buy", nil, false)
	require.ErrorIs(t, err, common.ErrNilPointer, "placeOrder must reject a nil request")
	arg := &OrderRequest{InstrumentName: "BTC-PERPETUAL", Amount: 10, Type: "limit", Price: 10, ValidUntil: time.UnixMilli(1700000000000)}
	for _, method := range []string{"private/buy", "private/sell"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
				return `{"jsonrpc":"2.0","result":{"order":{"order_id":"1","instrument_name":"BTC-PERPETUAL"},"trades":[{"trade_id":"2"}]}}`
			})
			result, err := ex.placeOrder(t.Context(), method, arg, false)
			require.NoErrorf(t, err, "placeOrder must not error for %s", method)
			assert.Equalf(t, &OrderWithTradesResponse{Order: OrderResponse{OrderID: "1", InstrumentName: "BTC-PERPETUAL"}, Trades: []UserTradeResponse{{TradeID: "2"}}}, result, "placeOrder should return the placed order and its trades for %s", method)
			exp := method + ` {"instrument_name":"BTC-PERPETUAL","amount":10,"type":"limit","price":10,"post_only":false,"valid_until":1700000000000}`
			assert.Equalf(t, []string{exp}, sent(), "placeOrder should send the whole order once, its validity in Unix milliseconds, for %s", method)
		})
		t.Run(method+" with one order cancelling the other", func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
				return `{"jsonrpc":"2.0","result":` + mockOneCancelsOtherResult + `}`
			})
			result, err := ex.placeOrder(t.Context(), method, mockOneCancelsOtherRequest(), false)
			require.NoErrorf(t, err, "placeOrder must not error for %s", method)
			assert.Equalf(t, testOneCancelsOtherResponse(), result, "placeOrder should return both of the orders placed and their trades for %s", method)
			assert.Equalf(t, []string{method + " " + mockOneCancelsOtherParams}, sent(), "placeOrder should send the pair once for %s", method)
		})
	}
	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).placeOrder(t.Context(), "private/buy", arg, false)
	assert.ErrorIs(t, err, common.ErrNoResponse, "placeOrder should reject a null result")
	_, err = newUnavailableServerExchange(t).placeOrder(t.Context(), "private/sell", arg, false)
	assert.ErrorIs(t, err, request.ErrBadStatus, "placeOrder should return the request failure")
}

func TestGetOrdersByLabel(t *testing.T) {
	t.Parallel()
	_, err := e.getOrdersByLabel(t.Context(), "private/get_open_orders_by_label", nil, false)
	require.ErrorIs(t, err, common.ErrNilPointer, "getOrdersByLabel must reject a nil request")
	_, err = e.getOrdersByLabel(t.Context(), "private/get_open_orders_by_label", &OrdersByLabelRequest{Label: "label"}, false)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "getOrdersByLabel must reject an empty currency")
	_, err = e.getOrdersByLabel(t.Context(), "private/get_open_orders_by_label", &OrdersByLabelRequest{Currency: currency.BTC}, false)
	require.ErrorIs(t, err, errLabelRequired, "getOrdersByLabel must reject an empty label")
	for _, method := range []string{"private/get_open_orders_by_label", "private/get_order_state_by_label"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sentMethod, sentParams string
			ex := newWrapperServerExchange(t, func(m string, params json.RawMessage) string {
				mu.Lock()
				sentMethod, sentParams = m, string(params)
				mu.Unlock()
				return `{"jsonrpc":"2.0","result":[{"order_id":"1","instrument_name":"BTC-PERPETUAL","label":"label"}]}`
			})
			result, err := ex.getOrdersByLabel(t.Context(), method, &OrdersByLabelRequest{Currency: currency.BTC, Label: "label"}, false)
			require.NoErrorf(t, err, "getOrdersByLabel must not error for %s", method)
			assert.Equalf(t, []OrderResponse{{OrderID: "1", InstrumentName: "BTC-PERPETUAL", Label: "label"}}, result, "getOrdersByLabel should decode the orders for %s", method)
			mu.Lock()
			defer mu.Unlock()
			assert.Equalf(t, method, sentMethod, "getOrdersByLabel should send the method given, %s", method)
			assert.JSONEqf(t, `{"currency":"BTC","label":"label"}`, sentParams, "getOrdersByLabel should send the currency and label for %s", method)
		})
	}
	_, err = newUnavailableServerExchange(t).getOrdersByLabel(t.Context(), "private/get_order_state_by_label", &OrdersByLabelRequest{Currency: currency.BTC, Label: "label"}, false)
	assert.ErrorIs(t, err, request.ErrBadStatus, "getOrdersByLabel should return the request failure")
}

func TestCancelOrderByID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelOrderByID(t.Context(), "")
	require.ErrorIs(t, err, errOrderIDRequired, "CancelOrderByID must reject an empty order ID")

	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, sent := newUnknownOrderExchange(t, func(string) string { return orderNotFoundReply })
		result, err := ex.CancelOrderByID(t.Context(), "1")
		requireOrderNotFound(t, err, "CancelOrderByID")
		assert.Nil(t, result, "CancelOrderByID should return no order with the refusal")
		if mockTests {
			assert.Equal(t, []string{`private/cancel {"order_id":"1"}`}, sent(), "CancelOrderByID should send one cancel of order ID 1")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, sent := newRecordedReplyExchange(t)
		result, err := ex.CancelOrderByID(t.Context(), mockCancelOrderID)
		require.NoError(t, err, "CancelOrderByID must not error")
		assert.Equal(t, testCancelledOrder(), result, "CancelOrderByID should decode every field")
		assert.Equal(t, []string{`private/cancel {"order_id":"` + mockCancelOrderID + `"}`}, sent(), "CancelOrderByID should send one cancel of the order")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelOrderByID(t.Context(), mockCancelOrderID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelOrderByID should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelOrderByID(t.Context(), mockCancelOrderID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelOrderByID should return the request failure")
}

// Not parallel: its live case cancels every open order in its scope, including those other live tests place and then cancel themselves
func TestCancelAll(t *testing.T) {
	_, err := e.CancelAll(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelAll must reject a nil request")
	_, err = e.CancelAll(t.Context(), &CancelAllRequest{Detailed: true, IncludeStarbaseOrders: true})
	require.ErrorIs(t, err, errStarbaseOrdersWithDetailed, "CancelAll must reject Starbase orders with a detailed response")

	t.Run("live API", func(t *testing.T) {
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.CancelAll(t.Context(), &CancelAllRequest{})
		assert.NoError(t, err, "CancelAll should not error")
	})

	t.Run("mocked", func(t *testing.T) {
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CancelAll(t.Context(), &CancelAllRequest{})
		require.NoError(t, err, "CancelAll must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "CancelAll should decode the count")

		result, err = e.CancelAll(t.Context(), &CancelAllRequest{Detailed: true})
		require.NoError(t, err, "CancelAll must not error with a detailed response")
		assert.Equal(t, testDetailedCancelAllResponse(), result, "CancelAll should decode every field of the execution reports")
	})

	testSentRequests(t, (*Exchange).CancelAll, WebsocketAPI.CancelAll, "0", []sentRequest[CancelAllRequest]{
		{"every parameter Starbase orders take", &CancelAllRequest{FreezeQuotes: true, IncludeStarbaseOrders: true}, `private/cancel_all {"freeze_quotes":true,"include_starbase_orders":true}`},
		{"freezing quotes alone", &CancelAllRequest{FreezeQuotes: true}, `private/cancel_all {"freeze_quotes":true}`},
		{"Starbase orders alone", &CancelAllRequest{IncludeStarbaseOrders: true}, `private/cancel_all {"include_starbase_orders":true}`},
	})
	testSentRequests(t, (*Exchange).CancelAll, WebsocketAPI.CancelAll, "[]", []sentRequest[CancelAllRequest]{
		{"every parameter a detailed reply takes", &CancelAllRequest{Detailed: true, FreezeQuotes: true}, `private/cancel_all {"detailed":true,"freeze_quotes":true}`},
		{"a detailed reply alone", &CancelAllRequest{Detailed: true}, `private/cancel_all {"detailed":true}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelAll(t.Context(), &CancelAllRequest{})
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelAll should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelAll(t.Context(), &CancelAllRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelAll should return the request failure")
}

// Not parallel: its live case cancels every open order in its scope, including those other live tests place and then cancel themselves
func TestCancelAllByCurrency(t *testing.T) {
	_, err := e.CancelAllByCurrency(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelAllByCurrency must reject a nil request")
	_, err = e.CancelAllByCurrency(t.Context(), &CancelAllByCurrencyRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "CancelAllByCurrency must reject an empty currency")
	_, err = e.CancelAllByCurrency(t.Context(), &CancelAllByCurrencyRequest{Currency: currency.BTC, Kind: "perpetual"})
	require.ErrorIs(t, err, errInvalidKind, "CancelAllByCurrency must reject an undocumented kind")
	_, err = e.CancelAllByCurrency(t.Context(), &CancelAllByCurrencyRequest{Currency: currency.BTC, Type: "market"})
	require.ErrorIs(t, err, errInvalidCancelOrderType, "CancelAllByCurrency must reject an undocumented order type")

	t.Run("live API", func(t *testing.T) {
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.CancelAllByCurrency(t.Context(), &CancelAllByCurrencyRequest{Currency: currency.BTC, Kind: KindFuture})
		assert.NoError(t, err, "CancelAllByCurrency should not error")
	})

	t.Run("mocked", func(t *testing.T) {
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CancelAllByCurrency(t.Context(), mockCancelAllByCurrencyRequest())
		require.NoError(t, err, "CancelAllByCurrency must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "CancelAllByCurrency should decode the count")
	})

	testSentRequests(t, (*Exchange).CancelAllByCurrency, WebsocketAPI.CancelAllByCurrency, "0", []sentRequest[CancelAllByCurrencyRequest]{
		{"a kind alone", &CancelAllByCurrencyRequest{Currency: currency.ETH, Kind: KindSpot}, `private/cancel_all_by_currency {"currency":"ETH","kind":"spot"}`},
		{"every combo", &CancelAllByCurrencyRequest{Currency: currency.BTC, Kind: "combo"}, `private/cancel_all_by_currency {"currency":"BTC","kind":"combo"}`},
		{"a type alone", &CancelAllByCurrencyRequest{Currency: currency.ETH, Type: OrderTypeTrailingStop}, `private/cancel_all_by_currency {"currency":"ETH","type":"trailing_stop"}`},
		{"freezing quotes alone", &CancelAllByCurrencyRequest{Currency: currency.BTC, FreezeQuotes: true}, `private/cancel_all_by_currency {"currency":"BTC","freeze_quotes":true}`},
	})
	testSentRequests(t, (*Exchange).CancelAllByCurrency, WebsocketAPI.CancelAllByCurrency, "[]", []sentRequest[CancelAllByCurrencyRequest]{
		{"every parameter", &CancelAllByCurrencyRequest{Currency: currency.BTC, Kind: KindOption, Type: OrderTypeLimit, Detailed: true, FreezeQuotes: true}, `private/cancel_all_by_currency {"currency":"BTC","kind":"option","type":"limit","detailed":true,"freeze_quotes":true}`},
		{"a detailed reply alone", &CancelAllByCurrencyRequest{Currency: currency.BTC, Detailed: true}, `private/cancel_all_by_currency {"currency":"BTC","detailed":true}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelAllByCurrency(t.Context(), mockCancelAllByCurrencyRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelAllByCurrency should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelAllByCurrency(t.Context(), mockCancelAllByCurrencyRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelAllByCurrency should return the request failure")
}

// Not parallel: its live case cancels every open order in its scope, including those other live tests place and then cancel themselves
func TestCancelAllByCurrencyPair(t *testing.T) {
	_, err := e.CancelAllByCurrencyPair(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelAllByCurrencyPair must reject a nil request")
	_, err = e.CancelAllByCurrencyPair(t.Context(), &CancelAllByCurrencyPairRequest{Kind: KindFuture, Type: OrderTypeLimit})
	require.ErrorIs(t, err, errCancelCurrencyPairRequired, "CancelAllByCurrencyPair must reject an empty currency pair")
	_, err = e.CancelAllByCurrencyPair(t.Context(), &CancelAllByCurrencyPairRequest{CurrencyPair: "btc_usd", Kind: "perpetual"})
	require.ErrorIs(t, err, errInvalidKind, "CancelAllByCurrencyPair must reject an undocumented kind")
	_, err = e.CancelAllByCurrencyPair(t.Context(), &CancelAllByCurrencyPairRequest{CurrencyPair: "btc_usd", Type: "market"})
	require.ErrorIs(t, err, errInvalidCancelOrderType, "CancelAllByCurrencyPair must reject an undocumented order type")

	t.Run("live API", func(t *testing.T) {
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.CancelAllByCurrencyPair(t.Context(), &CancelAllByCurrencyPairRequest{CurrencyPair: liveTradingIndexName, Kind: KindFuture})
		assert.NoError(t, err, "CancelAllByCurrencyPair should not error")
	})

	t.Run("mocked", func(t *testing.T) {
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CancelAllByCurrencyPair(t.Context(), mockCancelAllByCurrencyPairRequest())
		require.NoError(t, err, "CancelAllByCurrencyPair must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "CancelAllByCurrencyPair should decode the count")
	})

	testSentRequests(t, (*Exchange).CancelAllByCurrencyPair, WebsocketAPI.CancelAllByCurrencyPair, "0", []sentRequest[CancelAllByCurrencyPairRequest]{
		{"a kind alone", &CancelAllByCurrencyPairRequest{CurrencyPair: "eth_usdc", Kind: KindSpot}, `private/cancel_all_by_currency_pair {"currency_pair":"eth_usdc","kind":"spot"}`},
		{"every combo", &CancelAllByCurrencyPairRequest{CurrencyPair: "btc_usd", Kind: "combo"}, `private/cancel_all_by_currency_pair {"currency_pair":"btc_usd","kind":"combo"}`},
		{"a type alone", &CancelAllByCurrencyPairRequest{CurrencyPair: "eth_usdc", Type: "trigger_all"}, `private/cancel_all_by_currency_pair {"currency_pair":"eth_usdc","type":"trigger_all"}`},
		{"freezing quotes alone", &CancelAllByCurrencyPairRequest{CurrencyPair: "btc_usd", FreezeQuotes: true}, `private/cancel_all_by_currency_pair {"currency_pair":"btc_usd","freeze_quotes":true}`},
	})
	testSentRequests(t, (*Exchange).CancelAllByCurrencyPair, WebsocketAPI.CancelAllByCurrencyPair, "[]", []sentRequest[CancelAllByCurrencyPairRequest]{
		{"every parameter", &CancelAllByCurrencyPairRequest{CurrencyPair: "btc_usd", Kind: KindFuture, Type: OrderTypeLimit, Detailed: true, FreezeQuotes: true}, `private/cancel_all_by_currency_pair {"currency_pair":"btc_usd","kind":"future","type":"limit","detailed":true,"freeze_quotes":true}`},
		{"a detailed reply alone", &CancelAllByCurrencyPairRequest{CurrencyPair: "btc_usd", Detailed: true}, `private/cancel_all_by_currency_pair {"currency_pair":"btc_usd","detailed":true}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelAllByCurrencyPair(t.Context(), mockCancelAllByCurrencyPairRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelAllByCurrencyPair should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelAllByCurrencyPair(t.Context(), mockCancelAllByCurrencyPairRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelAllByCurrencyPair should return the request failure")
}

// Not parallel: its live case cancels every open order in its scope, including those other live tests place and then cancel themselves
func TestCancelAllByInstrument(t *testing.T) {
	_, err := e.CancelAllByInstrument(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelAllByInstrument must reject a nil request")
	_, err = e.CancelAllByInstrument(t.Context(), &CancelAllByInstrumentRequest{Type: OrderTypeLimit})
	require.ErrorIs(t, err, errInstrumentNameRequired, "CancelAllByInstrument must reject an empty instrument name")
	_, err = e.CancelAllByInstrument(t.Context(), &CancelAllByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Type: "market"})
	require.ErrorIs(t, err, errInvalidCancelOrderType, "CancelAllByInstrument must reject an undocumented order type")

	t.Run("live API", func(t *testing.T) {
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.CancelAllByInstrument(t.Context(), &CancelAllByInstrumentRequest{InstrumentName: liveTradingInstrument})
		assert.NoError(t, err, "CancelAllByInstrument should not error")
	})

	t.Run("mocked", func(t *testing.T) {
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CancelAllByInstrument(t.Context(), mockCancelAllByInstrumentRequest())
		require.NoError(t, err, "CancelAllByInstrument must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "CancelAllByInstrument should decode the count")
	})

	testSentRequests(t, (*Exchange).CancelAllByInstrument, WebsocketAPI.CancelAllByInstrument, "0", []sentRequest[CancelAllByInstrumentRequest]{
		{"a type alone", &CancelAllByInstrumentRequest{InstrumentName: "ETH-PERPETUAL", Type: "stop"}, `private/cancel_all_by_instrument {"instrument_name":"ETH-PERPETUAL","type":"stop"}`},
		{"combos alone", &CancelAllByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", IncludeCombos: true}, `private/cancel_all_by_instrument {"instrument_name":"BTC-PERPETUAL","include_combos":true}`},
		{"freezing quotes alone", &CancelAllByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", FreezeQuotes: true}, `private/cancel_all_by_instrument {"instrument_name":"BTC-PERPETUAL","freeze_quotes":true}`},
	})
	testSentRequests(t, (*Exchange).CancelAllByInstrument, WebsocketAPI.CancelAllByInstrument, "[]", []sentRequest[CancelAllByInstrumentRequest]{
		{"every parameter", &CancelAllByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Type: OrderTypeLimit, Detailed: true, IncludeCombos: true, FreezeQuotes: true}, `private/cancel_all_by_instrument {"instrument_name":"BTC-PERPETUAL","type":"limit","detailed":true,"include_combos":true,"freeze_quotes":true}`},
		{"a detailed reply alone", &CancelAllByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Detailed: true}, `private/cancel_all_by_instrument {"instrument_name":"BTC-PERPETUAL","detailed":true}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelAllByInstrument(t.Context(), mockCancelAllByInstrumentRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelAllByInstrument should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelAllByInstrument(t.Context(), mockCancelAllByInstrumentRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelAllByInstrument should return the request failure")
}

// Not parallel: its live case cancels every open order in its scope, including those other live tests place and then cancel themselves
func TestCancelAllByKindOrType(t *testing.T) {
	_, err := e.CancelAllByKindOrType(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelAllByKindOrType must reject a nil request")
	_, err = e.CancelAllByKindOrType(t.Context(), &CancelAllByKindOrTypeRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "CancelAllByKindOrType must reject an empty currency list")
	for name, currencies := range map[string][]currency.Code{
		"an empty currency alone":         {currency.EMPTYCODE},
		"an empty currency after another": {currency.BTC, currency.EMPTYCODE},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := e.CancelAllByKindOrType(t.Context(), &CancelAllByKindOrTypeRequest{Currencies: currencies})
			assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "CancelAllByKindOrType should reject a list holding an empty currency")
		})
	}
	_, err = e.CancelAllByKindOrType(t.Context(), &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC}, Kind: "perpetual"})
	require.ErrorIs(t, err, errInvalidKind, "CancelAllByKindOrType must reject an undocumented kind")
	_, err = e.CancelAllByKindOrType(t.Context(), &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC}, Type: "market"})
	require.ErrorIs(t, err, errInvalidCancelOrderType, "CancelAllByKindOrType must reject an undocumented order type")
	_, err = e.CancelAllByKindOrType(t.Context(), &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC}, Detailed: true, IncludeStarbaseOrders: true})
	require.ErrorIs(t, err, errStarbaseOrdersWithDetailed, "CancelAllByKindOrType must reject Starbase orders with a detailed response")

	// The cases run serially and in order on one exchange, so a request that keeps the parameters of the one before fails
	ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":0}`)
	for _, tc := range []struct {
		name       string
		currencies []currency.Code
		exp        string
	}{
		{name: "any currency", currencies: []currency.Code{currency.NewCode("any")}, exp: `{"currency":"any"}`},
		{name: "one currency", currencies: []currency.Code{currency.BTC}, exp: `{"currency":"BTC"}`},
		{name: "currency list", currencies: []currency.Code{currency.BTC, currency.ETH}, exp: `{"currency":["BTC","ETH"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ex.CancelAllByKindOrType(t.Context(), &CancelAllByKindOrTypeRequest{Currencies: tc.currencies})
			require.NoErrorf(t, err, "CancelAllByKindOrType must not error for currencies %s", tc.currencies)
			assert.JSONEqf(t, tc.exp, lastParams(), "CancelAllByKindOrType should send currencies %s as a single currency or a list", tc.currencies)
		})
	}

	t.Run("live API", func(t *testing.T) {
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.CancelAllByKindOrType(t.Context(), &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC}, Kind: KindFuture})
		assert.NoError(t, err, "CancelAllByKindOrType should not error")
	})

	t.Run("mocked", func(t *testing.T) {
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CancelAllByKindOrType(t.Context(), mockCancelAllByKindOrTypeRequest())
		require.NoError(t, err, "CancelAllByKindOrType must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "CancelAllByKindOrType should decode the count")
	})

	testSentRequests(t, (*Exchange).CancelAllByKindOrType, WebsocketAPI.CancelAllByKindOrType, "0", []sentRequest[CancelAllByKindOrTypeRequest]{
		{"every parameter Starbase orders take", &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC}, Type: "all", FreezeQuotes: true, IncludeStarbaseOrders: true}, `private/cancel_all_by_kind_or_type {"type":"all","freeze_quotes":true,"include_starbase_orders":true,"currency":"BTC"}`},
		{"a kind alone", &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC}, Kind: KindOption}, `private/cancel_all_by_kind_or_type {"kind":"option","currency":"BTC"}`},
		{"every combo", &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC}, Kind: "combo"}, `private/cancel_all_by_kind_or_type {"kind":"combo","currency":"BTC"}`},
		{"a type alone", &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC}, Type: "take"}, `private/cancel_all_by_kind_or_type {"type":"take","currency":"BTC"}`},
		{"freezing quotes alone, for several currencies", &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC, currency.ETH}, FreezeQuotes: true}, `private/cancel_all_by_kind_or_type {"freeze_quotes":true,"currency":["BTC","ETH"]}`},
		{"Starbase orders alone, for several currencies", &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC, currency.ETH}, IncludeStarbaseOrders: true}, `private/cancel_all_by_kind_or_type {"include_starbase_orders":true,"currency":["BTC","ETH"]}`},
	})
	testSentRequests(t, (*Exchange).CancelAllByKindOrType, WebsocketAPI.CancelAllByKindOrType, "[]", []sentRequest[CancelAllByKindOrTypeRequest]{
		{"every parameter a detailed reply takes", &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC}, Kind: KindFuture, Type: OrderTypeLimit, Detailed: true, FreezeQuotes: true}, `private/cancel_all_by_kind_or_type {"kind":"future","type":"limit","detailed":true,"freeze_quotes":true,"currency":"BTC"}`},
		{"a detailed reply alone, for several currencies", &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{currency.BTC, currency.ETH}, Detailed: true}, `private/cancel_all_by_kind_or_type {"detailed":true,"currency":["BTC","ETH"]}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelAllByKindOrType(t.Context(), mockCancelAllByKindOrTypeRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelAllByKindOrType should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelAllByKindOrType(t.Context(), mockCancelAllByKindOrTypeRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelAllByKindOrType should return the request failure")
}

func TestCancelByLabel(t *testing.T) {
	t.Parallel()
	_, err := e.CancelByLabel(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelByLabel must reject a nil request")
	_, err = e.CancelByLabel(t.Context(), &CancelByLabelRequest{})
	require.ErrorIs(t, err, errLabelRequired, "CancelByLabel must reject an empty label")

	t.Run("a label no order has", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		// Deribit's documentation gives the number of orders cancelled as its answer, so a label no order has is taken to
		// cancel none rather than be refused; this has not been checked against Deribit itself
		ex, sent := newUnknownOrderExchange(t, func(string) string { return `{"jsonrpc":"2.0","result":0}` })
		result, err := ex.CancelByLabel(t.Context(), &CancelByLabelRequest{Label: liveForeignName, Currency: currency.BTC})
		require.NoError(t, err, "CancelByLabel must not error for a label no order has")
		assert.Equal(t, &CancelAllResponse{}, result, "CancelByLabel should cancel nothing for a label no order has")
		if mockTests {
			assert.Equal(t, []string{`private/cancel_by_label {"label":"` + liveForeignName + `","currency":"BTC"}`}, sent(), "CancelByLabel should send one cancel of the label's BTC orders")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, sent := newRecordedReplyExchange(t)
		result, err := ex.CancelByLabel(t.Context(), mockCancelByLabelRequest())
		require.NoError(t, err, "CancelByLabel must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "CancelByLabel should decode the count")
		assert.Equal(t, []string{`private/cancel_by_label {"label":"label"}`}, sent(), "CancelByLabel should send one cancel of the label's orders")
	})

	testSentRequests(t, (*Exchange).CancelByLabel, WebsocketAPI.CancelByLabel, "0", []sentRequest[CancelByLabelRequest]{
		{"a currency alone", &CancelByLabelRequest{Label: "gct", Currency: currency.ETH}, `private/cancel_by_label {"label":"gct","currency":"ETH"}`},
		{"a label of the 64 characters Deribit allows", &CancelByLabelRequest{Label: strings.Repeat("gct-", 16)}, `private/cancel_by_label {"label":"` + strings.Repeat("gct-", 16) + `"}`},
	})
	testSentRequests(t, (*Exchange).CancelByLabel, WebsocketAPI.CancelByLabel, "[]", []sentRequest[CancelByLabelRequest]{
		{"every parameter", &CancelByLabelRequest{Label: "gct", Currency: currency.BTC, Detailed: true}, `private/cancel_by_label {"label":"gct","currency":"BTC","detailed":true}`},
		{"a detailed reply alone", &CancelByLabelRequest{Label: "gct", Detailed: true}, `private/cancel_by_label {"label":"gct","detailed":true}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelByLabel(t.Context(), mockCancelByLabelRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelByLabel should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelByLabel(t.Context(), mockCancelByLabelRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelByLabel should return the request failure")
}

func TestCancelQuotes(t *testing.T) {
	t.Parallel()
	_, err := e.CancelQuotes(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelQuotes must reject a nil request")
	_, err = e.CancelQuotes(t.Context(), &CancelQuotesRequest{CancelType: "label"})
	require.ErrorIs(t, err, errInvalidCancelQuotesType, "CancelQuotes must reject an undocumented cancel type")

	// The cases run serially and in order on one exchange, so a request that keeps the delta bounds of the one before fails
	ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":0}`)
	for _, tc := range []struct {
		arg *CancelQuotesRequest
		exp string
	}{
		{arg: &CancelQuotesRequest{CancelType: "delta", MinDelta: -0.5}, exp: `{"cancel_type":"delta","min_delta":-0.5,"max_delta":0}`},
		{arg: &CancelQuotesRequest{CancelType: "currency", Currency: currency.BTC, MinDelta: 0.4}, exp: `{"cancel_type":"currency","currency":"BTC"}`},
	} {
		t.Run(tc.arg.CancelType, func(t *testing.T) {
			_, err := ex.CancelQuotes(t.Context(), tc.arg)
			require.NoErrorf(t, err, "CancelQuotes must not error for cancel type %s", tc.arg.CancelType)
			assert.JSONEqf(t, tc.exp, lastParams(), "CancelQuotes should send the delta bounds, zero ones included, for cancel type %s alone", tc.arg.CancelType)
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		result, err := e.CancelQuotes(t.Context(), &CancelQuotesRequest{CancelType: "quote_set_id", QuoteSetID: liveForeignName, Currency: currency.BTC})
		if requireAnsweredOnMerits(t, err, "CancelQuotes") {
			assert.Zero(t, result.CancelledCount, "CancelQuotes should cancel nothing in a quote set no account has")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CancelQuotes(t.Context(), mockCancelQuotesRequest())
		require.NoError(t, err, "CancelQuotes must not error")
		assert.Equal(t, &CancelAllResponse{CancelledCount: 4}, result, "CancelQuotes should decode the count")
	})

	testSentRequests(t, (*Exchange).CancelQuotes, WebsocketAPI.CancelQuotes, "0", []sentRequest[CancelQuotesRequest]{
		{"an instrument, freezing quotes", &CancelQuotesRequest{CancelType: "instrument", FreezeQuotes: true, InstrumentName: "BTC-PERPETUAL"}, `private/cancel_quotes {"cancel_type":"instrument","freeze_quotes":true,"instrument_name":"BTC-PERPETUAL"}`},
		{"a currency pair", &CancelQuotesRequest{CancelType: "currency_pair", CurrencyPair: "btc_usd"}, `private/cancel_quotes {"cancel_type":"currency_pair","currency_pair":"btc_usd"}`},
		{"a range of deltas in a currency", &CancelQuotesRequest{CancelType: "delta", MinDelta: 0.4, MaxDelta: 0.6, Currency: currency.BTC}, `private/cancel_quotes {"cancel_type":"delta","currency":"BTC","min_delta":0.4,"max_delta":0.6}`},
		{"every quote", &CancelQuotesRequest{CancelType: "all"}, `private/cancel_quotes {"cancel_type":"all"}`},
	})
	testSentRequests(t, (*Exchange).CancelQuotes, WebsocketAPI.CancelQuotes, "[]", []sentRequest[CancelQuotesRequest]{
		{"a quote set in a currency with a detailed reply", &CancelQuotesRequest{CancelType: "quote_set_id", Detailed: true, QuoteSetID: "futures", Currency: currency.BTC}, `private/cancel_quotes {"cancel_type":"quote_set_id","detailed":true,"quote_set_id":"futures","currency":"BTC"}`},
		{"a kind of instrument in a currency", &CancelQuotesRequest{CancelType: "instrument_kind", Detailed: true, FreezeQuotes: true, Kind: KindOption, Currency: currency.ETH}, `private/cancel_quotes {"cancel_type":"instrument_kind","detailed":true,"freeze_quotes":true,"kind":"option","currency":"ETH"}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelQuotes(t.Context(), mockCancelQuotesRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelQuotes should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelQuotes(t.Context(), mockCancelQuotesRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelQuotes should return the request failure")
}

func TestClosePosition(t *testing.T) {
	t.Parallel()
	_, err := e.ClosePosition(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ClosePosition must reject a nil request")
	_, err = e.ClosePosition(t.Context(), &ClosePositionRequest{Type: "market"})
	require.ErrorIs(t, err, errInstrumentNameRequired, "ClosePosition must reject an empty instrument name")
	for _, orderType := range []string{"", "stop_market", "Market"} {
		t.Run("order type "+subtestName(orderType), func(t *testing.T) {
			t.Parallel()
			_, err := e.ClosePosition(t.Context(), &ClosePositionRequest{InstrumentName: "BTC-PERPETUAL", Type: orderType})
			assert.ErrorIsf(t, err, errInvalidOrderType, "ClosePosition should reject the order type %q, as it takes limit or market alone", orderType)
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.ClosePosition(t.Context(), newLiveTradingClosePositionRequest(t))
		requireAnsweredOnMerits(t, err, "ClosePosition")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.ClosePosition(t.Context(), mockClosePositionRequest())
		require.NoError(t, err, "ClosePosition must not error")
		assert.Equal(t, testPlacedOrderResponse(), result, "ClosePosition should decode every field")
	})

	testSentRequests(t, (*Exchange).ClosePosition, WebsocketAPI.ClosePosition, `{"order":{},"trades":[]}`, []sentRequest[ClosePositionRequest]{
		{"with a limit order", &ClosePositionRequest{InstrumentName: "BTC-PERPETUAL", Type: "limit", Price: 50000}, `private/close_position {"instrument_name":"BTC-PERPETUAL","type":"limit","price":50000}`},
		{"with a market order", &ClosePositionRequest{InstrumentName: "BTC-PERPETUAL", Type: "market"}, `private/close_position {"instrument_name":"BTC-PERPETUAL","type":"market"}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).ClosePosition(t.Context(), mockClosePositionRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "ClosePosition should reject a null result")
	_, err = newUnavailableServerExchange(t).ClosePosition(t.Context(), mockClosePositionRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "ClosePosition should return the request failure")
}

func TestEditOrder(t *testing.T) {
	t.Parallel()
	_, err := e.EditOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "EditOrder must reject a nil request")
	_, err = e.EditOrder(t.Context(), &EditOrderRequest{Amount: 1, Advanced: "usd"})
	require.ErrorIs(t, err, errOrderIDRequired, "EditOrder must reject an empty order ID")
	for _, tc := range []struct {
		name string
		arg  *EditOrderRequest
	}{
		{"no size with every other number", &EditOrderRequest{Price: 50000, TriggerPrice: 49000, TriggerOffset: 10, DisplayAmount: 5}},
		{"a negative amount beside contracts", &EditOrderRequest{Amount: -10, Contracts: 1}},
		{"negative contracts beside an amount", &EditOrderRequest{Amount: 10, Contracts: -1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.arg.OrderID = "94166"
			_, err := e.EditOrder(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, errInvalidAmount, "EditOrder should reject %s", tc.name)
		})
	}
	_, err = e.EditOrder(t.Context(), &EditOrderRequest{OrderID: "94166", Amount: 1, Advanced: "usdc"})
	require.ErrorIs(t, err, errInvalidAdvancedOrderType, "EditOrder must reject an undocumented advanced order type")

	t.Run("post only setting", func(t *testing.T) {
		t.Parallel()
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
				t.Parallel()
				ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{"order":{"order_id":"94166",`+tc.reply+`},"trades":[]}}`)
				result, err := ex.EditOrder(t.Context(), &EditOrderRequest{OrderID: "94166", Amount: 1, Price: 30100, PostOnly: tc.postOnly, RejectPostOnly: tc.rejectPostOnly})
				require.NoError(t, err, "EditOrder must not error")
				assert.JSONEqf(t, tc.exp, lastParams(), "EditOrder should send post_only only as set, for post_only %s", tc.name)
				assert.Equalf(t, tc.expPostOnly, result.Order.PostOnly, "EditOrder should return the post-only setting Deribit reports, for post_only %s", tc.name)
				assert.Equalf(t, tc.expRejectPostOnly, result.Order.RejectPostOnly, "EditOrder should return the reject mode Deribit reports, for post_only %s", tc.name)
			})
		}
	})

	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, sent := newUnknownOrderExchange(t, func(string) string { return orderNotFoundReply })
		result, err := ex.EditOrder(t.Context(), &EditOrderRequest{OrderID: "1", Amount: liveTradingOrderAmount, Price: 1000})
		requireOrderNotFound(t, err, "EditOrder")
		assert.Nil(t, result, "EditOrder should return no order with the refusal")
		if mockTests {
			assert.Equal(t, []string{`private/edit {"order_id":"1","amount":10,"price":1000}`}, sent(), "EditOrder should send one edit of order ID 1")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, sent := newRecordedReplyExchange(t)
		result, err := ex.EditOrder(t.Context(), mockEditOrderRequest())
		require.NoError(t, err, "EditOrder must not error")
		assert.Equal(t, testEditedOrderResponse(), result, "EditOrder should decode every field")
		assert.Equal(t, []string{`private/edit {"order_id":"438994","amount":4,"price":222,"advanced":"implv"}`}, sent(), "EditOrder should send one edit of the order, priced in implied volatility")
	})

	testSentRequests(t, (*Exchange).EditOrder, WebsocketAPI.EditOrder, `{"order":{},"trades":[]}`, []sentRequest[EditOrderRequest]{
		{"contracts, a trigger offset and a display amount", &EditOrderRequest{OrderID: "94166", Contracts: 15, Price: 50000, TriggerOffset: 10, ValidUntil: time.UnixMilli(1700000000000), DisplayAmount: 5}, `private/edit {"order_id":"94166","contracts":15,"price":50000,"trigger_offset":10,"display_amount":5,"valid_until":1700000000000}`},
		{"an option order priced in USD", &EditOrderRequest{OrderID: "17", Amount: 1, Price: 500, ReduceOnly: true, Advanced: "usd", MarketMakerProtection: true}, `private/edit {"order_id":"17","amount":1,"price":500,"reduce_only":true,"advanced":"usd","mmp":true}`},
		{"a stop limit order", &EditOrderRequest{OrderID: "17", Amount: 100, Price: 9000, TriggerPrice: 8900}, `private/edit {"order_id":"17","amount":100,"price":9000,"trigger_price":8900}`},
		{"a reduce only order", &EditOrderRequest{OrderID: "17", Amount: 100, ReduceOnly: true}, `private/edit {"order_id":"17","amount":100,"reduce_only":true}`},
		{"an order under market maker protection", &EditOrderRequest{OrderID: "17", Amount: 100, MarketMakerProtection: true}, `private/edit {"order_id":"17","amount":100,"mmp":true}`},
		{"an option order priced in implied volatility", &EditOrderRequest{OrderID: "17", Amount: 1, Price: 45, Advanced: "implv"}, `private/edit {"order_id":"17","amount":1,"price":45,"advanced":"implv"}`},
		{"an edit valid until a millisecond", &EditOrderRequest{OrderID: "17", Amount: 0.1, Price: 0.0405, ValidUntil: time.UnixMilli(1700000000123)}, `private/edit {"order_id":"17","amount":0.1,"price":0.0405,"valid_until":1700000000123}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).EditOrder(t.Context(), mockEditOrderRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "EditOrder should reject a null result")
	_, err = newUnavailableServerExchange(t).EditOrder(t.Context(), mockEditOrderRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "EditOrder should return the request failure")
}

func TestEditOrderByLabel(t *testing.T) {
	t.Parallel()
	_, err := e.EditOrderByLabel(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "EditOrderByLabel must reject a nil request")
	_, err = e.EditOrderByLabel(t.Context(), &EditOrderByLabelRequest{Label: "gct", Amount: 1, Advanced: "usd"})
	require.ErrorIs(t, err, errInstrumentNameRequired, "EditOrderByLabel must reject an empty instrument name")
	for _, tc := range []struct {
		name string
		arg  *EditOrderByLabelRequest
	}{
		{"no size with every other number", &EditOrderByLabelRequest{Price: 50000, TriggerPrice: 49000}},
		{"a negative amount beside contracts", &EditOrderByLabelRequest{Amount: -10, Contracts: 1}},
		{"negative contracts beside an amount", &EditOrderByLabelRequest{Amount: 10, Contracts: -1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.arg.InstrumentName = "BTC-PERPETUAL"
			_, err := e.EditOrderByLabel(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, errInvalidAmount, "EditOrderByLabel should reject %s", tc.name)
		})
	}
	_, err = e.EditOrderByLabel(t.Context(), &EditOrderByLabelRequest{InstrumentName: "BTC-PERPETUAL", Amount: 1, Advanced: "usdc"})
	require.ErrorIs(t, err, errInvalidAdvancedOrderType, "EditOrderByLabel must reject an undocumented advanced order type")

	t.Run("post only setting", func(t *testing.T) {
		t.Parallel()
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
				t.Parallel()
				ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{"order":{"label":"gct","instrument_name":"BTC-PERPETUAL",`+tc.reply+`},"trades":[]}}`)
				result, err := ex.EditOrderByLabel(t.Context(), &EditOrderByLabelRequest{InstrumentName: "BTC-PERPETUAL", Label: "gct", Amount: 20, Price: 30100, PostOnly: tc.postOnly, RejectPostOnly: tc.rejectPostOnly})
				require.NoError(t, err, "EditOrderByLabel must not error")
				assert.JSONEqf(t, tc.exp, lastParams(), "EditOrderByLabel should send post_only only as set, for post_only %s", tc.name)
				assert.Equalf(t, tc.expPostOnly, result.Order.PostOnly, "EditOrderByLabel should return the post-only setting Deribit reports, for post_only %s", tc.name)
				assert.Equalf(t, tc.expRejectPostOnly, result.Order.RejectPostOnly, "EditOrderByLabel should return the reject mode Deribit reports, for post_only %s", tc.name)
			})
		}
	})

	t.Run("a label no order has", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, sent := newUnknownOrderExchange(t, func(string) string { return orderNotFoundReply })
		result, err := ex.EditOrderByLabel(t.Context(), &EditOrderByLabelRequest{InstrumentName: liveTradingInstrument, Label: liveForeignName, Amount: liveTradingOrderAmount, Price: 1000})
		requireOrderNotFound(t, err, "EditOrderByLabel")
		assert.Nil(t, result, "EditOrderByLabel should return no order with the refusal")
		if mockTests {
			exp := `private/edit_by_label {"label":"` + liveForeignName + `","instrument_name":"BTC-PERPETUAL","amount":10,"price":1000}`
			assert.Equal(t, []string{exp}, sent(), "EditOrderByLabel should send one edit of the label's BTC-PERPETUAL order")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, sent := newRecordedReplyExchange(t)
		result, err := ex.EditOrderByLabel(t.Context(), mockEditOrderByLabelRequest())
		require.NoError(t, err, "EditOrderByLabel must not error")
		assert.Equal(t, testEditedOrderResponse(), result, "EditOrderByLabel should decode every field")
		exp := `private/edit_by_label {"label":"i_love_deribit","instrument_name":"BTC-PERPETUAL","amount":150,"price":50111}`
		assert.Equal(t, []string{exp}, sent(), "EditOrderByLabel should send one edit of the label's BTC-PERPETUAL order")
	})

	testSentRequests(t, (*Exchange).EditOrderByLabel, WebsocketAPI.EditOrderByLabel, `{"order":{},"trades":[]}`, []sentRequest[EditOrderByLabelRequest]{
		{"a post only edit valid until a time", &EditOrderByLabelRequest{Label: "gct", InstrumentName: "BTC-PERPETUAL", Amount: 20, PostOnly: new(true), ValidUntil: time.UnixMilli(1700000000000)}, `private/edit_by_label {"label":"gct","instrument_name":"BTC-PERPETUAL","amount":20,"post_only":true,"valid_until":1700000000000}`},
		{"an option order priced in USD", &EditOrderByLabelRequest{Label: "gct", InstrumentName: "BTC-27NOV26-90000-C", Contracts: 2, Price: 500, ReduceOnly: true, Advanced: "usd", MarketMakerProtection: true}, `private/edit_by_label {"label":"gct","instrument_name":"BTC-27NOV26-90000-C","contracts":2,"price":500,"reduce_only":true,"advanced":"usd","mmp":true}`},
		{"a stop limit order", &EditOrderByLabelRequest{Label: "gct", InstrumentName: "BTC-PERPETUAL", Amount: 100, Price: 9000, TriggerPrice: 8900}, `private/edit_by_label {"label":"gct","instrument_name":"BTC-PERPETUAL","amount":100,"price":9000,"trigger_price":8900}`},
		{"a reduce only order", &EditOrderByLabelRequest{Label: "gct", InstrumentName: "BTC-PERPETUAL", Amount: 100, ReduceOnly: true}, `private/edit_by_label {"label":"gct","instrument_name":"BTC-PERPETUAL","amount":100,"reduce_only":true}`},
		{"an order under market maker protection", &EditOrderByLabelRequest{Label: "gct", InstrumentName: "BTC-PERPETUAL", Amount: 100, MarketMakerProtection: true}, `private/edit_by_label {"label":"gct","instrument_name":"BTC-PERPETUAL","amount":100,"mmp":true}`},
		{"an option order priced in implied volatility", &EditOrderByLabelRequest{Label: "gct", InstrumentName: "BTC-27NOV26-90000-C", Amount: 1, Price: 45, Advanced: "implv"}, `private/edit_by_label {"label":"gct","instrument_name":"BTC-27NOV26-90000-C","amount":1,"price":45,"advanced":"implv"}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).EditOrderByLabel(t.Context(), mockEditOrderByLabelRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "EditOrderByLabel should reject a null result")
	_, err = newUnavailableServerExchange(t).EditOrderByLabel(t.Context(), mockEditOrderByLabelRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "EditOrderByLabel should return the request failure")
}

func TestGetMargins(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]MarginsResponse{
		`"buy_maker_fee":0.0001`:                          {BuyMakerFee: 0.0001},
		`"buy_taker_fee":0.0002`:                          {BuyTakerFee: 0.0002},
		`"maker_base_amount":{"buy":0.0011,"sell":0.001}`: {MakerBaseAmount: &MarginBaseAmount{Buy: 0.0011, Sell: 0.001}},
		`"maker_margin_required":0.03`:                    {MakerMarginRequired: 0.03},
		`"sell":0.02`:                                     {Sell: 0.02},
		`"sell_maker_fee":0.0003`:                         {SellMakerFee: 0.0003},
		`"sell_taker_fee":0.0004`:                         {SellTakerFee: 0.0004},
		`"taker_base_amount":{"buy":0.0009,"sell":0.001}`: {TakerBaseAmount: &MarginBaseAmount{Buy: 0.0009, Sell: 0.001}},
	})
	_, err := e.GetMargins(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetMargins must reject a nil request")
	_, err = e.GetMargins(t.Context(), &MarginsRequest{Amount: 1, Price: 1, AmountType: "base"})
	require.ErrorIs(t, err, errInstrumentNameRequired, "GetMargins must reject an empty instrument name")
	_, err = e.GetMargins(t.Context(), &MarginsRequest{InstrumentName: "BTC-PERPETUAL", Price: 1})
	require.ErrorIs(t, err, errInvalidAmount, "GetMargins must reject an empty amount")
	t.Run("a negative amount", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetMargins(t.Context(), &MarginsRequest{InstrumentName: "BTC-PERPETUAL", Amount: -1, Price: 1})
		assert.ErrorIs(t, err, errInvalidAmount, "GetMargins should reject a negative amount")
	})
	for _, amountType := range []string{"notional", "Base"} {
		t.Run("amount type "+amountType, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetMargins(t.Context(), &MarginsRequest{InstrumentName: "BTC_USDC", Amount: 1, Price: 1, AmountType: amountType})
			assert.ErrorIsf(t, err, errInvalidMarginAmountType, "GetMargins should reject the undocumented amount type %q", amountType)
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetMargins(t.Context(), &MarginsRequest{InstrumentName: liveTradingInstrument, Amount: liveTradingOrderAmount, Price: getLiveTradingTicker(t).MarkPrice})
		require.NoError(t, err, "GetMargins must not error")
		assert.Positive(t, result.MaxPrice, "GetMargins should return the highest buy price")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetMargins(t.Context(), mockMarginsRequest())
		require.NoError(t, err, "GetMargins must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testMarginsResponse(), result, "GetMargins should decode every field")
	})

	testSentRequests(t, (*Exchange).GetMargins, WebsocketAPI.GetMargins, "{}", []sentRequest[MarginsRequest]{
		{"a spend in the quote currency", &MarginsRequest{InstrumentName: "BTC_USDC", Amount: 100, AmountType: "quote", Price: 50000}, `private/get_margins {"instrument_name":"BTC_USDC","amount":100,"amount_type":"quote","price":50000}`},
		{"an amount of the base currency", &MarginsRequest{InstrumentName: "BTC_USDC", Amount: 0.01, AmountType: "base", Price: 50000}, `private/get_margins {"instrument_name":"BTC_USDC","amount":0.01,"amount_type":"base","price":50000}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetMargins(t.Context(), mockMarginsRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetMargins should reject a null result")
	_, err = newUnavailableServerExchange(t).GetMargins(t.Context(), mockMarginsRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetMargins should return the request failure")
}

func TestGetMarketMakerProtectionConfig(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]MarketMakerProtectionConfigResponse{
		`"block_rfq":true`:      {BlockRFQ: true},
		`"trade_count_limit":3`: {TradeCountLimit: 3},
	})
	_, err := e.GetMarketMakerProtectionConfig(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetMarketMakerProtectionConfig must reject a nil request")
	_, err = e.GetMarketMakerProtectionConfig(t.Context(), &MarketMakerProtectionGroupRequest{MarketMakerProtectionGroup: "MassQuoteBot7"})
	require.ErrorIs(t, err, errMarketMakerProtectionIndexNameRequired, "GetMarketMakerProtectionConfig must reject an MMP group without its index")
	limited, noDelay := newRateLimitedServerExchange(t, `{"jsonrpc":"2.0","result":[]}`)
	_, err = limited.GetMarketMakerProtectionConfig(noDelay, mockMarketMakerProtectionGroupRequest())
	assert.NoError(t, err, "GetMarketMakerProtectionConfig should be limited as a non-matching engine request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		_, err := e.GetMarketMakerProtectionConfig(t.Context(), &MarketMakerProtectionGroupRequest{})
		require.NoError(t, err, "GetMarketMakerProtectionConfig must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetMarketMakerProtectionConfig(t.Context(), mockMarketMakerProtectionGroupRequest())
		require.NoError(t, err, "GetMarketMakerProtectionConfig must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testMarketMakerProtectionConfigs(), result, "GetMarketMakerProtectionConfig should decode every field")
	})

	testSentRequests(t, (*Exchange).GetMarketMakerProtectionConfig, WebsocketAPI.GetMarketMakerProtectionConfig, "[]", []sentRequest[MarketMakerProtectionGroupRequest]{
		{"a mass quote group", &MarketMakerProtectionGroupRequest{IndexName: "btc_usd", MarketMakerProtectionGroup: "MassQuoteBot7"}, `private/get_mmp_config {"index_name":"btc_usd","mmp_group":"MassQuoteBot7"}`},
		{"block RFQ protection", &MarketMakerProtectionGroupRequest{IndexName: "btc_usd", BlockRFQ: true}, `private/get_mmp_config {"index_name":"btc_usd","block_rfq":true}`},
	})

	_, err = newUnavailableServerExchange(t).GetMarketMakerProtectionConfig(t.Context(), mockMarketMakerProtectionGroupRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetMarketMakerProtectionConfig should return the request failure")
}

func TestGetMarketMakerProtectionStatus(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]MarketMakerProtectionStatusResponse{
		`"block_rfq":true`: {BlockRFQ: true},
	})
	_, err := e.GetMarketMakerProtectionStatus(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetMarketMakerProtectionStatus must reject a nil request")
	_, err = e.GetMarketMakerProtectionStatus(t.Context(), &MarketMakerProtectionGroupRequest{MarketMakerProtectionGroup: "MassQuoteBot7"})
	require.ErrorIs(t, err, errMarketMakerProtectionIndexNameRequired, "GetMarketMakerProtectionStatus must reject an MMP group without its index")
	limited, noDelay := newRateLimitedServerExchange(t, `{"jsonrpc":"2.0","result":[]}`)
	_, err = limited.GetMarketMakerProtectionStatus(noDelay, mockMarketMakerProtectionGroupRequest())
	assert.NoError(t, err, "GetMarketMakerProtectionStatus should be limited as a non-matching engine request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		_, err := e.GetMarketMakerProtectionStatus(t.Context(), &MarketMakerProtectionGroupRequest{})
		require.NoError(t, err, "GetMarketMakerProtectionStatus must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetMarketMakerProtectionStatus(t.Context(), mockMarketMakerProtectionGroupRequest())
		require.NoError(t, err, "GetMarketMakerProtectionStatus must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testMarketMakerProtectionStatuses(), result, "GetMarketMakerProtectionStatus should decode every field")
	})

	testSentRequests(t, (*Exchange).GetMarketMakerProtectionStatus, WebsocketAPI.GetMarketMakerProtectionStatus, "[]", []sentRequest[MarketMakerProtectionGroupRequest]{
		{"a mass quote group", &MarketMakerProtectionGroupRequest{IndexName: "btc_usd", MarketMakerProtectionGroup: "MassQuoteBot7"}, `private/get_mmp_status {"index_name":"btc_usd","mmp_group":"MassQuoteBot7"}`},
		{"block RFQ protection", &MarketMakerProtectionGroupRequest{IndexName: "btc_usd", BlockRFQ: true}, `private/get_mmp_status {"index_name":"btc_usd","block_rfq":true}`},
	})

	_, err = newUnavailableServerExchange(t).GetMarketMakerProtectionStatus(t.Context(), mockMarketMakerProtectionGroupRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetMarketMakerProtectionStatus should return the request failure")
}

// openOrderTypes are the order types Deribit documents for the methods listing open orders
var openOrderTypes = []string{
	"all", "limit", "trigger_all", "stop_all", "stop_limit", "stop_market", "take_all", "take_limit", "take_market", "trailing_all", "trailing_stop",
	"one_triggers_other", "one_cancels_other", "one_triggers_one_cancels_other", "one_cancels_or_triggers_other",
}

func TestGetOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOpenOrders must reject a nil request")
	_, err = e.GetOpenOrders(t.Context(), &OpenOrdersRequest{Kind: KindAny})
	require.ErrorIs(t, err, errInvalidKind, "GetOpenOrders must reject a kind it does not document")
	_, err = e.GetOpenOrders(t.Context(), &OpenOrdersRequest{Type: "stop"})
	require.ErrorIs(t, err, errInvalidOpenOrderType, "GetOpenOrders must reject an undocumented order type")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		_, err := e.GetOpenOrders(t.Context(), &OpenOrdersRequest{})
		require.NoError(t, err, "GetOpenOrders must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetOpenOrders(t.Context(), &OpenOrdersRequest{})
		require.NoError(t, err, "GetOpenOrders must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testOpenOrders(), result, "GetOpenOrders should decode every field")
	})

	testSentRequests(t, (*Exchange).GetOpenOrders, WebsocketAPI.GetOpenOrders, "[]", []sentRequest[OpenOrdersRequest]{
		{"every parameter", &OpenOrdersRequest{Kind: KindOption, Type: OrderTypeLimit}, `private/get_open_orders {"kind":"option","type":"limit"}`},
		{"a kind alone", &OpenOrdersRequest{Kind: KindFutureCombo}, `private/get_open_orders {"kind":"future_combo"}`},
	})
	byType := make([]sentRequest[OpenOrdersRequest], len(openOrderTypes))
	for i, orderType := range openOrderTypes {
		byType[i] = sentRequest[OpenOrdersRequest]{orderType + " orders", &OpenOrdersRequest{Type: orderType}, `private/get_open_orders {"type":"` + orderType + `"}`}
	}
	testSentRequests(t, (*Exchange).GetOpenOrders, WebsocketAPI.GetOpenOrders, "[]", byType)

	_, err = newUnavailableServerExchange(t).GetOpenOrders(t.Context(), &OpenOrdersRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOpenOrders should return the request failure")
}

func TestGetOpenOrdersByCurrency(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenOrdersByCurrency(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOpenOrdersByCurrency must reject a nil request")
	_, err = e.GetOpenOrdersByCurrency(t.Context(), &OpenOrdersByCurrencyRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetOpenOrdersByCurrency must reject an empty currency")
	_, err = e.GetOpenOrdersByCurrency(t.Context(), &OpenOrdersByCurrencyRequest{Currency: currency.BTC, Kind: KindCombo})
	require.ErrorIs(t, err, errInvalidKind, "GetOpenOrdersByCurrency must reject a kind it does not document")
	_, err = e.GetOpenOrdersByCurrency(t.Context(), &OpenOrdersByCurrencyRequest{Currency: currency.BTC, Type: "stop"})
	require.ErrorIs(t, err, errInvalidOpenOrderType, "GetOpenOrdersByCurrency must reject an undocumented order type")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		_, err := e.GetOpenOrdersByCurrency(t.Context(), mockOpenOrdersByCurrencyRequest())
		require.NoError(t, err, "GetOpenOrdersByCurrency must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetOpenOrdersByCurrency(t.Context(), mockOpenOrdersByCurrencyRequest())
		require.NoError(t, err, "GetOpenOrdersByCurrency must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testOpenOrders(), result, "GetOpenOrdersByCurrency should decode every field")
	})

	t.Run("a partly filled quote", func(t *testing.T) {
		t.Parallel()
		var exp OrderResponse
		require.NoError(t, json.Unmarshal([]byte(testPartlyFilledQuote), &exp), "Unmarshal must not error")
		result, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":[`+testPartlyFilledQuote+`]}`).GetOpenOrdersByCurrency(t.Context(), mockOpenOrdersByCurrencyRequest())
		require.NoError(t, err, "GetOpenOrdersByCurrency must not error for a partly filled quote")
		assert.Equal(t, []OrderResponse{exp}, result, "GetOpenOrdersByCurrency should return a quote's amount as Deribit gives it")
	})

	testSentRequests(t, (*Exchange).GetOpenOrdersByCurrency, WebsocketAPI.GetOpenOrdersByCurrency, "[]", []sentRequest[OpenOrdersByCurrencyRequest]{
		{"every parameter", &OpenOrdersByCurrencyRequest{Currency: currency.BTC, Kind: KindOption, Type: OrderTypeLimit}, `private/get_open_orders_by_currency {"currency":"BTC","kind":"option","type":"limit"}`},
		{"a kind alone", &OpenOrdersByCurrencyRequest{Currency: currency.ETH, Kind: KindFutureCombo}, `private/get_open_orders_by_currency {"currency":"ETH","kind":"future_combo"}`},
	})
	byType := make([]sentRequest[OpenOrdersByCurrencyRequest], len(openOrderTypes))
	for i, orderType := range openOrderTypes {
		byType[i] = sentRequest[OpenOrdersByCurrencyRequest]{orderType + " orders", &OpenOrdersByCurrencyRequest{Currency: currency.ETH, Type: orderType}, `private/get_open_orders_by_currency {"currency":"ETH","type":"` + orderType + `"}`}
	}
	testSentRequests(t, (*Exchange).GetOpenOrdersByCurrency, WebsocketAPI.GetOpenOrdersByCurrency, "[]", byType)

	_, err = newUnavailableServerExchange(t).GetOpenOrdersByCurrency(t.Context(), mockOpenOrdersByCurrencyRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOpenOrdersByCurrency should return the request failure")
}

func TestGetOpenOrdersByInstrument(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenOrdersByInstrument(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOpenOrdersByInstrument must reject a nil request")
	_, err = e.GetOpenOrdersByInstrument(t.Context(), &OpenOrdersByInstrumentRequest{Type: OrderTypeLimit})
	require.ErrorIs(t, err, errInstrumentNameRequired, "GetOpenOrdersByInstrument must reject an empty instrument name")
	_, err = e.GetOpenOrdersByInstrument(t.Context(), &OpenOrdersByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Type: "stop"})
	require.ErrorIs(t, err, errInvalidOpenOrderType, "GetOpenOrdersByInstrument must reject an undocumented order type")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		_, err := e.GetOpenOrdersByInstrument(t.Context(), &OpenOrdersByInstrumentRequest{InstrumentName: liveTradingInstrument})
		require.NoError(t, err, "GetOpenOrdersByInstrument must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetOpenOrdersByInstrument(t.Context(), mockOpenOrdersByInstrumentRequest())
		require.NoError(t, err, "GetOpenOrdersByInstrument must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testOpenOrders(), result, "GetOpenOrdersByInstrument should decode every field")
	})

	byType := make([]sentRequest[OpenOrdersByInstrumentRequest], len(openOrderTypes))
	for i, orderType := range openOrderTypes {
		byType[i] = sentRequest[OpenOrdersByInstrumentRequest]{orderType + " orders", &OpenOrdersByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Type: orderType}, `private/get_open_orders_by_instrument {"instrument_name":"BTC-PERPETUAL","type":"` + orderType + `"}`}
	}
	testSentRequests(t, (*Exchange).GetOpenOrdersByInstrument, WebsocketAPI.GetOpenOrdersByInstrument, "[]", byType)

	_, err = newUnavailableServerExchange(t).GetOpenOrdersByInstrument(t.Context(), mockOpenOrdersByInstrumentRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOpenOrdersByInstrument should return the request failure")
}

func TestGetOpenOrdersByLabel(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenOrdersByLabel(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOpenOrdersByLabel must reject a nil request")
	_, err = e.GetOpenOrdersByLabel(t.Context(), &OrdersByLabelRequest{Label: "fooBar"})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetOpenOrdersByLabel must reject an empty currency")
	_, err = e.GetOpenOrdersByLabel(t.Context(), &OrdersByLabelRequest{Currency: currency.BTC})
	require.ErrorIs(t, err, errLabelRequired, "GetOpenOrdersByLabel must reject an empty label")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		_, err := e.GetOpenOrdersByLabel(t.Context(), mockOpenOrdersByLabelRequest())
		require.NoError(t, err, "GetOpenOrdersByLabel must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetOpenOrdersByLabel(t.Context(), mockOpenOrdersByLabelRequest())
		require.NoError(t, err, "GetOpenOrdersByLabel must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testOpenOrders(), result, "GetOpenOrdersByLabel should decode every field")
	})

	_, err = newUnavailableServerExchange(t).GetOpenOrdersByLabel(t.Context(), mockOpenOrdersByLabelRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOpenOrdersByLabel should return the request failure")
}

// testOrderHistoryContinuation checks that a method returns the token of a page of orders, which Deribit sends in place of
// the orders alone when asked for one, whichever way it asks
func testOrderHistoryContinuation(t *testing.T, get func(ex *Exchange, overWebsocket bool) (*OrderHistoryResponse, error), method string) {
	t.Helper()
	const page = `"result":{"orders":[{"order_id":"2"}],"continuation":"next"}`
	exp := &OrderHistoryResponse{Orders: []OrderResponse{{OrderID: "2"}}, Continuation: "next"}
	t.Run("a page and its continuation token", func(t *testing.T) {
		t.Parallel()
		result, err := get(newResponseServerExchange(t, `{"jsonrpc":"2.0",`+page+`}`), false)
		require.NoError(t, err, "the method must not error")
		assert.Equal(t, exp, result, "the method should return the orders and the continuation token")
	})
	t.Run("a page and its continuation token over the websocket", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket answers with the page in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext(method, `{`+page+`}`)
		result, err := get(ex, true)
		require.NoError(t, err, "the method must not error over the websocket")
		assert.Equal(t, exp, result, "the method should return the orders and the continuation token over the websocket")
	})
}

func TestGetOrderHistoryByCurrency(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderHistoryByCurrency(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOrderHistoryByCurrency must reject a nil request")
	_, err = e.GetOrderHistoryByCurrency(t.Context(), &OrderHistoryByCurrencyRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetOrderHistoryByCurrency must reject an empty currency")
	_, err = e.GetOrderHistoryByCurrency(t.Context(), &OrderHistoryByCurrencyRequest{Currency: currency.BTC, Kind: "perpetual"})
	require.ErrorIs(t, err, errInvalidKind, "GetOrderHistoryByCurrency must reject an undocumented kind")
	_, err = e.GetOrderHistoryByCurrency(t.Context(), &OrderHistoryByCurrencyRequest{Currency: currency.BTC, Count: 1001})
	require.ErrorIs(t, err, errInvalidCount, "GetOrderHistoryByCurrency must reject a count over 1000")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetOrderHistoryByCurrency(t.Context(), mockOrderHistoryByCurrencyRequest())
		require.NoError(t, err, "GetOrderHistoryByCurrency must not error")
		assert.LessOrEqual(t, len(result.Orders), 1, "GetOrderHistoryByCurrency should return at most the count of orders")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetOrderHistoryByCurrency(t.Context(), mockOrderHistoryByCurrencyRequest())
		require.NoError(t, err, "GetOrderHistoryByCurrency must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testOrderHistoryResponse(), result, "GetOrderHistoryByCurrency should decode every field")
	})

	t.Run("a partly filled quote", func(t *testing.T) {
		t.Parallel()
		var exp OrderResponse
		require.NoError(t, json.Unmarshal([]byte(testPartlyFilledQuote), &exp), "Unmarshal must not error")
		result, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":[`+testPartlyFilledQuote+`]}`).GetOrderHistoryByCurrency(t.Context(), mockOrderHistoryByCurrencyRequest())
		require.NoError(t, err, "GetOrderHistoryByCurrency must not error for a partly filled quote")
		assert.Equal(t, &OrderHistoryResponse{Orders: []OrderResponse{exp}}, result, "GetOrderHistoryByCurrency should return a quote's amount as Deribit gives it")
	})

	testSentRequests(t, (*Exchange).GetOrderHistoryByCurrency, WebsocketAPI.GetOrderHistoryByCurrency, "[]", []sentRequest[OrderHistoryByCurrencyRequest]{
		{"every combo", &OrderHistoryByCurrencyRequest{Currency: currency.BTC, Kind: "combo"}, `private/get_order_history_by_currency {"currency":"BTC","kind":"combo"}`},
		{"older orders alone", &OrderHistoryByCurrencyRequest{Currency: currency.BTC, IncludeOld: true}, `private/get_order_history_by_currency {"currency":"BTC","include_old":true}`},
		{"unfilled orders alone", &OrderHistoryByCurrencyRequest{Currency: currency.BTC, IncludeUnfilled: true}, `private/get_order_history_by_currency {"currency":"BTC","include_unfilled":true}`},
		{"historical orders alone", &OrderHistoryByCurrencyRequest{Currency: currency.BTC, Historical: true}, `private/get_order_history_by_currency {"currency":"BTC","historical":true}`},
	})
	testSentRequests(t, (*Exchange).GetOrderHistoryByCurrency, WebsocketAPI.GetOrderHistoryByCurrency, `{"orders":[],"continuation":"next"}`, []sentRequest[OrderHistoryByCurrencyRequest]{
		{"every parameter", &OrderHistoryByCurrencyRequest{Currency: currency.BTC, Kind: KindOption, Count: 5, Offset: 2000, IncludeOld: true, IncludeUnfilled: true, WithContinuation: true, Continuation: "token", Historical: true}, `private/get_order_history_by_currency {"currency":"BTC","kind":"option","count":5,"offset":2000,"include_old":true,"include_unfilled":true,"with_continuation":true,"continuation":"token","historical":true}`},
		{"asking for a continuation token alone", &OrderHistoryByCurrencyRequest{Currency: currency.BTC, WithContinuation: true}, `private/get_order_history_by_currency {"currency":"BTC","with_continuation":true}`},
	})
	testOrderHistoryContinuation(t, func(ex *Exchange, overWebsocket bool) (*OrderHistoryResponse, error) {
		arg := &OrderHistoryByCurrencyRequest{Currency: currency.BTC, WithContinuation: true}
		if overWebsocket {
			return ex.WebsocketAPI().GetOrderHistoryByCurrency(t.Context(), arg)
		}
		return ex.GetOrderHistoryByCurrency(t.Context(), arg)
	}, "private/get_order_history_by_currency")

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetOrderHistoryByCurrency(t.Context(), mockOrderHistoryByCurrencyRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetOrderHistoryByCurrency should reject a null result")
	_, err = newUnavailableServerExchange(t).GetOrderHistoryByCurrency(t.Context(), mockOrderHistoryByCurrencyRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderHistoryByCurrency should return the request failure")
}

func TestGetOrderHistoryByInstrument(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderHistoryByInstrument(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOrderHistoryByInstrument must reject a nil request")
	_, err = e.GetOrderHistoryByInstrument(t.Context(), &OrderHistoryByInstrumentRequest{Continuation: "token"})
	require.ErrorIs(t, err, errInstrumentNameRequired, "GetOrderHistoryByInstrument must reject an empty instrument name")
	_, err = e.GetOrderHistoryByInstrument(t.Context(), &OrderHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Count: 1001})
	require.ErrorIs(t, err, errInvalidCount, "GetOrderHistoryByInstrument must reject a count over 1000")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetOrderHistoryByInstrument(t.Context(), mockOrderHistoryByInstrumentRequest())
		require.NoError(t, err, "GetOrderHistoryByInstrument must not error")
		assert.LessOrEqual(t, len(result.Orders), 1, "GetOrderHistoryByInstrument should return at most the count of orders")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetOrderHistoryByInstrument(t.Context(), mockOrderHistoryByInstrumentRequest())
		require.NoError(t, err, "GetOrderHistoryByInstrument must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testOrderHistoryResponse(), result, "GetOrderHistoryByInstrument should decode every field")
	})

	testSentRequests(t, (*Exchange).GetOrderHistoryByInstrument, WebsocketAPI.GetOrderHistoryByInstrument, "[]", []sentRequest[OrderHistoryByInstrumentRequest]{
		{"older orders alone", &OrderHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", IncludeOld: true}, `private/get_order_history_by_instrument {"instrument_name":"BTC-PERPETUAL","include_old":true}`},
		{"unfilled orders alone", &OrderHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", IncludeUnfilled: true}, `private/get_order_history_by_instrument {"instrument_name":"BTC-PERPETUAL","include_unfilled":true}`},
		{"historical orders alone", &OrderHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Historical: true}, `private/get_order_history_by_instrument {"instrument_name":"BTC-PERPETUAL","historical":true}`},
	})
	testSentRequests(t, (*Exchange).GetOrderHistoryByInstrument, WebsocketAPI.GetOrderHistoryByInstrument, `{"orders":[],"continuation":"next"}`, []sentRequest[OrderHistoryByInstrumentRequest]{
		{"every parameter", &OrderHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Count: 5, Offset: 2000, IncludeOld: true, IncludeUnfilled: true, WithContinuation: true, Continuation: "token", Historical: true}, `private/get_order_history_by_instrument {"instrument_name":"BTC-PERPETUAL","count":5,"offset":2000,"include_old":true,"include_unfilled":true,"with_continuation":true,"continuation":"token","historical":true}`},
		{"asking for a continuation token alone", &OrderHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", WithContinuation: true}, `private/get_order_history_by_instrument {"instrument_name":"BTC-PERPETUAL","with_continuation":true}`},
	})
	testOrderHistoryContinuation(t, func(ex *Exchange, overWebsocket bool) (*OrderHistoryResponse, error) {
		arg := &OrderHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", WithContinuation: true}
		if overWebsocket {
			return ex.WebsocketAPI().GetOrderHistoryByInstrument(t.Context(), arg)
		}
		return ex.GetOrderHistoryByInstrument(t.Context(), arg)
	}, "private/get_order_history_by_instrument")

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetOrderHistoryByInstrument(t.Context(), mockOrderHistoryByInstrumentRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetOrderHistoryByInstrument should reject a null result")
	_, err = newUnavailableServerExchange(t).GetOrderHistoryByInstrument(t.Context(), mockOrderHistoryByInstrumentRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderHistoryByInstrument should return the request failure")
}

func TestGetOrderMarginByIDs(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderMarginByIDs(t.Context(), nil)
	require.ErrorIs(t, err, errOrderIDRequired, "GetOrderMarginByIDs must reject an empty order ID list")
	_, err = e.GetOrderMarginByIDs(t.Context(), []string{"ETH-349280", ""})
	require.ErrorIs(t, err, errOrderIDRequired, "GetOrderMarginByIDs must reject an empty order ID in the list")
	t.Run("an empty order ID before another", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetOrderMarginByIDs(t.Context(), []string{"", "ETH-349280"})
		assert.ErrorIs(t, err, errOrderIDRequired, "GetOrderMarginByIDs should reject an empty order ID before another")
	})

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
		result, err := e.GetOrderMarginByIDs(t.Context(), []string{liveTestOrderID})
		require.NoError(t, err, "GetOrderMarginByIDs must not error")
		require.Len(t, result, 1, "GetOrderMarginByIDs must return the order's margin")
		assert.Equal(t, liveTestOrderID, result[0].OrderID, "GetOrderMarginByIDs should return the margin of the order asked for")
	})

	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, sent := newUnknownOrderExchange(t, func(string) string { return orderNotFoundReply })
		result, err := ex.GetOrderMarginByIDs(t.Context(), []string{"1"})
		if mockTests {
			assert.Equal(t, []string{`private/get_order_margin_by_ids {"ids":["1"]}`}, sent(), "GetOrderMarginByIDs should send one request for order ID 1's margin")
		} else if err == nil {
			// The method's documentation gives no refusal, so Deribit may answer with no margin instead
			assert.Empty(t, result, "GetOrderMarginByIDs should return no margin for an order Deribit does not know")
			return
		}
		requireOrderNotFound(t, err, "GetOrderMarginByIDs")
		assert.Nil(t, result, "GetOrderMarginByIDs should return no margin with the refusal")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetOrderMarginByIDs(t.Context(), mockOrderMarginIDs)
		require.NoError(t, err, "GetOrderMarginByIDs must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testOrderMargins(), result, "GetOrderMarginByIDs should decode every field")
	})

	_, err = newUnavailableServerExchange(t).GetOrderMarginByIDs(t.Context(), mockOrderMarginIDs)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderMarginByIDs should return the request failure")
}

func TestGetOrderState(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]OrderResponse{
		`"user_id":57874`:                                      {UserID: 57874},
		`"advanced":"usd"`:                                     {Advanced: "usd"},
		`"app_name":"gct"`:                                     {AppName: "gct"},
		`"auto_replaced":true`:                                 {AutoReplaced: true},
		`"block_trade":true`:                                   {BlockTrade: true},
		`"combo_order_id":"BTC-2001"`:                          {ComboOrderID: "BTC-2001"},
		`"display_amount":20`:                                  {DisplayAmount: 20},
		`"implv":52.5`:                                         {ImpliedVolatility: 52.5},
		`"is_liquidation":true`:                                {IsLiquidation: true},
		`"is_primary_otoco":true`:                              {IsPrimaryOTOCO: true},
		`"is_rebalance":true`:                                  {IsRebalance: true},
		`"is_secondary_oto":true`:                              {IsSecondaryOTO: true},
		`"mmp_cancelled":true`:                                 {MarketMakerProtectionCancelled: true},
		`"mobile":true`:                                        {Mobile: true},
		`"oco_ref":"3"`:                                        {OCOReference: "3"},
		`"oto_order_ids":["BTC-2002","BTC-2003"]`:              {OTOOrderIDs: []string{"BTC-2002", "BTC-2003"}},
		`"primary_order_id":"BTC-2004"`:                        {PrimaryOrderID: "BTC-2004"},
		`"refresh_amount":30`:                                  {RefreshAmount: 30},
		`"risk_reducing":true`:                                 {RiskReducing: true},
		`"starbase_client_order_id":"17"`:                      {StarbaseClientOrderID: "17"},
		`"starbase_last_update_timestamp":1792107442821580489`: {StarbaseLastUpdateTimestamp: types.Time(time.Unix(0, 1792107442821580489))},
		`"starbase_order_id":18`:                               {StarbaseOrderID: 18},
		`"trigger_fill_condition":"complete_fill"`:             {TriggerFillCondition: "complete_fill"},
		`"trigger_offset":10`:                                  {TriggerOffset: 10},
		`"trigger_order_id":"SLIS-103"`:                        {TriggerOrderID: "SLIS-103"},
		`"trigger_reference_price":30000.5`:                    {TriggerReferencePrice: 30000.5},
		`"triggered":true`:                                     {Triggered: true},
		`"usd":1250`:                                           {USDPrice: 1250},
	})
	_, err := e.GetOrderState(t.Context(), "")
	require.ErrorIs(t, err, errOrderIDRequired, "GetOrderState must reject an empty order ID")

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
		result, err := e.GetOrderState(t.Context(), liveTestOrderID)
		require.NoError(t, err, "GetOrderState must not error")
		assert.Equal(t, liveTestOrderID, result.OrderID, "GetOrderState should return the order asked for")
		assert.NotEmpty(t, result.InstrumentName, "GetOrderState should return the order's instrument")
		assert.NotEmpty(t, result.OrderState, "GetOrderState should return the order's state")
		assert.NotEmpty(t, result.OrderType, "GetOrderState should return the order's type")
		assert.NotEmpty(t, result.Direction, "GetOrderState should return the order's direction")
		assert.False(t, result.CreationTimestamp.Time().IsZero(), "GetOrderState should return the order's creation time")
	})

	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, sent := newUnknownOrderExchange(t, func(string) string { return orderNotFoundReply })
		result, err := ex.GetOrderState(t.Context(), "1")
		requireOrderNotFound(t, err, "GetOrderState")
		assert.Nil(t, result, "GetOrderState should return no order with the refusal")
		if mockTests {
			assert.Equal(t, []string{`private/get_order_state {"order_id":"1"}`}, sent(), "GetOrderState should send one request for order ID 1's state")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetOrderState(t.Context(), mockOrderStateID)
		require.NoError(t, err, "GetOrderState must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testOrderState(""), result, "GetOrderState should decode every field")
	})

	t.Run("a quote's remaining amount", func(t *testing.T) {
		t.Parallel()
		quote, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","order_state":"open","order_type":"limit","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":60,"price":3886.5}}`).GetOrderState(t.Context(), "146475")
		require.NoError(t, err, "GetOrderState must not error for a quote")
		assert.Equal(t, 40.0, quote.Amount, "GetOrderState should return the amount Deribit reports still open for a quote")
		assert.Equal(t, 60.0, quote.FilledAmount, "GetOrderState should return a quote's filled amount")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetOrderState(t.Context(), mockOrderStateID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetOrderState should reject a null result")
	_, err = newUnavailableServerExchange(t).GetOrderState(t.Context(), mockOrderStateID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderState should return the request failure")
}

func TestGetOrderStateByLabel(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderStateByLabel(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOrderStateByLabel must reject a nil request")
	_, err = e.GetOrderStateByLabel(t.Context(), &OrdersByLabelRequest{Label: "fooBar"})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetOrderStateByLabel must reject an empty currency")
	_, err = e.GetOrderStateByLabel(t.Context(), &OrdersByLabelRequest{Currency: currency.ETH})
	require.ErrorIs(t, err, errLabelRequired, "GetOrderStateByLabel must reject an empty label")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		_, err := e.GetOrderStateByLabel(t.Context(), mockOrderStateByLabelRequest())
		require.NoError(t, err, "GetOrderStateByLabel must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetOrderStateByLabel(t.Context(), mockOrderStateByLabelRequest())
		require.NoError(t, err, "GetOrderStateByLabel must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, []OrderResponse{*testOrderState("fooBar")}, result, "GetOrderStateByLabel should decode every field")
	})

	_, err = newUnavailableServerExchange(t).GetOrderStateByLabel(t.Context(), mockOrderStateByLabelRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderStateByLabel should return the request failure")
}

func TestGetSettlementHistoryByCurrency(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]Settlement{
		`"funded":1.5`:             {Funded: 1.5},
		`"funding":-2.5`:           {Funding: -2.5},
		`"session_bankruptcy":3.5`: {SessionBankruptcy: 3.5},
		`"session_tax":4.5`:        {SessionTax: 4.5},
		`"session_tax_rate":0.05`:  {SessionTaxRate: 0.05},
		`"socialized":5.5`:         {Socialised: 5.5},
	})
	_, err := e.GetSettlementHistoryByCurrency(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSettlementHistoryByCurrency must reject a nil request")
	_, err = e.GetSettlementHistoryByCurrency(t.Context(), &SettlementHistoryByCurrencyRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetSettlementHistoryByCurrency must reject an empty currency")
	_, err = e.GetSettlementHistoryByCurrency(t.Context(), &SettlementHistoryByCurrencyRequest{Currency: currency.BTC, Type: "exercise"})
	require.ErrorIs(t, err, errInvalidSettlementHistoryType, "GetSettlementHistoryByCurrency must reject an undocumented settlement type")
	_, err = e.GetSettlementHistoryByCurrency(t.Context(), &SettlementHistoryByCurrencyRequest{Currency: currency.BTC, Count: 1001})
	require.ErrorIs(t, err, errInvalidCount, "GetSettlementHistoryByCurrency must reject a count over 1000")

	ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{"settlements":[]}}`)
	_, err = ex.GetSettlementHistoryByCurrency(t.Context(), &SettlementHistoryByCurrencyRequest{Currency: currency.BTC, SearchStartTime: time.UnixMilli(1700000000000)})
	require.NoError(t, err, "GetSettlementHistoryByCurrency must not error")
	assert.JSONEq(t, `{"currency":"BTC","search_start_timestamp":1700000000000}`, lastParams(), "GetSettlementHistoryByCurrency should send the search start time in Unix milliseconds")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetSettlementHistoryByCurrency(t.Context(), &SettlementHistoryByCurrencyRequest{Currency: currency.BTC, Count: 1})
		require.NoError(t, err, "GetSettlementHistoryByCurrency must not error")
		assert.LessOrEqual(t, len(result.Settlements), 1, "GetSettlementHistoryByCurrency should return at most the count of events")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetSettlementHistoryByCurrency(t.Context(), mockSettlementHistoryByCurrencyRequest())
		require.NoError(t, err, "GetSettlementHistoryByCurrency must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testSettlementHistoryResponse(), result, "GetSettlementHistoryByCurrency should decode every field")
	})

	testSentRequests(t, (*Exchange).GetSettlementHistoryByCurrency, WebsocketAPI.GetSettlementHistoryByCurrency, `{"settlements":[]}`, []sentRequest[SettlementHistoryByCurrencyRequest]{
		{"every parameter", &SettlementHistoryByCurrencyRequest{Currency: currency.BTC, Type: "delivery", Count: 5, Continuation: "token", SearchStartTime: time.UnixMilli(1700000000123)}, `private/get_settlement_history_by_currency {"currency":"BTC","type":"delivery","count":5,"continuation":"token","search_start_timestamp":1700000000123}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetSettlementHistoryByCurrency(t.Context(), mockSettlementHistoryByCurrencyRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetSettlementHistoryByCurrency should reject a null result")
	_, err = newUnavailableServerExchange(t).GetSettlementHistoryByCurrency(t.Context(), mockSettlementHistoryByCurrencyRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetSettlementHistoryByCurrency should return the request failure")
}

func TestGetSettlementHistoryByInstrument(t *testing.T) {
	t.Parallel()
	_, err := e.GetSettlementHistoryByInstrument(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSettlementHistoryByInstrument must reject a nil request")
	_, err = e.GetSettlementHistoryByInstrument(t.Context(), &SettlementHistoryByInstrumentRequest{Type: "settlement", Continuation: "token"})
	require.ErrorIs(t, err, errInstrumentNameRequired, "GetSettlementHistoryByInstrument must reject an empty instrument name")
	_, err = e.GetSettlementHistoryByInstrument(t.Context(), &SettlementHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Type: "exercise"})
	require.ErrorIs(t, err, errInvalidSettlementHistoryType, "GetSettlementHistoryByInstrument must reject an undocumented settlement type")
	_, err = e.GetSettlementHistoryByInstrument(t.Context(), &SettlementHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Count: 1001})
	require.ErrorIs(t, err, errInvalidCount, "GetSettlementHistoryByInstrument must reject a count over 1000")

	ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{"settlements":[]}}`)
	_, err = ex.GetSettlementHistoryByInstrument(t.Context(), &SettlementHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", SearchStartTime: time.UnixMilli(1700000000000)})
	require.NoError(t, err, "GetSettlementHistoryByInstrument must not error")
	assert.JSONEq(t, `{"instrument_name":"BTC-PERPETUAL","search_start_timestamp":1700000000000}`, lastParams(), "GetSettlementHistoryByInstrument should send the search start time in Unix milliseconds")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetSettlementHistoryByInstrument(t.Context(), &SettlementHistoryByInstrumentRequest{InstrumentName: liveTradingInstrument, Count: 1})
		require.NoError(t, err, "GetSettlementHistoryByInstrument must not error")
		assert.LessOrEqual(t, len(result.Settlements), 1, "GetSettlementHistoryByInstrument should return at most the count of events")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetSettlementHistoryByInstrument(t.Context(), mockSettlementHistoryByInstrumentRequest())
		require.NoError(t, err, "GetSettlementHistoryByInstrument must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testSettlementHistoryResponse(), result, "GetSettlementHistoryByInstrument should decode every field")
	})

	testSentRequests(t, (*Exchange).GetSettlementHistoryByInstrument, WebsocketAPI.GetSettlementHistoryByInstrument, `{"settlements":[]}`, []sentRequest[SettlementHistoryByInstrumentRequest]{
		{"every parameter", &SettlementHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Type: "bankruptcy", Count: 5, Continuation: "token", SearchStartTime: time.UnixMilli(1700000000123)}, `private/get_settlement_history_by_instrument {"instrument_name":"BTC-PERPETUAL","type":"bankruptcy","count":5,"continuation":"token","search_start_timestamp":1700000000123}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetSettlementHistoryByInstrument(t.Context(), mockSettlementHistoryByInstrumentRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetSettlementHistoryByInstrument should reject a null result")
	_, err = newUnavailableServerExchange(t).GetSettlementHistoryByInstrument(t.Context(), mockSettlementHistoryByInstrumentRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetSettlementHistoryByInstrument should return the request failure")
}

func TestGetTriggerOrderHistory(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]TriggerOrderHistoryEntry{
		`"is_secondary_oto":true`:               {IsSecondaryOTO: true},
		`"label":"gct"`:                         {Label: "gct"},
		`"last_update_timestamp":1792107442821`: {LastUpdateTimestamp: types.Time(time.UnixMilli(1792107442821))},
		`"oco_ref":"3"`:                         {OCOReference: "3"},
		`"order_type":"limit"`:                  {OrderType: "limit"},
		`"post_only":true`:                      {PostOnly: true},
		`"reduce_only":true`:                    {ReduceOnly: true},
		`"source":"api"`:                        {Source: "api"},
		`"trigger_offset":10`:                   {TriggerOffset: 10},
	})
	_, err := e.GetTriggerOrderHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetTriggerOrderHistory must reject a nil request")
	_, err = e.GetTriggerOrderHistory(t.Context(), &TriggerOrderHistoryRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetTriggerOrderHistory must reject an empty currency")
	_, err = e.GetTriggerOrderHistory(t.Context(), &TriggerOrderHistoryRequest{Currency: currency.ETH, Count: 1001})
	require.ErrorIs(t, err, errInvalidCount, "GetTriggerOrderHistory must reject a count over 1000")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetTriggerOrderHistory(t.Context(), &TriggerOrderHistoryRequest{Currency: currency.BTC, Count: 1})
		require.NoError(t, err, "GetTriggerOrderHistory must not error")
		assert.LessOrEqual(t, len(result.Entries), 1, "GetTriggerOrderHistory should return at most the count of entries")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetTriggerOrderHistory(t.Context(), mockTriggerOrderHistoryRequest())
		require.NoError(t, err, "GetTriggerOrderHistory must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testTriggerOrderHistoryResponse(), result, "GetTriggerOrderHistory should decode every field")
	})

	testSentRequests(t, (*Exchange).GetTriggerOrderHistory, WebsocketAPI.GetTriggerOrderHistory, `{"entries":[]}`, []sentRequest[TriggerOrderHistoryRequest]{
		{"every parameter", &TriggerOrderHistoryRequest{Currency: currency.BTC, InstrumentName: "BTC-PERPETUAL", Count: 5, Continuation: "token"}, `private/get_trigger_order_history {"currency":"BTC","instrument_name":"BTC-PERPETUAL","count":5,"continuation":"token"}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetTriggerOrderHistory(t.Context(), mockTriggerOrderHistoryRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetTriggerOrderHistory should reject a null result")
	_, err = newUnavailableServerExchange(t).GetTriggerOrderHistory(t.Context(), mockTriggerOrderHistoryRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetTriggerOrderHistory should return the request failure")
}

func TestGetUserTradesByCurrency(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserTradesByCurrency(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUserTradesByCurrency must reject a nil request")
	_, err = e.GetUserTradesByCurrency(t.Context(), &UserTradesByCurrencyRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetUserTradesByCurrency must reject an empty currency")
	_, err = e.GetUserTradesByCurrency(t.Context(), &UserTradesByCurrencyRequest{Currency: currency.BTC, Kind: "perpetual"})
	require.ErrorIs(t, err, errInvalidKind, "GetUserTradesByCurrency must reject an undocumented kind")
	_, err = e.GetUserTradesByCurrency(t.Context(), &UserTradesByCurrencyRequest{Currency: currency.BTC, Count: 1001})
	require.ErrorIs(t, err, errInvalidCount, "GetUserTradesByCurrency must reject a count over 1000")
	_, err = e.GetUserTradesByCurrency(t.Context(), &UserTradesByCurrencyRequest{Currency: currency.BTC, Sorting: "newest"})
	require.ErrorIs(t, err, errInvalidUserTradesSorting, "GetUserTradesByCurrency must reject an undocumented sorting")
	_, err = e.GetUserTradesByCurrency(t.Context(), &UserTradesByCurrencyRequest{Currency: currency.BTC, StartTime: time.UnixMilli(2), EndTime: time.UnixMilli(1)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUserTradesByCurrency must reject a start after the end")

	ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{"trades":[]}}`)
	_, err = ex.GetUserTradesByCurrency(t.Context(), &UserTradesByCurrencyRequest{Currency: currency.BTC, EndTime: time.UnixMilli(1700000000000), Historical: true, SubaccountID: 7})
	require.NoError(t, err, "GetUserTradesByCurrency must not error")
	assert.JSONEq(t, `{"currency":"BTC","end_timestamp":1700000000000,"historical":true,"subaccount_id":7}`, lastParams(), "GetUserTradesByCurrency should send a set end time alone, in Unix milliseconds")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetUserTradesByCurrency(t.Context(), &UserTradesByCurrencyRequest{Currency: currency.BTC, Count: 1})
		require.NoError(t, err, "GetUserTradesByCurrency must not error")
		assert.LessOrEqual(t, len(result.Trades), 1, "GetUserTradesByCurrency should return at most the count of trades")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetUserTradesByCurrency(t.Context(), mockUserTradesByCurrencyRequest())
		require.NoError(t, err, "GetUserTradesByCurrency must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testUserTradesResponse(), result, "GetUserTradesByCurrency should decode every field")
	})

	testSentRequests(t, (*Exchange).GetUserTradesByCurrency, WebsocketAPI.GetUserTradesByCurrency, `{"trades":[]}`, []sentRequest[UserTradesByCurrencyRequest]{
		{"every parameter with a range of trade IDs", &UserTradesByCurrencyRequest{Currency: currency.ETH, Kind: KindOption, StartID: "ETH-15", EndID: "ETH-900", Count: 5, Sorting: "desc", Historical: true, SubaccountID: 2300}, `private/get_user_trades_by_currency {"currency":"ETH","kind":"option","start_id":"ETH-15","end_id":"ETH-900","count":5,"sorting":"desc","historical":true,"subaccount_id":2300}`},
		{"every parameter with a range of time", &UserTradesByCurrencyRequest{Currency: currency.BTC, Kind: KindFuture, Count: 5, StartTime: time.UnixMilli(1700000000123), EndTime: time.UnixMilli(1700000001456), Sorting: "desc", Historical: true, SubaccountID: 2300}, `private/get_user_trades_by_currency {"currency":"BTC","kind":"future","count":5,"sorting":"desc","historical":true,"subaccount_id":2300,"start_timestamp":1700000000123,"end_timestamp":1700000001456}`},
		{"every combo", &UserTradesByCurrencyRequest{Currency: currency.BTC, Kind: "combo"}, `private/get_user_trades_by_currency {"currency":"BTC","kind":"combo"}`},
		{"trades up to an ID", &UserTradesByCurrencyRequest{Currency: currency.BTC, EndID: "900"}, `private/get_user_trades_by_currency {"currency":"BTC","end_id":"900"}`},
		{"a subaccount's trades from a time", &UserTradesByCurrencyRequest{Currency: currency.BTC, StartTime: time.UnixMilli(1700000000123), SubaccountID: 23}, `private/get_user_trades_by_currency {"currency":"BTC","subaccount_id":23,"start_timestamp":1700000000123}`},
		{"historical trades up to a time, oldest first", &UserTradesByCurrencyRequest{Currency: currency.BTC, EndTime: time.UnixMilli(1700000001456), Sorting: "asc", Historical: true}, `private/get_user_trades_by_currency {"currency":"BTC","sorting":"asc","historical":true,"end_timestamp":1700000001456}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetUserTradesByCurrency(t.Context(), mockUserTradesByCurrencyRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetUserTradesByCurrency should reject a null result")
	_, err = newUnavailableServerExchange(t).GetUserTradesByCurrency(t.Context(), mockUserTradesByCurrencyRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserTradesByCurrency should return the request failure")
}

func TestGetUserTradesByCurrencyAndTime(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserTradesByCurrencyAndTime(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUserTradesByCurrencyAndTime must reject a nil request")
	_, err = e.GetUserTradesByCurrencyAndTime(t.Context(), &UserTradesByCurrencyAndTimeRequest{EndTime: time.UnixMilli(1)})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetUserTradesByCurrencyAndTime must reject an empty currency")
	_, err = e.GetUserTradesByCurrencyAndTime(t.Context(), &UserTradesByCurrencyAndTimeRequest{Currency: currency.BTC})
	require.ErrorIs(t, err, common.ErrDateUnset, "GetUserTradesByCurrencyAndTime must reject a range without a start or an end")
	_, err = e.GetUserTradesByCurrencyAndTime(t.Context(), &UserTradesByCurrencyAndTimeRequest{Currency: currency.BTC, EndTime: time.UnixMilli(1), Kind: "perpetual"})
	require.ErrorIs(t, err, errInvalidKind, "GetUserTradesByCurrencyAndTime must reject an undocumented kind")
	_, err = e.GetUserTradesByCurrencyAndTime(t.Context(), &UserTradesByCurrencyAndTimeRequest{Currency: currency.BTC, EndTime: time.UnixMilli(1), Count: 1001})
	require.ErrorIs(t, err, errInvalidCount, "GetUserTradesByCurrencyAndTime must reject a count over 1000")
	_, err = e.GetUserTradesByCurrencyAndTime(t.Context(), &UserTradesByCurrencyAndTimeRequest{Currency: currency.BTC, EndTime: time.UnixMilli(1), Sorting: "newest"})
	require.ErrorIs(t, err, errInvalidUserTradesSorting, "GetUserTradesByCurrencyAndTime must reject an undocumented sorting")
	_, err = e.GetUserTradesByCurrencyAndTime(t.Context(), &UserTradesByCurrencyAndTimeRequest{Currency: currency.BTC, StartTime: time.UnixMilli(2), EndTime: time.UnixMilli(1)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUserTradesByCurrencyAndTime must reject a start after the end")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetUserTradesByCurrencyAndTime(t.Context(), &UserTradesByCurrencyAndTimeRequest{Currency: currency.BTC, StartTime: time.Now().Add(-24 * time.Hour), EndTime: time.Now(), Count: 1})
		require.NoError(t, err, "GetUserTradesByCurrencyAndTime must not error")
		assert.LessOrEqual(t, len(result.Trades), 1, "GetUserTradesByCurrencyAndTime should return at most the count of trades")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetUserTradesByCurrencyAndTime(t.Context(), mockUserTradesByCurrencyAndTimeRequest())
		require.NoError(t, err, "GetUserTradesByCurrencyAndTime must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testUserTradesResponse(), result, "GetUserTradesByCurrencyAndTime should decode every field")
	})

	testSentRequests(t, (*Exchange).GetUserTradesByCurrencyAndTime, WebsocketAPI.GetUserTradesByCurrencyAndTime, `{"trades":[]}`, []sentRequest[UserTradesByCurrencyAndTimeRequest]{
		{"every parameter", &UserTradesByCurrencyAndTimeRequest{Currency: currency.BTC, Kind: KindOption, Count: 5, StartTime: time.UnixMilli(1700000000123), EndTime: time.UnixMilli(1700000001456), Sorting: "desc", Historical: true, SubaccountID: 2300}, `private/get_user_trades_by_currency_and_time {"currency":"BTC","kind":"option","count":5,"sorting":"desc","historical":true,"subaccount_id":2300,"start_timestamp":1700000000123,"end_timestamp":1700000001456}`},
		{"every combo", &UserTradesByCurrencyAndTimeRequest{Currency: currency.BTC, Kind: "combo", StartTime: time.UnixMilli(1700000000123)}, `private/get_user_trades_by_currency_and_time {"currency":"BTC","kind":"combo","start_timestamp":1700000000123}`},
		{"a subaccount's trades from a time", &UserTradesByCurrencyAndTimeRequest{Currency: currency.BTC, StartTime: time.UnixMilli(1700000000123), SubaccountID: 23}, `private/get_user_trades_by_currency_and_time {"currency":"BTC","subaccount_id":23,"start_timestamp":1700000000123}`},
		{"historical trades up to a time, oldest first", &UserTradesByCurrencyAndTimeRequest{Currency: currency.BTC, EndTime: time.UnixMilli(1700000001456), Sorting: "asc", Historical: true}, `private/get_user_trades_by_currency_and_time {"currency":"BTC","sorting":"asc","historical":true,"end_timestamp":1700000001456}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetUserTradesByCurrencyAndTime(t.Context(), mockUserTradesByCurrencyAndTimeRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetUserTradesByCurrencyAndTime should reject a null result")
	_, err = newUnavailableServerExchange(t).GetUserTradesByCurrencyAndTime(t.Context(), mockUserTradesByCurrencyAndTimeRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserTradesByCurrencyAndTime should return the request failure")
}

func TestGetUserTradesByInstrument(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]UserTradesResponse{
		`"has_more":true`: {HasMore: true},
	})
	_, err := e.GetUserTradesByInstrument(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUserTradesByInstrument must reject a nil request")
	_, err = e.GetUserTradesByInstrument(t.Context(), &UserTradesByInstrumentRequest{Sorting: "asc"})
	require.ErrorIs(t, err, errInstrumentNameRequired, "GetUserTradesByInstrument must reject an empty instrument name")
	_, err = e.GetUserTradesByInstrument(t.Context(), &UserTradesByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Count: 1001})
	require.ErrorIs(t, err, errInvalidCount, "GetUserTradesByInstrument must reject a count over 1000")
	_, err = e.GetUserTradesByInstrument(t.Context(), &UserTradesByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Sorting: "newest"})
	require.ErrorIs(t, err, errInvalidUserTradesSorting, "GetUserTradesByInstrument must reject an undocumented sorting")
	_, err = e.GetUserTradesByInstrument(t.Context(), &UserTradesByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", StartTime: time.UnixMilli(2), EndTime: time.UnixMilli(1)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUserTradesByInstrument must reject a start after the end")

	ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{"trades":[]}}`)
	_, err = ex.GetUserTradesByInstrument(t.Context(), &UserTradesByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", StartTime: time.UnixMilli(1600000000000), EndTime: time.UnixMilli(1700000000000), EndSequence: 9})
	require.NoError(t, err, "GetUserTradesByInstrument must not error")
	assert.JSONEq(t, `{"instrument_name":"BTC-PERPETUAL","end_seq":9,"start_timestamp":1600000000000,"end_timestamp":1700000000000}`, lastParams(), "GetUserTradesByInstrument should send the time range in Unix milliseconds")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetUserTradesByInstrument(t.Context(), &UserTradesByInstrumentRequest{InstrumentName: liveTradingInstrument, Count: 1})
		require.NoError(t, err, "GetUserTradesByInstrument must not error")
		assert.LessOrEqual(t, len(result.Trades), 1, "GetUserTradesByInstrument should return at most the count of trades")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetUserTradesByInstrument(t.Context(), mockUserTradesByInstrumentRequest())
		require.NoError(t, err, "GetUserTradesByInstrument must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testUserTradesResponse(), result, "GetUserTradesByInstrument should decode every field")
	})

	testSentRequests(t, (*Exchange).GetUserTradesByInstrument, WebsocketAPI.GetUserTradesByInstrument, `{"trades":[]}`, []sentRequest[UserTradesByInstrumentRequest]{
		{"every parameter with a range of sequence numbers", &UserTradesByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", StartSequence: 1, EndSequence: 9000, Count: 5, Sorting: "desc", Historical: true, SubaccountID: 2300}, `private/get_user_trades_by_instrument {"instrument_name":"BTC-PERPETUAL","start_seq":1,"end_seq":9000,"count":5,"historical":true,"sorting":"desc","subaccount_id":2300}`},
		{"every parameter with a range of time", &UserTradesByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Count: 5, StartTime: time.UnixMilli(1700000000123), EndTime: time.UnixMilli(1700000001456), Sorting: "desc", Historical: true, SubaccountID: 2300}, `private/get_user_trades_by_instrument {"instrument_name":"BTC-PERPETUAL","count":5,"historical":true,"sorting":"desc","subaccount_id":2300,"start_timestamp":1700000000123,"end_timestamp":1700000001456}`},
		{"trades up to a sequence number", &UserTradesByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", EndSequence: 9000}, `private/get_user_trades_by_instrument {"instrument_name":"BTC-PERPETUAL","end_seq":9000}`},
		{"a subaccount's trades from a time", &UserTradesByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", StartTime: time.UnixMilli(1700000000123), SubaccountID: 23}, `private/get_user_trades_by_instrument {"instrument_name":"BTC-PERPETUAL","subaccount_id":23,"start_timestamp":1700000000123}`},
		{"historical trades up to a time, oldest first", &UserTradesByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", EndTime: time.UnixMilli(1700000001456), Sorting: "asc", Historical: true}, `private/get_user_trades_by_instrument {"instrument_name":"BTC-PERPETUAL","historical":true,"sorting":"asc","end_timestamp":1700000001456}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetUserTradesByInstrument(t.Context(), mockUserTradesByInstrumentRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetUserTradesByInstrument should reject a null result")
	_, err = newUnavailableServerExchange(t).GetUserTradesByInstrument(t.Context(), mockUserTradesByInstrumentRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserTradesByInstrument should return the request failure")
}

func TestGetUserTradesByInstrumentAndTime(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserTradesByInstrumentAndTime(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUserTradesByInstrumentAndTime must reject a nil request")
	_, err = e.GetUserTradesByInstrumentAndTime(t.Context(), &UserTradesByInstrumentAndTimeRequest{EndTime: time.UnixMilli(1)})
	require.ErrorIs(t, err, errInstrumentNameRequired, "GetUserTradesByInstrumentAndTime must reject an empty instrument name")
	_, err = e.GetUserTradesByInstrumentAndTime(t.Context(), &UserTradesByInstrumentAndTimeRequest{InstrumentName: "BTC-PERPETUAL"})
	require.ErrorIs(t, err, common.ErrDateUnset, "GetUserTradesByInstrumentAndTime must reject a range without a start or an end")
	_, err = e.GetUserTradesByInstrumentAndTime(t.Context(), &UserTradesByInstrumentAndTimeRequest{InstrumentName: "BTC-PERPETUAL", EndTime: time.UnixMilli(1), Count: 1001})
	require.ErrorIs(t, err, errInvalidCount, "GetUserTradesByInstrumentAndTime must reject a count over 1000")
	_, err = e.GetUserTradesByInstrumentAndTime(t.Context(), &UserTradesByInstrumentAndTimeRequest{InstrumentName: "BTC-PERPETUAL", EndTime: time.UnixMilli(1), Sorting: "newest"})
	require.ErrorIs(t, err, errInvalidUserTradesSorting, "GetUserTradesByInstrumentAndTime must reject an undocumented sorting")
	_, err = e.GetUserTradesByInstrumentAndTime(t.Context(), &UserTradesByInstrumentAndTimeRequest{InstrumentName: "BTC-PERPETUAL", StartTime: time.UnixMilli(2), EndTime: time.UnixMilli(1)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUserTradesByInstrumentAndTime must reject a start after the end")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetUserTradesByInstrumentAndTime(t.Context(), &UserTradesByInstrumentAndTimeRequest{InstrumentName: liveTradingInstrument, StartTime: time.Now().Add(-24 * time.Hour), EndTime: time.Now(), Count: 1})
		require.NoError(t, err, "GetUserTradesByInstrumentAndTime must not error")
		assert.LessOrEqual(t, len(result.Trades), 1, "GetUserTradesByInstrumentAndTime should return at most the count of trades")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetUserTradesByInstrumentAndTime(t.Context(), mockUserTradesByInstrumentAndTimeRequest())
		require.NoError(t, err, "GetUserTradesByInstrumentAndTime must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testUserTradesResponse(), result, "GetUserTradesByInstrumentAndTime should decode every field")
	})

	testSentRequests(t, (*Exchange).GetUserTradesByInstrumentAndTime, WebsocketAPI.GetUserTradesByInstrumentAndTime, `{"trades":[]}`, []sentRequest[UserTradesByInstrumentAndTimeRequest]{
		{"every parameter", &UserTradesByInstrumentAndTimeRequest{InstrumentName: "BTC-PERPETUAL", Count: 5, StartTime: time.UnixMilli(1700000000123), EndTime: time.UnixMilli(1700000001456), Sorting: "desc", Historical: true, SubaccountID: 2300}, `private/get_user_trades_by_instrument_and_time {"instrument_name":"BTC-PERPETUAL","count":5,"sorting":"desc","historical":true,"subaccount_id":2300,"start_timestamp":1700000000123,"end_timestamp":1700000001456}`},
		{"a subaccount's trades from a time", &UserTradesByInstrumentAndTimeRequest{InstrumentName: "BTC-PERPETUAL", StartTime: time.UnixMilli(1700000000123), SubaccountID: 23}, `private/get_user_trades_by_instrument_and_time {"instrument_name":"BTC-PERPETUAL","subaccount_id":23,"start_timestamp":1700000000123}`},
		{"historical trades up to a time, oldest first", &UserTradesByInstrumentAndTimeRequest{InstrumentName: "BTC-PERPETUAL", EndTime: time.UnixMilli(1700000001456), Sorting: "asc", Historical: true}, `private/get_user_trades_by_instrument_and_time {"instrument_name":"BTC-PERPETUAL","sorting":"asc","historical":true,"end_timestamp":1700000001456}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetUserTradesByInstrumentAndTime(t.Context(), mockUserTradesByInstrumentAndTimeRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetUserTradesByInstrumentAndTime should reject a null result")
	_, err = newUnavailableServerExchange(t).GetUserTradesByInstrumentAndTime(t.Context(), mockUserTradesByInstrumentAndTimeRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserTradesByInstrumentAndTime should return the request failure")
}

func TestGetUserTradesByOrder(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]UserTradeResponse{
		`"advanced":"implv"`:                                       {Advanced: "implv"},
		`"block_rfq_quote_id":19`:                                  {BlockRFQQuoteID: 19},
		`"combo_trade_id":"BTC-3001"`:                              {ComboTradeID: "BTC-3001"},
		`"legs":[{"trade_id":"BTC-3002"},{"trade_id":"BTC-3003"}]`: {Legs: []UserTradeResponse{{TradeID: "BTC-3002"}, {TradeID: "BTC-3003"}}},
		`"liquidation":"MT"`:                                       {Liquidation: "MT"},
		`"mmp":true`:                                               {MarketMakerProtection: true},
		`"post_only":true`:                                         {PostOnly: true},
		`"quote_id":"20"`:                                          {QuoteID: "20"},
		`"quote_set_id":"21"`:                                      {QuoteSetID: "21"},
		`"risk_reducing":true`:                                     {RiskReducing: true},
		`"self_trade":true`:                                        {SelfTrade: true},
		`"starbase_client_order_id":"17"`:                          {StarbaseClientOrderID: "17"},
		`"starbase_match_id":236633583815503872`:                   {StarbaseMatchID: 236633583815503872},
		`"starbase_order_id":18`:                                   {StarbaseOrderID: 18},
		`"starbase_timestamp":1792107442821580489`:                 {StarbaseTimestamp: types.Time(time.Unix(0, 1792107442821580489))},
		`"trade_allocations":[{"user_id":7,"amount":0.5,"fee":0.0001}]`: {TradeAllocations: []TradeAllocation{{UserID: "7", Amount: 0.5, Fee: 0.0001}}},
		`"block_delayed":1797840000000`:                                 {BlockDelayedUntil: types.Time(time.UnixMilli(1797840000000))},
		`"matching_id":"BTC-17"`:                                        {MatchingID: "BTC-17"},
	})
	_, err := e.GetUserTradesByOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUserTradesByOrder must reject a nil request")
	_, err = e.GetUserTradesByOrder(t.Context(), &UserTradesByOrderRequest{Sorting: "asc"})
	require.ErrorIs(t, err, errOrderIDRequired, "GetUserTradesByOrder must reject an empty order ID")
	_, err = e.GetUserTradesByOrder(t.Context(), &UserTradesByOrderRequest{OrderID: mockUserTradesOrderID, Sorting: "newest"})
	require.ErrorIs(t, err, errInvalidUserTradesSorting, "GetUserTradesByOrder must reject an undocumented sorting")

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
		result, err := e.GetUserTradesByOrder(t.Context(), &UserTradesByOrderRequest{OrderID: liveTestOrderID})
		require.NoError(t, err, "GetUserTradesByOrder must not error")
		require.NotEmpty(t, result, "GetUserTradesByOrder must return the order's trades")
		for i := range result {
			assert.Equalf(t, liveTestOrderID, result[i].OrderID, "GetUserTradesByOrder should return only the order's trades, not trade %s", result[i].TradeID)
			assert.NotEmptyf(t, result[i].TradeID, "GetUserTradesByOrder should return the ID of trade %d", i)
			assert.NotEmptyf(t, result[i].InstrumentName, "GetUserTradesByOrder should return the instrument of trade %s", result[i].TradeID)
			assert.Falsef(t, result[i].Timestamp.Time().IsZero(), "GetUserTradesByOrder should return the time of trade %s", result[i].TradeID)
			assert.Positivef(t, result[i].Amount, "GetUserTradesByOrder should return the amount of trade %s", result[i].TradeID)
		}
	})

	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, sent := newUnknownOrderExchange(t, func(string) string { return orderNotFoundReply })
		result, err := ex.GetUserTradesByOrder(t.Context(), &UserTradesByOrderRequest{OrderID: "1"})
		if mockTests {
			assert.Equal(t, []string{`private/get_user_trades_by_order {"order_id":"1"}`}, sent(), "GetUserTradesByOrder should send one request for order ID 1's trades")
		} else if err == nil {
			// The method's documentation gives no refusal, so Deribit may answer with no trades instead
			assert.Empty(t, result, "GetUserTradesByOrder should return no trades for an order Deribit does not know")
			return
		}
		requireOrderNotFound(t, err, "GetUserTradesByOrder")
		assert.Nil(t, result, "GetUserTradesByOrder should return no trades with the refusal")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetUserTradesByOrder(t.Context(), &UserTradesByOrderRequest{OrderID: mockUserTradesOrderID})
		require.NoError(t, err, "GetUserTradesByOrder must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testUserTradesByOrder(), result, "GetUserTradesByOrder should decode every field")
	})

	t.Run("an order without trades", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return `{"jsonrpc":"2.0","result":[]}` })
		result, err := ex.GetUserTradesByOrder(t.Context(), &UserTradesByOrderRequest{OrderID: mockUserTradesOrderID})
		require.NoError(t, err, "GetUserTradesByOrder must not error for an order without trades")
		assert.Empty(t, result, "GetUserTradesByOrder should return no trades for an order without trades")
		assert.Equal(t, []string{`private/get_user_trades_by_order {"order_id":"` + mockUserTradesOrderID + `"}`}, sent(), "GetUserTradesByOrder should send one request for the order's trades")
	})

	testSentRequests(t, (*Exchange).GetUserTradesByOrder, WebsocketAPI.GetUserTradesByOrder, "[]", []sentRequest[UserTradesByOrderRequest]{
		{"every parameter", &UserTradesByOrderRequest{OrderID: mockUserTradesOrderID, Sorting: "desc", Historical: true, SubaccountID: 2300}, `private/get_user_trades_by_order {"order_id":"` + mockUserTradesOrderID + `","sorting":"desc","historical":true,"subaccount_id":2300}`},
		{"a subaccount alone", &UserTradesByOrderRequest{OrderID: mockUserTradesOrderID, SubaccountID: 23}, `private/get_user_trades_by_order {"order_id":"` + mockUserTradesOrderID + `","subaccount_id":23}`},
		{"historical trades up to a time, oldest first", &UserTradesByOrderRequest{OrderID: mockUserTradesOrderID, Sorting: "asc", Historical: true}, `private/get_user_trades_by_order {"order_id":"` + mockUserTradesOrderID + `","sorting":"asc","historical":true}`},
	})

	_, err = newUnavailableServerExchange(t).GetUserTradesByOrder(t.Context(), &UserTradesByOrderRequest{OrderID: mockUserTradesOrderID})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserTradesByOrder should return the request failure")
}

func TestMovePositions(t *testing.T) {
	t.Parallel()
	_, err := e.MovePositions(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "MovePositions must reject a nil request")
	_, err = e.MovePositions(t.Context(), &MovePositionsRequest{TargetUID: 23})
	require.ErrorIs(t, err, errSourceUIDRequired, "MovePositions must reject an empty source subaccount")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.MovePositions(t.Context(), newLiveTradingMovePositionsRequest(t))
		requireRefusedOnMerits(t, err, "MovePositions")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.MovePositions(t.Context(), mockMovePositionsRequest())
		require.NoError(t, err, "MovePositions must not error")
		assert.Equal(t, testPositionMoveTrades(), result, "MovePositions should decode every field")
	})

	_, err = newUnavailableServerExchange(t).MovePositions(t.Context(), mockMovePositionsRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "MovePositions should return the request failure")
}

func TestResetMarketMakerProtection(t *testing.T) {
	t.Parallel()
	err := e.ResetMarketMakerProtection(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ResetMarketMakerProtection must reject a nil request")
	err = e.ResetMarketMakerProtection(t.Context(), &MarketMakerProtectionGroupRequest{MarketMakerProtectionGroup: "MassQuoteBot7"})
	require.ErrorIs(t, err, errMarketMakerProtectionIndexNameRequired, "ResetMarketMakerProtection must reject an empty index name")
	err = e.ResetMarketMakerProtection(t.Context(), &MarketMakerProtectionGroupRequest{IndexName: marketMakerProtectionIndexNameAll})
	require.ErrorIs(t, err, errMarketMakerProtectionIndexNameAllNeedsBlockRFQ, "ResetMarketMakerProtection must reject every index outside block RFQ MMP")
	limited, noDelay := newRateLimitedServerExchange(t, `{"jsonrpc":"2.0","result":"ok"}`)
	assert.NoError(t, limited.ResetMarketMakerProtection(noDelay, mockMarketMakerProtectionGroupRequest()), "ResetMarketMakerProtection should be limited as a non-matching engine request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		setLiveTradingMarketMakerProtectionConfig(t, e.SetMarketMakerProtectionConfig)
		arg := &MarketMakerProtectionGroupRequest{IndexName: liveTradingIndexName}
		require.NoError(t, e.ResetMarketMakerProtection(t.Context(), arg), "ResetMarketMakerProtection must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		arg := mockMarketMakerProtectionGroupRequest()
		require.NoError(t, e.ResetMarketMakerProtection(t.Context(), arg), "ResetMarketMakerProtection must not error")
	})

	testSentRequests(t, withoutResult((*Exchange).ResetMarketMakerProtection), withoutResult(WebsocketAPI.ResetMarketMakerProtection), `"ok"`, []sentRequest[MarketMakerProtectionGroupRequest]{
		{"a mass quote group", &MarketMakerProtectionGroupRequest{IndexName: "btc_usd", MarketMakerProtectionGroup: "MassQuoteBot7"}, `private/reset_mmp {"index_name":"btc_usd","mmp_group":"MassQuoteBot7"}`},
		{"every index's block RFQ protection", &MarketMakerProtectionGroupRequest{IndexName: marketMakerProtectionIndexNameAll, BlockRFQ: true}, `private/reset_mmp {"index_name":"all","block_rfq":true}`},
	})

	err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":"failed"}`).ResetMarketMakerProtection(t.Context(), mockMarketMakerProtectionGroupRequest())
	assert.ErrorIs(t, err, errUnexpectedResult, "ResetMarketMakerProtection should reject a result other than ok")
	err = newUnavailableServerExchange(t).ResetMarketMakerProtection(t.Context(), mockMarketMakerProtectionGroupRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "ResetMarketMakerProtection should return the request failure")
}

func TestSell(t *testing.T) {
	t.Parallel()
	_, err := e.Sell(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "Sell must reject a nil request")
	_, err = e.Sell(t.Context(), &OrderRequest{InstrumentName: "ETH-PERPETUAL", Type: OrderTypeLimit, Label: "gct", Price: 50000, TimeInForce: "good_til_day", TriggerPrice: 49000, TriggerOffset: 10, Trigger: "mark_price", Advanced: "usd", LinkedOrderType: "one_triggers_other", TriggerFillCondition: "first_hit", DisplayAmount: 5})
	require.ErrorIs(t, err, errInvalidAmount, "Sell must reject an order without a size")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		result, err := e.Sell(t.Context(), newLiveTradingOrderRequest(t, DirectionSell))
		require.NoError(t, err, "Sell must not error")
		assert.Equal(t, "open", result.Order.OrderState, "Sell should place a resting order")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.Sell(t.Context(), mockSellRequest())
		require.NoError(t, err, "Sell must not error")
		assert.Equal(t, testPlacedOrderResponse(), result, "Sell should decode every field")
	})

	testSentRequests(t, (*Exchange).Sell, WebsocketAPI.Sell, `{"order":{},"trades":[]}`, []sentRequest[OrderRequest]{
		{
			"an iceberg order",
			&OrderRequest{InstrumentName: "ETH-PERPETUAL", Amount: 100, Contracts: 100, Type: OrderTypeLimit, Label: "gct", Price: 4000, TimeInForce: "good_til_day", DisplayAmount: 20, PostOnly: true, RejectPostOnly: true, MarketMakerProtection: true, ValidUntil: time.UnixMilli(1700000000123)},
			`private/sell {"instrument_name":"ETH-PERPETUAL","amount":100,"contracts":100,"type":"limit","label":"gct","price":4000,"time_in_force":"good_til_day","display_amount":20,"post_only":true,"reject_post_only":true,"mmp":true,"valid_until":1700000000123}`,
		},
		{
			"an option order priced in implied volatility",
			&OrderRequest{InstrumentName: "ETH-27NOV26-5000-C", Amount: 1, Type: OrderTypeLimit, Price: 45, ReduceOnly: true, Advanced: "implv"},
			`private/sell {"instrument_name":"ETH-27NOV26-5000-C","amount":1,"type":"limit","price":45,"post_only":false,"reduce_only":true,"advanced":"implv"}`,
		},
		{
			"a stop limit order",
			&OrderRequest{InstrumentName: "ETH-PERPETUAL", Contracts: 3, Type: OrderTypeStopLimit, Price: 3900, TriggerPrice: 3950, Trigger: "last_price"},
			`private/sell {"instrument_name":"ETH-PERPETUAL","contracts":3,"type":"stop_limit","price":3900,"post_only":false,"trigger_price":3950,"trigger":"last_price"}`,
		},
		{
			"a market order",
			&OrderRequest{InstrumentName: "ETH-PERPETUAL", Amount: 100, Type: OrderTypeMarket},
			`private/sell {"instrument_name":"ETH-PERPETUAL","amount":100,"type":"market","post_only":false}`,
		},
		{
			"a market limit order",
			&OrderRequest{InstrumentName: "ETH-PERPETUAL", Amount: 100, Type: OrderTypeMarketLimit},
			`private/sell {"instrument_name":"ETH-PERPETUAL","amount":100,"type":"market_limit","post_only":false}`,
		},
		{
			"a stop market order",
			&OrderRequest{InstrumentName: "ETH-PERPETUAL", Amount: 100, Type: OrderTypeStopMarket, TriggerPrice: 50500, Trigger: "mark_price"},
			`private/sell {"instrument_name":"ETH-PERPETUAL","amount":100,"type":"stop_market","post_only":false,"trigger_price":50500,"trigger":"mark_price"}`,
		},
		{
			"a take limit order",
			&OrderRequest{InstrumentName: "ETH-PERPETUAL", Amount: 100, Type: OrderTypeTakeLimit, Price: 51000, TriggerPrice: 50500, Trigger: "last_price"},
			`private/sell {"instrument_name":"ETH-PERPETUAL","amount":100,"type":"take_limit","price":51000,"post_only":false,"trigger_price":50500,"trigger":"last_price"}`,
		},
		{
			"a take market order",
			&OrderRequest{InstrumentName: "ETH-PERPETUAL", Amount: 100, Type: OrderTypeTakeMarket, TriggerPrice: 50500, Trigger: "index_price"},
			`private/sell {"instrument_name":"ETH-PERPETUAL","amount":100,"type":"take_market","post_only":false,"trigger_price":50500,"trigger":"index_price"}`,
		},
		{
			"a linked trailing stop",
			&OrderRequest{
				InstrumentName: "ETH-PERPETUAL", Amount: 20, Type: OrderTypeTrailingStop, TriggerOffset: 50, Trigger: "mark_price", LinkedOrderType: "one_triggers_other", TriggerFillCondition: "incremental",
				OTOCOConfig: []SecondaryOrder{{Amount: 20, Direction: DirectionBuy, Type: OrderTypeLimit, Price: 3500}},
			},
			`private/sell {"instrument_name":"ETH-PERPETUAL","amount":20,"type":"trailing_stop","post_only":false,"trigger_offset":50,"trigger":"mark_price","linked_order_type":"one_triggers_other","trigger_fill_condition":"incremental","otoco_config":[{"amount":20,"direction":"buy","type":"limit","price":3500}]}`,
		},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).Sell(t.Context(), mockSellRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "Sell should reject a null result")
	_, err = newUnavailableServerExchange(t).Sell(t.Context(), mockSellRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "Sell should return the request failure")
}

func TestSetMarketMakerProtectionConfig(t *testing.T) {
	t.Parallel()
	_, err := e.SetMarketMakerProtectionConfig(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SetMarketMakerProtectionConfig must reject a nil request")
	_, err = e.SetMarketMakerProtectionConfig(t.Context(), &SetMarketMakerProtectionConfigRequest{Interval: time.Minute, MarketMakerProtectionGroup: "MassQuoteBot7"})
	require.ErrorIs(t, err, errMarketMakerProtectionIndexNameRequired, "SetMarketMakerProtectionConfig must reject an empty index name")
	_, err = e.SetMarketMakerProtectionConfig(t.Context(), &SetMarketMakerProtectionConfigRequest{IndexName: "btc_usd", Interval: time.Hour + time.Second})
	require.ErrorIs(t, err, errInvalidMarketMakerProtectionInterval, "SetMarketMakerProtectionConfig must reject an interval over an hour")
	_, err = e.SetMarketMakerProtectionConfig(t.Context(), &SetMarketMakerProtectionConfigRequest{IndexName: "btc_usd", Interval: time.Minute, FrozenTime: 1500 * time.Millisecond})
	require.ErrorIs(t, err, errInvalidMarketMakerProtectionFrozenTime, "SetMarketMakerProtectionConfig must reject a frozen time that is not whole seconds")
	_, err = e.SetMarketMakerProtectionConfig(t.Context(), &SetMarketMakerProtectionConfigRequest{IndexName: marketMakerProtectionIndexNameAll, BlockRFQ: true, TradeCountLimit: 1001})
	require.ErrorIs(t, err, errInvalidMarketMakerProtectionTradeCountLimit, "SetMarketMakerProtectionConfig must reject a trade count limit over 1000")

	ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":[]}`)
	_, err = ex.SetMarketMakerProtectionConfig(t.Context(), &SetMarketMakerProtectionConfigRequest{IndexName: "btc_usd", FrozenTime: 90 * time.Second})
	require.NoError(t, err, "SetMarketMakerProtectionConfig must not error")
	assert.JSONEq(t, `{"index_name":"btc_usd","interval":0,"frozen_time":90,"max_quote_quantity":0}`, lastParams(), "SetMarketMakerProtectionConfig should send the times in seconds, and a zero interval, which removes the configuration")
	t.Run("trade count limit of 1000", func(t *testing.T) {
		t.Parallel()
		ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":[]}`)
		_, err := ex.SetMarketMakerProtectionConfig(t.Context(), &SetMarketMakerProtectionConfigRequest{IndexName: marketMakerProtectionIndexNameAll, BlockRFQ: true, TradeCountLimit: 1000})
		require.NoError(t, err, "SetMarketMakerProtectionConfig must not error for a trade count limit of 1000")
		assert.JSONEq(t, `{"index_name":"all","block_rfq":true,"trade_count_limit":1000,"interval":0,"frozen_time":0,"max_quote_quantity":0}`, lastParams(), "SetMarketMakerProtectionConfig should send a trade count limit of 1000")
	})
	limited, noDelay := newRateLimitedServerExchange(t, `{"jsonrpc":"2.0","result":[]}`)
	_, err = limited.SetMarketMakerProtectionConfig(noDelay, mockSetMarketMakerProtectionConfigRequest())
	assert.NoError(t, err, "SetMarketMakerProtectionConfig should be limited as a non-matching engine request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		result := setLiveTradingMarketMakerProtectionConfig(t, e.SetMarketMakerProtectionConfig)
		assert.NotEmpty(t, result, "SetMarketMakerProtectionConfig should return the configuration")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.SetMarketMakerProtectionConfig(t.Context(), mockSetMarketMakerProtectionConfigRequest())
		require.NoError(t, err, "SetMarketMakerProtectionConfig must not error")
		assert.Equal(t, testSetMarketMakerProtectionConfigs(), result, "SetMarketMakerProtectionConfig should decode every field")
	})

	testSentRequests(t, (*Exchange).SetMarketMakerProtectionConfig, WebsocketAPI.SetMarketMakerProtectionConfig, "[]", []sentRequest[SetMarketMakerProtectionConfigRequest]{
		{
			"a mass quote group's every limit",
			&SetMarketMakerProtectionConfigRequest{IndexName: "btc_usd", Interval: 10 * time.Second, FrozenTime: 20 * time.Second, MarketMakerProtectionGroup: "MassQuoteBot7", QuantityLimit: 1.5, DeltaLimit: 2.5, VegaLimit: 3.5, MaxQuoteQuantity: 4.5},
			`private/set_mmp_config {"index_name":"btc_usd","mmp_group":"MassQuoteBot7","quantity_limit":1.5,"delta_limit":2.5,"vega_limit":3.5,"max_quote_quantity":4.5,"interval":10,"frozen_time":20}`,
		},
		{
			"block RFQ protection",
			&SetMarketMakerProtectionConfigRequest{IndexName: "all", Interval: 10 * time.Second, FrozenTime: 20 * time.Second, MaxQuoteQuantity: 4.5, BlockRFQ: true, TradeCountLimit: 6},
			`private/set_mmp_config {"index_name":"all","max_quote_quantity":4.5,"block_rfq":true,"trade_count_limit":6,"interval":10,"frozen_time":20}`,
		},
	})

	_, err = newUnavailableServerExchange(t).SetMarketMakerProtectionConfig(t.Context(), mockSetMarketMakerProtectionConfigRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "SetMarketMakerProtectionConfig should return the request failure")
}

func TestCancelAllResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var result CancelAllResponse
	for _, count := range []uint64{4, 14} {
		t.Run(strconv.FormatUint(count, 10), func(t *testing.T) {
			require.NoError(t, json.Unmarshal([]byte(strconv.FormatUint(count, 10)), &result), "Unmarshal must not error for a count")
			assert.Equal(t, CancelAllResponse{CancelledCount: count}, result, "UnmarshalJSON should decode the count")
		})
	}

	data := `[{"instrument_name":"BTC-PERPETUAL","currency":"BTC","type":"limit","result":[{"order_id":"1"},{"order_id":"2"}]},{"currency":"ETH","type":"stop","result":[]}]`
	require.NoError(t, json.Unmarshal([]byte(data), &result), "Unmarshal must not error for execution reports")
	exp := CancelAllResponse{
		CancelledCount: 2,
		ExecutionReports: []CancelExecutionReport{
			{InstrumentName: "BTC-PERPETUAL", Currency: "BTC", Type: "limit", Result: []OrderResponse{{OrderID: "1"}, {OrderID: "2"}}},
			{Currency: "ETH", Type: "stop", Result: []OrderResponse{}},
		},
	}
	assert.Equal(t, exp, result, "UnmarshalJSON should decode the execution reports and count their orders")

	t.Run("orders in more than one report", func(t *testing.T) {
		t.Parallel()
		var reports CancelAllResponse
		// Reports beside each other share their currency, their type or both, and an empty one has others after it
		data := `[{"currency":"BTC","type":"limit","result":[{"order_id":"1"}]},{"instrument_name":"ETH-PERPETUAL","currency":"ETH","type":"limit","result":[{"order_id":"2"},{"order_id":"3"}]},{"instrument_name":"ETH-25DEC26","currency":"ETH","type":"limit","result":[{"order_id":"4"}]},{"currency":"ETH","type":"trailing_stop","result":[]},{"currency":"ETH","type":"stop","result":[{"order_id":"5"},{"order_id":"6"},{"order_id":"7"}]}]`
		require.NoError(t, json.Unmarshal([]byte(data), &reports), "Unmarshal must not error for execution reports")
		exp := CancelAllResponse{
			CancelledCount: 7,
			ExecutionReports: []CancelExecutionReport{
				{Currency: "BTC", Type: "limit", Result: []OrderResponse{{OrderID: "1"}}},
				{InstrumentName: "ETH-PERPETUAL", Currency: "ETH", Type: "limit", Result: []OrderResponse{{OrderID: "2"}, {OrderID: "3"}}},
				{InstrumentName: "ETH-25DEC26", Currency: "ETH", Type: "limit", Result: []OrderResponse{{OrderID: "4"}}},
				{Currency: "ETH", Type: "trailing_stop", Result: []OrderResponse{}},
				{Currency: "ETH", Type: "stop", Result: []OrderResponse{{OrderID: "5"}, {OrderID: "6"}, {OrderID: "7"}}},
			},
		}
		assert.Equal(t, exp, reports, "UnmarshalJSON should decode each report and count the orders of all")
	})

	t.Run("a report of a request that failed", func(t *testing.T) {
		t.Parallel()
		var reports CancelAllResponse
		data := `[{"currency":"ETH","type":"limit","error":{"message":"matching_engine_queue_full","code":10047}},{"currency":"BTC","type":"limit","result":[{"order_id":"1"}]}]`
		require.NoError(t, json.Unmarshal([]byte(data), &reports), "Unmarshal must not error for a failed request's report")
		exp := CancelAllResponse{
			CancelledCount: 1,
			ExecutionReports: []CancelExecutionReport{
				{Currency: "ETH", Type: "limit", Error: &APIError{Code: 10047, Message: "matching_engine_queue_full"}},
				{Currency: "BTC", Type: "limit", Result: []OrderResponse{{OrderID: "1"}}},
			},
		}
		assert.Equal(t, exp, reports, "UnmarshalJSON should keep the failed request's error and count the other's orders")
	})

	// The cases decode in order into the result the payloads above filled, so a decoder that keeps what it held fails
	for _, data := range []string{`"4"`, `{}`, `[4]`, `-1`} {
		t.Run(subtestName(data), func(t *testing.T) {
			assert.ErrorIsf(t, json.Unmarshal([]byte(data), &result), errInvalidCancelAllResult, "UnmarshalJSON should reject %s", data)
		})
	}
}

func TestOrderHistoryResponseUnmarshalJSON(t *testing.T) { //nolint:tparallel // Its malformed payloads decode serially into the result decoded before them
	t.Parallel()
	var result OrderHistoryResponse
	require.NoError(t, json.Unmarshal([]byte(`[{"order_id":"1"}]`), &result), "Unmarshal must not error for a list")
	assert.Equal(t, OrderHistoryResponse{Orders: []OrderResponse{{OrderID: "1"}}}, result, "UnmarshalJSON should decode a list of orders")

	require.NoError(t, json.Unmarshal([]byte(`{"orders":[{"order_id":"2"}],"continuation":"next"}`), &result), "Unmarshal must not error for a page")
	assert.Equal(t, OrderHistoryResponse{Orders: []OrderResponse{{OrderID: "2"}}, Continuation: "next"}, result, "UnmarshalJSON should decode a page of orders and its continuation token")

	require.NoError(t, json.Unmarshal([]byte(`{"orders":[],"continuation":""}`), &result), "Unmarshal must not error for the last page")
	assert.Equal(t, OrderHistoryResponse{Orders: []OrderResponse{}}, result, "UnmarshalJSON should decode an empty last page")

	err := json.Unmarshal([]byte(`{"entries":[{"order_id":"3"}],"continuation":"next"}`), &result)
	assert.ErrorIs(t, err, errOrderHistoryOrdersMissing, "UnmarshalJSON should reject a page without an orders field")
	// The cases decode in order into the result the payloads above filled, so a decoder that keeps what it held fails
	for _, data := range []string{`[1]`, `{"orders":{}}`, `"orders"`} {
		t.Run(subtestName(data), func(t *testing.T) {
			assert.Errorf(t, json.Unmarshal([]byte(data), &result), "UnmarshalJSON should reject %s", data)
		})
	}
}

func TestMarketMakerProtectionConfigsUnmarshalJSON(t *testing.T) { //nolint:tparallel // Its malformed payloads decode serially into the result decoded before them
	t.Parallel()
	var result marketMakerProtectionConfigs
	require.NoError(t, json.Unmarshal([]byte(`{"index_name":"btc_usd","interval":60}`), &result), "Unmarshal must not error for a configuration")
	assert.Equal(t, marketMakerProtectionConfigs{{IndexName: "btc_usd", Interval: types.DurationSeconds(60 * time.Second)}}, result, "UnmarshalJSON should decode a configuration as a list of one")

	require.NoError(t, json.Unmarshal([]byte(`[{"index_name":"btc_usd","id":1},{"index_name":"eth_usd","mmp_group":"bot"}]`), &result), "Unmarshal must not error for a list")
	assert.Equal(t, marketMakerProtectionConfigs{{IndexName: "btc_usd", ID: 1}, {IndexName: "eth_usd", MarketMakerProtectionGroup: "bot"}}, result, "UnmarshalJSON should decode a list of configurations")

	t.Run("frozen time", func(t *testing.T) {
		require.NoError(t, json.Unmarshal([]byte(`{"index_name":"btc_usd","interval":60,"frozen_time":10}`), &result), "Unmarshal must not error for a configuration with a frozen time")
		assert.Equal(t, marketMakerProtectionConfigs{{IndexName: "btc_usd", Interval: types.DurationSeconds(60 * time.Second), FrozenTime: types.DurationSeconds(10 * time.Second)}}, result, "UnmarshalJSON should decode the interval and frozen time in seconds")
	})

	// The cases decode in order into the result the payloads above filled, so a decoder that keeps what it held fails
	for _, data := range []string{`{"interval":"sixty"}`, `[1]`, `"btc_usd"`} {
		t.Run(subtestName(data), func(t *testing.T) {
			assert.Errorf(t, json.Unmarshal([]byte(data), &result), "UnmarshalJSON should reject %s", data)
		})
	}
}

func TestPositionMoveTradesUnmarshalJSON(t *testing.T) { //nolint:tparallel // Its malformed payloads decode serially into the result decoded before them
	t.Parallel()
	var result positionMoveTrades
	require.NoError(t, json.Unmarshal([]byte(`[{"source_uid":3,"target_uid":23,"amount":110}]`), &result), "Unmarshal must not error for a list")
	assert.Equal(t, positionMoveTrades{{SourceUID: 3, TargetUID: 23, Amount: 110}}, result, "UnmarshalJSON should decode a list of trades")

	require.NoError(t, json.Unmarshal([]byte(`{"trades":[{"instrument_name":"BTC-PERPETUAL","direction":"buy"}]}`), &result), "Unmarshal must not error for an object")
	assert.Equal(t, positionMoveTrades{{InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy}}, result, "UnmarshalJSON should decode the trades of an object")

	// The cases decode in order into the result the payloads above filled, so a decoder that keeps what it held fails
	for _, data := range []string{`{"trades":{}}`, `[1]`, `"trades"`} {
		t.Run(subtestName(data), func(t *testing.T) {
			assert.Errorf(t, json.Unmarshal([]byte(data), &result), "UnmarshalJSON should reject %s", data)
		})
	}
}

func TestOrderRequestValidate(t *testing.T) {
	t.Parallel()
	valid := func() *OrderRequest { return &OrderRequest{InstrumentName: "BTC-PERPETUAL", Amount: 10} }
	for _, tc := range []struct {
		name   string
		modify func(*OrderRequest)
		err    error
	}{
		{name: "valid order", modify: func(*OrderRequest) {}},
		{
			name: "every field but the instrument name",
			modify: func(o *OrderRequest) {
				*o = OrderRequest{
					Amount: 10, Contracts: 1, Type: "stop_limit", Label: "gct", Price: 50000, TimeInForce: "good_til_day", DisplayAmount: 5, PostOnly: true, RejectPostOnly: true,
					ReduceOnly: true, TriggerPrice: 49000, TriggerOffset: 10, Trigger: "mark_price", Advanced: "usd", MarketMakerProtection: true, ValidUntil: time.UnixMilli(1700000000000),
					LinkedOrderType: "one_triggers_other", TriggerFillCondition: "first_hit", OTOCOConfig: []SecondaryOrder{{Amount: 10, Direction: DirectionSell}},
				}
			},
			err: errInstrumentNameRequired,
		},
		{
			name: "every number but a size",
			modify: func(o *OrderRequest) {
				o.Amount, o.Price, o.DisplayAmount, o.TriggerPrice, o.TriggerOffset = 0, 50000, 5, 49000, 10
			},
			err: errInvalidAmount,
		},
		{name: "negative amount beside contracts", modify: func(o *OrderRequest) { o.Amount, o.Contracts = -10, 1 }, err: errInvalidAmount},
		{name: "negative contracts beside an amount", modify: func(o *OrderRequest) { o.Contracts = -1 }, err: errInvalidAmount},
		{name: "contracts alone", modify: func(o *OrderRequest) { o.Amount, o.Contracts = 0, 1 }},
		{name: "undocumented type", modify: func(o *OrderRequest) { o.Type = "stop" }, err: errInvalidOrderType},
		{
			name: "stop with every text field but its trigger",
			modify: func(o *OrderRequest) {
				o.Type, o.TriggerPrice, o.Label, o.TimeInForce, o.Advanced, o.LinkedOrderType, o.TriggerFillCondition = "stop_market", 1, "gct", "good_til_day", "usd", "one_triggers_other", "first_hit"
			},
			err: errOrderTriggerRequired,
		},
		{
			name: "stop with every number but its trigger price",
			modify: func(o *OrderRequest) {
				o.Type, o.Trigger, o.Contracts, o.Price, o.DisplayAmount, o.TriggerOffset = "stop_limit", "mark_price", 1, 50000, 5, 10
			},
			err: errOrderTriggerPriceRequired,
		},
		{name: "undocumented time in force", modify: func(o *OrderRequest) { o.TimeInForce = "good_til_date" }, err: errInvalidOrderTimeInForce},
		{name: "undocumented trigger", modify: func(o *OrderRequest) { o.Trigger = "spot_price" }, err: errInvalidOrderTrigger},
		{name: "undocumented advanced type", modify: func(o *OrderRequest) { o.Advanced = "usdc" }, err: errInvalidAdvancedOrderType},
		{name: "one cancels other, on the first fill", modify: func(o *OrderRequest) { o.LinkedOrderType, o.TriggerFillCondition = "one_cancels_other", "first_hit" }},
		{name: "one triggers one cancels other, on a complete fill", modify: func(o *OrderRequest) {
			o.LinkedOrderType, o.TriggerFillCondition = "one_triggers_one_cancels_other", "complete_fill"
		}},
		{name: "one triggers other, on each fill", modify: func(o *OrderRequest) { o.LinkedOrderType, o.TriggerFillCondition = "one_triggers_other", "incremental" }},
		{name: "undocumented linked order type", modify: func(o *OrderRequest) { o.LinkedOrderType = "one_cancels_others" }, err: errInvalidLinkedOrderType},
		{name: "linked order type that only selects orders", modify: func(o *OrderRequest) { o.LinkedOrderType = "one_cancels_or_triggers_other" }, err: errInvalidLinkedOrderType},
		{name: "capitalised linked order type", modify: func(o *OrderRequest) { o.LinkedOrderType = "One_triggers_other" }, err: errInvalidLinkedOrderType},
		{name: "undocumented trigger fill condition", modify: func(o *OrderRequest) { o.TriggerFillCondition = "last_hit" }, err: errInvalidTriggerFillCondition},
		{name: "capitalised trigger fill condition", modify: func(o *OrderRequest) { o.TriggerFillCondition = "First_hit" }, err: errInvalidTriggerFillCondition},
		{name: "secondary order without amount", modify: func(o *OrderRequest) { o.OTOCOConfig = []SecondaryOrder{{Direction: DirectionSell}} }, err: errInvalidAmount},
		{name: "first of two secondary orders without amount", modify: func(o *OrderRequest) {
			o.OTOCOConfig = []SecondaryOrder{{Direction: DirectionSell}, {Amount: 10, Direction: DirectionSell}}
		}, err: errInvalidAmount},
		{name: "second of two secondary orders without amount", modify: func(o *OrderRequest) {
			o.OTOCOConfig = []SecondaryOrder{{Amount: 10, Direction: DirectionSell}, {Direction: DirectionSell}}
		}, err: errInvalidAmount},
		{name: "secondary order without amount after a buy with every field set and a sell", modify: func(o *OrderRequest) {
			withEveryField := SecondaryOrder{
				Amount: 10, Direction: DirectionBuy, Type: "take_limit", Label: "gct", Price: 47900, ReduceOnly: true, TimeInForce: "good_til_day",
				PostOnly: true, RejectPostOnly: true, TriggerPrice: 48000, TriggerOffset: 10, Trigger: "mark_price",
			}
			o.OTOCOConfig = []SecondaryOrder{withEveryField, {Amount: 10, Direction: DirectionSell}, {Direction: DirectionSell}}
		}, err: errInvalidAmount},
		{
			name: "linked order",
			modify: func(o *OrderRequest) {
				o.LinkedOrderType, o.OTOCOConfig = "one_triggers_other", []SecondaryOrder{{Amount: 10, Direction: DirectionSell}}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			arg := valid()
			tc.modify(arg)
			assert.ErrorIsf(t, arg.validate(), tc.err, "validate should return the expected error for %s", tc.name)
		})
	}
	for _, orderType := range []string{"stop_limit", "stop_market", "take_limit", "take_market"} {
		t.Run(orderType+" with every number but its trigger price", func(t *testing.T) {
			t.Parallel()
			arg := &OrderRequest{InstrumentName: "BTC-PERPETUAL", Amount: 10, Contracts: 1, Type: orderType, Trigger: "mark_price", Price: 50000, DisplayAmount: 5, TriggerOffset: 10}
			assert.ErrorIsf(t, arg.validate(), errOrderTriggerPriceRequired, "validate should refuse a %s order without its trigger price", orderType)
		})
		t.Run(orderType+" with a trigger price alone", func(t *testing.T) {
			t.Parallel()
			arg := &OrderRequest{InstrumentName: "BTC-PERPETUAL", Amount: 10, Type: orderType, Trigger: "mark_price", TriggerPrice: 49000}
			assert.NoErrorf(t, arg.validate(), "validate should accept a %s order with its trigger price", orderType)
		})
	}
	for _, linkedOrderType := range []string{"one_triggers_other", "one_cancels_other", "one_triggers_one_cancels_other"} {
		t.Run(linkedOrderType+" on an undocumented fill", func(t *testing.T) {
			t.Parallel()
			arg := valid()
			arg.LinkedOrderType, arg.TriggerFillCondition = linkedOrderType, "last_hit"
			assert.ErrorIsf(t, arg.validate(), errInvalidTriggerFillCondition, "validate should check the trigger fill condition of a %s order", linkedOrderType)
		})
	}
	for _, condition := range []string{"first_hit", "complete_fill", "incremental"} {
		t.Run(condition+" with a secondary order without amount", func(t *testing.T) {
			t.Parallel()
			arg := valid()
			arg.TriggerFillCondition, arg.OTOCOConfig = condition, []SecondaryOrder{{Direction: DirectionSell}}
			assert.ErrorIsf(t, arg.validate(), errInvalidAmount, "validate should check the secondary orders of an order placing them on %s", condition)
		})
	}
	assert.ErrorIs(t, (*OrderRequest)(nil).validate(), common.ErrNilPointer, "validate should reject a nil request")
}

func TestSecondaryOrderValidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		order SecondaryOrder
		err   error
	}{
		{name: "valid order", order: SecondaryOrder{Amount: 10, Direction: DirectionSell, Type: "take_limit", Price: 2, TriggerPrice: 1, Trigger: "mark_price"}},
		{name: "no amount", order: SecondaryOrder{Direction: DirectionSell}, err: errInvalidAmount},
		{name: "negative amount", order: SecondaryOrder{Amount: -10, Direction: DirectionSell}, err: errInvalidAmount},
		{name: "amount below one", order: SecondaryOrder{Amount: 0.1, Direction: DirectionSell}},
		{name: "every number but an amount", order: SecondaryOrder{Direction: DirectionSell, Price: 2, TriggerPrice: 1, TriggerOffset: 3}, err: errInvalidAmount},
		{name: "no direction", order: SecondaryOrder{Amount: 10}, err: errInvalidDirection},
		{name: "undocumented direction", order: SecondaryOrder{Amount: 10, Direction: "long"}, err: errInvalidDirection},
		{name: "capitalised direction", order: SecondaryOrder{Amount: 10, Direction: "Sell"}, err: errInvalidDirection},
		{name: "undocumented type", order: SecondaryOrder{Amount: 10, Direction: DirectionBuy, Type: "take"}, err: errInvalidOrderType},
		{name: "undocumented type of a sell", order: SecondaryOrder{Amount: 10, Direction: DirectionSell, Type: "take"}, err: errInvalidOrderType},
		{name: "take with every text field but its trigger", order: SecondaryOrder{Amount: 10, Direction: DirectionBuy, Type: "take_market", Label: "gct", TimeInForce: "good_til_day", TriggerPrice: 1}, err: errOrderTriggerRequired},
		{name: "take with every number but its trigger price", order: SecondaryOrder{Amount: 10, Direction: DirectionBuy, Type: "take_limit", Price: 2, Trigger: "last_price", TriggerOffset: 3}, err: errOrderTriggerPriceRequired},
		{name: "take market without a trigger price", order: SecondaryOrder{Amount: 10, Direction: DirectionBuy, Type: "take_market", Trigger: "last_price"}, err: errOrderTriggerPriceRequired},
		{name: "undocumented time in force", order: SecondaryOrder{Amount: 10, Direction: DirectionBuy, TimeInForce: "good_til_date"}, err: errInvalidOrderTimeInForce},
		{name: "undocumented trigger", order: SecondaryOrder{Amount: 10, Direction: DirectionBuy, Trigger: "spot_price"}, err: errInvalidOrderTrigger},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, tc.order.validate(), tc.err, "validate should return the expected error for %s", tc.name)
		})
	}
	for _, orderType := range []string{"stop_limit", "stop_market", "take_limit", "take_market"} {
		t.Run(orderType+" with every number but its trigger price", func(t *testing.T) {
			t.Parallel()
			arg := &SecondaryOrder{Amount: 10, Direction: DirectionBuy, Type: orderType, Trigger: "last_price", Price: 2, TriggerOffset: 3}
			assert.ErrorIsf(t, arg.validate(), errOrderTriggerPriceRequired, "validate should refuse a %s order without its trigger price", orderType)
		})
		t.Run(orderType+" with a trigger price alone", func(t *testing.T) {
			t.Parallel()
			arg := &SecondaryOrder{Amount: 10, Direction: DirectionBuy, Type: orderType, Trigger: "last_price", TriggerPrice: 1}
			assert.NoErrorf(t, arg.validate(), "validate should accept a %s order with its trigger price", orderType)
		})
	}
}

func TestCancelQuotesRequestValidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arg  *CancelQuotesRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no cancel type", arg: &CancelQuotesRequest{QuoteSetID: "futures", InstrumentName: "BTC-PERPETUAL", Kind: KindFuture, Currency: currency.BTC, CurrencyPair: "btc_usd"}, err: errInvalidCancelQuotesType},
		{name: "capitalised cancel type", arg: &CancelQuotesRequest{CancelType: "All"}, err: errInvalidCancelQuotesType},
		{name: "delta", arg: &CancelQuotesRequest{CancelType: "delta"}},
		{name: "all", arg: &CancelQuotesRequest{CancelType: "all"}},
		{name: "quote set without an ID", arg: &CancelQuotesRequest{CancelType: "quote_set_id", InstrumentName: "BTC-PERPETUAL", Kind: KindFuture, Currency: currency.BTC, CurrencyPair: "btc_usd"}, err: errCancelQuoteSetIDRequired},
		{name: "quote set", arg: &CancelQuotesRequest{CancelType: "quote_set_id", QuoteSetID: "futures"}},
		{name: "instrument without a name", arg: &CancelQuotesRequest{CancelType: "instrument", QuoteSetID: "futures", Kind: KindFuture, Currency: currency.BTC, CurrencyPair: "btc_usd"}, err: errInstrumentNameRequired},
		{name: "instrument", arg: &CancelQuotesRequest{CancelType: "instrument", InstrumentName: "BTC-PERPETUAL"}},
		{name: "instrument kind without a kind", arg: &CancelQuotesRequest{CancelType: "instrument_kind", QuoteSetID: "futures", InstrumentName: "BTC-PERPETUAL", Currency: currency.BTC, CurrencyPair: "btc_usd"}, err: errInvalidKind},
		{name: "undocumented instrument kind", arg: &CancelQuotesRequest{CancelType: "instrument_kind", Kind: "perpetual"}, err: errInvalidKind},
		{name: "instrument kind", arg: &CancelQuotesRequest{CancelType: "instrument_kind", Kind: KindOptionCombo}},
		{name: "every combo", arg: &CancelQuotesRequest{CancelType: "instrument_kind", Kind: "combo"}},
		{name: "currency without a code", arg: &CancelQuotesRequest{CancelType: "currency", QuoteSetID: "futures", InstrumentName: "BTC-PERPETUAL", Kind: KindFuture, CurrencyPair: "btc_usd"}, err: currency.ErrCurrencyCodeEmpty},
		{name: "currency", arg: &CancelQuotesRequest{CancelType: "currency", Currency: currency.BTC}},
		{name: "currency pair without a pair", arg: &CancelQuotesRequest{CancelType: "currency_pair", QuoteSetID: "futures", InstrumentName: "BTC-PERPETUAL", Kind: KindFuture, Currency: currency.BTC}, err: errCancelCurrencyPairRequired},
		{name: "currency pair", arg: &CancelQuotesRequest{CancelType: "currency_pair", CurrencyPair: "btc_usd"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cancelType := "nil request"
			if tc.arg != nil {
				cancelType = tc.arg.CancelType
			}
			assert.ErrorIsf(t, tc.arg.validate(), tc.err, "validate should return the expected error for cancel type %q", cancelType)
		})
	}
	for _, cancelType := range []string{"delta", "all", "quote_set_id", "instrument", "currency", "currency_pair"} {
		t.Run(cancelType+" with an undocumented kind", func(t *testing.T) {
			t.Parallel()
			arg := &CancelQuotesRequest{CancelType: cancelType, QuoteSetID: "futures", InstrumentName: "BTC-PERPETUAL", Kind: "perpetual", Currency: currency.BTC, CurrencyPair: "btc_usd"}
			assert.ErrorIsf(t, arg.validate(), errInvalidKind, "validate should check the kind sent with cancel type %q", cancelType)
		})
	}
}

func TestMarketMakerProtectionGroupRequestValidateQuery(t *testing.T) {
	t.Parallel()
	assert.ErrorIs(t, (*MarketMakerProtectionGroupRequest)(nil).validateQuery(), common.ErrNilPointer, "validateQuery should reject a nil request")
	assert.ErrorIs(t, (&MarketMakerProtectionGroupRequest{MarketMakerProtectionGroup: "bot"}).validateQuery(), errMarketMakerProtectionIndexNameRequired, "validateQuery should reject an MMP group without its index")
	for name, arg := range map[string]*MarketMakerProtectionGroupRequest{
		"no filter":           {},
		"index":               {IndexName: "btc_usd"},
		"index and MMP group": {IndexName: "btc_usd", MarketMakerProtectionGroup: "bot"},
		"Block RFQ":           {BlockRFQ: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, arg.validateQuery(), "validateQuery should accept %+v", arg)
		})
	}
}

func TestMassQuoteRequestValidate(t *testing.T) {
	t.Parallel()
	side := &MassQuoteSide{Price: new(1.0), Amount: new(1.0)}
	for _, tc := range []struct {
		name string
		arg  *MassQuoteRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "empty quote ID", arg: &MassQuoteRequest{MarketMakerProtectionGroup: "default", Quotes: []MassQuoteEntry{{InstrumentName: "BTC-PERPETUAL", Bid: side}}}, err: errMassQuoteIDRequired},
		{name: "empty MMP group", arg: &MassQuoteRequest{QuoteID: "1", Quotes: []MassQuoteEntry{{InstrumentName: "BTC-PERPETUAL", Bid: side}}}, err: errMarketMakerProtectionGroupRequired},
		{name: "no quotes", arg: &MassQuoteRequest{QuoteID: "1", MarketMakerProtectionGroup: "default"}, err: errMassQuotesRequired},
		{name: "quote without instrument", arg: &MassQuoteRequest{QuoteID: "1", MarketMakerProtectionGroup: "default", Quotes: []MassQuoteEntry{{QuoteSetID: "futures", Bid: side}}}, err: errInstrumentNameRequired},
		{name: "quote without side", arg: &MassQuoteRequest{QuoteID: "1", MarketMakerProtectionGroup: "default", Quotes: []MassQuoteEntry{{InstrumentName: "BTC-PERPETUAL"}}}, err: errMassQuoteSideRequired},
		{name: "quote without instrument between two others", arg: &MassQuoteRequest{QuoteID: "1", MarketMakerProtectionGroup: "default", Quotes: []MassQuoteEntry{{InstrumentName: "BTC-PERPETUAL", Bid: side, Ask: side}, {Bid: side}, {InstrumentName: "ETH-PERPETUAL", Bid: side, Ask: side}}}, err: errInstrumentNameRequired},
		{name: "quote without side between two others", arg: &MassQuoteRequest{QuoteID: "1", MarketMakerProtectionGroup: "default", Quotes: []MassQuoteEntry{{InstrumentName: "BTC-PERPETUAL", Bid: side, Ask: side}, {InstrumentName: "SOL-PERPETUAL"}, {InstrumentName: "ETH-PERPETUAL", Bid: side, Ask: side}}}, err: errMassQuoteSideRequired},
		{name: "quote without instrument after a bid and an ask", arg: &MassQuoteRequest{QuoteID: "1", MarketMakerProtectionGroup: "default", Quotes: []MassQuoteEntry{{QuoteSetID: "futures", InstrumentName: "BTC-PERPETUAL", Bid: side}, {InstrumentName: "ETH-PERPETUAL", Ask: side}, {Bid: side}}}, err: errInstrumentNameRequired},
		{name: "quote without side after a bid and an ask", arg: &MassQuoteRequest{QuoteID: "1", MarketMakerProtectionGroup: "default", Quotes: []MassQuoteEntry{{QuoteSetID: "futures", InstrumentName: "BTC-PERPETUAL", Bid: side}, {InstrumentName: "ETH-PERPETUAL", Ask: side}, {InstrumentName: "SOL-PERPETUAL"}}}, err: errMassQuoteSideRequired},
		{name: "ask alone", arg: &MassQuoteRequest{QuoteID: "1", MarketMakerProtectionGroup: "default", Quotes: []MassQuoteEntry{{InstrumentName: "BTC-PERPETUAL", Ask: side}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, tc.arg.validate(), tc.err, "validate should return the expected error for %s", tc.name)
		})
	}
}

func TestMovePositionsRequestValidate(t *testing.T) {
	t.Parallel()
	move := []PositionMove{{InstrumentName: "BTC-PERPETUAL", Amount: 10}}
	for _, tc := range []struct {
		name string
		arg  *MovePositionsRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "empty source", arg: &MovePositionsRequest{TargetUID: 2, Trades: move}, err: errSourceUIDRequired},
		{name: "empty target", arg: &MovePositionsRequest{SourceUID: 1, Trades: move}, err: errTargetUIDRequired},
		{name: "no moves", arg: &MovePositionsRequest{SourceUID: 1, TargetUID: 2}, err: errPositionMovesRequired},
		{name: "move without instrument", arg: &MovePositionsRequest{SourceUID: 1, TargetUID: 2, Trades: []PositionMove{{Amount: 10}}}, err: errInstrumentNameRequired},
		{name: "move without amount", arg: &MovePositionsRequest{SourceUID: 1, TargetUID: 2, Trades: []PositionMove{{InstrumentName: "BTC-PERPETUAL", Price: 50000}}}, err: errInvalidAmount},
		{name: "move without instrument between two others", arg: &MovePositionsRequest{SourceUID: 1, TargetUID: 2, Trades: []PositionMove{move[0], {Amount: 10}, move[0]}}, err: errInstrumentNameRequired},
		{name: "move of a negative amount between two others", arg: &MovePositionsRequest{SourceUID: 1, TargetUID: 2, Trades: []PositionMove{move[0], {InstrumentName: "BTC-PERPETUAL", Amount: -10}, move[0]}}, err: errInvalidAmount},
		{name: "move without instrument after one without a price and one with", arg: &MovePositionsRequest{SourceUID: 1, TargetUID: 2, Trades: []PositionMove{move[0], {InstrumentName: "ETH-PERPETUAL", Price: 3000, Amount: 10}, {Amount: 10}}}, err: errInstrumentNameRequired},
		{name: "move of a negative amount after one without a price and one with", arg: &MovePositionsRequest{SourceUID: 1, TargetUID: 2, Trades: []PositionMove{move[0], {InstrumentName: "ETH-PERPETUAL", Price: 3000, Amount: 10}, {InstrumentName: "BTC-PERPETUAL", Amount: -10}}}, err: errInvalidAmount},
		{name: "valid move", arg: &MovePositionsRequest{SourceUID: 1, TargetUID: 2, Trades: move}},
		{name: "move of an amount below one", arg: &MovePositionsRequest{SourceUID: 1, TargetUID: 2, Trades: []PositionMove{{InstrumentName: "BTC-25DEC26-90000-C", Amount: 0.1}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, tc.arg.validate(), tc.err, "validate should return the expected error for %s", tc.name)
		})
	}
}

func TestValidateCurrencies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		currencies []currency.Code
		err        error
	}{
		{name: "no currencies"},
		{name: "one currency", currencies: []currency.Code{currency.BTC}},
		{name: "two currencies", currencies: []currency.Code{currency.BTC, currency.ETH}},
		{name: "an empty currency alone", currencies: []currency.Code{currency.EMPTYCODE}, err: currency.ErrCurrencyCodeEmpty},
		{name: "an empty currency before another", currencies: []currency.Code{currency.EMPTYCODE, currency.BTC}, err: currency.ErrCurrencyCodeEmpty},
		{name: "an empty currency after another", currencies: []currency.Code{currency.BTC, currency.EMPTYCODE}, err: currency.ErrCurrencyCodeEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateCurrencies(tc.currencies), tc.err, "validateCurrencies should return the expected error for %s", tc.name)
		})
	}
}

func TestValidateOrderSize(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		amount, contracts float64
		err               error
	}{
		{name: "amount", amount: 10},
		{name: "contracts", contracts: 1},
		{name: "amount below one", amount: 0.1},
		{name: "contracts below one", contracts: 0.1},
		{name: "amount and contracts", amount: 10, contracts: 1},
		{name: "no size", err: errInvalidAmount},
		{name: "negative amount", amount: -10, err: errInvalidAmount},
		{name: "negative amount beside contracts", amount: -10, contracts: 1, err: errInvalidAmount},
		{name: "negative contracts beside an amount", amount: 10, contracts: -1, err: errInvalidAmount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateOrderSize(tc.amount, tc.contracts), tc.err, "validateOrderSize should return the expected error for amount %v and contracts %v", tc.amount, tc.contracts)
		})
	}
}

func TestValidateOrderType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		orderType, trigger string
		triggerPrice       float64
		err                error
	}{
		{name: "no type"},
		{name: "limit", orderType: "limit"},
		{name: "market", orderType: "market"},
		{name: "market limit", orderType: "market_limit"},
		{name: "stop limit", orderType: "stop_limit", trigger: "last_price", triggerPrice: 1},
		{name: "stop market", orderType: "stop_market", trigger: "index_price", triggerPrice: 1},
		{name: "take limit", orderType: "take_limit", trigger: "mark_price", triggerPrice: 1},
		{name: "take market with a negative trigger price", orderType: "take_market", trigger: "mark_price", triggerPrice: -1},
		{name: "stop limit with a trigger price below one", orderType: "stop_limit", trigger: "mark_price", triggerPrice: 0.0047},
		{name: "trailing stop without a trigger price", orderType: "trailing_stop", trigger: "mark_price"},
		{name: "stop limit without a trigger", orderType: "stop_limit", triggerPrice: 1, err: errOrderTriggerRequired},
		{name: "trailing stop without a trigger", orderType: "trailing_stop", err: errOrderTriggerRequired},
		{name: "take market without a trigger price", orderType: "take_market", trigger: "mark_price", err: errOrderTriggerPriceRequired},
		{name: "undocumented type", orderType: "stop", err: errInvalidOrderType},
		{name: "every order, which only selects orders", orderType: "all", err: errInvalidOrderType},
		{name: "every trigger order, which only selects orders", orderType: "trigger_all", trigger: "mark_price", triggerPrice: 1, err: errInvalidOrderType},
		{name: "capitalised type", orderType: "Limit", err: errInvalidOrderType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateOrderType(tc.orderType, tc.trigger, tc.triggerPrice), tc.err, "validateOrderType should return the expected error for type %q with trigger %q", tc.orderType, tc.trigger)
		})
	}
}

func TestValidateOrderTimeInForce(t *testing.T) {
	t.Parallel()
	for _, timeInForce := range []string{"", "good_til_cancelled", "good_til_day", "fill_or_kill", "immediate_or_cancel"} {
		t.Run(subtestName(timeInForce), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateOrderTimeInForce(timeInForce), "validateOrderTimeInForce should accept %q", timeInForce)
		})
	}
	assert.ErrorIs(t, validateOrderTimeInForce("gtc"), errInvalidOrderTimeInForce, "validateOrderTimeInForce should reject an undocumented time in force")
}

func TestValidateOrderTrigger(t *testing.T) {
	t.Parallel()
	for _, trigger := range []string{"", "index_price", "mark_price", "last_price"} {
		t.Run(subtestName(trigger), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateOrderTrigger(trigger), "validateOrderTrigger should accept %q", trigger)
		})
	}
	assert.ErrorIs(t, validateOrderTrigger("index"), errInvalidOrderTrigger, "validateOrderTrigger should reject an undocumented trigger")
}

func TestValidateAdvancedOrderType(t *testing.T) {
	t.Parallel()
	for _, advanced := range []string{"", "usd", "implv"} {
		t.Run(subtestName(advanced), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateAdvancedOrderType(advanced), "validateAdvancedOrderType should accept %q", advanced)
		})
	}
	assert.ErrorIs(t, validateAdvancedOrderType("USD"), errInvalidAdvancedOrderType, "validateAdvancedOrderType should reject an undocumented advanced order type")
}

func TestValidateTradingKind(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"", KindFuture, KindOption, KindSpot, KindFutureCombo, KindOptionCombo} {
		t.Run(subtestName(kind), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateTradingKind(kind, false), "validateTradingKind should accept %q without aggregates", kind)
			assert.NoErrorf(t, validateTradingKind(kind, true), "validateTradingKind should accept %q with aggregates", kind)
		})
	}
	for _, kind := range []string{KindCombo, KindAny} {
		t.Run(subtestName(kind), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateTradingKind(kind, false), errInvalidKind, "validateTradingKind should reject %q without aggregates", kind)
			assert.NoErrorf(t, validateTradingKind(kind, true), "validateTradingKind should accept %q with aggregates", kind)
		})
	}
	assert.ErrorIs(t, validateTradingKind("perpetual", true), errInvalidKind, "validateTradingKind should reject an undocumented kind")
}

func TestValidateCancelOrderType(t *testing.T) {
	t.Parallel()
	for _, orderType := range []string{"", "all", "limit", "trigger_all", "stop", "take", "trailing_stop"} {
		t.Run(subtestName(orderType), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateCancelOrderType(orderType), "validateCancelOrderType should accept %q", orderType)
		})
	}
	for _, orderType := range []string{
		"market", "market_limit", "stop_all", "stop_limit", "stop_market", "take_all", "take_limit", "take_market", "trailing_all",
		"one_triggers_other", "one_cancels_other", "one_triggers_one_cancels_other", "one_cancels_or_triggers_other",
	} {
		t.Run("undocumented "+orderType, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateCancelOrderType(orderType), errInvalidCancelOrderType, "validateCancelOrderType should reject %q, which Deribit does not cancel all orders by", orderType)
		})
	}
}

func TestValidateOpenOrderType(t *testing.T) {
	t.Parallel()
	for _, orderType := range append([]string{""}, openOrderTypes...) {
		t.Run(subtestName(orderType), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateOpenOrderType(orderType), "validateOpenOrderType should accept %q", orderType)
		})
	}
	for _, orderType := range []string{"stop", "take", "market", "market_limit", "oto", "one_cancels_others"} {
		t.Run("undocumented "+orderType, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateOpenOrderType(orderType), errInvalidOpenOrderType, "validateOpenOrderType should reject %q, which Deribit does not list open orders by", orderType)
		})
	}
}

func TestValidateSettlementHistoryType(t *testing.T) {
	t.Parallel()
	for _, settlementType := range []string{"", "settlement", "delivery", "bankruptcy"} {
		t.Run(subtestName(settlementType), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateSettlementHistoryType(settlementType), "validateSettlementHistoryType should accept %q", settlementType)
		})
	}
	assert.ErrorIs(t, validateSettlementHistoryType("exercise"), errInvalidSettlementHistoryType, "validateSettlementHistoryType should reject a type Deribit does not accept in requests")
}

func TestValidateUserTradesSorting(t *testing.T) {
	t.Parallel()
	for _, sorting := range []string{"", "asc", "desc", "default"} {
		t.Run(subtestName(sorting), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateUserTradesSorting(sorting), "validateUserTradesSorting should accept %q", sorting)
		})
	}
	assert.ErrorIs(t, validateUserTradesSorting("ascending"), errInvalidUserTradesSorting, "validateUserTradesSorting should reject an undocumented sorting")
}

func TestValidateTradingCount(t *testing.T) {
	t.Parallel()
	for _, count := range []uint64{0, 1, 1000} {
		t.Run(strconv.FormatUint(count, 10), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateTradingCount(count), "validateTradingCount should accept %d", count)
		})
	}
	assert.ErrorIs(t, validateTradingCount(1001), errInvalidCount, "validateTradingCount should reject a count over 1000")
}

func TestIsValidMarketMakerProtectionDuration(t *testing.T) {
	t.Parallel()
	for _, d := range []time.Duration{0, time.Second, time.Minute, time.Hour} {
		t.Run(d.String(), func(t *testing.T) {
			t.Parallel()
			assert.Truef(t, isValidMarketMakerProtectionDuration(d), "isValidMarketMakerProtectionDuration should accept %s", d)
		})
	}
	for _, d := range []time.Duration{-time.Second, time.Second + time.Nanosecond, 1500 * time.Millisecond, time.Hour + time.Second} {
		t.Run(d.String(), func(t *testing.T) {
			t.Parallel()
			assert.Falsef(t, isValidMarketMakerProtectionDuration(d), "isValidMarketMakerProtectionDuration should reject %s", d)
		})
	}
}

func TestUserTradesTimeRange(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1600000000000), time.UnixMilli(1700000000000)
	for _, tc := range []struct {
		start, end       time.Time
		expStart, expEnd uint64
		err              error
		name             string
	}{
		{name: "no range"},
		{name: "start alone", start: start, expStart: 1600000000000},
		{name: "end alone", end: end, expEnd: 1700000000000},
		{name: "range", start: start, end: end, expStart: 1600000000000, expEnd: 1700000000000},
		{name: "same start and end", start: end, end: end, expStart: 1700000000000, expEnd: 1700000000000},
		{name: "start after end", start: end, end: start, err: common.ErrStartAfterEnd},
		{name: "end before 1970", end: time.UnixMilli(-1), expEnd: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			startTimestamp, endTimestamp, err := userTradesTimeRange(tc.start, tc.end)
			require.ErrorIsf(t, err, tc.err, "userTradesTimeRange must return the expected error for %s", tc.name)
			assert.Equalf(t, tc.expStart, startTimestamp, "userTradesTimeRange should return the start in Unix milliseconds for %s", tc.name)
			assert.Equalf(t, tc.expEnd, endTimestamp, "userTradesTimeRange should return the end in Unix milliseconds for %s", tc.name)
		})
	}
}
