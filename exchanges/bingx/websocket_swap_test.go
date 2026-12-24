package bingx

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestWebsocketHandleSwapData(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	enableTestTradeFeed(ex)
	conn := &testWebsocketConnection{}
	state, _ := trackTestConnection(t, ex, conn, false)
	require.NoError(t, ex.wsClaimBook(conn, state.generation, testOrderbookSubscription(testSwapPair, asset.USDTMarginedFutures, 5)), "wsClaimBook must not error")
	testexch.FixtureToDataHandler(t, "testdata/wsSwap.jsonl", func(ctx context.Context, frame []byte) error {
		return ex.wsHandleSwapData(ctx, conn, frame)
	})
	counts := make(map[string]int)
	for _, p := range websocketPayloads(ex) {
		switch p.(type) {
		case []trade.Data:
			counts["trades"]++
		case kline.Item:
			counts["candles"]++
		case *orderbook.Depth:
			counts["books"]++
		case *ticker.Price:
			counts["tickers"]++
		case *WebsocketSwapLastPrice:
			counts["last prices"]++
		case *WebsocketMarkPrice:
			counts["mark prices"]++
		case *WebsocketSwapBookTicker:
			counts["book tickers"]++
		default:
			assert.Failf(t, "unexpected payload", "%T relayed", p)
		}
	}
	assert.Equal(t, map[string]int{"trades": 2, "candles": 2, "books": 1, "tickers": 1, "last prices": 1, "mark prices": 1, "book tickers": 1}, counts, "every fixture frame should be relayed, the books of the stream the connection feeds")

	require.NoError(t, ex.wsHandleSwapData(t.Context(), conn, []byte(websocketSwapPing)), "a heartbeat must be answered")
	assert.Equal(t, []testWebsocketMessage{{limit: websocketHeartbeatRate, message: websocketSwapPong}}, conn.messages(), "the heartbeat should be answered")
	for _, tc := range []struct {
		name, frame string
		err         error
	}{
		{"error without an id", `{"code":80015,"msg":"dataType not support","dataType":"","data":null}`, errWebsocketErrorMessage},
		{"incremental depth", `{"code":0,"dataType":"BTC-USDT@incrDepth","data":{"action":"all"}}`, errWebsocketUnhandledMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, ex.wsHandleSwapData(t.Context(), conn, []byte(tc.frame)), tc.err, "wsHandleSwapData should return the expected error for %s", tc.name)
		})
	}
}

func TestWebsocketProcessSwapTrades(t *testing.T) {
	t.Parallel()
	data := fixtureData(t, "testdata/wsSwap.jsonl", "@trade")
	ex := newWebsocketTestExchange(t)
	require.NoError(t, ex.wsProcessSwapTrades(data), "wsProcessSwapTrades must not error without a trade feed")
	assert.Empty(t, websocketPayloads(ex), "trades should not be relayed without a trade feed")

	enableTestTradeFeed(ex)
	require.NoError(t, ex.wsProcessSwapTrades(data), "wsProcessSwapTrades must not error")
	exp := []trade.Data{{
		TID:          "759060171",
		Exchange:     ex.Name,
		CurrencyPair: testSwapPair,
		AssetType:    asset.USDTMarginedFutures,
		Side:         order.Sell,
		Price:        73657.5,
		Amount:       0.0006,
		Timestamp:    time.UnixMilli(1794390762865),
	}}
	assert.Equal(t, exp, waitForWebsocketPayload[[]trade.Data](t, ex, nil), "the trades should be relayed")

	mixed := []byte(`[{"t":"1","q":"1","p":"1","T":1794390762865,"m":false,"s":"ETH-USDT"},{"t":"2","q":"2","p":"2","T":1794390762866,"m":"false","s":"BTC-USDT"}]`)
	require.NoError(t, ex.wsProcessSwapTrades(mixed), "wsProcessSwapTrades must not error")
	got := waitForWebsocketPayload[[]trade.Data](t, ex, nil)
	require.Len(t, got, 1, "only the enabled pair's trade must be relayed")
	assert.Equal(t, "2", got[0].TID, "the enabled pair's trade should be relayed, its buyer flag decoded from a string")
	assert.Equal(t, order.Buy, got[0].Side, "a buyer that was the taker should make a buy")
	assert.ErrorIs(t, ex.wsProcessSwapTrades([]byte(`[{"s":"DOGE-USDT"}]`)), currency.ErrPairNotFound, "wsProcessSwapTrades should error for an unknown pair")
	assert.Error(t, ex.wsProcessSwapTrades([]byte(`{"t":"1"}`)), "wsProcessSwapTrades should error for a push that is not an array")

	t.Run("USDC-settled trade", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		enableTestTradeFeed(ex)
		require.NoError(t, ex.wsProcessSwapTrades([]byte(`[{"t":"3","q":"3","p":"3","T":1794390762867,"m":true,"s":"BTC-USDC"}]`)), "wsProcessSwapTrades must not error")
		got := waitForWebsocketPayload[[]trade.Data](t, ex, nil)
		require.Len(t, got, 1, "the USDC-settled trade must be relayed")
		assert.Equal(t, testUSDCMarginedPair, got[0].CurrencyPair, "the USDC-settled trade should be relayed for its pair")
		assert.Equal(t, asset.USDCMarginedFutures, got[0].AssetType, "a USDC-settled trade should be relayed as USDC-M")
	})
}

func TestWebsocketProcessSwapTicker(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	require.NoError(t, ex.wsProcessSwapTicker(t.Context(), fixtureData(t, "testdata/wsSwap.jsonl", "@ticker")), "wsProcessSwapTicker must not error")
	exp := &ticker.Price{
		Last:                73657.5,
		LastSize:            0.0002,
		High:                74813.4,
		Low:                 72705.9,
		Bid:                 73657.5,
		BidSize:             11.9156,
		Ask:                 73665.1,
		AskSize:             49.4739,
		BaseVolume:          15427.51,
		QuoteVolume:         1136169848.16,
		Open:                73670,
		PercentChange24Hour: -0.02,
		Pair:                testSwapPair,
		ExchangeName:        ex.Name,
		AssetType:           asset.USDTMarginedFutures,
		LastUpdated:         time.UnixMilli(1794390763663),
	}
	assert.Equal(t, exp, waitForWebsocketPayload[*ticker.Price](t, ex, nil), "the ticker should be relayed")
	_, err := ticker.GetTicker(ex.Name, testSwapPair, asset.USDTMarginedFutures)
	assert.NoError(t, err, "the ticker should be stored")

	require.NoError(t, ex.wsProcessSwapTicker(t.Context(), []byte(`{"s":"ETH-USDT","c":"1"}`)), "wsProcessSwapTicker must not error for a disabled pair")
	assert.Empty(t, websocketPayloads(ex), "a disabled pair's ticker should not be relayed")
	assert.Error(t, ex.wsProcessSwapTicker(t.Context(), []byte(`{"c":true}`)), "wsProcessSwapTicker should error for a ticker that does not decode")

	t.Run("USDC-settled ticker", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		require.NoError(t, ex.wsProcessSwapTicker(t.Context(), []byte(`{"E":1794390763664,"s":"BTC-USDC","c":"45000"}`)), "wsProcessSwapTicker must not error")
		usdc := waitForWebsocketPayload[*ticker.Price](t, ex, nil)
		assert.Equal(t, testUSDCMarginedPair, usdc.Pair, "the USDC-settled ticker should be relayed for its pair")
		assert.Equal(t, asset.USDCMarginedFutures, usdc.AssetType, "a USDC-settled ticker should be relayed as USDC-M")
		_, err := ticker.GetTicker(ex.Name, testUSDCMarginedPair, asset.USDCMarginedFutures)
		assert.NoError(t, err, "the USDC-settled ticker should be stored as USDC-M")
	})
}

func TestWebsocketProcessSwapKlines(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	require.NoError(t, ex.wsProcessSwapKlines(t.Context(), "BTC-USDT", "1m", fixtureData(t, "testdata/wsSwap.jsonl", "@kline_1m")), "wsProcessSwapKlines must not error")
	exp := kline.Item{
		Exchange: ex.Name,
		Pair:     testSwapPair,
		Asset:    asset.USDTMarginedFutures,
		Interval: kline.OneMin,
		Candles: []kline.Candle{{
			Time:   time.UnixMilli(1794390720000),
			Open:   73675.6,
			High:   73680.3,
			Low:    73657.5,
			Close:  73657.5,
			Volume: 2.1246,
		}},
	}
	assert.Equal(t, exp, waitForWebsocketPayload[kline.Item](t, ex, nil), "a candle received after its end should be relayed complete")

	require.NoError(t, ex.wsProcessSwapKlines(t.Context(), "BTC-USDT", "1m", []byte(`[]`)), "wsProcessSwapKlines must not error for an empty push")
	require.NoError(t, ex.wsProcessSwapKlines(t.Context(), "ETH-USDT", "1m", nil), "wsProcessSwapKlines must not error for a disabled pair")
	assert.Empty(t, websocketPayloads(ex), "an empty push or a disabled pair should relay nothing")
	assert.ErrorIs(t, ex.wsProcessSwapKlines(t.Context(), "BTC-USDT", "1min", nil), kline.ErrInvalidInterval, "wsProcessSwapKlines should reject another product's interval")
	assert.Error(t, ex.wsProcessSwapKlines(t.Context(), "BTC-USDT", "1m", []byte(`{}`)), "wsProcessSwapKlines should error for a push that is not an array")

	t.Run("candle received before its end", func(t *testing.T) {
		t.Parallel()
		// The hour cannot turn on a bubble's clock between the candle's making and its receipt
		synctest.Test(t, func(t *testing.T) {
			opened := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			time.Sleep(time.Until(opened.Add(30 * time.Minute)))
			ex := newWebsocketTestExchange(t)
			open := []byte(`[{"c":"1","o":"1","h":"1","l":"1","v":"1","T":` + strconv.FormatInt(opened.UnixMilli(), 10) + `}]`)
			require.NoError(t, ex.wsProcessSwapKlines(t.Context(), "BTC-USDT", "1h", open), "wsProcessSwapKlines must not error")
			assert.Equal(t, kline.PartialCandle, waitForWebsocketPayload[kline.Item](t, ex, nil).Candles[0].ValidationIssues, "a candle received before its end should be partial")
			assert.Empty(t, websocketPayloads(ex), "the partial candle should be relayed once")
		})
	})

	t.Run("USDC-settled candle", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		require.NoError(t, ex.wsProcessSwapKlines(t.Context(), "BTC-USDC", "1m", []byte(`[{"c":"2","o":"1","h":"3","l":"1","v":"4","T":1794390720000}]`)), "wsProcessSwapKlines must not error")
		usdc := waitForWebsocketPayload[kline.Item](t, ex, nil)
		assert.Equal(t, testUSDCMarginedPair, usdc.Pair, "the USDC-settled candle should be relayed for its pair")
		assert.Equal(t, asset.USDCMarginedFutures, usdc.Asset, "a USDC-settled candle should be relayed as USDC-M")
	})
}

func TestWebsocketProcessSwapOrderbook(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	conn := &testWebsocketConnection{}
	state, _ := trackTestConnection(t, ex, conn, false)
	require.NoError(t, ex.wsClaimBook(conn, state.generation, testOrderbookSubscription(testSwapPair, asset.USDTMarginedFutures, 5)), "wsClaimBook must not error")
	frame := fixtureLine(t, "testdata/wsSwap.jsonl", "@depth5")
	data, _, _, err := jsonparser.Get(frame, "data")
	require.NoError(t, err, "the push must have data")
	require.NoError(t, ex.wsProcessSwapOrderbook(t.Context(), conn, "BTC-USDT@depth5", frame, data), "wsProcessSwapOrderbook must not error")
	book, err := ex.Websocket.Orderbook.GetOrderbook(testSwapPair, asset.USDTMarginedFutures)
	require.NoError(t, err, "the push must load the book")
	assert.Equal(t, orderbook.Levels{{Price: 73657.5, Amount: 4.6893}, {Price: 73657.4, Amount: 0.0239}, {Price: 73656.9, Amount: 0.0127}, {Price: 73656.7, Amount: 0.0134}, {Price: 73656.2, Amount: 0.7782}}, book.Bids, "the bids should be loaded highest first")
	assert.Equal(t, orderbook.Levels{{Price: 73657.6, Amount: 48.512}, {Price: 73657.9, Amount: 0.2912}, {Price: 73658, Amount: 0.0063}, {Price: 73658.3, Amount: 0.9777}, {Price: 73658.8, Amount: 0.0095}}, book.Asks, "the asks should be loaded lowest first")
	assert.Equal(t, time.UnixMilli(1794390762775), book.LastUpdated, "the book should be dated by ts")

	replacement := []byte(`{"code":0,"dataType":"BTC-USDT@depth5","ts":1794390763276,"data":{"bids":[["73657.5","9.4073"]],"asks":[["73657.6","61.0548"]]}}`)
	data, _, _, err = jsonparser.Get(replacement, "data")
	require.NoError(t, err, "the push must have data")
	require.NoError(t, ex.wsProcessSwapOrderbook(t.Context(), conn, "BTC-USDT@depth5", replacement, data), "wsProcessSwapOrderbook must not error")
	book, err = ex.Websocket.Orderbook.GetOrderbook(testSwapPair, asset.USDTMarginedFutures)
	require.NoError(t, err, "the push must load the book")
	assert.Equal(t, orderbook.Levels{{Price: 73657.5, Amount: 9.4073}}, book.Bids, "a push should replace the book's bids")
	assert.Equal(t, orderbook.Levels{{Price: 73657.6, Amount: 61.0548}}, book.Asks, "a push should replace the book's asks")

	require.NoError(t, ex.wsProcessSwapOrderbook(t.Context(), conn, "ETH-USDT@depth5", nil, nil), "wsProcessSwapOrderbook must not error for a disabled pair")
	assert.Error(t, ex.wsProcessSwapOrderbook(t.Context(), conn, "BTC-USDT@depth5", nil, []byte(`{"bids":"x"}`)), "wsProcessSwapOrderbook should error for a push that does not decode")

	t.Run("USDC-settled book", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := &testWebsocketConnection{}
		state, _ := trackTestConnection(t, ex, conn, false)
		require.NoError(t, ex.wsClaimBook(conn, state.generation, testOrderbookSubscription(testUSDCMarginedPair, asset.USDCMarginedFutures, 5)), "wsClaimBook must not error")
		frame := []byte(`{"code":0,"dataType":"BTC-USDC@depth5","ts":1794390763277,"data":{"bids":[["45000","1"]],"asks":[["45001","2"]]}}`)
		data, _, _, err := jsonparser.Get(frame, "data")
		require.NoError(t, err, "the push must have data")
		require.NoError(t, ex.wsProcessSwapOrderbook(t.Context(), conn, "BTC-USDC@depth5", frame, data), "wsProcessSwapOrderbook must not error")
		book, err := ex.Websocket.Orderbook.GetOrderbook(testUSDCMarginedPair, asset.USDCMarginedFutures)
		require.NoError(t, err, "the USDC-settled push must load the USDC-M book")
		assert.Equal(t, orderbook.Levels{{Price: 45000, Amount: 1}}, book.Bids, "the USDC-settled push should load the USDC-M book's bids")
	})
}

func TestWebsocketHandleSwapAccountData(t *testing.T) {
	t.Parallel()
	server := newTestListenKeyServer(t)
	ex := newWebsocketTestExchange(t, testWebsocketAuthenticated)
	testRESTEndpoints(t, ex, server.URL)
	conn := &testWebsocketConnection{}
	trackTestConnection(t, ex, conn, false)
	testexch.FixtureToDataHandler(t, "testdata/wsSwapAccount.jsonl", func(ctx context.Context, frame []byte) error {
		return ex.wsHandleSwapAccountData(ctx, conn, frame)
	})
	payloads := websocketPayloads(ex)
	require.Len(t, payloads, 3, "each documented event but the fill must be relayed")
	assert.IsType(t, []WebsocketPerpetualBalance{}, payloads[0], "the account event's balances should be relayed as reported")
	testWaitBackground(t, ex)
	assert.Equal(t, 1, server.balanceRequestCount("/openApi/swap/v3/user/balance"), "the account event should refresh the balances over REST")
	assert.IsType(t, []futures.Position{}, payloads[1], "the account event's positions should be relayed")
	assert.IsType(t, &WebsocketPerpetualConfigUpdate{}, payloads[2], "the configuration event should be relayed as it is")
}

func TestWebsocketHandlePerpetualAccountData(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t, testWebsocketAuthenticated)
	conn := &testWebsocketConnection{}
	_, session := trackTestConnection(t, ex, conn, false)
	enveloped := []byte(`{"code":0,"dataType":"ORDER_TRADE_UPDATE","data":{"e":"ORDER_TRADE_UPDATE","E":1758608899350,"o":{"s":"BTC-USD","i":9,"S":"BUY","o":"LIMIT","q":"1","p":"1","x":"NEW","X":"NEW"}}}`)
	require.NoError(t, ex.wsHandlePerpetualAccountData(t.Context(), conn, enveloped, asset.CoinMarginedFutures), "an enveloped order event must be handled")
	d := waitForWebsocketPayload[*order.Detail](t, ex, nil)
	assert.Equal(t, "9", d.OrderID, "the enveloped order event should be relayed")
	assert.Equal(t, asset.CoinMarginedFutures, d.AssetType, "the order should be of the connection's asset")

	t.Run("snapshot on connecting", func(t *testing.T) {
		t.Parallel()
		opened := newWebsocketTestExchange(t)
		require.NoError(t, opened.wsHandlePerpetualAccountData(t.Context(), &testWebsocketConnection{}, []byte(`{"e":"SNAPSHOT","E":1758608899350}`), asset.USDTMarginedFutures), "the snapshot must not be reported as unhandled")
		assert.Empty(t, websocketPayloads(opened), "the snapshot should not be relayed")
	})

	require.NoError(t, ex.wsHandlePerpetualAccountData(t.Context(), conn, []byte(`{"ping":"a","time":"b"}`), asset.CoinMarginedFutures), "a heartbeat must be answered")
	assert.Len(t, conn.messages(), 1, "the heartbeat should be answered")
	require.NoError(t, ex.wsHandlePerpetualAccountData(t.Context(), conn, []byte(`{"e":"listenKeyExpired","E":1794390762862}`), asset.USDTMarginedFutures), "an expired key must be handled")
	ex.wsState.mu.Lock()
	assert.Equal(t, session.token(), ex.wsState.recovering, "an expired key should reconnect the session")
	ex.wsState.mu.Unlock()
	testWaitBackground(t, ex)
	assert.ErrorIs(t, ex.wsHandlePerpetualAccountData(t.Context(), conn, []byte(`{"e":"MARGIN_CALL"}`), asset.USDTMarginedFutures), errWebsocketUnhandledEvent, "an unknown event should be reported")
	assert.ErrorIs(t, ex.wsHandlePerpetualAccountData(t.Context(), conn, []byte(`{"code":100400,"msg":"bad"}`), asset.USDTMarginedFutures), errWebsocketErrorMessage, "an error frame should be reported")

	t.Run("order filled by two trades", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, symbol, feeAsset string
			product, a             asset.Item
			// sequence is the order the frames below arrive in
			sequence []int
			cost     float64
		}{
			{"USDT-M", "BTC-USDT", "USDT", asset.USDTMarginedFutures, asset.USDTMarginedFutures, []int{0, 1, 2, 3, 4}, 298.5},
			{"USDT-M, fills first", "BTC-USDT", "USDT", asset.USDTMarginedFutures, asset.USDTMarginedFutures, []int{0, 2, 1, 4, 3}, 298.5},
			{"USDC-M", "BTC-USDC", "USDC", asset.USDTMarginedFutures, asset.USDCMarginedFutures, []int{0, 1, 2, 3, 4}, 298.5},
			{"USDC-M, fills first", "BTC-USDC", "USDC", asset.USDTMarginedFutures, asset.USDCMarginedFutures, []int{0, 2, 1, 4, 3}, 298.5},
			// BingX documents no separate fill event for coin-M, whose cost needs the contract's size
			{"coin-M", "BTC-USD", "BTC", asset.CoinMarginedFutures, asset.CoinMarginedFutures, []int{0, 1, 3}, 0},
			{"coin-M, with USDT-M's fill events", "BTC-USD", "BTC", asset.CoinMarginedFutures, asset.CoinMarginedFutures, []int{0, 1, 2, 3, 4}, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketTestExchange(t)
				conn := &testWebsocketConnection{}
				trackTestConnection(t, ex, conn, false)
				frame := func(event, execution, status, executed, average, fee, tradeID string) string {
					return `{"e":"` + event + `","E":1758608899350,"T":1758608899316,"o":{"s":"` + tc.symbol + `","i":42,"S":"BUY","o":"LIMIT","q":"3","p":"100","ap":"` + average + `","x":"` + execution + `","X":"` + status + `","N":"` + tc.feeAsset + `","n":"` + fee + `","T":1758608899316,"z":"` + executed + `","td":` + tradeID + `}}`
				}
				// The order's events report it so far; each fill's own event reports that fill alone, always as FILLED
				frames := []string{
					frame("ORDER_TRADE_UPDATE", "NEW", "NEW", "0", "0", "0", "0"),
					frame("ORDER_TRADE_UPDATE", "TRADE", "PARTIALLY_FILLED", "1", "98.5", "-0.04925", "0"),
					frame("TRADE_UPDATE", "TRADE", "FILLED", "1", "98.5", "-0.04925", "7"),
					frame("ORDER_TRADE_UPDATE", "TRADE", "FILLED", "3", "99.5", "-0.14925", "0"),
					frame("TRADE_UPDATE", "TRADE", "FILLED", "2", "100", "-0.1", "8"),
				}
				for _, i := range tc.sequence {
					require.NoErrorf(t, ex.wsHandlePerpetualAccountData(t.Context(), conn, []byte(frames[i]), tc.product), "wsHandlePerpetualAccountData must not error for %s", frames[i])
				}
				stored := &order.Detail{Exchange: ex.Name, OrderID: "42", AssetType: tc.a, Amount: 3, Status: order.New}
				payloads := websocketPayloads(ex)
				statuses, fees := make([]order.Status, 0, len(payloads)), make([]float64, 0, len(payloads))
				for _, p := range payloads {
					d, ok := p.(*order.Detail)
					require.Truef(t, ok, "only order details must be relayed, not %T", p)
					require.NoError(t, stored.UpdateOrderFromDetail(d), "UpdateOrderFromDetail must not error")
					statuses, fees = append(statuses, stored.Status), append(fees, d.Fee)
				}
				assert.Equal(t, []order.Status{order.New, order.PartiallyFilled, order.Filled}, statuses, "the stored order should go from new to partly filled to filled")
				assert.Equal(t, []float64{0, 0.04925, 0.14925}, fees, "each order event should carry the order's fee so far")
				assert.Equal(t, 3.0, stored.ExecutedAmount, "the stored order should hold the quantity of both fills")
				assert.Equal(t, 99.5, stored.AverageExecutedPrice, "the stored order should hold the average price of both fills")
				assert.Equal(t, tc.cost, stored.Cost, "the stored order should hold the cost of both fills, or none for coin-M")
				assert.Equal(t, 0.14925, stored.Fee, "the stored order should hold the fee of both fills")
				assert.Equal(t, tc.feeAsset, stored.FeeAsset.String(), "the stored order should hold the currency of its fee")
			})
		}
	})

	t.Run("order first seen as it ends", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			execution, reported, quantity, commission string
			status                                    order.Status
			fee                                       float64
		}{
			{"CANCELED", "CANCELED", "3", "-0.04925", order.Cancelled, 0.04925},
			{"EXPIRED", "EXPIRED", "3", "-0.04925", order.Expired, 0.04925},
			{"CALCULATED", "FILLED", "1", "-0.04925", order.Filled, 0.04925},
			// A rebate
			{"TRADE", "FILLED", "1", "0.02", order.Filled, -0.02},
		} {
			t.Run(tc.execution, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketTestExchange(t)
				conn := &testWebsocketConnection{}
				trackTestConnection(t, ex, conn, false)
				frame := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1758608899350,"o":{"s":"BTC-USDT","i":42,"S":"BUY","o":"LIMIT","q":"` + tc.quantity + `","p":"100","ap":"98.5","x":"` + tc.execution + `","X":"` + tc.reported + `","N":"USDT","n":"` + tc.commission + `","T":1758608899316,"z":"1"}}`)
				require.NoError(t, ex.wsHandlePerpetualAccountData(t.Context(), conn, frame, asset.USDTMarginedFutures), "wsHandlePerpetualAccountData must not error")
				d := waitForWebsocketPayload[*order.Detail](t, ex, nil)
				assert.Equal(t, tc.status, d.Status, "the event should give the order's status")
				assert.Equal(t, 1.0, d.ExecutedAmount, "the event should give what the order has filled")
				assert.Equal(t, tc.fee, d.Fee, "the event should give the fee charged as positive and a rebate as negative")
			})
		}
	})
}

func TestWebsocketProcessPerpetualOrderUpdate(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	require.NoError(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), asset.USDTMarginedFutures, []byte(`{"e":"ORDER_TRADE_UPDATE","E":1758608899350,"T":1758608899316,"o":{"s":"BTC-USDT","c":"","i":1970374651259388000,"S":"SELL","o":"MARKET","q":"0.00100000","p":"112848.10000000","sp":"0.00000000","ap":"112848.10000000","x":"TRADE","X":"FILLED","N":"USDT","n":"-0.05642405","T":1758608899316,"wt":"","ps":"SHORT","rp":"0.00000000","z":"0.00100000","sg":"false","ti":0,"ro":false,"td":0,"tv":"112.8"}}`)), "wsProcessPerpetualOrderUpdate must not error")
	exp := &order.Detail{
		Price:                112848.1,
		Amount:               0.001,
		AverageExecutedPrice: 112848.1,
		ExecutedAmount:       0.001,
		Cost:                 112.8481,
		Fee:                  0.05642405,
		FeeAsset:             currency.USDT,
		Exchange:             ex.Name,
		OrderID:              "1970374651259388000",
		Type:                 order.Market,
		Side:                 order.Sell,
		Status:               order.Filled,
		AssetType:            asset.USDTMarginedFutures,
		Date:                 time.UnixMilli(1758608899316),
		LastUpdated:          time.UnixMilli(1758608899316),
		Pair:                 testSwapPair,
	}
	assert.Equal(t, exp, waitForWebsocketPayload[*order.Detail](t, ex, nil), "the USDT-M order event should be relayed as an order detail")

	require.NoError(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), asset.CoinMarginedFutures, fixtureLine(t, "testdata/wsCoinMarginedAccount.jsonl", "ORDER_TRADE_UPDATE")), "wsProcessPerpetualOrderUpdate must not error")
	exp = &order.Detail{
		Price:                3.436799,
		Amount:               10,
		AverageExecutedPrice: 3.4367,
		ExecutedAmount:       10,
		Fee:                  0.00145488,
		FeeAsset:             currency.USD,
		Exchange:             ex.Name,
		OrderID:              "1976541385109553200",
		Type:                 order.Market,
		Side:                 order.Sell,
		Status:               order.Filled,
		AssetType:            asset.CoinMarginedFutures,
		Date:                 time.UnixMilli(1760079163296),
		LastUpdated:          time.UnixMilli(1760079163296),
		Pair:                 currency.NewPairWithDelimiter("SUI", "USD", currency.DashDelimiter),
	}
	assert.Equal(t, exp, waitForWebsocketPayload[*order.Detail](t, ex, nil), "the coin-M order event should be relayed filled, as its executed quantity is its whole quantity, without a cost, dated by its event without a trade time")

	reduceOnly := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1758608899350,"o":{"s":"BTC-USDT","i":3,"S":"BUY","o":"STOP","q":"2","p":"10","sp":"9","x":"NEW","X":"NEW","ro":"true","n":"0"}}`)
	require.NoError(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), asset.USDTMarginedFutures, reduceOnly), "wsProcessPerpetualOrderUpdate must not error")
	got := waitForWebsocketPayload[*order.Detail](t, ex, nil)
	assert.True(t, got.ReduceOnly, "a reduce only order should be relayed as one")
	assert.Zero(t, got.Fee, "an event without a fill should carry no fee")
	assert.False(t, math.Signbit(got.Fee), "an event without a fill should not carry a negative zero fee")
	assert.InDelta(t, 2, got.RemainingAmount, 1e-9, "an order without fills should have its whole quantity remaining")
	assert.InDelta(t, 9, got.TriggerPrice, 1e-9, "the trigger price should be relayed")
	assert.InDelta(t, 10, got.Price, 1e-9, "a stop limit order's price should be relayed")
	assert.Equal(t, order.StopLimit, got.Type, "STOP should be a stop limit order")
	assert.Error(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), asset.USDTMarginedFutures, []byte(`{"o":{"sg":1}}`)), "wsProcessPerpetualOrderUpdate should error for an event that does not decode")

	for _, tc := range []struct {
		name, event string
		err         error
	}{
		{"status", `{"o":{"s":"BTC-USDT","S":"BUY","o":"LIMIT","X":"WAITING","i":1}}`, order.ErrUnsupportedStatusType},
		{"type", `{"o":{"s":"BTC-USDT","S":"BUY","o":"ICEBERG","X":"NEW","i":1}}`, order.ErrUnrecognisedOrderType},
		{"type of a planned reverse", `{"o":{"s":"BTC-USDT","S":"SELL","ps":"LONG","o":"TRIGGER_REVERSE_MARKET","X":"NEW","i":1}}`, order.ErrUnrecognisedOrderType},
		{"side", `{"o":{"s":"BTC-USDT","S":"BOTH","o":"LIMIT","X":"NEW","i":1}}`, order.ErrSideIsInvalid},
		{"symbol", `{"o":{"s":"BTCUSDT","S":"BUY","o":"LIMIT","X":"NEW","i":1}}`, errWebsocketInvalidSymbol},
	} {
		t.Run("unclassified "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			require.NoErrorf(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), asset.USDTMarginedFutures, []byte(tc.event)), "wsProcessPerpetualOrderUpdate must relay an unclassified %s", tc.name)
			classification := waitForWebsocketPayload[order.ClassificationError](t, ex, nil)
			assert.ErrorIsf(t, classification.Err, tc.err, "an unknown %s should be relayed as a classification error", tc.name)
			assert.Equal(t, "1", classification.OrderID, "the classification error should name the order")
		})
	}

	for _, product := range []struct {
		symbol string
		a      asset.Item
	}{
		{"BTC-USDT", asset.USDTMarginedFutures},
		{"BTC-USDC", asset.USDTMarginedFutures},
		{"BTC-USD", asset.CoinMarginedFutures},
	} {
		for name, fields := range map[string]string{
			"new limit":     `"o":"LIMIT","q":"2","p":"10","x":"NEW","X":"NEW"`,
			"new stop":      `"o":"STOP_MARKET","q":"2","sp":"10","x":"NEW","X":"NEW"`,
			"filled market": `"o":"MARKET","q":"2","ap":"10","z":"2","x":"TRADE","X":"FILLED"`,
		} {
			for _, tc := range hedgeOrderTests {
				t.Run("reduce only "+product.symbol+" "+name+" "+tc.name, func(t *testing.T) {
					t.Parallel()
					ex := newWebsocketTestExchange(t)
					event := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1758608899350,"o":{"s":"` + product.symbol + `","i":6,"S":"` + string(tc.side) + `","ps":"` + string(tc.positionSide) + `",` + fields + `,"ro":false}}`)
					require.NoError(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), product.a, event), "wsProcessPerpetualOrderUpdate must not error")
					got := waitForWebsocketPayload[*order.Detail](t, ex, nil)
					assert.Equalf(t, tc.closes, got.ReduceOnly, "a %s should be relayed as reduce only when it closes a position", tc.name)
				})
			}
		}
	}

	for name, positionSide := range map[string]string{"in one-way mode": "BOTH", "without a position side": ""} {
		t.Run("marked reduce only "+name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			event := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1758608899350,"o":{"s":"BTC-USDT","i":7,"S":"BUY","ps":"` + positionSide + `","o":"LIMIT","q":"2","p":"10","x":"NEW","X":"NEW","ro":true}}`)
			require.NoError(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), asset.USDTMarginedFutures, event), "wsProcessPerpetualOrderUpdate must not error")
			assert.True(t, waitForWebsocketPayload[*order.Detail](t, ex, nil).ReduceOnly, "an order marked reduce only should be relayed as one")
		})
	}

	t.Run("trailing order's price", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, symbol, orderType, fill string // fill holds the event's fill and trigger fields, if any
			trigger, average, cost        float64
		}{
			{"trailing stop", "BTC-USDT", "TRAILING_STOP_MARKET", `"x":"NEW","X":"NEW"`, 0, 0, 0},
			{"take profit or stop loss trailing order", "BTC-USDT", "TRAILING_TP_SL", `"x":"NEW","X":"NEW"`, 0, 0, 0},
			{"trailing stop filled in part", "BTC-USDT", "TRAILING_STOP_MARKET", `"sp":"110","ap":"99","z":"1","x":"TRADE","X":"PARTIALLY_FILLED","N":"USDT","n":"-0.1","T":1758608899350`, 110, 99, 99},
			{"trailing stop filled", "BTC-USDT", "TRAILING_STOP_MARKET", `"sp":"110","ap":"99","z":"2","x":"TRADE","X":"FILLED","N":"USDT","n":"-0.2","T":1758608899350`, 110, 99, 198},
			{"trailing stop cancelled", "BTC-USDT", "TRAILING_STOP_MARKET", `"x":"CANCELED","X":"CANCELED"`, 0, 0, 0},
			{"trailing stop cancelled after a part fill", "BTC-USDT", "TRAILING_STOP_MARKET", `"sp":"110","ap":"99","z":"1","x":"CANCELED","X":"CANCELED"`, 110, 99, 99},
			{"take profit or stop loss trailing order filled", "BTC-USDT", "TRAILING_TP_SL", `"sp":"110","ap":"99","z":"2","x":"TRADE","X":"FILLED","N":"USDT","n":"-0.2","T":1758608899350`, 110, 99, 198},
			{"trailing stop expired", "BTC-USDT", "TRAILING_STOP_MARKET", `"x":"EXPIRED","X":"EXPIRED"`, 0, 0, 0},
			{"trailing stop settled in USDC", "BTC-USDC", "TRAILING_STOP_MARKET", `"x":"NEW","X":"NEW"`, 0, 0, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketTestExchange(t)
				event := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1758608899350,"o":{"s":"` + tc.symbol + `","i":4,"S":"SELL","o":"` + tc.orderType + `","q":"2","p":"5",` + tc.fill + `}}`)
				require.NoErrorf(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), asset.USDTMarginedFutures, event), "wsProcessPerpetualOrderUpdate must not error for a %s", tc.name)
				got := waitForWebsocketPayload[*order.Detail](t, ex, nil)
				assert.Zerof(t, got.Price, "a %s should be relayed without a price, as its reads do", tc.name)
				assert.Equalf(t, tc.trigger, got.TriggerPrice, "a %s should be relayed with its trigger price", tc.name)
				assert.Equalf(t, tc.average, got.AverageExecutedPrice, "a %s should be relayed with its average price", tc.name)
				assert.Equalf(t, tc.cost, got.Cost, "a %s should be relayed with its cost", tc.name)
			})
		}
	})

	t.Run("average price", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, symbol, executed string
			a                      asset.Item
			exp                    float64
		}{
			{"USDT-M with nothing executed", "BTC-USDT", "0", asset.USDTMarginedFutures, 0},
			{"USDT-M partly executed", "BTC-USDT", "1", asset.USDTMarginedFutures, 9.5},
			{"USDC-M with nothing executed", "BTC-USDC", "0", asset.USDTMarginedFutures, 0},
			{"USDC-M partly executed", "BTC-USDC", "1", asset.USDTMarginedFutures, 9.5},
			{"coin-M with nothing executed", "BTC-USD", "0", asset.CoinMarginedFutures, 0},
			{"coin-M partly executed", "BTC-USD", "1", asset.CoinMarginedFutures, 9.5},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketTestExchange(t)
				execution, status := "NEW", "NEW"
				if tc.executed != "0" {
					execution, status = "TRADE", "PARTIALLY_FILLED"
				}
				event := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1758608899350,"o":{"s":"` + tc.symbol + `","i":5,"S":"SELL","o":"STOP_MARKET","q":"2","p":"0","sp":"9","ap":"9.5","z":"` + tc.executed + `","x":"` + execution + `","X":"` + status + `"}}`)
				require.NoError(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), tc.a, event), "wsProcessPerpetualOrderUpdate must not error")
				got := waitForWebsocketPayload[*order.Detail](t, ex, nil)
				assert.Equal(t, tc.exp, got.AverageExecutedPrice, "an order should be relayed with an average price only once some of it has executed")
			})
		}
	})

	for a, symbol := range map[asset.Item]string{asset.USDTMarginedFutures: "BTC-USDT", asset.USDCMarginedFutures: "BTC-USDC"} {
		t.Run(a.String()+" conditional order's statuses in the order store", func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			stored := &order.Detail{Exchange: ex.Name, OrderID: "44", AssetType: a, Amount: 2, Status: order.New}
			for _, status := range []string{"WORKING", "TRIGGERED"} {
				event := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1758608899350,"o":{"s":"` + symbol + `","i":44,"S":"SELL","o":"STOP_MARKET","q":"2","p":"0","sp":"9","z":"0","x":"NEW","X":"` + status + `"}}`)
				require.NoErrorf(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), asset.USDTMarginedFutures, event), "wsProcessPerpetualOrderUpdate must not error for a %s order", status)
				require.NoErrorf(t, stored.UpdateOrderFromDetail(waitForWebsocketPayload[*order.Detail](t, ex, nil)), "the order store must take a %s order", status)
				assert.Equalf(t, order.Open, stored.Status, "the order store should hold the order as open after a %s event", status)
			}
		})
	}

	t.Run("coin-M statuses in the order store", func(t *testing.T) {
		t.Parallel()
		event := func(execution, status, quantity, executed string) []byte {
			return []byte(`{"e":"ORDER_TRADE_UPDATE","E":1760079163296,"o":{"s":"SUI-USD","i":43,"S":"SELL","o":"LIMIT","q":"` + quantity + `","p":"3.4","ap":"3.4","x":"` + execution + `","X":"` + status + `","N":"SUI","n":"-0.001","z":"` + executed + `"}}`)
		}
		for _, tc := range []struct {
			name, orderID string
			events        [][]byte
			exp           order.Status
		}{
			{name: "the documented fill of a stored new order", orderID: "1976541385109553200", events: [][]byte{fixtureLine(t, "testdata/wsCoinMarginedAccount.jsonl", "ORDER_TRADE_UPDATE")}, exp: order.Filled},
			{name: "a part fill reporting Unknown after the order's cancellation", orderID: "43", events: [][]byte{event("CANCELED", "CANCELLED", "10", "3"), event("TRADE", "Unknown", "10", "3")}, exp: order.Cancelled},
			{name: "a part fill reporting Unknown", orderID: "43", events: [][]byte{event("TRADE", "Unknown", "10", "3")}, exp: order.New},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketTestExchange(t)
				stored := &order.Detail{Exchange: ex.Name, OrderID: tc.orderID, AssetType: asset.CoinMarginedFutures, Amount: 10, Status: order.New}
				for _, data := range tc.events {
					require.NoError(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), asset.CoinMarginedFutures, data), "wsProcessPerpetualOrderUpdate must not error")
					relayed := waitForWebsocketPayload[*order.Detail](t, ex, nil)
					require.Equal(t, tc.orderID, relayed.OrderID, "the event's order must be relayed")
					require.NoError(t, stored.UpdateOrderFromDetail(relayed), "the order store must take the relayed order")
				}
				assert.Equal(t, tc.exp, stored.Status, "the order store should hold the status the coin-M events show")
			})
		}
	})

	t.Run("assets not enabled", func(t *testing.T) {
		t.Parallel()
		orders := []struct {
			a, product             asset.Item
			pair                   currency.Pair
			orderID, clientOrderID string
		}{
			{asset.USDTMarginedFutures, asset.USDTMarginedFutures, testSwapPair, "1", ""},
			{asset.USDCMarginedFutures, asset.USDTMarginedFutures, testUSDCMarginedPair, "2", ""},
			{asset.CoinMarginedFutures, asset.CoinMarginedFutures, testCoinMarginedPair, "3", ""},
			{asset.USDTMarginedFutures, asset.USDTMarginedFutures, testSwapPair, "4", "own-4"},
			{asset.USDCMarginedFutures, asset.USDTMarginedFutures, testUSDCMarginedPair, "5", "own-5"},
			{asset.CoinMarginedFutures, asset.CoinMarginedFutures, testCoinMarginedPair, "6", "own-6"},
		}
		events := []struct {
			name, execution, status string
			executed, commission    float64
			exp                     order.Status
		}{
			{"new order", "NEW", "NEW", 0, 0, order.New},
			// X decides the order's status, even in an event x calls NEW
			{"new order filled in part", "NEW", "PARTIALLY_FILLED", 1, 0, order.PartiallyFilled},
			{"part fill", "TRADE", "PARTIALLY_FILLED", 1, -0.1, order.PartiallyFilled},
			// BingX sends a rebate as a positive commission
			{"part fill with a rebate", "TRADE", "PARTIALLY_FILLED", 1, 0.1, order.PartiallyFilled},
			{"fill", "TRADE", "FILLED", 3, -0.3, order.Filled},
			// Coin-M alone reports a fill's status as Unknown
			{"fill reported as Unknown", "TRADE", "Unknown", 3, -0.3, order.Filled},
			{"cancellation after a part fill", "CANCELED", "CANCELED", 1, -0.1, order.Cancelled},
			{"cancellation after a part fill without a fee", "CANCELED", "CANCELED", 1, 0, order.Cancelled},
			{"expiry", "EXPIRED", "EXPIRED", 0, 0, order.Expired},
			{"expiry after a part fill", "EXPIRED", "EXPIRED", 1, 0, order.Expired},
			{"calculated part fill", "CALCULATED", "PARTIALLY_FILLED", 1, -0.1, order.PartiallyFilled},
			{"calculated fill", "CALCULATED", "FILLED", 3, -0.3, order.Filled},
		}
		for _, tc := range []struct {
			name    string
			enabled []asset.Item
		}{
			{"USDT-M, USDC-M and coin-M enabled", wrapperPerpetualAssets},
			{"USDT-M enabled alone", []asset.Item{asset.USDTMarginedFutures}},
			{"USDC-M enabled alone", []asset.Item{asset.USDCMarginedFutures}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketTestExchange(t, testWebsocketAssets(tc.enabled...))
				// The events share the exchange, whose enabled assets then change, so they run in order
				checkRelayed := func(state string, enabled []asset.Item) {
					for _, ev := range events {
						t.Run(state+", "+ev.name, func(t *testing.T) {
							var exp []any
							for _, o := range orders {
								if ev.status == "Unknown" && o.a != asset.CoinMarginedFutures {
									continue
								}
								var client string
								if o.clientOrderID != "" {
									client = `"c":"` + o.clientOrderID + `",`
								}
								event := fmt.Appendf(nil, `{"e":"ORDER_TRADE_UPDATE","E":1758608899350,"o":{"s":%q,%s"i":%s,"S":"BUY","o":"LIMIT","q":"3","p":"10","ap":"9.5","z":"%v","x":%q,"X":%q,"N":"USDT","n":"%v","T":1758608899316}}`, o.pair, client, o.orderID, ev.executed, ev.execution, ev.status, ev.commission)
								require.NoErrorf(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), o.product, event), "wsProcessPerpetualOrderUpdate must not error for %s", o.a)
								if !slices.Contains(enabled, o.a) {
									continue
								}
								d := &order.Detail{
									Price:           10,
									Amount:          3,
									ExecutedAmount:  ev.executed,
									RemainingAmount: 3 - ev.executed,
									Fee:             -ev.commission,
									FeeAsset:        currency.USDT,
									Exchange:        ex.Name,
									OrderID:         o.orderID,
									ClientOrderID:   o.clientOrderID,
									Type:            order.Limit,
									Side:            order.Buy,
									Status:          ev.exp,
									AssetType:       o.a,
									Date:            time.UnixMilli(1758608899316),
									LastUpdated:     time.UnixMilli(1758608899316),
									Pair:            o.pair,
								}
								if ev.executed > 0 {
									d.AverageExecutedPrice = 9.5
								}
								if o.a != asset.CoinMarginedFutures {
									d.Cost = 9.5 * ev.executed
								}
								exp = append(exp, d)
							}
							assert.Equal(t, exp, websocketPayloads(ex), "only the order events of the assets enabled should be relayed")
						})
					}
				}
				checkRelayed("as configured", tc.enabled)
				for _, a := range wrapperPerpetualAssets {
					require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, true), "SetAssetEnabled must not error for %s", a)
				}
				checkRelayed("every asset enabled", wrapperPerpetualAssets)
				for _, a := range wrapperPerpetualAssets {
					require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
				}
				checkRelayed("every asset disabled", nil)
			})
		}
	})

	t.Run("order the data handler refuses", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.Websocket.DataHandler = stream.NewRelay(1)
		require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "full"), "Send must not error")
		event := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1758608899350,"o":{"s":"BTC-USDT","i":3,"S":"BUY","o":"LIMIT","q":"2","p":"10","x":"NEW","X":"NEW"}}`)
		assert.ErrorContains(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), asset.USDTMarginedFutures, event), "failed to relay <*order.Detail>", "wsProcessPerpetualOrderUpdate should report an order it cannot relay")
	})

	t.Run("USDC-settled order event", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		event := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1758608899360,"o":{"s":"BTC-USDC","i":4,"S":"BUY","o":"LIMIT","q":"2","p":"10","ap":"10","z":"1","x":"TRADE","X":"PARTIALLY_FILLED","n":"-0.01","N":"USDC"}}`)
		require.NoError(t, ex.wsProcessPerpetualOrderUpdate(t.Context(), asset.USDTMarginedFutures, event), "wsProcessPerpetualOrderUpdate must not error")
		got := waitForWebsocketPayload[*order.Detail](t, ex, nil)
		assert.Equal(t, asset.USDCMarginedFutures, got.AssetType, "a USDC-settled order event on the USDT-M product's connection should be relayed as USDC-M")
		assert.Equal(t, testUSDCMarginedPair, got.Pair, "the USDC-settled order event should be relayed for its pair")
		assert.InDelta(t, 10, got.Cost, 1e-9, "a USDC-M order event should carry its cost, as a USDT-M one does")
	})
}

func TestWebsocketPerpetualOrderStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		a                  asset.Item
		execution          ExecutionType
		status             string
		quantity, executed types.Number
		exp                order.Status
		err                error
	}{
		{name: "coin-M Pending", a: asset.CoinMarginedFutures, execution: ExecutionTypeNew, status: "Pending", quantity: 10, executed: 0, exp: order.Pending},
		{name: "coin-M filled", a: asset.CoinMarginedFutures, execution: ExecutionTypeTrade, status: "filled", quantity: 10, executed: 10, exp: order.Filled},
		{name: "coin-M Cancelled", a: asset.CoinMarginedFutures, execution: ExecutionTypeCancelled, status: "Cancelled", quantity: 10, executed: 3, exp: order.Cancelled},
		{name: "coin-M PARTIALLY_FILLED", a: asset.CoinMarginedFutures, execution: ExecutionTypeTrade, status: "PARTIALLY_FILLED", quantity: 10, executed: 3, exp: order.PartiallyFilled},
		{name: "coin-M Pending with no quantity", a: asset.CoinMarginedFutures, execution: ExecutionTypeTrade, status: "Pending", quantity: 0, executed: 0, exp: order.Pending},
		{name: "coin-M Unknown fill of the whole quantity", a: asset.CoinMarginedFutures, execution: ExecutionTypeTrade, status: "Unknown", quantity: 10, executed: 10, exp: order.Filled},
		{name: "coin-M UNKNOWN fill of the whole quantity", a: asset.CoinMarginedFutures, execution: ExecutionTypeTrade, status: "UNKNOWN", quantity: 10, executed: 10, exp: order.Filled},
		{name: "coin-M Unknown calculated fill of the whole quantity", a: asset.CoinMarginedFutures, execution: ExecutionTypeCalculated, status: "Unknown", quantity: 10, executed: 10, exp: order.Filled},
		{name: "coin-M Unknown part fill", a: asset.CoinMarginedFutures, execution: ExecutionTypeTrade, status: "Unknown", quantity: 10, executed: 3, exp: order.UnknownStatus},
		{name: "coin-M Unknown fill beyond the quantity", a: asset.CoinMarginedFutures, execution: ExecutionTypeTrade, status: "Unknown", quantity: 1, executed: 2, exp: order.UnknownStatus},
		{name: "coin-M Unknown fill without a quantity", a: asset.CoinMarginedFutures, execution: ExecutionTypeTrade, status: "Unknown", quantity: 0, executed: 0, exp: order.UnknownStatus},
		{name: "coin-M Unknown fill of a quantity that is not a number", a: asset.CoinMarginedFutures, execution: ExecutionTypeTrade, status: "Unknown", quantity: types.Number(math.NaN()), executed: types.Number(math.NaN()), exp: order.UnknownStatus},
		{name: "coin-M Unknown fill of an executed quantity that is not a number", a: asset.CoinMarginedFutures, execution: ExecutionTypeTrade, status: "Unknown", quantity: 10, executed: types.Number(math.NaN()), exp: order.UnknownStatus},
		{name: "coin-M Unknown new event at the whole quantity", a: asset.CoinMarginedFutures, execution: ExecutionTypeNew, status: "Unknown", quantity: 10, executed: 10, exp: order.UnknownStatus},
		{name: "coin-M Unknown cancellation at the whole quantity", a: asset.CoinMarginedFutures, execution: ExecutionTypeCancelled, status: "Unknown", quantity: 10, executed: 10, exp: order.UnknownStatus},
		{name: "coin-M TRIGGERED fill of the whole quantity", a: asset.CoinMarginedFutures, execution: ExecutionTypeTrade, status: "TRIGGERED", quantity: 10, executed: 10, exp: order.Filled},
		{name: "coin-M TRIGGERED with nothing executed", a: asset.CoinMarginedFutures, execution: ExecutionTypeNew, status: "TRIGGERED", quantity: 10, executed: 0, exp: order.UnknownStatus},
		{name: "coin-M status that cannot be converted", a: asset.CoinMarginedFutures, execution: ExecutionTypeTrade, status: "Waiting", quantity: 10, executed: 10, exp: order.UnknownStatus, err: order.ErrUnsupportedStatusType},
		{name: "USDT-M Unknown fill of the whole quantity", a: asset.USDTMarginedFutures, execution: ExecutionTypeTrade, status: "Unknown", quantity: 10, executed: 10, exp: order.UnknownStatus},
		{name: "USDT-M FILLED", a: asset.USDTMarginedFutures, execution: ExecutionTypeTrade, status: "FILLED", quantity: 10, executed: 10, exp: order.Filled},
		{name: "USDT-M Pending", a: asset.USDTMarginedFutures, execution: ExecutionTypeNew, status: "Pending", quantity: 10, executed: 0, exp: order.UnknownStatus, err: order.ErrUnsupportedStatusType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, err := wsPerpetualOrderStatus(tc.a, &WebsocketPerpetualOrder{ExecutionType: tc.execution, OrderStatus: tc.status, Quantity: tc.quantity, CumulativeFilledQuantity: tc.executed})
			require.ErrorIs(t, err, tc.err, "wsPerpetualOrderStatus must return the expected error")
			assert.Equal(t, tc.exp, status, "wsPerpetualOrderStatus should convert the event's status")
		})
	}
}

func TestWebsocketProcessPerpetualAccountUpdate(t *testing.T) {
	t.Parallel()
	server := newTestListenKeyServer(t)
	ex := newWebsocketTestExchange(t, testWebsocketAuthenticated)
	testRESTEndpoints(t, ex, server.URL)
	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	// A connection no Connector dialled has no session, so its events start no refresh
	untracked := &testWebsocketConnection{}
	require.NoError(t, ex.wsProcessPerpetualAccountUpdate(t.Context(), untracked, asset.USDTMarginedFutures, fixtureLine(t, "testdata/wsSwapAccount.jsonl", "ACCOUNT_UPDATE")), "wsProcessPerpetualAccountUpdate must not error")
	relayed := waitForWebsocketPayload[[]WebsocketPerpetualBalance](t, ex, nil)
	assert.Equal(t, []WebsocketPerpetualBalance{{Asset: currency.USDT, WalletBalance: 117.80007595, CrossWalletBalance: 95.23045595}}, relayed, "the event's balances should be relayed as it reports them")
	positions := waitForWebsocketPayload[[]futures.Position](t, ex, nil)
	exp := []futures.Position{{
		Exchange:         ex.Name,
		Asset:            asset.USDTMarginedFutures,
		Pair:             testSwapPair,
		PositionMargin:   types.Number(22.56957565).Decimal(),
		RealisedPNL:      types.Number(-0.05642405).Decimal(),
		UnrealisedPNL:    types.Number(-0.00004435).Decimal(),
		Status:           order.Open,
		OpeningPrice:     types.Number(112848.1).Decimal(),
		OpeningDirection: order.Short,
		LatestSize:       types.Number(0.001).Decimal().Abs(),
		LatestDirection:  order.Short,
		LastUpdated:      time.UnixMilli(1758608899352),
	}}
	assert.Equal(t, exp, positions, "the position should be relayed")
	_, err = ex.Accounts.GetBalance("", creds, asset.USDTMarginedFutures, currency.USDT)
	assert.ErrorIs(t, err, accounts.ErrNoBalances, "the event's wallet balance should not be stored as the available balance")

	conn := &testWebsocketConnection{}
	trackTestConnection(t, ex, conn, false)
	for _, tc := range []struct {
		a     asset.Item
		event []byte
		path  string
		code  currency.Code
		exp   accounts.Balance
	}{
		{asset.USDTMarginedFutures, fixtureLine(t, "testdata/wsSwapAccount.jsonl", "ACCOUNT_UPDATE"), "/openApi/swap/v3/user/balance", currency.USDT, accounts.Balance{Currency: currency.USDT, Total: 194.8212, Hold: 1.0602, Free: 193.7609}},
		{asset.CoinMarginedFutures, fixtureLine(t, "testdata/wsCoinMarginedAccount.jsonl", "ACCOUNT_UPDATE"), "/openApi/cswap/v1/user/balance", currency.BTC, accounts.Balance{Currency: currency.BTC, Total: 0.14438227, Hold: 0.00110845, Free: 0.14317271}},
	} {
		// The cases share ex and its server, whose balance requests are counted below, so they run in turn
		t.Run(tc.a.String(), func(t *testing.T) {
			require.NoErrorf(t, ex.wsProcessPerpetualAccountUpdate(t.Context(), conn, tc.a, tc.event), "wsProcessPerpetualAccountUpdate must not error for %s", tc.a)
			waitForWebsocketPayload[[]WebsocketPerpetualBalance](t, ex, nil)
			var stored accounts.Balance
			require.Eventuallyf(t, func() bool {
				stored, err = ex.Accounts.GetBalance("", creds, tc.a, tc.code)
				return err == nil
			}, 5*time.Second, time.Millisecond, "the %s balances must be refreshed over REST", tc.a)
			tc.exp.UpdatedAt = stored.UpdatedAt
			assert.Equalf(t, tc.exp, stored, "the %s balances should be REST's", tc.a)
			assert.Equalf(t, 1, server.balanceRequestCount(tc.path), "a %s balance event should refresh the balances once", tc.a)
		})
	}
	websocketPayloads(ex)

	require.NoError(t, ex.wsProcessPerpetualAccountUpdate(t.Context(), conn, asset.USDTMarginedFutures, []byte(`{"e":"ACCOUNT_UPDATE","a":{"B":[],"P":[{"s":"BTCUSDT","pa":"1"}]}}`)), "wsProcessPerpetualAccountUpdate must not error")
	assert.Empty(t, websocketPayloads(ex), "an event without balances, whose positions cannot be read, should relay nothing")
	assert.Error(t, ex.wsProcessPerpetualAccountUpdate(t.Context(), conn, asset.USDTMarginedFutures, []byte(`{"a":{"B":{}}}`)), "wsProcessPerpetualAccountUpdate should error for an event that does not decode")
	testWaitBackground(t, ex)
	assert.Equal(t, 1, server.balanceRequestCount("/openApi/swap/v3/user/balance"), "an event without balances should not refresh them")

	t.Run("USDC-settled balance and position on the USDT-M product", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			// enabled, when set, holds the assets enabled, which are otherwise every asset
			enabled       []asset.Item
			usdcRefreshed bool
		}{
			{"every asset enabled", nil, true},
			{"USDT-M enabled without USDC-M", []asset.Item{asset.USDTMarginedFutures}, false},
			{"USDC-M enabled without USDT-M", []asset.Item{asset.USDCMarginedFutures}, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				server := newTestListenKeyServer(t)
				configure := []func(*config.Exchange){testWebsocketAuthenticated}
				if tc.enabled != nil {
					configure = append(configure, testWebsocketAssets(tc.enabled...))
				}
				ex := newWebsocketTestExchange(t, configure...)
				testRESTEndpoints(t, ex, server.URL)
				creds, err := ex.GetCredentials(t.Context())
				require.NoError(t, err, "GetCredentials must not error")
				conn := &testWebsocketConnection{}
				ex.wsTrackConnection(conn, newTestSession(t, ex).ch, false, asset.USDTMarginedFutures, creds)
				event := []byte(`{"e":"ACCOUNT_UPDATE","E":1758608899352,"a":{"m":"ORDER","B":[{"a":"USDC","wb":"10","cw":"9","bc":"0"}],"P":[{"s":"BTC-USDC","pa":"0.002","ep":"45000","up":"0","mt":"cross","iw":"0","ps":"LONG","cr":"0"}]}}`)
				require.NoError(t, ex.wsProcessPerpetualAccountUpdate(t.Context(), conn, asset.USDTMarginedFutures, event), "wsProcessPerpetualAccountUpdate must not error")
				relayed := waitForWebsocketPayload[[]WebsocketPerpetualBalance](t, ex, nil)
				assert.Equal(t, []WebsocketPerpetualBalance{{Asset: currency.USDC, WalletBalance: 10, CrossWalletBalance: 9}}, relayed, "the event's balances should be relayed as it reports them, whichever assets are enabled")
				positions := waitForWebsocketPayload[[]futures.Position](t, ex, nil)
				require.Len(t, positions, 1, "the USDC-settled position must be relayed")
				assert.Equal(t, asset.USDCMarginedFutures, positions[0].Asset, "a USDC-settled position should be relayed as USDC-M")
				assert.Equal(t, testUSDCMarginedPair, positions[0].Pair, "the USDC-settled position should be relayed for its pair")
				testWaitBackground(t, ex)
				assert.Zero(t, ex.balances.tickets[testAccountBalanceKey(t.Context(), t, ex, asset.USDTMarginedFutures)], "a USDC balance event should leave the USDT-M balances alone")
				if !tc.usdcRefreshed {
					assert.Zero(t, server.balanceRequestCount("/openApi/swap/v3/user/balance"), "a USDC balance event should not refresh the balances while USDC-M is not enabled")
					assert.Zero(t, ex.balances.tickets[testAccountBalanceKey(t.Context(), t, ex, asset.USDCMarginedFutures)], "a USDC balance event should not refresh the USDC-M balances while USDC-M is not enabled")
					return
				}
				assert.Equal(t, 1, server.balanceRequestCount("/openApi/swap/v3/user/balance"), "a USDC balance event should refresh the balances once")
				assert.Equal(t, uint64(1), ex.balances.tickets[testAccountBalanceKey(t.Context(), t, ex, asset.USDCMarginedFutures)], "a USDC balance event should refresh the USDC-M balances")
			})
		}
	})

	t.Run("USDT- and USDC-settled balances and positions in one event", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			// enabled, when set, holds the assets enabled, which are otherwise every asset
			enabled []asset.Item
			// usdcBalance answers the USDT-M product's balance requests with testUSDTAndUSDCBalanceReply in place of the
			// documented reply, which holds no USDC balance
			usdcBalance bool
			refreshed   []asset.Item
		}{
			{"every asset enabled", nil, false, []asset.Item{asset.USDTMarginedFutures, asset.USDCMarginedFutures}},
			{"USDT-M enabled without USDC-M", []asset.Item{asset.USDTMarginedFutures}, true, []asset.Item{asset.USDTMarginedFutures}},
			{"USDC-M enabled without USDT-M", []asset.Item{asset.USDCMarginedFutures}, true, []asset.Item{asset.USDCMarginedFutures}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				server := newTestListenKeyServer(t)
				if tc.usdcBalance {
					server.replyWithUSDCBalance()
				}
				configure := []func(*config.Exchange){testWebsocketAuthenticated}
				if tc.enabled != nil {
					configure = append(configure, testWebsocketAssets(tc.enabled...))
				}
				ex := newWebsocketTestExchange(t, configure...)
				testRESTEndpoints(t, ex, server.URL)
				creds, err := ex.GetCredentials(t.Context())
				require.NoError(t, err, "GetCredentials must not error")
				storeSlashFormat(t, ex, asset.USDCMarginedFutures, currency.NewPairWithDelimiter("BTC", "USDC", "/"))
				conn := &testWebsocketConnection{}
				ex.wsTrackConnection(conn, newTestSession(t, ex).ch, false, asset.USDTMarginedFutures, creds)
				event := []byte(`{"e":"ACCOUNT_UPDATE","E":1758608899352,"a":{"m":"ORDER","B":[` +
					`{"a":"USDT","wb":"10","cw":"9","bc":"0"},{"a":"USDC","wb":"10","cw":"9","bc":"0"},{"a":"BTC","wb":"1","cw":"1","bc":"0"}],"P":[` +
					`{"s":"BTC-USDT","pa":"0.001","ep":"45000","up":"0","mt":"cross","iw":"0","ps":"LONG","cr":"0"},` +
					`{"s":"BTC-USDC","pa":"0.002","ep":"45000","up":"0","mt":"cross","iw":"0","ps":"LONG","cr":"0"}]}}`)
				require.NoError(t, ex.wsProcessPerpetualAccountUpdate(t.Context(), conn, asset.USDTMarginedFutures, event), "wsProcessPerpetualAccountUpdate must not error")
				relayed := waitForWebsocketPayload[[]WebsocketPerpetualBalance](t, ex, nil)
				assert.Equal(t, []WebsocketPerpetualBalance{
					{Asset: currency.USDT, WalletBalance: 10, CrossWalletBalance: 9},
					{Asset: currency.USDC, WalletBalance: 10, CrossWalletBalance: 9},
					{Asset: currency.BTC, WalletBalance: 1, CrossWalletBalance: 1},
				}, relayed, "the event's balances should be relayed as it reports them, whichever assets are enabled")
				positions := waitForWebsocketPayload[[]futures.Position](t, ex, nil)
				got := make([]string, len(positions))
				for i := range positions {
					got[i] = positions[i].Pair.String() + " " + positions[i].Asset.String()
				}
				assert.Equal(t, []string{"BTC-USDT usdtmarginedfutures", "BTC/USDC usdcmarginedfutures"}, got, "each position should be relayed as its symbol's asset, under the pair that asset stores")
				testWaitBackground(t, ex)
				assert.Equal(t, len(tc.refreshed), server.balanceRequestCount("/openApi/swap/v3/user/balance"), "the event should refresh the balances once for each enabled asset whose balances it changes")
				for _, swap := range []struct {
					a    asset.Item
					code currency.Code
				}{{asset.USDTMarginedFutures, currency.USDT}, {asset.USDCMarginedFutures, currency.USDC}} {
					tickets := ex.balances.tickets[testAccountBalanceKey(t.Context(), t, ex, swap.a)]
					if !slices.Contains(tc.refreshed, swap.a) {
						assert.Zerof(t, tickets, "the event should not refresh the balances of %s, which is not enabled", swap.a)
						_, err := ex.Accounts.SubAccounts(creds, swap.a)
						assert.ErrorIsf(t, err, accounts.ErrNoSubAccounts, "the event should store no balances under %s, which is not enabled", swap.a)
						continue
					}
					assert.Equalf(t, uint64(1), tickets, "the event should refresh the %s balances", swap.a)
					if !tc.usdcBalance && swap.a == asset.USDCMarginedFutures {
						continue
					}
					_, err := ex.Accounts.GetBalance("", creds, swap.a, swap.code)
					assert.NoErrorf(t, err, "the event should store REST's %s balance as %s's", swap.code, swap.a)
				}
			})
		}
	})

	t.Run("coin-M position", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t, testWebsocketAuthenticated)
		event := []byte(`{"e":"ACCOUNT_UPDATE","E":1758608899352,"a":{"m":"ORDER","B":[],"P":[{"s":"SUI-USD","pa":"1","ep":"3","up":"0","mt":"cross","iw":"0","ps":"LONG","cr":"0"}]}}`)
		require.NoError(t, ex.wsProcessPerpetualAccountUpdate(t.Context(), &testWebsocketConnection{}, asset.CoinMarginedFutures, event), "wsProcessPerpetualAccountUpdate must not error")
		positions := waitForWebsocketPayload[[]futures.Position](t, ex, nil)
		require.Len(t, positions, 1, "the coin-M position must be relayed")
		assert.Equal(t, asset.CoinMarginedFutures, positions[0].Asset, "a coin-M account event's position should be relayed as coin-M")
		assert.Equal(t, "SUI-USD", positions[0].Pair.String(), "the coin-M position should be relayed for its pair")
	})

	t.Run("balances the data handler refuses", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t, testWebsocketAuthenticated)
		ex.Websocket.DataHandler = stream.NewRelay(1)
		require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "full"), "Send must not error")
		err := ex.wsProcessPerpetualAccountUpdate(t.Context(), &testWebsocketConnection{}, asset.USDTMarginedFutures, fixtureLine(t, "testdata/wsSwapAccount.jsonl", "ACCOUNT_UPDATE"))
		assert.ErrorContains(t, err, "failed to relay <[]bingx.WebsocketPerpetualBalance>", "wsProcessPerpetualAccountUpdate should report balances it cannot relay, before its positions")
	})

	t.Run("credentials of the listen key", func(t *testing.T) {
		t.Parallel()
		server := newTestListenKeyServer(t)
		ex := newWebsocketTestExchange(t, testWebsocketAuthenticated)
		testRESTEndpoints(t, ex, server.URL)
		ex.balances.interval = time.Millisecond
		first, err := ex.GetCredentials(t.Context())
		require.NoError(t, err, "GetCredentials must not error")
		conn := &testWebsocketConnection{}
		ex.wsTrackConnection(conn, newTestSession(t, ex).ch, false, asset.USDTMarginedFutures, first)
		second := &accounts.Credentials{Key: "second-key", Secret: "second-secret"}
		ex.SetCredentials(second)
		require.NoError(t, ex.wsProcessPerpetualAccountUpdate(t.Context(), conn, asset.USDTMarginedFutures, fixtureLine(t, "testdata/wsSwapAccount.jsonl", "ACCOUNT_UPDATE")), "wsProcessPerpetualAccountUpdate must not error")
		require.Eventually(t, func() bool {
			_, err := ex.Accounts.GetBalance("", first, asset.USDTMarginedFutures, currency.USDT)
			return err == nil
		}, 5*time.Second, time.Millisecond, "the balances must be refreshed for the account the connection's listen key was created for")
		testWaitBackground(t, ex)
		assert.Equal(t, []string{first.Key}, server.requestKeys("GET /openApi/swap/v3/user/balance"), "the refresh should be requested with the credentials of the connection's listen key")
		_, err = ex.Accounts.GetBalance("", second, asset.USDTMarginedFutures, currency.USDT)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "no balances should be refreshed for the exchange's new default credentials")
	})
}

func TestWebsocketBalanceAssets(t *testing.T) {
	t.Parallel()
	balances := func(codes ...string) []WebsocketPerpetualBalance {
		b := make([]WebsocketPerpetualBalance, len(codes))
		for i, code := range codes {
			b[i].Asset = currency.NewCode(code)
		}
		return b
	}
	for _, tc := range []struct {
		name     string
		a        asset.Item
		balances []WebsocketPerpetualBalance
		exp      []asset.Item
	}{
		{"USDT-M product USDT", asset.USDTMarginedFutures, balances("USDT"), []asset.Item{asset.USDTMarginedFutures}},
		{"USDT-M product USDC", asset.USDTMarginedFutures, balances("USDC"), []asset.Item{asset.USDCMarginedFutures}},
		{"USDT-M product USDC, BTC and USDT", asset.USDTMarginedFutures, balances("USDC", "BTC", "USDT"), []asset.Item{asset.USDCMarginedFutures, asset.USDTMarginedFutures}},
		{"USDT-M product BTC", asset.USDTMarginedFutures, balances("BTC"), []asset.Item{asset.USDTMarginedFutures}},
		{"USDT-M product USDC twice", asset.USDTMarginedFutures, balances("USDC", "USDC"), []asset.Item{asset.USDCMarginedFutures}},
		{"coin-M product", asset.CoinMarginedFutures, balances("BTC", "USDC"), []asset.Item{asset.CoinMarginedFutures}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, wsBalanceAssets(tc.a, tc.balances), "wsBalanceAssets should return each asset whose balances the event changes once")
		})
	}
}

func TestWebsocketPerpetualPosition(t *testing.T) {
	t.Parallel()
	updated := time.UnixMilli(1758608899352)
	for _, tc := range []struct {
		name   string
		side   PositionSide
		amount types.Number
		exp    order.Side
		status order.Status
	}{
		{"hedge long", PositionSideLong, 1, order.Long, order.Open},
		{"hedge short", PositionSideShort, 1, order.Short, order.Open},
		{"one-way long", PositionSideBoth, 2, order.Long, order.Open},
		{"one-way short", PositionSideBoth, -2, order.Short, order.Open},
		{"closed", PositionSideBoth, 0, order.UnknownSide, order.Closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := wsPerpetualPosition("BingX", asset.USDTMarginedFutures, testSwapPair, &WebsocketPerpetualPosition{Symbol: "BTC-USDT", PositionAmount: tc.amount, PositionSide: tc.side}, updated)
			assert.Equal(t, tc.exp, p.OpeningDirection, "the position should have its side")
			assert.Equal(t, tc.exp, p.LatestDirection, "the position's latest side should be its side")
			assert.Equal(t, tc.status, p.Status, "the position should have its status")
			assert.True(t, p.LatestSize.Equal(tc.amount.Decimal().Abs()), "the size should be unsigned")
			if tc.status == order.Closed {
				assert.Equal(t, updated, p.CloseDate, "a closed position should be dated")
			} else {
				assert.Zero(t, p.CloseDate, "an open position should have no close date")
			}
		})
	}
}

func TestWebsocketSwapIntegration(t *testing.T) {
	t.Parallel()
	servers := newTestWebsocketServers(t, asset.USDTMarginedFutures)
	servers.ws[asset.USDTMarginedFutures].accountFrames = append(servers.ws[asset.USDTMarginedFutures].accountFrames, []byte(`{"e":"ORDER_TRADE_UPDATE","E":1758608899350,"T":1758608899316,"o":{"s":"BTC-USDT","i":1970374651259388000,"S":"SELL","o":"MARKET","q":"0.001","p":"112848.1","ap":"112848.1","x":"TRADE","X":"FILLED","N":"USDT","n":"-0.05642405","T":1758608899316,"ps":"SHORT","z":"0.001","td":0}}`))
	ex := newWebsocketIntegrationExchange(t, servers, asset.USDTMarginedFutures, true, func(cfg *config.Exchange) {
		cfg.Features.Enabled.TradeFeed = true
		cfg.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.AllTradesChannel},
			{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.CandlesChannel, Interval: kline.OneMin},
			{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.OrderbookChannel, Levels: 5},
			{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: WebsocketMarkPriceChannel},
			{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.MyOrdersChannel, Authenticated: true},
			{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.MyAccountChannel, Authenticated: true},
		}
	})
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	assert.ElementsMatch(t, []string{"BTC-USDT@ticker", "BTC-USDT@trade", "BTC-USDT@kline_1m", "BTC-USDT@depth5", "BTC-USDT@markPrice", "ORDER_TRADE_UPDATE", "ACCOUNT_UPDATE"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "every subscription should be stored")
	requested := make([]string, 0, 5)
	for _, req := range servers.ws[asset.USDTMarginedFutures].receivedRequests() {
		requested = append(requested, req.DataType)
	}
	assert.ElementsMatch(t, []string{"BTC-USDT@ticker", "BTC-USDT@trade", "BTC-USDT@kline_1m", "BTC-USDT@depth5", "BTC-USDT@markPrice"}, requested, "only the market streams should be requested; the account events are pushed")

	waitForWebsocketPayload(t, ex, func(d *order.Detail) bool { return d.OrderID == "1970374651259388000" })
	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	require.Eventually(t, func() bool {
		_, tickerErr := ticker.GetTicker(ex.Name, testSwapPair, asset.USDTMarginedFutures)
		_, bookErr := ex.Websocket.Orderbook.GetOrderbook(testSwapPair, asset.USDTMarginedFutures)
		balance, balanceErr := ex.Accounts.GetBalance("", creds, asset.USDTMarginedFutures, currency.USDT)
		return tickerErr == nil && bookErr == nil && balanceErr == nil && balance.Free == 193.7609 && len(servers.ws[asset.USDTMarginedFutures].heartbeatReplies()) == 2
	}, 5*time.Second, time.Millisecond, "the ticker, the book, the balance the account event refreshes over REST and both heartbeat replies must arrive")
	assert.Equal(t, []string{websocketSwapPong, websocketSwapPong}, servers.ws[asset.USDTMarginedFutures].heartbeatReplies(), "both connections should answer the text heartbeat")
	assert.Equal(t, []string{testListenKey + "-1"}, servers.ws[asset.USDTMarginedFutures].accountKeys(), "the account connection should be dialled with the listen key")
	for _, a := range []asset.Item{asset.Spot, asset.CoinMarginedFutures} {
		// Serial, as parallel cases would run only after the websocket is shut down below
		t.Run("disabled "+a.String(), func(t *testing.T) {
			assert.Zerof(t, servers.ws[a].marketDials(), "disabled %s should dial no market connection", a)
			assert.Emptyf(t, servers.ws[a].accountKeys(), "disabled %s should dial no account connection", a)
		})
	}

	ex.Features.Subscriptions = slices.DeleteFunc(slices.Clone(ex.Features.Subscriptions), func(s *subscription.Subscription) bool { return s.Authenticated })
	require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
	assert.ElementsMatch(t, []string{"BTC-USDT@ticker", "BTC-USDT@trade", "BTC-USDT@kline_1m", "BTC-USDT@depth5", "BTC-USDT@markPrice"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "the account subscriptions should be removed")
	assert.Len(t, servers.ws[asset.USDTMarginedFutures].receivedRequests(), 5, "removing the account subscriptions should send nothing")
	require.Eventually(t, func() bool { return servers.ws[asset.USDTMarginedFutures].accountCloses() == 1 }, 5*time.Second, time.Millisecond, "removing the last account subscription must close the account connection")
	shutdownTestWebsocket(t, ex)
	assert.ErrorIs(t, bookError(ex, testSwapPair, asset.USDTMarginedFutures), orderbook.ErrOrderbookInvalid, "shutting down should invalidate the book")

	t.Run("USDC-M enabled again while the account connection stays up", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			// enabled has USDC-M enabled when the websocket connects, and disabled once it has
			enabled       bool
			flushDisabled bool
			// usdcChannels configures USDC-M's account channels beside USDT-M's
			usdcChannels bool
		}{
			{"enabled when the websocket connects", true, true, true},
			{"disabled when the websocket connects", false, false, true},
			{"disabled and enabled again between flushes", true, false, true},
			{"no USDC-M account channels configured", true, true, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				servers := newTestWebsocketServers(t, asset.USDTMarginedFutures)
				servers.ws[asset.USDTMarginedFutures].accountFrames = nil
				servers.rest.replyWithUSDCBalance()
				subs := []*subscription.Subscription{
					{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.MyOrdersChannel, Authenticated: true},
					{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.MyAccountChannel, Authenticated: true},
				}
				if tc.usdcChannels {
					subs = append(subs,
						&subscription.Subscription{Enabled: true, Asset: asset.USDCMarginedFutures, Channel: subscription.MyOrdersChannel, Authenticated: true},
						&subscription.Subscription{Enabled: true, Asset: asset.USDCMarginedFutures, Channel: subscription.MyAccountChannel, Authenticated: true},
					)
				}
				ex := newWebsocketIntegrationExchange(t, servers, asset.USDTMarginedFutures, true, testWebsocketSubscriptions(subs...))
				ex.balances.interval = time.Millisecond
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDCMarginedFutures, tc.enabled), "SetAssetEnabled must not error")
				require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
				t.Cleanup(func() { shutdownTestWebsocket(t, ex) })
				testWaitBackground(t, ex)
				usdc := testAccountBalanceKey(t.Context(), t, ex, asset.USDCMarginedFutures)
				var refreshes uint64
				if tc.enabled {
					refreshes = 1
				}
				assert.Equal(t, refreshes, ex.balances.tickets[usdc], "the account connection should refresh the USDC-M balances once it is up only while USDC-M is enabled")
				conn, err := ex.Websocket.GetConnection(websocketSwapAccountFilter)
				require.NoError(t, err, "GetConnection must not error")
				if tc.enabled {
					require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDCMarginedFutures, false), "SetAssetEnabled must not error")
					if tc.flushDisabled {
						require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
						testWaitBackground(t, ex)
						assert.Equal(t, refreshes, ex.balances.tickets[usdc], "a flush should not refresh the USDC-M balances while USDC-M is disabled")
					}
				}
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDCMarginedFutures, true), "SetAssetEnabled must not error")
				require.NoError(t, ex.FlushWebsocketChannels(), "FlushWebsocketChannels must not error")
				testWaitBackground(t, ex)
				same, err := ex.Websocket.GetConnection(websocketSwapAccountFilter)
				require.NoError(t, err, "GetConnection must not error")
				assert.Same(t, conn, same, "the account connection should stay up while USDT-M is enabled")
				assert.Equal(t, refreshes+1, ex.balances.tickets[usdc], "the flush applying USDC-M enabled again should refresh its balances once")
				creds, err := ex.GetCredentials(t.Context())
				require.NoError(t, err, "GetCredentials must not error")
				stored, err := ex.Accounts.GetBalance("", creds, asset.USDCMarginedFutures, currency.USDC)
				if assert.NoError(t, err, "enabling USDC-M again should store its balances") {
					assert.Equal(t, 50.0, stored.Total, "enabling USDC-M again should store REST's USDC balance")
				}
			})
		}
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		testLiveMarketStreams(t, asset.USDTMarginedFutures, testSwapPair, 20)
	})

	t.Run("live USDC-M", func(t *testing.T) {
		t.Parallel()
		testLiveMarketStreams(t, asset.USDCMarginedFutures, testUSDCMarginedPair, 50)
	})
}
