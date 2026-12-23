package deribit

import (
	"strconv"
	"strings"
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
	// mockCancelBlockRFQID is the Block RFQ of Deribit's documented private/cancel_block_rfq example
	mockCancelBlockRFQID = 366
	// mockCancelBlockRFQTriggerID is the Block RFQ of Deribit's documented private/cancel_block_rfq_trigger example
	mockCancelBlockRFQTriggerID = 123
	// mockBlockRFQQuoteLabel is the label of Deribit's documented Block RFQ quote examples
	mockBlockRFQQuoteLabel = "example_quote"
	// mockBlockRFQTradesContinuation selects the recorded page of BTC Block RFQ trades, which holds a hedged trade, a
	// three-leg structure without a combo, a leg ratio of 2 and negative prices
	mockBlockRFQTradesContinuation = "1792088246831:57979"
)

// mockBlockRFQHedge returns the hedge leg of Deribit's documented Block RFQ examples
func mockBlockRFQHedge() *BlockRFQHedge {
	return &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy, Price: 70000, Amount: 10}
}

// mockAcceptBlockRFQRequest returns the request of Deribit's documented private/accept_block_rfq example
func mockAcceptBlockRFQRequest() *AcceptBlockRFQRequest {
	return &AcceptBlockRFQRequest{
		BlockRFQID: 1,
		Legs: []BlockRFQLeg{
			{InstrumentName: "BTC-8NOV24-70000-C", Direction: DirectionBuy, Ratio: 1},
			{InstrumentName: "BTC-8NOV24-72000-C", Direction: DirectionSell, Ratio: 1},
		},
		Price:       0.01,
		Amount:      100,
		Direction:   DirectionBuy,
		TimeInForce: BlockRFQTimeInForceFillOrKill,
	}
}

// mockAddBlockRFQQuoteRequest returns the request of Deribit's documented private/add_block_rfq_quote example
func mockAddBlockRFQQuoteRequest() *AddBlockRFQQuoteRequest {
	return &AddBlockRFQQuoteRequest{
		BlockRFQID:           3,
		Amount:               10000,
		Direction:            DirectionBuy,
		Legs:                 []BlockRFQLeg{{InstrumentName: "BTC-15NOV24", Direction: DirectionBuy, Ratio: 1, Price: 69600}},
		Hedge:                mockBlockRFQHedge(),
		Label:                mockBlockRFQQuoteLabel,
		ExecutionInstruction: BlockRFQExecutionAnyPartOf,
		ExpiresAt:            time.UnixMilli(1745312540321),
	}
}

// mockCancelBlockRFQQuoteRequest returns the request of Deribit's documented private/cancel_block_rfq_quote example
func mockCancelBlockRFQQuoteRequest() *CancelBlockRFQQuoteRequest {
	return &CancelBlockRFQQuoteRequest{BlockRFQID: 3, Label: mockBlockRFQQuoteLabel}
}

// mockCreateBlockRFQRequest returns the request of Deribit's documented private/create_block_rfq example
func mockCreateBlockRFQRequest() *CreateBlockRFQRequest {
	return &CreateBlockRFQRequest{
		Legs:   []CreateBlockRFQLeg{{InstrumentName: "BTC-15NOV24", Amount: 20000, Direction: DirectionSell}},
		Hedge:  mockBlockRFQHedge(),
		Label:  "example",
		Makers: []string{"MAKER1"},
	}
}

// mockEditBlockRFQQuoteRequest returns the request of Deribit's documented private/edit_block_rfq_quote example,
// without the direction and execution instruction the example sends, which Deribit does not document as params
func mockEditBlockRFQQuoteRequest() *EditBlockRFQQuoteRequest {
	return &EditBlockRFQQuoteRequest{
		BlockRFQID: 3,
		Label:      mockBlockRFQQuoteLabel,
		Amount:     20000,
		Legs:       []BlockRFQLeg{{InstrumentName: "BTC-15NOV24", Direction: DirectionBuy, Ratio: 1, Price: 74600}},
		Hedge:      mockBlockRFQHedge(),
	}
}

// mockGetBlockRFQsRequest returns the request of Deribit's documented private/get_block_rfqs example, which also works
// live
func mockGetBlockRFQsRequest() *GetBlockRFQsRequest {
	return &GetBlockRFQsRequest{Count: 20, State: BlockRFQStateOpen, Role: BlockRFQRoleMaker}
}

// mockGetBlockRFQTradesRequest returns the request of the recorded page of BTC Block RFQ trades
func mockGetBlockRFQTradesRequest() *GetBlockRFQTradesRequest {
	return &GetBlockRFQTradesRequest{Currency: currency.BTC, Continuation: mockBlockRFQTradesContinuation, Count: 10}
}

// testGetBlockRFQTradesRequest returns the recorded page's request, or live, the latest page's
func testGetBlockRFQTradesRequest() *GetBlockRFQTradesRequest {
	if mockTests {
		return mockGetBlockRFQTradesRequest()
	}
	return &GetBlockRFQTradesRequest{Currency: currency.BTC, Count: 10}
}

// liveForeignAcceptBlockRFQRequest returns an acceptance, at a price no quote crosses, of the Block RFQ liveForeignID
func liveForeignAcceptBlockRFQRequest() *AcceptBlockRFQRequest {
	return &AcceptBlockRFQRequest{
		BlockRFQID:  liveForeignID,
		Legs:        []BlockRFQLeg{{InstrumentName: liveBlockTradeInstrument, Direction: DirectionBuy, Ratio: 1}},
		Price:       10,
		Amount:      liveBlockTradeAmount,
		Direction:   DirectionBuy,
		TimeInForce: BlockRFQTimeInForceFillOrKill,
	}
}

// liveForeignAddBlockRFQQuoteRequest returns a quote, far below the market, on the Block RFQ liveForeignID
func liveForeignAddBlockRFQQuoteRequest() *AddBlockRFQQuoteRequest {
	return &AddBlockRFQQuoteRequest{
		BlockRFQID: liveForeignID,
		Amount:     liveBlockTradeAmount,
		Direction:  DirectionBuy,
		Legs:       []BlockRFQLeg{{InstrumentName: liveBlockTradeInstrument, Direction: DirectionBuy, Ratio: 1, Price: 10}},
	}
}

// liveForeignEditBlockRFQQuoteRequest returns an edit, far below the market, of the Block RFQ quote liveForeignID,
// identified by its ID alone
func liveForeignEditBlockRFQQuoteRequest() *EditBlockRFQQuoteRequest {
	return &EditBlockRFQQuoteRequest{
		BlockRFQQuoteID: liveForeignID,
		Amount:          liveBlockTradeAmount,
		Legs:            []BlockRFQLeg{{InstrumentName: liveBlockTradeInstrument, Direction: DirectionBuy, Ratio: 1, Price: 10}},
	}
}

// liveCreateBlockRFQRequest returns a Block RFQ of the minimum block trade amount of a perpetual, which live tests
// create and cancel
func liveCreateBlockRFQRequest() *CreateBlockRFQRequest {
	return &CreateBlockRFQRequest{
		Legs:  []CreateBlockRFQLeg{{InstrumentName: liveBlockTradeInstrument, Amount: liveBlockTradeAmount, Direction: DirectionBuy}},
		Label: "gct-test",
	}
}

// testDocumentedAcceptedBlockRFQ returns the block trade of Deribit's documented private/accept_block_rfq example
func testDocumentedAcceptedBlockRFQ() *AcceptBlockRFQResponse {
	trade := UserTradeResponse{
		TradeID:            "771",
		TradeSequence:      113,
		InstrumentName:     "BTC-8NOV24-70000-C",
		Timestamp:          types.Time(time.UnixMilli(1730798381502)),
		OrderType:          "limit",
		OrderID:            "2899",
		Direction:          DirectionBuy,
		TickDirection:      2,
		IndexPrice:         70000,
		Price:              69696.8,
		Amount:             100,
		Contracts:          100,
		Liquidity:          "T",
		Fee:                0.00000015,
		FeeCurrency:        currency.BTC,
		State:              "filled",
		BlockTradeID:       "BLOCK-423",
		BlockTradeLegCount: 2,
		BlockRFQID:         1,
		API:                true,
		MarkPrice:          0.03,
		ComboID:            "BTC-CS-8NOV24-70000_72000",
	}
	secondLeg := trade
	secondLeg.TradeID = "772"
	secondLeg.InstrumentName = "BTC-8NOV24-72000-C"
	secondLeg.OrderID = "2900"
	secondLeg.Direction = DirectionSell
	secondLeg.Price = 69677.4
	secondLeg.MarkPrice = 0.02
	return &AcceptBlockRFQResponse{
		BlockTrades: []BlockTradeResponse{{
			ID:        "BLOCK-423",
			Timestamp: types.Time(time.UnixMilli(1730798381504)),
			Trades:    []UserTradeResponse{trade, secondLeg},
		}},
	}
}

// testDocumentedBlockRFQQuote returns the quote of Deribit's documented private/add_block_rfq_quote example
func testDocumentedBlockRFQQuote() *BlockRFQQuoteResponse {
	return &BlockRFQQuoteResponse{
		BlockRFQQuoteID:     8,
		BlockRFQID:          3,
		CreationTimestamp:   types.Time(time.UnixMilli(1731076586371)),
		LastUpdateTimestamp: types.Time(time.UnixMilli(1731076586371)),
		QuoteState:          "open",
		Price:               69600,
		Amount:              10000,
		Direction:           DirectionBuy,
		Legs:                []BlockRFQLeg{{InstrumentName: "BTC-15NOV24", Direction: DirectionBuy, Ratio: 1, Price: 69600}},
		Hedge:               mockBlockRFQHedge(),
		Label:               mockBlockRFQQuoteLabel,
	}
}

// testDocumentedCancelledBlockRFQ returns the Block RFQ of Deribit's documented private/cancel_block_rfq example
func testDocumentedCancelledBlockRFQ() *BlockRFQResponse {
	return &BlockRFQResponse{
		BlockRFQID:          mockCancelBlockRFQID,
		CreationTimestamp:   types.Time(time.UnixMilli(1729855159611)),
		ExpirationTimestamp: types.Time(time.UnixMilli(1729855459611)),
		Role:                BlockRFQRoleTaker,
		State:               BlockRFQStateCancelled,
		Makers:              []string{},
		Amount:              100000,
		Asks:                []BlockRFQPriceLevel{},
		Bids:                []BlockRFQPriceLevel{},
		Legs: []BlockRFQLeg{
			{InstrumentName: "BTC-1NOV24", Direction: DirectionSell, Ratio: 1},
			{InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy, Ratio: 1},
		},
		ComboID: "BTC-FS-1NOV24_PERP",
		Label:   "example",
	}
}

// testDocumentedCancelledBlockRFQQuote returns the quote of Deribit's documented private/cancel_block_rfq_quote example
func testDocumentedCancelledBlockRFQQuote() *BlockRFQQuoteResponse {
	return &BlockRFQQuoteResponse{
		BlockRFQQuoteID:     8,
		BlockRFQID:          3,
		CreationTimestamp:   types.Time(time.UnixMilli(1731076586371)),
		LastUpdateTimestamp: types.Time(time.UnixMilli(1731076655746)),
		QuoteState:          "cancelled",
		Price:               74600,
		Amount:              20000,
		Direction:           DirectionBuy,
		Legs:                []BlockRFQLeg{{InstrumentName: "BTC-15NOV24", Direction: DirectionBuy, Ratio: 1, Price: 74600}},
		Hedge:               mockBlockRFQHedge(),
		Label:               mockBlockRFQQuoteLabel,
	}
}

// testDocumentedBlockRFQWithCancelledTrigger returns the Block RFQ of Deribit's documented
// private/cancel_block_rfq_trigger example
func testDocumentedBlockRFQWithCancelledTrigger() *BlockRFQResponse {
	return &BlockRFQResponse{
		BlockRFQID:          mockCancelBlockRFQTriggerID,
		CreationTimestamp:   types.Time(time.UnixMilli(1730798381504)),
		ExpirationTimestamp: types.Time(time.UnixMilli(1730798481504)),
		Role:                BlockRFQRoleTaker,
		State:               BlockRFQStateOpen,
		TakerRating:         "1-2",
		Makers:              []string{"maker1", "maker2"},
		Amount:              100,
		MinTradeAmount:      10,
		Legs: []BlockRFQLeg{
			{InstrumentName: "BTC-8NOV24-70000-C", Ratio: 1},
			{InstrumentName: "BTC-8NOV24-72000-C", Ratio: 1},
		},
		ComboID:      "BTC-CS-8NOV24-70000_72000",
		Label:        "My Block RFQ",
		AppName:      "Example Application",
		MarkPrice:    0.025,
		TradeTrigger: &BlockRFQTradeTrigger{State: "cancelled", Price: 0.01, Direction: DirectionBuy, CancelReason: "User cancelled"},
	}
}

// testDocumentedCreatedBlockRFQ returns the Block RFQ of Deribit's documented private/create_block_rfq example
func testDocumentedCreatedBlockRFQ() *BlockRFQResponse {
	return &BlockRFQResponse{
		BlockRFQID:          507,
		CreationTimestamp:   types.Time(time.UnixMilli(1731062187555)),
		ExpirationTimestamp: types.Time(time.UnixMilli(1731062487555)),
		Role:                BlockRFQRoleTaker,
		State:               "created",
		Makers:              []string{"MAKER1"},
		Amount:              20000,
		Asks:                []BlockRFQPriceLevel{},
		Bids:                []BlockRFQPriceLevel{},
		Legs:                []BlockRFQLeg{{InstrumentName: "BTC-15NOV24", Direction: DirectionSell, Ratio: 1}},
		Hedge:               mockBlockRFQHedge(),
		ComboID:             "BTC-15NOV24",
		Label:               "example",
	}
}

// testDocumentedEditedBlockRFQQuote returns the quote of Deribit's documented private/edit_block_rfq_quote example
func testDocumentedEditedBlockRFQQuote() *BlockRFQQuoteResponse {
	return &BlockRFQQuoteResponse{
		BlockRFQQuoteID:     8,
		BlockRFQID:          3,
		CreationTimestamp:   types.Time(time.UnixMilli(1731076586371)),
		LastUpdateTimestamp: types.Time(time.UnixMilli(1731076638591)),
		QuoteState:          "open",
		Price:               74600,
		Amount:              20000,
		Direction:           DirectionBuy,
		Legs:                []BlockRFQLeg{{InstrumentName: "BTC-15NOV24", Direction: DirectionBuy, Ratio: 1, Price: 74600}},
		Hedge:               mockBlockRFQHedge(),
		Replaced:            true,
		Label:               mockBlockRFQQuoteLabel,
	}
}

// testDocumentedBlockRFQQuotes returns the quotes of Deribit's documented private/get_block_rfq_quotes example
func testDocumentedBlockRFQQuotes() []BlockRFQQuoteResponse {
	return []BlockRFQQuoteResponse{{
		BlockRFQQuoteID:      8,
		BlockRFQID:           1,
		CreationTimestamp:    types.Time(time.UnixMilli(1731076586371)),
		LastUpdateTimestamp:  types.Time(time.UnixMilli(1731076638591)),
		QuoteState:           "open",
		ExecutionInstruction: BlockRFQExecutionAllOrNone,
		Price:                74600,
		Amount:               20000,
		Direction:            DirectionBuy,
		Legs:                 []BlockRFQLeg{{InstrumentName: "BTC-15NOV24", Direction: DirectionBuy, Ratio: 1, Price: 74600}},
		Hedge:                mockBlockRFQHedge(),
		Label:                mockBlockRFQQuoteLabel,
	}}
}

// testDocumentedBlockRFQUserInfo returns the identities of Deribit's documented private/get_block_rfq_user_info example
func testDocumentedBlockRFQUserInfo() *BlockRFQUserInfoResponse {
	return &BlockRFQUserInfoResponse{
		Parent: BlockRFQParentIdentity{Identity: "MAKER1", IsMaker: true},
		Users: []BlockRFQUserIdentity{
			{UserID: 1, TakerRating: 98.5, Identity: "TAKER1"},
			{UserID: 2, TakerRating: 97},
		},
	}
}

// testDocumentedBlockRFQs returns the Block RFQs of Deribit's documented private/get_block_rfqs example
func testDocumentedBlockRFQs() *BlockRFQsResponse {
	return &BlockRFQsResponse{
		BlockRFQs: []BlockRFQResponse{{
			BlockRFQID:          508,
			CreationTimestamp:   types.Time(time.UnixMilli(1731062457741)),
			ExpirationTimestamp: types.Time(time.UnixMilli(1731062757741)),
			Role:                BlockRFQRoleMaker,
			State:               BlockRFQStateOpen,
			TakerRating:         "1-2",
			Amount:              40000,
			Legs:                []BlockRFQLeg{{InstrumentName: "BTC-15NOV24", Direction: DirectionSell, Ratio: 1}},
			Hedge:               mockBlockRFQHedge(),
			ComboID:             "BTC-15NOV24",
		}},
	}
}

// testRecordedBlockRFQTrades returns the recorded page of BTC Block RFQ trades, trimmed to five
func testRecordedBlockRFQTrades() *BlockRFQTradesResponse {
	return &BlockRFQTradesResponse{
		BlockRFQs: []BlockRFQTrade{
			{
				ID:        57976,
				Timestamp: types.Time(time.UnixMilli(1792082270445)),
				Direction: DirectionBuy,
				Amount:    50,
				MarkPrice: 0.007482373,
				Legs: []BlockRFQLeg{
					{InstrumentName: "BTC-27NOV26-82000-C", Direction: DirectionBuy, Ratio: 1, Price: 0.054},
					{InstrumentName: "BTC-27NOV26-82000-P", Direction: DirectionSell, Ratio: 1, Price: 0.0472},
				},
				ComboID:     "BTC-REV-27NOV26-82000",
				Hedge:       &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: DirectionSell, Price: 82000, Amount: 4100000},
				IndexPrices: map[string]float64{"btc_usd": 82060.01},
				Trades:      []BlockRFQFill{{Direction: DirectionBuy, Price: 0.0068, Amount: 50, HedgeAmount: 4100000}},
			},
			{
				ID:        57975,
				Timestamp: types.Time(time.UnixMilli(1792082170454)),
				Direction: DirectionSell,
				Amount:    25,
				MarkPrice: 0.006155162,
				Legs: []BlockRFQLeg{
					{InstrumentName: "BTC-23OCT26-76000-P", Direction: DirectionBuy, Ratio: 1, Price: 0.003},
					{InstrumentName: "BTC-23OCT26-87000-C", Direction: DirectionBuy, Ratio: 1, Price: 0.0028},
				},
				ComboID:     "BTC-STRG-23OCT26-76000_87000",
				IndexPrices: map[string]float64{"btc_usd": 82007.4},
				Trades:      []BlockRFQFill{{Direction: DirectionSell, Price: 0.0058, Amount: 25}},
			},
			{
				ID:        57973,
				Timestamp: types.Time(time.UnixMilli(1792081973852)),
				Direction: DirectionSell,
				Amount:    25,
				MarkPrice: 0.00698348,
				Legs: []BlockRFQLeg{
					{InstrumentName: "BTC-30OCT26-72000-P", Direction: DirectionBuy, Ratio: 1, Price: 0.0035},
					{InstrumentName: "BTC-30OCT26-90000-C", Direction: DirectionBuy, Ratio: 1, Price: 0.0032},
				},
				ComboID:     "BTC-STRG-30OCT26-72000_90000",
				IndexPrices: map[string]float64{"btc_usd": 81911.48},
				Trades:      []BlockRFQFill{{Direction: DirectionSell, Price: 0.0067, Amount: 25}},
			},
			{
				ID:        57968,
				Timestamp: types.Time(time.UnixMilli(1792078157717)),
				Direction: DirectionBuy,
				Amount:    18,
				MarkPrice: -0.005392112,
				Legs: []BlockRFQLeg{
					{InstrumentName: "BTC-23OCT26-83000-C", Direction: DirectionBuy, Ratio: 1, Price: 0.0161},
					{InstrumentName: "BTC-6NOV26-88000-C", Direction: DirectionSell, Ratio: 1, Price: 0.0128},
					{InstrumentName: "BTC-6NOV26-90000-C", Direction: DirectionSell, Ratio: 1, Price: 0.0085},
				},
				IndexPrices: map[string]float64{"btc_usd": 82258.65},
				Trades:      []BlockRFQFill{{Direction: DirectionBuy, Price: -0.0052, Amount: 18}},
			},
			{
				ID:        57967,
				Timestamp: types.Time(time.UnixMilli(1792078021311)),
				Direction: DirectionBuy,
				Amount:    100,
				MarkPrice: -0.001621056,
				Legs: []BlockRFQLeg{
					{InstrumentName: "BTC-27NOV26-85000-C", Direction: DirectionBuy, Ratio: 1, Price: 0.0395},
					{InstrumentName: "BTC-27NOV26-90000-C", Direction: DirectionSell, Ratio: 2, Price: 0.0203},
				},
				ComboID:     "BTC-CSR12-27NOV26-85000_90000",
				IndexPrices: map[string]float64{"btc_usd": 82113.61},
				Trades:      []BlockRFQFill{{Direction: DirectionBuy, Price: -0.0011, Amount: 100}},
			},
		},
		Continuation: "1792076898602:57958",
	}
}

func TestAcceptBlockRFQ(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]AcceptBlockRFQResponse{
		`"trade_trigger":{"state":"untriggered","price":30000,"direction":"buy"}`: {TradeTrigger: &BlockRFQTradeTrigger{State: "untriggered", Price: 30000, Direction: "buy"}},
	})
	_, err := e.AcceptBlockRFQ(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "AcceptBlockRFQ must reject a nil request")
	arg := mockAcceptBlockRFQRequest()
	arg.BlockRFQID = 0
	_, err = e.AcceptBlockRFQ(t.Context(), arg)
	require.ErrorIs(t, err, errBlockRFQIDRequired, "AcceptBlockRFQ must reject an empty Block RFQ ID")
	for i := range mockAcceptBlockRFQRequest().Legs {
		t.Run("leg "+strconv.Itoa(i)+" without a ratio", func(t *testing.T) {
			t.Parallel()
			noRatio := mockAcceptBlockRFQRequest()
			noRatio.Legs[i].Ratio = 0
			_, err := e.AcceptBlockRFQ(t.Context(), noRatio)
			assert.ErrorIsf(t, err, errInvalidBlockRFQLegRatio, "AcceptBlockRFQ should reject leg %d without a ratio", i)
		})
	}
	arg = mockAcceptBlockRFQRequest()
	arg.Amount = 0
	_, err = e.AcceptBlockRFQ(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidAmount, "AcceptBlockRFQ must reject an empty amount")
	t.Run("a negative amount", func(t *testing.T) {
		t.Parallel()
		negative := mockAcceptBlockRFQRequest()
		negative.Amount = -25
		_, err := e.AcceptBlockRFQ(t.Context(), negative)
		assert.ErrorIs(t, err, errInvalidAmount, "AcceptBlockRFQ should reject a negative amount")
	})
	for _, direction := range []string{"", "long", "Buy"} {
		t.Run("direction "+subtestName(direction), func(t *testing.T) {
			t.Parallel()
			refused := mockAcceptBlockRFQRequest()
			refused.Direction = direction
			_, err := e.AcceptBlockRFQ(t.Context(), refused)
			assert.ErrorIsf(t, err, errInvalidDirection, "AcceptBlockRFQ should reject the undocumented direction %q", direction)
		})
	}
	for _, timeInForce := range []string{"", "immediate_or_cancel", "Fill_or_kill"} {
		t.Run("time in force "+subtestName(timeInForce), func(t *testing.T) {
			t.Parallel()
			refused := mockAcceptBlockRFQRequest()
			refused.TimeInForce = timeInForce
			_, err := e.AcceptBlockRFQ(t.Context(), refused)
			assert.ErrorIsf(t, err, errInvalidBlockRFQTimeInForce, "AcceptBlockRFQ should reject the time in force %q, which Deribit does not accept for a Block RFQ", timeInForce)
		})
	}
	arg = mockAcceptBlockRFQRequest()
	arg.Hedge = &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy, Price: 70000}
	_, err = e.AcceptBlockRFQ(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidAmount, "AcceptBlockRFQ must reject a hedge without an amount")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.AcceptBlockRFQ(t.Context(), liveForeignAcceptBlockRFQRequest())
		requireRefusedOnMerits(t, err, "AcceptBlockRFQ")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.AcceptBlockRFQ(t.Context(), mockAcceptBlockRFQRequest())
		require.NoError(t, err, "AcceptBlockRFQ must not error")
		assert.Equal(t, testDocumentedAcceptedBlockRFQ(), result, "AcceptBlockRFQ should decode every field")
	})

	testSentRequests(t, (*Exchange).AcceptBlockRFQ, WebsocketAPI.AcceptBlockRFQ, "{}", []sentRequest[AcceptBlockRFQRequest]{
		{
			"every parameter",
			&AcceptBlockRFQRequest{
				BlockRFQID: 7, Legs: []BlockRFQLeg{{InstrumentName: "BTC-27NOV26-90000-C", Direction: DirectionBuy, Ratio: 1}, {InstrumentName: "BTC-27NOV26-90000-P", Direction: DirectionSell, Ratio: 2}},
				Price: -0.03, Amount: 25, Direction: DirectionBuy, TimeInForce: BlockRFQTimeInForceGoodTilCancelled, Hedge: &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: DirectionSell, Price: 50000, Amount: 10},
			},
			`private/accept_block_rfq {"block_rfq_id":7,"legs":[{"instrument_name":"BTC-27NOV26-90000-C","direction":"buy","ratio":1},{"instrument_name":"BTC-27NOV26-90000-P","direction":"sell","ratio":2}],"price":-0.03,"amount":25,"direction":"buy","time_in_force":"good_til_cancelled","hedge":{"instrument_name":"BTC-PERPETUAL","direction":"sell","price":50000,"amount":10}}`,
		},
		{
			"a sell filled whole or not at all",
			&AcceptBlockRFQRequest{BlockRFQID: 7, Legs: []BlockRFQLeg{{InstrumentName: "BTC-27NOV26-90000-C", Direction: "buy", Ratio: 1}}, Price: 0.03, Amount: 25, Direction: "sell", TimeInForce: "fill_or_kill"},
			`private/accept_block_rfq {"block_rfq_id":7,"legs":[{"instrument_name":"BTC-27NOV26-90000-C","direction":"buy","ratio":1}],"price":0.03,"amount":25,"direction":"sell","time_in_force":"fill_or_kill"}`,
		},
		{
			"an amount below one",
			&AcceptBlockRFQRequest{BlockRFQID: 7, Legs: []BlockRFQLeg{{InstrumentName: "BTC-27NOV26-90000-C", Direction: "buy", Ratio: 1}}, Price: 0.03, Amount: 0.1, Direction: "sell", TimeInForce: "fill_or_kill"},
			`private/accept_block_rfq {"block_rfq_id":7,"legs":[{"instrument_name":"BTC-27NOV26-90000-C","direction":"buy","ratio":1}],"price":0.03,"amount":0.1,"direction":"sell","time_in_force":"fill_or_kill"}`,
		},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).AcceptBlockRFQ(t.Context(), mockAcceptBlockRFQRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "AcceptBlockRFQ should reject a null result")
	_, err = newUnavailableServerExchange(t).AcceptBlockRFQ(t.Context(), mockAcceptBlockRFQRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "AcceptBlockRFQ should return the request failure")
}

func TestAddBlockRFQQuote(t *testing.T) {
	t.Parallel()
	_, err := e.AddBlockRFQQuote(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "AddBlockRFQQuote must reject a nil request")
	arg := mockAddBlockRFQQuoteRequest()
	arg.BlockRFQID = 0
	_, err = e.AddBlockRFQQuote(t.Context(), arg)
	require.ErrorIs(t, err, errBlockRFQIDRequired, "AddBlockRFQQuote must reject an empty Block RFQ ID")
	arg = mockAddBlockRFQQuoteRequest()
	arg.Amount = -1
	_, err = e.AddBlockRFQQuote(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidAmount, "AddBlockRFQQuote must reject a negative amount")
	t.Run("zero amount", func(t *testing.T) {
		t.Parallel()
		quote := mockAddBlockRFQQuoteRequest()
		quote.Amount, quote.Price = 0, 12.5
		_, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{}}`).AddBlockRFQQuote(t.Context(), quote)
		assert.ErrorIs(t, err, errInvalidAmount, "AddBlockRFQQuote should reject a zero amount")
	})
	t.Run("amount below one", func(t *testing.T) {
		t.Parallel()
		ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{}}`)
		quote := mockAddBlockRFQQuoteRequest()
		quote.Amount = 0.5
		_, err := ex.AddBlockRFQQuote(t.Context(), quote)
		require.NoError(t, err, "AddBlockRFQQuote must not error for an amount below one")
		var sent AddBlockRFQQuoteRequest
		require.NoError(t, json.Unmarshal([]byte(lastParams()), &sent), "Unmarshal must not error for the params sent")
		assert.Equal(t, 0.5, sent.Amount, "AddBlockRFQQuote should send an amount below one")
	})
	for name, direction := range map[string]string{"an empty": "", "an undocumented": "long", "a capitalised": "Sell"} {
		t.Run(name+" direction", func(t *testing.T) {
			t.Parallel()
			quote := mockAddBlockRFQQuoteRequest()
			quote.Direction = direction
			_, err := e.AddBlockRFQQuote(t.Context(), quote)
			assert.ErrorIsf(t, err, errInvalidDirection, "AddBlockRFQQuote should reject %s direction", name)
		})
	}
	arg = mockAddBlockRFQQuoteRequest()
	arg.Legs = nil
	_, err = e.AddBlockRFQQuote(t.Context(), arg)
	require.ErrorIs(t, err, errBlockRFQLegsRequired, "AddBlockRFQQuote must reject a quote without legs")
	arg = mockAddBlockRFQQuoteRequest()
	arg.Hedge.InstrumentName = ""
	_, err = e.AddBlockRFQQuote(t.Context(), arg)
	require.ErrorIs(t, err, errInstrumentNameRequired, "AddBlockRFQQuote must reject a hedge without an instrument")
	arg = mockAddBlockRFQQuoteRequest()
	arg.Label = strings.Repeat("a", maximumBlockRFQLabelLength+1)
	_, err = e.AddBlockRFQQuote(t.Context(), arg)
	require.ErrorIs(t, err, errBlockRFQLabelTooLong, "AddBlockRFQQuote must reject a label over 64 characters")
	for _, instruction := range []string{"fill_or_kill", "All_or_none"} {
		t.Run("execution instruction "+instruction, func(t *testing.T) {
			t.Parallel()
			quote := mockAddBlockRFQQuoteRequest()
			quote.ExecutionInstruction = instruction
			_, err := e.AddBlockRFQQuote(t.Context(), quote)
			assert.ErrorIsf(t, err, errInvalidBlockRFQExecutionInstruction, "AddBlockRFQQuote should reject the undocumented execution instruction %q", instruction)
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.AddBlockRFQQuote(t.Context(), liveForeignAddBlockRFQQuoteRequest())
		requireRefusedOnMerits(t, err, "AddBlockRFQQuote")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.AddBlockRFQQuote(t.Context(), mockAddBlockRFQQuoteRequest())
		require.NoError(t, err, "AddBlockRFQQuote must not error")
		assert.Equal(t, testDocumentedBlockRFQQuote(), result, "AddBlockRFQQuote should decode every field")
	})

	testSentRequests(t, (*Exchange).AddBlockRFQQuote, WebsocketAPI.AddBlockRFQQuote, "{}", []sentRequest[AddBlockRFQQuoteRequest]{
		{
			"every parameter of a quote priced by its legs",
			&AddBlockRFQQuoteRequest{
				BlockRFQID: 7, Amount: 25, Direction: DirectionSell, Legs: []BlockRFQLeg{{InstrumentName: "BTC-27NOV26-90000-C", Direction: DirectionBuy, Ratio: 1, Price: 0.05}, {InstrumentName: "BTC-27NOV26-90000-P", Direction: DirectionSell, Ratio: 2, Price: 0.04}},
				Hedge: &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: DirectionSell, Price: 50000, Amount: 10}, Label: "label", ExecutionInstruction: BlockRFQExecutionAllOrNone, ExpiresAt: time.UnixMilli(1700000000123),
			},
			`private/add_block_rfq_quote {"block_rfq_id":7,"amount":25,"direction":"sell","legs":[{"instrument_name":"BTC-27NOV26-90000-C","direction":"buy","ratio":1,"price":0.05},{"instrument_name":"BTC-27NOV26-90000-P","direction":"sell","ratio":2,"price":0.04}],"hedge":{"instrument_name":"BTC-PERPETUAL","direction":"sell","price":50000,"amount":10},"label":"label","execution_instruction":"all_or_none","expires_at":1700000000123}`,
		},
		{
			"a future spread priced whole",
			&AddBlockRFQQuoteRequest{BlockRFQID: 7, Amount: 100, Direction: DirectionBuy, Legs: []BlockRFQLeg{{InstrumentName: "BTC-FS-27NOV26_PERP", Direction: DirectionBuy, Ratio: 1}}, Price: 12.5},
			`private/add_block_rfq_quote {"block_rfq_id":7,"amount":100,"direction":"buy","legs":[{"instrument_name":"BTC-FS-27NOV26_PERP","direction":"buy","ratio":1}],"price":12.5}`,
		},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).AddBlockRFQQuote(t.Context(), mockAddBlockRFQQuoteRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "AddBlockRFQQuote should reject a null result")
	_, err = newUnavailableServerExchange(t).AddBlockRFQQuote(t.Context(), mockAddBlockRFQQuoteRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "AddBlockRFQQuote should return the request failure")
}

func TestCancelAllBlockRFQQuotes(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllBlockRFQQuotes(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelAllBlockRFQQuotes must reject a nil request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		// The account's open Block RFQ quotes, if any, are cancelled
		result, err := e.CancelAllBlockRFQQuotes(t.Context(), &CancelAllBlockRFQQuotesRequest{})
		require.NoError(t, err, "CancelAllBlockRFQQuotes must not error")
		assert.Empty(t, result.DetailedReports, "CancelAllBlockRFQQuotes should return a count without a detailed request")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CancelAllBlockRFQQuotes(t.Context(), &CancelAllBlockRFQQuotesRequest{BlockRFQID: 154})
		require.NoError(t, err, "CancelAllBlockRFQQuotes must not error")
		assert.Equal(t, &CancelAllBlockRFQQuotesResponse{CancelledCount: 1}, result, "CancelAllBlockRFQQuotes should decode the count of quotes cancelled")
	})

	arg := &CancelAllBlockRFQQuotesRequest{BlockRFQID: 154}
	testSentRequests(t, (*Exchange).CancelAllBlockRFQQuotes, WebsocketAPI.CancelAllBlockRFQQuotes, "0", []sentRequest[CancelAllBlockRFQQuotesRequest]{
		{"a Block RFQ alone", &CancelAllBlockRFQQuotesRequest{BlockRFQID: 7}, `private/cancel_all_block_rfq_quotes {"block_rfq_id":7}`},
	})
	testSentRequests(t, (*Exchange).CancelAllBlockRFQQuotes, WebsocketAPI.CancelAllBlockRFQQuotes, "[]", []sentRequest[CancelAllBlockRFQQuotesRequest]{
		{"every parameter", &CancelAllBlockRFQQuotesRequest{BlockRFQID: 7, Detailed: true}, `private/cancel_all_block_rfq_quotes {"block_rfq_id":7,"detailed":true}`},
		{"a detailed reply alone", &CancelAllBlockRFQQuotesRequest{Detailed: true}, `private/cancel_all_block_rfq_quotes {"detailed":true}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelAllBlockRFQQuotes(t.Context(), arg)
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelAllBlockRFQQuotes should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelAllBlockRFQQuotes(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelAllBlockRFQQuotes should return the request failure")
}

func TestCancelBlockRFQ(t *testing.T) {
	t.Parallel()
	_, err := e.CancelBlockRFQ(t.Context(), 0)
	require.ErrorIs(t, err, errBlockRFQIDRequired, "CancelBlockRFQ must reject an empty Block RFQ ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.CancelBlockRFQ(t.Context(), liveForeignID)
		requireRefusedOnMerits(t, err, "CancelBlockRFQ")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CancelBlockRFQ(t.Context(), mockCancelBlockRFQID)
		require.NoError(t, err, "CancelBlockRFQ must not error")
		assert.Equal(t, testDocumentedCancelledBlockRFQ(), result, "CancelBlockRFQ should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelBlockRFQ(t.Context(), mockCancelBlockRFQID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelBlockRFQ should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelBlockRFQ(t.Context(), mockCancelBlockRFQID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelBlockRFQ should return the request failure")
}

func TestCancelBlockRFQQuote(t *testing.T) {
	t.Parallel()
	_, err := e.CancelBlockRFQQuote(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelBlockRFQQuote must reject a nil request")
	_, err = e.CancelBlockRFQQuote(t.Context(), &CancelBlockRFQQuoteRequest{Label: mockBlockRFQQuoteLabel})
	require.ErrorIs(t, err, errBlockRFQQuoteIdentifierRequired, "CancelBlockRFQQuote must reject a label without its Block RFQ")
	t.Run("a Block RFQ without the quote's label", func(t *testing.T) {
		t.Parallel()
		_, err := e.CancelBlockRFQQuote(t.Context(), &CancelBlockRFQQuoteRequest{BlockRFQID: 7})
		assert.ErrorIs(t, err, errBlockRFQQuoteIdentifierRequired, "CancelBlockRFQQuote should reject a Block RFQ without the quote's label")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.CancelBlockRFQQuote(t.Context(), &CancelBlockRFQQuoteRequest{BlockRFQQuoteID: liveForeignID})
		requireRefusedOnMerits(t, err, "CancelBlockRFQQuote")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CancelBlockRFQQuote(t.Context(), mockCancelBlockRFQQuoteRequest())
		require.NoError(t, err, "CancelBlockRFQQuote must not error")
		assert.Equal(t, testDocumentedCancelledBlockRFQQuote(), result, "CancelBlockRFQQuote should decode every field")
	})

	testSentRequests(t, (*Exchange).CancelBlockRFQQuote, WebsocketAPI.CancelBlockRFQQuote, "{}", []sentRequest[CancelBlockRFQQuoteRequest]{
		{"a quote named by its ID", &CancelBlockRFQQuoteRequest{BlockRFQQuoteID: 8}, `private/cancel_block_rfq_quote {"block_rfq_quote_id":8}`},
		{"a quote named by its Block RFQ and label", &CancelBlockRFQQuoteRequest{BlockRFQID: 7, Label: "label"}, `private/cancel_block_rfq_quote {"block_rfq_id":7,"label":"label"}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelBlockRFQQuote(t.Context(), mockCancelBlockRFQQuoteRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelBlockRFQQuote should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelBlockRFQQuote(t.Context(), mockCancelBlockRFQQuoteRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelBlockRFQQuote should return the request failure")
}

func TestCancelBlockRFQTrigger(t *testing.T) {
	t.Parallel()
	_, err := e.CancelBlockRFQTrigger(t.Context(), 0)
	require.ErrorIs(t, err, errBlockRFQIDRequired, "CancelBlockRFQTrigger must reject an empty Block RFQ ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.CancelBlockRFQTrigger(t.Context(), liveForeignID)
		requireRefusedOnMerits(t, err, "CancelBlockRFQTrigger")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CancelBlockRFQTrigger(t.Context(), mockCancelBlockRFQTriggerID)
		require.NoError(t, err, "CancelBlockRFQTrigger must not error")
		assert.Equal(t, testDocumentedBlockRFQWithCancelledTrigger(), result, "CancelBlockRFQTrigger should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CancelBlockRFQTrigger(t.Context(), mockCancelBlockRFQTriggerID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelBlockRFQTrigger should reject a null result")
	_, err = newUnavailableServerExchange(t).CancelBlockRFQTrigger(t.Context(), mockCancelBlockRFQTriggerID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelBlockRFQTrigger should return the request failure")
}

func TestCreateBlockRFQ(t *testing.T) {
	t.Parallel()
	_, err := e.CreateBlockRFQ(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CreateBlockRFQ must reject a nil request")
	_, err = e.CreateBlockRFQ(t.Context(), &CreateBlockRFQRequest{})
	require.ErrorIs(t, err, errBlockRFQLegsRequired, "CreateBlockRFQ must reject a Block RFQ without legs")
	arg := mockCreateBlockRFQRequest()
	arg.TradeAllocations = []BlockRFQTradeAllocation{{Amount: 10000}}
	_, err = e.CreateBlockRFQ(t.Context(), arg)
	require.ErrorIs(t, err, errBlockRFQAllocationTargetRequired, "CreateBlockRFQ must reject an allocation without a user or client")
	arg = mockCreateBlockRFQRequest()
	arg.Hedge.Direction = "short"
	_, err = e.CreateBlockRFQ(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidDirection, "CreateBlockRFQ must reject a hedge with an undocumented direction")
	arg = mockCreateBlockRFQRequest()
	arg.Label = strings.Repeat("a", maximumBlockRFQLabelLength+1)
	_, err = e.CreateBlockRFQ(t.Context(), arg)
	require.ErrorIs(t, err, errBlockRFQLabelTooLong, "CreateBlockRFQ must reject a label over 64 characters")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		result, err := e.CreateBlockRFQ(t.Context(), liveCreateBlockRFQRequest())
		require.NoError(t, err, "CreateBlockRFQ must not error")
		_, err = e.CancelBlockRFQ(t.Context(), result.BlockRFQID)
		require.NoError(t, err, "CancelBlockRFQ must cancel the Block RFQ created")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.CreateBlockRFQ(t.Context(), mockCreateBlockRFQRequest())
		require.NoError(t, err, "CreateBlockRFQ must not error")
		assert.Equal(t, testDocumentedCreatedBlockRFQ(), result, "CreateBlockRFQ should decode every field")
	})

	testSentRequests(t, (*Exchange).CreateBlockRFQ, WebsocketAPI.CreateBlockRFQ, "{}", []sentRequest[CreateBlockRFQRequest]{
		{
			"every parameter",
			&CreateBlockRFQRequest{
				Legs:             []CreateBlockRFQLeg{{InstrumentName: "BTC-27NOV26-90000-C", Amount: 25, Direction: DirectionBuy}, {InstrumentName: "BTC-27NOV26-90000-P", Amount: 50, Direction: DirectionSell}},
				TradeAllocations: []BlockRFQTradeAllocation{{UserID: 23, Amount: 15}, {ClientInfo: &BlockRFQAllocationClient{ClientID: 24, ClientLinkID: 25}, Amount: 10}},
				Hedge:            &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: DirectionSell, Price: 50000, Amount: 10},
				Label:            "label", Makers: []string{"MAKER1", "MAKER2", "MAKER3", "MAKER4", "MAKER5"}, Disclosed: new(false),
			},
			`private/create_block_rfq {"legs":[{"instrument_name":"BTC-27NOV26-90000-C","amount":25,"direction":"buy"},{"instrument_name":"BTC-27NOV26-90000-P","amount":50,"direction":"sell"}],"trade_allocations":[{"user_id":23,"amount":15},{"client_info":{"client_id":24,"client_link_id":25},"amount":10}],"hedge":{"instrument_name":"BTC-PERPETUAL","direction":"sell","price":50000,"amount":10},"label":"label","makers":["MAKER1","MAKER2","MAKER3","MAKER4","MAKER5"],"disclosed":false}`,
		},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).CreateBlockRFQ(t.Context(), mockCreateBlockRFQRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "CreateBlockRFQ should reject a null result")
	_, err = newUnavailableServerExchange(t).CreateBlockRFQ(t.Context(), mockCreateBlockRFQRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "CreateBlockRFQ should return the request failure")
}

func TestEditBlockRFQQuote(t *testing.T) {
	t.Parallel()
	_, err := e.EditBlockRFQQuote(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "EditBlockRFQQuote must reject a nil request")
	arg := mockEditBlockRFQQuoteRequest()
	arg.Label = ""
	_, err = e.EditBlockRFQQuote(t.Context(), arg)
	require.ErrorIs(t, err, errBlockRFQQuoteIdentifierRequired, "EditBlockRFQQuote must reject a Block RFQ without the quote's label")
	arg = mockEditBlockRFQQuoteRequest()
	arg.Amount, arg.Price = 0, 12.5
	_, err = e.EditBlockRFQQuote(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidAmount, "EditBlockRFQQuote must reject an empty amount")
	t.Run("a negative amount", func(t *testing.T) {
		t.Parallel()
		negative := mockEditBlockRFQQuoteRequest()
		negative.Amount = -25
		_, err := e.EditBlockRFQQuote(t.Context(), negative)
		assert.ErrorIs(t, err, errInvalidAmount, "EditBlockRFQQuote should reject a negative amount")
	})
	arg = mockEditBlockRFQQuoteRequest()
	arg.Legs[0].InstrumentName = ""
	_, err = e.EditBlockRFQQuote(t.Context(), arg)
	require.ErrorIs(t, err, errInstrumentNameRequired, "EditBlockRFQQuote must reject a leg without an instrument")
	arg = mockEditBlockRFQQuoteRequest()
	arg.Hedge.Amount = -10
	_, err = e.EditBlockRFQQuote(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidAmount, "EditBlockRFQQuote must reject a hedge with a negative amount")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.EditBlockRFQQuote(t.Context(), liveForeignEditBlockRFQQuoteRequest())
		requireRefusedOnMerits(t, err, "EditBlockRFQQuote")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.EditBlockRFQQuote(t.Context(), mockEditBlockRFQQuoteRequest())
		require.NoError(t, err, "EditBlockRFQQuote must not error")
		assert.Equal(t, testDocumentedEditedBlockRFQQuote(), result, "EditBlockRFQQuote should decode every field")
	})

	testSentRequests(t, (*Exchange).EditBlockRFQQuote, WebsocketAPI.EditBlockRFQQuote, "{}", []sentRequest[EditBlockRFQQuoteRequest]{
		{
			"a quote named by its ID",
			&EditBlockRFQQuoteRequest{BlockRFQQuoteID: 8, Amount: 100, Legs: []BlockRFQLeg{{InstrumentName: "BTC-FS-27NOV26_PERP", Direction: DirectionBuy, Ratio: 1}}, Price: 12.5},
			`private/edit_block_rfq_quote {"block_rfq_quote_id":8,"amount":100,"legs":[{"instrument_name":"BTC-FS-27NOV26_PERP","direction":"buy","ratio":1}],"price":12.5}`,
		},
		{
			"an amount below one",
			&EditBlockRFQQuoteRequest{BlockRFQQuoteID: 8, Amount: 0.1, Legs: []BlockRFQLeg{{InstrumentName: "BTC-27NOV26-90000-C", Direction: DirectionBuy, Ratio: 1, Price: 0.05}}},
			`private/edit_block_rfq_quote {"block_rfq_quote_id":8,"amount":0.1,"legs":[{"instrument_name":"BTC-27NOV26-90000-C","direction":"buy","ratio":1,"price":0.05}]}`,
		},
		{
			"a quote named by its Block RFQ and label",
			&EditBlockRFQQuoteRequest{
				BlockRFQID: 7, Label: "label", Amount: 25, Legs: []BlockRFQLeg{{InstrumentName: "BTC-27NOV26-90000-C", Direction: DirectionBuy, Ratio: 1, Price: 0.05}, {InstrumentName: "BTC-27NOV26-90000-P", Direction: DirectionSell, Ratio: 2, Price: 0.04}},
				Hedge: &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: DirectionSell, Price: 50000, Amount: 10},
			},
			`private/edit_block_rfq_quote {"block_rfq_id":7,"label":"label","amount":25,"legs":[{"instrument_name":"BTC-27NOV26-90000-C","direction":"buy","ratio":1,"price":0.05},{"instrument_name":"BTC-27NOV26-90000-P","direction":"sell","ratio":2,"price":0.04}],"hedge":{"instrument_name":"BTC-PERPETUAL","direction":"sell","price":50000,"amount":10}}`,
		},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).EditBlockRFQQuote(t.Context(), mockEditBlockRFQQuoteRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "EditBlockRFQQuote should reject a null result")
	_, err = newUnavailableServerExchange(t).EditBlockRFQQuote(t.Context(), mockEditBlockRFQQuoteRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "EditBlockRFQQuote should return the request failure")
}

func TestGetBlockRFQMakers(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBlockRFQMakers(t.Context())
		require.NoError(t, err, "GetBlockRFQMakers must not error")
		assert.NotEmpty(t, result, "GetBlockRFQMakers should return the makers' aliases")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBlockRFQMakers(t.Context())
		require.NoError(t, err, "GetBlockRFQMakers must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, []string{"MAKER1", "MAKER2", "MAKER3"}, result, "GetBlockRFQMakers should decode the makers' aliases")
	})

	_, err := newUnavailableServerExchange(t).GetBlockRFQMakers(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBlockRFQMakers should return the request failure")
}

func TestGetBlockRFQQuotes(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]BlockRFQQuoteResponse{
		`"app_name":"gct"`:              {AppName: "gct"},
		`"filled_amount":40000`:         {FilledAmount: 40000},
		`"quote_state_reason":"reason"`: {QuoteStateReason: "reason"},
	})
	_, err := e.GetBlockRFQQuotes(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetBlockRFQQuotes must reject a nil request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBlockRFQQuotes(t.Context(), &GetBlockRFQQuotesRequest{})
		require.NoError(t, err, "GetBlockRFQQuotes must not error")
		for i := range result {
			assert.NotZerof(t, result[i].BlockRFQQuoteID, "GetBlockRFQQuotes should return the ID of quote %d", i)
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBlockRFQQuotes(t.Context(), &GetBlockRFQQuotesRequest{BlockRFQID: 1})
		require.NoError(t, err, "GetBlockRFQQuotes must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testDocumentedBlockRFQQuotes(), result, "GetBlockRFQQuotes should decode every field")
	})

	testSentRequests(t, (*Exchange).GetBlockRFQQuotes, WebsocketAPI.GetBlockRFQQuotes, "[]", []sentRequest[GetBlockRFQQuotesRequest]{
		{"a quote named by its ID", &GetBlockRFQQuotesRequest{BlockRFQQuoteID: 8}, `private/get_block_rfq_quotes {"block_rfq_quote_id":8}`},
		{"a quote named by its Block RFQ and label", &GetBlockRFQQuotesRequest{BlockRFQID: 7, Label: "label"}, `private/get_block_rfq_quotes {"block_rfq_id":7,"label":"label"}`},
	})

	_, err = newUnavailableServerExchange(t).GetBlockRFQQuotes(t.Context(), &GetBlockRFQQuotesRequest{BlockRFQID: 1})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBlockRFQQuotes should return the request failure")
}

func TestGetBlockRFQUserInfo(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]BlockRFQUserIdentity{
		`"is_maker":true`: {IsMaker: true},
	})
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBlockRFQUserInfo(t.Context())
		require.NoError(t, err, "GetBlockRFQUserInfo must not error")
		assert.NotEmpty(t, result.Users, "GetBlockRFQUserInfo should return the account's users")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBlockRFQUserInfo(t.Context())
		require.NoError(t, err, "GetBlockRFQUserInfo must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testDocumentedBlockRFQUserInfo(), result, "GetBlockRFQUserInfo should decode every field")
	})

	_, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetBlockRFQUserInfo(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetBlockRFQUserInfo should reject a null result")
	_, err = newUnavailableServerExchange(t).GetBlockRFQUserInfo(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBlockRFQUserInfo should return the request failure")
}

func TestGetBlockRFQs(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]BlockRFQsResponse{
		`"continuation":27`: {Continuation: 27},
	})
	testReplyFields(t, map[string]BlockRFQResponse{
		`"included_in_taker_rating":true`:     {IncludedInTakerRating: true},
		`"index_prices":{"btc_usd":82060.01}`: {IndexPrices: map[string]float64{"btc_usd": 82060.01}},
		`"trade_allocations":[{"client_info":{"client_id":28,"client_link_id":29,"name":"link"},"amount":20000}]`: {TradeAllocations: []TradeAllocation{{ClientInfo: &TradeAllocationClientInfo{ClientID: 28, ClientLinkID: 29, Name: "link"}, Amount: 20000}}},
		`"trades":[{"maker":"MAKER"}]`: {Trades: []BlockRFQFill{{Maker: "MAKER"}}},
	})
	testReplyFields(t, map[string]BlockRFQPriceLevel{
		`"expires_at":1792107442821`: {ExpiresAt: types.Time(time.UnixMilli(1792107442821))},
	})
	_, err := e.GetBlockRFQs(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetBlockRFQs must reject a nil request")
	for _, state := range []string{"created", "Open"} {
		t.Run("state "+state, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetBlockRFQs(t.Context(), &GetBlockRFQsRequest{State: state})
			assert.ErrorIsf(t, err, errInvalidBlockRFQState, "GetBlockRFQs should reject the state %q, which Deribit does not filter by", state)
		})
	}
	_, err = e.GetBlockRFQs(t.Context(), &GetBlockRFQsRequest{Role: "Maker"})
	require.ErrorIs(t, err, errInvalidBlockRFQRole, "GetBlockRFQs must reject an undocumented role")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBlockRFQs(t.Context(), mockGetBlockRFQsRequest())
		require.NoError(t, err, "GetBlockRFQs must not error")
		for i := range result.BlockRFQs {
			assert.Equalf(t, BlockRFQRoleMaker, result.BlockRFQs[i].Role, "GetBlockRFQs should return Block RFQ %d in the role requested", i)
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBlockRFQs(t.Context(), mockGetBlockRFQsRequest())
		require.NoError(t, err, "GetBlockRFQs must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testDocumentedBlockRFQs(), result, "GetBlockRFQs should decode every field")
	})

	testSentRequests(t, (*Exchange).GetBlockRFQs, WebsocketAPI.GetBlockRFQs, "{}", []sentRequest[GetBlockRFQsRequest]{
		{"every filter of a page", &GetBlockRFQsRequest{Count: 5, State: BlockRFQStateFilled, Role: BlockRFQRoleMaker, Continuation: 6, Currency: currency.ETH}, `private/get_block_rfqs {"count":5,"state":"filled","role":"maker","continuation":6,"currency":"ETH"}`},
		{"one by its ID", &GetBlockRFQsRequest{BlockRFQID: 7}, `private/get_block_rfqs {"block_rfq_id":7}`},
		{"open ones in any role", &GetBlockRFQsRequest{State: "open", Role: "any"}, `private/get_block_rfqs {"state":"open","role":"any"}`},
		{"traded ones as the taker", &GetBlockRFQsRequest{State: "traded", Role: "taker"}, `private/get_block_rfqs {"state":"traded","role":"taker"}`},
		{"cancelled ones", &GetBlockRFQsRequest{State: "cancelled"}, `private/get_block_rfqs {"state":"cancelled"}`},
		{"expired ones", &GetBlockRFQsRequest{State: "expired"}, `private/get_block_rfqs {"state":"expired"}`},
		{"closed ones", &GetBlockRFQsRequest{State: "closed"}, `private/get_block_rfqs {"state":"closed"}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetBlockRFQs(t.Context(), mockGetBlockRFQsRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetBlockRFQs should reject a null result")
	_, err = newUnavailableServerExchange(t).GetBlockRFQs(t.Context(), mockGetBlockRFQsRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBlockRFQs should return the request failure")
}

func TestGetBlockRFQTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetBlockRFQTrades(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetBlockRFQTrades must reject a nil request")
	_, err = e.GetBlockRFQTrades(t.Context(), &GetBlockRFQTradesRequest{Count: 10})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetBlockRFQTrades must reject an empty currency")

	result, err := e.GetBlockRFQTrades(t.Context(), testGetBlockRFQTradesRequest())
	require.NoError(t, err, "GetBlockRFQTrades must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, testRecordedBlockRFQTrades(), result, "GetBlockRFQTrades should decode every field")
	} else if !mockTests {
		assert.NotEmpty(t, result.BlockRFQs, "GetBlockRFQTrades should return Block RFQ trades")
	}

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetBlockRFQTrades(t.Context(), testGetBlockRFQTradesRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetBlockRFQTrades should reject a null result")
	_, err = newUnavailableServerExchange(t).GetBlockRFQTrades(t.Context(), testGetBlockRFQTradesRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBlockRFQTrades should return the request failure")

	ex := newWrapperServerExchange(t, func(_ string, params json.RawMessage) string {
		assert.JSONEq(t, `{"currency":"any","count":10}`, string(params), "GetBlockRFQTrades should send every currency as any, as Deribit rejects ANY")
		return `{"jsonrpc":"2.0","result":{"block_rfqs":[]}}`
	})
	arg := &GetBlockRFQTradesRequest{Currency: currency.ANY, Count: 10}
	_, err = ex.GetBlockRFQTrades(t.Context(), arg)
	require.NoError(t, err, "GetBlockRFQTrades must not error for every currency")
	assert.Equal(t, "ANY", arg.Currency.String(), "GetBlockRFQTrades should leave the request unchanged")
}

func TestValidateBlockRFQLegs(t *testing.T) {
	t.Parallel()
	assert.NoError(t, validateBlockRFQLegs(mockAcceptBlockRFQRequest().Legs), "validateBlockRFQLegs should accept Deribit's documented legs")
	assert.ErrorIs(t, validateBlockRFQLegs(nil), errBlockRFQLegsRequired, "validateBlockRFQLegs should reject a quote without legs")
	for _, tc := range []struct {
		name string
		leg  BlockRFQLeg
		err  error
	}{
		{name: "empty instrument", leg: BlockRFQLeg{Direction: DirectionSell, Ratio: 1}, err: errInstrumentNameRequired},
		{name: "empty direction", leg: BlockRFQLeg{InstrumentName: "BTC-8NOV24-72000-C", Ratio: 1}, err: errInvalidDirection},
		{name: "capitalised direction", leg: BlockRFQLeg{InstrumentName: "BTC-8NOV24-72000-C", Direction: "Sell", Ratio: 1}, err: errInvalidDirection},
		{name: "undocumented direction", leg: BlockRFQLeg{InstrumentName: "BTC-8NOV24-72000-C", Direction: "long", Ratio: 1}, err: errInvalidDirection},
		{name: "zero ratio", leg: BlockRFQLeg{InstrumentName: "BTC-8NOV24-72000-C", Direction: DirectionSell}, err: errInvalidBlockRFQLegRatio},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			legs := []BlockRFQLeg{mockAcceptBlockRFQRequest().Legs[0], tc.leg}
			assert.ErrorIsf(t, validateBlockRFQLegs(legs), tc.err, "validateBlockRFQLegs should return the expected error for a second leg with %s", tc.name)
		})
		t.Run(tc.name+" in the first leg", func(t *testing.T) {
			t.Parallel()
			legs := []BlockRFQLeg{tc.leg, mockAcceptBlockRFQRequest().Legs[0]}
			assert.ErrorIsf(t, validateBlockRFQLegs(legs), tc.err, "validateBlockRFQLegs should return the expected error for a first leg with %s", tc.name)
		})
		t.Run(tc.name+" in a leg after a buy without a price and a sell with one", func(t *testing.T) {
			t.Parallel()
			legs := []BlockRFQLeg{{InstrumentName: "BTC-8NOV24-70000-C", Direction: DirectionBuy, Ratio: 1}, {InstrumentName: "BTC-8NOV24-72000-C", Direction: DirectionSell, Ratio: 1, Price: 0.01}, tc.leg}
			assert.ErrorIsf(t, validateBlockRFQLegs(legs), tc.err, "validateBlockRFQLegs should return the expected error for a third leg with %s", tc.name)
		})
	}
}

func TestValidateCreateBlockRFQLegs(t *testing.T) {
	t.Parallel()
	assert.NoError(t, validateCreateBlockRFQLegs(mockCreateBlockRFQRequest().Legs), "validateCreateBlockRFQLegs should accept Deribit's documented legs")
	assert.ErrorIs(t, validateCreateBlockRFQLegs(nil), errBlockRFQLegsRequired, "validateCreateBlockRFQLegs should reject a Block RFQ without legs")
	for _, tc := range []struct {
		name string
		leg  CreateBlockRFQLeg
		err  error
	}{
		{name: "empty instrument", leg: CreateBlockRFQLeg{Amount: 10000, Direction: DirectionBuy}, err: errInstrumentNameRequired},
		{name: "empty direction", leg: CreateBlockRFQLeg{InstrumentName: "BTC-PERPETUAL", Amount: 10000}, err: errInvalidDirection},
		{name: "capitalised direction", leg: CreateBlockRFQLeg{InstrumentName: "BTC-PERPETUAL", Amount: 10000, Direction: "Sell"}, err: errInvalidDirection},
		{name: "undocumented direction", leg: CreateBlockRFQLeg{InstrumentName: "BTC-PERPETUAL", Amount: 10000, Direction: "long"}, err: errInvalidDirection},
		{name: "zero amount", leg: CreateBlockRFQLeg{InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy}, err: errInvalidAmount},
		{name: "negative amount", leg: CreateBlockRFQLeg{InstrumentName: "BTC-PERPETUAL", Amount: -10000, Direction: DirectionBuy}, err: errInvalidAmount},
		{name: "amount below one", leg: CreateBlockRFQLeg{InstrumentName: "BTC-27NOV26-90000-C", Amount: 0.1, Direction: DirectionBuy}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			legs := []CreateBlockRFQLeg{mockCreateBlockRFQRequest().Legs[0], tc.leg}
			assert.ErrorIsf(t, validateCreateBlockRFQLegs(legs), tc.err, "validateCreateBlockRFQLegs should return the expected error for a second leg with %s", tc.name)
		})
		t.Run(tc.name+" in the first leg", func(t *testing.T) {
			t.Parallel()
			legs := []CreateBlockRFQLeg{tc.leg, mockCreateBlockRFQRequest().Legs[0]}
			assert.ErrorIsf(t, validateCreateBlockRFQLegs(legs), tc.err, "validateCreateBlockRFQLegs should return the expected error for a first leg with %s", tc.name)
		})
		t.Run(tc.name+" in a leg after a buy and a sell", func(t *testing.T) {
			t.Parallel()
			legs := []CreateBlockRFQLeg{{InstrumentName: "BTC-15NOV24", Amount: 20000, Direction: DirectionBuy}, {InstrumentName: "BTC-15NOV24", Amount: 20000, Direction: DirectionSell}, tc.leg}
			assert.ErrorIsf(t, validateCreateBlockRFQLegs(legs), tc.err, "validateCreateBlockRFQLegs should return the expected error for a third leg with %s", tc.name)
		})
	}
}

func TestValidateBlockRFQHedge(t *testing.T) {
	t.Parallel()
	assert.NoError(t, validateBlockRFQHedge(nil), "validateBlockRFQHedge should accept a hedge left out")
	assert.NoError(t, validateBlockRFQHedge(mockBlockRFQHedge()), "validateBlockRFQHedge should accept Deribit's documented hedge")
	for _, tc := range []struct {
		name  string
		hedge *BlockRFQHedge
		err   error
	}{
		{name: "empty instrument", hedge: &BlockRFQHedge{Direction: DirectionBuy, Price: 70000, Amount: 10}, err: errInstrumentNameRequired},
		{name: "empty direction", hedge: &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Price: 70000, Amount: 10}, err: errInvalidDirection},
		{name: "undocumented direction", hedge: &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: "long", Price: 70000, Amount: 10}, err: errInvalidDirection},
		{name: "capitalised direction", hedge: &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: "Sell", Price: 70000, Amount: 10}, err: errInvalidDirection},
		{name: "zero amount", hedge: &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy, Price: 70000}, err: errInvalidAmount},
		{name: "zero amount to sell", hedge: &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: DirectionSell, Price: 70000}, err: errInvalidAmount},
		{name: "negative amount", hedge: &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy, Price: 70000, Amount: -10}, err: errInvalidAmount},
		{name: "amount below one", hedge: &BlockRFQHedge{InstrumentName: "ETH_USDC-PERPETUAL", Direction: DirectionBuy, Price: 3000, Amount: 0.1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateBlockRFQHedge(tc.hedge), tc.err, "validateBlockRFQHedge should return the expected error for a hedge with %s", tc.name)
		})
	}
}

func TestValidateBlockRFQTradeAllocations(t *testing.T) {
	t.Parallel()
	valid := []BlockRFQTradeAllocation{
		{UserID: 57874, Amount: 10000},
		{ClientInfo: &BlockRFQAllocationClient{ClientID: 1, ClientLinkID: 2}, Amount: 10000},
	}
	assert.NoError(t, validateBlockRFQTradeAllocations(nil), "validateBlockRFQTradeAllocations should accept allocations left out")
	assert.NoError(t, validateBlockRFQTradeAllocations(valid), "validateBlockRFQTradeAllocations should accept a user's and a broker client's allocation")
	for _, tc := range []struct {
		name       string
		allocation BlockRFQTradeAllocation
		err        error
	}{
		{name: "neither user nor client", allocation: BlockRFQTradeAllocation{Amount: 10000}, err: errBlockRFQAllocationTargetRequired},
		{name: "zero amount", allocation: BlockRFQTradeAllocation{UserID: 57874}, err: errInvalidAmount},
		{name: "negative amount", allocation: BlockRFQTradeAllocation{ClientInfo: &BlockRFQAllocationClient{ClientID: 1, ClientLinkID: 2}, Amount: -1}, err: errInvalidAmount},
		{name: "amount below one", allocation: BlockRFQTradeAllocation{UserID: 57874, Amount: 0.1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			allocations := []BlockRFQTradeAllocation{valid[0], tc.allocation}
			assert.ErrorIsf(t, validateBlockRFQTradeAllocations(allocations), tc.err, "validateBlockRFQTradeAllocations should return the expected error for a second allocation with %s", tc.name)
		})
		t.Run(tc.name+" in the first allocation", func(t *testing.T) {
			t.Parallel()
			allocations := []BlockRFQTradeAllocation{tc.allocation, valid[0]}
			assert.ErrorIsf(t, validateBlockRFQTradeAllocations(allocations), tc.err, "validateBlockRFQTradeAllocations should return the expected error for a first allocation with %s", tc.name)
		})
		t.Run(tc.name+" in an allocation after a user's and a client's", func(t *testing.T) {
			t.Parallel()
			allocations := []BlockRFQTradeAllocation{valid[0], valid[1], tc.allocation}
			assert.ErrorIsf(t, validateBlockRFQTradeAllocations(allocations), tc.err, "validateBlockRFQTradeAllocations should return the expected error for a third allocation with %s", tc.name)
		})
	}
}

func TestValidateBlockRFQLabel(t *testing.T) {
	t.Parallel()
	for _, label := range []string{"", mockBlockRFQQuoteLabel, strings.Repeat("a", 64), strings.Repeat("é", 64)} {
		t.Run(subtestName(label), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateBlockRFQLabel(label), "validateBlockRFQLabel should accept label %q of up to 64 characters", label)
		})
	}
	assert.ErrorIs(t, validateBlockRFQLabel(strings.Repeat("a", 65)), errBlockRFQLabelTooLong, "validateBlockRFQLabel should reject a label over 64 characters")
}

func TestValidateBlockRFQQuoteIdentifier(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		blockRFQQuoteID uint64
		blockRFQID      uint64
		label           string
		err             error
	}{
		{name: "quote ID", blockRFQQuoteID: 8},
		{name: "Block RFQ and label", blockRFQID: 3, label: mockBlockRFQQuoteLabel},
		{name: "nothing", err: errBlockRFQQuoteIdentifierRequired},
		{name: "Block RFQ without label", blockRFQID: 3, err: errBlockRFQQuoteIdentifierRequired},
		{name: "label without Block RFQ", label: mockBlockRFQQuoteLabel, err: errBlockRFQQuoteIdentifierRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateBlockRFQQuoteIdentifier(tc.blockRFQQuoteID, tc.blockRFQID, tc.label), tc.err, "validateBlockRFQQuoteIdentifier should return the expected error for %s", tc.name)
		})
	}
}

func TestCancelAllBlockRFQQuotesResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input string
		exp   CancelAllBlockRFQQuotesResponse
	}{
		{input: `17`, exp: CancelAllBlockRFQQuotesResponse{CancelledCount: 17}},
		{input: `[{"block_rfq_quote_id":8},{"block_rfq_quote_id":9}]`, exp: CancelAllBlockRFQQuotesResponse{DetailedReports: []json.RawMessage{json.RawMessage(`{"block_rfq_quote_id":8}`), json.RawMessage(`{"block_rfq_quote_id":9}`)}}},
		{input: `[]`, exp: CancelAllBlockRFQQuotesResponse{DetailedReports: []json.RawMessage{}}},
		{input: `null`, exp: CancelAllBlockRFQQuotesResponse{CancelledCount: 3, DetailedReports: []json.RawMessage{json.RawMessage(`1`)}}},
	} {
		t.Run(subtestName(tc.input), func(t *testing.T) {
			t.Parallel()
			result := CancelAllBlockRFQQuotesResponse{CancelledCount: 3, DetailedReports: []json.RawMessage{json.RawMessage(`1`)}}
			require.NoErrorf(t, json.Unmarshal([]byte(tc.input), &result), "Unmarshal must not error for %s", tc.input)
			assert.Equalf(t, tc.exp, result, "UnmarshalJSON should replace the result held before with %s, or keep it for null", tc.input)
		})
	}
	for _, input := range []string{`"7"`, `-1`, `1.5`, `{}`, `[1`} {
		t.Run(subtestName(input), func(t *testing.T) {
			t.Parallel()
			var result CancelAllBlockRFQQuotesResponse
			assert.ErrorIsf(t, result.UnmarshalJSON([]byte(input)), errInvalidBlockRFQQuoteCancellation, "UnmarshalJSON should reject %s", input)
		})
	}
}
