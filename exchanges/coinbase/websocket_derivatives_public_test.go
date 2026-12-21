package coinbase

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/types"
)

var testETHUSDCPerpetual = currency.NewPairWithDelimiter("ETH", "USDC-PERPETUAL", currency.UnderscoreDelimiter)

// replayDerivativesFixture handles every notification of a gateway fixture on a connection, returning the errors
// handling them
func replayDerivativesFixture(t *testing.T, ex *Exchange, conn websocket.Connection, name string) []error {
	t.Helper()
	var errs []error
	for _, message := range websocketFixture(t, name) {
		if err := ex.wsHandleDerivatives(t.Context(), conn, message); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

func TestWebsocketHandleDerivativesPublic(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	conn, err := ex.Websocket.CreateTestConnection(derivativesStreamsConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	require.Empty(t, replayDerivativesFixture(t, ex, conn, "wsDerivativesPublic.jsonl"), "replaying the gateway's public fixture must not error")

	tickers := map[currency.Pair]*ticker.Price{
		testUSDCPerpetual: {
			Bid: 82378.7, BidSize: 2.014, Ask: 82378.8, AskSize: 2.7001, Last: 82378.7, Close: 82378.7, High: 82481.3, Low: 80583.1,
			BaseVolume: 36012.0853, QuoteVolume: 2934908089.6423597, PercentChange24Hour: 0.8687, MarkPrice: 82378.92, IndexPrice: 82344.6,
			OpenInterest: 1791.2812, Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures, LastUpdated: time.UnixMilli(1792374088702),
		},
		// The incremental ticker's changes are merged onto its snapshot
		testCoinPerpetual: {
			Bid: 82369.5, BidSize: 3000, Ask: 82370, AskSize: 62300, Last: 82371, Close: 82371, High: 82542, Low: 80600,
			BaseVolume: 12474.68536635, QuoteVolume: 1016357790, PercentChange24Hour: 0.8627, MarkPrice: 82369.45, IndexPrice: 82344.6,
			OpenInterest: 851292200, Pair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, LastUpdated: time.UnixMilli(1792374089174),
		},
	}
	for p, exp := range tickers {
		t.Run(p.String(), func(t *testing.T) {
			t.Parallel()
			exp.ExchangeName = ex.Name
			got, err := ticker.GetTicker(ex.Name, p, exp.AssetType)
			require.NoErrorf(t, err, "GetTicker must not error for %s", p)
			assert.Equalf(t, exp, got, "the stored %s ticker should be the last streamed", p)
		})
	}

	book, err := ex.Websocket.Orderbook.GetOrderbook(testUSDCPerpetual, asset.USDCMarginedFutures)
	require.NoError(t, err, "GetOrderbook must not error for the USDC perpetual")
	assert.Equal(t, orderbook.Levels{{Price: 82378.7, Amount: 2.4603}, {Price: 82377.3, Amount: 0.1938}, {Price: 82376.9, Amount: 0.2424}, {Price: 82369.6, Amount: 0.0426}, {Price: 82348, Amount: 0.1502}}, book.Bids, "the USDC perpetual's bids should be its snapshot's with its changes applied")
	assert.Equal(t, orderbook.Levels{
		{Price: 82378.8, Amount: 2.4621},
		{Price: 82378.9, Amount: 1.5009},
		{Price: 82379.5, Amount: 0.1863},
		{Price: 82379.7, Amount: 0.2053},
		{Price: 82380.3, Amount: 0.0002},
		{Price: 82380.4, Amount: 0.2583},
		{Price: 82380.8, Amount: 0.0019},
		{Price: 82381.1, Amount: 1.2141},
		{Price: 82381.3, Amount: 2.2102},
		{Price: 82382.6, Amount: 4.2367},
		{Price: 82382.9, Amount: 0.0047},
		{Price: 82383, Amount: 0.0737},
		{Price: 82383.1, Amount: 0.9392},
		{Price: 82383.2, Amount: 1.2158},
		{Price: 82387.3, Amount: 0.0431},
	}, book.Asks, "the USDC perpetual's asks should be its snapshot's with its changes applied")
	assert.Equal(t, int64(208589070917), book.LastUpdateID, "the USDC perpetual's book should hold its last change's ID")
	assert.Equal(t, time.UnixMilli(1792374089505), book.LastUpdated, "the USDC perpetual's book should be updated as its last change was sent")

	grouped, err := ex.Websocket.Orderbook.GetOrderbook(testCoinPerpetual, asset.CoinMarginedFutures)
	require.NoError(t, err, "GetOrderbook must not error for the coin margined perpetual")
	assert.Equal(t, orderbook.Levels{{Price: 82369.5, Amount: 6440}, {Price: 82368.5, Amount: 10}, {Price: 82368, Amount: 41650}, {Price: 82367.5, Amount: 69210}, {Price: 82367, Amount: 91510}}, grouped.Bids, "a grouped book's bids should be loaded whole")
	assert.Equal(t, orderbook.Levels{{Price: 82370, Amount: 61800}, {Price: 82370.5, Amount: 98190}, {Price: 82371, Amount: 97690}, {Price: 82371.5, Amount: 91310}, {Price: 82372, Amount: 39740}}, grouped.Asks, "a grouped book's asks should be loaded whole")

	var gotTrades [][]trade.Data
	var gotCandles []kline.Item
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
		case []trade.Data:
			gotTrades = append(gotTrades, v)
		case kline.Item:
			gotCandles = append(gotCandles, v)
		case *DerivativesWebsocketQuote:
			relays["quote"] = v
		case *DerivativesWebsocketPerpetualInterest:
			relays["perpetual"] = v
		case *DerivativesWebsocketPublicMethodsState:
			relays["public methods state"] = v
		case *DerivativesWebsocketVolatilityIndex:
			relays["volatility index"] = v
		case *DerivativesWebsocketPriceStatistics:
			relays["price statistics"] = v
		case *[]DerivativesWebsocketPriceRanking:
			relays["price ranking"] = v
		case *DerivativesWebsocketPriceIndex:
			relays["price index"] = v
		case *[]DerivativesWebsocketMarkPriceOption:
			relays["mark price options"] = v
		case *DerivativesWebsocketEstimatedExpirationPrice:
			relays["estimated expiration price"] = v
		case *DerivativesWebsocketPlatformState:
			relays["platform state "+v.PriceIndex] = v
		}
	}
	sell := func(id string, p currency.Pair, a asset.Item, price, amount float64, timestamp int64) trade.Data {
		return trade.Data{TID: id, Exchange: ex.Name, CurrencyPair: p, AssetType: a, Side: order.Sell, Price: price, Amount: amount, Timestamp: time.UnixMilli(timestamp)}
	}
	expTrades := [][]trade.Data{
		{
			sell("453636740", testCoinPerpetual, asset.CoinMarginedFutures, 82369.5, 500, 1792374090927),
			sell("453636741", testCoinPerpetual, asset.CoinMarginedFutures, 82368.5, 10, 1792374090927),
		},
		{
			sell("USDC-80697112", testETHUSDCPerpetual, asset.USDCMarginedFutures, 2422.84, 0.3368, 1792374090937),
			sell("USDC-80697113", testETHUSDCPerpetual, asset.USDCMarginedFutures, 2422.84, 0.3368, 1792374090937),
			sell("USDC-80697127", testETHUSDCPerpetual, asset.USDCMarginedFutures, 2422.77, 1.465, 1792374091033),
		},
		{
			sell("453636742", testCoinPerpetual, asset.CoinMarginedFutures, 82365.5, 2940, 1792374094652),
			sell("453636743", testCoinPerpetual, asset.CoinMarginedFutures, 82365.5, 40, 1792374094652),
			sell("453636744", testCoinPerpetual, asset.CoinMarginedFutures, 82365.5, 70, 1792374094652),
		},
	}
	assert.Equal(t, expTrades, gotTrades, "the trades should be relayed with their taker's direction")
	assert.Equal(t, []kline.Item{{
		Exchange: ex.Name, Pair: testUSDCPerpetual, Asset: asset.USDCMarginedFutures, Interval: kline.OneMin,
		Candles: []kline.Candle{{Time: time.UnixMilli(1792374060000), Open: 82368.4, High: 82382.5, Low: 82368.4, Close: 82382.5, Volume: 5.6025}},
	}}, gotCandles, "the candle should be relayed with its channel's resolution")

	expRelays := map[string]any{
		"quote": &DerivativesWebsocketQuote{
			Timestamp: testMarketDataMilli(1792374088702), InstrumentName: "BTC_USDC-PERPETUAL", BestBidPrice: 82378.7, BestBidAmount: 2.014,
			BestAskPrice: 82378.8, BestAskAmount: 2.7001,
		},
		"perpetual":            &DerivativesWebsocketPerpetualInterest{Timestamp: testMarketDataMilli(1792374088707), IndexPrice: 82344.6, Interest: 5.1780566060084896e-05},
		"public methods state": &DerivativesWebsocketPublicMethodsState{AllowUnauthenticatedPublicRequests: true},
		"volatility index":     &DerivativesWebsocketVolatilityIndex{Timestamp: testMarketDataMilli(1792374087938), IndexName: "btc_usd", Volatility: 38.71},
		"price statistics":     &DerivativesWebsocketPriceStatistics{IndexName: "btc_usd", Change24Hour: 668.98, High24Hour: 82437.57, Low24Hour: 80602.44},
		"price ranking": &[]DerivativesWebsocketPriceRanking{
			{Identifier: "binance", Timestamp: testMarketDataMilli(1792374087597), OriginalPrice: 82336.05, Price: 82336.05},
			{Identifier: "bitfinex", Timestamp: testMarketDataMilli(1792374087683), OriginalPrice: 82440, Price: 82440},
			{Identifier: "coinbase", Enabled: true, Timestamp: testMarketDataMilli(1792374087000), OriginalPrice: 82350.39, Price: 82350.39, Weight: 20},
		},
		"price index": &DerivativesWebsocketPriceIndex{Timestamp: testMarketDataMilli(1792374087741), IndexName: "btc_usd", Price: 82344.6},
		"mark price options": &[]DerivativesWebsocketMarkPriceOption{
			{Timestamp: testMarketDataMilli(1792374088719), InstrumentName: "BTC-27NOV26-105000-P", MarkPrice: 0.2689, ImpliedVolatility: 0.3906},
			{Timestamp: testMarketDataMilli(1792374088719), InstrumentName: "BTC-26MAR27-75000-C", MarkPrice: 0.1607, ImpliedVolatility: 0.3876},
			{Timestamp: testMarketDataMilli(1792374088719), InstrumentName: "BTC-27NOV26-66000-C", MarkPrice: 0.2086, ImpliedVolatility: 0.4926},
		},
		"estimated expiration price":   &DerivativesWebsocketEstimatedExpirationPrice{Timestamp: testMarketDataMilli(1792374092012), TimeToExpiry: types.DurationSeconds(22708 * time.Second), Price: 82343.41},
		"platform state 1000mog_usdc":  &DerivativesWebsocketPlatformState{PriceIndex: "1000mog_usdc", Reasons: json.RawMessage(`[]`)},
		"platform state 1000pepe_usdc": &DerivativesWebsocketPlatformState{PriceIndex: "1000pepe_usdc", Reasons: json.RawMessage(`[]`)},
	}
	assert.Equal(t, expRelays, relays, "every other notification should be relayed decoded")

	t.Run("errors for notifications it cannot convert", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(derivativesStreamsConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		// The cases share ex and conn, so they run one at a time
		for name, tc := range map[string]struct {
			message string
			err     error
		}{
			"ticker data":       {`{"method":"subscription","params":{"channel":"ticker.BTC-PERPETUAL.100ms","data":[]}}`, errDerivativesMalformedNotification},
			"ticker instrument": {`{"method":"subscription","params":{"channel":"ticker.BTC-26DEC26.100ms","data":{"instrument_name":"BTC-26DEC26"}}}`, errDerivativesUnknownInstrument},
			"trades data":       {`{"method":"subscription","params":{"channel":"trades.BTC-PERPETUAL.100ms","data":{}}}`, errDerivativesMalformedNotification},
			"trades instrument": {`{"method":"subscription","params":{"channel":"trades.BTC-26DEC26.100ms","data":[{"instrument_name":"BTC-26DEC26","direction":"buy"}]}}`, errDerivativesUnknownInstrument},
			"trades direction":  {`{"method":"subscription","params":{"channel":"trades.BTC-PERPETUAL.100ms","data":[{"instrument_name":"BTC-PERPETUAL","direction":"hold"}]}}`, order.ErrSideIsInvalid},
			"candle channel":    {`{"method":"subscription","params":{"channel":"chart.trades.BTC-PERPETUAL","data":{}}}`, errDerivativesMalformedNotification},
			"candle resolution": {`{"method":"subscription","params":{"channel":"chart.trades.BTC-PERPETUAL.7","data":{}}}`, kline.ErrUnsupportedInterval},
			"candle instrument": {`{"method":"subscription","params":{"channel":"chart.trades.BTC-26DEC26.1","data":{}}}`, errDerivativesUnknownInstrument},
			"candle data":       {`{"method":"subscription","params":{"channel":"chart.trades.BTC-PERPETUAL.1","data":[]}}`, errDerivativesMalformedNotification},
			"relayed data":      {`{"method":"subscription","params":{"channel":"quote.BTC-PERPETUAL","data":[]}}`, errDerivativesMalformedNotification},
			"envelope":          {`[`, nil},
		} {
			t.Run(name, func(t *testing.T) {
				err := ex.wsHandleDerivatives(t.Context(), conn, []byte(tc.message))
				if tc.err == nil {
					assert.Errorf(t, err, "wsHandleDerivatives should error for malformed %s", name)
					return
				}
				assert.ErrorIsf(t, err, tc.err, "wsHandleDerivatives should error for a bad %s", name)
			})
		}

		ex.Features.Enabled.TradeFeed = false
		assert.NoError(t, ex.wsHandleDerivatives(t.Context(), conn, []byte(`{"method":"subscription","params":{"channel":"trades.BTC-PERPETUAL.100ms","data":{}}}`)), "trades should be ignored when neither the trade feed nor trade saving is on")

		require.NoError(t, ex.wsHandleDerivatives(t.Context(), conn, []byte(`{"method":"subscription","params":{"channel":"nonsense","data":{}}}`)), "an unknown channel's notification must be relayed")
		require.NoError(t, ex.wsHandleDerivatives(t.Context(), conn, []byte(`{"method":"nonsense"}`)), "an unknown message must be relayed")
		assert.Len(t, relayed[websocket.UnhandledMessageWarning](ex), 2, "unknown messages should be relayed as unhandled")
	})
	t.Run("errors for incremental tickers it cannot merge", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(derivativesStreamsConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		change := []byte(`{"method":"subscription","params":{"channel":"incremental_ticker.BTC-PERPETUAL","data":{"type":"change","instrument_name":"BTC-PERPETUAL","best_ask_amount":1}}}`)
		assert.ErrorIs(t, ex.wsHandleDerivatives(t.Context(), conn, change), errDerivativesNoTickerSnapshot, "a change before its snapshot should error")
		unknown := []byte(`{"method":"subscription","params":{"channel":"incremental_ticker.BTC-26DEC26","data":{"type":"snapshot"}}}`)
		assert.ErrorIs(t, ex.wsHandleDerivatives(t.Context(), conn, unknown), errDerivativesUnknownInstrument, "an unknown instrument's ticker should error")
		malformed := []byte(`{"method":"subscription","params":{"channel":"incremental_ticker.BTC-PERPETUAL","data":[]}}`)
		assert.ErrorIs(t, ex.wsHandleDerivatives(t.Context(), conn, malformed), errDerivativesMalformedNotification, "a malformed ticker should error")
		require.NoError(t, ex.wsHandleDerivatives(t.Context(), conn, []byte(`{"method":"subscription","params":{"channel":"incremental_ticker.BTC-PERPETUAL","data":{"type":"snapshot","instrument_name":"BTC-PERPETUAL","timestamp":1792374088707,"best_ask_amount":1}}}`)), "a snapshot must load")
		malformedChange := []byte(`{"method":"subscription","params":{"channel":"incremental_ticker.BTC-PERPETUAL","data":{"type":"change","best_ask_amount":"x"}}}`)
		assert.ErrorIs(t, ex.wsHandleDerivatives(t.Context(), conn, malformedChange), errDerivativesMalformedNotification, "a malformed change should error")
	})
	t.Run("errors for books out of sequence or malformed", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(derivativesStreamsConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		snapshot := []byte(`{"jsonrpc":"2.0","method":"subscription","params":{"channel":"book.BTC-PERPETUAL.100ms","data":{"type":"snapshot","change_id":10,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088507,"bids":[["new",100,1]],"asks":[["new",101,1]]}}}`)
		require.NoError(t, ex.wsHandleDerivatives(t.Context(), conn, snapshot), "a snapshot must load")

		// A change that does not follow the last one applied invalidates the book until resubscribing reloads it
		gap := []byte(`{"jsonrpc":"2.0","method":"subscription","params":{"channel":"book.BTC-PERPETUAL.100ms","data":{"type":"change","change_id":12,"prev_change_id":11,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088600,"bids":[["change",100,2]],"asks":[]}}}`)
		assert.ErrorIs(t, ex.wsHandleDerivatives(t.Context(), conn, gap), errDerivativesOrderbookOutOfSequence, "a change out of sequence should error")
		_, err = ex.Websocket.Orderbook.GetOrderbook(testCoinPerpetual, asset.CoinMarginedFutures)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "a book that missed a change should be invalidated")

		// The cases share ex and conn, so they run one at a time
		for name, tc := range map[string]struct {
			message string
			err     error
		}{
			"type":               {`{"method":"subscription","params":{"channel":"book.BTC-PERPETUAL.100ms","data":{"type":"replace","instrument_name":"BTC-PERPETUAL"}}}`, errDerivativesMalformedNotification},
			"instrument":         {`{"method":"subscription","params":{"channel":"book.BTC-26DEC26.100ms","data":{"type":"snapshot","instrument_name":"BTC-26DEC26"}}}`, errDerivativesUnknownInstrument},
			"grouped instrument": {`{"method":"subscription","params":{"channel":"book.BTC-26DEC26.none.10.100ms","data":{"instrument_name":"BTC-26DEC26"}}}`, errDerivativesUnknownInstrument},
			"data":               {`{"method":"subscription","params":{"channel":"book.BTC-PERPETUAL.100ms","data":[]}}`, errDerivativesMalformedNotification},
			"grouped data":       {`{"method":"subscription","params":{"channel":"book.BTC-PERPETUAL.none.10.100ms","data":[]}}`, errDerivativesMalformedNotification},
		} {
			t.Run(name, func(t *testing.T) {
				assert.ErrorIsf(t, ex.wsHandleDerivatives(t.Context(), conn, []byte(tc.message)), tc.err, "wsHandleDerivatives should error for a book notification's %s", name)
			})
		}
	})
}

func testDerivativesNotification(channel, data string) []byte {
	return []byte(`{"jsonrpc":"2.0","method":"subscription","params":{"channel":"` + channel + `","data":` + data + `}}`)
}

func TestWebsocketHandleDerivativesNotification(t *testing.T) {
	t.Parallel()
	const (
		orderData  = `{"instrument_name":"BTC-PERPETUAL","direction":"buy","order_state":"open"}`
		tradesData = `[{"instrument_name":"BTC-PERPETUAL","direction":"buy"}]`
	)
	for channel, tc := range map[string]struct {
		data string
		exp  any
	}{
		"book.BTC-PERPETUAL.100ms":         {`{"type":"snapshot","instrument_name":"BTC-PERPETUAL","timestamp":1792374088507,"change_id":1,"bids":[["new",1,1]],"asks":[["new",2,1]]}`, new(orderbook.Depth)},
		"book.BTC-PERPETUAL.none.10.100ms": {`{"instrument_name":"BTC-PERPETUAL","timestamp":1792374088507,"change_id":1,"bids":[[1,1]],"asks":[[2,1]]}`, new(orderbook.Depth)},
		"ticker.BTC-PERPETUAL.100ms":       {`{"instrument_name":"BTC-PERPETUAL"}`, new(ticker.Price)},
		// Without its instrument, which its handler takes from the channel, only that handler can relay this ticker
		"incremental_ticker.BTC-PERPETUAL":        {`{"type":"snapshot"}`, new(ticker.Price)},
		"chart.trades.BTC-PERPETUAL.1":            {`{}`, kline.Item{}},
		"trades.BTC-PERPETUAL.100ms":              {tradesData, []trade.Data{}},
		"user.orders.BTC-PERPETUAL.raw":           {orderData, []order.Detail{}},
		"user.isolated.orders.BTC-PERPETUAL.raw":  {orderData, []order.Detail{}},
		"user.trades.BTC-PERPETUAL.raw":           {tradesData, []fill.Data{}},
		"user.combo_trades.BTC-PERPETUAL.raw":     {tradesData, []fill.Data{}},
		"user.isolated.trades.BTC-PERPETUAL.raw":  {tradesData, []fill.Data{}},
		"perpetual.BTC-PERPETUAL.100ms":           {`{}`, new(DerivativesWebsocketPerpetualInterest)},
		"quote.BTC-PERPETUAL":                     {`{}`, new(DerivativesWebsocketQuote)},
		"deribit_price_index.btc_usd":             {`{}`, new(DerivativesWebsocketPriceIndex)},
		"deribit_price_ranking.btc_usd":           {`[]`, new([]DerivativesWebsocketPriceRanking)},
		"deribit_price_statistics.btc_usd":        {`{}`, new(DerivativesWebsocketPriceStatistics)},
		"deribit_volatility_index.btc_usd":        {`{}`, new(DerivativesWebsocketVolatilityIndex)},
		"markprice.options.btc_usd":               {`[]`, new([]DerivativesWebsocketMarkPriceOption)},
		"estimated_expiration_price.btc_usd":      {`{}`, new(DerivativesWebsocketEstimatedExpirationPrice)},
		"instrument.state.any.any":                {`{}`, new(DerivativesWebsocketInstrumentState)},
		"instrument.creation.any.any":             {`{}`, new(DerivativesWebsocketInstrumentCreation)},
		"platform_state":                          {`{}`, new(DerivativesWebsocketPlatformState)},
		"platform_state.public_methods_state":     {`{}`, new(DerivativesWebsocketPublicMethodsState)},
		"announcements":                           {`{}`, new(DerivativesWebsocketAnnouncement)},
		"user.portfolio.any":                      {`{}`, new(DerivativesAccountSummary)},
		"user.isolated.portfolio.any":             {`{}`, new(DerivativesWebsocketIsolatedPortfolio)},
		"user.changes.BTC-PERPETUAL.raw":          {`{}`, new(DerivativesWebsocketUserChanges)},
		"user.isolated.changes.BTC-PERPETUAL.raw": {`{}`, new(DerivativesWebsocketUserChanges)},
		"user.access_log":                         {`{}`, new(DerivativesAccessLogEntry)},
		"user.lock":                               {`{}`, new(DerivativesWebsocketUserLock)},
		"user.position_lock":                      {`{}`, new(DerivativesWebsocketPositionLock)},
		"user.isolated.liquidation":               {`{}`, new(DerivativesWebsocketUserLiquidation)},
		"user.trailing_orders.trigger_price.ETH":  {`{}`, new(DerivativesWebsocketTrailingTriggerPrices)},
		"nonsense":                                {`{}`, websocket.UnhandledMessageWarning{}},
	} {
		t.Run(subtestName(channel), func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			ex.Features.Enabled.FillsFeed = true
			ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
			message := testDerivativesNotification(channel, tc.data)
			require.NoErrorf(t, ex.wsHandleDerivativesNotification(t.Context(), new(stateConnection), channel, message), "wsHandleDerivativesNotification must not error for %s", channel)
			got := relayed[any](ex)
			require.Lenf(t, got, 1, "wsHandleDerivativesNotification must relay %s once", channel)
			assert.IsTypef(t, tc.exp, got[0], "wsHandleDerivativesNotification should pass %s to its channel's handler", channel)
			if warning, ok := got[0].(websocket.UnhandledMessageWarning); ok {
				assert.Equal(t, ex.Name+websocket.UnhandledMessage+string(message), warning.Message, "wsHandleDerivativesNotification should relay an unknown channel's message whole")
			}
			fillDataHandler(t, ex)
			assert.ErrorContainsf(t, ex.wsHandleDerivativesNotification(t.Context(), new(stateConnection), channel, message), "channel buffer is full", "wsHandleDerivativesNotification should return the error of %s's handler", channel)
		})
	}
	for channel, data := range map[string]string{
		"user.orders.BTC-26DEC26.raw": `{"instrument_name":"BTC-26DEC26","direction":"buy","order_state":"open"}`,
		"user.trades.BTC-26DEC26.raw": `[{"instrument_name":"BTC-26DEC26","direction":"buy"}]`,
	} {
		t.Run("returns the error for an unknown instrument of "+subtestName(channel), func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			ex.Features.Enabled.FillsFeed = true
			ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
			assert.ErrorIsf(t, ex.wsHandleDerivativesNotification(t.Context(), new(stateConnection), channel, testDerivativesNotification(channel, data)), errDerivativesUnknownInstrument, "wsHandleDerivativesNotification should return the error of %s's handler", channel)
		})
	}
	t.Run("returns the error for a book change out of sequence", func(t *testing.T) {
		t.Parallel()
		const channel = "book.BTC-PERPETUAL.100ms"
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(derivativesStreamsConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		snapshot := testDerivativesNotification(channel, `{"type":"snapshot","change_id":10,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088507,"bids":[["new",100,1]],"asks":[["new",101,1]]}`)
		require.NoError(t, ex.wsHandleDerivativesNotification(t.Context(), conn, channel, snapshot), "a snapshot must load")
		gap := testDerivativesNotification(channel, `{"type":"change","change_id":12,"prev_change_id":11,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088600,"bids":[["change",100,2]],"asks":[]}`)
		assert.ErrorIs(t, ex.wsHandleDerivativesNotification(t.Context(), conn, channel, gap), errDerivativesOrderbookOutOfSequence, "wsHandleDerivativesNotification should return the error of a book's handler")
	})
}

func TestDecodeDerivativesNotification(t *testing.T) {
	t.Parallel()
	quote := DerivativesWebsocketQuote{BestAskPrice: 82378.8}
	require.NoError(t, decodeDerivativesNotification(testDerivativesNotification("quote.BTC-PERPETUAL", `{"instrument_name":"BTC-PERPETUAL","best_bid_price":82378.7}`), &quote), "decodeDerivativesNotification must not error")
	assert.Equal(t, DerivativesWebsocketQuote{InstrumentName: "BTC-PERPETUAL", BestBidPrice: 82378.7, BestAskPrice: 82378.8}, quote, "decodeDerivativesNotification should decode the notification's data onto the value it is given")
	for name, tc := range map[string]struct {
		message []byte
		cause   error
	}{
		"data of another shape": {message: testDerivativesNotification("quote.BTC-PERPETUAL", `[]`)},
		"no JSON":               {message: []byte(`{`)},
		"a malformed field":     {message: testDerivativesNotification("quote.BTC-PERPETUAL", `{"timestamp":1}`), cause: types.ErrInvalidTimestampFormat},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := decodeDerivativesNotification(tc.message, new(DerivativesWebsocketQuote))
			assert.ErrorIs(t, err, errDerivativesMalformedNotification, "decodeDerivativesNotification should error for a malformed notification")
			if tc.cause != nil {
				assert.ErrorIs(t, err, tc.cause, "decodeDerivativesNotification should return the malformed field's own error too")
			}
		})
	}
}

func TestWebsocketDerivativesRelay(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	require.NoError(t, wsDerivativesRelay[DerivativesWebsocketQuote](t.Context(), ex, testDerivativesNotification("quote.BTC-PERPETUAL", `{"instrument_name":"BTC-PERPETUAL","best_bid_price":82378.7}`)), "wsDerivativesRelay must not error")
	assert.Equal(t, []any{&DerivativesWebsocketQuote{InstrumentName: "BTC-PERPETUAL", BestBidPrice: 82378.7}}, relayed[any](ex), "wsDerivativesRelay should relay the data decoded")
	assert.ErrorIs(t, wsDerivativesRelay[DerivativesWebsocketQuote](t.Context(), ex, testDerivativesNotification("quote.BTC-PERPETUAL", `[]`)), errDerivativesMalformedNotification, "wsDerivativesRelay should error for malformed data")
	err := wsDerivativesRelay[DerivativesWebsocketQuote](t.Context(), ex, testDerivativesNotification("quote.BTC-PERPETUAL", `{"timestamp":1}`))
	assert.ErrorIs(t, err, errDerivativesMalformedNotification, "wsDerivativesRelay should error for data with a malformed field")
	assert.ErrorIs(t, err, types.ErrInvalidTimestampFormat, "wsDerivativesRelay should return the malformed field's own error too")
	assert.Empty(t, relayed[any](ex), "wsDerivativesRelay should relay nothing for malformed data")
	fillDataHandler(t, ex)
	assert.ErrorContains(t, wsDerivativesRelay[DerivativesWebsocketQuote](t.Context(), ex, testDerivativesNotification("quote.BTC-PERPETUAL", `{}`)), "channel buffer is full", "wsDerivativesRelay should report data it cannot relay")
}

func TestWebsocketHandleDerivativesOrderbook(t *testing.T) {
	t.Parallel()
	const (
		channel        = "book.BTC-PERPETUAL.100ms"
		groupedChannel = "book.BTC-PERPETUAL.none.10.100ms"
	)
	snapshot := testDerivativesNotification(channel, `{"type":"snapshot","change_id":10,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088507,"bids":[["new",100,1],["new",98,1]],"asks":[["new",101,1],["new",104,1]]}`)
	// A change that does not follow the last one applied invalidates the book until resubscribing reloads it
	gap := testDerivativesNotification(channel, `{"type":"change","change_id":12,"prev_change_id":11,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088600,"bids":[["change",100,2]],"asks":[]}`)

	t.Run("applies each change to the snapshot", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		require.NoError(t, ex.wsHandleDerivativesOrderbook(t.Context(), new(stateConnection), channel, snapshot), "a snapshot must load")
		book, err := ex.Websocket.Orderbook.GetOrderbook(testCoinPerpetual, asset.CoinMarginedFutures)
		require.NoError(t, err, "GetOrderbook must not error")
		assert.Equal(t, time.UnixMilli(1792374088507), book.LastUpdated, "the book should be updated as its snapshot was sent")
		for _, change := range []string{
			`{"type":"change","change_id":12,"prev_change_id":10,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088600,"bids":[["change",100,2],["new",99,3]],"asks":[["delete",101,0],["new",102,4]]}`,
			// A change can leave both sides as they were, but the next one follows it
			`{"type":"change","change_id":13,"prev_change_id":12,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088700,"bids":[],"asks":[]}`,
			`{"type":"change","change_id":15,"prev_change_id":13,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088800,"bids":[],"asks":[["new",103,5]]}`,
		} {
			require.NoErrorf(t, ex.wsHandleDerivativesOrderbook(t.Context(), new(stateConnection), channel, testDerivativesNotification(channel, change)), "a change that follows the last must apply: %s", change)
		}
		book, err = ex.Websocket.Orderbook.GetOrderbook(testCoinPerpetual, asset.CoinMarginedFutures)
		require.NoError(t, err, "GetOrderbook must not error")
		assert.Equal(t, orderbook.Levels{{Price: 100, Amount: 2}, {Price: 99, Amount: 3}, {Price: 98, Amount: 1}}, book.Bids, "the bids should be the snapshot's with each change applied")
		assert.Equal(t, orderbook.Levels{{Price: 102, Amount: 4}, {Price: 103, Amount: 5}, {Price: 104, Amount: 1}}, book.Asks, "the asks should be the snapshot's with each change applied")
		assert.Equal(t, int64(15), book.LastUpdateID, "the book should hold its last change's ID")
		assert.Equal(t, time.UnixMilli(1792374088800), book.LastUpdated, "the book should be updated as its last change was sent")
	})
	t.Run("loads a grouped book whole", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		for _, data := range []string{
			`{"change_id":10,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088507,"bids":[[100,1],[99,1]],"asks":[[101,1]]}`,
			`{"change_id":14,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088600,"bids":[[98,2]],"asks":[[102,3]]}`,
		} {
			require.NoErrorf(t, ex.wsHandleDerivativesOrderbook(t.Context(), new(stateConnection), groupedChannel, testDerivativesNotification(groupedChannel, data)), "a grouped book must load: %s", data)
		}
		book, err := ex.Websocket.Orderbook.GetOrderbook(testCoinPerpetual, asset.CoinMarginedFutures)
		require.NoError(t, err, "GetOrderbook must not error")
		assert.Equal(t, orderbook.Levels{{Price: 98, Amount: 2}}, book.Bids, "a grouped book's bids should be the last notification's alone")
		assert.Equal(t, orderbook.Levels{{Price: 102, Amount: 3}}, book.Asks, "a grouped book's asks should be the last notification's alone")
		assert.Equal(t, int64(14), book.LastUpdateID, "a grouped book should hold its last notification's change ID")
		assert.Equal(t, time.UnixMilli(1792374088600), book.LastUpdated, "a grouped book should be updated as its last notification was sent")
	})
	for name, tc := range map[string]struct{ channel, data string }{
		"book":         {"book.BTC_USDC-PERPETUAL.100ms", `{"type":"snapshot","change_id":10,"instrument_name":"BTC_USDC-PERPETUAL","timestamp":1792374088507,"bids":[["new",100,1]],"asks":[["new",101,1]]}`},
		"grouped book": {"book.BTC_USDC-PERPETUAL.none.10.100ms", `{"change_id":10,"instrument_name":"BTC_USDC-PERPETUAL","timestamp":1792374088507,"bids":[[100,1]],"asks":[[101,1]]}`},
	} {
		t.Run("stores a "+name+" under its instrument's pair and asset", func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			require.NoErrorf(t, ex.wsHandleDerivativesOrderbook(t.Context(), new(stateConnection), tc.channel, testDerivativesNotification(tc.channel, tc.data)), "a %s must load", name)
			book, err := ex.Websocket.Orderbook.GetOrderbook(testUSDCPerpetual, asset.USDCMarginedFutures)
			require.NoErrorf(t, err, "GetOrderbook must find a %s under its instrument's pair and asset", name)
			assert.Equalf(t, orderbook.Levels{{Price: 100, Amount: 1}}, book.Bids, "a %s should hold its bids", name)
			assert.Equalf(t, orderbook.Levels{{Price: 101, Amount: 1}}, book.Asks, "a %s should hold its asks", name)
		})
	}
	t.Run("applies a change to its instrument's book", func(t *testing.T) {
		t.Parallel()
		const usdcChannel = "book.BTC_USDC-PERPETUAL.100ms"
		ex := newWebsocketTestExchange(t)
		for _, data := range []string{
			`{"type":"snapshot","change_id":10,"instrument_name":"BTC_USDC-PERPETUAL","timestamp":1792374088507,"bids":[["new",100,1]],"asks":[["new",101,1]]}`,
			`{"type":"change","change_id":11,"prev_change_id":10,"instrument_name":"BTC_USDC-PERPETUAL","timestamp":1792374088600,"bids":[["change",100,2]],"asks":[]}`,
		} {
			require.NoErrorf(t, ex.wsHandleDerivativesOrderbook(t.Context(), new(stateConnection), usdcChannel, testDerivativesNotification(usdcChannel, data)), "a book of another asset must apply: %s", data)
		}
		book, err := ex.Websocket.Orderbook.GetOrderbook(testUSDCPerpetual, asset.USDCMarginedFutures)
		require.NoError(t, err, "GetOrderbook must find the book under its instrument's pair and asset")
		assert.Equal(t, orderbook.Levels{{Price: 100, Amount: 2}}, book.Bids, "a change should apply to its instrument's book")
		assert.Equal(t, int64(11), book.LastUpdateID, "the instrument's book should hold the change's ID")
	})
	for name, tc := range map[string]struct {
		loaded, invalidated bool
		err                 error
	}{
		"missed a change": {loaded: true, err: errDerivativesOrderbookOutOfSequence},
		"is invalid":      {loaded: true, invalidated: true, err: orderbook.ErrOrderbookInvalid},
		"never loaded":    {err: orderbook.ErrDepthNotFound},
	} {
		t.Run("resubscribes a book that "+name, func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the mock gateway websocket records the requests sent; live tests have none")
			}
			ex, venue := newDerivativesWebsocketTestExchange(t)
			conn, err := ex.Websocket.GetConnection(derivativesStreamsConnection)
			require.NoError(t, err, "GetConnection must not error")
			s := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: channel, Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{testCoinPerpetual}}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(s), "Add must not error")
			if tc.loaded {
				require.NoError(t, ex.wsHandleDerivativesOrderbook(t.Context(), conn, channel, snapshot), "a snapshot must load")
			}
			if tc.invalidated {
				require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(testCoinPerpetual, asset.CoinMarginedFutures), "InvalidateOrderbook must not error")
			}
			err = ex.wsHandleDerivativesOrderbook(t.Context(), conn, channel, gap)
			require.ErrorIsf(t, err, tc.err, "a change to a book that %s must error", name)
			assert.Equalf(t, 1, strings.Count(err.Error(), tc.err.Error()), "a change to a book that %s should give its error once", name)
			require.Eventuallyf(t, func() bool { return len(venue.testRequests()) == 2 }, 30*time.Second, time.Millisecond, "a book that %s must be unsubscribed and subscribed again", name)
			for i, method := range []string{"public/unsubscribe", "public/subscribe"} {
				r := venue.testRequests()[i]
				assert.Equalf(t, method, r.Method, "request %d should resubscribe the book", i)
				assert.JSONEqf(t, `{"channels":["`+channel+`"]}`, string(r.Params), "request %d should name the book's channel", i)
			}
		})
	}
	t.Run("keeps a book it cannot relay", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		fillDataHandler(t, ex)
		assert.ErrorContains(t, ex.wsHandleDerivativesOrderbook(t.Context(), new(stateConnection), channel, snapshot), "channel buffer is full", "a snapshot that cannot be relayed should be reported")
		change := testDerivativesNotification(channel, `{"type":"change","change_id":11,"prev_change_id":10,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088600,"bids":[["change",100,2]],"asks":[]}`)
		assert.ErrorContains(t, ex.wsHandleDerivativesOrderbook(t.Context(), new(stateConnection), channel, change), "channel buffer is full", "a change that cannot be relayed should be reported")
		book, err := ex.Websocket.Orderbook.GetOrderbook(testCoinPerpetual, asset.CoinMarginedFutures)
		require.NoError(t, err, "GetOrderbook must not error, as the book was applied before it was relayed")
		assert.Equal(t, int64(11), book.LastUpdateID, "a book that cannot be relayed should keep its changes")
		assert.ErrorContains(t, ex.wsHandleDerivativesOrderbook(t.Context(), new(stateConnection), groupedChannel, testDerivativesNotification(groupedChannel, `{"change_id":14,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088700,"bids":[[98,2]],"asks":[[102,3]]}`)), "channel buffer is full", "a grouped book that cannot be relayed should be reported")
	})
	for name, tc := range map[string]struct{ channel, data string }{
		"book":         {channel, `{"type":"snapshot","change_id":10,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088507,"bids":[["new",99,1],["new",100,1]],"asks":[]}`},
		"grouped book": {groupedChannel, `{"change_id":10,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088507,"bids":[[99,1],[100,1]],"asks":[]}`},
	} {
		t.Run("validates a "+name+" as configured", func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			ex.ValidateOrderbook = true
			assert.ErrorContainsf(t, ex.wsHandleDerivativesOrderbook(t.Context(), new(stateConnection), tc.channel, testDerivativesNotification(tc.channel, tc.data)), "pricing out of order", "a %s out of order should be refused while books are validated", name)
			ex.ValidateOrderbook = false
			assert.NoErrorf(t, ex.wsHandleDerivativesOrderbook(t.Context(), new(stateConnection), tc.channel, testDerivativesNotification(tc.channel, tc.data)), "a %s out of order should load while books are not validated", name)
		})
	}
	t.Run("invalidates a book sent a change that follows an earlier one", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(derivativesStreamsConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		require.NoError(t, ex.wsHandleDerivativesOrderbook(t.Context(), conn, channel, snapshot), "a snapshot must load")
		late := testDerivativesNotification(channel, `{"type":"change","change_id":12,"prev_change_id":9,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088600,"bids":[["change",100,2]],"asks":[]}`)
		assert.ErrorIs(t, ex.wsHandleDerivativesOrderbook(t.Context(), conn, channel, late), errDerivativesOrderbookOutOfSequence, "a change that follows one before the last applied should error")
		_, err = ex.Websocket.Orderbook.GetOrderbook(testCoinPerpetual, asset.CoinMarginedFutures)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "a book sent a change that follows one before the last applied should be invalidated")
	})
	t.Run("errors for books out of sequence or malformed", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(derivativesStreamsConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		require.NoError(t, ex.wsHandleDerivativesOrderbook(t.Context(), conn, channel, snapshot), "a snapshot must load")
		assert.ErrorIs(t, ex.wsHandleDerivativesOrderbook(t.Context(), conn, channel, gap), errDerivativesOrderbookOutOfSequence, "a change out of sequence should error")
		_, err = ex.Websocket.Orderbook.GetOrderbook(testCoinPerpetual, asset.CoinMarginedFutures)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "a book that missed a change should be invalidated")

		// The cases share ex and conn, so they run one at a time
		for name, tc := range map[string]struct {
			channel string
			data    string
			err     error
		}{
			"type":               {channel, `{"type":"replace","instrument_name":"BTC-PERPETUAL"}`, errDerivativesMalformedNotification},
			"instrument":         {"book.BTC-26DEC26.100ms", `{"type":"snapshot","instrument_name":"BTC-26DEC26"}`, errDerivativesUnknownInstrument},
			"grouped instrument": {"book.BTC-26DEC26.none.10.100ms", `{"instrument_name":"BTC-26DEC26"}`, errDerivativesUnknownInstrument},
			"data":               {channel, `[]`, errDerivativesMalformedNotification},
			"grouped data":       {groupedChannel, `[]`, errDerivativesMalformedNotification},
		} {
			t.Run(name, func(t *testing.T) {
				assert.ErrorIsf(t, ex.wsHandleDerivativesOrderbook(t.Context(), conn, tc.channel, testDerivativesNotification(tc.channel, tc.data)), tc.err, "wsHandleDerivativesOrderbook should error for a book notification's %s", name)
			})
		}
	})
}

func TestWebsocketHandleDerivativesTicker(t *testing.T) {
	t.Parallel()
	for instrument, exp := range map[string]*ticker.Price{
		"BTC-PERPETUAL":      {Pair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures},
		"BTC_USDC-PERPETUAL": {Pair: testUSDCPerpetual, AssetType: asset.USDCMarginedFutures},
	} {
		t.Run(instrument, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			exp.ExchangeName, exp.LastUpdated, exp.Last, exp.Close = ex.Name, time.UnixMilli(1792374088702), 82371, 82371
			require.NoError(t, ex.wsHandleDerivativesTicker(t.Context(), testDerivativesNotification("ticker."+instrument+".100ms", `{"instrument_name":"`+instrument+`","timestamp":1792374088702,"last_price":82371}`)), "wsHandleDerivativesTicker must not error")
			assert.Equal(t, []any{exp}, relayed[any](ex), "wsHandleDerivativesTicker should relay the ticker")
			stored, err := ticker.GetTicker(ex.Name, exp.Pair, exp.AssetType)
			require.NoError(t, err, "GetTicker must return the ticker stored")
			assert.Equal(t, exp, stored, "wsHandleDerivativesTicker should store the ticker")
		})
	}

	ex := newWebsocketTestExchange(t)
	ticks := func(data string) error {
		return ex.wsHandleDerivativesTicker(t.Context(), testDerivativesNotification("ticker.BTC-PERPETUAL.100ms", data))
	}
	assert.ErrorIs(t, ticks(`[]`), errDerivativesMalformedNotification, "wsHandleDerivativesTicker should error for malformed data")
	assert.ErrorIs(t, ticks(`{"instrument_name":"BTC-26DEC26"}`), errDerivativesUnknownInstrument, "wsHandleDerivativesTicker should error for an instrument no asset trades")
	assert.ErrorIs(t, ticks(`{"instrument_name":"BTC-PERPETUAL","best_bid_price":1,"best_ask_price":1}`), ticker.ErrBidEqualsAsk, "wsHandleDerivativesTicker should error for a ticker the store refuses")
	assert.Empty(t, relayed[any](ex), "wsHandleDerivativesTicker should relay no ticker it errors for")
	fillDataHandler(t, ex)
	assert.ErrorContains(t, ticks(`{"instrument_name":"BTC-PERPETUAL"}`), "channel buffer is full", "wsHandleDerivativesTicker should report a ticker it cannot relay")
}

func TestDerivativesTickerResponseTickerPrice(t *testing.T) {
	t.Parallel()
	full := DerivativesTickerResponse{
		InstrumentName: "BTC-PERPETUAL", Timestamp: testMarketDataMilli(1792374088702), BestBidPrice: 1, BestBidAmount: 2, BestAskPrice: 3, BestAskAmount: 4,
		LastPrice: 5, MarkPrice: 6, IndexPrice: 7, OpenInterest: 8, MinimumPrice: 9, MaximumPrice: 10,
		Stats: DerivativesTickerStats{High: 11, Low: 12, PriceChange: 13, Volume: 14, VolumeUSD: 15, VolumeNotional: 16},
	}
	price := ticker.Price{
		ExchangeName: "Coinbase", Pair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, LastUpdated: time.UnixMilli(1792374088702), Bid: 1, BidSize: 2,
		Ask: 3, AskSize: 4, Last: 5, Close: 5, MarkPrice: 6, IndexPrice: 7, OpenInterest: 8, High: 11, Low: 12, PercentChange24Hour: 13, BaseVolume: 14, QuoteVolume: 16,
	}
	withoutNotional, inDollars, usdcPrice := full, price, price
	withoutNotional.Stats.VolumeNotional, inDollars.QuoteVolume = 0, 15
	usdcPrice.Pair, usdcPrice.AssetType = testUSDCPerpetual, asset.USDCMarginedFutures
	for name, tc := range map[string]struct {
		tick DerivativesTickerResponse
		exp  ticker.Price
	}{
		"every field, the day's range from the statistics": {full, price},
		"without a notional volume":                        {withoutNotional, inDollars},
		"another pair and asset":                           {full, usdcPrice},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, &tc.exp, tc.tick.tickerPrice("Coinbase", tc.exp.Pair, tc.exp.AssetType), "tickerPrice should convert the ticker for the pair and asset it is passed")
		})
	}
}

func TestWebsocketHandleDerivativesTrades(t *testing.T) { //nolint:tparallel // the case saving trades sets the global database's config, so it runs alone
	const channel = "trades.BTC-PERPETUAL.100ms"
	buy := `{"trade_id":"453636740","instrument_name":"BTC-PERPETUAL","direction":"buy","price":82369.5,"amount":500,"timestamp":1792374090927}`
	exp := func(ex *Exchange) []any {
		return []any{[]trade.Data{{TID: "453636740", Exchange: ex.Name, CurrencyPair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Price: 82369.5, Amount: 500, Timestamp: time.UnixMilli(1792374090927)}}}
	}
	t.Run("passes the trades to the trade buffer", func(t *testing.T) {
		// Trades are only checked and saved with the database enabled, which every exchange shares
		previous := database.DB.GetConfig()
		require.NotNil(t, previous, "GetConfig must return the config the test package loaded")
		require.NoError(t, database.DB.SetConfig(&database.Config{Enabled: true}), "SetConfig must not error")
		t.Cleanup(func() {
			assert.NoError(t, database.DB.SetConfig(previous), "SetConfig should not error")
		})
		ex := newWebsocketTestExchange(t)
		ex.Features.Enabled.TradeFeed, ex.Features.Enabled.SaveTradeData = false, true
		// The trade buffer refuses a trade without a price, which shows the trades reach it
		notification := testDerivativesNotification(channel, `[{"instrument_name":"BTC-26DEC26"},{"trade_id":"1","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":500,"timestamp":1792374090927}]`)
		err := ex.wsHandleDerivativesTrades(t.Context(), notification)
		assert.ErrorContains(t, err, "received invalid trade data", "wsHandleDerivativesTrades should return the trade buffer's error for the trades passed to it")
		assert.ErrorIs(t, err, errDerivativesUnknownInstrument, "wsHandleDerivativesTrades should report a trade it cannot convert beside those it cannot save")
		assert.Empty(t, relayed[any](ex), "wsHandleDerivativesTrades should not relay trades with the trade feed off")
		ex.Features.Enabled.TradeFeed = true
		assert.ErrorContains(t, ex.wsHandleDerivativesTrades(t.Context(), notification), "received invalid trade data", "wsHandleDerivativesTrades should pass the trades to the trade buffer with the trade feed on too")
		assert.Len(t, relayed[[]trade.Data](ex), 1, "wsHandleDerivativesTrades should relay the trades with trade saving on too")
		ex.Features.Enabled.SaveTradeData = false
		err = ex.wsHandleDerivativesTrades(t.Context(), notification)
		require.ErrorIs(t, err, errDerivativesUnknownInstrument, "wsHandleDerivativesTrades must report a trade it cannot convert")
		assert.NotContains(t, err.Error(), "received invalid trade data", "wsHandleDerivativesTrades should save no trades with trade saving off")
		ex.Features.Enabled.SaveTradeData = true
		fillDataHandler(t, ex)
		err = ex.wsHandleDerivativesTrades(t.Context(), notification)
		assert.ErrorContains(t, err, "channel buffer is full", "wsHandleDerivativesTrades should report trades it cannot relay beside those it cannot save")
		assert.ErrorContains(t, err, "received invalid trade data", "wsHandleDerivativesTrades should pass the trades to the trade buffer though it cannot relay them")
	})
	t.Run("relays the trades", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		sell := `{"trade_id":"453636741","instrument_name":"BTC-PERPETUAL","direction":"sell","price":82369,"amount":10,"timestamp":1792374090928}`
		require.NoError(t, ex.wsHandleDerivativesTrades(t.Context(), testDerivativesNotification(channel, `[`+buy+`,`+sell+`]`)), "wsHandleDerivativesTrades must not error")
		got := relayed[[]trade.Data](ex)
		require.Len(t, got, 1, "wsHandleDerivativesTrades must relay a notification's trades together")
		assert.Equal(t, []trade.Data{
			{TID: "453636740", Exchange: ex.Name, CurrencyPair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Price: 82369.5, Amount: 500, Timestamp: time.UnixMilli(1792374090927)},
			{TID: "453636741", Exchange: ex.Name, CurrencyPair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, Side: order.Sell, Price: 82369, Amount: 10, Timestamp: time.UnixMilli(1792374090928)},
		}, got[0], "wsHandleDerivativesTrades should relay the trades with their taker's direction")
		fillDataHandler(t, ex)
		assert.ErrorContains(t, ex.wsHandleDerivativesTrades(t.Context(), testDerivativesNotification(channel, `[`+buy+`]`)), "channel buffer is full", "wsHandleDerivativesTrades should report trades it cannot relay")
	})
	for name, tc := range map[string]struct {
		trade string
		err   error
	}{
		"instrument": {`{"instrument_name":"BTC-26DEC26","direction":"buy"}`, errDerivativesUnknownInstrument},
		"direction":  {`{"instrument_name":"BTC-PERPETUAL","direction":"hold"}`, order.ErrSideIsInvalid},
	} {
		t.Run("reports a bad "+name+" and relays the other trades", func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			assert.ErrorIsf(t, ex.wsHandleDerivativesTrades(t.Context(), testDerivativesNotification(channel, `[`+tc.trade+`]`)), tc.err, "wsHandleDerivativesTrades should error for a trade's bad %s", name)
			assert.Empty(t, relayed[any](ex), "wsHandleDerivativesTrades should relay nothing without a trade it can convert")
			assert.ErrorIsf(t, ex.wsHandleDerivativesTrades(t.Context(), testDerivativesNotification(channel, `[`+tc.trade+`,`+buy+`]`)), tc.err, "wsHandleDerivativesTrades should error for a trade's bad %s beside a good trade", name)
			assert.Equalf(t, exp(ex), relayed[any](ex), "wsHandleDerivativesTrades should relay the trades beside one with a bad %s", name)
		})
	}
	t.Run("reports every trade it cannot convert or relay", func(t *testing.T) {
		t.Parallel()
		for name, unconverted := range map[string]string{
			"unknown instrument first": `{"instrument_name":"BTC-26DEC26","direction":"buy"},{"instrument_name":"BTC-PERPETUAL","direction":"hold"}`,
			"unknown direction first":  `{"instrument_name":"BTC-PERPETUAL","direction":"hold"},{"instrument_name":"BTC-26DEC26","direction":"buy"}`,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketTestExchange(t)
				fillDataHandler(t, ex)
				err := ex.wsHandleDerivativesTrades(t.Context(), testDerivativesNotification(channel, `[`+unconverted+`,`+buy+`]`))
				assert.ErrorIs(t, err, errDerivativesUnknownInstrument, "wsHandleDerivativesTrades should report the unknown instrument beside the other errors")
				assert.ErrorIs(t, err, order.ErrSideIsInvalid, "wsHandleDerivativesTrades should report the unknown direction beside the other errors")
				assert.ErrorContains(t, err, "channel buffer is full", "wsHandleDerivativesTrades should report the trade it cannot relay beside the other errors")
			})
		}
	})
	t.Run("follows the trade feed and trade saving settings", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		malformed := testDerivativesNotification(channel, `{}`)
		assert.ErrorIs(t, ex.wsHandleDerivativesTrades(t.Context(), malformed), errDerivativesMalformedNotification, "wsHandleDerivativesTrades should error for malformed data")
		ex.Features.Enabled.TradeFeed = false
		assert.NoError(t, ex.wsHandleDerivativesTrades(t.Context(), malformed), "trades should be ignored when neither the trade feed nor trade saving is on")
		ex.Features.Enabled.SaveTradeData = true
		assert.ErrorIs(t, ex.wsHandleDerivativesTrades(t.Context(), malformed), errDerivativesMalformedNotification, "trades should be read when trade saving alone is on")
	})
}

func TestWebsocketHandleDerivativesIncrementalTicker(t *testing.T) {
	t.Parallel()
	const channel = "incremental_ticker.BTC-PERPETUAL"
	t.Run("merges each change onto the last snapshot", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		for i, tc := range []struct {
			data string
			exp  ticker.Price
		}{
			{`{"type":"snapshot","timestamp":1792374088707,"last_price":1,"mark_price":2,"best_ask_amount":3}`, ticker.Price{Last: 1, Close: 1, MarkPrice: 2, AskSize: 3, LastUpdated: time.UnixMilli(1792374088707)}},
			{`{"type":"change","timestamp":1792374088807,"last_price":4}`, ticker.Price{Last: 4, Close: 4, MarkPrice: 2, AskSize: 3, LastUpdated: time.UnixMilli(1792374088807)}},
			{`{"type":"change","timestamp":1792374088907,"best_ask_amount":null}`, ticker.Price{Last: 4, Close: 4, MarkPrice: 2, LastUpdated: time.UnixMilli(1792374088907)}},
			{`{"type":"snapshot","timestamp":1792374089007,"mark_price":5}`, ticker.Price{MarkPrice: 5, LastUpdated: time.UnixMilli(1792374089007)}},
			{`{"type":"snapshot","timestamp":1792374089107,"stats":{"high":15,"low":8}}`, ticker.Price{High: 15, Low: 8, LastUpdated: time.UnixMilli(1792374089107)}},
			{`{"type":"change","timestamp":1792374089207,"stats":{"low":7}}`, ticker.Price{High: 15, Low: 7, LastUpdated: time.UnixMilli(1792374089207)}},
		} {
			require.NoErrorf(t, ex.wsHandleDerivativesIncrementalTicker(t.Context(), channel, testDerivativesNotification(channel, tc.data)), "wsHandleDerivativesIncrementalTicker must not error for notification %d", i)
			tc.exp.ExchangeName, tc.exp.Pair, tc.exp.AssetType = ex.Name, testCoinPerpetual, asset.CoinMarginedFutures
			assert.Equalf(t, []any{&tc.exp}, relayed[any](ex), "wsHandleDerivativesIncrementalTicker should relay the ticker merged up to notification %d", i)
			stored, err := ticker.GetTicker(ex.Name, testCoinPerpetual, asset.CoinMarginedFutures)
			require.NoErrorf(t, err, "GetTicker must return the ticker stored for notification %d", i)
			assert.Equalf(t, &tc.exp, stored, "wsHandleDerivativesIncrementalTicker should store the ticker merged up to notification %d", i)
		}
	})
	t.Run("merges a change onto its own instrument's snapshot", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		// The change is to the instrument loaded first, so the others' snapshots come after its own
		snapshots := []struct{ instrument, mark string }{{"BTC-PERPETUAL", "2"}, {"ETH-PERPETUAL", "3"}, {"BTC_USDC-PERPETUAL", "5"}}
		for _, s := range snapshots {
			c := "incremental_ticker." + s.instrument
			require.NoErrorf(t, ex.wsHandleDerivativesIncrementalTicker(t.Context(), c, testDerivativesNotification(c, `{"type":"snapshot","timestamp":1792374088707,"last_price":1,"mark_price":`+s.mark+`}`)), "a snapshot must load for %s", s.instrument)
		}
		require.Len(t, relayed[any](ex), len(snapshots), "every snapshot must be relayed")
		change := testDerivativesNotification(channel, `{"type":"change","timestamp":1792374088807,"last_price":4}`)
		require.NoError(t, ex.wsHandleDerivativesIncrementalTicker(t.Context(), channel, change), "wsHandleDerivativesIncrementalTicker must not error for a change that follows another instrument's snapshot")
		assert.Equal(t, []any{&ticker.Price{ExchangeName: ex.Name, Pair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, Last: 4, Close: 4, MarkPrice: 2, LastUpdated: time.UnixMilli(1792374088807)}}, relayed[any](ex), "wsHandleDerivativesIncrementalTicker should merge a change onto its instrument's snapshot")
		fillDataHandler(t, ex)
		assert.ErrorContains(t, ex.wsHandleDerivativesIncrementalTicker(t.Context(), channel, change), "channel buffer is full", "wsHandleDerivativesIncrementalTicker should report a ticker it cannot relay")
	})
	t.Run("errors for incremental tickers it cannot merge", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		handle := func(channel, data string) error {
			return ex.wsHandleDerivativesIncrementalTicker(t.Context(), channel, testDerivativesNotification(channel, data))
		}
		assert.ErrorIs(t, handle(channel, `{"type":"change","instrument_name":"BTC-PERPETUAL","best_ask_amount":1}`), errDerivativesNoTickerSnapshot, "a change before its snapshot should error")
		assert.ErrorIs(t, handle("incremental_ticker.BTC-26DEC26", `{"type":"snapshot"}`), errDerivativesUnknownInstrument, "an unknown instrument's ticker should error")
		assert.ErrorIs(t, handle(channel, `[]`), errDerivativesMalformedNotification, "a malformed ticker should error")
		require.NoError(t, handle(channel, `{"type":"snapshot","instrument_name":"BTC-PERPETUAL","timestamp":1792374088707,"best_ask_amount":1}`), "a snapshot must load")
		assert.ErrorIs(t, handle(channel, `{"type":"change","best_ask_amount":"x"}`), errDerivativesMalformedNotification, "a malformed change should error")
		require.Len(t, relayed[any](ex), 1, "only the snapshot must be relayed")
		assert.ErrorIs(t, handle(channel, `{"type":"change","best_bid_price":1,"best_ask_price":1}`), ticker.ErrBidEqualsAsk, "a ticker the store refuses should error")
		assert.Empty(t, relayed[any](ex), "a ticker the store refuses should not be relayed")
	})
}

func TestDerivativesWebsocketIncrementalTickerTickerPrice(t *testing.T) {
	t.Parallel()
	full := DerivativesWebsocketIncrementalTicker{
		InstrumentName: "BTC-PERPETUAL", Timestamp: testMarketDataMilli(1792374088702), BestBidPrice: new(1.0), BestBidAmount: new(2.0), BestAskPrice: new(3.0), BestAskAmount: new(4.0),
		LastPrice: new(5.0), MarkPrice: new(6.0), IndexPrice: new(7.0), OpenInterest: new(8.0), MinimumPrice: new(9.0), MaximumPrice: new(10.0),
		Stats: DerivativesWebsocketIncrementalTickerStats{High: new(11.0), Low: new(12.0), PriceChange: new(13.0), Volume: new(14.0), VolumeUSD: new(15.0), VolumeNotional: new(16.0)},
	}
	price := ticker.Price{
		ExchangeName: "Coinbase", Pair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, LastUpdated: time.UnixMilli(1792374088702), Bid: 1, BidSize: 2,
		Ask: 3, AskSize: 4, Last: 5, Close: 5, MarkPrice: 6, IndexPrice: 7, OpenInterest: 8, High: 11, Low: 12, PercentChange24Hour: 13, BaseVolume: 14, QuoteVolume: 16,
	}
	withoutNotional, inDollars, usdcPrice := full, price, price
	withoutNotional.Stats.VolumeNotional, inDollars.QuoteVolume = nil, 15
	usdcPrice.Pair, usdcPrice.AssetType = testUSDCPerpetual, asset.USDCMarginedFutures
	for name, tc := range map[string]struct {
		tick DerivativesWebsocketIncrementalTicker
		exp  ticker.Price
	}{
		"every field a full ticker's conversion does": {full, price},
		"without a notional volume":                   {withoutNotional, inDollars},
		"another pair and asset":                      {full, usdcPrice},
		"fields not sent or cleared": {
			DerivativesWebsocketIncrementalTicker{Timestamp: testMarketDataMilli(1792374088702)},
			ticker.Price{ExchangeName: "Coinbase", Pair: testCoinPerpetual, AssetType: asset.CoinMarginedFutures, LastUpdated: time.UnixMilli(1792374088702)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, &tc.exp, tc.tick.tickerPrice("Coinbase", tc.exp.Pair, tc.exp.AssetType), "tickerPrice should convert the ticker for the pair and asset it is passed, giving zero for a field it lacks")
		})
	}
}

func TestWebsocketHandleDerivativesCandle(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	const channel = "chart.trades.BTC-PERPETUAL.60"
	require.NoError(t, ex.wsHandleDerivativesCandle(t.Context(), channel, testDerivativesNotification(channel, `{"tick":1792371600000,"open":1,"high":4,"low":0.5,"close":2,"volume":3,"cost":6}`)), "wsHandleDerivativesCandle must not error")
	exp := kline.Item{
		Exchange: ex.Name, Pair: testCoinPerpetual, Asset: asset.CoinMarginedFutures, Interval: kline.OneHour,
		Candles: []kline.Candle{{Time: time.UnixMilli(1792371600000), Open: 1, High: 4, Low: 0.5, Close: 2, Volume: 3}},
	}
	assert.Equal(t, []any{exp}, relayed[any](ex), "wsHandleDerivativesCandle should relay the candle with its channel's instrument and resolution")
	fillDataHandler(t, ex)
	assert.ErrorContains(t, ex.wsHandleDerivativesCandle(t.Context(), channel, testDerivativesNotification(channel, `{}`)), "channel buffer is full", "wsHandleDerivativesCandle should report a candle it cannot relay")

	for name, tc := range map[string]struct {
		channel string
		data    string
		err     error
	}{
		"channel":       {"chart.trades.BTC-PERPETUAL", `{}`, errDerivativesMalformedNotification},
		"other channel": {"trades.BTC-PERPETUAL.1", `{}`, errDerivativesMalformedNotification},
		"resolution":    {"chart.trades.BTC-PERPETUAL.7", `{}`, kline.ErrUnsupportedInterval},
		"instrument":    {"chart.trades.BTC-26DEC26.1", `{}`, errDerivativesUnknownInstrument},
		"no instrument": {"chart.trades..1", `{}`, errDerivativesUnknownInstrument},
		"data":          {"chart.trades.BTC-PERPETUAL.1", `[]`, errDerivativesMalformedNotification},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			assert.ErrorIsf(t, ex.wsHandleDerivativesCandle(t.Context(), tc.channel, testDerivativesNotification(tc.channel, tc.data)), tc.err, "wsHandleDerivativesCandle should error for a candle's bad %s", name)
			assert.Emptyf(t, relayed[any](ex), "wsHandleDerivativesCandle should relay nothing for a candle's bad %s", name)
		})
	}

	t.Run("an instrument with a dot in its name", func(t *testing.T) {
		t.Parallel()
		const channel = "chart.trades.BTC.B-PERPETUAL.60"
		ex := newWebsocketTestExchange(t)
		require.NoError(t, ex.wsHandleDerivativesCandle(t.Context(), channel, testDerivativesNotification(channel, `{}`)), "wsHandleDerivativesCandle must not error for an instrument with a dot in its name")
		got := relayed[kline.Item](ex)
		require.Len(t, got, 1, "wsHandleDerivativesCandle must relay the candle")
		assert.Equal(t, "BTC.B-PERPETUAL", got[0].Pair.String(), "wsHandleDerivativesCandle should take the instrument up to the channel's last part")
		assert.Equal(t, kline.OneHour, got[0].Interval, "wsHandleDerivativesCandle should take the channel's last part as its resolution")
	})
}

func TestWebsocketDerivativesResubscribe(t *testing.T) {
	t.Parallel()
	if !mockTests {
		t.Skip("the mock gateway websocket records the requests sent; live tests have none")
	}
	ex, venue := newDerivativesWebsocketTestExchange(t)
	conn, err := ex.Websocket.GetConnection(derivativesStreamsConnection)
	require.NoError(t, err, "GetConnection must not error")
	s := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: "book.BTC-PERPETUAL.100ms", Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{testCoinPerpetual}}
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
	require.NoError(t, conn.Subscriptions().Add(s), "Add must not error")
	ex.wsDerivativesResubscribe(t.Context(), conn, "book.ETH-PERPETUAL.100ms")
	ex.wsDerivativesResubscribe(t.Context(), conn, s.QualifiedChannel)
	assert.Eventually(t, func() bool {
		return len(venue.requestsFor("public/unsubscribe")) == 1 && len(venue.requestsFor("public/subscribe")) == 1
	}, 30*time.Second, time.Millisecond, "wsDerivativesResubscribe should unsubscribe and subscribe the channel again")
}

func TestDerivativesQuoteVolume(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 2.5, derivativesQuoteVolume(1, 2.5), "derivativesQuoteVolume should prefer the notional volume")
	assert.Equal(t, 1.0, derivativesQuoteVolume(1, 0), "derivativesQuoteVolume should fall back to the USD volume")
}

func TestDerivativesBookLevels(t *testing.T) {
	t.Parallel()
	assert.Equal(t, orderbook.Levels{{Price: 1, Amount: 2}}, derivativesBookLevels([]DerivativesOrderBookLevel{{Price: 1, Amount: 2}, {Amount: 3}}), "derivativesBookLevels should leave out a level at a zero price")
}

func TestDerivativesBookChangeLevels(t *testing.T) {
	t.Parallel()
	changes := []DerivativesWebsocketOrderbookChange{{Action: "new", Price: 1, Amount: 2}, {Action: derivativesBookDelete, Price: 3, Amount: 4}, {Action: "change", Price: 5, Amount: 6}}
	levels := orderbook.Levels{{Price: 1, Amount: 2}, {Price: 3}, {Price: 5, Amount: 6}}
	for name, n := range map[string]int{"a deletion last": 2, "a change after a deletion": 3} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, levels[:n], derivativesBookChangeLevels(changes[:n]), "derivativesBookChangeLevels should zero a deleted level's amount alone")
		})
	}
}

func TestDerivativesWebsocketOrderbookChangeUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var change DerivativesWebsocketOrderbookChange
	require.NoError(t, json.Unmarshal([]byte(`["change",82378.7,1.914]`), &change), "a book change must decode")
	assert.Equal(t, DerivativesWebsocketOrderbookChange{Action: "change", Price: 82378.7, Amount: 1.914}, change, "a book change should decode from its tuple")
	assert.ErrorIs(t, json.Unmarshal([]byte(`["change",1]`), &change), errInvalidTuple, "a book change with too few elements should error")
}

func TestDerivativesWebsocketInstrumentCreationUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var creation DerivativesWebsocketInstrumentCreation
	require.NoError(t, json.Unmarshal([]byte(`{"instrument_name":"BTC-27NOV26-60000-C","kind":"option","timestamp":1792374088702}`), &creation), "an instrument creation must decode")
	assert.Equal(t, "BTC-27NOV26-60000-C", creation.InstrumentName, "the instrument should decode")
	assert.Equal(t, testMarketDataMilli(1792374088702), creation.Timestamp, "the notification's timestamp should decode")
	assert.Error(t, json.Unmarshal([]byte(`[]`), &creation), "a malformed instrument should error")
	assert.Error(t, json.Unmarshal([]byte(`{"instrument_name":"x","timestamp":"y"}`), &creation), "a malformed timestamp should error")
}
