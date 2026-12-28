package deribit

import (
	"math"
	"strconv"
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
	// mockBlockTradeID is the block trade of Deribit's documented private/get_block_trade example
	mockBlockTradeID = "61"
	// mockBlockTradeBrokerCode is the broker code of Deribit's documented private/get_block_trade_requests example
	mockBlockTradeBrokerCode = "jpqYKgg1"
	// mockBlockTradeSignature is the signature of Deribit's documented private/invalidate_block_trade_signature example
	mockBlockTradeSignature = "1565173369982.1M9tO0Q-.z9n9WyZUU5op9pEz6Jtd2CI71QxQMMsCZAexnIfK9HQRT1pKH3clxeIbY7Bqm-yMcWIoE3IfCDPW5VEdiN-6oS0YkKUyXPD500MUf3ULKhfkmH81EZs"
	// liveBlockTradeInstrument and liveBlockTradeAmount, its minimum block trade amount in USD, are the leg live block
	// trades are verified and simulated with
	liveBlockTradeInstrument = "BTC-PERPETUAL"
	liveBlockTradeAmount     = 200000
)

// mockBlockTradeApprovalRequest returns the pending block trade of Deribit's documented private/approve_block_trade and
// private/reject_block_trade examples
func mockBlockTradeApprovalRequest() *BlockTradeApprovalRequest {
	return &BlockTradeApprovalRequest{Timestamp: time.UnixMilli(1711468813551), Nonce: "bt-468nha", Role: BlockTradeRoleMaker}
}

// mockBlockTradeLegs returns the legs of Deribit's documented private/verify_block_trade and
// private/simulate_block_trade examples
func mockBlockTradeLegs() []BlockTradeLeg {
	return []BlockTradeLeg{
		{InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy, Price: 11624, Amount: 40},
		{InstrumentName: "BTC-9AUG19-10250-P", Direction: DirectionBuy, Price: 0.0707, Amount: 1.2},
	}
}

// testBlockTradeLegsRefused checks that a block trade method, which send calls with legs, refuses legs of which any one
// has no amount
func testBlockTradeLegsRefused(t *testing.T, method string, send func(t *testing.T, legs []BlockTradeLeg) error) {
	t.Helper()
	for i := range mockBlockTradeLegs() {
		t.Run("leg "+strconv.Itoa(i)+" without an amount", func(t *testing.T) {
			t.Parallel()
			legs := mockBlockTradeLegs()
			legs[i].Amount = 0
			assert.ErrorIsf(t, send(t, legs), errInvalidAmount, "%s should reject leg %d without an amount", method, i)
		})
	}
}

// mockExecuteBlockTradeRequest returns the request of Deribit's documented private/execute_block_trade example
func mockExecuteBlockTradeRequest() *ExecuteBlockTradeRequest {
	return &ExecuteBlockTradeRequest{
		Timestamp: time.UnixMilli(1590485535899),
		Nonce:     "bszyprbq",
		Role:      BlockTradeRoleMaker,
		Trades: []BlockTradeLeg{
			{InstrumentName: "BTC-PERPETUAL", Direction: DirectionSell, Price: 8900, Amount: 200000},
			{InstrumentName: "BTC-28MAY20-9000-C", Direction: DirectionSell, Price: 0.0133, Amount: 5},
		},
		CounterpartySignature: "1590485595899.1Mn52L_Q.lNyNBzXXo-_QBT_wDuMgnhA7uS9tBqdQ5TLN6rxbuoAiQhyaJYGJrm5IV_9enp9niY_x8D60AJLm3yEKPUY1Dv3T0TW0n5-ADPpJF7Fpj0eVDZpZ6QCdX8snBWrSJ0TtqevnO64RCBlN1dIm2T70PP9dlhiqPDAUYI4fpB1vLYI",
	}
}

// mockGetBlockTradesRequest returns the request of Deribit's documented private/get_block_trades example, which also
// works live
func mockGetBlockTradesRequest() *GetBlockTradesRequest {
	return &GetBlockTradesRequest{Currency: currency.BTC, Count: 1}
}

// mockGetBrokerTradesRequest returns the request of Deribit's documented private/get_broker_trades example
func mockGetBrokerTradesRequest() *GetBrokerTradesRequest {
	return &GetBrokerTradesRequest{Currency: currency.BTC, Count: 1}
}

// mockSimulateBlockTradeRequest returns the request of Deribit's documented private/simulate_block_trade example
func mockSimulateBlockTradeRequest() *SimulateBlockTradeRequest {
	return &SimulateBlockTradeRequest{Role: BlockTradeRoleMaker, Trades: mockBlockTradeLegs()}
}

// mockVerifyBlockTradeRequest returns the request of Deribit's documented private/verify_block_trade example
func mockVerifyBlockTradeRequest() *VerifyBlockTradeRequest {
	return &VerifyBlockTradeRequest{Timestamp: time.UnixMilli(1565172650935), Nonce: "okpdjkdo", Role: BlockTradeRoleMaker, Trades: mockBlockTradeLegs()}
}

// blockTradeTestTicker is the part of a ticker the live block trade tests price their leg from
type blockTradeTestTicker struct {
	MarkPrice float64 `json:"mark_price"`
}

// liveBlockTradeLegs returns a block trade leg of the minimum block trade amount at the instrument's mark price, which
// a live block trade can be verified and simulated with
func liveBlockTradeLegs(t *testing.T) []BlockTradeLeg {
	t.Helper()
	var ticker blockTradeTestTicker
	err := e.SendHTTPRequest(t.Context(), nonMatchingEPL, "public/ticker", &InstrumentNameRequest{InstrumentName: liveBlockTradeInstrument}, &ticker)
	require.NoError(t, err, "public/ticker must not error")
	require.Positive(t, ticker.MarkPrice, "public/ticker must return a mark price")
	// The perpetual's tick size is 0.5
	price := math.Round(ticker.MarkPrice*2) / 2
	return []BlockTradeLeg{{InstrumentName: liveBlockTradeInstrument, Direction: DirectionBuy, Price: price, Amount: liveBlockTradeAmount}}
}

// liveVerifyBlockTradeRequest returns a block trade of the live leg to verify, with a fresh timestamp and nonce
func liveVerifyBlockTradeRequest(t *testing.T) *VerifyBlockTradeRequest {
	t.Helper()
	now := time.Now()
	return &VerifyBlockTradeRequest{Timestamp: now, Nonce: "gct-" + now.Format("150405.000000"), Role: BlockTradeRoleMaker, Trades: liveBlockTradeLegs(t)}
}

// testBlockTradeID returns the mock block trade, or live, the account's latest block trade, skipping the test when the
// account has none
func testBlockTradeID(t *testing.T) string {
	t.Helper()
	if mockTests {
		return mockBlockTradeID
	}
	trades, err := e.GetBlockTrades(t.Context(), &GetBlockTradesRequest{Count: 1})
	require.NoError(t, err, "GetBlockTrades must not error")
	if len(trades) == 0 {
		t.Skip("the account has no block trades to request")
	}
	return trades[0].ID
}

// testDocumentedBlockTrade returns block trade 61, which Deribit's documented private/get_block_trade and
// private/execute_block_trade examples return
func testDocumentedBlockTrade() *BlockTradeResponse {
	return &BlockTradeResponse{
		ID:        "61",
		Timestamp: types.Time(time.UnixMilli(1565089523720)),
		Trades: []UserTradeResponse{
			{
				TradeID:        "92437",
				TradeSequence:  37,
				InstrumentName: "BTC-9AUG19-10250-C",
				Timestamp:      types.Time(time.UnixMilli(1565089523719)),
				OrderType:      "limit",
				OrderID:        "343062",
				Direction:      DirectionSell,
				TickDirection:  3,
				IndexPrice:     11738,
				Price:          0.0001,
				Amount:         10,
				Liquidity:      "T",
				Fee:            0.00025,
				FeeCurrency:    currency.BTC,
				State:          "filled",
				BlockTradeID:   "61",
			},
			{
				TradeID:        "92435",
				TradeSequence:  25350,
				InstrumentName: "BTC-PERPETUAL",
				Timestamp:      types.Time(time.UnixMilli(1565089523719)),
				OrderType:      "limit",
				OrderID:        "343058",
				Direction:      DirectionBuy,
				TickDirection:  3,
				IndexPrice:     11737.98,
				Price:          11590,
				Amount:         190,
				Liquidity:      "T",
				Fee:            0.00000164,
				FeeCurrency:    currency.BTC,
				State:          "filled",
				BlockTradeID:   "61",
			},
		},
	}
}

// testDocumentedBlockTrades returns the block trades of Deribit's documented private/get_block_trades example
func testDocumentedBlockTrades() []BlockTradeResponse {
	return []BlockTradeResponse{{
		ID:        "66",
		Timestamp: types.Time(time.UnixMilli(1565093070165)),
		Trades: []UserTradeResponse{
			{
				TradeID:           "92462",
				TradeSequence:     4,
				InstrumentName:    "BTC-9AUG19-11500-P",
				Timestamp:         types.Time(time.UnixMilli(1565093070164)),
				OrderType:         "limit",
				OrderID:           "343121",
				Direction:         DirectionSell,
				TickDirection:     2,
				IndexPrice:        11758.65,
				Price:             0.0151,
				Amount:            2.3,
				ImpliedVolatility: 72.38,
				Liquidity:         "M",
				FeeCurrency:       currency.BTC,
				State:             "filled",
				BlockTradeID:      "66",
			},
			{
				TradeID:        "92460",
				TradeSequence:  41,
				InstrumentName: "BTC-9AUG19",
				Timestamp:      types.Time(time.UnixMilli(1565093070164)),
				OrderType:      "limit",
				OrderID:        "343117",
				Direction:      DirectionSell,
				TickDirection:  2,
				IndexPrice:     11758.65,
				Price:          11753,
				Amount:         50,
				Liquidity:      "M",
				FeeCurrency:    currency.BTC,
				State:          "filled",
				BlockTradeID:   "66",
			},
		},
	}}
}

// testDocumentedPendingBlockTrades returns the block trade requests of Deribit's documented
// private/get_block_trade_requests example, whose username the recording scrubs
func testDocumentedPendingBlockTrades() []PendingBlockTradeResponse {
	return []PendingBlockTradeResponse{{
		Timestamp:         types.Time(time.UnixMilli(1742824052538)),
		Nonce:             "29rKkuD3NSBPet4njrpNWEuHBm9s",
		Trades:            []BlockTradeLeg{{InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy, Price: 87516.83, Amount: 100000}},
		Role:              BlockTradeRoleTaker,
		UserID:            8,
		BrokerCode:        mockBlockTradeBrokerCode,
		BrokerName:        "Test Broker",
		State:             PendingBlockTradeState{Value: "initial", Timestamp: types.Time(time.UnixMilli(1742824052539))},
		CounterpartyState: &PendingBlockTradeState{Value: "approved", Timestamp: types.Time(time.UnixMilli(1742824052538))},
	}}
}

// testDocumentedBrokerClients returns the clients of Deribit's documented private/get_broker_clients example, whose
// link names the recording scrubs
func testDocumentedBrokerClients() []BrokerClientResponse {
	return []BrokerClientResponse{
		{
			ClientID:    1,
			ClientName:  "Acme Trading Ltd",
			CompanyName: "Acme Trading Ltd",
			BrokerCode:  "ACME01",
			MainUserID:  "***456",
			Links: []BrokerClientLink{
				{ClientLinkID: 1, UserID: "***456", Note: "Primary trading account", State: "connected", ConfirmationsRequired: 1},
				{ClientLinkID: 2, UserID: "***789", State: "pending", ConfirmationsRequired: 1},
			},
		},
		{
			ClientID:    2,
			ClientName:  "Beta Capital",
			CompanyName: "Beta Capital GmbH",
			BrokerCode:  "BETA01",
			Links:       []BrokerClientLink{{ClientLinkID: 3, UserID: "***012", State: "connected", ConfirmationsRequired: 2}},
		},
	}
}

// testDocumentedPendingBrokerTrades returns the broker block trade requests of Deribit's documented
// private/get_broker_trade_requests example
func testDocumentedPendingBrokerTrades() []PendingBrokerTradeResponse {
	trades := []BlockTradeLeg{{InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy, Price: 87516.83, Amount: 100000}}
	taker := BrokerTradeParty{State: "initial", ClientID: 1, UserID: "***008", ClientName: "Test Client", ClientLinkName: "Test Client 1", ClientLinkID: 1}
	return []PendingBrokerTradeResponse{
		{
			Timestamp: types.Time(time.UnixMilli(1742824052547)),
			Nonce:     "3WqPoAsmde9aXCSEBVUmi2XxGkgA",
			State:     "activated",
			Trades:    trades,
			Maker:     BrokerTradeParty{State: "initial", ClientID: 1, UserID: "***009", ClientName: "Test Client", ClientLinkName: "Test Client 2", ClientLinkID: 2},
			Taker:     taker,
		},
		{
			Timestamp: types.Time(time.UnixMilli(1742824052538)),
			Nonce:     "29rKkuD3NSBPet4njrpNWEuHBm9s",
			State:     "activated",
			Trades:    trades,
			Maker:     BrokerTradeParty{State: "approved", ClientID: 1, UserID: "***009", ClientName: "Test Client", ClientLinkName: "Test Client 2", ClientLinkID: 2},
			Taker:     taker,
		},
	}
}

// testDocumentedBrokerTrades returns the broker block trades of Deribit's documented private/get_broker_trades example
func testDocumentedBrokerTrades() *BrokerTradesResponse {
	return &BrokerTradesResponse{
		History: []BrokerTrade{{
			ID:        "BLOCK-7",
			Timestamp: types.Time(time.UnixMilli(1747239767111)),
			Trades: []BrokerBlockTrade{{
				TradeID:            "7",
				TradeSequence:      7,
				InstrumentName:     "BTC-PERPETUAL",
				Timestamp:          types.Time(time.UnixMilli(1747239767111)),
				Direction:          DirectionBuy,
				TickDirection:      1,
				IndexPrice:         102079.75,
				Price:              102079.75,
				Amount:             100000,
				Contracts:          10000,
				MarkPrice:          102079.75,
				BlockTradeID:       "BLOCK-7",
				BlockTradeLegCount: 1,
			}},
			Maker: BrokerTradeParty{ClientID: 2, UserID: "****009", ClientName: "Test Client 2", ClientLinkName: "Test Client 2 l", ClientLinkID: 2},
			Taker: BrokerTradeParty{ClientID: 1, UserID: "****008", ClientName: "Test Client 1", ClientLinkName: "Test Client 1 l", ClientLinkID: 1},
		}},
		NextStartID: 6,
	}
}

// testDocumentedBlockTradeSignature returns the signature of Deribit's documented private/verify_block_trade example
func testDocumentedBlockTradeSignature() *VerifyBlockTradeResponse {
	return &VerifyBlockTradeResponse{Signature: "1565172710935.1ESE83qh.g6fbgRd4VWagaJz7xdi2WaV-q-d3J0njoz1jZavuRudZJZif9uH8XdUAx1LHsu0E3e0ZG_xe1UPYlwo41xRVrkWU6OMgygDRafUkEmBuk9iLqjc9rh4"}
}

func TestApproveBlockTrade(t *testing.T) {
	t.Parallel()
	err := e.ApproveBlockTrade(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ApproveBlockTrade must reject a nil request")
	err = e.ApproveBlockTrade(t.Context(), &BlockTradeApprovalRequest{Timestamp: time.UnixMilli(1711468813551), Role: BlockTradeRoleMaker})
	require.ErrorIs(t, err, errBlockTradeNonceRequired, "ApproveBlockTrade must reject an empty nonce")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := mockBlockTradeApprovalRequest()
		arg.Nonce = liveForeignName
		arg.Timestamp = time.Now()
		requireRefusedOnMerits(t, e.ApproveBlockTrade(t.Context(), arg), "ApproveBlockTrade")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.ApproveBlockTrade(t.Context(), mockBlockTradeApprovalRequest()), "ApproveBlockTrade must not error")
	})

	err = newUnavailableServerExchange(t).ApproveBlockTrade(t.Context(), mockBlockTradeApprovalRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "ApproveBlockTrade should return the request failure")
}

func TestExecuteBlockTrade(t *testing.T) {
	t.Parallel()
	_, err := e.ExecuteBlockTrade(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ExecuteBlockTrade must reject a nil request")
	arg := mockExecuteBlockTradeRequest()
	arg.Role = "broker"
	_, err = e.ExecuteBlockTrade(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidBlockTradeRole, "ExecuteBlockTrade must reject an undocumented role")
	arg = mockExecuteBlockTradeRequest()
	arg.Trades = nil
	_, err = e.ExecuteBlockTrade(t.Context(), arg)
	require.ErrorIs(t, err, errBlockTradeLegsRequired, "ExecuteBlockTrade must reject a block trade without legs")
	testBlockTradeLegsRefused(t, "ExecuteBlockTrade", func(t *testing.T, legs []BlockTradeLeg) error {
		t.Helper()
		withLegs := mockExecuteBlockTradeRequest()
		withLegs.Trades = legs
		_, err := e.ExecuteBlockTrade(t.Context(), withLegs)
		return err
	})
	t.Run("an empty nonce", func(t *testing.T) {
		t.Parallel()
		withoutNonce := mockExecuteBlockTradeRequest()
		withoutNonce.Nonce = ""
		_, err := e.ExecuteBlockTrade(t.Context(), withoutNonce)
		assert.ErrorIs(t, err, errBlockTradeNonceRequired, "ExecuteBlockTrade should reject an empty nonce")
	})
	arg = mockExecuteBlockTradeRequest()
	arg.CounterpartySignature = ""
	_, err = e.ExecuteBlockTrade(t.Context(), arg)
	require.ErrorIs(t, err, errCounterpartySignatureRequired, "ExecuteBlockTrade must reject an empty counterparty signature")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := mockExecuteBlockTradeRequest()
		arg.Nonce = liveForeignName
		arg.Timestamp = time.Now()
		arg.CounterpartySignature = liveForeignName
		arg.Trades = []BlockTradeLeg{{InstrumentName: liveBlockTradeInstrument, Direction: DirectionSell, Price: 8900, Amount: 10}}
		_, err := e.ExecuteBlockTrade(t.Context(), arg)
		requireRefusedOnMerits(t, err, "ExecuteBlockTrade")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.ExecuteBlockTrade(t.Context(), mockExecuteBlockTradeRequest())
		require.NoError(t, err, "ExecuteBlockTrade must not error")
		assert.Equal(t, testDocumentedBlockTrade(), result, "ExecuteBlockTrade should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).ExecuteBlockTrade(t.Context(), mockExecuteBlockTradeRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "ExecuteBlockTrade should reject a null result")
	_, err = newUnavailableServerExchange(t).ExecuteBlockTrade(t.Context(), mockExecuteBlockTradeRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "ExecuteBlockTrade should return the request failure")
}

func TestGetBlockTrade(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]BlockTradeResponse{
		`"app_name":"gct"`:       {AppName: "gct"},
		`"broker_code":"code"`:   {BrokerCode: "code"},
		`"broker_name":"broker"`: {BrokerName: "broker"},
	})
	_, err := e.GetBlockTrade(t.Context(), "")
	require.ErrorIs(t, err, errBlockTradeIDRequired, "GetBlockTrade must reject an empty block trade ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		id := testBlockTradeID(t)
		result, err := e.GetBlockTrade(t.Context(), id)
		require.NoError(t, err, "GetBlockTrade must not error")
		assert.Equal(t, id, result.ID, "GetBlockTrade should return the block trade requested")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBlockTrade(t.Context(), testBlockTradeID(t))
		require.NoError(t, err, "GetBlockTrade must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testDocumentedBlockTrade(), result, "GetBlockTrade should decode every field")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetBlockTrade(t.Context(), mockBlockTradeID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetBlockTrade should reject a null result")
	_, err = newUnavailableServerExchange(t).GetBlockTrade(t.Context(), mockBlockTradeID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBlockTrade should return the request failure")
}

func TestGetBlockTradeRequests(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]PendingBlockTradeResponse{
		`"app_name":"gct"`:                 {AppName: "gct"},
		`"combo_id":"BTC-FS-25DEC26_PERP"`: {ComboID: "BTC-FS-25DEC26_PERP"},
		`"username":"initiator"`:           {Username: "initiator"},
	})
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		// Only broker clients can filter by broker code, so live tests request every block trade request
		result, err := e.GetBlockTradeRequests(t.Context(), "")
		require.NoError(t, err, "GetBlockTradeRequests must not error")
		for i := range result {
			assert.NotEmptyf(t, result[i].Nonce, "GetBlockTradeRequests should return the nonce of block trade request %d", i)
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBlockTradeRequests(t.Context(), mockBlockTradeBrokerCode)
		require.NoError(t, err, "GetBlockTradeRequests must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testDocumentedPendingBlockTrades(), result, "GetBlockTradeRequests should decode every field")
	})

	_, err := newUnavailableServerExchange(t).GetBlockTradeRequests(t.Context(), mockBlockTradeBrokerCode)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBlockTradeRequests should return the request failure")
}

func TestGetBlockTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetBlockTrades(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetBlockTrades must reject a nil request")
	_, err = e.GetBlockTrades(t.Context(), &GetBlockTradesRequest{EndID: "66", BrokerCode: "broker"})
	require.ErrorIs(t, err, errBlockTradeStartIDRequired, "GetBlockTrades must reject an end ID without a start ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBlockTrades(t.Context(), mockGetBlockTradesRequest())
		require.NoError(t, err, "GetBlockTrades must not error")
		assert.LessOrEqual(t, len(result), 1, "GetBlockTrades should return at most the count requested")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBlockTrades(t.Context(), mockGetBlockTradesRequest())
		require.NoError(t, err, "GetBlockTrades must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testDocumentedBlockTrades(), result, "GetBlockTrades should decode every field")
	})

	testSentRequests(t, (*Exchange).GetBlockTrades, WebsocketAPI.GetBlockTrades, "[]", []sentRequest[GetBlockTradesRequest]{
		{"every filter of a page", &GetBlockTradesRequest{Currency: currency.BTC, Count: 5, StartID: "BLOCK-9", EndID: "BLOCK-1", BrokerCode: "broker"}, `private/get_block_trades {"currency":"BTC","count":5,"start_id":"BLOCK-9","end_id":"BLOCK-1","broker_code":"broker"}`},
		{"a Block RFQ's trades", &GetBlockTradesRequest{Currency: currency.BTC, BlockRFQID: 7}, `private/get_block_trades {"currency":"BTC","block_rfq_id":7}`},
		{"a start ID alone", &GetBlockTradesRequest{StartID: "BLOCK-9"}, `private/get_block_trades {"start_id":"BLOCK-9"}`},
		{"a broker code alone", &GetBlockTradesRequest{BrokerCode: "broker"}, `private/get_block_trades {"broker_code":"broker"}`},
	})

	_, err = newUnavailableServerExchange(t).GetBlockTrades(t.Context(), mockGetBlockTradesRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBlockTrades should return the request failure")
}

func TestGetBrokerClients(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]BrokerClientResponse{
		`"brn":"registration"`:    {BusinessRegistrationNumber: "registration"},
		`"broker_sub_user_id":25`: {BrokerSubUserID: 25},
		`"lei":"identifier"`:      {LegalEntityIdentifier: "identifier"},
	})
	testReplyFields(t, map[string]BrokerClientLink{
		`"broker_sub_user_id":26`: {BrokerSubUserID: 26},
		`"name":"link"`:           {Name: "link"},
	})
	_, err := e.GetBrokerClients(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetBrokerClients must reject a nil request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBrokerClients(t.Context(), &GetBrokerClientsRequest{})
		if requireAnsweredOnMerits(t, err, "GetBrokerClients") {
			assert.NotNil(t, result, "GetBrokerClients should return the clients")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBrokerClients(t.Context(), &GetBrokerClientsRequest{})
		require.NoError(t, err, "GetBrokerClients must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testDocumentedBrokerClients(), result, "GetBrokerClients should decode every field")
	})

	testSentRequests(t, (*Exchange).GetBrokerClients, WebsocketAPI.GetBrokerClients, "[]", []sentRequest[GetBrokerClientsRequest]{
		{"every parameter", &GetBrokerClientsRequest{ClientID: 24, IncludeSubaccounts: true}, `private/get_broker_clients {"client_id":24,"include_subaccounts":true}`},
	})

	_, err = newUnavailableServerExchange(t).GetBrokerClients(t.Context(), &GetBrokerClientsRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBrokerClients should return the request failure")
}

func TestGetBrokerTradeRequests(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBrokerTradeRequests(t.Context())
		if requireAnsweredOnMerits(t, err, "GetBrokerTradeRequests") {
			assert.NotNil(t, result, "GetBrokerTradeRequests should return the broker's block trade requests")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBrokerTradeRequests(t.Context())
		require.NoError(t, err, "GetBrokerTradeRequests must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testDocumentedPendingBrokerTrades(), result, "GetBrokerTradeRequests should decode every field")
	})

	_, err := newUnavailableServerExchange(t).GetBrokerTradeRequests(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBrokerTradeRequests should return the request failure")
}

func TestGetBrokerTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetBrokerTrades(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetBrokerTrades must reject a nil request")
	_, err = e.GetBrokerTrades(t.Context(), &GetBrokerTradesRequest{EndID: "BLOCK-7"})
	require.ErrorIs(t, err, errBlockTradeStartIDRequired, "GetBrokerTrades must reject an end ID without a start ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBrokerTrades(t.Context(), &GetBrokerTradesRequest{})
		if requireAnsweredOnMerits(t, err, "GetBrokerTrades") {
			assert.NotNil(t, result, "GetBrokerTrades should return the broker's block trades")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetBrokerTrades(t.Context(), mockGetBrokerTradesRequest())
		require.NoError(t, err, "GetBrokerTrades must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, testDocumentedBrokerTrades(), result, "GetBrokerTrades should decode every field")
	})

	t.Run("trades sent as block trades", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"history":[{"id":"BLOCK-7","timestamp":1747239767111,"trades":[{"id":"BLOCK-8","timestamp":1747239767112,"trades":[`+
			`{"timestamp":1747239767113,"amount":100000,"direction":"buy","price":102079.75,"index_price":102080,"instrument_name":"BTC-PERPETUAL","trade_seq":7,"mark_price":102081.5,"tick_direction":1,"contracts":10000,"trade_id":"9","block_trade_id":"BLOCK-8","block_trade_leg_count":2},`+
			`{"timestamp":1747239767114,"amount":5,"direction":"sell","price":0.05,"iv":55.5,"instrument_name":"BTC-25DEC26-100000-C","trade_seq":3,"trade_id":"10","block_trade_id":"BLOCK-8","block_trade_leg_count":2}],`+
			`"app_name":"Example Application","broker_code":"2krM7sJsx","broker_name":"Test Broker"}],"maker":{"user_id":"****009","client_id":2},"taker":{"user_id":"****008","client_id":1}}],"next_start_id":6}}`)
		result, err := ex.GetBrokerTrades(t.Context(), mockGetBrokerTradesRequest())
		require.NoError(t, err, "GetBrokerTrades must not error for trades sent as block trades")
		exp := &BrokerTradesResponse{
			History: []BrokerTrade{{
				ID:        "BLOCK-7",
				Timestamp: types.Time(time.UnixMilli(1747239767111)),
				Trades: []BrokerBlockTrade{{
					ID:        "BLOCK-8",
					Timestamp: types.Time(time.UnixMilli(1747239767112)),
					Trades: []UserTradeResponse{
						{
							TradeID: "9", TradeSequence: 7, InstrumentName: "BTC-PERPETUAL", Timestamp: types.Time(time.UnixMilli(1747239767113)), Direction: DirectionBuy, TickDirection: 1,
							IndexPrice: 102080, Price: 102079.75, Amount: 100000, Contracts: 10000, MarkPrice: 102081.5, BlockTradeID: "BLOCK-8", BlockTradeLegCount: 2,
						},
						{
							TradeID: "10", TradeSequence: 3, InstrumentName: "BTC-25DEC26-100000-C", Timestamp: types.Time(time.UnixMilli(1747239767114)), Direction: DirectionSell,
							Price: 0.05, Amount: 5, ImpliedVolatility: 55.5, BlockTradeID: "BLOCK-8", BlockTradeLegCount: 2,
						},
					},
					AppName:    "Example Application",
					BrokerCode: "2krM7sJsx",
					BrokerName: "Test Broker",
				}},
				Maker: BrokerTradeParty{ClientID: 2, UserID: "****009"},
				Taker: BrokerTradeParty{ClientID: 1, UserID: "****008"},
			}},
			NextStartID: 6,
		}
		assert.Equal(t, exp, result, "GetBrokerTrades should decode every field of a block trade")
	})

	testSentRequests(t, (*Exchange).GetBrokerTrades, WebsocketAPI.GetBrokerTrades, "{}", []sentRequest[GetBrokerTradesRequest]{
		{"every parameter", &GetBrokerTradesRequest{Currency: currency.BTC, Count: 5, StartID: "BLOCK-9", EndID: "BLOCK-1"}, `private/get_broker_trades {"currency":"BTC","count":5,"start_id":"BLOCK-9","end_id":"BLOCK-1"}`},
		{"a start ID alone", &GetBrokerTradesRequest{StartID: "BLOCK-9"}, `private/get_broker_trades {"start_id":"BLOCK-9"}`},
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetBrokerTrades(t.Context(), mockGetBrokerTradesRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetBrokerTrades should reject a null result")
	_, err = newUnavailableServerExchange(t).GetBrokerTrades(t.Context(), mockGetBrokerTradesRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBrokerTrades should return the request failure")
}

func TestInvalidateBlockTradeSignature(t *testing.T) {
	t.Parallel()
	err := e.InvalidateBlockTradeSignature(t.Context(), "")
	require.ErrorIs(t, err, errSignatureRequired, "InvalidateBlockTradeSignature must reject an empty signature")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		verified, err := e.VerifyBlockTrade(t.Context(), liveVerifyBlockTradeRequest(t))
		require.NoError(t, err, "VerifyBlockTrade must sign a block trade to invalidate")
		signature := verified.Signature
		require.NoError(t, e.InvalidateBlockTradeSignature(t.Context(), signature), "InvalidateBlockTradeSignature must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.InvalidateBlockTradeSignature(t.Context(), mockBlockTradeSignature), "InvalidateBlockTradeSignature must not error")
	})

	err = newUnavailableServerExchange(t).InvalidateBlockTradeSignature(t.Context(), mockBlockTradeSignature)
	assert.ErrorIs(t, err, request.ErrBadStatus, "InvalidateBlockTradeSignature should return the request failure")
}

func TestRejectBlockTrade(t *testing.T) {
	t.Parallel()
	err := e.RejectBlockTrade(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "RejectBlockTrade must reject a nil request")
	err = e.RejectBlockTrade(t.Context(), &BlockTradeApprovalRequest{Nonce: "bt-468nha", Role: BlockTradeRoleMaker})
	require.ErrorIs(t, err, errTimestampRequired, "RejectBlockTrade must reject an empty timestamp")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		arg := mockBlockTradeApprovalRequest()
		arg.Nonce = liveForeignName
		arg.Timestamp = time.Now()
		requireRefusedOnMerits(t, e.RejectBlockTrade(t.Context(), arg), "RejectBlockTrade")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		require.NoError(t, e.RejectBlockTrade(t.Context(), mockBlockTradeApprovalRequest()), "RejectBlockTrade must not error")
	})

	err = newUnavailableServerExchange(t).RejectBlockTrade(t.Context(), mockBlockTradeApprovalRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "RejectBlockTrade should return the request failure")
}

func TestSimulateBlockTrade(t *testing.T) {
	t.Parallel()
	result, err := e.SimulateBlockTrade(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SimulateBlockTrade must reject a nil request")
	assert.False(t, result, "SimulateBlockTrade should not report that a nil request can be executed")
	result, err = e.SimulateBlockTrade(t.Context(), &SimulateBlockTradeRequest{Role: "broker", Trades: mockBlockTradeLegs()})
	require.ErrorIs(t, err, errInvalidBlockTradeRole, "SimulateBlockTrade must reject an undocumented role")
	assert.False(t, result, "SimulateBlockTrade should not report that a block trade in an undocumented role can be executed")
	result, err = e.SimulateBlockTrade(t.Context(), &SimulateBlockTradeRequest{})
	require.ErrorIs(t, err, errBlockTradeLegsRequired, "SimulateBlockTrade must reject a block trade without legs")
	assert.False(t, result, "SimulateBlockTrade should not report that a block trade without legs can be executed")
	testBlockTradeLegsRefused(t, "SimulateBlockTrade", func(t *testing.T, legs []BlockTradeLeg) error {
		t.Helper()
		result, err := e.SimulateBlockTrade(t.Context(), &SimulateBlockTradeRequest{Trades: legs})
		assert.False(t, result, "SimulateBlockTrade should not report that a refused block trade can be executed")
		return err
	})
	limited, noDelay := newRateLimitedServerExchange(t, `{"jsonrpc":"2.0","result":true}`)
	_, err = limited.SimulateBlockTrade(noDelay, mockSimulateBlockTradeRequest())
	assert.NoError(t, err, "SimulateBlockTrade should be limited as a non-matching engine request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		_, err := e.SimulateBlockTrade(t.Context(), &SimulateBlockTradeRequest{Role: BlockTradeRoleMaker, Trades: liveBlockTradeLegs(t)})
		require.NoError(t, err, "SimulateBlockTrade must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.SimulateBlockTrade(t.Context(), mockSimulateBlockTradeRequest())
		require.NoError(t, err, "SimulateBlockTrade must not error")
		if e.HTTPRecording {
			return
		}
		assert.True(t, result, "SimulateBlockTrade should decode that the block trade can be executed")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).SimulateBlockTrade(t.Context(), mockSimulateBlockTradeRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "SimulateBlockTrade should reject a null result")
	_, err = newUnavailableServerExchange(t).SimulateBlockTrade(t.Context(), mockSimulateBlockTradeRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "SimulateBlockTrade should return the request failure")
}

func TestVerifyBlockTrade(t *testing.T) {
	t.Parallel()
	_, err := e.VerifyBlockTrade(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "VerifyBlockTrade must reject a nil request")
	arg := mockVerifyBlockTradeRequest()
	arg.Timestamp = time.Time{}
	_, err = e.VerifyBlockTrade(t.Context(), arg)
	require.ErrorIs(t, err, errTimestampRequired, "VerifyBlockTrade must reject an empty timestamp")
	t.Run("an empty nonce", func(t *testing.T) {
		t.Parallel()
		withoutNonce := mockVerifyBlockTradeRequest()
		withoutNonce.Nonce = ""
		_, err := e.VerifyBlockTrade(t.Context(), withoutNonce)
		assert.ErrorIs(t, err, errBlockTradeNonceRequired, "VerifyBlockTrade should reject an empty nonce")
	})
	testBlockTradeLegsRefused(t, "VerifyBlockTrade", func(t *testing.T, legs []BlockTradeLeg) error {
		t.Helper()
		withLegs := mockVerifyBlockTradeRequest()
		withLegs.Trades = legs
		_, err := e.VerifyBlockTrade(t.Context(), withLegs)
		return err
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		result, err := e.VerifyBlockTrade(t.Context(), liveVerifyBlockTradeRequest(t))
		require.NoError(t, err, "VerifyBlockTrade must not error")
		require.NotEmpty(t, result.Signature, "VerifyBlockTrade must return a signature")
		require.NoError(t, e.InvalidateBlockTradeSignature(t.Context(), result.Signature), "InvalidateBlockTradeSignature must cancel the block trade verified")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.VerifyBlockTrade(t.Context(), mockVerifyBlockTradeRequest())
		require.NoError(t, err, "VerifyBlockTrade must not error")
		assert.Equal(t, testDocumentedBlockTradeSignature(), result, "VerifyBlockTrade should decode the signature")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).VerifyBlockTrade(t.Context(), mockVerifyBlockTradeRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "VerifyBlockTrade should reject a null result")
	_, err = newUnavailableServerExchange(t).VerifyBlockTrade(t.Context(), mockVerifyBlockTradeRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "VerifyBlockTrade should return the request failure")
}

func TestDecidePendingBlockTrade(t *testing.T) {
	t.Parallel()
	pending := &BlockTradeApprovalRequest{Timestamp: time.UnixMilli(1711468813551), Nonce: "bt-qkpw3m", Role: BlockTradeRoleMaker}
	err := e.decidePendingBlockTrade(t.Context(), nil, "private/approve_block_trade", false)
	require.ErrorIs(t, err, common.ErrNilPointer, "decidePendingBlockTrade must reject a nil request")
	err = e.decidePendingBlockTrade(t.Context(), &BlockTradeApprovalRequest{Nonce: pending.Nonce, Role: pending.Role}, "private/approve_block_trade", false)
	require.ErrorIs(t, err, errTimestampRequired, "decidePendingBlockTrade must reject a block trade without its timestamp")
	for _, method := range []string{"private/approve_block_trade", "private/reject_block_trade"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sentMethod, sentParams string
			ex := newWrapperServerExchange(t, func(m string, params json.RawMessage) string {
				mu.Lock()
				sentMethod, sentParams = m, string(params)
				mu.Unlock()
				return `{"jsonrpc":"2.0","result":"ok"}`
			})
			require.NoErrorf(t, ex.decidePendingBlockTrade(t.Context(), pending, method, false), "decidePendingBlockTrade must not error for %s", method)
			mu.Lock()
			defer mu.Unlock()
			assert.Equalf(t, method, sentMethod, "decidePendingBlockTrade should send the method given, %s", method)
			assert.JSONEqf(t, `{"timestamp":1711468813551,"nonce":"bt-qkpw3m","role":"maker"}`, sentParams, "decidePendingBlockTrade should send the block trade's timestamp in Unix milliseconds for %s", method)
		})
	}
	err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":"failed"}`).decidePendingBlockTrade(t.Context(), pending, "private/approve_block_trade", false)
	assert.ErrorIs(t, err, errUnexpectedResult, "decidePendingBlockTrade should reject a result other than ok")
	err = newUnavailableServerExchange(t).decidePendingBlockTrade(t.Context(), pending, "private/reject_block_trade", false)
	assert.ErrorIs(t, err, request.ErrBadStatus, "decidePendingBlockTrade should return the request failure")
}

func TestValidateBlockTradeKey(t *testing.T) {
	t.Parallel()
	timestamp := time.UnixMilli(1711468813551)
	for _, tc := range []struct {
		name      string
		timestamp time.Time
		nonce     string
		role      string
		err       error
	}{
		{name: "maker", timestamp: timestamp, nonce: "bt-468nha", role: BlockTradeRoleMaker},
		{name: "taker", timestamp: timestamp, nonce: "bt-468nha", role: BlockTradeRoleTaker},
		{name: "empty timestamp", nonce: "bt-468nha", role: BlockTradeRoleMaker, err: errTimestampRequired},
		{name: "empty nonce", timestamp: timestamp, role: BlockTradeRoleMaker, err: errBlockTradeNonceRequired},
		{name: "empty role", timestamp: timestamp, nonce: "bt-468nha", err: errInvalidBlockTradeRole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateBlockTradeKey(tc.timestamp, tc.nonce, tc.role), tc.err, "validateBlockTradeKey should return the expected error for %s", tc.name)
		})
	}
}

func TestValidateBlockTradeRole(t *testing.T) {
	t.Parallel()
	for _, role := range []string{BlockTradeRoleMaker, BlockTradeRoleTaker} {
		t.Run(subtestName(role), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateBlockTradeRole(role), "validateBlockTradeRole should accept role %q", role)
		})
	}
	for _, role := range []string{"", "Maker", "any"} {
		t.Run(subtestName(role), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateBlockTradeRole(role), errInvalidBlockTradeRole, "validateBlockTradeRole should reject role %q", role)
		})
	}
}

func TestValidateBlockTradeLegs(t *testing.T) {
	t.Parallel()
	assert.NoError(t, validateBlockTradeLegs(mockBlockTradeLegs()), "validateBlockTradeLegs should accept Deribit's documented legs")
	assert.ErrorIs(t, validateBlockTradeLegs(nil), errBlockTradeLegsRequired, "validateBlockTradeLegs should reject a block trade without legs")
	for _, tc := range []struct {
		name string
		leg  BlockTradeLeg
		err  error
	}{
		{name: "empty instrument", leg: BlockTradeLeg{Direction: DirectionBuy, Price: 0.0707, Amount: 1.2}, err: errInstrumentNameRequired},
		{name: "empty direction", leg: BlockTradeLeg{InstrumentName: "BTC-9AUG19-10250-P", Price: 0.0707, Amount: 1.2}, err: errInvalidDirection},
		{name: "capitalised direction", leg: BlockTradeLeg{InstrumentName: "BTC-9AUG19-10250-P", Direction: "Buy", Price: 0.0707, Amount: 1.2}, err: errInvalidDirection},
		{name: "undocumented direction", leg: BlockTradeLeg{InstrumentName: "BTC-9AUG19-10250-P", Direction: "long", Price: 0.0707, Amount: 1.2}, err: errInvalidDirection},
		{name: "zero amount", leg: BlockTradeLeg{InstrumentName: "BTC-9AUG19-10250-P", Direction: DirectionBuy, Price: 0.0707}, err: errInvalidAmount},
		{name: "negative amount", leg: BlockTradeLeg{InstrumentName: "BTC-9AUG19-10250-P", Direction: DirectionSell, Price: 0.0707, Amount: -1.2}, err: errInvalidAmount},
		{name: "combo at a price below zero", leg: BlockTradeLeg{InstrumentName: "BTC-FS-25DEC26_PERP", Direction: DirectionBuy, Price: -2.5, Amount: 1000}},
		{name: "negative amount at a price below zero", leg: BlockTradeLeg{InstrumentName: "BTC-FS-25DEC26_PERP", Direction: DirectionBuy, Price: -2.5, Amount: -1000}, err: errInvalidAmount},
		{name: "negative amount above minus one", leg: BlockTradeLeg{InstrumentName: "BTC-9AUG19-10250-P", Direction: DirectionSell, Price: 0.0707, Amount: -0.1}, err: errInvalidAmount},
		{name: "amount below one", leg: BlockTradeLeg{InstrumentName: "BTC-9AUG19-10250-P", Direction: DirectionSell, Price: 0.0707, Amount: 0.1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			legs := []BlockTradeLeg{mockBlockTradeLegs()[0], tc.leg}
			assert.ErrorIsf(t, validateBlockTradeLegs(legs), tc.err, "validateBlockTradeLegs should return the expected error for a second leg with %s", tc.name)
		})
		t.Run(tc.name+" in the first leg", func(t *testing.T) {
			t.Parallel()
			legs := []BlockTradeLeg{tc.leg, mockBlockTradeLegs()[0]}
			assert.ErrorIsf(t, validateBlockTradeLegs(legs), tc.err, "validateBlockTradeLegs should return the expected error for a first leg with %s", tc.name)
		})
		t.Run(tc.name+" in a leg after a buy, a sell below zero and a sell at zero", func(t *testing.T) {
			t.Parallel()
			legs := []BlockTradeLeg{mockBlockTradeLegs()[0], {InstrumentName: "BTC-FS-25DEC26_PERP", Direction: DirectionSell, Price: -2.5, Amount: 1000}, {InstrumentName: "BTC-FS-25DEC26_PERP", Direction: DirectionSell, Amount: 1000}, tc.leg}
			assert.ErrorIsf(t, validateBlockTradeLegs(legs), tc.err, "validateBlockTradeLegs should return the expected error for a fourth leg with %s", tc.name)
		})
	}
}
