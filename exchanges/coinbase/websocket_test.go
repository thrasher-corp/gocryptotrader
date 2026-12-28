package coinbase

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/config/versions"
	migration "github.com/thrasher-corp/gocryptotrader/config/versions/v25"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/configversion"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/types"
)

var (
	testETHUSD  = currency.NewPair(currency.ETH, currency.USD)
	testETHUSDC = currency.NewPair(currency.ETH, currency.USDC)
	// testFuturesPair is the US derivatives perpetual style future the websocket fixtures stream
	testFuturesPair = currency.NewPairWithDelimiter("BIP", "20DEC30-CDE", currency.DashDelimiter)
	// testUSDCPerpetual and testCoinPerpetual are a perpetual of each gateway asset
	testUSDCPerpetual = currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.UnderscoreDelimiter)
	testCoinPerpetual = currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
)

// testWebsocketPairs are each asset's pairs in the websocket tests: the fixtures' spot pairs, ETH-USDC streaming as
// ETH-USD, and their future, and a perpetual of each gateway asset
var testWebsocketPairs = map[asset.Item]currency.Pairs{
	asset.Spot:                {currency.NewBTCUSD(), testETHUSD, testETHUSDC},
	asset.Futures:             {testFuturesPair},
	asset.USDCMarginedFutures: {testUSDCPerpetual},
	asset.CoinMarginedFutures: {testCoinPerpetual},
}

var websocketTestExchanges atomic.Uint64

// newWebsocketTestExchange returns an exchange with credentials, the trade feed on and the websocket test pairs
// available and enabled, so its handlers store and relay what the fixtures stream. Its name is its own, as the ticker
// store is global and keeps what an earlier run of the test stored under the same one
func newWebsocketTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, setupTestExchange(ex), "setupTestExchange must not error")
	ex.Name = t.Name() + "-" + strconv.FormatUint(websocketTestExchanges.Add(1), 10)
	sharedtestvalues.SetTestCredentials(ex, testCredentials(t))
	ex.Features.Enabled.TradeFeed = true
	for a, pairs := range testWebsocketPairs {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, false), "StorePairs must not error for available %s pairs", a)
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, true), "StorePairs must not error for enabled %s pairs", a)
		require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, true), "SetAssetEnabled must not error for %s", a)
	}
	return ex
}

// websocketFixture returns a websocket fixture's messages, one a line
func websocketFixture(tb testing.TB, name string) [][]byte {
	tb.Helper()
	f, err := os.Open("testdata/" + name)
	require.NoError(tb, err, "the websocket fixture must open")
	defer f.Close()
	var messages [][]byte
	s := bufio.NewScanner(f)
	s.Buffer(nil, 1<<20)
	for s.Scan() {
		messages = append(messages, bytes.Clone(s.Bytes()))
	}
	require.NoError(tb, s.Err(), "the websocket fixture must read")
	return messages
}

// replayWebsocketFixture handles every message of a fixture on a connection, returning the errors handling them
func replayWebsocketFixture(t *testing.T, ex *Exchange, conn websocket.Connection, name string) []error {
	t.Helper()
	var errs []error
	for _, message := range websocketFixture(t, name) {
		if err := awaitHandled(t, func(ctx context.Context) error { return ex.wsHandleData(ctx, conn, message) }); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// handleUser has the user channel handle a message, failing the test rather than blocking when the handler never
// returns
func handleUser(t *testing.T, ex *Exchange, envelope *WebsocketEnvelope) error {
	t.Helper()
	return awaitHandled(t, func(ctx context.Context) error { return ex.wsHandleUser(ctx, envelope) })
}

// awaitHandled returns a handler's error, failing the test rather than blocking when the handler never returns, as one
// left waiting for a relay lock held for good would
func awaitHandled(t *testing.T, handle func(context.Context) error) error {
	t.Helper()
	ctx := t.Context()
	handled := make(chan error, 1)
	go func() { handled <- handle(ctx) }()
	select {
	case err := <-handled:
		return err
	case <-time.After(30 * time.Second):
		require.FailNow(t, "the handler must return")
		return nil
	}
}

// relayed drains what the exchange has relayed so far, returning the payloads of one type and leaving out the order
// book depths every book change relays
func relayed[T any](ex *Exchange) []T {
	var got []T
	for {
		select {
		case p := <-ex.Websocket.DataHandler.C:
			if v, ok := p.Data.(T); ok {
				got = append(got, v)
			}
		default:
			return got
		}
	}
}

// mustParseTime parses an RFC 3339 time as the websocket messages send it
func mustParseTime(tb testing.TB, value string) time.Time {
	tb.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, value)
	require.NoError(tb, err, "the time must parse")
	return parsed
}

// fillDataHandler fills an exchange's data handler, so relaying anything more errors
func fillDataHandler(t *testing.T, ex *Exchange) {
	t.Helper()
	relay := ex.Websocket.DataHandler
	for range cap(relay.C) - len(relay.C) {
		require.NoError(t, relay.Send(t.Context(), nil), "Send must not error until the data handler is full")
	}
}

func TestWebsocketHandleTicker(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	conn, err := ex.Websocket.CreateTestConnection(websocketMarketDataConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	errs := replayWebsocketFixture(t, ex, conn, "wsPublic.jsonl")
	require.Len(t, errs, 1, "replaying the public fixture must error only for its refused request")
	assert.ErrorIs(t, errs[0], errWebsocketRequestRefused, "a refusal no request awaits should be reported")
	tickers := relayed[[]ticker.Price](ex)
	assert.Len(t, tickers, 12, "each ticker message should relay its processed tickers")

	// A batched ticker keeps the best bid and ask of the pair's stored ticker
	exp := map[currency.Pair]ticker.Price{
		currency.NewBTCUSD(): {
			Last: 82376.79, High: 82454.5, Low: 80564.57, BaseVolume: 3073.57853188, PercentChange24Hour: 1.03951611004047,
			Bid: 82376.78, BidSize: 0.08497946, Ask: 82376.79, AskSize: 0.00030548,
			Pair: currency.NewBTCUSD(), AssetType: asset.Spot, LastUpdated: mustParseTime(t, "2026-10-19T01:25:16.611395438Z"),
		},
		testETHUSD: {
			Last: 2419.76, High: 2427.05, Low: 2325.48, BaseVolume: 50262.27255631, PercentChange24Hour: 0.53889205123837,
			Bid: 2420.02, BidSize: 1.22931395, Ask: 2420.1, AskSize: 0.001,
			Pair: testETHUSD, AssetType: asset.Spot, LastUpdated: mustParseTime(t, "2026-10-19T01:25:16.01220171Z"),
		},
		testFuturesPair: {
			Last: 82400, High: 82470, Low: 80620, BaseVolume: 135507, PercentChange24Hour: 1.02991662579696,
			Bid: 82405, BidSize: 100, Ask: 82415, AskSize: 5,
			Pair: testFuturesPair, AssetType: asset.Futures, LastUpdated: mustParseTime(t, "2026-10-19T01:25:19.2223531Z"),
		},
	}
	// ETH-USDC streams as ETH-USD
	eth := exp[testETHUSD]
	eth.Pair = testETHUSDC
	exp[testETHUSDC] = eth
	for p, want := range exp {
		t.Run(p.String(), func(t *testing.T) {
			t.Parallel()
			want.ExchangeName = ex.Name
			got, err := ticker.GetTicker(ex.Name, p, want.AssetType)
			require.NoErrorf(t, err, "GetTicker must not error for %s", p)
			assert.Equalf(t, &want, got, "the stored %s ticker should be the last streamed", p)
		})
	}

	t.Run("handles a batch without a stored ticker", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		_, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
		require.ErrorIs(t, err, ticker.ErrTickerNotFound, "the store must hold no ticker yet")
		envelope := &WebsocketEnvelope{
			Channel:   ChannelTickerBatch,
			Timestamp: mustParseTime(t, "2026-10-19T01:25:15.786603825Z"),
			Events:    json.RawMessage(`[{"type":"snapshot","tickers":[{"type":"ticker","product_id":"BTC-USD","price":"82371.43","volume_24_h":"3073.57853188","low_24_h":"80564.57","high_24_h":"82454.5","low_52_w":"57717.55","high_52_w":"116410.06","price_percent_chg_24_h":"1.03294178484098"}]}]`),
		}
		require.NoError(t, ex.wsHandleTicker(t.Context(), envelope), "wsHandleTicker must not error")
		got, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
		require.NoError(t, err, "GetTicker must not error")
		exp := &ticker.Price{
			Last: 82371.43, High: 82454.5, Low: 80564.57, BaseVolume: 3073.57853188, PercentChange24Hour: 1.03294178484098,
			Pair: currency.NewBTCUSD(), AssetType: asset.Spot, ExchangeName: ex.Name, LastUpdated: envelope.Timestamp,
		}
		assert.Equal(t, exp, got, "a batched ticker without a stored ticker should store no best bid or ask")

		envelope.Events = json.RawMessage(`[{"type":"update","tickers":[{"type":"ticker","product_id":"NOPE-USD","price":"1"}]}]`)
		assert.ErrorIs(t, ex.wsHandleTicker(t.Context(), envelope), errWebsocketUnknownProduct, "wsHandleTicker should error for an unknown product")
		assert.Empty(t, relayed[[]ticker.Price](ex)[1:], "wsHandleTicker should relay nothing when no ticker is processed")
		envelope.Events = json.RawMessage(`[{"tickers":{}}]`)
		assert.Error(t, ex.wsHandleTicker(t.Context(), envelope), "wsHandleTicker should error for malformed events")
	})

	t.Run("keeps the stored quote volume", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		// A REST ticker stored the quote volume the websocket's ticker leaves out
		_, err := ex.processMergedTickers([]ticker.Price{{ExchangeName: ex.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Last: 82400, QuoteVolume: 12345, LastUpdated: time.Now()}}, false, false)
		require.NoError(t, err, "processMergedTickers must not error for a REST ticker")
		envelope := &WebsocketEnvelope{
			Channel:   wsChannelTicker,
			Timestamp: time.Now(),
			Events:    json.RawMessage(`[{"type":"update","tickers":[{"type":"ticker","product_id":"BTC-USD","price":"82410","volume_24_h":"100","low_24_h":"80000","high_24_h":"83000","price_percent_chg_24_h":"1","best_bid":"82409","best_bid_quantity":"1","best_ask":"82411","best_ask_quantity":"2"}]}]`),
		}
		require.NoError(t, ex.wsHandleTicker(t.Context(), envelope), "wsHandleTicker must not error")
		tick, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
		require.NoError(t, err, "GetTicker must not error")
		assert.Equal(t, 82410.0, tick.Last, "wsHandleTicker should store the websocket's last price")
		assert.Equal(t, 82409.0, tick.Bid, "wsHandleTicker should store the websocket's best bid")
		assert.Equal(t, 12345.0, tick.QuoteVolume, "wsHandleTicker should keep the stored quote volume the websocket's ticker leaves out")
	})

	t.Run("clears a best bid and ask a ticker leaves out", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		envelope := &WebsocketEnvelope{
			Channel:   wsChannelTicker,
			Timestamp: time.Now(),
			Events:    json.RawMessage(`[{"tickers":[{"product_id":"BTC-USD","price":"82410","best_bid":"82409","best_ask":"82411"}]}]`),
		}
		require.NoError(t, ex.wsHandleTicker(t.Context(), envelope), "wsHandleTicker must not error")
		envelope.Timestamp = envelope.Timestamp.Add(time.Second)
		envelope.Events = json.RawMessage(`[{"tickers":[{"product_id":"BTC-USD","price":"82412"}]}]`)
		require.NoError(t, ex.wsHandleTicker(t.Context(), envelope), "wsHandleTicker must not error for a ticker without a best bid or ask")
		tick, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
		require.NoError(t, err, "GetTicker must not error")
		assert.Equal(t, 82412.0, tick.Last, "wsHandleTicker should store the later ticker")
		assert.Zero(t, tick.Bid, "wsHandleTicker should keep no best bid a ticker outside a batch leaves out")
		assert.Zero(t, tick.Ask, "wsHandleTicker should keep no best ask a ticker outside a batch leaves out")
	})

	const refusedTicker = `{"product_id":"BTC-USD","best_bid":"1","best_ask":"1"}`
	for name, tc := range map[string]struct {
		events  string
		stored  []string
		errs    []error
		unknown []string
	}{
		"every ticker but an unknown product's": {
			events: `[{"tickers":[{"product_id":"BTC-USD","price":"82410"},{"product_id":"NOPE-USD","price":"1"},{"product_id":"BIP-20DEC30-CDE","price":"82400"}]},{"tickers":[{"product_id":"ETH-USD","price":"2420"}]}]`,
			// ETH-USD's ticker is ETH-USDC's too
			stored:  []string{"BTC-USD", "BIP-20DEC30-CDE", "ETH-USD", "ETH-USDC"},
			errs:    []error{errWebsocketUnknownProduct},
			unknown: []string{"NOPE-USD"},
		},
		"the ticker beside an unknown product and one the store refuses": {
			events:  `[{"tickers":[{"product_id":"NOPE-USD","price":"1"},` + refusedTicker + `,{"product_id":"BIP-20DEC30-CDE","price":"82401"}]}]`,
			stored:  []string{"BIP-20DEC30-CDE"},
			errs:    []error{errWebsocketUnknownProduct, ticker.ErrBidEqualsAsk},
			unknown: []string{"NOPE-USD"},
		},
		"nothing for a ticker the store refuses": {
			events: `[{"tickers":[` + refusedTicker + `]}]`,
			errs:   []error{ticker.ErrBidEqualsAsk},
		},
		"nothing for an unknown product and a ticker the store refuses": {
			events:  `[{"tickers":[{"product_id":"NOPE-USD","price":"1"},` + refusedTicker + `]}]`,
			errs:    []error{errWebsocketUnknownProduct, ticker.ErrBidEqualsAsk},
			unknown: []string{"NOPE-USD"},
		},
		"nothing for two unknown products": {
			events:  `[{"tickers":[{"product_id":"NOPE-USD","price":"1"},{"product_id":"NADA-USD","price":"1"}]}]`,
			errs:    []error{errWebsocketUnknownProduct},
			unknown: []string{"NOPE-USD", "NADA-USD"},
		},
	} {
		t.Run("relays "+name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			err := ex.wsHandleTicker(t.Context(), &WebsocketEnvelope{Channel: wsChannelTicker, Timestamp: time.Now(), Events: json.RawMessage(tc.events)})
			for _, exp := range tc.errs {
				assert.ErrorIs(t, err, exp, "wsHandleTicker should report every ticker it cannot store")
			}
			for _, productID := range tc.unknown {
				assert.ErrorContains(t, err, productID, "wsHandleTicker should name every unknown product")
			}
			got := relayed[any](ex)
			if len(tc.stored) == 0 {
				assert.Empty(t, got, "wsHandleTicker should relay no empty batch")
				return
			}
			require.Len(t, got, 1, "wsHandleTicker must relay a message's tickers together")
			tickers, ok := got[0].([]ticker.Price)
			require.True(t, ok, "wsHandleTicker must relay tickers")
			products := make([]string, len(tickers))
			for i := range tickers {
				products[i] = tickers[i].Pair.Format(productIDFormat).String()
			}
			assert.ElementsMatch(t, tc.stored, products, "wsHandleTicker should relay every event's tickers but those it cannot store")
		})
	}

	t.Run("reports tickers it cannot relay", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		fillDataHandler(t, ex)
		err := ex.wsHandleTicker(t.Context(), &WebsocketEnvelope{
			Channel:   wsChannelTicker,
			Timestamp: time.Now(),
			Events:    json.RawMessage(`[{"tickers":[{"product_id":"NOPE-USD","price":"1"},{"product_id":"BTC-USD","price":"82411"}]}]`),
		})
		assert.ErrorContains(t, err, "channel buffer is full", "wsHandleTicker should report tickers it cannot relay")
		assert.ErrorIs(t, err, errWebsocketUnknownProduct, "wsHandleTicker should report an unknown product beside tickers it cannot relay")
	})
}

func TestWebsocketHandleLevel2(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	conn, err := ex.Websocket.CreateTestConnection(websocketMarketDataConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	require.Len(t, replayWebsocketFixture(t, ex, conn, "wsPublic.jsonl"), 1, "replaying the public fixture must error only for its refused request")

	type book struct {
		bids, asks  orderbook.Levels
		lastUpdated time.Time
	}
	eth := book{
		bids:        orderbook.Levels{{Price: 2420.09, Amount: 2.77133332}, {Price: 2420.08, Amount: 1}, {Price: 2420.07, Amount: 1.87040069}, {Price: 2420.06, Amount: 1}, {Price: 2420.01, Amount: 0.4298574}, {Price: 2419.55, Amount: 3.44595938}, {Price: 2419.54, Amount: 3.75436}},
		asks:        orderbook.Levels{{Price: 2420.1, Amount: 0.00122657}, {Price: 2420.17, Amount: 0.00000035}, {Price: 2420.37, Amount: 0.00000035}, {Price: 2420.39, Amount: 1.11060355}, {Price: 2420.4, Amount: 1.86030745}, {Price: 2420.67, Amount: 0.00000035}},
		lastUpdated: mustParseTime(t, "2026-10-19T01:25:16.89160381Z"),
	}
	exp := map[asset.Item]map[currency.Pair]book{
		asset.Spot: {
			currency.NewBTCUSD(): {
				bids:        orderbook.Levels{{Price: 82385, Amount: 0.0183}, {Price: 82384.24, Amount: 0.03}, {Price: 82384.22, Amount: 0.03}, {Price: 82383.89, Amount: 0.00017467}, {Price: 82380.41, Amount: 0.04349756}, {Price: 82367.01, Amount: 0.57223519}, {Price: 82367, Amount: 0.7}, {Price: 82363.33, Amount: 0.00121229}, {Price: 82363.02, Amount: 0.2837802}, {Price: 82360.84, Amount: 0.04906645}, {Price: 82140.53, Amount: 0.00583}, {Price: 81711.18, Amount: 0.00583}},
				asks:        orderbook.Levels{{Price: 82385.01, Amount: 0.01820742}, {Price: 82385.86, Amount: 0.03919461}, {Price: 82385.87, Amount: 0.03919461}, {Price: 82386.59, Amount: 0.024}, {Price: 82389.77, Amount: 0.07286023}, {Price: 82391.36, Amount: 0.05677741}, {Price: 82394.59, Amount: 0.0062491}, {Price: 82394.6, Amount: 0.02}, {Price: 82429.7, Amount: 0.25164455}, {Price: 83912.33, Amount: 0.00583}},
				lastUpdated: mustParseTime(t, "2026-10-19T01:25:16.786979223Z"),
			},
			testETHUSD:  eth,
			testETHUSDC: eth,
		},
		asset.Futures: {
			testFuturesPair: {
				bids:        orderbook.Levels{{Price: 82410, Amount: 1}, {Price: 82405, Amount: 130}, {Price: 82400, Amount: 217}, {Price: 82395, Amount: 210}, {Price: 82390, Amount: 421}, {Price: 82385, Amount: 375}},
				asks:        orderbook.Levels{{Price: 82415, Amount: 4}, {Price: 82420, Amount: 13}, {Price: 82425, Amount: 199}, {Price: 82430, Amount: 205}, {Price: 82435, Amount: 247}, {Price: 82445, Amount: 264}, {Price: 82465, Amount: 524}, {Price: 82470, Amount: 930}},
				lastUpdated: mustParseTime(t, "2026-10-19T01:25:17.017894336Z"),
			},
		},
	}
	// The cases read the books of the one ex in order, so each also checks that a read keeps nothing from the last
	for a, books := range exp {
		t.Run(a.String(), func(t *testing.T) {
			for p, want := range books {
				t.Run(p.String(), func(t *testing.T) {
					got, err := ex.Websocket.Orderbook.GetOrderbook(p, a)
					require.NoErrorf(t, err, "GetOrderbook must not error for %s %s", a, p)
					assert.Equalf(t, want.bids, got.Bids, "the %s %s book's bids should be its snapshot's with its updates applied", a, p)
					assert.Equalf(t, want.asks, got.Asks, "the %s %s book's asks should be its snapshot's with its updates applied", a, p)
					assert.Equalf(t, want.lastUpdated, got.LastUpdated, "the %s %s book should be updated as its last message was sent", a, p)
				})
			}
		})
	}

	t.Run("rejects or drops updates it cannot apply", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(websocketMarketDataConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		envelope := &WebsocketEnvelope{Channel: wsChannelLevel2Data, Timestamp: mustParseTime(t, "2026-10-19T01:25:16.765522905Z")}

		envelope.Events = json.RawMessage(`[{"type":"snapshot","product_id":"BTC-USD","updates":[{"side":"ask","price_level":"1","new_quantity":"1"}]}]`)
		assert.ErrorIs(t, ex.wsHandleLevel2(t.Context(), conn, envelope), errLevel2SideUnknown, "wsHandleLevel2 should error for an unknown side")
		envelope.Events = json.RawMessage(`[{"type":"replace","product_id":"BTC-USD","updates":[]}]`)
		assert.ErrorIs(t, ex.wsHandleLevel2(t.Context(), conn, envelope), errWebsocketEventTypeUnknown, "wsHandleLevel2 should error for an unknown event type")
		envelope.Events = json.RawMessage(`[{"type":"update","product_id":"NOPE-USD","updates":[]}]`)
		assert.ErrorIs(t, ex.wsHandleLevel2(t.Context(), conn, envelope), errWebsocketUnknownProduct, "wsHandleLevel2 should error for an unknown product")
		envelope.Events = json.RawMessage(`{}`)
		assert.Error(t, ex.wsHandleLevel2(t.Context(), conn, envelope), "wsHandleLevel2 should error for malformed events")

		// An update to a book that was never loaded is reported when its connection carries no subscription to resubscribe
		envelope.Events = json.RawMessage(`[{"type":"update","product_id":"BTC-USD","updates":[{"side":"bid","price_level":"1","new_quantity":"1"}]}]`)
		assert.ErrorIs(t, ex.wsHandleLevel2(t.Context(), conn, envelope), orderbook.ErrDepthNotFound, "wsHandleLevel2 should report an update to a book never loaded")

		// A subscription already resubscribing awaits its snapshot, so its updates are dropped
		s := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelLevel2, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD().Format(productIDFormat)}}
		require.NoError(t, s.SetState(subscription.ResubscribingState), "SetState must not error")
		require.NoError(t, conn.Subscriptions().Add(s), "Add must not error")
		assert.NoError(t, ex.wsHandleLevel2(t.Context(), conn, envelope), "wsHandleLevel2 should drop an update to a book awaiting its new snapshot")

		// Coinbase streams a USDC alias's book as its USD product, so each of the product's books finds the alias's subscription
		alias := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelLevel2, Asset: asset.Spot, Pairs: currency.Pairs{testETHUSDC.Format(productIDFormat)}}
		require.NoError(t, alias.SetState(subscription.ResubscribingState), "SetState must not error for the alias")
		require.NoError(t, conn.Subscriptions().Add(alias), "Add must not error for the alias")
		envelope.Events = json.RawMessage(`[{"type":"update","product_id":"ETH-USD","updates":[{"side":"bid","price_level":"1","new_quantity":"1"}]}]`)
		assert.NoError(t, ex.wsHandleLevel2(t.Context(), conn, envelope), "wsHandleLevel2 should drop updates to the books a USDC alias's subscription streams while they await a snapshot")
	})

	// level2Envelope returns a product's level2 snapshot or update of bid levels; a snapshot also offers 1 at 105
	level2Envelope := func(productID, eventType string, bids orderbook.Levels) *WebsocketEnvelope {
		updates := make([]string, 0, len(bids)+1)
		for _, l := range bids {
			updates = append(updates, `{"side":"bid","price_level":"`+strconv.FormatFloat(l.Price, 'f', -1, 64)+`","new_quantity":"`+strconv.FormatFloat(l.Amount, 'f', -1, 64)+`"}`)
		}
		if eventType == wsEventSnapshot {
			updates = append(updates, `{"side":"offer","price_level":"105","new_quantity":"1"}`)
		}
		return &WebsocketEnvelope{Channel: wsChannelLevel2Data, Timestamp: time.Now(), Events: json.RawMessage(`[{"type":"` + eventType + `","product_id":"` + productID + `","updates":[` + strings.Join(updates, ",") + `]}]`)}
	}
	// connectToggled connects to a mock venue with a book following the enabled spot pairs and loads ETH-USD's book, and
	// so its alias's, with bids at 100 and 98; it returns the exchange, the venue, the market data connection and a
	// function handling an ETH-USD snapshot or update of bid levels
	connectToggled := func(t *testing.T) (*Exchange, *advancedTradeVenue, websocket.Connection, func(eventType string, bids orderbook.Levels)) {
		t.Helper()
		venue := new(advancedTradeVenue)
		ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel}})
		require.NoError(t, err, "Connect must subscribe to the mock venue")
		conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
		require.NoError(t, err, "GetConnection must not error")
		handle := func(eventType string, bids orderbook.Levels) {
			t.Helper()
			require.NoErrorf(t, ex.wsHandleLevel2(t.Context(), conn, level2Envelope("ETH-USD", eventType, bids)), "wsHandleLevel2 must not error for an ETH-USD %s", eventType)
		}
		handle(wsEventSnapshot, orderbook.Levels{{Price: 100, Amount: 1}, {Price: 98, Amount: 1}})
		return ex, venue, conn, handle
	}
	bidPrices := func(t *testing.T, ex *Exchange, p currency.Pair) []float64 {
		t.Helper()
		book, err := ex.Websocket.Orderbook.GetOrderbook(p, asset.Spot)
		require.NoErrorf(t, err, "GetOrderbook must not error for %s", p)
		prices := make([]float64, 0, len(book.Bids))
		for _, l := range book.Bids {
			prices = append(prices, l.Price)
		}
		return prices
	}
	togglePair := func(t *testing.T, ex *Exchange, p currency.Pair, enable bool) {
		t.Helper()
		toggle := ex.CurrencyPairs.DisablePair
		if enable {
			toggle = ex.CurrencyPairs.EnablePair
		}
		require.NoErrorf(t, toggle(asset.Spot, p), "toggling %s must not error", p)
		require.NoErrorf(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error after toggling %s", p)
	}
	// armResubscription has the venue hold its answer to its next level2 request until the returned function is
	// called, and answer the next subscription of ETH-USD's book with a snapshot of bid levels over the connection
	armResubscription := func(t *testing.T, venue *advancedTradeVenue, bids orderbook.Levels) func() {
		t.Helper()
		hold := make(chan struct{})
		release := sync.OnceFunc(func() { close(hold) })
		t.Cleanup(release)
		venue.mu.Lock()
		venue.holdOnce = map[string]chan struct{}{wsChannelLevel2: hold}
		venue.snapshotOnce = map[string]*WebsocketEnvelope{"ETH-USD": level2Envelope("ETH-USD", wsEventSnapshot, bids)}
		venue.mu.Unlock()
		return release
	}
	// awaitResubscribed releases the venue's answer to a resubscription of ETH-USD's book after the requests it had and
	// waits for the resubscription to end with the book subscribed, by when the reader has handled its snapshot
	awaitResubscribed := func(t *testing.T, ex *Exchange, venue *advancedTradeVenue, conn websocket.Connection, requests int, release func()) {
		t.Helper()
		release()
		require.Eventually(t, func() bool { return len(venue.requestsFor(wsChannelLevel2)) == requests+2 }, 30*time.Second, time.Millisecond, "ETH-USD's book must be unsubscribed and subscribed again")
		for _, r := range venue.requestsFor(wsChannelLevel2)[requests:] {
			assert.Equalf(t, []string{"ETH-USD"}, r.ProductIDs, "the %s request should name only ETH-USD", r.Type)
		}
		state := ex.wsConnections.get(conn)
		// The subscription leaves the connection's subscriptions between the confirmations of its unsubscribe and
		// subscribe, while the resubscription still holds it
		require.Eventually(t, func() bool {
			return slices.ContainsFunc(conn.Subscriptions().List(), func(s *subscription.Subscription) bool {
				return s.QualifiedChannel == wsChannelLevel2 && len(s.Pairs) == 1 && s.Pairs[0].Equal(testETHUSD) && !state.isResubscribing(s)
			})
		}, 30*time.Second, time.Millisecond, "the resubscription must end with ETH-USD's book subscribed")
	}

	t.Run("a USDC alias disabled and enabled again", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, handle := connectToggled(t)
		requests := len(venue.requestsFor(wsChannelLevel2))
		handle(wsEventUpdate, orderbook.Levels{{Price: 98, Amount: 2}})
		togglePair(t, ex, testETHUSDC, false)
		handle(wsEventUpdate, orderbook.Levels{{Price: 100}})
		_, err := ex.Websocket.Orderbook.GetOrderbook(testETHUSDC, asset.Spot)
		require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the disabled alias's book must be invalid once it misses an update")
		depth, err := orderbook.GetDepth(ex.Name, testETHUSDC, asset.Spot)
		require.NoError(t, err, "GetDepth must not error for the alias's book")
		// Invalidating a book notifies those waiting on it
		kick := make(chan struct{})
		notified := depth.Wait(kick)
		handle(wsEventUpdate, orderbook.Levels{{Price: 97, Amount: 1}})
		select {
		case <-notified:
			assert.Fail(t, "the disabled alias's book should be invalidated once, not at each update it misses")
		case <-time.After(100 * time.Millisecond):
			close(kick)
			<-notified
		}
		togglePair(t, ex, testETHUSDC, true)
		require.Len(t, venue.requestsFor(wsChannelLevel2), requests, "toggling the alias must send no level2 request")
		release := armResubscription(t, venue, orderbook.Levels{{Price: 99, Amount: 1}, {Price: 98, Amount: 1}, {Price: 97, Amount: 1}})
		handle(wsEventUpdate, orderbook.Levels{{Price: 99, Amount: 1}})
		_, err = ex.Websocket.Orderbook.GetOrderbook(testETHUSDC, asset.Spot)
		require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the alias's book must await a snapshot after its first update once enabled again")
		awaitResubscribed(t, ex, venue, conn, requests, release)
		assert.Equal(t, []float64{99, 98, 97}, bidPrices(t, ex, testETHUSD), "ETH-USD's book should be the resubscription's snapshot")
		assert.Equal(t, []float64{99, 98, 97}, bidPrices(t, ex, testETHUSDC), "the alias's book should be the resubscription's snapshot")
		togglePair(t, ex, testETHUSDC, false)
		handle(wsEventUpdate, orderbook.Levels{{Price: 99}})
		_, err = ex.Websocket.Orderbook.GetOrderbook(testETHUSDC, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the alias's book should be invalid again once it misses an update after it is disabled again")
	})

	t.Run("a USDC alias that missed a snapshot", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, handle := connectToggled(t)
		requests := len(venue.requestsFor(wsChannelLevel2))
		togglePair(t, ex, testETHUSDC, false)
		handle(wsEventSnapshot, orderbook.Levels{{Price: 98, Amount: 1}, {Price: 97, Amount: 1}})
		togglePair(t, ex, testETHUSDC, true)
		release := armResubscription(t, venue, orderbook.Levels{{Price: 99, Amount: 1}, {Price: 98, Amount: 1}, {Price: 97, Amount: 1}})
		handle(wsEventUpdate, orderbook.Levels{{Price: 99, Amount: 1}})
		_, err := ex.Websocket.Orderbook.GetOrderbook(testETHUSDC, asset.Spot)
		require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the alias's book must await a snapshot after missing one")
		awaitResubscribed(t, ex, venue, conn, requests, release)
		assert.Equal(t, []float64{99, 98, 97}, bidPrices(t, ex, testETHUSDC), "the alias's book should be the resubscription's snapshot")
	})

	t.Run("a USDC alias loaded by a REST fetch while disabled", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, handle := connectToggled(t)
		requests := len(venue.requestsFor(wsChannelLevel2))
		togglePair(t, ex, testETHUSDC, false)
		handle(wsEventUpdate, orderbook.Levels{{Price: 100}})
		rest := &orderbook.Book{Exchange: ex.Name, Pair: testETHUSDC, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 98, Amount: 1}}, Asks: orderbook.Levels{{Price: 105, Amount: 1}}, LastUpdated: time.Now()}
		require.NoError(t, rest.Process(), "Process must load the alias's book from a REST reply")
		handle(wsEventUpdate, orderbook.Levels{{Price: 97, Amount: 1}})
		togglePair(t, ex, testETHUSDC, true)
		release := armResubscription(t, venue, orderbook.Levels{{Price: 99, Amount: 1}, {Price: 98, Amount: 1}, {Price: 97, Amount: 1}})
		handle(wsEventUpdate, orderbook.Levels{{Price: 99, Amount: 1}})
		_, err := ex.Websocket.Orderbook.GetOrderbook(testETHUSDC, asset.Spot)
		require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the alias's book must await a snapshot although a REST fetch loaded it")
		awaitResubscribed(t, ex, venue, conn, requests, release)
		assert.Equal(t, []float64{99, 98, 97}, bidPrices(t, ex, testETHUSDC), "the alias's book should be the resubscription's snapshot")
	})

	t.Run("a USD pair disabled and enabled again", func(t *testing.T) {
		t.Parallel()
		ex, venue, _, handle := connectToggled(t)
		requests := len(venue.requestsFor(wsChannelLevel2))
		togglePair(t, ex, testETHUSD, false)
		require.Len(t, venue.requestsFor(wsChannelLevel2), requests+2, "disabling ETH-USD must move the product's book to the alias's subscription")
		handle(wsEventSnapshot, orderbook.Levels{{Price: 100, Amount: 1}, {Price: 98, Amount: 1}})
		_, err := ex.Websocket.Orderbook.GetOrderbook(testETHUSD, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the disabled pair's book should be invalid once it misses a snapshot")
		handle(wsEventUpdate, orderbook.Levels{{Price: 100}})
		togglePair(t, ex, testETHUSD, true)
		require.Len(t, venue.requestsFor(wsChannelLevel2), requests+4, "enabling ETH-USD must move the product's book back to its subscription")
		handle(wsEventSnapshot, orderbook.Levels{{Price: 98, Amount: 1}})
		handle(wsEventUpdate, orderbook.Levels{{Price: 99, Amount: 1}})
		assert.Len(t, venue.requestsFor(wsChannelLevel2), requests+4, "an update after the subscription's snapshot should not resubscribe")
		assert.Equal(t, []float64{99, 98}, bidPrices(t, ex, testETHUSD), "ETH-USD's book should take the update after its subscription's snapshot")
		assert.Equal(t, []float64{99, 98}, bidPrices(t, ex, testETHUSDC), "the alias's book should take the update after the subscription's snapshot")
	})

	t.Run("a USDC alias whose snapshot loads but is not relayed", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(websocketMarketDataConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		require.NoError(t, ex.wsHandleLevel2(t.Context(), conn, level2Envelope("ETH-USD", wsEventSnapshot, orderbook.Levels{{Price: 100, Amount: 1}, {Price: 98, Amount: 1}})), "wsHandleLevel2 must load the snapshot")
		require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Spot, testETHUSDC), "DisablePair must not error")
		require.NoError(t, ex.wsHandleLevel2(t.Context(), conn, level2Envelope("ETH-USD", wsEventUpdate, orderbook.Levels{{Price: 100}})), "wsHandleLevel2 must not error for an update the alias misses")
		require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Spot, testETHUSDC), "EnablePair must not error")
		fillDataHandler(t, ex)
		require.Error(t, ex.wsHandleLevel2(t.Context(), conn, level2Envelope("ETH-USD", wsEventSnapshot, orderbook.Levels{{Price: 99, Amount: 1}, {Price: 98, Amount: 1}})), "wsHandleLevel2 must report a snapshot it cannot relay")
		require.Equal(t, []float64{99, 98}, bidPrices(t, ex, testETHUSDC), "the alias's book must hold the snapshot it could not relay")
		for relay := ex.Websocket.DataHandler; len(relay.C) != 0; {
			<-relay.C
		}
		require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Spot, testETHUSDC), "DisablePair must not error")
		require.NoError(t, ex.wsHandleLevel2(t.Context(), conn, level2Envelope("ETH-USD", wsEventUpdate, orderbook.Levels{{Price: 99}})), "wsHandleLevel2 must not error for an update the alias misses")
		_, err = ex.Websocket.Orderbook.GetOrderbook(testETHUSDC, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the alias's book should be invalid once it misses an update after a snapshot loaded it, relayed or not")
	})

	t.Run("a disabled future", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(websocketMarketDataConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		productID := testFuturesPair.Format(productIDFormat).String()
		require.NoError(t, ex.wsHandleLevel2(t.Context(), conn, level2Envelope(productID, wsEventSnapshot, orderbook.Levels{{Price: 100, Amount: 1}})), "wsHandleLevel2 must load the snapshot")
		require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Futures, testFuturesPair), "DisablePair must not error")
		require.NoError(t, ex.wsHandleLevel2(t.Context(), conn, level2Envelope(productID, wsEventUpdate, orderbook.Levels{{Price: 100}})), "wsHandleLevel2 must not error for an update the future misses")
		_, err = ex.Websocket.Orderbook.GetOrderbook(testFuturesPair, asset.Futures)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the disabled future's book should be invalid once it misses an update")
	})
}

func TestWebsocketHandleCandles(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	envelope := &WebsocketEnvelope{
		Channel: wsChannelCandles,
		Events:  json.RawMessage(`[{"type":"snapshot","candles":[{"start":"1792330500","high":"81393.38","low":"81208.6","open":"81216.12","close":"81328.68","volume":"8.95974801","product_id":"BTC-USD"},{"start":"1792335600","high":"2381.42","low":"2373.95","open":"2373.95","close":"2379.95","volume":"121.9164883","product_id":"ETH-USD"},{"start":"1792330800","high":"81387.6","low":"81296.89","open":"81328.68","close":"81337.68","volume":"15.05090546","product_id":"BTC-USD"}]}]`),
	}
	require.NoError(t, ex.wsHandleCandles(t.Context(), envelope), "wsHandleCandles must not error")
	btc := []kline.Candle{
		{Time: time.Unix(1792330500, 0), Open: 81216.12, High: 81393.38, Low: 81208.6, Close: 81328.68, Volume: 8.95974801},
		{Time: time.Unix(1792330800, 0), Open: 81328.68, High: 81387.6, Low: 81296.89, Close: 81337.68, Volume: 15.05090546},
	}
	eth := []kline.Candle{{Time: time.Unix(1792335600, 0), Open: 2373.95, High: 2381.42, Low: 2373.95, Close: 2379.95, Volume: 121.9164883}}
	exp := [][]kline.Item{{
		{Exchange: ex.Name, Pair: currency.NewBTCUSD(), Asset: asset.Spot, Interval: kline.FiveMin, Candles: btc},
		{Exchange: ex.Name, Pair: testETHUSD, Asset: asset.Spot, Interval: kline.FiveMin, Candles: eth},
		{Exchange: ex.Name, Pair: testETHUSDC, Asset: asset.Spot, Interval: kline.FiveMin, Candles: eth},
	}}
	assert.Equal(t, exp, relayed[[]kline.Item](ex), "wsHandleCandles should relay each pair's candles, a USDC alias's from its USD product")

	envelope.Events = json.RawMessage(`[{"type":"update","candles":[{"start":"1792330500","product_id":"NOPE-USD"}]}]`)
	assert.ErrorIs(t, ex.wsHandleCandles(t.Context(), envelope), errWebsocketUnknownProduct, "wsHandleCandles should error for an unknown product")
	assert.Empty(t, relayed[[]kline.Item](ex), "wsHandleCandles should relay nothing without candles")
	envelope.Events = json.RawMessage(`{}`)
	assert.Error(t, ex.wsHandleCandles(t.Context(), envelope), "wsHandleCandles should error for malformed events")
}

func TestWebsocketHandleMarketTrades(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	envelope := &WebsocketEnvelope{
		Channel: wsChannelMarketTrades,
		Events:  json.RawMessage(`[{"type":"update","trades":[{"product_id":"BIP-20DEC30-CDE","trade_id":"131237897380","price":"82395","size":"3","time":"2026-10-19T01:25:22.278527Z","side":"BUY"},{"product_id":"ETH-USD","trade_id":"849228088","price":"2420.44","size":"0.00903827","time":"2026-10-19T01:25:17.706972Z","side":"SELL"}]}]`),
	}
	require.NoError(t, ex.wsHandleMarketTrades(t.Context(), envelope), "wsHandleMarketTrades must not error")
	ethTrade := trade.Data{TID: "849228088", Exchange: ex.Name, CurrencyPair: testETHUSD, AssetType: asset.Spot, Side: order.Buy, Price: 2420.44, Amount: 0.00903827, Timestamp: mustParseTime(t, "2026-10-19T01:25:17.706972Z")}
	ethAliasTrade := ethTrade
	ethAliasTrade.CurrencyPair = testETHUSDC
	exp := [][]trade.Data{{
		{TID: "131237897380", Exchange: ex.Name, CurrencyPair: testFuturesPair, AssetType: asset.Futures, Side: order.Sell, Price: 82395, Amount: 3, Timestamp: mustParseTime(t, "2026-10-19T01:25:22.278527Z")},
		ethTrade,
		ethAliasTrade,
	}}
	assert.Equal(t, exp, relayed[[]trade.Data](ex), "wsHandleMarketTrades should relay each trade with the taker's side, the opposite of the maker's Coinbase sends")

	envelope.Events = json.RawMessage(`[{"type":"update","trades":[{"product_id":"BTC-USD","trade_id":"1","side":"HOLD"},{"product_id":"NOPE-USD","trade_id":"2","side":"BUY"}]}]`)
	err := ex.wsHandleMarketTrades(t.Context(), envelope)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "wsHandleMarketTrades should error for an invalid side")
	assert.ErrorIs(t, err, errWebsocketUnknownProduct, "wsHandleMarketTrades should error for an unknown product")
	envelope.Events = json.RawMessage(`{}`)
	assert.Error(t, ex.wsHandleMarketTrades(t.Context(), envelope), "wsHandleMarketTrades should error for malformed events")

	ex.Features.Enabled.TradeFeed = false
	assert.NoError(t, ex.wsHandleMarketTrades(t.Context(), envelope), "wsHandleMarketTrades should ignore trades when neither the trade feed nor trade saving is on")

	t.Run("relays a trade whose maker side is unknown", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		envelope := &WebsocketEnvelope{
			Channel: wsChannelMarketTrades,
			Events:  json.RawMessage(`[{"type":"update","trades":[{"product_id":"BIP-20DEC30-CDE","trade_id":"131237897381","price":"82395","size":"3","time":"2026-10-19T01:25:22.278527Z","side":"UNKNOWN_ORDER_SIDE"},{"product_id":"BIP-20DEC30-CDE","trade_id":"131237897384","price":"82390","size":"1","time":"2026-10-19T01:25:23.104412Z","side":"BUY"}]}]`),
		}
		require.NoError(t, ex.wsHandleMarketTrades(t.Context(), envelope), "wsHandleMarketTrades must not error for a trade whose maker side is unknown")
		exp := [][]trade.Data{{
			{TID: "131237897381", Exchange: ex.Name, CurrencyPair: testFuturesPair, AssetType: asset.Futures, Side: order.UnknownSide, Price: 82395, Amount: 3, Timestamp: mustParseTime(t, "2026-10-19T01:25:22.278527Z")},
			{TID: "131237897384", Exchange: ex.Name, CurrencyPair: testFuturesPair, AssetType: asset.Futures, Side: order.Sell, Price: 82390, Amount: 1, Timestamp: mustParseTime(t, "2026-10-19T01:25:23.104412Z")},
		}}
		assert.Equal(t, exp, relayed[[]trade.Data](ex), "wsHandleMarketTrades should relay a trade whose maker side is unknown with an unknown side, beside the trades it relays with theirs")
	})

	t.Run("relays the trades it can read beside one with an invalid side", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		envelope := &WebsocketEnvelope{
			Channel: wsChannelMarketTrades,
			Events:  json.RawMessage(`[{"type":"update","trades":[{"product_id":"BIP-20DEC30-CDE","trade_id":"131237897385","price":"82390","size":"1","time":"2026-10-19T01:25:23.104412Z","side":"HOLD"},{"product_id":"BIP-20DEC30-CDE","trade_id":"131237897386","price":"82395","size":"2","time":"2026-10-19T01:25:24.501123Z","side":"SELL"}]}]`),
		}
		assert.ErrorIs(t, ex.wsHandleMarketTrades(t.Context(), envelope), order.ErrSideIsInvalid, "wsHandleMarketTrades should report a trade with an invalid side")
		exp := [][]trade.Data{{{TID: "131237897386", Exchange: ex.Name, CurrencyPair: testFuturesPair, AssetType: asset.Futures, Side: order.Buy, Price: 82395, Amount: 2, Timestamp: mustParseTime(t, "2026-10-19T01:25:24.501123Z")}}}
		assert.Equal(t, exp, relayed[[]trade.Data](ex), "wsHandleMarketTrades should relay the trades it can read beside one with an invalid side")
	})
}

func TestTakerSide(t *testing.T) {
	t.Parallel()
	for maker, exp := range map[string]order.Side{"BUY": order.Sell, "SELL": order.Buy, "UNKNOWN_ORDER_SIDE": order.UnknownSide} {
		t.Run(subtestName(maker), func(t *testing.T) {
			t.Parallel()
			side, err := takerSide(maker)
			require.NoErrorf(t, err, "takerSide must not error for %s", maker)
			assert.Equalf(t, exp, side, "takerSide should return the taker's side for the maker's %s", maker)
		})
	}
	_, err := takerSide("ANY")
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "takerSide should error for a side with no opposite")
	_, err = takerSide("HOLD")
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "takerSide should error for an invalid side")
}

func TestWebsocketHandleStatus(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	envelope := &WebsocketEnvelope{
		Channel: ChannelStatus,
		Events:  json.RawMessage(`[{"type":"snapshot","products":[{"product_type":"SPOT","id":"BTC-USD","base_currency":"BTC","quote_currency":"USD","base_increment":"0.00000001","quote_increment":"0.01","display_name":"BTC/USD","status":"online","status_message":"","min_market_funds":"1"}]},{"type":"update","products":[]}]`),
	}
	require.NoError(t, ex.wsHandleStatus(t.Context(), envelope), "wsHandleStatus must not error")
	exp := [][]WebsocketProductStatus{{{
		ProductType: ProductTypeSpot, ID: "BTC-USD", BaseCurrency: currency.BTC, QuoteCurrency: currency.USD, BaseIncrement: 0.00000001,
		QuoteIncrement: 0.01, DisplayName: "BTC/USD", Status: "online", MinimumMarketFunds: 1,
	}}}
	assert.Equal(t, exp, relayed[[]WebsocketProductStatus](ex), "wsHandleStatus should relay each event's products, and nothing for an event without any")
	envelope.Events = json.RawMessage(`{}`)
	assert.Error(t, ex.wsHandleStatus(t.Context(), envelope), "wsHandleStatus should error for malformed events")
}

func TestWebsocketHandleAccount(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	// The user channel reports no order's size, so the orders' sizes are recorded as placing them records them
	ex.orderSizes.set("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", 0.001, 0)
	ex.orderSizes.set("bbbbbbbb-cccc-dddd-eeee-ffffffffffff", 1, 0)
	ex.orderSizes.set("cccccccc-dddd-eeee-ffff-000000000000", 2, 0)
	conn, err := ex.Websocket.CreateTestConnection(websocketUserConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	require.Empty(t, replayWebsocketFixture(t, ex, conn, "wsAccount.jsonl"), "replaying the account fixture must not error")
	_, ok := ex.orderSizes.get("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")
	assert.False(t, ok, "the user channel should forget a closed order's size")

	snapshot := mustParseTime(t, "2026-10-19T01:30:00.2Z")
	exp := [][]order.Detail{
		{
			{
				Exchange: ex.Name, OrderID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", ClientOrderID: "11111111-2222-3333-4444-555555555555",
				AccountID: "ffffffff-0000-1111-2222-333333333333", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy,
				Type: order.Limit, Status: order.Open, TimeInForce: order.GoodTillCancel | order.PostOnly, Price: 80000, Amount: 0.001,
				RemainingAmount: 0.001, Date: mustParseTime(t, "2026-10-19T01:20:00.123456Z"), LastUpdated: snapshot,
			},
			{
				Exchange: ex.Name, OrderID: "bbbbbbbb-cccc-dddd-eeee-ffffffffffff", ClientOrderID: "66666666-7777-8888-9999-000000000000",
				AccountID: "ffffffff-0000-1111-2222-333333333333", Pair: testETHUSDC, AssetType: asset.Spot, Side: order.Sell,
				Type: order.Limit, Status: order.PartiallyFilled, TimeInForce: order.GoodTillTime, Price: 2420.1, AverageExecutedPrice: 2420.1,
				Amount: 1, RemainingAmount: 0.6, ExecutedAmount: 0.4, Cost: 968.04, Fee: 2.904, Date: mustParseTime(t, "2026-10-19T01:21:00.5Z"),
				LastUpdated: snapshot,
			},
			{
				Exchange: ex.Name, OrderID: "cccccccc-dddd-eeee-ffff-000000000000", ClientOrderID: "12121212-3434-5656-7878-909090909090",
				AccountID: "ffffffff-0000-1111-2222-333333333333", Pair: testFuturesPair, AssetType: asset.Futures, Side: order.Sell,
				Type: order.StopLimit, Status: order.Open, TimeInForce: order.GoodTillCancel, Price: 83000, TriggerPrice: 82900, Amount: 2,
				RemainingAmount: 2, Date: mustParseTime(t, "2026-10-19T01:22:00Z"), LastUpdated: snapshot,
			},
		},
		{
			{
				Exchange: ex.Name, OrderID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", ClientOrderID: "11111111-2222-3333-4444-555555555555",
				AccountID: "ffffffff-0000-1111-2222-333333333333", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy,
				Type: order.Limit, Status: order.Filled, TimeInForce: order.GoodTillCancel | order.PostOnly, Price: 80000, Amount: 0.001,
				AverageExecutedPrice: 80000, ExecutedAmount: 0.001, Cost: 80, Fee: 0.48, Date: mustParseTime(t, "2026-10-19T01:20:00.123456Z"),
				CloseTime: mustParseTime(t, "2026-10-19T01:30:04.9Z"), LastUpdated: mustParseTime(t, "2026-10-19T01:30:05Z"),
			},
		},
	}
	positions := []*WebsocketUserPositions{{
		PerpetualFuturesPositions: []WebsocketPerpetualFuturesPosition{},
		ExpiringFuturesPositions: []WebsocketExpiringFuturesPosition{{
			ProductID: "BIP-20DEC30-CDE", Side: "Long", NumberOfContracts: 3, RealisedPNL: 12.5, UnrealisedPNL: -4.25, EntryPrice: 82390,
		}},
		PredictionMarketPositions: json.RawMessage(`[]`),
	}}
	balances := []*WebsocketFuturesBalanceSummary{{
		FuturesBuyingPower: 1500.25, TotalUSDBalance: 2500.5, CBIUSDBalance: 1000.25, CFMUSDBalance: 1500.25, TotalOpenOrdersHoldAmount: 80.48,
		UnrealisedPNL: -4.25, DailyRealisedPNL: 12.5, InitialMargin: 1200, AvailableMargin: 1300.25, LiquidationThreshold: 600,
		LiquidationBufferAmount: 700.25, LiquidationBufferPercentage: 116.7,
		IntradayMarginWindowMeasure: WebsocketMarginWindowMeasure{
			MarginWindowType: "FCM_MARGIN_WINDOW_TYPE_INTRADAY", MarginLevel: "MARGIN_LEVEL_TYPE_BASE", InitialMargin: 1200, MaintenanceMargin: 600,
			LiquidationBufferPercentage: 116.7, TotalHold: 80.48, FuturesBuyingPower: 1500.25,
		},
		OvernightMarginWindowMeasure: WebsocketMarginWindowMeasure{
			MarginWindowType: "FCM_MARGIN_WINDOW_TYPE_OVERNIGHT", MarginLevel: "MARGIN_LEVEL_TYPE_WARNING", InitialMargin: 2400, MaintenanceMargin: 1200,
			LiquidationBufferPercentage: 8.35, TotalHold: 80.48, FuturesBuyingPower: 300.25,
		},
	}}
	var gotOrders [][]order.Detail
	var gotPositions []*WebsocketUserPositions
	var gotBalances []*WebsocketFuturesBalanceSummary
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
		case *WebsocketUserPositions:
			gotPositions = append(gotPositions, v)
		case *WebsocketFuturesBalanceSummary:
			gotBalances = append(gotBalances, v)
		}
	}
	assert.Equal(t, exp, gotOrders, "the user channel's orders should be relayed as order details")
	assert.Equal(t, positions, gotPositions, "the user channel's positions should be relayed when it has any")
	assert.Equal(t, balances, gotBalances, "the futures balance summary should be relayed")
}

func TestWebsocketLookUpOrderSizes(t *testing.T) {
	t.Parallel()
	const orderID = "dddddddd-eeee-ffff-0000-111111111111"
	var lookups atomic.Int32
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v3/brokerage/orders/historical/batch", r.URL.Path, "the user channel should look orders up in the order list")
		assert.Equal(t, []string{orderID}, r.URL.Query()["order_ids"], "the user channel should look up the orders it reported without their sizes")
		lookups.Add(1)
		_, err := w.Write([]byte(`{"orders":[{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"SELL","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"0.5","limit_price":"90000","post_only":false}}}],"has_next":false,"cursor":""}`))
		assert.NoError(t, err, "writing the response should not error")
	}))
	update := func(status, leaves string) *WebsocketEnvelope {
		return &WebsocketEnvelope{
			Channel:   wsChannelUser,
			Timestamp: time.Date(2026, 10, 19, 1, 30, 0, 0, time.UTC),
			Events: json.RawMessage(`[{"type":"update","orders":[{"order_id":"` + orderID + `","order_side":"SELL","order_type":"LIMIT","status":"` + status +
				`","product_id":"BTC-USD","product_type":"SPOT","time_in_force":"GOOD_UNTIL_CANCELLED","limit_price":"90000","cumulative_quantity":"0","leaves_quantity":"` + leaves + `"}]}]`),
		}
	}
	// An order placed elsewhere arrives without its size, which is looked up and relayed
	require.NoError(t, handleUser(t, ex, update(OrderStatusOpen, "0.5")), "wsHandleUser must not error")
	var details [][]order.Detail
	require.Eventually(t, func() bool {
		details = append(details, relayed[[]order.Detail](ex)...)
		return len(details) == 2
	}, 30*time.Second, 10*time.Millisecond, "the user channel must relay the order, then the order with its size")
	assert.Zero(t, details[0][0].Amount, "the user channel should relay the order as reported, without a size")
	assert.Equal(t, 0.5, details[1][0].Amount, "the user channel should relay the order again with the size it looked up")
	assert.True(t, details[1][0].IsActive(), "the order with its size should be active")

	require.NoError(t, handleUser(t, ex, update(OrderStatusOpen, "0.5")), "wsHandleUser must not error for the order's next update")
	got := relayed[[]order.Detail](ex)
	require.Len(t, got, 1, "the user channel must relay the order's next update")
	assert.Equal(t, 0.5, got[0][0].Amount, "the user channel should give the order's next update its recorded size")
	assert.Equal(t, 0.5, got[0][0].RemainingAmount, "the user channel should report a base sized order's remaining amount")
	require.NoError(t, handleUser(t, ex, update(OrderStatusCancelled, "0")), "wsHandleUser must not error for the order's cancellation")
	_, ok := ex.orderSizes.get(orderID)
	assert.False(t, ok, "the user channel should forget a closed order's size")
	assert.Equal(t, int32(1), lookups.Load(), "the user channel should look an order up once")

	t.Run("settles an order edited while it is looked up", func(t *testing.T) {
		t.Parallel()
		const orderID = "dddddddd-eeee-ffff-0000-555555555555"
		for _, tc := range []struct {
			orderType string
			lists     int32
			settled   float64
		}{
			{orderType: OrderTypeLimit, lists: 2, settled: 2},
			// An edit cannot resize a TWAP order, whose quantities need not give its size, so its list is taken
			{orderType: OrderTypeTWAP, lists: 1, settled: 1},
		} {
			t.Run(subtestName(tc.orderType), func(t *testing.T) {
				t.Parallel()
				listed, release := make(chan struct{}), make(chan struct{})
				var lists atomic.Int32
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					size := "2"
					if lists.Add(1) == 1 {
						close(listed)
						if !awaitRelease(t, r, release) {
							return
						}
						// The first list read the order before its edit
						size = "1"
					}
					_, err := w.Write([]byte(listedOrder(orderID, size)))
					assert.NoError(t, err, "writing the response should not error")
				}))
				require.NoErrorf(t, handleUser(t, ex, userOrderEnvelope(orderID, tc.orderType, OrderStatusOpen, "0.25", "0.75")), "wsHandleUser must not error for the %s order", tc.orderType)
				awaitClosed(t, listed, "the order must be looked up")
				// The order is edited elsewhere to 2 while its size is being looked up, then its cancellation is queued
				require.NoErrorf(t, handleUser(t, ex, userOrderEnvelope(orderID, tc.orderType, OrderStatusOpen, "0.25", "1.75")), "wsHandleUser must not error for the %s order's edit report", tc.orderType)
				require.NoErrorf(t, handleUser(t, ex, userOrderEnvelope(orderID, tc.orderType, OrderStatusCancelQueued, "0.25", "1.75")), "wsHandleUser must not error for the %s order's queued cancellation report", tc.orderType)
				close(release)
				got := awaitRelayedOrders(t, ex, 4)
				assert.Equalf(t, tc.lists, lists.Load(), "the %s order should be listed as often as its reports dispute the list", tc.orderType)
				require.Lenf(t, got, 4, "the user channel must relay the %s order's three reports, then the lookup's", tc.orderType)
				require.Lenf(t, got[3], 1, "the lookup must relay the %s order", tc.orderType)
				assert.Equalf(t, tc.settled, got[3][0].Amount, "the lookup should relay the %s order's settled size", tc.orderType)
				assert.Equalf(t, tc.settled-0.25, got[3][0].RemainingAmount, "the lookup should relay what remains of the %s order", tc.orderType)
				assert.Equalf(t, order.PendingCancel, got[3][0].Status, "the lookup should relay the channel's latest report of the %s order", tc.orderType)
				size, ok := ex.orderSizes.get(orderID)
				require.Truef(t, ok, "the lookup must record the %s order's size", tc.orderType)
				assert.Equalf(t, tc.settled, size.base, "the lookup should record the %s order's settled size", tc.orderType)
			})
		}
	})

	t.Run("drops an order closed while it is looked up", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name             string
			status           string
			executed, leaves string
			closed           order.Status
		}{
			{name: "cancelled", status: OrderStatusCancelled, executed: "0", leaves: "0.5", closed: order.Cancelled},
			{name: "cancelled after a partial fill", status: OrderStatusCancelled, executed: "0.25", leaves: "0.25", closed: order.PartiallyFilledCancelled},
			{name: "filled", status: OrderStatusFilled, executed: "0.5", leaves: "0", closed: order.Filled},
			{name: "expired", status: OrderStatusExpired, executed: "0.25", leaves: "0.25", closed: order.Expired},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				const orderID = "eeeeeeee-ffff-0000-1111-222222222222"
				listed, release := make(chan struct{}), make(chan struct{})
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					close(listed)
					if !awaitRelease(t, r, release) {
						return
					}
					_, err := w.Write([]byte(`{"orders":[{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"SELL","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"0.5","limit_price":"90000"}}}],"has_next":false,"cursor":""}`))
					assert.NoError(t, err, "writing the response should not error")
				}))
				update := func(status, executed, leaves string) *WebsocketEnvelope {
					return &WebsocketEnvelope{
						Channel:   wsChannelUser,
						Timestamp: time.Date(2026, 10, 19, 1, 30, 0, 0, time.UTC),
						Events: json.RawMessage(`[{"type":"update","orders":[{"order_id":"` + orderID + `","order_side":"SELL","order_type":"LIMIT","status":"` + status +
							`","product_id":"BTC-USD","product_type":"SPOT","time_in_force":"GOOD_UNTIL_CANCELLED","limit_price":"90000","cumulative_quantity":"` + executed + `","leaves_quantity":"` + leaves + `"}]}]`),
					}
				}
				require.NoError(t, handleUser(t, ex, update(OrderStatusOpen, "0", "0.5")), "wsHandleUser must not error")
				awaitClosed(t, listed, "the order must be looked up")
				// The order closes while its size is being looked up
				require.NoErrorf(t, handleUser(t, ex, update(tc.status, tc.executed, tc.leaves)), "wsHandleUser must not error for the %s order's report", tc.name)
				close(release)
				awaitLookupsSettled(t, ex)
				var statuses []order.Status
				for _, details := range relayed[[]order.Detail](ex) {
					for i := range details {
						statuses = append(statuses, details[i].Status)
					}
				}
				assert.Equalf(t, []order.Status{order.Open, tc.closed}, statuses, "the lookup should not relay the %s order the channel reported closed meanwhile", tc.name)
				_, ok := ex.orderSizes.get(orderID)
				assert.Falsef(t, ok, "the lookup should not record the %s order's size", tc.name)
			})
		}
	})

	t.Run("reports a failed lookup, then looks up no more", func(t *testing.T) {
		t.Parallel()
		// Orders placed elsewhere are reported without their sizes; more of them than one lookup names are looked up in
		// batches, the first of which fails
		for _, tc := range []struct {
			name   string
			orders int
		}{
			{"one order", 1},
			{"more orders than one lookup names", orderSizeLookupBatchSize + 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ids := make([]string, tc.orders)
				reports := make([]string, len(ids))
				for i := range ids {
					ids[i] = "ffffffff-0000-1111-2222-" + strconv.FormatInt(100000000000+int64(i), 10)
					reports[i] = `{"order_id":"` + ids[i] + `","order_side":"SELL","order_type":"LIMIT","status":"OPEN","product_id":"BTC-USD","product_type":"SPOT","time_in_force":"GOOD_UNTIL_CANCELLED","limit_price":"90000","cumulative_quantity":"0","leaves_quantity":"0.5"}`
				}
				var lookups atomic.Int32
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					lookups.Add(1)
					if slices.Contains(r.URL.Query()["order_ids"], ids[0]) {
						http.Error(w, `{"error":"INTERNAL","error_details":"internal error","message":"internal error"}`, http.StatusInternalServerError)
						return
					}
					// The next batch, which names the last order alone, is answered, so a lookup going on after the failed one
					// would relay the order with its size
					_, err := w.Write([]byte(listedOrder(ids[len(ids)-1], "0.5")))
					assert.NoError(t, err, "writing the response should not error")
				}))
				require.NoErrorf(t, handleUser(t, ex, &WebsocketEnvelope{
					Channel:   wsChannelUser,
					Timestamp: time.Date(2026, 10, 19, 1, 30, 0, 0, time.UTC),
					Events:    json.RawMessage(`[{"type":"update","orders":[` + strings.Join(reports, ",") + `]}]`),
				}), "wsHandleUser must not error for %s", tc.name)
				awaitLookupsSettled(t, ex)
				var errs []error
				var details [][]order.Detail
				for _, p := range relayed[any](ex) {
					switch v := p.(type) {
					case error:
						errs = append(errs, v)
					case []order.Detail:
						details = append(details, v)
					}
				}
				assert.Equalf(t, int32(1), lookups.Load(), "the user channel should look up no more orders after a failed lookup of %s", tc.name)
				require.Lenf(t, errs, 1, "the user channel must report the failed lookup of %s", tc.name)
				apiErr, ok := errors.AsType[*APIError](errs[0])
				require.Truef(t, ok, "the user channel must report the refusal of the lookup of %s", tc.name)
				assert.Equalf(t, &APIError{ErrorType: "INTERNAL", Message: "internal error", ErrorDetails: "internal error"}, apiErr, "the user channel should report the refusal Coinbase sent for the lookup of %s", tc.name)
				require.Lenf(t, details, 1, "the user channel must relay %s as reported, and with no looked up size", tc.name)
				assert.Lenf(t, details[0], len(ids), "the user channel should relay every order reported of %s", tc.name)
				_, ok = ex.orderSizes.get(ids[len(ids)-1])
				assert.Falsef(t, ok, "the user channel should record no size it did not look up for %s", tc.name)
			})
		}
	})

	t.Run("looks up once an order whose configuration this package does not decode", func(t *testing.T) {
		t.Parallel()
		const orderID = "dddddddd-eeee-ffff-0000-666666666666"
		listed, release := make(chan struct{}), make(chan struct{})
		var lists atomic.Int32
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if lists.Add(1) == 1 {
				close(listed)
				if !awaitRelease(t, r, release) {
					return
				}
			}
			_, err := w.Write([]byte(`{"orders":[{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"SELL","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{}}],"has_next":false,"cursor":""}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
		require.NoError(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusOpen, "0", "0.5")), "wsHandleUser must not error")
		awaitClosed(t, listed, "the order must be looked up")
		// The order's next report, while it is looked up, gives it a size that the list then leaves out
		require.NoError(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusOpen, "0", "0.5")), "wsHandleUser must not error for the order's next report")
		close(release)
		awaitLookupsSettled(t, ex)
		assert.Equal(t, int32(1), lists.Load(), "the user channel should not look up again an order whose list gives no size")
		got := relayed[[]order.Detail](ex)
		require.Len(t, got, 3, "the user channel must relay the order's two reports, then the lookup's")
		require.Len(t, got[2], 1, "the lookup must relay the order")
		assert.Equal(t, orderID, got[2][0].OrderID, "the lookup should relay the order it looked up")
		assert.Zero(t, got[2][0].Amount, "the lookup should relay the order without a size")
		size, ok := ex.orderSizes.get(orderID)
		require.True(t, ok, "the lookup must record the order")
		assert.Zero(t, size.base, "the lookup should record no base size the list left out")
		assert.Zero(t, size.quote, "the lookup should record no quote size the list left out")
		assert.False(t, size.disputed, "the lookup should leave the order undisputed")
	})

	t.Run("relays no remainder for an order listed without a base size", func(t *testing.T) {
		t.Parallel()
		// An edit records the order's size, 0.02, as a base size, which its report older than the edit's response
		// disputes with what remains of the size the order was placed with
		for _, tc := range []struct {
			name   string
			leaves string
			listed string
			quote  float64
		}{
			{name: "listed with its quote size alone", leaves: "1000", listed: `"size_in_quote":true,"order_configuration":{"limit_limit_gtc":{"quote_size":"1000","limit_price":"90000"}}`, quote: 1000},
			{name: "listed with a configuration this package does not decode", leaves: "0.03", listed: `"order_configuration":{}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				const orderID = "dddddddd-eeee-ffff-0000-777777777777"
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body string
					switch r.URL.Path {
					case "/api/v3/brokerage/orders/edit":
						body = `{"success":true,"errors":[]}`
					case "/api/v3/brokerage/orders/historical/batch":
						body = `{"orders":[{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"SELL","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0",` + tc.listed + `}],"has_next":false,"cursor":""}`
					default:
						assert.Failf(t, "EditOrder should edit the order and the user channel look it up", "requested %s", r.URL.Path)
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				_, err := ex.EditOrder(t.Context(), &EditOrderRequest{OrderID: orderID, Price: 90000, Size: 0.02})
				require.NoErrorf(t, err, "EditOrder must not error for an order %s", tc.name)
				report := userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusOpen, "0", tc.leaves)
				require.NoErrorf(t, handleUser(t, ex, report), "wsHandleUser must not error for the report of an order %s", tc.name)
				awaitLookupsSettled(t, ex)
				got := relayed[[]order.Detail](ex)
				require.Lenf(t, got, 2, "the user channel must relay the report, then the lookup, of an order %s", tc.name)
				require.Lenf(t, got[0], 1, "the report must relay an order %s", tc.name)
				assert.Zerof(t, got[0][0].RemainingAmount, "the report should relay no remainder for an order %s whose size it disputes", tc.name)
				require.Lenf(t, got[1], 1, "the lookup must relay an order %s", tc.name)
				assert.Zerof(t, got[1][0].Amount, "the lookup should relay no base size for an order %s", tc.name)
				assert.Equalf(t, tc.quote, got[1][0].QuoteAmount, "the lookup should relay the quote size of an order %s", tc.name)
				assert.Zerof(t, got[1][0].RemainingAmount, "the lookup should relay no remainder for an order %s", tc.name)
				require.NoErrorf(t, handleUser(t, ex, report), "wsHandleUser must not error for the next report of an order %s", tc.name)
				next := relayed[[]order.Detail](ex)
				require.Lenf(t, next, 1, "the user channel must relay the next report of an order %s", tc.name)
				require.Lenf(t, next[0], 1, "the next report must relay an order %s", tc.name)
				assert.Zerof(t, next[0][0].RemainingAmount, "the next report should relay no remainder for an order %s, as the lookup does", tc.name)
			})
		}
	})

	t.Run("relays what remains of the base size it settles on, never below zero", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                   string
			orderType, status      string
			executed, leaves, fees string
			listed, relisted       string
			// editedBefore is the size an edit records before the order's report, editedDuring the size one records
			// while the order is being looked up
			editedBefore, editedDuring float64
			// lateExecuted and lateLeaves are a report of the order sent while it is being looked up
			lateExecuted, lateLeaves string
			lists                    int32
			base, quote, remaining   float64
		}{
			{
				name: "a partly filled order listed with its quote size alone", executed: "0.002", leaves: "820",
				listed: `"size_in_quote":true,"order_configuration":{"limit_limit_gtc":{"quote_size":"1000","limit_price":"90000"}}`,
				quote:  1000,
			},
			{
				name: "a partly filled order listed with both sizes", executed: "0.125", leaves: "33750",
				listed: `"order_configuration":{"limit_limit_gtc":{"base_size":"0.5","quote_size":"45000","limit_price":"90000"}}`,
				base:   0.5, quote: 45000, remaining: 0.375,
			},
			{
				name: "a partly filled order that has paid fees", executed: "0.25", leaves: "0.75", fees: "135",
				listed: `"order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"90000"}}`,
				base:   1, remaining: 0.75,
			},
			{
				name: "a partly filled stop limit order", orderType: OrderTypeStopLimit, executed: "0.25", leaves: "0.75",
				listed: `"order_configuration":{"stop_limit_stop_limit_gtc":{"base_size":"1","limit_price":"90000","stop_price":"91000","stop_direction":"STOP_DIRECTION_STOP_DOWN"}}`,
				base:   1, remaining: 0.75,
			},
			{
				name: "a pending order", status: OrderStatusPending, executed: "0", leaves: "1",
				listed: `"order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"90000"}}`,
				base:   1, remaining: 1,
			},
			{
				// The list's state can be older than the channel's: it gives the size before an edit made elsewhere
				// enlarged the order, which has since executed more than that
				name: "an order that executed more than the base size listed", executed: "1.25", leaves: "0.75",
				listed: `"order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"90000"}}`,
				base:   1,
			},
			{
				// An edit records the order's size, which its report older than the edit's response disputes with what
				// remains of the size the order was placed with
				name: "an order listed with the size an edit enlarged it to", editedBefore: 2, executed: "0.25", leaves: "0.75",
				listed: `"order_configuration":{"limit_limit_gtc":{"base_size":"2","limit_price":"90000"}}`,
				base:   2, remaining: 1.75,
			},
			{
				name: "an order listed with the size an edit reduced it to", editedBefore: 1, executed: "0.25", leaves: "1.75",
				listed: `"order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"90000"}}`,
				base:   1, remaining: 0.75,
			},
			{
				// The size an edit records while the order is being looked up is newer than the list's
				name: "an order an edit reduces while it is looked up", editedDuring: 1, executed: "0.25", leaves: "1.75",
				listed: `"order_configuration":{"limit_limit_gtc":{"base_size":"2","limit_price":"90000"}}`,
				base:   1, remaining: 0.75,
			},
			{
				name: "an order sized in quote that an edit gives a base size while it is looked up", editedDuring: 0.5, executed: "0.125", leaves: "33750",
				listed: `"size_in_quote":true,"order_configuration":{"limit_limit_gtc":{"quote_size":"45000","limit_price":"90000"}}`,
				base:   0.5, remaining: 0.375,
			},
			{
				// A report older than the edit's response disputes the size the edit recorded, which is still newer than
				// the list's
				name: "an order an edit enlarges while it is looked up, then a report older than the edit", editedDuring: 2, executed: "0.125", leaves: "0.875",
				lateExecuted: "0.25", lateLeaves: "0.75",
				listed: `"order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"90000"}}`,
				base:   2, remaining: 1.75,
			},
			{
				// The order's report while it is being looked up gives another size than the list's, so it is looked up
				// again
				name: "an order an edit made elsewhere reduces while it is looked up", executed: "0.25", leaves: "1.75",
				lateExecuted: "0.25", lateLeaves: "0.75",
				listed:   `"order_configuration":{"limit_limit_gtc":{"base_size":"2","limit_price":"90000"}}`,
				relisted: `"order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"90000"}}`,
				lists:    2, base: 1, remaining: 0.75,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				const orderID = "dddddddd-eeee-ffff-0000-999999999999"
				orderType := cmp.Or(tc.orderType, OrderTypeLimit)
				held := tc.editedDuring != 0 || tc.lateLeaves != ""
				listing, release := make(chan struct{}), make(chan struct{})
				listingOnce := sync.OnceFunc(func() { close(listing) })
				releaseOnce := sync.OnceFunc(func() { close(release) })
				t.Cleanup(releaseOnce)
				var lists atomic.Int32
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body string
					switch r.URL.Path {
					case "/api/v3/brokerage/orders/edit":
						body = `{"success":true,"errors":[]}`
					case "/api/v3/brokerage/orders/historical/batch":
						configuration := tc.listed
						if lists.Add(1) == 1 {
							listingOnce()
							if held {
								if !awaitRelease(t, r, release) {
									return
								}
							}
						} else if tc.relisted != "" {
							configuration = tc.relisted
						}
						body = `{"orders":[{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"SELL","status":"OPEN","order_type":"` + orderType + `","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0",` + configuration + `}],"has_next":false,"cursor":""}`
					default:
						assert.Failf(t, "the user channel should look the order up", "requested %s", r.URL.Path)
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				report := func(executed, leaves string) *WebsocketEnvelope {
					return &WebsocketEnvelope{
						Channel:   wsChannelUser,
						Timestamp: time.Date(2026, 10, 19, 1, 30, 0, 0, time.UTC),
						Events: json.RawMessage(`[{"type":"update","orders":[{"order_id":"` + orderID + `","order_side":"SELL","order_type":"` + orderType + `","status":"` + cmp.Or(tc.status, OrderStatusOpen) +
							`","product_id":"BTC-USD","product_type":"SPOT","time_in_force":"GOOD_UNTIL_CANCELLED","limit_price":"90000","cumulative_quantity":"` + executed +
							`","leaves_quantity":"` + leaves + `","total_fees":"` + cmp.Or(tc.fees, "0") + `"}]}]`),
					}
				}
				if tc.editedBefore != 0 {
					_, err := ex.EditOrder(t.Context(), &EditOrderRequest{OrderID: orderID, Price: 90000, Size: tc.editedBefore})
					require.NoErrorf(t, err, "EditOrder must not error for %s", tc.name)
				}
				require.NoErrorf(t, handleUser(t, ex, report(tc.executed, tc.leaves)), "wsHandleUser must not error for the report of %s", tc.name)
				relays := 2
				if held {
					awaitClosed(t, listing, "the order must be looked up")
					if tc.editedDuring != 0 {
						_, err := ex.EditOrder(t.Context(), &EditOrderRequest{OrderID: orderID, Price: 90000, Size: tc.editedDuring})
						require.NoErrorf(t, err, "EditOrder must not error for %s", tc.name)
					}
					if tc.lateLeaves != "" {
						require.NoErrorf(t, handleUser(t, ex, report(tc.lateExecuted, tc.lateLeaves)), "wsHandleUser must not error for the later report of %s", tc.name)
						relays++
					}
					releaseOnce()
				}
				awaitLookupsSettled(t, ex)
				assert.Equalf(t, cmp.Or(tc.lists, 1), lists.Load(), "the user channel should look up %s as often as its reports dispute the list", tc.name)
				got := relayed[[]order.Detail](ex)
				require.Lenf(t, got, relays, "the user channel must relay the reports, then the lookup, of %s", tc.name)
				lookup := got[len(got)-1]
				require.Lenf(t, lookup, 1, "the lookup must relay %s", tc.name)
				assert.Equalf(t, tc.base, lookup[0].Amount, "the lookup should relay the base size it settles on for %s", tc.name)
				assert.Equalf(t, tc.quote, lookup[0].QuoteAmount, "the lookup should relay the quote size it settles on for %s", tc.name)
				assert.Equalf(t, tc.remaining, lookup[0].RemainingAmount, "the lookup should relay what remains of the base size it settles on for %s", tc.name)
			})
		}
	})

	t.Run("relays an order a list or read finds closed while it is looked up as found", func(t *testing.T) {
		t.Parallel()
		const orderID = "dddddddd-eeee-ffff-0000-777777777777"
		row := func(status, filled string, quoteSized bool) string {
			size := `"size_in_quote":false,"order_configuration":{"limit_limit_gtc":{"base_size":"0.5","limit_price":"90000"}}`
			if quoteSized {
				size = `"size_in_quote":true,"order_configuration":{"limit_limit_gtc":{"quote_size":"100","limit_price":"90000"}}`
			}
			return `{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"SELL","status":"` + status + `","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"` + filled + `",` + size + `}`
		}
		for _, tc := range []struct {
			name, listed, filled string
			// read has a read of the order find it cancelled, having executed 0.1, while the list is held
			read bool
			// quoteSized sizes the order in the quote currency, 100, rather than the base currency, 0.5
			quoteSized bool
			// edited records an edit's size of 2 while the list is held, which is newer than the list's
			edited   bool
			status   order.Status
			executed float64
			// recorded is whether the lookup records the order's size, as it does for a live order
			recorded bool
		}{
			{name: "listed open", listed: OrderStatusOpen, filled: "0", status: order.Open, recorded: true},
			{name: "listed with its cancellation queued", listed: OrderStatusCancelQueued, filled: "0", status: order.Open, recorded: true},
			{name: "listed with an edit queued", listed: OrderStatusEditQueued, filled: "0", status: order.Open, recorded: true},
			{name: "listed with an edit queued older than an edit recorded meanwhile", listed: OrderStatusEditQueued, filled: "0", edited: true, status: order.Open, recorded: true},
			{name: "listed cancelled", listed: OrderStatusCancelled, filled: "0", status: order.Cancelled},
			{name: "listed cancelled having executed some", listed: OrderStatusCancelled, filled: "0.2", status: order.PartiallyFilledCancelled, executed: 0.2},
			{name: "listed filled leaving dust", listed: OrderStatusFilled, filled: "0.499999", status: order.Filled, executed: 0.499999},
			{name: "listed expired", listed: OrderStatusExpired, filled: "0", status: order.Expired},
			{name: "listed failed", listed: OrderStatusFailed, filled: "0", status: order.Rejected},
			{name: "sized in the quote currency and listed cancelled", listed: OrderStatusCancelled, filled: "0", quoteSized: true, status: order.Cancelled},
			{name: "listed open after a read found it cancelled", listed: OrderStatusOpen, filled: "0", read: true, status: order.PartiallyFilledCancelled, executed: 0.1},
			{name: "listed open after a read found it cancelled and an edit's late response recorded a size", listed: OrderStatusOpen, filled: "0", read: true, edited: true, status: order.PartiallyFilledCancelled, executed: 0.1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				listing, release := make(chan struct{}), make(chan struct{})
				listingOnce, releaseOnce := sync.OnceFunc(func() { close(listing) }), sync.OnceFunc(func() { close(release) })
				t.Cleanup(releaseOnce)
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body string
					switch r.URL.Path {
					case "/api/v3/brokerage/orders/historical/batch":
						listingOnce()
						if !awaitRelease(t, r, release) {
							return
						}
						body = `{"orders":[` + row(tc.listed, tc.filled, tc.quoteSized) + `],"has_next":false,"cursor":""}`
					case "/api/v3/brokerage/orders/historical/" + orderID:
						body = `{"order":` + row(OrderStatusCancelled, "0.1", false) + `}`
					case "/api/v3/brokerage/orders/historical/fills":
						body = `{"fills":[],"cursor":""}`
					default:
						assert.Failf(t, "the user channel should only look the order up", "requested %s", r.URL)
						http.NotFound(w, r)
						return
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the response should not error")
				}))
				require.NoErrorf(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusOpen, "0", "0.5")), "wsHandleUser must not error for an order %s", tc.name)
				awaitClosed(t, listing, "the order must be looked up")
				require.Lenf(t, relayed[[]order.Detail](ex), 1, "the user channel must relay an order %s as reported", tc.name)
				if tc.read {
					d, err := ex.GetOrderInfo(t.Context(), orderID, currency.NewBTCUSD(), asset.Spot)
					require.NoError(t, err, "GetOrderInfo must not error")
					require.Equal(t, order.PartiallyFilledCancelled, d.Status, "GetOrderInfo must read the order cancelled")
				}
				if tc.edited {
					ex.orderSizes.set(orderID, 2, 0)
				}
				releaseOnce()
				awaitLookupsSettled(t, ex)
				got := relayed[[]order.Detail](ex)
				require.Lenf(t, got, 1, "the lookup must relay an order %s", tc.name)
				require.Lenf(t, got[0], 1, "the lookup must relay an order %s alone", tc.name)
				assert.Equalf(t, tc.status, got[0][0].Status, "the lookup should relay the status of an order %s as found", tc.name)
				amount, quote := 0.5, 0.0
				switch {
				case tc.quoteSized:
					amount, quote = 0, 100
				case tc.edited && tc.recorded:
					amount = 2
				}
				assert.Equalf(t, amount, got[0][0].Amount, "the lookup should relay the base size of an order %s", tc.name)
				assert.Equalf(t, quote, got[0][0].QuoteAmount, "the lookup should relay the quote size of an order %s", tc.name)
				assert.Equalf(t, tc.executed, got[0][0].ExecutedAmount, "the lookup should relay what an order %s executed as found", tc.name)
				_, recorded := ex.orderSizes.get(orderID)
				assert.Equalf(t, tc.recorded, recorded, "the lookup should record the size of an order %s only while it is live", tc.name)
				if tc.recorded || tc.quoteSized {
					return
				}
				closing, executed := tc.listed, tc.filled
				if tc.read {
					closing, executed = OrderStatusCancelled, "0.1"
				}
				require.NoErrorf(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, closing, executed, "0")), "wsHandleUser must not error for the close of an order %s", tc.name)
				got = relayed[[]order.Detail](ex)
				require.Lenf(t, got, 1, "the user channel must relay its report of the close of an order %s", tc.name)
				require.Lenf(t, got[0], 1, "the user channel must relay its report of the close of an order %s alone", tc.name)
				assert.Equalf(t, tc.status, got[0][0].Status, "the user channel should relay the close of an order %s", tc.name)
				assert.Equalf(t, 0.5, got[0][0].Amount, "the user channel should relay the size an order %s closed with", tc.name)
			})
		}
	})
}

func TestWebsocketOrderDetail(t *testing.T) {
	t.Parallel()
	envelope := &WebsocketEnvelope{Channel: wsChannelUser, Timestamp: time.Date(2026, 10, 19, 1, 30, 0, 0, time.UTC)}
	for _, tc := range []struct {
		name                           string
		status                         string
		orderType                      string
		productID, productType         string
		base, quote                    float64
		executed, leaves               string
		amount, quoteAmount, remaining float64
		disputed                       bool
	}{
		{name: "an order with no recorded size", status: OrderStatusOpen, executed: "0.1", leaves: "0.4"},
		{name: "an order whose report agrees with its base size", status: OrderStatusOpen, base: 0.5, executed: "0.1", leaves: "0.4", amount: 0.5, remaining: 0.4},
		{name: "an order whose report gives it a larger base size", status: OrderStatusOpen, base: 0.02, executed: "0", leaves: "1000", amount: 0.02, disputed: true},
		{name: "an order whose report gives it a smaller base size", status: OrderStatusOpen, base: 0.5, executed: "0.1", leaves: "0.2", amount: 0.5, disputed: true},
		{name: "a pending order reported with its base size", status: OrderStatusPending, base: 0.5, executed: "0", leaves: "0.5", amount: 0.5, remaining: 0.5},
		{name: "a pending order whose report gives it a larger base size", status: OrderStatusPending, base: 0.02, executed: "0", leaves: "1000", amount: 0.02},
		{name: "a pending order whose report gives it a smaller base size", status: OrderStatusPending, base: 0.5, executed: "0.1", leaves: "0.2", amount: 0.5},
		{name: "a pending order whose quantities sum to its base size but for their floats' rounding", status: OrderStatusPending, base: 0.3, executed: "0.1", leaves: "0.2", amount: 0.3, remaining: 0.2},
		{name: "a pending order whose report gives it a base size a ten-thousandth larger", status: OrderStatusPending, base: 0.5, executed: "0.1", leaves: "0.4001", amount: 0.5},
		{name: "a pending order whose quantities, summed as decimals, are within the tolerance of its base size", status: OrderStatusPending, base: 10000.31468768, executed: "8441.40769293", leaves: "1558.90699476", amount: 10000.31468768, remaining: 1558.90699476},
		{name: "a queued order reported with its base size", status: OrderStatusQueued, base: 0.5, executed: "0", leaves: "0.5", amount: 0.5, remaining: 0.5},
		{name: "a queued order whose report gives it a larger base size", status: OrderStatusQueued, base: 0.02, executed: "0", leaves: "1000", amount: 0.02},
		{name: "a partly filled order reported with its base size while its cancel is queued", status: OrderStatusCancelQueued, base: 0.5, executed: "0.1", leaves: "0.4", amount: 0.5, remaining: 0.4},
		{name: "an order whose report gives it a larger base size while its cancel is queued", status: OrderStatusCancelQueued, base: 0.02, executed: "0", leaves: "1000", amount: 0.02},
		{name: "a partly filled order reported cancelled with its base size", status: OrderStatusCancelled, base: 0.5, executed: "0.1", leaves: "0.4", amount: 0.5, remaining: 0.4},
		{name: "a cancelled order whose report gives it a larger base size", status: OrderStatusCancelled, base: 0.02, executed: "0", leaves: "1000", amount: 0.02},
		{name: "a pending market order, whose quantities need not give its size", status: OrderStatusPending, orderType: OrderTypeMarket, base: 0.5, executed: "0", leaves: "0.4", amount: 0.5, remaining: 0.4},
		{name: "an order reported while an edit is queued", status: OrderStatusEditQueued, base: 0.02, executed: "0", leaves: "1000", amount: 0.02},
		{name: "an order reported at its recorded size while an edit is queued", status: OrderStatusEditQueued, base: 0.5, executed: "0", leaves: "0.5", amount: 0.5},
		{name: "a partly filled order reported while an edit is queued", status: OrderStatusEditQueued, base: 0.5, executed: "0.1", leaves: "0.2", amount: 0.5},
		{name: "a partly filled future reported while an edit is queued", status: OrderStatusEditQueued, productID: "BIP-20DEC30-CDE", productType: ProductTypeFuture, base: 2, executed: "0.5", leaves: "1", amount: 2},
		{name: "an order sized in both currencies", status: OrderStatusOpen, base: 0.5, quote: 1000, executed: "0.1", leaves: "800", amount: 0.5, quoteAmount: 1000, remaining: 0.4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWrapperTestExchange(t)
			const orderID = "dddddddd-eeee-ffff-0000-888888888888"
			productID, productType := tc.productID, tc.productType
			if productID == "" {
				productID, productType = "BTC-USD", ProductTypeSpot
			}
			if tc.base > 0 {
				ex.orderSizes.set(orderID, tc.base, tc.quote)
			}
			var o WebsocketUserOrder
			require.NoError(t, json.Unmarshal([]byte(`{"order_id":"`+orderID+`","order_side":"SELL","order_type":"`+cmp.Or(tc.orderType, OrderTypeLimit)+`","status":"`+tc.status+`","product_id":"`+productID+`","product_type":"`+productType+`","time_in_force":"GOOD_UNTIL_CANCELLED","limit_price":"90000","cumulative_quantity":"`+tc.executed+`","leaves_quantity":"`+tc.leaves+`"}`), &o), "unmarshalling the order must not error")
			d, err := ex.websocketOrderDetail(&o, envelope)
			require.NoErrorf(t, err, "websocketOrderDetail must not error for %s", tc.name)
			assert.Equalf(t, tc.amount, d.Amount, "websocketOrderDetail should relay the size of %s", tc.name)
			assert.Equalf(t, tc.quoteAmount, d.QuoteAmount, "websocketOrderDetail should relay the quote size of %s", tc.name)
			assert.InDeltaf(t, tc.remaining, d.RemainingAmount, 1e-12, "websocketOrderDetail should relay the remainder of %s", tc.name)
			size, ok := ex.orderSizes.get(orderID)
			assert.Equalf(t, tc.disputed, ok && size.disputed, "websocketOrderDetail should dispute the size of %s only when its report does", tc.name)
		})
	}
	t.Run("refuses an unknown product type", func(t *testing.T) {
		t.Parallel()
		_, err := newTestExchange(t).websocketOrderDetail(&WebsocketUserOrder{OrderID: "1", ProductType: "TELEPORT"}, envelope)
		assert.ErrorIs(t, err, errUnknownProductType, "websocketOrderDetail should error for an unknown product type")
	})
}

func TestReportedOrderSize(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		orderType        string
		status           string
		executed, leaves types.Number
		size             float64
		sized            bool
	}{
		{name: "an open limit order", orderType: OrderTypeLimit, status: OrderStatusOpen, executed: 0.1, leaves: 0.4, size: 0.5, sized: true},
		{name: "a pending limit order", orderType: OrderTypeLimit, status: OrderStatusPending, leaves: 0.5, size: 0.5, sized: true},
		{name: "a cancelled stop limit order", orderType: OrderTypeStopLimit, status: OrderStatusCancelled, executed: 0.2, leaves: 0.3, size: 0.5, sized: true},
		{name: "a bracket order", orderType: OrderTypeBracket, status: OrderStatusQueued, executed: 1, leaves: 2, size: 3, sized: true},
		{name: "a take profit/stop loss order", orderType: OrderTypeTakeProfitStopLoss, status: OrderStatusCancelQueued, executed: 1, leaves: 1, size: 2, sized: true},
		{name: "quantities whose floats' sum is off by its rounding", orderType: OrderTypeLimit, status: OrderStatusOpen, executed: 0.1, leaves: 0.2, size: 0.3, sized: true},
		{name: "eight decimal quantities near ten thousand", orderType: OrderTypeLimit, status: OrderStatusOpen, executed: 8441.40769293, leaves: 1558.90699476, size: 10000.31468769, sized: true},
		{name: "a market order, whose quantities need not give its size", orderType: OrderTypeMarket, status: OrderStatusOpen, executed: 0.1, leaves: 0.4},
		{name: "nothing remaining", orderType: OrderTypeLimit, status: OrderStatusFilled, executed: 0.5},
		{name: "a negative executed quantity", orderType: OrderTypeLimit, status: OrderStatusOpen, executed: -0.1, leaves: 0.4},
		{name: "an infinite remaining quantity", orderType: OrderTypeLimit, status: OrderStatusOpen, executed: 0.1, leaves: types.Number(math.Inf(1))},
		{name: "an infinite executed quantity", orderType: OrderTypeLimit, status: OrderStatusOpen, executed: types.Number(math.Inf(1)), leaves: 0.4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			size, sized := reportedOrderSize(&WebsocketUserOrder{OrderType: tc.orderType, Status: tc.status, CumulativeQuantity: tc.executed, LeavesQuantity: tc.leaves})
			assert.Equal(t, tc.sized, sized, "reportedOrderSize should report whether the quantities give a size")
			assert.Equal(t, tc.size, size, "reportedOrderSize should sum the quantities as decimals")
		})
	}
}

func TestOpenOrderSize(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status string
		size   float64
		sized  bool
	}{
		{status: OrderStatusOpen, size: 0.5, sized: true},
		{status: OrderStatusPending},
		{status: OrderStatusQueued},
		{status: OrderStatusEditQueued},
		{status: OrderStatusCancelQueued},
		{status: OrderStatusCancelled},
	} {
		t.Run(tc.status, func(t *testing.T) {
			t.Parallel()
			size, sized := openOrderSize(&WebsocketUserOrder{OrderType: OrderTypeLimit, Status: tc.status, CumulativeQuantity: 0.1, LeavesQuantity: 0.4})
			assert.Equalf(t, tc.sized, sized, "openOrderSize should give a size only for a report of an open order, not %s", tc.status)
			assert.Equalf(t, tc.size, size, "openOrderSize should give the size of an open order's report, not of a %s one", tc.status)
		})
	}
}

// userOrderEnvelope returns a user channel message reporting an order
func userOrderEnvelope(orderID, orderType, status, executed, remaining string) *WebsocketEnvelope {
	return &WebsocketEnvelope{
		Channel:   wsChannelUser,
		Timestamp: time.Date(2026, 10, 19, 1, 30, 0, 0, time.UTC),
		Events: json.RawMessage(`[{"type":"update","orders":[{"order_id":"` + orderID + `","order_side":"SELL","order_type":"` + orderType + `","status":"` + status +
			`","product_id":"BTC-USD","product_type":"SPOT","time_in_force":"GOOD_UNTIL_CANCELLED","limit_price":"90000","cumulative_quantity":"` + executed + `","leaves_quantity":"` + remaining + `"}]}]`),
	}
}

// listedOrder returns an order list holding a limit order of a base size
func listedOrder(orderID, size string) string {
	return `{"orders":[{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"SELL","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","size_in_quote":false,"order_configuration":{"limit_limit_gtc":{"base_size":"` + size + `","limit_price":"90000"}}}],"has_next":false,"cursor":""}`
}

// awaitClosed waits for a channel to close, failing the test rather than blocking when it never does
func awaitClosed(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		require.FailNow(t, msg)
	}
}

// awaitLookupsSettled waits until no size lookup is under way and each that ended has relayed its orders; a lookup
// leaves pending before it relays, holding the relay lock, so the lock is held while pending is read
func awaitLookupsSettled(t *testing.T, ex *Exchange) {
	t.Helper()
	require.Eventually(t, func() bool {
		ex.orderSizes.relayMu.Lock()
		defer ex.orderSizes.relayMu.Unlock()
		ex.orderSizes.m.Lock()
		defer ex.orderSizes.m.Unlock()
		return len(ex.orderSizes.pending) == 0
	}, 30*time.Second, time.Millisecond, "the size lookups must settle")
}

// awaitRelayedOrders returns the order updates relayed, waiting until there are n
func awaitRelayedOrders(t *testing.T, ex *Exchange, n int) [][]order.Detail {
	t.Helper()
	var got [][]order.Detail
	require.Eventuallyf(t, func() bool {
		got = append(got, relayed[[]order.Detail](ex)...)
		return len(got) >= n
	}, 30*time.Second, time.Millisecond, "%d order updates must be relayed", n)
	return got
}

func TestWebsocketHandleUser(t *testing.T) {
	t.Parallel()

	t.Run("settles a size edited elsewhere", func(t *testing.T) {
		t.Parallel()
		const orderID = "dddddddd-eeee-ffff-0000-333333333333"
		for _, tc := range []struct {
			name                         string
			base, quote                  float64
			orderType                    string
			status, executed, remaining  string
			listed                       string
			amount, quoteAmount, settled float64
		}{
			// An edit made elsewhere changes the size the order's quantities give, which a lookup settles
			{name: "edited elsewhere", base: 1, orderType: OrderTypeLimit, status: OrderStatusOpen, executed: "0", remaining: "2", listed: "2", amount: 1, settled: 2},
			{name: "edited elsewhere and partly filled", base: 1, orderType: OrderTypeLimit, status: OrderStatusOpen, executed: "0.5", remaining: "1.5", listed: "2", amount: 1, settled: 2},
			{name: "shrunk elsewhere", base: 2, orderType: OrderTypeStopLimit, status: OrderStatusOpen, executed: "0.25", remaining: "0.75", listed: "1", amount: 2, settled: 1},
			{name: "edited to a size whose quantities' floats round", base: 1, orderType: OrderTypeLimit, status: OrderStatusOpen, executed: "0.1", remaining: "0.2", listed: "0.3", amount: 1, settled: 0.3},
			// A report older than an edit's response gives the size before the edit, which the lookup does not take
			{name: "reported before an edit recorded", base: 2, orderType: OrderTypeLimit, status: OrderStatusOpen, executed: "0", remaining: "1", listed: "2", amount: 2, settled: 2},
			// The quantities' floats sum to 0.30000000000000004, not the size Coinbase holds
			{name: "unedited", base: 0.3, orderType: OrderTypeLimit, status: OrderStatusOpen, executed: "0.1", remaining: "0.2", amount: 0.3},
			// A pending order's remaining quantity can predate its size
			{name: "pending", base: 1, orderType: OrderTypeLimit, status: OrderStatusPending, executed: "0", remaining: "2", amount: 1},
			// An order sized in the quote currency reports what remains of its quote size
			{name: "sized in quote", quote: 100, orderType: OrderTypeLimit, status: OrderStatusOpen, executed: "0.0001", remaining: "20", quoteAmount: 100},
			{name: "sized in quote with a base size", base: 1, quote: 100, orderType: OrderTypeLimit, status: OrderStatusOpen, executed: "0.1", remaining: "90", amount: 1, quoteAmount: 100},
			// An edit cannot resize a TWAP order, whose quantities need not give its size
			{name: "not resizable", base: 1, orderType: OrderTypeTWAP, status: OrderStatusOpen, executed: "0", remaining: "2", amount: 1},
			{name: "nothing remaining", base: 1, orderType: OrderTypeLimit, status: OrderStatusOpen, executed: "0.5", remaining: "0", amount: 1},
			// A filled order that executed more than its size was enlarged by an edit elsewhere, and one that executed less
			// left dust unfilled
			{name: "filled after an edit elsewhere", base: 1, orderType: OrderTypeLimit, status: OrderStatusFilled, executed: "2", remaining: "0", amount: 2},
			{name: "filled leaving dust", base: 1, orderType: OrderTypeLimit, status: OrderStatusFilled, executed: "0.999999", remaining: "0", amount: 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var lists atomic.Int32
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if !assert.Equalf(t, "/api/v3/brokerage/orders/historical/batch", r.URL.Path, "the user channel should only look orders up for the order %s", tc.name) {
						http.NotFound(w, r)
						return
					}
					lists.Add(1)
					_, err := w.Write([]byte(listedOrder(orderID, tc.listed)))
					assert.NoError(t, err, "writing the response should not error")
				}))
				require.NoErrorf(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSD()}, false), "StorePairs must not error for the order %s", tc.name)
				ex.orderSizes.set(orderID, tc.base, tc.quote)
				require.NoErrorf(t, handleUser(t, ex, userOrderEnvelope(orderID, tc.orderType, tc.status, tc.executed, tc.remaining)), "wsHandleUser must not error for the order %s", tc.name)
				relays := 1
				if tc.listed != "" {
					relays = 2
				}
				got := awaitRelayedOrders(t, ex, relays)
				require.Lenf(t, got[0], 1, "the user channel must relay the order %s", tc.name)
				assert.Equalf(t, tc.amount, got[0][0].Amount, "the user channel should relay the order %s with its recorded size", tc.name)
				assert.Equalf(t, tc.quoteAmount, got[0][0].QuoteAmount, "the user channel should relay the order %s with its quote size", tc.name)
				if tc.listed == "" {
					assert.Lenf(t, got, 1, "the user channel should relay the order %s once", tc.name)
					assert.Zerof(t, lists.Load(), "the user channel should not look up the order %s", tc.name)
					if tc.status != OrderStatusFilled {
						size, ok := ex.orderSizes.get(orderID)
						require.Truef(t, ok, "the user channel must keep the size of the order %s", tc.name)
						assert.Equalf(t, tc.base, size.base, "the user channel should keep the size of the order %s", tc.name)
						assert.Equalf(t, tc.quote, size.quote, "the user channel should keep the quote size of the order %s", tc.name)
						assert.Falsef(t, size.disputed, "the user channel should not dispute the size of the order %s", tc.name)
					}
					return
				}
				assert.EqualValuesf(t, 1, lists.Load(), "the user channel should look up the order %s once", tc.name)
				require.Lenf(t, got, 2, "the user channel must relay the order %s again with the size looked up", tc.name)
				require.Lenf(t, got[1], 1, "the lookup must relay the order %s", tc.name)
				assert.Equalf(t, tc.settled, got[1][0].Amount, "the lookup should relay the order %s with its listed size", tc.name)
				size, ok := ex.orderSizes.get(orderID)
				require.Truef(t, ok, "the lookup must record the size of the order %s", tc.name)
				assert.Equalf(t, tc.settled, size.base, "the lookup should record the size of the order %s", tc.name)
				assert.Falsef(t, size.disputed, "the lookup should settle the dispute over the size of the order %s", tc.name)
			})
		}
	})

	t.Run("relays the latest report in a message", func(t *testing.T) {
		t.Parallel()
		const orderID = "dddddddd-eeee-ffff-0000-222222222222"
		report := func(status, leaves, filled string) string {
			return `{"order_id":"` + orderID + `","order_side":"SELL","order_type":"LIMIT","status":"` + status + `","product_id":"BTC-USD","product_type":"SPOT","time_in_force":"GOOD_UNTIL_CANCELLED","limit_price":"90000","cumulative_quantity":"` + filled + `","leaves_quantity":"` + leaves + `"}`
		}
		message := func(first, second string) *WebsocketEnvelope {
			return &WebsocketEnvelope{Channel: wsChannelUser, Timestamp: time.Now(), Events: json.RawMessage(`[{"type":"update","orders":[` + first + `,` + second + `]}]`)}
		}
		listed := func(t *testing.T) *Exchange {
			t.Helper()
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, err := w.Write([]byte(`{"orders":[{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"SELL","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{"limit_limit_gtc":{"base_size":"1","limit_price":"90000"}}}],"has_next":false,"cursor":""}`))
				assert.NoError(t, err, "writing the response should not error")
			}))
			return ex
		}

		ex := listed(t)
		require.NoError(t, handleUser(t, ex, message(report(OrderStatusOpen, "1", "0"), report(OrderStatusCancelled, "0", "0"))), "wsHandleUser must not error")
		awaitLookupsSettled(t, ex)
		var statuses []order.Status
		for _, details := range relayed[[]order.Detail](ex) {
			for i := range details {
				statuses = append(statuses, details[i].Status)
			}
		}
		assert.Equal(t, []order.Status{order.Open, order.Cancelled}, statuses, "an order a message closes should not be relayed open again")
		_, ok := ex.orderSizes.get(orderID)
		assert.False(t, ok, "an order a message closes should not have its size recorded")

		ex = listed(t)
		require.NoError(t, handleUser(t, ex, message(report(OrderStatusOpen, "1", "0"), report(OrderStatusOpen, "0.5", "0.5"))), "wsHandleUser must not error")
		awaitLookupsSettled(t, ex)
		got := relayed[[]order.Detail](ex)
		require.Len(t, got, 2, "the message and the lookup must each relay once")
		require.Len(t, got[1], 1, "the lookup must relay the order")
		assert.Equal(t, 0.5, got[1][0].ExecutedAmount, "the lookup should relay the message's latest fill")
		assert.Equal(t, 1.0, got[1][0].Amount, "the lookup should relay the size listed")
	})

	t.Run("relays an order first seen filled", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			orderType string
			executed  string
			amount    float64
		}{
			// An order placed elsewhere that filled at once is first reported filled, without a size recorded
			{orderType: OrderTypeMarket, executed: "1", amount: 1},
			{orderType: OrderTypeLimit, executed: "0.5", amount: 0.5},
		} {
			t.Run(subtestName(tc.orderType), func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketTestExchange(t)
				require.NoErrorf(t, handleUser(t, ex, userOrderEnvelope("first-seen", tc.orderType, OrderStatusFilled, tc.executed, "0")), "wsHandleUser must not error for a filled %s order", tc.orderType)
				got := relayed[[]order.Detail](ex)
				require.Lenf(t, got, 1, "the user channel must relay the filled %s order once", tc.orderType)
				require.Lenf(t, got[0], 1, "the user channel must relay the filled %s order", tc.orderType)
				assert.Equalf(t, tc.amount, got[0][0].Amount, "the user channel should relay a filled %s order with the amount it executed", tc.orderType)
			})
		}
	})

	t.Run("relays quote sized orders", func(t *testing.T) {
		t.Parallel()
		const orderID = "dddddddd-eeee-ffff-0000-bbbbbbbbbbbb"
		for _, tc := range []struct {
			name                        string
			base, quote                 float64
			status, executed, remaining string
			amount, remainingAmount     float64
		}{
			// The report gives what remains of the quote size, so what remains of the base size is what is not executed
			{name: "open with a base size", base: 1, quote: 100, status: OrderStatusOpen, executed: "0.1", remaining: "90", amount: 1, remainingAmount: 0.9},
			{name: "open without a base size", quote: 100, status: OrderStatusOpen, executed: "0.0001", remaining: "20"},
			// A filled order without a base size takes the base amount it executed as its size
			{name: "filled without a base size", quote: 100, status: OrderStatusFilled, executed: "0.001", remaining: "0", amount: 0.001},
			{name: "filled with a base size", base: 1, quote: 100, status: OrderStatusFilled, executed: "1", remaining: "0", amount: 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketTestExchange(t)
				ex.orderSizes.set(orderID, tc.base, tc.quote)
				require.NoErrorf(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, tc.status, tc.executed, tc.remaining)), "wsHandleUser must not error for the order %s", tc.name)
				got := relayed[[]order.Detail](ex)
				require.Lenf(t, got, 1, "the user channel must relay the order %s once", tc.name)
				require.Lenf(t, got[0], 1, "the user channel must relay the order %s", tc.name)
				assert.Equalf(t, tc.amount, got[0][0].Amount, "the user channel should relay the order %s with its base size", tc.name)
				assert.Equalf(t, tc.quote, got[0][0].QuoteAmount, "the user channel should relay the order %s with its quote size", tc.name)
				assert.Equalf(t, tc.remainingAmount, got[0][0].RemainingAmount, "the user channel should relay what remains of the order %s in its base currency", tc.name)
			})
		}
	})

	t.Run("sizes an order reported filled after its close", func(t *testing.T) {
		t.Parallel()
		const orderID = "dddddddd-eeee-ffff-0000-cccccccccccc"
		// The cases run in order before the closed order below, as one loop ran them
		for _, tc := range []struct {
			name        string
			base, quote float64
			executed    string
			amount      float64
		}{
			// Coinbase can mark an order filled leaving dust, so a report of it after its close keeps the size it closed with
			{name: "filled leaving dust", base: 1, executed: "0.999999", amount: 1},
			{name: "filled beyond its size", base: 1, executed: "2", amount: 2},
			{name: "sized in quote", quote: 100, executed: "0.5", amount: 0.5},
			{name: "unrecorded", executed: "0.5", amount: 0.5},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ex := newWebsocketTestExchange(t)
				if tc.base > 0 || tc.quote > 0 {
					ex.orderSizes.set(orderID, tc.base, tc.quote)
				}
				for range 2 {
					require.NoErrorf(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusFilled, tc.executed, "0")), "wsHandleUser must not error for the order %s", tc.name)
				}
				got := relayed[[]order.Detail](ex)
				require.Lenf(t, got, 2, "the user channel must relay each report of the order %s", tc.name)
				for i := range got {
					require.Lenf(t, got[i], 1, "the user channel must relay the order %s", tc.name)
					assert.Equalf(t, tc.amount, got[i][0].Amount, "report %d of the order %s should be relayed with the size it closed with", i+1, tc.name)
				}
			})
		}
		// A list that reads the order closed forgets its recorded size before the user channel reports the close
		ex := newWebsocketTestExchange(t)
		ex.orderSizes.set(orderID, 1, 0)
		listed := &Order{
			OrderID:            orderID,
			ProductID:          "BTC-USD",
			ProductType:        ProductTypeSpot,
			OrderConfiguration: &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 1, LimitPrice: 90000}},
			Side:               OrderSideSell,
			Status:             OrderStatusFilled,
			TimeInForce:        TimeInForceGoodUntilCancelled,
			FilledSize:         0.999999,
			OrderType:          OrderTypeLimit,
		}
		_, err := ex.orderDetail(listed, ex.orderSizes.stamp())
		require.NoError(t, err, "orderDetail must not error")
		require.NoError(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusFilled, "0.999999", "0")), "wsHandleUser must not error")
		got := relayed[[]order.Detail](ex)
		require.Len(t, got, 1, "the user channel must relay the order's close")
		require.Len(t, got[0], 1, "the user channel must relay the order")
		assert.Equal(t, 1.0, got[0][0].Amount, "the user channel should relay an order a list read closed with the size it closed with")
		// A later report executing more than the size an order closed with takes what it executed, as a filled order's size
		// is never below its fill
		ex = newWebsocketTestExchange(t)
		ex.orderSizes.set(orderID, 1, 0)
		for _, executed := range []string{"1", "2"} {
			require.NoErrorf(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusFilled, executed, "0")), "wsHandleUser must not error for the report executing %s", executed)
		}
		got = relayed[[]order.Detail](ex)
		require.Len(t, got, 2, "the user channel must relay each report of the order")
		require.Len(t, got[1], 1, "the user channel must relay the order")
		assert.Equal(t, 2.0, got[1][0].Amount, "a later report executing more than the size the order closed with should take what it executed")
	})

	t.Run("sizes an order reported cancelled after its close", func(t *testing.T) {
		t.Parallel()
		const orderID = "dddddddd-eeee-ffff-0000-dddddddddddd"
		// A close reported again, which the record no longer holds, keeps the size the order closed with
		// The cases run in order before the listed cancellation below, as one loop ran them
		for _, tc := range []struct{ name, orderType, status, executed string }{
			{name: "partly filled limit order cancelled", orderType: OrderTypeLimit, status: OrderStatusCancelled, executed: "0.25"},
			{name: "unfilled limit order cancelled", orderType: OrderTypeLimit, status: OrderStatusCancelled, executed: "0"},
			{name: "partly filled stop limit order cancelled", orderType: OrderTypeStopLimit, status: OrderStatusCancelled, executed: "0.25"},
			{name: "partly filled market order cancelled", orderType: OrderTypeMarket, status: OrderStatusCancelled, executed: "0.25"},
			{name: "partly filled limit order expired", orderType: OrderTypeLimit, status: OrderStatusExpired, executed: "0.25"},
			{name: "unfilled limit order failed", orderType: OrderTypeLimit, status: OrderStatusFailed, executed: "0"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ex := newWebsocketTestExchange(t)
				ex.orderSizes.set(orderID, 1, 0)
				for range 2 {
					require.NoErrorf(t, handleUser(t, ex, userOrderEnvelope(orderID, tc.orderType, tc.status, tc.executed, "0")), "wsHandleUser must not error for the %s %s report executing %s", tc.orderType, tc.status, tc.executed)
				}
				got := relayed[[]order.Detail](ex)
				require.Lenf(t, got, 2, "the user channel must relay each %s %s report executing %s", tc.orderType, tc.status, tc.executed)
				for i := range got {
					require.Lenf(t, got[i], 1, "the user channel must relay the order in %s %s report %d executing %s", tc.orderType, tc.status, i+1, tc.executed)
					assert.Equalf(t, 1.0, got[i][0].Amount, "%s %s report %d executing %s should be relayed with the size the order closed with", tc.orderType, tc.status, i+1, tc.executed)
				}
			})
		}
		// So does a cancellation a list read before the user channel reported it
		ex := newWebsocketTestExchange(t)
		ex.orderSizes.set(orderID, 1, 0)
		listed := &Order{
			OrderID:            orderID,
			ProductID:          "BTC-USD",
			ProductType:        ProductTypeSpot,
			OrderConfiguration: &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 1, LimitPrice: 90000}},
			Side:               OrderSideSell,
			Status:             OrderStatusCancelled,
			TimeInForce:        TimeInForceGoodUntilCancelled,
			FilledSize:         0.25,
			OrderType:          OrderTypeLimit,
		}
		_, err := ex.orderDetail(listed, ex.orderSizes.stamp())
		require.NoError(t, err, "orderDetail must not error")
		require.NoError(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusCancelled, "0.25", "0")), "wsHandleUser must not error for the cancellation")
		got := relayed[[]order.Detail](ex)
		require.Len(t, got, 1, "the user channel must relay the cancellation")
		require.Len(t, got[0], 1, "the user channel must relay the order")
		assert.Equal(t, 1.0, got[0][0].Amount, "the user channel should relay an order a list read cancelled with the size it closed with")
		// An order first reported cancelled has no size, as its report doesn't say which currency its remaining quantity is in
		ex = newWebsocketTestExchange(t)
		require.NoError(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusCancelled, "0.25", "0")), "wsHandleUser must not error for an order first reported cancelled")
		got = relayed[[]order.Detail](ex)
		require.Len(t, got, 1, "the user channel must relay the order first reported cancelled")
		require.Len(t, got[0], 1, "the user channel must relay the order")
		assert.Zero(t, got[0][0].Amount, "the user channel should relay an order first reported cancelled without a size")
	})

	t.Run("relays an order listed without a size as reported, without looking it up", func(t *testing.T) {
		t.Parallel()
		const orderID = "dddddddd-eeee-ffff-0000-eeeeeeeeeeee"
		var lists atomic.Int32
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			lists.Add(1)
			_, err := w.Write([]byte(`{"orders":[{"order_id":"` + orderID + `","product_id":"BTC-USD","product_type":"SPOT","side":"SELL","status":"OPEN","order_type":"LIMIT","time_in_force":"GOOD_UNTIL_CANCELLED","filled_size":"0","order_configuration":{}}],"has_next":false,"cursor":""}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
		// A list read the live order with a configuration this package does not decode, so recorded it without a size
		listed := &Order{
			OrderID:            orderID,
			ProductID:          "BTC-USD",
			ProductType:        ProductTypeSpot,
			OrderConfiguration: &OrderConfiguration{},
			Side:               OrderSideSell,
			Status:             OrderStatusOpen,
			TimeInForce:        TimeInForceGoodUntilCancelled,
			OrderType:          OrderTypeLimit,
		}
		_, err := ex.orderDetail(listed, ex.orderSizes.stamp())
		require.NoError(t, err, "orderDetail must not error")
		require.NoError(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusOpen, "0", "2")), "wsHandleUser must not error")
		awaitLookupsSettled(t, ex)
		got := relayed[[]order.Detail](ex)
		require.Len(t, got, 1, "the user channel must relay the order once")
		require.Len(t, got[0], 1, "the user channel must relay the order")
		assert.Zero(t, got[0][0].Amount, "the user channel should relay the order without a size")
		// The report's remaining quantity is in the currency the order was placed in, which the list did not say
		assert.Zero(t, got[0][0].RemainingAmount, "the user channel should relay no remaining amount for an order of unknown size")
		assert.Zero(t, lists.Load(), "the user channel should not look up an order its list gave no size")
		size, ok := ex.orderSizes.get(orderID)
		require.True(t, ok, "the user channel must keep the order's record")
		assert.False(t, size.disputed, "the user channel should not dispute a size the list left out")
	})
}

func TestWebsocketRelayUserCloses(t *testing.T) {
	t.Parallel()
	report := func(orderID, productType, status, executed, remaining string) string {
		return `{"order_id":"` + orderID + `","order_side":"SELL","order_type":"LIMIT","status":"` + status + `","product_id":"BTC-USD","product_type":"` + productType +
			`","time_in_force":"GOOD_UNTIL_CANCELLED","limit_price":"90000","cumulative_quantity":"` + executed + `","leaves_quantity":"` + remaining + `"}`
	}
	envelope := func(events string) *WebsocketEnvelope {
		return &WebsocketEnvelope{Channel: wsChannelUser, Timestamp: time.Date(2026, 10, 19, 1, 30, 0, 0, time.UTC), Events: json.RawMessage(events)}
	}

	t.Run("relays the closes it can read and reports the one it cannot", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		err := ex.wsRelayUserCloses(t.Context(), envelope(`[{"type":"update","orders":[`+report("cancelled", ProductTypeSpot, OrderStatusCancelled, "0", "0")+`,`+
			report("unreadable", "UNKNOWN_PRODUCT_TYPE", OrderStatusCancelled, "0", "0")+`]},{"type":"update","orders":[`+report("filled", ProductTypeSpot, OrderStatusFilled, "1", "0")+`]}]`))
		assert.ErrorIs(t, err, errUnknownProductType, "wsRelayUserCloses should report a close whose product it cannot read")
		got := relayed[[]order.Detail](ex)
		require.Len(t, got, 1, "wsRelayUserCloses must relay the closes of every event together")
		require.Len(t, got[0], 2, "wsRelayUserCloses must relay both closes it can read")
		assert.Equal(t, "cancelled", got[0][0].OrderID, "wsRelayUserCloses should relay the cancellation first")
		assert.Equal(t, order.Cancelled, got[0][0].Status, "wsRelayUserCloses should relay the cancellation's status")
		assert.Equal(t, "filled", got[0][1].OrderID, "wsRelayUserCloses should relay the fill of the next event")
		assert.Equal(t, order.Filled, got[0][1].Status, "wsRelayUserCloses should relay the fill's status")
	})

	t.Run("reports every close it cannot read", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		err := ex.wsRelayUserCloses(t.Context(), envelope(`[{"type":"update","orders":[`+report("first unreadable", "UNKNOWN_PRODUCT_TYPE", OrderStatusCancelled, "0", "0")+`,`+
			report("last unreadable", "UNKNOWN_PRODUCT_TYPE", OrderStatusFilled, "1", "0")+`]}]`))
		for _, orderID := range []string{"first unreadable", "last unreadable"} {
			assert.ErrorContainsf(t, err, orderID, "wsRelayUserCloses should report the %s close", orderID)
		}
		assert.Empty(t, relayed[any](ex), "wsRelayUserCloses should relay no close it cannot read")
	})

	t.Run("relays each close as the channel's handler relays it", func(t *testing.T) {
		t.Parallel()
		events := `[{"type":"update","orders":[` + report("cancelled", ProductTypeSpot, OrderStatusCancelled, "0.1", "0.4") + `,` + report("filled", ProductTypeSpot, OrderStatusFilled, "1", "0") + `]}]`
		stale, current := newWebsocketTestExchange(t), newWebsocketTestExchange(t)
		stale.Name = current.Name
		for _, ex := range []*Exchange{stale, current} {
			ex.orderSizes.set("cancelled", 0.5, 0)
		}
		require.NoError(t, stale.wsRelayUserCloses(t.Context(), envelope(events)), "wsRelayUserCloses must not error")
		require.NoError(t, handleUser(t, current, envelope(events)), "wsHandleUser must not error")
		want := relayed[[]order.Detail](current)
		require.Len(t, want, 1, "wsHandleUser must relay the closes together")
		require.Len(t, want[0], 2, "wsHandleUser must relay both closes")
		require.Equal(t, 0.4, want[0][0].RemainingAmount, "wsHandleUser must relay what remains of the cancelled order")
		assert.Equal(t, want, relayed[[]order.Detail](stale), "wsRelayUserCloses should relay each close as wsHandleUser does")
	})

	t.Run("relays nothing for a message reporting no close", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		err := ex.wsRelayUserCloses(t.Context(), envelope(`[{"type":"update","orders":[`+report("open", ProductTypeSpot, OrderStatusOpen, "0", "0")+`,`+
			report("unknown", ProductTypeSpot, OrderStatusUnknown, "0", "0")+`,`+report("undocumented", ProductTypeSpot, "AN_UNDOCUMENTED_STATUS", "0", "0")+`]}]`))
		require.NoError(t, err, "wsRelayUserCloses must not error for a message reporting no close")
		assert.Empty(t, relayed[any](ex), "wsRelayUserCloses should relay nothing for a message reporting no close")
	})

	t.Run("refuses events it cannot decode", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		require.Error(t, ex.wsRelayUserCloses(t.Context(), envelope(`{"type":"update"}`)), "wsRelayUserCloses must refuse events that are not a list")
		assert.Empty(t, relayed[any](ex), "wsRelayUserCloses should relay nothing from events it cannot decode")
	})

	t.Run("relays holding the relay lock", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		closes := envelope(`[{"type":"update","orders":[` + report("cancelled", ProductTypeSpot, OrderStatusCancelled, "0", "0") + `]}]`)
		ctx := t.Context()
		assertWaitsForLock(t, &ex.orderSizes.relayMu, func() error {
			return ex.wsRelayUserCloses(ctx, closes)
		}, "wsRelayUserCloses")
		lockCtx := &relayLockContext{Context: t.Context(), lock: &ex.orderSizes.relayMu}
		require.NoError(t, awaitHandled(t, func(context.Context) error { return ex.wsRelayUserCloses(lockCtx, closes) }), "wsRelayUserCloses must not error")
		require.Positive(t, lockCtx.held.Load()+lockCtx.free.Load(), "wsRelayUserCloses's relay must read the context it is given")
		assert.Zero(t, lockCtx.free.Load(), "wsRelayUserCloses should relay holding the relay lock")
	})

	t.Run("observes a close only once it holds the relay lock", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		claimed, started := ex.orderSizes.claim([]order.Detail{{OrderID: "cancelled", Status: order.Open}})
		require.Equal(t, []string{"cancelled"}, claimed, "claim must claim the order")
		observed := func() bool {
			ex.orderSizes.m.Lock()
			defer ex.orderSizes.m.Unlock()
			lookup, ok := ex.orderSizes.pending["cancelled"]
			return ok && lookup.latest.Status == order.Cancelled
		}
		closes := envelope(`[{"type":"update","orders":[` + report("cancelled", ProductTypeSpot, OrderStatusCancelled, "0", "0") + `]}]`)
		ex.orderSizes.relayMu.Lock()
		handled := make(chan error, 1)
		go func() { handled <- ex.wsRelayUserCloses(t.Context(), closes) }()
		assert.Never(t, observed, 50*time.Millisecond, 5*time.Millisecond, "wsRelayUserCloses should not observe a close before it holds the relay lock")
		ex.orderSizes.relayMu.Unlock()
		select {
		case err := <-handled:
			require.NoError(t, err, "wsRelayUserCloses must not error")
		case <-time.After(30 * time.Second):
			require.FailNow(t, "wsRelayUserCloses must return once the relay lock is released")
		}
		assert.True(t, observed(), "wsRelayUserCloses should observe the close once it holds the relay lock")
		ex.orderSizes.release(claimed, started)
	})
}

func TestEditOrderReportedBeforeResponse(t *testing.T) {
	t.Parallel()
	const orderID = "dddddddd-eeee-ffff-0000-444444444444"
	var ex *Exchange
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body string
		switch r.URL.Path {
		case "/api/v3/brokerage/orders/edit":
			// The user channel reports the edit before Coinbase answers the request
			// The reader's context outlives the request, as the connection's does
			assert.NoError(t, ex.wsHandleUser(t.Context(), userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusOpen, "0", "2")), "wsHandleUser should not error for the edit's report")
			body = `{"success":true,"errors":[]}`
		case "/api/v3/brokerage/orders/historical/batch":
			body = listedOrder(orderID, "2")
		default:
			assert.Failf(t, "EditOrder should edit the order and the user channel look it up", "requested %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "writing the response should not error")
	}))
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSD()}, false), "StorePairs must not error")
	ex.orderSizes.set(orderID, 1, 0)
	_, err := ex.EditOrder(t.Context(), &EditOrderRequest{OrderID: orderID, Price: 90000, Size: 2})
	require.NoError(t, err, "EditOrder must not error")
	// The edit's report is relayed with the size recorded before it, and the lookup it starts relays the edited size
	got := awaitRelayedOrders(t, ex, 2)
	require.Len(t, got, 2, "the user channel must relay the edit's report and the lookup's")
	assert.Equal(t, 1.0, got[0][0].Amount, "the user channel should relay the edit's report with the size it had recorded")
	last := got[1]
	require.Len(t, last, 1, "the user channel must relay the edited order")
	assert.Equal(t, 2.0, last[0].Amount, "the user channel should relay an edit reported before its response with the edited size")
	assert.Equal(t, 2.0, last[0].RemainingAmount, "the user channel should relay what remains of the edited order")
	size, ok := ex.orderSizes.get(orderID)
	require.True(t, ok, "the edited order's size must be recorded")
	assert.Equal(t, 2.0, size.base, "the edited order's size should be recorded")
}

func TestEditOrderAnsweredDuringLookup(t *testing.T) {
	t.Parallel()
	const orderID = "dddddddd-eeee-ffff-0000-888888888888"
	listing, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)
	var ex *Exchange
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body string
		switch r.URL.Path {
		case "/api/v3/brokerage/orders/edit":
			// Coinbase answers the edit while the lookup its report starts is listing the order
			assert.NoError(t, ex.wsHandleUser(t.Context(), userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusOpen, "0", "2")), "wsHandleUser should not error for the edit's report")
			select {
			case <-listing:
			case <-time.After(30 * time.Second):
				assert.Fail(t, "the edit's report should start a lookup")
			}
			body = `{"success":true,"errors":[]}`
		case "/api/v3/brokerage/orders/historical/batch":
			close(listing)
			if !awaitRelease(t, r, release) {
				return
			}
			// The list reads the order as it was before the edit
			body = listedOrder(orderID, "1")
		default:
			assert.Failf(t, "EditOrder should edit the order and the user channel look it up", "requested %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "writing the response should not error")
	}))
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSD()}, false), "StorePairs must not error")
	ex.orderSizes.set(orderID, 1, 0)
	_, err := ex.EditOrder(t.Context(), &EditOrderRequest{OrderID: orderID, Price: 90000, Size: 2})
	require.NoError(t, err, "EditOrder must not error")
	require.Len(t, relayed[[]order.Detail](ex), 1, "the user channel must relay the edit's report alone while the lookup lists the order")
	releaseOnce()
	// The edited size, recorded once Coinbase answered, is newer than the list's
	got := awaitRelayedOrders(t, ex, 1)
	require.Len(t, got, 1, "the lookup must relay the order once")
	require.Len(t, got[0], 1, "the lookup must relay the order")
	assert.Equal(t, 2.0, got[0][0].Amount, "the lookup should relay the edited size")
}

func TestWebsocketLookUpOrderSizesOlderList(t *testing.T) {
	t.Parallel()
	const orderID = "dddddddd-eeee-ffff-0000-666666666666"
	listing, looking := make(chan struct{}), make(chan struct{})
	releaseList, releaseLookup := make(chan struct{}), make(chan struct{})
	var lookups atomic.Int32
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		size, wait := "1", releaseList
		switch r.URL.Query().Has("order_ids") {
		case true:
			if lookups.Add(1) != 1 {
				size, wait = "3", nil
				break
			}
			size, wait = "2", releaseLookup
			close(looking)
		default:
			close(listing)
		}
		if wait != nil && !awaitRelease(t, r, wait) {
			return
		}
		_, err := w.Write([]byte(listedOrder(orderID, size)))
		assert.NoError(t, err, "writing the response should not error")
	}))
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSD()}, false), "StorePairs must not error")
	ex.orderSizes.set(orderID, 1, 0)
	// An unrelated list of the live orders begins before the order is edited elsewhere, and reads it at its old size
	listed := make(chan error, 1)
	go func() {
		_, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		listed <- err
	}()
	awaitClosed(t, listing, "the live orders must be listed")
	require.NoError(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusOpen, "0", "2")), "wsHandleUser must not error for the first edit's report")
	awaitClosed(t, looking, "the order must be looked up")
	require.NoError(t, handleUser(t, ex, userOrderEnvelope(orderID, OrderTypeLimit, OrderStatusOpen, "0", "3")), "wsHandleUser must not error for the second edit's report")
	// The older list records the old size while the lookup is under way, and the lookup lists the first edit's
	close(releaseList)
	select {
	case err := <-listed:
		require.NoError(t, err, "GetActiveOrders must not error")
	case <-time.After(30 * time.Second):
		require.FailNow(t, "GetActiveOrders must return")
	}
	close(releaseLookup)
	got := awaitRelayedOrders(t, ex, 3)
	assert.EqualValues(t, 2, lookups.Load(), "the order should be looked up again despite the older list")
	require.Len(t, got, 3, "the user channel must relay the two reports, then the second lookup's")
	require.Len(t, got[2], 1, "the second lookup must relay the order")
	assert.Equal(t, 3.0, got[2][0].Amount, "the second lookup should relay the latest edit's size")
	size, ok := ex.orderSizes.get(orderID)
	require.True(t, ok, "the lookup must record the order's size")
	assert.Equal(t, 3.0, size.base, "the lookup should record the latest edit's size")
	assert.False(t, size.disputed, "the lookup should settle the dispute")
}

// listedLimitSell returns a listed limit sell of 0.5 BTC-USD that has executed 0.1
func listedLimitSell(orderID, productType, status string) *Order {
	return &Order{
		OrderID: orderID, ProductID: "BTC-USD", ProductType: productType, Side: OrderSideSell, Status: status, OrderType: OrderTypeLimit,
		TimeInForce: TimeInForceGoodUntilCancelled, FilledSize: 0.1, OrderConfiguration: &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 0.5, LimitPrice: 90000}},
	}
}

func TestRelayLookedUpOrders(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	claimed, started := ex.orderSizes.claim([]order.Detail{{OrderID: "unreadable", Status: order.Open}, {OrderID: "cancelled", Status: order.Open}})
	require.Equal(t, []string{"unreadable", "cancelled"}, claimed, "claim must claim both orders")
	ex.relayLookedUpOrders(t.Context(), []Order{*listedLimitSell("unreadable", "UNKNOWN_PRODUCT_TYPE", OrderStatusCancelled), *listedLimitSell("cancelled", ProductTypeSpot, OrderStatusCancelled)})
	ex.orderSizes.release(claimed, started)
	var errs []error
	var got [][]order.Detail
	for _, p := range relayed[any](ex) {
		switch v := p.(type) {
		case error:
			errs = append(errs, v)
		case []order.Detail:
			got = append(got, v)
		}
	}
	require.Len(t, errs, 1, "relayLookedUpOrders must report the listed close it cannot read")
	assert.ErrorIs(t, errs[0], errUnknownProductType, "relayLookedUpOrders should report why it cannot read the listed close")
	require.Len(t, got, 1, "relayLookedUpOrders must relay the orders looked up together")
	require.Len(t, got[0], 2, "relayLookedUpOrders must relay both orders looked up")
	assert.Equal(t, order.Detail{OrderID: "unreadable", Status: order.Open, Amount: 0.5, RemainingAmount: 0.5}, got[0][0],
		"relayLookedUpOrders should relay the channel's report of an order whose listed close it cannot read, with the size listed")
	assert.Equal(t, "cancelled", got[0][1].OrderID, "relayLookedUpOrders should relay the order it can read second")
	assert.Equal(t, order.PartiallyFilledCancelled, got[0][1].Status, "relayLookedUpOrders should relay an order listed closed as listed")
	assert.Equal(t, 0.1, got[0][1].ExecutedAmount, "relayLookedUpOrders should relay what an order listed closed executed")
}

func TestNoteClosedOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, productType, status string
		lookedUp                  bool
		err                       error
		// relayed is the status the order's lookup relays: the found order's, or the channel's report's when left to it
		relayed order.Status
	}{
		{name: "has the lookup relay an order found closed as found", productType: ProductTypeSpot, status: OrderStatusCancelled, lookedUp: true, relayed: order.PartiallyFilledCancelled},
		{name: "leaves a live order to its lookup", productType: ProductTypeSpot, status: OrderStatusOpen, lookedUp: true, relayed: order.Open},
		{name: "leaves an order whose status it cannot read to its lookup", productType: ProductTypeSpot, status: "AN_UNDOCUMENTED_STATUS", lookedUp: true, relayed: order.Open},
		{name: "reports an order found closed that it cannot read", productType: "UNKNOWN_PRODUCT_TYPE", status: OrderStatusCancelled, lookedUp: true, err: errUnknownProductType, relayed: order.Open},
		{name: "leaves an order not being looked up to its record", productType: ProductTypeSpot, status: OrderStatusCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			if !tc.lookedUp {
				ex.orderSizes.set("order", 0, 100)
				require.NoError(t, ex.noteClosedOrder(listedLimitSell("order", tc.productType, tc.status)), "noteClosedOrder must not error for an order not being looked up")
				size, ok := ex.orderSizes.get("order")
				require.True(t, ok, "noteClosedOrder must leave the order's record")
				assert.Equal(t, 100.0, size.quote, "noteClosedOrder should leave the order's recorded quote size")
				return
			}
			claimed, _ := ex.orderSizes.claim([]order.Detail{{OrderID: "order", Status: order.Open}})
			require.Equal(t, []string{"order"}, claimed, "claim must claim the order")
			assert.ErrorIsf(t, ex.noteClosedOrder(listedLimitSell("order", tc.productType, tc.status)), tc.err, "noteClosedOrder should return the expected error when it %s", tc.name)
			d, outcome := ex.orderSizes.complete("order", 0.5, 0)
			require.Equalf(t, lookupRelay, outcome, "complete must relay the order after noteClosedOrder %s", tc.name)
			assert.Equalf(t, tc.relayed, d.Status, "the lookup should relay the order's status after noteClosedOrder %s", tc.name)
			assert.Equalf(t, tc.relayed == order.PartiallyFilledCancelled, d.Pair.Equal(currency.NewBTCUSD()), "the lookup should relay the order as found only after noteClosedOrder %s", tc.name)
		})
	}
}

// testOrderStatuses gives whether an order of each status can still trade, and whether it has closed
var testOrderStatuses = map[order.Status]struct{ live, closed bool }{
	order.Open:                     {live: true},
	order.Pending:                  {live: true},
	order.PendingCancel:            {live: true},
	order.PartiallyFilled:          {live: true},
	order.Filled:                   {closed: true},
	order.Cancelled:                {closed: true},
	order.PartiallyFilledCancelled: {closed: true},
	order.Expired:                  {closed: true},
	order.Rejected:                 {closed: true},
	order.UnknownStatus:            {},
}

func TestIsLiveOrderStatus(t *testing.T) {
	t.Parallel()
	for status, exp := range testOrderStatuses {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp.live, isLiveOrderStatus(status), "isLiveOrderStatus should report whether a %s order is live", status)
		})
	}
}

func TestIsClosedOrderStatus(t *testing.T) {
	t.Parallel()
	for status, exp := range testOrderStatuses {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp.closed, isClosedOrderStatus(status), "isClosedOrderStatus should report whether a %s order is closed", status)
		})
	}
}

func TestLatestLive(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ reported, exp []order.Detail }{
		"no reports": {},
		"several orders": {
			reported: []order.Detail{
				{OrderID: "since filled", Status: order.Open},
				{OrderID: "changed", Status: order.Open},
				{OrderID: "reported once", Status: order.Open},
				{OrderID: "since filled", Status: order.Filled},
				{OrderID: "changed", Status: order.PartiallyFilled, ExecutedAmount: 0.25},
				{OrderID: "unknown", Status: order.UnknownStatus},
			},
			exp: []order.Detail{{OrderID: "reported once", Status: order.Open}, {OrderID: "changed", Status: order.PartiallyFilled, ExecutedAmount: 0.25}},
		},
		"an order being cancelled": {
			reported: []order.Detail{{OrderID: "a", Status: order.PendingCancel}},
			exp:      []order.Detail{{OrderID: "a", Status: order.PendingCancel}},
		},
		"a pending order": {
			reported: []order.Detail{{OrderID: "a", Status: order.Pending}},
			exp:      []order.Detail{{OrderID: "a", Status: order.Pending}},
		},
		"an order whose status is no longer known": {
			reported: []order.Detail{{OrderID: "a", Status: order.Open}, {OrderID: "a", Status: order.UnknownStatus}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, latestLive(tc.reported), "latestLive should return the latest report of each order still live, in the order reported")
		})
	}
}

func TestResizableOrderType(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[string]bool{
		OrderTypeLimit:              true,
		OrderTypeStopLimit:          true,
		OrderTypeBracket:            true,
		OrderTypeTakeProfitStopLoss: true,
		OrderTypeMarket:             false,
		OrderTypeStop:               false,
		OrderTypeTWAP:               false,
		OrderTypeScaled:             false,
		OrderTypeRollOpen:           false,
		OrderTypeRollClose:          false,
		OrderTypeLiquidation:        false,
		"":                          false,
	} {
		t.Run(subtestName(orderType), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, resizableOrderType(orderType), "resizableOrderType should report whether an edit can resize an order of type %q", orderType)
		})
	}
}

func TestWebsocketHandleFuturesBalanceSummary(t *testing.T) {
	t.Parallel()
	const events = `[{"type":"snapshot","fcm_balance_summary":{"futures_buying_power":"1500.25","unrealized_pnl":"-4.25"}},` +
		`{"type":"update","fcm_balance_summary":{"futures_buying_power":"1400"}},` +
		`{"type":"update","fcm_balance_summary":{"futures_buying_power":"0","unrealized_pnl":"-5"}}]`
	t.Run("relays each event's balances", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		envelope := &WebsocketEnvelope{Channel: ChannelFuturesBalanceSummary, Events: json.RawMessage(events)}
		require.NoError(t, ex.wsHandleFuturesBalanceSummary(t.Context(), envelope), "wsHandleFuturesBalanceSummary must not error")
		assert.Equal(t, []any{
			&WebsocketFuturesBalanceSummary{FuturesBuyingPower: 1500.25, UnrealisedPNL: -4.25},
			&WebsocketFuturesBalanceSummary{FuturesBuyingPower: 1400},
			&WebsocketFuturesBalanceSummary{UnrealisedPNL: -5},
		}, relayed[any](ex), "wsHandleFuturesBalanceSummary should relay each event's balances")
	})
	for name, tc := range map[string]struct {
		events string
		err    error
	}{
		"events that are no list":        {events: `{}`},
		"a balance that is not a number": {events: `[{"fcm_balance_summary":{"futures_buying_power":"NaN"}}]`, err: types.ErrNonFiniteNumber},
	} {
		t.Run("errors for "+name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			err := ex.wsHandleFuturesBalanceSummary(t.Context(), &WebsocketEnvelope{Channel: ChannelFuturesBalanceSummary, Events: json.RawMessage(tc.events)})
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "wsHandleFuturesBalanceSummary should return the decoding error")
			} else {
				assert.Error(t, err, "wsHandleFuturesBalanceSummary should error for malformed events")
			}
			assert.Empty(t, relayed[any](ex), "wsHandleFuturesBalanceSummary should relay nothing for malformed events")
		})
	}
	t.Run("reports each event's balances it cannot relay", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		fillDataHandler(t, ex)
		err := ex.wsHandleFuturesBalanceSummary(t.Context(), &WebsocketEnvelope{Channel: ChannelFuturesBalanceSummary, Events: json.RawMessage(events)})
		require.Error(t, err, "wsHandleFuturesBalanceSummary must report balances it cannot relay")
		assert.Equal(t, 3, strings.Count(err.Error(), "channel buffer is full"), "wsHandleFuturesBalanceSummary should report each event's balances it cannot relay")
	})
}

func TestSameOrderSize(t *testing.T) {
	t.Parallel()
	// Eight-decimal sizes near a million whose floats differ by exactly orderSizeTolerance of the larger
	size, atTolerance := 1000007.61449337, 1000007.61449237
	require.Equal(t, float64(orderSizeTolerance*size), size-atTolerance, "the sizes must be exactly the tolerance apart")
	for _, tc := range []struct {
		name  string
		other float64
		same  bool
	}{
		{name: "equal", other: size, same: true},
		{name: "within the tolerance", other: 1000007.61449238, same: true},
		{name: "exactly the tolerance apart", other: atTolerance, same: true},
		{name: "just over the tolerance apart", other: 1000007.61449236},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.same, sameOrderSize(size, tc.other), "sameOrderSize should report whether %v is the same size as %v", size, tc.other)
			assert.Equalf(t, tc.same, sameOrderSize(tc.other, size), "sameOrderSize should report whether %v is the same size as %v", tc.other, size)
		})
	}
}

// recordExpiredOrderSizes records as many sizes as have a record pruned, each recorded too long ago to be kept
func recordExpiredOrderSizes(sizes *advancedTradeOrderSizes) {
	if sizes.sizes == nil {
		sizes.sizes = make(map[string]advancedTradeOrderSize, orderSizesPruneThreshold)
	}
	for i := range orderSizesPruneThreshold {
		sizes.sizes[strconv.Itoa(i)] = advancedTradeOrderSize{base: 1, recorded: time.Now().Add(-2 * orderSizeLifetime)}
	}
}

func TestAdvancedTradeOrderSizes(t *testing.T) {
	t.Parallel()
	open := func(id string) order.Detail { return order.Detail{OrderID: id, Status: order.Open} }
	var sizes advancedTradeOrderSizes
	claimed, started := sizes.claim([]order.Detail{open("a"), open("b")})
	assert.Equal(t, []string{"a", "b"}, claimed, "claim should claim orders neither recorded nor being looked up")
	claimed, _ = sizes.claim([]order.Detail{open("a")})
	assert.Empty(t, claimed, "claim should leave an order being looked up to its lookup")
	sizes.release([]string{"a", "b"}, started)
	sizes.set("a", 1, 0)
	claimed, started = sizes.claim([]order.Detail{open("a"), open("b")})
	assert.Equal(t, []string{"b"}, claimed, "claim should leave out a recorded order")
	sizes.release([]string{"b"}, started)
	// A report disputing a recorded size has the order looked up
	sizes.dispute("a")
	claimed, started = sizes.claim([]order.Detail{open("a")})
	assert.Equal(t, []string{"a"}, claimed, "claim should claim an order whose recorded size is disputed")
	// A lookup begun since is left by the release of an earlier one
	sizes.release([]string{"a"}, started-1)
	claimed, _ = sizes.claim([]order.Detail{open("a")})
	assert.Empty(t, claimed, "release should leave a lookup begun after the one it ends")
	sizes.release([]string{"a"}, started)
	// A list begun before a report disputed a size leaves the dispute standing
	sizes.set("listed", 1, 0)
	listed := sizes.stamp()
	sizes.dispute("listed")
	sizes.setListed("listed", 1, 0, listed)
	claimed, started = sizes.claim([]order.Detail{open("listed")})
	assert.Equal(t, []string{"listed"}, claimed, "claim should claim an order a list recorded after a report disputed its size")
	sizes.release(claimed, started)
	sizes.remove("listed", 1)
	sizes.dispute("unrecorded")
	_, ok := sizes.get("unrecorded")
	assert.False(t, ok, "dispute should record nothing for an order without a size")
	size, ok := sizes.get("a")
	require.True(t, ok, "get must return a recorded order's size")
	assert.Equal(t, 1.0, size.base, "get should return the recorded size")
	sizes.remove("a", 1)
	_, ok = sizes.get("a")
	assert.False(t, ok, "remove should forget an order's size")
	recordExpiredOrderSizes(&sizes)
	sizes.set("fresh", 1, 0)
	assert.Len(t, sizes.sizes, 1, "set should forget sizes recorded long ago once the record is large")

	for _, tc := range []struct {
		name      string
		closed    int
		kept      float64
		remaining int
	}{
		{name: "keeps a size an order closed with long ago while fewer closed orders than the threshold are kept", closed: orderSizesPruneThreshold - 1, kept: 2, remaining: orderSizesPruneThreshold - 1},
		{name: "forgets a size an order closed with long ago once the threshold of closed orders are kept", closed: orderSizesPruneThreshold, remaining: orderSizesPruneThreshold - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var sizes advancedTradeOrderSizes
			sizes.closed = map[string]closedOrderSize{"long ago": {base: 2, closed: time.Now().Add(-2 * closedOrderSizeLifetime)}}
			for i := range tc.closed - 1 {
				sizes.closed[strconv.Itoa(i)] = closedOrderSize{base: 1, closed: time.Now()}
			}
			sizes.set("fresh", 1, 0)
			assert.Equalf(t, tc.kept, sizes.closedSize("long ago"), "set should keep the size an order closed with long ago only while fewer than %d closed orders are kept", orderSizesPruneThreshold)
			assert.Lenf(t, sizes.closed, tc.remaining, "set should keep the sizes orders closed with recently among %d", tc.closed)
		})
	}
}

func TestAdvancedTradeOrderSizesStamp(t *testing.T) {
	t.Parallel()
	var sizes advancedTradeOrderSizes
	recordExpiredOrderSizes(&sizes)
	before := time.Now()
	first := sizes.stamp()
	assert.WithinRange(t, first.begun, before, time.Now(), "stamp should give the time the list began")
	assert.Empty(t, sizes.sizes, "stamp should forget sizes recorded long ago once the record is large")
	sizes.set("a", 1, 0)
	second := sizes.stamp()
	size, ok := sizes.get("a")
	require.True(t, ok, "get must return the size recorded between the lists")
	assert.Greater(t, size.stamp, first.order, "stamp should order a list before the sizes recorded once it began")
	assert.Greater(t, second.order, size.stamp, "stamp should order a list after the sizes recorded before it began")
}

func TestAdvancedTradeOrderSizesSet(t *testing.T) {
	t.Parallel()
	var sizes advancedTradeOrderSizes
	before := time.Now()
	sizes.set("a", 1, 0)
	placed, ok := sizes.get("a")
	require.True(t, ok, "set must record an order's size")
	assert.Equal(t, 1.0, placed.base, "set should record an order's base size")
	assert.WithinRange(t, placed.recorded, before, time.Now(), "set should record when it recorded a size")
	assert.Equal(t, sizes.stamps, placed.stamp, "set should give a size the record's latest stamp")
	sizes.dispute("a")
	sizes.set("a", 0, 100)
	edited, ok := sizes.get("a")
	require.True(t, ok, "set must keep an order recorded")
	assert.Zero(t, edited.base, "set should replace an order's base size")
	assert.Equal(t, 100.0, edited.quote, "set should record an order's quote size")
	assert.False(t, edited.disputed, "set should end the dispute of the size it replaces")
	assert.Greater(t, edited.stamp, placed.stamp, "set should stamp a size after those recorded before it")
	sizes.set("a", 2, 0)
	resized, ok := sizes.get("a")
	require.True(t, ok, "set must keep an order recorded")
	assert.Equal(t, 2.0, resized.base, "set should record an order's base size")
	assert.Zero(t, resized.quote, "set should replace an order's quote size")
	recordExpiredOrderSizes(&sizes)
	sizes.set("fresh", 1, 0)
	assert.Len(t, sizes.sizes, 2, "set should forget sizes recorded long ago once the record is large")

	t.Run("keeps an old order's size once edited", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var sizes advancedTradeOrderSizes
			sizes.set("a", 1, 0)
			time.Sleep(orderSizeLifetime + time.Second)
			sizes.set("a", 2, 0)
			recordExpiredOrderSizes(&sizes)
			sizes.set("fresh", 1, 0)
			size, ok := sizes.get("a")
			require.True(t, ok, "set must keep a size it has just recorded, however old the one it replaced")
			assert.Equal(t, 2.0, size.base, "set should keep the size an edit gave the order")
		})
	})
}

func TestAdvancedTradeOrderSizesPrune(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// sizes and closed are how many sizes of live and of closed orders are recorded, one of each past its lifetime
		sizes, closed         int
		keptSizes, keptClosed int
	}{
		{name: "keeps every size below the threshold", sizes: orderSizesPruneThreshold - 1, closed: orderSizesPruneThreshold - 1, keptSizes: orderSizesPruneThreshold - 1, keptClosed: orderSizesPruneThreshold - 1},
		{name: "forgets live orders' sizes at the threshold", sizes: orderSizesPruneThreshold, closed: orderSizesPruneThreshold - 1, keptSizes: orderSizesPruneThreshold - 1, keptClosed: orderSizesPruneThreshold - 1},
		{name: "forgets closed orders' sizes at the threshold", sizes: orderSizesPruneThreshold - 1, closed: orderSizesPruneThreshold, keptSizes: orderSizesPruneThreshold - 1, keptClosed: orderSizesPruneThreshold - 1},
		{name: "forgets both above the threshold", sizes: orderSizesPruneThreshold + 1, closed: orderSizesPruneThreshold + 1, keptSizes: orderSizesPruneThreshold, keptClosed: orderSizesPruneThreshold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The bubble's clock stands still, so a size is exactly as old as it is recorded
			synctest.Test(t, func(t *testing.T) {
				// It starts on a whole second, where a time truncated to one would go unnoticed
				time.Sleep(time.Nanosecond)
				now := time.Now()
				sizes := advancedTradeOrderSizes{
					sizes: map[string]advancedTradeOrderSize{
						"expired":  {base: 1, recorded: now.Add(-orderSizeLifetime - time.Nanosecond)},
						"expiring": {base: 1, recorded: now.Add(-orderSizeLifetime)},
					},
					closed: map[string]closedOrderSize{
						"expired":  {base: 1, closed: now.Add(-closedOrderSizeLifetime - time.Nanosecond)},
						"expiring": {base: 1, closed: now.Add(-closedOrderSizeLifetime)},
					},
				}
				for i := range tc.sizes - 2 {
					sizes.sizes[strconv.Itoa(i)] = advancedTradeOrderSize{base: 1, recorded: now}
				}
				for i := range tc.closed - 2 {
					sizes.closed[strconv.Itoa(i)] = closedOrderSize{base: 1, closed: now}
				}
				sizes.m.Lock()
				sizes.prune()
				sizes.m.Unlock()
				_, ok := sizes.sizes["expired"]
				assert.Equal(t, tc.keptSizes == tc.sizes, ok, "prune should forget a live order's size past its lifetime only once many are kept")
				_, ok = sizes.closed["expired"]
				assert.Equal(t, tc.keptClosed == tc.closed, ok, "prune should forget a closed order's size past its lifetime only once many are kept")
				_, ok = sizes.sizes["expiring"]
				assert.True(t, ok, "prune should keep a live order's size for its whole lifetime")
				_, ok = sizes.closed["expiring"]
				assert.True(t, ok, "prune should keep a closed order's size for its whole lifetime")
				assert.Len(t, sizes.sizes, tc.keptSizes, "prune should keep every other live order's size")
				assert.Len(t, sizes.closed, tc.keptClosed, "prune should keep every other closed order's size")
			})
		})
	}
	t.Run("forgets every size past its lifetime", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		recordExpiredOrderSizes(&sizes)
		sizes.closed = make(map[string]closedOrderSize, orderSizesPruneThreshold)
		for i := range orderSizesPruneThreshold {
			sizes.closed[strconv.Itoa(i)] = closedOrderSize{base: 1, closed: time.Now().Add(-2 * closedOrderSizeLifetime)}
		}
		sizes.m.Lock()
		sizes.prune()
		sizes.m.Unlock()
		assert.Empty(t, sizes.sizes, "prune should forget every live order's size past its lifetime")
		assert.Empty(t, sizes.closed, "prune should forget every closed order's size past its lifetime")
	})
}

func TestAdvancedTradeOrderSizesSetListed(t *testing.T) {
	t.Parallel()
	t.Run("records a size as the list reported it", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		listed := sizes.stamp()
		// Another list begins before this one's response is read
		sizes.stamp()
		sizes.setListed("a", 1, 2, listed)
		size, ok := sizes.get("a")
		require.True(t, ok, "get must return a listed order's size")
		assert.Equal(t, advancedTradeOrderSize{base: 1, quote: 2, recorded: listed.begun, stamp: listed.order}, size, "setListed should record the size as of when the list began")
	})
	t.Run("replaces both of a size's currencies", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		sizes.set("a", 0, 100)
		sizes.setListed("a", 2, 0, sizes.stamp())
		size, ok := sizes.get("a")
		require.True(t, ok, "get must return a listed order's size")
		assert.Equal(t, 2.0, size.base, "setListed should record the base size a list gives an order")
		assert.Zero(t, size.quote, "setListed should replace the quote size recorded before the list began")
	})
	t.Run("keeps a size recorded since the list began", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		sizes.set("a", 1, 0)
		sizes.set("b", 1, 0)
		listed := sizes.stamp()
		sizes.set("a", 2, 0)
		for id, base := range map[string]float64{"a": 1, "b": 3, "c": 4} {
			sizes.setListed(id, base, 0, listed)
		}
		// a was edited once the list began, b before it, and c was not recorded
		for id, exp := range map[string]float64{"a": 2, "b": 3, "c": 4} {
			size, ok := sizes.get(id)
			require.Truef(t, ok, "get must return the size of order %s", id)
			assert.Equalf(t, exp, size.base, "setListed should leave order %s the size recorded since the list began, or else the size it lists", id)
		}
	})
	t.Run("keeps a size recorded at the time the list began, but after it", func(t *testing.T) {
		t.Parallel()
		// The bubble's clock stands still, so only their stamps put the edit after the list
		synctest.Test(t, func(t *testing.T) {
			var sizes advancedTradeOrderSizes
			listed := sizes.stamp()
			sizes.set("a", 2, 0)
			sizes.setListed("a", 1, 0, listed)
			size, ok := sizes.get("a")
			require.True(t, ok, "get must return an edited order's size")
			assert.Equal(t, 2.0, size.base, "setListed should keep a size recorded once the list began")
		})
	})
	t.Run("leaves a dispute standing", func(t *testing.T) {
		t.Parallel()
		// The list began before a report disputed the size
		var sizes advancedTradeOrderSizes
		sizes.set("listed", 1, 0)
		listed := sizes.stamp()
		sizes.dispute("listed")
		sizes.setListed("listed", 3, 0, listed)
		size, ok := sizes.get("listed")
		require.True(t, ok, "get must return a listed order's size")
		assert.Equal(t, 3.0, size.base, "setListed should record the size a list gives an order whose size is disputed")
		claimed, _ := sizes.claim([]order.Detail{{OrderID: "listed", Status: order.Open}})
		assert.Equal(t, []string{"listed"}, claimed, "claim should claim an order a list recorded after a report disputed its size")
	})
	t.Run("records the later of the sizes one list gives an order", func(t *testing.T) {
		t.Parallel()
		// A list's pages share the stamp it began at, and a later page read the order after an edit
		var sizes advancedTradeOrderSizes
		listed := sizes.stamp()
		sizes.setListed("relisted", 1, 0, listed)
		sizes.setListed("relisted", 2, 0, listed)
		size, ok := sizes.get("relisted")
		require.True(t, ok, "get must return a listed order's size")
		assert.Equal(t, 2.0, size.base, "setListed should record the size a list gave an order last")
	})
}

func TestAdvancedTradeOrderSizesGet(t *testing.T) {
	t.Parallel()
	var sizes advancedTradeOrderSizes
	_, ok := sizes.get("a")
	assert.False(t, ok, "get should report no size for an order never recorded")
	sizes.set("a", 1, 0)
	sizes.set("b", 2, 0)
	size, ok := sizes.get("a")
	require.True(t, ok, "get must return a recorded order's size")
	assert.Equal(t, 1.0, size.base, "get should return the recorded size")
	sizes.remove("a", 1)
	_, ok = sizes.get("a")
	assert.False(t, ok, "remove should forget an order's size")

	t.Run("a disputed quote size", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		sizes.set("a", 0, 100)
		sizes.dispute("a")
		size, ok := sizes.get("a")
		require.True(t, ok, "get must return the size of an order sized in the quote currency whose size is disputed")
		assert.Equal(t, sizes.sizes["a"], size, "get should return an order's size whole")
	})
	t.Run("a size past its lifetime", func(t *testing.T) {
		t.Parallel()
		sizes := advancedTradeOrderSizes{sizes: map[string]advancedTradeOrderSize{"a": {base: 2, recorded: time.Now().Add(-2 * orderSizeLifetime)}}}
		size, ok := sizes.get("a")
		require.True(t, ok, "get must return a size past its lifetime until it is pruned")
		assert.Equal(t, 2.0, size.base, "get should return a size past its lifetime until it is pruned")
	})
	t.Run("a size recorded while the order is being looked up", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		claimed, _ := sizes.claim([]order.Detail{{OrderID: "a", Status: order.Open}})
		require.Equal(t, []string{"a"}, claimed, "claim must claim an order without a size")
		sizes.set("a", 3, 0)
		size, ok := sizes.get("a")
		require.True(t, ok, "get must return a size recorded while the order is being looked up")
		assert.Equal(t, 3.0, size.base, "get should return the size recorded while the order is being looked up")
	})
}

func TestAdvancedTradeOrderSizesClosedSize(t *testing.T) {
	t.Parallel()
	var sizes advancedTradeOrderSizes
	sizes.set("a", 1, 0)
	assert.Zero(t, sizes.closedSize("a"), "closedSize should report no size for an order that has not closed")
	sizes.remove("a", 2)
	assert.Equal(t, 2.0, sizes.closedSize("a"), "closedSize should return the base size an order closed with")
	assert.Zero(t, sizes.closedSize("b"), "closedSize should report no size for an order never recorded")

	t.Run("a size past its lifetime", func(t *testing.T) {
		t.Parallel()
		sizes := advancedTradeOrderSizes{closed: map[string]closedOrderSize{"a": {base: 3, closed: time.Now().Add(-2 * closedOrderSizeLifetime)}}}
		assert.Equal(t, 3.0, sizes.closedSize("a"), "closedSize should return a size past its lifetime until it is pruned")
	})
}

func TestAdvancedTradeOrderSizesClaim(t *testing.T) {
	t.Parallel()
	open := func(id string) order.Detail { return order.Detail{OrderID: id, Status: order.Open} }
	var sizes advancedTradeOrderSizes
	claimed, started := sizes.claim([]order.Detail{open("a"), open("b")})
	assert.Equal(t, []string{"a", "b"}, claimed, "claim should claim orders neither recorded nor being looked up")
	assert.Equal(t, map[string]*orderSizeLookup{"a": {started: started, latest: open("a")}, "b": {started: started, latest: open("b")}}, sizes.pending, "claim should begin each order's lookup with the order as reported")
	claimed, _ = sizes.claim([]order.Detail{open("a")})
	assert.Empty(t, claimed, "claim should leave an order being looked up to its lookup")
	sizes.release([]string{"a", "b"}, started)
	claimed, later := sizes.claim([]order.Detail{open("b")})
	assert.Equal(t, []string{"b"}, claimed, "claim should claim an order again once its lookup ends")
	assert.Greater(t, later, started, "claim should stamp a lookup after those begun before it")
	sizes.release([]string{"b"}, later)
	sizes.set("a", 1, 0)
	claimed, _ = sizes.claim([]order.Detail{open("a"), open("b")})
	assert.Equal(t, []string{"b"}, claimed, "claim should leave out a recorded order")
	// A report disputing a recorded size has the order looked up
	sizes.dispute("a")
	claimed, _ = sizes.claim([]order.Detail{open("a")})
	assert.Equal(t, []string{"a"}, claimed, "claim should claim an order whose recorded size is disputed")
	claimed, _ = sizes.claim([]order.Detail{open("a")})
	assert.Empty(t, claimed, "claim should leave an order whose size is disputed to the lookup it has")

	t.Run("an order part filled", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		filled := order.Detail{OrderID: "a", Status: order.PartiallyFilled, ExecutedAmount: 0.25}
		claimed, started := sizes.claim([]order.Detail{filled})
		assert.Equal(t, []string{"a"}, claimed, "claim should claim an order part filled")
		assert.Equal(t, map[string]*orderSizeLookup{"a": {started: started, latest: filled}}, sizes.pending, "claim should begin an order's lookup with its whole report")
	})
	t.Run("an order recorded with a quote size alone", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		sizes.set("a", 0, 100)
		claimed, _ := sizes.claim([]order.Detail{open("a")})
		assert.Empty(t, claimed, "claim should leave out an order recorded with a quote size alone")
	})
}

func TestAdvancedTradeOrderSizesDispute(t *testing.T) {
	t.Parallel()
	var sizes advancedTradeOrderSizes
	sizes.set("a", 1, 0)
	sizes.set("b", 1, 0)
	exp, ok := sizes.get("a")
	require.True(t, ok, "get must return a recorded order's size")
	exp.disputed = true
	// A second report disputing the size leaves it disputed
	for range 2 {
		sizes.dispute("a")
		size, held := sizes.get("a")
		require.True(t, held, "dispute must keep the order recorded")
		assert.Equal(t, exp, size, "dispute should mark the order's size disputed and keep the rest of it")
	}
	size, ok := sizes.get("b")
	require.True(t, ok, "dispute must keep other orders recorded")
	assert.False(t, size.disputed, "dispute should leave another order's size")
	sizes.dispute("unrecorded")
	_, ok = sizes.get("unrecorded")
	assert.False(t, ok, "dispute should record nothing for an order without a size")

	// An edit can record the size of an order still being looked up
	t.Run("an order being looked up", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		claimed, _ := sizes.claim([]order.Detail{{OrderID: "a", Status: order.Open}})
		require.Equal(t, []string{"a"}, claimed, "claim must claim an order without a size")
		sizes.set("a", 1, 0)
		sizes.dispute("a")
		size, ok := sizes.get("a")
		require.True(t, ok, "dispute must keep an order being looked up recorded")
		assert.True(t, size.disputed, "dispute should mark the size of an order being looked up disputed")
	})
}

func TestAdvancedTradeOrderSizesRelease(t *testing.T) {
	t.Parallel()
	reported := []order.Detail{{OrderID: "a", Status: order.Open}, {OrderID: "b", Status: order.Open}}
	var sizes advancedTradeOrderSizes
	claimed, started := sizes.claim(reported)
	require.Equal(t, []string{"a", "b"}, claimed, "claim must claim both orders")
	assert.NotPanics(t, func() { sizes.release([]string{"never claimed"}, started) }, "release should do nothing for an order not being looked up")
	// A lookup begun since is left by the release of an earlier one
	sizes.release([]string{"a"}, started-1)
	claimed, _ = sizes.claim(reported)
	assert.Empty(t, claimed, "release should leave a lookup begun after the one it ends")
	sizes.release([]string{"a"}, started)
	claimed, later := sizes.claim(reported)
	assert.Equal(t, []string{"a"}, claimed, "release should end the lookup of the orders it names alone")
	sizes.release([]string{"b"}, started)
	sizes.release([]string{"a"}, later)
	claimed, started = sizes.claim(reported)
	require.Equal(t, []string{"a", "b"}, claimed, "claim must claim both orders again")
	sizes.release(claimed, started)
	assert.Empty(t, sizes.pending, "release should end the lookup of every order it names")

	t.Run("an order whose lookup has completed", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		claimed, started := sizes.claim(reported)
		require.Equal(t, []string{"a", "b"}, claimed, "claim must claim both orders")
		_, outcome := sizes.complete("a", 1, 0)
		require.Equal(t, lookupRelay, outcome, "complete must relay the order looked up")
		sizes.release(claimed, started)
		assert.Empty(t, sizes.pending, "release should go on past an order whose lookup has completed")
	})
	t.Run("an order closed while being looked up", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		claimed, started := sizes.claim(reported)
		require.Equal(t, []string{"a", "b"}, claimed, "claim must claim both orders")
		sizes.observe(&order.Detail{OrderID: "a", Status: order.Cancelled}, 0)
		_, outcome := sizes.complete("a", 1, 0)
		require.Equal(t, lookupDrop, outcome, "complete must drop the lookup of an order since closed")
		sizes.release(claimed, started)
		assert.Empty(t, sizes.pending, "release should end the lookup of an order since closed")
	})
}

func TestAdvancedTradeOrderSizesRemove(t *testing.T) {
	t.Parallel()
	var sizes advancedTradeOrderSizes
	sizes.set("filled", 1, 0)
	sizes.remove("filled", 2)
	_, ok := sizes.get("filled")
	assert.False(t, ok, "remove should forget a closed order's size")
	assert.Equal(t, 2.0, sizes.closedSize("filled"), "remove should keep the base size an order closed with")
	// A report of the order after its close, which the record no longer holds, leaves the size it closed with
	sizes.remove("filled", 3)
	assert.Equal(t, 2.0, sizes.closedSize("filled"), "remove should leave the size an order closed with to a later report of it")
	// Only an order the record held, or is looking up, keeps a size, as a list of closed orders can reach back years
	sizes.remove("unrecorded", 1)
	assert.Zero(t, sizes.closedSize("unrecorded"), "remove should keep no size for an order the record did not hold")
	sizes.set("quote", 0, 100)
	sizes.remove("quote", 0)
	assert.Zero(t, sizes.closedSize("quote"), "remove should keep no size for an order that closed without a base size")
	for i := range orderSizesPruneThreshold {
		sizes.closed[strconv.Itoa(i)] = closedOrderSize{base: 1, closed: time.Now().Add(-2 * closedOrderSizeLifetime)}
	}
	sizes.set("fresh", 1, 0)
	assert.Len(t, sizes.closed, 1, "set should forget the sizes orders closed with long ago once there are many")
	assert.Equal(t, 2.0, sizes.closedSize("filled"), "set should keep the size an order closed with since")

	t.Run("keeps the size an order being looked up closed with", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		claimed, started := sizes.claim([]order.Detail{{OrderID: "looked up", Status: order.Open}})
		require.Equal(t, []string{"looked up"}, claimed, "claim must claim an order without a size")
		recordExpiredOrderSizes(&sizes)
		sizes.remove("looked up", 0.499999)
		assert.Equal(t, 0.499999, sizes.closedSize("looked up"), "remove should keep the base size of an order being looked up")
		assert.Empty(t, sizes.sizes, "remove should forget sizes recorded long ago once the record is large, when it keeps the size of an order being looked up")
		sizes.remove("looked up", 0.5)
		assert.Equal(t, 0.5, sizes.closedSize("looked up"), "remove should keep the size a later close gives an order still being looked up")
		sizes.release(claimed, started)
		sizes.remove("looked up", 0.6)
		assert.Equal(t, 0.5, sizes.closedSize("looked up"), "remove should leave the size an order closed with once its lookup has ended")
	})
}

func TestAdvancedTradeOrderSizesObserve(t *testing.T) {
	t.Parallel()
	t.Run("keeps the latest report of an order being looked up", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		claimed, started := sizes.claim([]order.Detail{{OrderID: "a", Status: order.Open}})
		require.Equal(t, []string{"a"}, claimed, "claim must claim the order")
		sizes.observe(&order.Detail{OrderID: "a", Status: order.Open}, 2)
		sizes.observe(&order.Detail{OrderID: "a", Status: order.Open}, 0.5)
		sizes.observe(&order.Detail{OrderID: "a", Status: order.PartiallyFilled, ExecutedAmount: 0.25}, 0.75)
		// A report that gives no size leaves the size the last one gave
		latest := order.Detail{OrderID: "a", Status: order.PendingCancel, ExecutedAmount: 0.375}
		sizes.observe(&latest, 0)
		sizes.observe(&order.Detail{OrderID: "b", Status: order.Open}, 1)
		assert.Equal(t, map[string]*orderSizeLookup{"a": {started: started, latest: latest, reported: 0.75}}, sizes.pending, "observe should keep the latest report of an order being looked up alone, and the size reported last")
	})
	t.Run("keeps the close of an order being looked up", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		claimed, _ := sizes.claim([]order.Detail{{OrderID: "a", Status: order.Open}})
		require.Equal(t, []string{"a"}, claimed, "claim must claim the order")
		sizes.observe(&order.Detail{OrderID: "a", Status: order.Cancelled}, 0)
		_, outcome := sizes.complete("a", 1, 0)
		assert.Equal(t, lookupDrop, outcome, "observe should have the lookup of an order since closed relay nothing")
	})

	var sizes advancedTradeOrderSizes
	for _, id := range []string{"reported", "part filled", "pending", "being cancelled", "unreported"} {
		sizes.set(id, 1, 0)
		size := sizes.sizes[id]
		size.recorded = time.Now().Add(-2 * orderSizeLifetime)
		sizes.sizes[id] = size
	}
	// A live report keeps an order's size from being pruned as one whose close went unreported
	sizes.observe(&order.Detail{OrderID: "reported", Status: order.Open}, 0)
	sizes.observe(&order.Detail{OrderID: "part filled", Status: order.PartiallyFilled}, 0)
	sizes.observe(&order.Detail{OrderID: "pending", Status: order.Pending}, 0)
	sizes.observe(&order.Detail{OrderID: "being cancelled", Status: order.PendingCancel}, 0)
	sizes.observe(&order.Detail{OrderID: "unreported", Status: order.Cancelled}, 0)
	recordExpiredOrderSizes(&sizes)
	sizes.set("fresh", 1, 0)
	_, ok := sizes.get("reported")
	assert.True(t, ok, "set should keep the size of an order reported live since it was recorded")
	_, ok = sizes.get("part filled")
	assert.True(t, ok, "set should keep the size of an order reported part filled since it was recorded")
	_, ok = sizes.get("pending")
	assert.True(t, ok, "set should keep the size of an order reported pending since it was recorded")
	_, ok = sizes.get("being cancelled")
	assert.True(t, ok, "set should keep the size of an order reported being cancelled since it was recorded")
	_, ok = sizes.get("unreported")
	assert.False(t, ok, "set should forget the size of an order not reported live since it was recorded long ago")
}

func TestAdvancedTradeOrderSizesPrunedByListsAndLookups(t *testing.T) {
	t.Parallel()
	// An account whose orders are placed elsewhere records sizes only from lists and lookups, which prune the record too
	var sizes advancedTradeOrderSizes
	sizes.setListed("listed", 1, 0, sizes.stamp())
	recordExpiredOrderSizes(&sizes)
	sizes.setListed("listed again", 1, 0, sizes.stamp())
	assert.Len(t, sizes.sizes, 2, "setListed should forget sizes recorded long ago once the record is large")
	recordExpiredOrderSizes(&sizes)
	claimed, started := sizes.claim([]order.Detail{{OrderID: "looked up", Status: order.Open}})
	require.Equal(t, []string{"looked up"}, claimed, "claim must claim an order without a size")
	_, outcome := sizes.complete("looked up", 1, 0)
	require.Equal(t, lookupRelay, outcome, "complete must relay the order looked up")
	sizes.release(claimed, started)
	assert.Len(t, sizes.sizes, 3, "complete should forget sizes recorded long ago once the record is large")
	recordExpiredOrderSizes(&sizes)
	sizes.remove("listed", 1)
	assert.Len(t, sizes.sizes, 2, "remove should forget sizes recorded long ago once the record is large")
}

func TestAdvancedTradeOrderSizesLookingUp(t *testing.T) {
	t.Parallel()
	var sizes advancedTradeOrderSizes
	assert.False(t, sizes.lookingUp("a"), "lookingUp should report an order never claimed as not looked up")
	claimed, started := sizes.claim([]order.Detail{{OrderID: "a", Status: order.Open}})
	require.Equal(t, []string{"a"}, claimed, "claim must claim the order")
	assert.True(t, sizes.lookingUp("a"), "lookingUp should report a claimed order as looked up")
	assert.False(t, sizes.lookingUp("b"), "lookingUp should report only the claimed order as looked up")
	sizes.release(claimed, started)
	assert.False(t, sizes.lookingUp("a"), "lookingUp should report a released order as not looked up")
	claimed, _ = sizes.claim([]order.Detail{{OrderID: "a", Status: order.Open}})
	require.Equal(t, []string{"a"}, claimed, "claim must claim the order again")
	_, outcome := sizes.complete("a", 1, 0)
	require.Equal(t, lookupRelay, outcome, "complete must relay the order")
	assert.False(t, sizes.lookingUp("a"), "lookingUp should report an order whose lookup completed as not looked up")
}

func TestAdvancedTradeOrderSizesFoundClosed(t *testing.T) {
	t.Parallel()

	t.Run("keeps a copy of the order for its lookup", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		claimed, _ := sizes.claim([]order.Detail{{OrderID: "a", Status: order.Open}, {OrderID: "b", Status: order.Open}})
		require.Equal(t, []string{"a", "b"}, claimed, "claim must claim both orders")
		found := order.Detail{OrderID: "a", Status: order.Cancelled, Amount: 0.5}
		sizes.foundClosed(&found)
		found.Status = order.Filled
		d, outcome := sizes.complete("a", 1, 0)
		require.Equal(t, lookupRelay, outcome, "complete must relay the order found closed")
		assert.Equal(t, order.Detail{OrderID: "a", Status: order.Cancelled, Amount: 0.5}, d, "foundClosed should keep the order as it was found")
		d, outcome = sizes.complete("b", 1, 0)
		require.Equal(t, lookupRelay, outcome, "complete must relay the other order")
		assert.Equal(t, order.Open, d.Status, "foundClosed should keep the order for its own lookup alone")
	})

	t.Run("keeps the order found last", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		claimed, _ := sizes.claim([]order.Detail{{OrderID: "a", Status: order.Open}})
		require.Equal(t, []string{"a"}, claimed, "claim must claim the order")
		sizes.foundClosed(&order.Detail{OrderID: "a", Status: order.Cancelled})
		sizes.foundClosed(&order.Detail{OrderID: "a", Status: order.PartiallyFilledCancelled, ExecutedAmount: 0.1})
		d, outcome := sizes.complete("a", 1, 0)
		require.Equal(t, lookupRelay, outcome, "complete must relay the order found closed")
		assert.Equal(t, order.Detail{OrderID: "a", Status: order.PartiallyFilledCancelled, ExecutedAmount: 0.1}, d, "foundClosed should keep the order found last")
	})

	t.Run("keeps nothing for an order not being looked up", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		sizes.foundClosed(&order.Detail{OrderID: "a", Status: order.Cancelled})
		claimed, _ := sizes.claim([]order.Detail{{OrderID: "a", Status: order.Open}})
		require.Equal(t, []string{"a"}, claimed, "claim must claim the order")
		d, outcome := sizes.complete("a", 1, 0)
		require.Equal(t, lookupRelay, outcome, "complete must relay the order")
		assert.Equal(t, order.Open, d.Status, "foundClosed should keep nothing for a lookup begun after the order was found")
	})

	for _, status := range []order.Status{order.Open, order.PartiallyFilled, order.Pending, order.PendingCancel} {
		t.Run("keeps the order found for a lookup holding a report "+status.String(), func(t *testing.T) {
			t.Parallel()
			var sizes advancedTradeOrderSizes
			claimed, _ := sizes.claim([]order.Detail{{OrderID: "a", Status: status}})
			require.Equalf(t, []string{"a"}, claimed, "claim must claim an order reported %s", status)
			sizes.foundClosed(&order.Detail{OrderID: "a", Status: order.PartiallyFilledCancelled, ExecutedAmount: 0.1})
			d, outcome := sizes.complete("a", 1, 0)
			require.Equalf(t, lookupRelay, outcome, "complete must relay an order reported %s and found closed", status)
			assert.Equalf(t, order.PartiallyFilledCancelled, d.Status, "foundClosed should keep the order found closed for a lookup holding a report %s", status)
		})
	}
}

func TestAdvancedTradeOrderSizesComplete(t *testing.T) {
	t.Parallel()
	var sizes advancedTradeOrderSizes
	claim := func(id string) []string {
		claimed, _ := sizes.claim([]order.Detail{{OrderID: id, Status: order.Open}})
		return claimed
	}
	// The channel's latest report of the order is relayed with the size listed, not the list's older state
	require.Equal(t, []string{"partly"}, claim("partly"), "claim must claim the order")
	sizes.observe(&order.Detail{OrderID: "partly", Status: order.PartiallyFilled, ExecutedAmount: 0.2}, 0)
	d, outcome := sizes.complete("partly", 0.5, 0)
	require.Equal(t, lookupRelay, outcome, "complete must relay a live order")
	assert.Equal(t, order.Detail{OrderID: "partly", Status: order.PartiallyFilled, Amount: 0.5, ExecutedAmount: 0.2, RemainingAmount: 0.3}, d, "complete should give the latest report the size listed")
	size, ok := sizes.get("partly")
	require.True(t, ok, "complete must record the size listed")
	assert.Equal(t, 0.5, size.base, "complete should record the size listed")

	// An order the channel reports closed while it is looked up is not relayed again, nor its size kept
	claimed, started := sizes.claim([]order.Detail{{OrderID: "cancelled", Status: order.Open}})
	require.Equal(t, []string{"cancelled"}, claimed, "claim must claim the order")
	sizes.observe(&order.Detail{OrderID: "cancelled", Status: order.Cancelled}, 0)
	_, outcome = sizes.complete("cancelled", 0.5, 0)
	assert.Equal(t, lookupDrop, outcome, "complete should not relay an order the channel reported closed")
	sizes.release([]string{"cancelled"}, started)
	_, ok = sizes.get("cancelled")
	assert.False(t, ok, "complete should not record a closed order's size")

	// A size an edit records while the order is looked up is newer than the list's
	require.Equal(t, []string{"edited"}, claim("edited"), "claim must claim the order")
	sizes.set("edited", 2, 0)
	d, outcome = sizes.complete("edited", 1, 0)
	require.Equal(t, lookupRelay, outcome, "complete must relay a live order")
	assert.Equal(t, 2.0, d.Amount, "complete should give the order the size its edit recorded")
	size, _ = sizes.get("edited")
	assert.Equal(t, 2.0, size.base, "complete should keep the size its edit recorded")
	_, outcome = sizes.complete("unclaimed", 1, 0)
	assert.Equal(t, lookupDrop, outcome, "complete should relay nothing for an order not being looked up")

	// An open report since the lookup began that gives another size than the list's has the order looked up again
	require.Equal(t, []string{"moved"}, claim("moved"), "claim must claim the order")
	sizes.observe(&order.Detail{OrderID: "moved", Status: order.Open}, 2)
	d, outcome = sizes.complete("moved", 1, 0)
	assert.Equal(t, lookupAgain, outcome, "complete should look an order up again when a report since gave another size")
	assert.Equal(t, "moved", d.OrderID, "complete should return the latest report to look up again with")
	_, ok = sizes.get("moved")
	assert.False(t, ok, "complete should record neither size it cannot choose between")
	// A list begun before the lookup that records the order meanwhile leaves it to be looked up again
	relisted := sizes.stamp()
	require.Equal(t, []string{"relisted"}, claim("relisted"), "claim must claim the order")
	sizes.observe(&order.Detail{OrderID: "relisted", Status: order.Open}, 3)
	sizes.setListed("relisted", 1, 0, relisted)
	_, outcome = sizes.complete("relisted", 2, 0)
	require.Equal(t, lookupAgain, outcome, "complete must look an order up again when a report since gave another size")
	assert.Equal(t, []string{"relisted"}, claim("relisted"), "claim should claim the repeat of an order a list recorded meanwhile")
	// An order listed with a quote size as well gives no base size to compare
	require.Equal(t, []string{"mixed"}, claim("mixed"), "claim must claim the order")
	sizes.observe(&order.Detail{OrderID: "mixed", Status: order.Open}, 90.1)
	d, outcome = sizes.complete("mixed", 1, 100)
	require.Equal(t, lookupRelay, outcome, "complete must relay an order listed with a quote size")
	assert.Equal(t, 1.0, d.Amount, "complete should relay the listed base size")
	assert.Equal(t, 100.0, d.QuoteAmount, "complete should relay the listed quote size")
	// A quote sized order's report gives no base size to compare
	require.Equal(t, []string{"quote"}, claim("quote"), "claim must claim the order")
	sizes.observe(&order.Detail{OrderID: "quote", Status: order.Open}, 20.0001)
	d, outcome = sizes.complete("quote", 0, 100)
	require.Equal(t, lookupRelay, outcome, "complete must relay a quote sized order")
	assert.Zero(t, d.Amount, "complete should not take a quote sized order's report as a base size")
	assert.Equal(t, 100.0, d.QuoteAmount, "complete should relay the listed quote size")

	t.Run("relays an order found closed in place of the channel's report", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		claimed, _ := sizes.claim([]order.Detail{{OrderID: "found", Status: order.Open}})
		require.Equal(t, []string{"found"}, claimed, "claim must claim the order")
		sizes.observe(&order.Detail{OrderID: "found", Status: order.Open}, 2)
		found := order.Detail{OrderID: "found", Status: order.PartiallyFilledCancelled, Amount: 1, ExecutedAmount: 0.25}
		sizes.foundClosed(&found)
		d, outcome := sizes.complete("found", 1, 0)
		require.Equal(t, lookupRelay, outcome, "complete must relay an order found closed, though a report since gave another size")
		assert.Equal(t, found, d, "complete should relay the order as found")
		_, ok := sizes.get("found")
		assert.False(t, ok, "complete should not record the size of an order found closed")
		assert.False(t, sizes.lookingUp("found"), "complete should end the lookup of an order found closed")
	})

	for _, tc := range []struct {
		name        string
		found       order.Detail
		base, quote float64
	}{
		{name: "in its base currency", found: order.Detail{OrderID: "found", Status: order.Cancelled, Amount: 1}, base: 2},
		{name: "in its quote currency", found: order.Detail{OrderID: "found", Status: order.Cancelled, QuoteAmount: 100}, quote: 100},
	} {
		t.Run("relays an order found closed though a size was recorded for it since, "+tc.name, func(t *testing.T) {
			t.Parallel()
			var sizes advancedTradeOrderSizes
			claimed, _ := sizes.claim([]order.Detail{{OrderID: "found", Status: order.Open}})
			require.Equal(t, []string{"found"}, claimed, "claim must claim the order")
			found := tc.found
			sizes.foundClosed(&found)
			sizes.set("found", tc.base, tc.quote)
			d, outcome := sizes.complete("found", 1, 0)
			require.Equalf(t, lookupRelay, outcome, "complete must relay an order found closed, though a size %s was recorded since", tc.name)
			assert.Equalf(t, tc.found, d, "complete should relay the order as found, not the channel's report with the size %s recorded since", tc.name)
			_, ok := sizes.get("found")
			assert.Falsef(t, ok, "complete should forget the size %s recorded for an order found closed", tc.name)
		})
	}

	t.Run("relays nothing for an order found closed that the channel reported closed since", func(t *testing.T) {
		t.Parallel()
		var sizes advancedTradeOrderSizes
		claimed, _ := sizes.claim([]order.Detail{{OrderID: "found", Status: order.Open}})
		require.Equal(t, []string{"found"}, claimed, "claim must claim the order")
		sizes.foundClosed(&order.Detail{OrderID: "found", Status: order.Cancelled})
		sizes.observe(&order.Detail{OrderID: "found", Status: order.Cancelled}, 0)
		_, outcome := sizes.complete("found", 1, 0)
		assert.Equal(t, lookupDrop, outcome, "complete should not relay again an order the channel reported closed")
	})
}

// assertWaitsForLock asserts an operation waits while a lock is held, and finishes without error once it is released;
// a lock an earlier operation left held fails the test rather than blocking it. The operation's error is asserted on the
// test's goroutine, as an operation that ends after the test has failed must not touch it
func assertWaitsForLock(t *testing.T, mu *sync.Mutex, operation func() error, name string) {
	t.Helper()
	require.Eventuallyf(t, mu.TryLock, 30*time.Second, time.Millisecond, "the lock %s waits for must be free", name)
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		err = operation()
	}()
	finished := func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	assert.Neverf(t, finished, 50*time.Millisecond, 5*time.Millisecond, "%s should wait for the lock", name)
	mu.Unlock()
	if assert.Eventuallyf(t, finished, 30*time.Second, 5*time.Millisecond, "%s should finish once the lock is released", name) {
		<-done
		assert.NoErrorf(t, err, "%s should not error", name)
	}
}

func TestWebsocketUserRelaysInOrder(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	// A sized order, so the channel's report needs no lookup
	ex.orderSizes.set("ffffffff-0000-1111-2222-333333333333", 1, 0)
	envelope := &WebsocketEnvelope{
		Channel:   wsChannelUser,
		Timestamp: time.Date(2026, 10, 19, 1, 30, 0, 0, time.UTC),
		Events: json.RawMessage(`[{"type":"update","orders":[{"order_id":"ffffffff-0000-1111-2222-333333333333","order_side":"BUY","order_type":"LIMIT","status":"OPEN",` +
			`"product_id":"BTC-USD","product_type":"SPOT","time_in_force":"GOOD_UNTIL_CANCELLED","limit_price":"80000","cumulative_quantity":"0","leaves_quantity":"1"}]}]`),
	}
	// The channel's relays and a lookup's are held in order, so a lookup's report cannot follow a newer one
	ctx := t.Context()
	assertWaitsForLock(t, &ex.orderSizes.relayMu, func() error {
		return ex.wsHandleUser(ctx, envelope)
	}, "wsHandleUser")
	assertWaitsForLock(t, &ex.orderSizes.relayMu, func() error {
		ex.relayLookedUpOrders(ctx, nil)
		return nil
	}, "relayLookedUpOrders")
	// Each relays holding the lock too, as a relay sent once the lock is released can follow a newer report
	lockCtx := &relayLockContext{Context: t.Context(), lock: &ex.orderSizes.relayMu}
	require.NoError(t, awaitHandled(t, func(context.Context) error { return ex.wsHandleUser(lockCtx, envelope) }), "wsHandleUser must not error")
	require.Positive(t, lockCtx.held.Load()+lockCtx.free.Load(), "the user channel's relay must read the context it is given")
	assert.Zero(t, lockCtx.free.Load(), "wsHandleUser should relay holding the relay lock")
	lockCtx = &relayLockContext{Context: t.Context(), lock: &ex.orderSizes.relayMu}
	claimed, started := ex.orderSizes.claim([]order.Detail{{OrderID: "looked-up", Status: order.Open}})
	require.Equal(t, []string{"looked-up"}, claimed, "claim must claim an order without a size")
	ex.relayLookedUpOrders(lockCtx, []Order{{OrderID: "looked-up", OrderConfiguration: &OrderConfiguration{LimitLimitGTC: &LimitLimitGTC{BaseSize: 1, LimitPrice: 80000}}}})
	ex.orderSizes.release(claimed, started)
	require.Positive(t, lockCtx.held.Load()+lockCtx.free.Load(), "the lookup's relay must read the context it is given")
	assert.Zero(t, lockCtx.free.Load(), "relayLookedUpOrders should relay holding the relay lock")
}

// relayLockContext notes, each time a relay reads one of its values, as a relay does to keep its context's values with
// what it relays, whether a relay lock is held
type relayLockContext struct {
	context.Context //nolint:containedctx // wraps the test's context to see the relay lock's state as a relay reads it
	lock            *sync.Mutex
	held, free      atomic.Int32
}

// Value notes whether the relay lock is held, and returns the wrapped context's value
func (c *relayLockContext) Value(k any) any {
	if c.lock.TryLock() {
		c.lock.Unlock()
		c.free.Add(1)
	} else {
		c.held.Add(1)
	}
	return c.Context.Value(k)
}

func TestProcessMergedTickers(t *testing.T) {
	t.Parallel()

	t.Run("holds the store while it merges", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		envelope := &WebsocketEnvelope{
			Channel:   wsChannelTicker,
			Timestamp: time.Now(),
			Events:    json.RawMessage(`[{"type":"update","tickers":[{"type":"ticker","product_id":"BTC-USD","price":"82410","volume_24_h":"100","best_bid":"82409","best_bid_quantity":"1","best_ask":"82411","best_ask_quantity":"2"}]}]`),
		}
		// A merge between another's read of the stored ticker and its store would restore what that one replaced
		ctx := t.Context()
		assertWaitsForLock(t, &ex.tickerMergeMu, func() error {
			return ex.wsHandleTicker(ctx, envelope)
		}, "wsHandleTicker")
	})

	t.Run("merges fields sent within the merge window", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		now := time.Now()
		price := func(at time.Time, bid, ask, quoteVolume float64) []ticker.Price {
			return []ticker.Price{{ExchangeName: ex.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Last: 82000, Bid: bid, Ask: ask, QuoteVolume: quoteVolume, LastUpdated: at}}
		}
		stored := func() *ticker.Price {
			tick, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
			require.NoError(t, err, "GetTicker must not error")
			return tick
		}
		// A REST ticker sends the quote volume and the websocket's tickers leave it out
		_, err := ex.processMergedTickers(price(now.Add(-30*time.Second), 81999, 82001, 123), false, false)
		require.NoError(t, err, "processMergedTickers must not error for a REST ticker")
		_, err = ex.processMergedTickers(price(now.Add(-20*time.Second), 81999, 82001, 0), false, true)
		require.NoError(t, err, "processMergedTickers must not error for a websocket ticker")
		assert.Equal(t, 123.0, stored().QuoteVolume, "a websocket ticker should keep a quote volume sent within the merge window")
		_, err = ex.processMergedTickers(price(now.Add(45*time.Second), 81999, 82001, 0), false, true)
		require.NoError(t, err, "processMergedTickers must not error for a websocket ticker")
		assert.Zero(t, stored().QuoteVolume, "a websocket ticker should not carry on a quote volume last sent outside the merge window")

		// The ticker channel sends the best bid and ask and the batched channel leaves them out
		_, err = ex.processMergedTickers(price(now, 81998, 82002, 0), true, true)
		require.NoError(t, err, "processMergedTickers must not error for a ticker carrying its book")
		_, err = ex.processMergedTickers(price(now.Add(5*time.Second), 0, 0, 0), true, true)
		require.NoError(t, err, "processMergedTickers must not error for a batched ticker")
		assert.Equal(t, 81998.0, stored().Bid, "a batched ticker should keep a best bid sent within the merge window")
		_, err = ex.processMergedTickers(price(now.Add(90*time.Second), 0, 0, 0), true, true)
		require.NoError(t, err, "processMergedTickers must not error for a batched ticker")
		assert.Zero(t, stored().Bid, "a batched ticker should not carry on a best bid last sent outside the merge window")
		assert.Zero(t, stored().Ask, "a batched ticker should not carry on a best ask last sent outside the merge window")
	})

	t.Run("does not refresh sources from a refused ticker", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		now := time.Now()
		price := ticker.Price{ExchangeName: ex.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, LastUpdated: now.Add(-2 * time.Minute), Last: 10, Bid: 9, Ask: 11, QuoteVolume: 100}
		_, err := ex.processMergedTickers([]ticker.Price{price}, false, false)
		require.NoError(t, err, "processMergedTickers must store the older ticker")
		// The store refuses a crossed book, so its source has sent nothing since the older ticker
		price.LastUpdated, price.Bid, price.Ask = now, 20, 10
		_, err = ex.processMergedTickers([]ticker.Price{price}, false, false)
		require.Error(t, err, "processMergedTickers must report the crossed book the store refuses")
		price.LastUpdated, price.Bid, price.Ask, price.QuoteVolume = now.Add(time.Second), 0, 0, 0
		got, err := ex.processMergedTickers([]ticker.Price{price}, true, true)
		require.NoError(t, err, "processMergedTickers must store the batched ticker")
		require.Len(t, got, 1, "processMergedTickers must return the ticker it stored")
		assert.Zero(t, got[0].Bid, "a refused ticker should not make a best bid sent long ago mergeable")
		assert.Zero(t, got[0].Ask, "a refused ticker should not make a best ask sent long ago mergeable")
		assert.Zero(t, got[0].QuoteVolume, "a refused ticker should not make a quote volume sent long ago mergeable")
	})

	for _, tc := range []struct {
		name   string
		after  time.Duration
		merged bool
	}{
		{name: "merges fields sent exactly the merge window before", after: tickerMergeWindow, merged: true},
		{name: "does not merge fields sent just over the merge window before", after: tickerMergeWindow + time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			sent := time.Date(2026, 10, 19, 1, 30, 0, 0, time.UTC)
			// A REST ticker sends the best bid and ask and the quote volume, which a batched ticker leaves out
			_, err := ex.processMergedTickers([]ticker.Price{{ExchangeName: ex.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Last: 82000, Bid: 81999, BidSize: 2, Ask: 82001, AskSize: 3, QuoteVolume: 123, LastUpdated: sent}}, false, false)
			require.NoError(t, err, "processMergedTickers must not error for a REST ticker")
			got, err := ex.processMergedTickers([]ticker.Price{{ExchangeName: ex.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Last: 82010, LastUpdated: sent.Add(tc.after)}}, true, true)
			require.NoError(t, err, "processMergedTickers must not error for a batched ticker")
			exp := ticker.Price{ExchangeName: ex.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Last: 82010, LastUpdated: sent.Add(tc.after)}
			if tc.merged {
				exp.Bid, exp.BidSize, exp.Ask, exp.AskSize, exp.QuoteVolume = 81999, 2, 82001, 3, 123
			}
			assert.Equal(t, []ticker.Price{exp}, got, "processMergedTickers should merge the fields a source sent up to the merge window before, and no earlier")
		})
	}
}

func TestWebsocketOrderDetailErrors(t *testing.T) { //nolint:tparallel // the cases share ex and envelope in order
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	envelope := &WebsocketEnvelope{Timestamp: time.Now()}
	valid := WebsocketUserOrder{OrderID: "1", ProductID: "BTC-USD", ProductType: ProductTypeSpot, OrderSide: "BUY", OrderType: "LIMIT", Status: "OPEN", TimeInForce: "GOOD_UNTIL_CANCELLED"}
	// The cases share ex and envelope, which the statements after the loop change, so they run in order before them
	for name, tc := range map[string]struct {
		change func(*WebsocketUserOrder)
		err    error
	}{
		"product type":  {func(o *WebsocketUserOrder) { o.ProductType = "UNKNOWN_PRODUCT_TYPE" }, errUnknownProductType},
		"product":       {func(o *WebsocketUserOrder) { o.ProductID = "X" }, currency.ErrCreatingPair},
		"side":          {func(o *WebsocketUserOrder) { o.OrderSide = "HOLD" }, order.ErrSideIsInvalid},
		"type":          {func(o *WebsocketUserOrder) { o.OrderType = "ICEBERG" }, order.ErrUnrecognisedOrderType},
		"status":        {func(o *WebsocketUserOrder) { o.Status = "ARCHIVED" }, order.ErrUnsupportedStatusType},
		"time in force": {func(o *WebsocketUserOrder) { o.TimeInForce = "GOOD_UNTIL_LUNCH" }, errUnknownTimeInForce},
	} {
		t.Run(subtestName(name), func(t *testing.T) {
			o := valid
			tc.change(&o)
			_, err := ex.websocketOrderDetail(&o, envelope)
			assert.ErrorIsf(t, err, tc.err, "websocketOrderDetail should error for an unknown %s", name)
		})
	}
	unmatched := valid
	unmatched.ProductID = "SOL-EUR"
	detail, err := ex.websocketOrderDetail(&unmatched, envelope)
	require.NoError(t, err, "websocketOrderDetail must not error for a product outside the available pairs")
	assert.Equal(t, currency.NewPairWithDelimiter("SOL", "EUR", currency.DashDelimiter), detail.Pair, "websocketOrderDetail should name a pair outside the available pairs by its product ID")

	envelope.Events = json.RawMessage(`[{"type":"update","orders":[{"order_id":"1","product_type":"OPTION"}]}]`)
	assert.ErrorIs(t, handleUser(t, ex, envelope), errUnknownProductType, "wsHandleUser should report an order it cannot convert")
	envelope.Events = json.RawMessage(`{}`)
	assert.Error(t, handleUser(t, ex, envelope), "wsHandleUser should error for malformed events")
}

func TestProductTypeAsset(t *testing.T) {
	t.Parallel()
	for productType, exp := range map[string]asset.Item{ProductTypeSpot: asset.Spot, ProductTypeFuture: asset.Futures} {
		t.Run(subtestName(productType), func(t *testing.T) {
			t.Parallel()
			a, err := productTypeAsset(productType)
			require.NoErrorf(t, err, "productTypeAsset must not error for %s", productType)
			assert.Equalf(t, exp, a, "productTypeAsset should return the asset of %s", productType)
		})
	}
	for _, productType := range []string{ProductTypeEquity, "UNKNOWN_PRODUCT_TYPE", ""} {
		t.Run(subtestName(productType), func(t *testing.T) {
			t.Parallel()
			_, err := productTypeAsset(productType)
			assert.ErrorIsf(t, err, errUnknownProductType, "productTypeAsset should error for product type %q, which has no asset", productType)
			assert.ErrorIsf(t, err, asset.ErrNotSupported, "productTypeAsset should report the asset of product type %q unsupported", productType)
		})
	}
}

func TestStandardOrderType(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[string]order.Type{
		"LIMIT": order.Limit, "MARKET": order.Market, "STOP_LIMIT": order.StopLimit, "STOP": order.Stop, "BRACKET": order.Bracket, "TWAP": order.TWAP,
		"LIQUIDATION": order.Liquidation, "TAKE_PROFIT_STOP_LOSS": order.OCO, "": order.UnknownType, "UNKNOWN_ORDER_TYPE": order.UnknownType,
		"ROLL_OPEN": order.UnknownType, "ROLL_CLOSE": order.UnknownType, "SCALED": order.UnknownType,
	} {
		t.Run(subtestName(orderType), func(t *testing.T) {
			t.Parallel()
			got, err := standardOrderType(orderType)
			require.NoErrorf(t, err, "standardOrderType must not error for %s", orderType)
			assert.Equalf(t, exp, got, "standardOrderType should convert %s", orderType)
		})
	}
	_, err := standardOrderType("Limit")
	assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "standardOrderType should error for an unknown order type")
}

func TestStandardOrderStatus(t *testing.T) {
	t.Parallel()
	for status, exp := range map[string]order.Status{
		"PENDING": order.Pending, "QUEUED": order.Pending, "OPEN": order.Open, "EDIT_QUEUED": order.Open, "FILLED": order.Filled,
		"CANCEL_QUEUED": order.PendingCancel, "CANCELLED": order.Cancelled, "EXPIRED": order.Expired, "FAILED": order.Rejected,
		"UNKNOWN_ORDER_STATUS": order.UnknownStatus,
	} {
		t.Run(subtestName(status), func(t *testing.T) {
			t.Parallel()
			got, err := standardOrderStatus(status, 0)
			require.NoErrorf(t, err, "standardOrderStatus must not error for %s", status)
			assert.Equalf(t, exp, got, "standardOrderStatus should convert %s", status)
		})
	}
	for status, exp := range map[string]order.Status{"OPEN": order.PartiallyFilled, "EDIT_QUEUED": order.PartiallyFilled, "CANCELLED": order.PartiallyFilledCancelled} {
		t.Run(subtestName(status)+" started filling", func(t *testing.T) {
			t.Parallel()
			got, err := standardOrderStatus(status, 0.1)
			require.NoErrorf(t, err, "standardOrderStatus must not error for a %s order that has started filling", status)
			assert.Equalf(t, exp, got, "standardOrderStatus should convert a %s order that has started filling", status)
		})
	}
	_, err := standardOrderStatus("SLEEPING", 0)
	assert.ErrorIs(t, err, order.ErrUnsupportedStatusType, "standardOrderStatus should error for an unknown status")
}

func TestStandardTimeInForce(t *testing.T) {
	t.Parallel()
	for timeInForce, exp := range map[string]order.TimeInForce{
		"GOOD_UNTIL_CANCELLED": order.GoodTillCancel, "GOOD_UNTIL_DATE_TIME": order.GoodTillTime, "IMMEDIATE_OR_CANCEL": order.ImmediateOrCancel,
		"FILL_OR_KILL": order.FillOrKill, "": order.UnknownTIF, "UNKNOWN_TIME_IN_FORCE": order.UnknownTIF,
	} {
		t.Run(subtestName(timeInForce), func(t *testing.T) {
			t.Parallel()
			got, err := standardTimeInForce(timeInForce, false)
			require.NoErrorf(t, err, "standardTimeInForce must not error for %q", timeInForce)
			assert.Equalf(t, exp, got, "standardTimeInForce should convert %q", timeInForce)
		})
	}
	got, err := standardTimeInForce("GOOD_UNTIL_CANCELLED", true)
	require.NoError(t, err, "standardTimeInForce must not error for a post only order")
	assert.Equal(t, order.GoodTillCancel|order.PostOnly, got, "standardTimeInForce should add post only")
	_, err = standardTimeInForce("GOOD_UNTIL_LUNCH", false)
	assert.ErrorIs(t, err, errUnknownTimeInForce, "standardTimeInForce should error for an unknown time in force")
}

func TestWebsocketHandleData(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	conn, err := ex.Websocket.CreateTestConnection(websocketMarketDataConnection)
	require.NoError(t, err, "CreateTestConnection must not error")

	assert.Error(t, ex.wsHandleData(t.Context(), conn, []byte(`[`)), "wsHandleData should error for malformed data")
	refusal := []byte(`{"type":"error","message":"rate limit exceeded"}`)
	assert.ErrorIs(t, ex.wsHandleData(t.Context(), conn, refusal), errWebsocketRequestRefused, "wsHandleData should report a refusal no request awaits")
	responses, err := conn.MatchReturnResponses(t.Context(), wsChannelSubscriptions, 1)
	require.NoError(t, err, "MatchReturnResponses must not error")
	assert.NoError(t, ex.wsHandleData(t.Context(), conn, refusal), "wsHandleData should pass a refusal to the request awaiting it")
	assert.Equal(t, refusal, (<-responses).Responses[0], "the refusal should answer the request awaiting it")

	assert.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"channel":"subscriptions","sequence_num":0,"events":[{"subscriptions":{}}]}`)), "wsHandleData should accept a confirmation no request awaits")
	assert.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"channel":"heartbeats","sequence_num":1,"events":[]}`)), "wsHandleData should accept a heartbeat")
	require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"channel":"nonsense","sequence_num":2,"events":[]}`)), "wsHandleData must relay an unknown channel's message")
	assert.Len(t, relayed[websocket.UnhandledMessageWarning](ex), 1, "wsHandleData should relay an unknown channel's message as unhandled")

	err = ex.wsHandleData(t.Context(), conn, []byte(`{"channel":"heartbeats","sequence_num":4,"events":[]}`))
	assert.ErrorIs(t, err, errWebsocketSequenceGap, "wsHandleData should report a message following a gap")
	err = ex.wsHandleData(t.Context(), conn, []byte(`{"channel":"ticker","sequence_num":3,"events":[{"type":"update","tickers":[{"product_id":"BTC-USD","price":"1"}]}]}`))
	assert.ErrorIs(t, err, errWebsocketStaleMessage, "wsHandleData should drop a message older than the last")
	_, err = ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
	assert.Error(t, err, "a stale message's ticker should not be stored")

	t.Run("relays the closes a stale user message reports and nothing else", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(websocketUserConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		const opened, cancelled, filled, expired = "aaaaaaaa-0000-0000-0000-000000000001", "aaaaaaaa-0000-0000-0000-000000000002", "aaaaaaaa-0000-0000-0000-000000000003", "aaaaaaaa-0000-0000-0000-000000000004"
		const failed, partlyCancelled = "aaaaaaaa-0000-0000-0000-000000000005", "aaaaaaaa-0000-0000-0000-000000000006"
		for _, id := range []string{opened, cancelled, filled, expired, failed, partlyCancelled} {
			ex.orderSizes.set(id, 1, 0)
		}
		report := func(orderID, status, executed, remaining string) string {
			return `{"order_id":"` + orderID + `","order_side":"SELL","order_type":"LIMIT","status":"` + status + `","product_id":"BTC-USD","product_type":"SPOT","time_in_force":"GOOD_UNTIL_CANCELLED","limit_price":"90000","cumulative_quantity":"` +
				executed + `","leaves_quantity":"` + remaining + `"}`
		}
		message := func(sequence string, reports ...string) []byte {
			return []byte(`{"channel":"user","timestamp":"2026-10-19T01:30:00Z","sequence_num":` + sequence + `,"events":[{"type":"update","orders":[` + strings.Join(reports, ",") +
				`]},{"type":"update","orders":[],"positions":{"expiring_futures_positions":[{"product_id":"BIT-28NOV26-CDE","side":"LONG","number_of_contracts":"1"}]}}]}`)
		}
		require.NoError(t, ex.wsHandleData(t.Context(), conn, message("0", report(opened, OrderStatusOpen, "0", "1"), report(cancelled, OrderStatusOpen, "0", "1"))), "wsHandleData must relay the orders open")
		var openOrders [][]order.Detail
		var positions []*WebsocketUserPositions
		for _, payload := range relayed[any](ex) {
			switch p := payload.(type) {
			case []order.Detail:
				openOrders = append(openOrders, p)
			case *WebsocketUserPositions:
				positions = append(positions, p)
			}
		}
		require.Len(t, openOrders, 1, "wsHandleData must relay the open orders together")
		require.Len(t, openOrders[0], 2, "wsHandleData must relay both open orders")
		assert.Equal(t, opened, openOrders[0][0].OrderID, "wsHandleData should relay the first open order as reported")
		assert.Equal(t, cancelled, openOrders[0][1].OrderID, "wsHandleData should relay the second open order as reported")
		require.Len(t, positions, 1, "wsHandleData must relay the positions of a message that is not stale")
		require.Len(t, positions[0].ExpiringFuturesPositions, 1, "wsHandleData must relay the expiring futures position")
		assert.Equal(t, "BIT-28NOV26-CDE", positions[0].ExpiringFuturesPositions[0].ProductID, "wsHandleData should relay the expiring futures position as reported")
		require.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(`{"channel":"heartbeats","sequence_num":3,"events":[]}`)), errWebsocketSequenceGap, "wsHandleData must report a message following a gap")
		// The stale messages report an open order's fill, which a newer message may have reported closed, beside closes
		err = ex.wsHandleData(t.Context(), conn, message("2", report(opened, OrderStatusOpen, "0.5", "0.5"), report(cancelled, OrderStatusCancelled, "0", "0"), report(filled, OrderStatusFilled, "1", "0")))
		assert.ErrorIs(t, err, errWebsocketStaleMessage, "wsHandleData should report a stale message")
		err = ex.wsHandleData(t.Context(), conn, message("1", report(expired, OrderStatusExpired, "0.25", "0"), report(opened, OrderStatusOpen, "0.25", "0.75"),
			report(failed, OrderStatusFailed, "0", "0"), report(partlyCancelled, OrderStatusCancelled, "0.5", "0")))
		assert.ErrorIs(t, err, errWebsocketStaleMessage, "wsHandleData should report an older stale message")
		var got [][]order.Detail
		for _, payload := range relayed[any](ex) {
			switch p := payload.(type) {
			case []order.Detail:
				got = append(got, p)
			case *WebsocketUserPositions:
				assert.Fail(t, "wsHandleData should not relay a stale message's positions")
			}
		}
		require.Len(t, got, 2, "wsHandleData must relay each stale message's closes")
		require.Len(t, got[0], 2, "wsHandleData must relay the first stale message's two closes alone")
		assert.Equal(t, cancelled, got[0][0].OrderID, "wsHandleData should relay the stale cancellation")
		assert.Equal(t, order.Cancelled, got[0][0].Status, "wsHandleData should relay the stale cancellation's status")
		assert.Equal(t, filled, got[0][1].OrderID, "wsHandleData should relay the stale fill")
		assert.Equal(t, order.Filled, got[0][1].Status, "wsHandleData should relay the stale fill's status")
		assert.Equal(t, 1.0, got[0][1].ExecutedAmount, "wsHandleData should relay what the stale fill executed")
		require.Len(t, got[1], 3, "wsHandleData must relay the older stale message's three closes alone")
		assert.Equal(t, expired, got[1][0].OrderID, "wsHandleData should relay the stale expiry")
		assert.Equal(t, order.Expired, got[1][0].Status, "wsHandleData should relay the stale expiry's status")
		assert.Equal(t, failed, got[1][1].OrderID, "wsHandleData should relay the stale failure")
		assert.Equal(t, order.Rejected, got[1][1].Status, "wsHandleData should relay the stale failure's status")
		assert.Equal(t, partlyCancelled, got[1][2].OrderID, "wsHandleData should relay the stale cancellation of a partly filled order")
		assert.Equal(t, order.PartiallyFilledCancelled, got[1][2].Status, "wsHandleData should relay the stale cancellation of a partly filled order's status")
		assert.Equal(t, 0.5, got[1][2].ExecutedAmount, "wsHandleData should relay what the partly filled order executed before its cancellation")
		_, ok := ex.orderSizes.get(cancelled)
		assert.False(t, ok, "wsHandleData should forget the size of an order a stale message reports closed")
		_, ok = ex.orderSizes.get(opened)
		assert.True(t, ok, "wsHandleData should keep the size of an order a stale message reports open")
	})

	t.Run("relays a stale close in place of the older report its order's lookup holds", func(t *testing.T) {
		t.Parallel()
		const orderID = "aaaaaaaa-0000-0000-0000-000000000007"
		listing, release := make(chan struct{}), make(chan struct{})
		listingOnce, releaseOnce := sync.OnceFunc(func() { close(listing) }), sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseOnce)
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v3/brokerage/orders/historical/batch", r.URL.Path, "the user channel should only look the order up")
			listingOnce()
			if !awaitRelease(t, r, release) {
				return
			}
			// The list read the order before its cancellation
			_, err := w.Write([]byte(listedOrder(orderID, "1")))
			assert.NoError(t, err, "writing the response should not error")
		}))
		conn, err := ex.Websocket.CreateTestConnection(websocketUserConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		message := func(sequence, status, remaining string) []byte {
			return []byte(`{"channel":"user","timestamp":"2026-10-19T01:30:00Z","sequence_num":` + sequence + `,"events":[{"type":"update","orders":[{"order_id":"` + orderID +
				`","order_side":"SELL","order_type":"LIMIT","status":"` + status + `","product_id":"BTC-USD","product_type":"SPOT","time_in_force":"GOOD_UNTIL_CANCELLED","limit_price":"90000","cumulative_quantity":"0","leaves_quantity":"` + remaining + `"}]}]}`)
		}
		require.NoError(t, ex.wsHandleData(t.Context(), conn, message("0", OrderStatusOpen, "1")), "wsHandleData must relay the order open")
		awaitClosed(t, listing, "the order must be looked up")
		require.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(`{"channel":"heartbeats","sequence_num":2,"events":[]}`)), errWebsocketSequenceGap, "wsHandleData must report a message following a gap")
		require.ErrorIs(t, ex.wsHandleData(t.Context(), conn, message("1", OrderStatusCancelled, "0")), errWebsocketStaleMessage, "wsHandleData must report the stale cancellation")
		releaseOnce()
		awaitLookupsSettled(t, ex)
		got := relayed[[]order.Detail](ex)
		require.Len(t, got, 2, "wsHandleData must relay the order open, then its stale cancellation, and the lookup nothing")
		assert.Equal(t, order.Open, got[0][0].Status, "wsHandleData should relay the order open first")
		assert.Equal(t, order.Cancelled, got[1][0].Status, "wsHandleData should relay the stale cancellation last")
	})

	t.Run("reports a stale close it cannot read beside the stale message", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(websocketUserConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"channel":"heartbeats","sequence_num":0,"events":[]}`)), "wsHandleData must accept the first message")
		require.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(`{"channel":"heartbeats","sequence_num":2,"events":[]}`)), errWebsocketSequenceGap, "wsHandleData must report a message following a gap")
		err = ex.wsHandleData(t.Context(), conn, []byte(`{"channel":"user","timestamp":"2026-10-19T01:30:00Z","sequence_num":1,"events":[{"type":"update","orders":[{"order_id":"aaaaaaaa-0000-0000-0000-000000000008",`+
			`"order_side":"SELL","order_type":"LIMIT","status":"CANCELLED","product_id":"BTC-USD","product_type":"UNKNOWN_PRODUCT_TYPE","time_in_force":"GOOD_UNTIL_CANCELLED","limit_price":"90000","cumulative_quantity":"0","leaves_quantity":"0"}]}]}`))
		assert.ErrorIs(t, err, errWebsocketStaleMessage, "wsHandleData should report the stale message")
		assert.ErrorIs(t, err, errUnknownProductType, "wsHandleData should report the stale close it cannot read")
		assert.Empty(t, relayed[[]order.Detail](ex), "wsHandleData should relay no stale close it cannot read")
	})
}

func TestWebsocketConnectionStateSequence(t *testing.T) { //nolint:tparallel // the cases share one connection state in order
	t.Parallel()
	var state websocketConnectionState
	// The cases share state in order, as each sequence number is judged against those before it
	for _, tc := range []struct {
		name       string
		sequence   uint64
		gap, stale bool
	}{
		{name: "first", sequence: 5},
		{name: "next", sequence: 6},
		{name: "after a gap", sequence: 8, gap: true},
		{name: "repeated", sequence: 8, stale: true},
		{name: "older", sequence: 7, stale: true},
		{name: "next after the gap", sequence: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gap, stale := state.sequence(tc.sequence)
			assert.Equalf(t, tc.gap, gap, "sequence should report a gap before %d correctly", tc.sequence)
			assert.Equalf(t, tc.stale, stale, "sequence should report %d stale correctly", tc.sequence)
		})
	}
}

func TestWebsocketConnectionsGet(t *testing.T) {
	t.Parallel()
	var connections websocketConnections
	first, second := &stateConnection{connected: true}, &stateConnection{connected: true}
	state := connections.get(first)
	require.NotNil(t, state, "get must start a new connection's state")
	assert.Same(t, state, connections.get(first), "get should return a connection's state each time")
	other := connections.get(second)
	require.NotNil(t, other, "get must start another connection's state")
	assert.NotSame(t, state, other, "get should start each connection's own state")
	assert.Same(t, state, connections.get(first), "get should keep a connection's state when another's starts")
	_, stale := state.sequence(0)
	assert.False(t, stale, "get should start a connected connection's state before any message")
	assert.False(t, state.heartbeats, "get should start a connected connection's state before its heartbeats are subscribed")
}

func TestWebsocketConnectionsPruneClosed(t *testing.T) {
	t.Parallel()
	for name, closed := range map[string]int{"one closed connection": 1, "two closed connections": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var connections websocketConnections
			open := &stateConnection{connected: true}
			state := connections.get(open)
			assert.Same(t, state, connections.get(open), "get should return a connection's state each time")
			for range closed {
				connections.get(new(stateConnection))
			}
			require.Len(t, connections.states, closed+1, "get must start each connection's state")
			connections.pruneClosed()
			assert.Same(t, state, connections.get(open), "pruneClosed should keep an open connection's state")
			assert.Len(t, connections.states, 1, "pruneClosed should forget every closed connection's state")
		})
	}
}

// testBookSubscription returns the subscription to a spot pair's book, as the market data connection carries it
func testBookSubscription(p currency.Pair) *subscription.Subscription {
	return testGenerateSubscription(subscription.OrderbookChannel, wsChannelLevel2, asset.Spot, currency.Pairs{p.Format(productIDFormat)}, false)
}

func TestWebsocketConnectionStateClaimResubscription(t *testing.T) {
	t.Parallel()
	var state websocketConnectionState
	first, second, third := &subscription.Subscription{Channel: subscription.OrderbookChannel}, &subscription.Subscription{Channel: subscription.MyAccountChannel}, &subscription.Subscription{Channel: subscription.TickerChannel}
	assert.Equal(t, subscription.List{first}, state.claimResubscription(subscription.List{first}), "claimResubscription should claim a subscription no resubscription holds")
	claimed := state.claimResubscription(subscription.List{second, first, third})
	require.Len(t, claimed, 2, "claimResubscription must leave a subscription to the resubscription holding it")
	assert.Same(t, second, claimed[0], "claimResubscription should return the subscriptions it claims themselves, in the order given")
	assert.Same(t, third, claimed[1], "claimResubscription should claim every subscription no resubscription holds")
	assert.Empty(t, state.claimResubscription(subscription.List{first, second, third}), "claimResubscription should claim nothing once every subscription is held")

	t.Run("the books of two pairs", func(t *testing.T) {
		t.Parallel()
		var state websocketConnectionState
		btc, eth := testBookSubscription(currency.NewBTCUSD()), testBookSubscription(testETHUSD)
		require.NoError(t, btc.SetState(subscription.SubscribedState), "SetState must not error")
		assert.Equal(t, subscription.List{btc}, state.claimResubscription(subscription.List{btc}), "claimResubscription should claim a subscribed pair's book")
		claimed := state.claimResubscription(subscription.List{btc, eth})
		require.Len(t, claimed, 1, "claimResubscription must claim a pair's book while another's is held")
		assert.Same(t, eth, claimed[0], "claimResubscription should claim the book no resubscription holds")
	})
}

func TestWebsocketConnectionStateReleaseResubscription(t *testing.T) {
	t.Parallel()
	var state websocketConnectionState
	first, second := &subscription.Subscription{Channel: subscription.OrderbookChannel}, &subscription.Subscription{Channel: subscription.MyAccountChannel}
	subs := subscription.List{first, second}
	state.releaseResubscription(subs)
	require.Equal(t, subs, state.claimResubscription(subs), "claimResubscription must claim subscriptions released before any was held")
	state.releaseResubscription(subscription.List{first})
	assert.Equal(t, subscription.List{first}, state.claimResubscription(subs), "releaseResubscription should release the subscriptions it is given alone")
	state.releaseResubscription(subs)
	assert.Equal(t, subs, state.claimResubscription(subs), "releaseResubscription should release every subscription it is given")

	t.Run("the books of two pairs", func(t *testing.T) {
		t.Parallel()
		var state websocketConnectionState
		btc, eth := testBookSubscription(currency.NewBTCUSD()), testBookSubscription(testETHUSD)
		require.Len(t, state.claimResubscription(subscription.List{btc, eth}), 2, "claimResubscription must claim both pairs' books")
		state.releaseResubscription(subscription.List{btc})
		assert.False(t, state.isResubscribing(btc), "releaseResubscription should release the book it is given")
		assert.True(t, state.isResubscribing(eth), "releaseResubscription should leave another pair's book held")
	})
}

func TestWebsocketConnectionStateIsResubscribing(t *testing.T) {
	t.Parallel()
	var state websocketConnectionState
	held, other := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot}, &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Futures}
	assert.False(t, state.isResubscribing(held), "isResubscribing should not report a subscription before any is claimed")
	claimed := state.claimResubscription(subscription.List{held})
	assert.True(t, state.isResubscribing(held), "isResubscribing should report a claimed subscription")
	assert.False(t, state.isResubscribing(other), "isResubscribing should not report a subscription no resubscription holds, though it holds another to the channel")
	state.releaseResubscription(claimed)
	assert.False(t, state.isResubscribing(held), "isResubscribing should not report a released subscription")

	t.Run("the books of two pairs", func(t *testing.T) {
		t.Parallel()
		var state websocketConnectionState
		btc, eth := testBookSubscription(currency.NewBTCUSD()), testBookSubscription(testETHUSD)
		state.claimResubscription(subscription.List{btc})
		assert.True(t, state.isResubscribing(btc), "isResubscribing should report a claimed book")
		assert.False(t, state.isResubscribing(eth), "isResubscribing should not report another pair's book")
	})
}

// stateConnection is a connection reporting whether it is connected
type stateConnection struct {
	websocket.Connection
	connected bool
}

// IsConnected reports whether the connection is connected
func (c *stateConnection) IsConnected() bool { return c.connected }

func TestWebsocketStreamProduct(t *testing.T) { //nolint:tparallel // the cases share ex in order, before its aliases load
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	usdc := func(base currency.Code) currency.Pair {
		return currency.NewPairWithDelimiter(base.String(), currency.USDC.String(), currency.DashDelimiter)
	}
	// The documented rule names the aliases until product data loads them
	assert.Equal(t, "ETH-USD", ex.websocketStreamProduct(asset.Spot, usdc(currency.ETH)), "a USDC pair should stream as its USD pair")
	// The cases share ex, whose aliases the statements after the loop load, so they run in order before them
	for _, base := range []currency.Code{currency.USDT, currency.EURC} {
		t.Run(base.String(), func(t *testing.T) {
			assert.Equalf(t, base.String()+"-USDC", ex.websocketStreamProduct(asset.Spot, usdc(base)), "%s-USDC should stream as itself", base)
		})
	}
	assert.Equal(t, "BIP-20DEC30-CDE", ex.websocketStreamProduct(asset.Futures, testFuturesPair), "a future should stream as itself")

	tgbp := currency.NewCode("TGBP")
	ex.pairAliases.Load(map[currency.Pair]currency.Pairs{
		currency.NewPairWithDelimiter("ETH", "USD", currency.DashDelimiter): {usdc(currency.ETH)},
		usdc(tgbp): {usdc(tgbp)},
	})
	assert.Equal(t, "ETH-USD", ex.websocketStreamProduct(asset.Spot, usdc(currency.ETH)), "a USDC alias should stream as the product data's USD pair")
	assert.Equal(t, "TGBP-USDC", ex.websocketStreamProduct(asset.Spot, usdc(tgbp)), "a USDC pair the product data does not alias should stream as itself")
}

func TestWebsocketProduct(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Spot, testETHUSD), "DisablePair must not error")
	for _, tc := range []struct {
		name, productID string
		a               asset.Item
		pair            currency.Pair
		err             error
	}{
		{name: "a spot product", productID: "BTC-USD", a: asset.Spot, pair: currency.NewBTCUSD()},
		{name: "a product that is not enabled", productID: "ETH-USD", a: asset.Spot, pair: testETHUSD},
		{name: "a future", productID: "BIP-20DEC30-CDE", a: asset.Futures, pair: testFuturesPair},
		{name: "an unknown product", productID: "NOPE-USD", err: errWebsocketUnknownProduct},
		{name: "a gateway perpetual, which Advanced Trade does not stream", productID: "BTC-PERPETUAL", err: errWebsocketUnknownProduct},
		{name: "a USDC margined perpetual, which Advanced Trade does not stream", productID: "BTC_USDC-PERPETUAL", err: errWebsocketUnknownProduct},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, pair, err := ex.websocketProduct(tc.productID)
			require.ErrorIsf(t, err, tc.err, "websocketProduct must refuse only a product Advanced Trade does not stream, given %s", tc.productID)
			if tc.err != nil {
				assert.ErrorContains(t, err, tc.productID, "websocketProduct should name the product it refuses")
			}
			assert.Equalf(t, tc.a, a, "websocketProduct should return the asset of %s", tc.productID)
			assert.Equalf(t, tc.pair, pair, "websocketProduct should return the pair of %s as it is configured", tc.productID)
		})
	}
}

func TestWebsocketProductPairs(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	usdt, eurc, sol, btcEUR := currency.NewPair(currency.USDT, currency.USD), currency.NewPair(currency.EURC, currency.USD), currency.NewPair(currency.SOL, currency.USD), currency.NewPair(currency.BTC, currency.EUR)
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, append(slices.Clone(testWebsocketPairs[asset.Spot]), usdt, eurc, sol, btcEUR), false), "StorePairs must not error for available spot pairs")
	require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Spot, testETHUSDC), "DisablePair must not error for the alias")
	ex.pairAliases.Load(map[currency.Pair]currency.Pairs{sol: {sol}})
	for _, tc := range []struct {
		name, productID string
		a               asset.Item
		pairs           currency.Pairs
	}{
		{"a USD product and its disabled USDC alias", "ETH-USD", asset.Spot, currency.Pairs{testETHUSD, testETHUSDC}},
		{"a USD product and its alias no list holds", "BTC-USD", asset.Spot, currency.Pairs{currency.NewBTCUSD(), currency.NewPair(currency.BTC, currency.USDC)}},
		{"a USD product the product data gives no alias", "SOL-USD", asset.Spot, currency.Pairs{sol}},
		{"USDT's USD product", "USDT-USD", asset.Spot, currency.Pairs{usdt}},
		{"EURC's USD product", "EURC-USD", asset.Spot, currency.Pairs{eurc}},
		{"a product quoted in another currency", "BTC-EUR", asset.Spot, currency.Pairs{btcEUR}},
		{"a future", "BIP-20DEC30-CDE", asset.Futures, currency.Pairs{testFuturesPair}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, pairs, err := ex.websocketProductPairs(tc.productID)
			require.NoErrorf(t, err, "websocketProductPairs must not error for %s", tc.productID)
			assert.Equalf(t, tc.a, a, "websocketProductPairs should return %s's asset", tc.productID)
			assert.Equalf(t, tc.pairs, pairs, "websocketProductPairs should return the pairs %s streams for, enabled or not", tc.productID)
		})
	}

	t.Run("an unknown product", func(t *testing.T) {
		t.Parallel()
		_, _, err := ex.websocketProductPairs("NOPE-USD")
		assert.ErrorIs(t, err, errWebsocketUnknownProduct, "websocketProductPairs should error for an unknown product")
	})
}

func TestWebsocketPairs(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	a, pairs, err := ex.websocketPairs("ETH-USD")
	require.NoError(t, err, "websocketPairs must not error")
	assert.Equal(t, asset.Spot, a, "websocketPairs should return a spot product's asset")
	assert.Equal(t, currency.Pairs{testETHUSD, testETHUSDC}, pairs, "websocketPairs should return the product's pair and its enabled USDC alias")
	a, pairs, err = ex.websocketPairs("BIP-20DEC30-CDE")
	require.NoError(t, err, "websocketPairs must not error for a future")
	assert.Equal(t, asset.Futures, a, "websocketPairs should return a future's asset")
	assert.Equal(t, currency.Pairs{testFuturesPair}, pairs, "websocketPairs should return a future's pair")
	_, _, err = ex.websocketPairs("NOPE-USD")
	assert.ErrorIs(t, err, errWebsocketUnknownProduct, "websocketPairs should error for an unknown product")

	ex.pairAliases.Load(map[currency.Pair]currency.Pairs{currency.NewBTCUSD(): {currency.NewBTCUSD(), currency.NewPair(currency.BTC, currency.USDC)}})
	_, pairs, err = ex.websocketPairs("BTC-USD")
	require.NoError(t, err, "websocketPairs must not error with aliases loaded")
	assert.Equal(t, currency.Pairs{currency.NewBTCUSD()}, pairs, "websocketPairs should leave out an alias that is not enabled")
}

func TestLevel2Levels(t *testing.T) {
	t.Parallel()
	bids, asks, err := level2Levels([]WebsocketLevel2Update{
		{Side: wsLevel2SideBid, PriceLevel: 2, NewQuantity: 3},
		{Side: wsLevel2SideOffer, PriceLevel: 4, NewQuantity: 0},
	})
	require.NoError(t, err, "level2Levels must not error")
	assert.Equal(t, orderbook.Levels{{Price: 2, Amount: 3}}, bids, "level2Levels should return the bids")
	assert.Equal(t, orderbook.Levels{{Price: 4}}, asks, "level2Levels should return the offers, a zero quantity removing a level")
	_, _, err = level2Levels([]WebsocketLevel2Update{{Side: "ask"}})
	assert.ErrorIs(t, err, errLevel2SideUnknown, "level2Levels should error for an unknown side")
}

func TestWebsocketInvalidateBooks(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	for _, p := range []currency.Pair{testETHUSD, testETHUSDC} {
		require.NoErrorf(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
			Exchange: ex.Name, Pair: p, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, Asks: orderbook.Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now(),
		}), "LoadSnapshot must not error for %s", p)
	}
	ex.wsInvalidateBooks(&subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{testETHUSDC}})
	// The cases share ex, whose books the statements after the loop invalidate again, so they run in order before them
	for _, p := range []currency.Pair{testETHUSD, testETHUSDC} {
		t.Run(p.String(), func(t *testing.T) {
			_, err := ex.Websocket.Orderbook.GetOrderbook(p, asset.Spot)
			assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "wsInvalidateBooks should invalidate the %s book its subscription streams", p)
		})
	}
	ex.wsInvalidateBooks(&subscription.Subscription{Asset: asset.Spot})
	ex.wsInvalidateBooks(&subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPair(currency.XRP, currency.USD)}})

	t.Run("a subscription labelled with another asset", func(t *testing.T) {
		books := []struct {
			a           asset.Item
			p           currency.Pair
			invalidated bool
		}{
			{asset.Spot, testETHUSD, true},
			{asset.Spot, testETHUSDC, true},
			{asset.Futures, testFuturesPair, true},
			{asset.Spot, currency.NewBTCUSD(), false},
			{asset.Futures, testETHUSD, false},
		}
		for _, b := range books {
			require.NoErrorf(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
				Exchange: ex.Name, Pair: b.p, Asset: b.a, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, Asks: orderbook.Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now(),
			}), "LoadSnapshot must not error for %s %s", b.a, b.p)
		}
		ex.wsInvalidateBooks(&subscription.Subscription{Asset: asset.Futures, Pairs: currency.Pairs{testETHUSD}})
		ex.wsInvalidateBooks(&subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{testFuturesPair}})
		for _, b := range books {
			_, err := ex.Websocket.Orderbook.GetOrderbook(b.p, b.a)
			if b.invalidated {
				assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "wsInvalidateBooks should invalidate the %s %s book its product's messages load", b.a, b.p)
			} else {
				assert.NoErrorf(t, err, "wsInvalidateBooks should leave the %s %s book of another product", b.a, b.p)
			}
		}
	})

	t.Run("a disabled alias", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		for _, p := range []currency.Pair{testETHUSD, testETHUSDC} {
			require.NoErrorf(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
				Exchange: ex.Name, Pair: p, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, Asks: orderbook.Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now(),
			}), "LoadSnapshot must not error for %s", p)
		}
		require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Spot, testETHUSDC), "DisablePair must not error")
		ex.wsInvalidateBooks(&subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{testETHUSD}})
		for _, p := range []currency.Pair{testETHUSD, testETHUSDC} {
			_, err := ex.Websocket.Orderbook.GetOrderbook(p, asset.Spot)
			assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "wsInvalidateBooks should invalidate the %s book its subscription streams, enabled or not", p)
		}
	})
}

func TestWebsocketMissedBooksSet(t *testing.T) {
	t.Parallel()
	var books websocketMissedBooks
	spot := key.PairAsset{Base: currency.ETH.Item, Quote: currency.USDC.Item, Asset: asset.Spot}
	futures := key.PairAsset{Base: currency.ETH.Item, Quote: currency.USDC.Item, Asset: asset.Futures}
	assert.False(t, books.set(spot, false), "set should report no change for a book never recorded")
	assert.True(t, books.set(spot, true), "set should report recording a book that missed messages")
	assert.False(t, books.set(spot, true), "set should report no change recording a book again")
	assert.True(t, books.set(futures, true), "set should record another asset's book apart")
	assert.True(t, books.set(spot, false), "set should report forgetting a recorded book")
	assert.False(t, books.set(spot, false), "set should report no change forgetting a book again")
	assert.False(t, books.set(futures, true), "set should keep another asset's book when forgetting one")
}

// testGenerateSubscription returns the subscription a generator expands from a configured one, for comparison
func testGenerateSubscription(channel, qualified string, a asset.Item, pairs currency.Pairs, authenticated bool) *subscription.Subscription {
	return &subscription.Subscription{Enabled: true, Channel: channel, QualifiedChannel: qualified, Asset: a, Pairs: pairs, Authenticated: authenticated}
}

func TestSetupWebsocket(t *testing.T) {
	t.Parallel()
	t.Run("sets up each connection", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.Websocket = sharedtestvalues.NewTestWebsocket()
		require.NoError(t, ex.setupWebsocket(ex.Config), "setupWebsocket must not error")
		for filter, exp := range map[string]string{
			websocketMarketDataConnection: marketDataWebsocketURL,
			websocketUserConnection:       userWebsocketURL,
			derivativesStreamsConnection:  derivativesStreamsWebsocketURL,
			derivativesPrivateConnection:  derivativesWebsocketURL,
		} {
			t.Run(subtestName(filter), func(t *testing.T) {
				t.Parallel()
				conn, err := ex.Websocket.CreateTestConnection(filter)
				require.NoErrorf(t, err, "setupWebsocket must set up the %s connection", filter)
				assert.Equalf(t, exp, conn.GetURL(), "setupWebsocket should give the %s connection its URL", filter)
			})
		}
	})
	for _, tc := range []struct {
		name string
		// spoil has the exchange or its configuration fail one of the steps
		spoil func(*Exchange, *config.Exchange)
		err   error
		text  string
	}{
		{name: "returns the manager's setup error", spoil: func(_ *Exchange, exchCfg *config.Exchange) { exchCfg.Features = nil }, err: common.ErrNilPointer, text: "ManagerSetup.ExchangeConfig.Features"},
		{name: "returns an endpoint's error", spoil: func(ex *Exchange, _ *config.Exchange) { ex.API.Endpoints = ex.NewEndpoints() }, err: exchange.ErrEndpointPathNotFound, text: exchange.WebsocketSpot.String()},
		{name: "returns a connection's setup error", spoil: func(ex *Exchange, _ *config.Exchange) { ex.Websocket.TrafficAlert = nil }, text: "traffic alert is nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			ex.Websocket = sharedtestvalues.NewTestWebsocket()
			exchCfg := *ex.Config
			tc.spoil(ex, &exchCfg)
			err := ex.setupWebsocket(&exchCfg)
			require.Error(t, err, "setupWebsocket must return the error of the step that failed")
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "setupWebsocket should return the error of the step that failed")
			}
			assert.ErrorContains(t, err, tc.text, "setupWebsocket should return the error of the step that failed")
		})
	}
}

func TestWebsocketManagerSetup(t *testing.T) {
	t.Parallel()
	for _, feeds := range []struct{ trades, fills bool }{{}, {trades: true}, {fills: true}, {trades: true, fills: true}} {
		t.Run("trades "+strconv.FormatBool(feeds.trades)+" and fills "+strconv.FormatBool(feeds.fills), func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			ex.Features.Enabled.TradeFeed, ex.Features.Enabled.FillsFeed = feeds.trades, feeds.fills
			setup := ex.websocketManagerSetup(ex.Config)
			assert.Equal(t, feeds.trades, setup.TradeFeed, "websocketManagerSetup should leave the trade feed as it is enabled")
			assert.Equal(t, feeds.fills, setup.FillsFeed, "websocketManagerSetup should leave the fills feed as it is enabled")
		})
	}
	ex := newWebsocketTestExchange(t)
	exchCfg := *ex.Config
	setup := ex.websocketManagerSetup(&exchCfg)
	assert.Same(t, &exchCfg, setup.ExchangeConfig, "websocketManagerSetup should give the manager the exchange's configuration")
	assert.Same(t, &ex.Features.Supports.WebsocketCapabilities, setup.Features, "websocketManagerSetup should give the manager the exchange's websocket capabilities")
	assert.True(t, setup.UseMultiConnectionManagement, "websocketManagerSetup should have the manager run each connection apart")
	assert.Equal(t, 30, setup.MaxWebsocketSubscriptionsPerConnection, "websocketManagerSetup should limit a connection to the products its level2 channel takes")
	require.Len(t, setup.RateLimitDefinitions, len(ex.rateLimits), "websocketManagerSetup must give the manager every endpoint limit")
	for epl, limit := range setup.RateLimitDefinitions {
		assert.Samef(t, ex.rateLimits[epl], limit, "websocketManagerSetup should share endpoint limit %v with the exchange's requests", epl)
	}
}

// payloadConnection is a connection refusing each request, keeping its payload
type payloadConnection struct {
	websocket.Connection
	payloads []any
	// sent, when set, runs as each request waits for its reply, so a test can check what its sender holds meanwhile
	sent func()
}

func (c *payloadConnection) SendMessageReturnResponse(_ context.Context, _ request.EndpointLimit, _, payload any) ([]byte, error) {
	if c.sent != nil {
		c.sent()
	}
	c.payloads = append(c.payloads, payload)
	return nil, errors.New("refused")
}

func (c *payloadConnection) channels() []string {
	channels := make([]string, 0, len(c.payloads))
	for _, payload := range c.payloads {
		if req, ok := payload.(*WebsocketWireRequest); ok {
			channels = append(channels, req.Channel)
		}
	}
	return channels
}

func assertRefusals(t *testing.T, err error, channels ...string) {
	t.Helper()
	require.Error(t, err, "refused requests must be reported")
	assert.Equal(t, len(channels), strings.Count(err.Error(), "refused"), "each refused request should be reported once")
	for _, channel := range channels {
		assert.ErrorContainsf(t, err, channel, "the refusal of the %s channel should be named", channel)
	}
}

// checkRequestLocks has a connection check that a sender holds its request lock as each request waits for its reply, as
// Coinbase's replies do not name their request
func checkRequestLocks(t *testing.T, ex *Exchange, conn *payloadConnection) {
	t.Helper()
	conn.sent = func() {
		mu := &ex.wsConnections.get(conn).requestMu
		if mu.TryLock() {
			mu.Unlock()
			assert.Fail(t, "the connection's request lock should be held while a request waits for its reply")
		}
	}
}

func TestWebsocketConnectionSetups(t *testing.T) {
	t.Parallel()
	ex := newSubscriptionsTestExchange(t)
	exchCfg := *ex.Config
	exchCfg.WebsocketResponseCheckTimeout, exchCfg.WebsocketResponseMaxLimit = 2*time.Second, 3*time.Second
	for _, ep := range []exchange.URL{exchange.WebsocketSpot, exchange.WebsocketPrivate, exchange.WebsocketFutures, exchange.WebsocketFuturesPrivate} {
		require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(ep.String(), "wss://"+ep.String()), "SetRunningURL must not error for %s", ep)
	}
	setups, err := ex.websocketConnectionSetups(&exchCfg)
	require.NoError(t, err, "websocketConnectionSetups must not error")
	exps := []struct {
		filter string
		url    exchange.URL
		// generate returns the subscriptions the connection carries, and subscribe and unsubscribe are the requests it
		// makes for them
		generate               func(context.Context) (subscription.List, error)
		subscribe, unsubscribe string
		// malformed is its handler's error for a malformed message, and gateway is set for the gateway's connections,
		// which ask for heartbeats once connected
		malformed string
		gateway   bool
		// authenticates is set for the connection that authenticates before it subscribes
		authenticates bool
	}{
		{filter: websocketMarketDataConnection, url: exchange.WebsocketSpot, generate: ex.generateMarketDataSubscriptions, subscribe: "subscribe", unsubscribe: "unsubscribe", malformed: "could not parse websocket data"},
		{filter: websocketUserConnection, url: exchange.WebsocketPrivate, generate: ex.generateUserSubscriptions, subscribe: "subscribe", unsubscribe: "unsubscribe", malformed: "could not parse websocket data"},
		{filter: derivativesStreamsConnection, url: exchange.WebsocketFutures, generate: ex.generateDerivativesStreamsSubscriptions, subscribe: "public/subscribe", unsubscribe: "public/unsubscribe", malformed: "could not parse gateway websocket data", gateway: true},
		{filter: derivativesPrivateConnection, url: exchange.WebsocketFuturesPrivate, generate: ex.generateDerivativesPrivateSubscriptions, subscribe: "private/subscribe", unsubscribe: "private/unsubscribe", malformed: "could not parse gateway websocket data", gateway: true, authenticates: true},
	}
	require.Len(t, setups, len(exps), "websocketConnectionSetups must set up every connection")
	for i, exp := range exps {
		setup := setups[i]
		t.Run(subtestName(exp.filter), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp.filter, setup.MessageFilter, "each connection should have its own filter")
			assert.Equal(t, "wss://"+exp.url.String(), setup.URL, "each connection should have its configured URL")
			assert.Equal(t, 2*time.Second, setup.ResponseCheckTimeout, "each connection should have the configured response check timeout")
			assert.Equal(t, 3*time.Second, setup.ResponseMaxLimit, "each connection should have the configured response limit")
			require.Equal(t, exp.authenticates, setup.Authenticate != nil, "only the gateway's private connection must authenticate")
			if exp.authenticates {
				conn := new(payloadConnection)
				assert.NoError(t, setup.Authenticate(t.Context(), conn), "the gateway refusing an account should not fail the connection")
				require.Len(t, conn.payloads, 1, "the gateway's private connection must send one request to authenticate")
				req, ok := conn.payloads[0].(*JSONRPCRequest)
				require.True(t, ok, "the gateway's private connection must authenticate with a JSON-RPC request")
				assert.Equal(t, "public/auth", req.Method, "the gateway's private connection should authenticate with its method")
			}

			subs, err := setup.GenerateSubscriptions(t.Context())
			require.NoError(t, err, "generating the connection's subscriptions must not error")
			require.NotEmpty(t, subs, "the connection must have subscriptions")
			carried, err := exp.generate(t.Context())
			require.NoError(t, err, "generating the subscriptions the connection carries must not error")
			assert.ElementsMatch(t, carried, subs, "each connection should generate the subscriptions it carries alone")
			for name, run := range map[string]func(context.Context, websocket.Connection, subscription.List) error{exp.subscribe: setup.Subscriber, exp.unsubscribe: setup.Unsubscriber} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					generated, err := setup.GenerateSubscriptions(t.Context())
					require.NoError(t, err, "generating the connection's subscriptions must not error")
					conn := new(payloadConnection)
					require.Error(t, run(t.Context(), conn, generated), "a refused request must be reported")
					require.NotEmpty(t, conn.payloads, "the connection must send its request")
					if exp.gateway {
						req, ok := conn.payloads[0].(*JSONRPCRequest)
						require.True(t, ok, "a gateway connection must send its request as JSON-RPC")
						assert.Equal(t, name, req.Method, "a gateway connection should send its request's method")
						return
					}
					req, ok := conn.payloads[0].(*WebsocketWireRequest)
					require.True(t, ok, "an Advanced Trade connection must send its request as Coinbase takes it")
					assert.Equal(t, name, req.Type, "an Advanced Trade connection should send its request's type")
				})
			}
			assert.ErrorContains(t, setup.Handler(t.Context(), new(stateConnection), []byte(`[`)), exp.malformed, "each connection should have its venue's handler")
			synctest.Test(t, func(t *testing.T) {
				conn := &dialConnection{result: json.RawMessage(`"ok"`)}
				require.NoError(t, setup.Connector(t.Context(), conn), "connecting must not error")
				synctest.Wait()
				assert.Equal(t, 1, conn.dials, "each connection should be dialled once")
				if exp.gateway {
					assert.Equal(t, []string{"public/set_heartbeat"}, conn.methods(), "a gateway connection should ask for heartbeats alone once connected")
				} else {
					assert.Zero(t, conn.sent(), "an Advanced Trade connection should send nothing before it subscribes")
				}
			})
		})
	}

	t.Run("an endpoint without a URL", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.API.Endpoints = ex.NewEndpoints()
		setups, err := ex.websocketConnectionSetups(ex.Config)
		assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "websocketConnectionSetups should error for an endpoint without a URL")
		assert.Nil(t, setups, "websocketConnectionSetups should return no setups with an error")
	})
}

// newSubscriptionsTestExchange returns an exchange configured with subscriptions to channels each of the websocket's
// connections carries, so a test can check a connection's generator returns that connection's alone. Those to trades are
// authenticated and the one to balances is not, as the channel decides its connection and not the subscription's setting
func newSubscriptionsTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := newWebsocketTestExchange(t)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	ex.Features.Subscriptions = subscription.List{
		{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel},
		{Enabled: true, Asset: asset.All, Channel: subscription.MyAccountChannel, Authenticated: true},
		{Enabled: true, Asset: asset.All, Channel: subscription.MyOrdersChannel, Authenticated: true},
		{Enabled: true, Asset: asset.Futures, Channel: subscription.AllTradesChannel, Authenticated: true},
		{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.AllTradesChannel, Authenticated: true},
		{Enabled: true, Asset: asset.Futures, Channel: ChannelFuturesBalanceSummary},
	}
	return ex
}

// testUnsupportedSubscription returns a subscription to candles of an interval neither of the venues streams
func testUnsupportedSubscription() *subscription.Subscription {
	return &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.CandlesChannel, Interval: kline.OneWeek}
}

func TestGenerateMarketDataSubscriptions(t *testing.T) {
	t.Parallel()
	t.Run("returns Advanced Trade's market data alone", func(t *testing.T) {
		t.Parallel()
		subs, err := newSubscriptionsTestExchange(t).generateMarketDataSubscriptions(t.Context())
		require.NoError(t, err, "generateMarketDataSubscriptions must not error")
		assert.ElementsMatch(t, subscription.List{
			// ETH-USDC streams as ETH-USD, which carries both
			testGenerateSubscription(subscription.TickerChannel, wsChannelTicker, asset.Spot, currency.Pairs{currency.NewBTCUSD().Format(productIDFormat)}, false),
			testGenerateSubscription(subscription.TickerChannel, wsChannelTicker, asset.Spot, currency.Pairs{testETHUSD.Format(productIDFormat)}, false),
			testGenerateSubscription(subscription.TickerChannel, wsChannelTicker, asset.Futures, currency.Pairs{testFuturesPair}, false),
			testGenerateSubscription(subscription.AllTradesChannel, wsChannelMarketTrades, asset.Futures, currency.Pairs{testFuturesPair}, true),
		}, subs, "generateMarketDataSubscriptions should return the subscriptions to Advanced Trade's market data channels alone")
	})
	t.Run("returns batched tickers", func(t *testing.T) {
		t.Parallel()
		ex := newSubscriptionsTestExchange(t)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: ChannelTickerBatch, Pairs: currency.Pairs{currency.NewBTCUSD()}}}
		subs, err := ex.generateMarketDataSubscriptions(t.Context())
		require.NoError(t, err, "generateMarketDataSubscriptions must not error for batched tickers")
		assert.Equal(t, subscription.List{testGenerateSubscription(ChannelTickerBatch, ChannelTickerBatch, asset.Spot, currency.Pairs{currency.NewBTCUSD()}, false)}, subs, "generateMarketDataSubscriptions should return a subscription to batched tickers")
	})
	t.Run("returns candles", func(t *testing.T) {
		t.Parallel()
		ex := newSubscriptionsTestExchange(t)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.FiveMin, Pairs: currency.Pairs{currency.NewBTCUSD()}}}
		subs, err := ex.generateMarketDataSubscriptions(t.Context())
		require.NoError(t, err, "generateMarketDataSubscriptions must not error for candles")
		exp := testGenerateSubscription(subscription.CandlesChannel, wsChannelCandles, asset.Spot, currency.Pairs{currency.NewBTCUSD()}, false)
		exp.Interval = kline.FiveMin
		assert.Equal(t, subscription.List{exp}, subs, "generateMarketDataSubscriptions should return a subscription to candles with its interval")
	})
	t.Run("reports a subscription it cannot generate", func(t *testing.T) {
		t.Parallel()
		ex := newSubscriptionsTestExchange(t)
		ex.Features.Subscriptions = append(ex.Features.Subscriptions, testUnsupportedSubscription())
		subs, err := ex.generateMarketDataSubscriptions(t.Context())
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "generateMarketDataSubscriptions should report a subscription that cannot be generated")
		assert.Empty(t, subs, "generateMarketDataSubscriptions should return no subscriptions beside an error")
	})
}

func TestGenerateUserSubscriptions(t *testing.T) {
	t.Parallel()
	t.Run("returns Advanced Trade's account channels alone", func(t *testing.T) {
		t.Parallel()
		subs, err := newSubscriptionsTestExchange(t).generateUserSubscriptions(t.Context())
		require.NoError(t, err, "generateUserSubscriptions must not error")
		assert.Equal(t, subscription.List{
			testGenerateSubscription(subscription.MyAccountChannel, wsChannelUser, asset.Empty, nil, true),
			testGenerateSubscription(ChannelFuturesBalanceSummary, ChannelFuturesBalanceSummary, asset.Empty, nil, false),
		}, subs, "generateUserSubscriptions should return the subscriptions to Advanced Trade's account channels alone, once")
	})
	t.Run("returns an account subscription without an asset", func(t *testing.T) {
		t.Parallel()
		ex := newSubscriptionsTestExchange(t)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.MyAccountChannel, Authenticated: true}}
		subs, err := ex.generateUserSubscriptions(t.Context())
		require.NoError(t, err, "generateUserSubscriptions must not error without an asset")
		assert.Equal(t, subscription.List{testGenerateSubscription(subscription.MyAccountChannel, wsChannelUser, asset.Empty, nil, true)}, subs, "generateUserSubscriptions should return an account subscription without an asset")
	})
	t.Run("reports a subscription it cannot generate", func(t *testing.T) {
		t.Parallel()
		ex := newSubscriptionsTestExchange(t)
		ex.Features.Subscriptions = append(ex.Features.Subscriptions, testUnsupportedSubscription())
		subs, err := ex.generateUserSubscriptions(t.Context())
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "generateUserSubscriptions should report a subscription that cannot be generated")
		assert.Empty(t, subs, "generateUserSubscriptions should return no subscriptions beside an error")
	})
}

func TestGenerateSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	ex.Features.Subscriptions = subscription.List{
		{Enabled: true, Channel: subscription.HeartbeatChannel},
		{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel},
		{Enabled: true, Asset: asset.All, Channel: subscription.OrderbookChannel},
		{Enabled: true, Asset: asset.All, Channel: ChannelStatus},
		{Enabled: true, Asset: asset.All, Channel: subscription.MyAccountChannel, Authenticated: true},
		{Enabled: true, Asset: asset.Futures, Channel: ChannelFuturesBalanceSummary, Authenticated: true},
		{Enabled: true, Asset: asset.All, Channel: subscription.MyOrdersChannel, Authenticated: true},
		{Enabled: true, Channel: ChannelDerivativesPlatformState},
		{Enabled: true, Asset: asset.USDCMarginedFutures, Channel: ChannelDerivativesUserPortfolio, Authenticated: true, Params: map[string]any{"currency": "usdc"}},
	}
	spot := func(p currency.Pair) currency.Pairs {
		return currency.Pairs{p.Format(currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter})}
	}
	futures := currency.Pairs{testFuturesPair}
	usdcPerpetual := currency.Pairs{testUSDCPerpetual}
	coinPerpetual := currency.Pairs{testCoinPerpetual}
	exp := map[string]subscription.List{
		websocketMarketDataConnection: {
			// ETH-USDC streams as ETH-USD, which carries both
			testGenerateSubscription(subscription.TickerChannel, wsChannelTicker, asset.Spot, spot(currency.NewBTCUSD()), false),
			testGenerateSubscription(subscription.TickerChannel, wsChannelTicker, asset.Spot, spot(testETHUSD), false),
			testGenerateSubscription(subscription.TickerChannel, wsChannelTicker, asset.Futures, futures, false),
			testGenerateSubscription(subscription.OrderbookChannel, wsChannelLevel2, asset.Spot, spot(currency.NewBTCUSD()), false),
			testGenerateSubscription(subscription.OrderbookChannel, wsChannelLevel2, asset.Spot, spot(testETHUSD), false),
			testGenerateSubscription(subscription.OrderbookChannel, wsChannelLevel2, asset.Futures, futures, false),
			testGenerateSubscription(ChannelStatus, ChannelStatus, asset.Spot, spot(currency.NewBTCUSD()), false),
			testGenerateSubscription(ChannelStatus, ChannelStatus, asset.Spot, spot(testETHUSD), false),
			testGenerateSubscription(ChannelStatus, ChannelStatus, asset.Futures, futures, false),
		},
		websocketUserConnection: {
			testGenerateSubscription(subscription.MyAccountChannel, wsChannelUser, asset.Empty, nil, true),
			testGenerateSubscription(ChannelFuturesBalanceSummary, ChannelFuturesBalanceSummary, asset.Empty, nil, true),
		},
		derivativesStreamsConnection: {
			testGenerateSubscription(subscription.TickerChannel, "ticker.BTC_USDC-PERPETUAL.100ms", asset.USDCMarginedFutures, usdcPerpetual, false),
			testGenerateSubscription(subscription.TickerChannel, "ticker.BTC-PERPETUAL.100ms", asset.CoinMarginedFutures, coinPerpetual, false),
			testGenerateSubscription(subscription.OrderbookChannel, "book.BTC_USDC-PERPETUAL.100ms", asset.USDCMarginedFutures, usdcPerpetual, false),
			testGenerateSubscription(subscription.OrderbookChannel, "book.BTC-PERPETUAL.100ms", asset.CoinMarginedFutures, coinPerpetual, false),
			testGenerateSubscription(ChannelDerivativesPlatformState, ChannelDerivativesPlatformState, asset.Empty, nil, false),
		},
		derivativesPrivateConnection: {
			testGenerateSubscription(subscription.MyOrdersChannel, "user.orders.BTC_USDC-PERPETUAL.100ms", asset.USDCMarginedFutures, usdcPerpetual, true),
			testGenerateSubscription(subscription.MyOrdersChannel, "user.orders.BTC-PERPETUAL.100ms", asset.CoinMarginedFutures, coinPerpetual, true),
			testGenerateSubscription(ChannelDerivativesUserPortfolio, "user.portfolio.USDC", asset.Empty, nil, true),
		},
	}
	// The cases share ex, whose subscriptions the statements after the loop replace, so they run in order before them
	for filter, generate := range map[string]func(context.Context) (subscription.List, error){
		websocketMarketDataConnection: ex.generateMarketDataSubscriptions,
		websocketUserConnection:       ex.generateUserSubscriptions,
		derivativesStreamsConnection:  ex.generateDerivativesStreamsSubscriptions,
		derivativesPrivateConnection:  ex.generateDerivativesPrivateSubscriptions,
	} {
		t.Run(subtestName(filter), func(t *testing.T) {
			subs, err := generate(t.Context())
			require.NoErrorf(t, err, "generating the %s connection's subscriptions must not error", filter)
			for _, s := range subs {
				if s.Channel == ChannelDerivativesUserPortfolio {
					// The parameters qualify the channel, and are compared through it
					s.Params = nil
				}
			}
			assert.ElementsMatchf(t, exp[filter], subs, "the %s connection should carry its channels' subscriptions", filter)
		})
	}

	ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.All, Channel: subscription.CandlesChannel, Interval: kline.OneHour}}
	_, err := ex.generateMarketDataSubscriptions(t.Context())
	assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "generating subscriptions should error for Advanced Trade candles other than five minutes")

	t.Run("each subscription to a channel its interval or parameters qualify", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.USDCMarginedFutures, Channel: subscription.CandlesChannel, Interval: kline.OneMin},
			{Enabled: true, Asset: asset.USDCMarginedFutures, Channel: subscription.CandlesChannel, Interval: kline.OneHour},
			{Enabled: true, Asset: asset.USDCMarginedFutures, Channel: ChannelDerivativesUserPortfolio, Authenticated: true, Params: map[string]any{"currency": "usdc"}},
			{Enabled: true, Asset: asset.USDCMarginedFutures, Channel: ChannelDerivativesUserPortfolio, Authenticated: true, Params: map[string]any{"currency": "btc"}},
		}
		streams, err := ex.generateDerivativesStreamsSubscriptions(t.Context())
		require.NoError(t, err, "generating the gateway's public subscriptions must not error")
		assert.ElementsMatch(t, []string{"chart.trades.BTC_USDC-PERPETUAL.1", "chart.trades.BTC_USDC-PERPETUAL.60"}, streams.QualifiedChannels(), "generating subscriptions should keep a pair's candles at each interval")
		private, err := ex.generateDerivativesPrivateSubscriptions(t.Context())
		require.NoError(t, err, "generating the gateway's private subscriptions must not error")
		assert.ElementsMatch(t, []string{"user.portfolio.USDC", "user.portfolio.BTC"}, private.QualifiedChannels(), "generating subscriptions should keep the portfolio channel of each currency")
	})

	t.Run("errors from each subscription", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.OneHour},
			{Enabled: true, Asset: asset.USDCMarginedFutures, Channel: subscription.OrderbookChannel, Levels: 50},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.OneMin},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel},
		}
		subs, err := ex.generateMarketDataSubscriptions(t.Context())
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "generating subscriptions should report the Advanced Trade candles' intervals")
		assert.ErrorIs(t, err, subscription.ErrInvalidLevel, "generating subscriptions should also report the gateway book's depth")
		var joined interface{ Unwrap() []error }
		require.ErrorAs(t, err, &joined, "generating subscriptions must join the subscriptions' errors")
		errs := joined.Unwrap()
		require.Len(t, errs, 3, "generating subscriptions must report each subscription's error")
		for i, want := range []struct {
			sub *subscription.Subscription
			err error
		}{
			{ex.Features.Subscriptions[1], kline.ErrUnsupportedInterval},
			{ex.Features.Subscriptions[2], subscription.ErrInvalidLevel},
			{ex.Features.Subscriptions[3], kline.ErrUnsupportedInterval},
		} {
			assert.ErrorIsf(t, errs[i], want.err, "error %d should give why %s cannot be generated", i, want.sub)
			assert.Truef(t, strings.HasPrefix(errs[i].Error(), want.sub.String()+": "), "error %d should name %s", i, want.sub)
		}
		assert.Empty(t, subs, "generating subscriptions should return no subscriptions beside an error")
	})

	t.Run("pairs named by a subscription to all assets", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		xrp := currency.NewPair(currency.XRP, currency.USD)
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, append(slices.Clone(testWebsocketPairs[asset.Spot]), xrp), false), "StorePairs must not error for an available spot pair that is not enabled")
		unlisted := currency.NewPairWithDelimiter("DOGE", "EUR", currency.DashDelimiter)
		otherSpelling := currency.NewPairWithDelimiter("btc", "usd", currency.UnderscoreDelimiter)
		reversed := currency.NewPairWithDelimiter("USD", "BTC", currency.DashDelimiter)
		regrouped := currency.NewPairWithDelimiter("BTCU", "SD", currency.DashDelimiter)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel, Pairs: currency.Pairs{testETHUSDC, xrp, testFuturesPair, testUSDCPerpetual, unlisted, otherSpelling, reversed, regrouped}},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Pairs: currency.Pairs{testFuturesPair, unlisted}},
			{Enabled: true, Asset: asset.All, Channel: subscription.CandlesChannel, Interval: kline.FiveMin, Pairs: currency.Pairs{testFuturesPair}},
			{Enabled: true, Asset: asset.All, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{testETHUSDC}},
			{Enabled: true, Asset: asset.All, Channel: subscription.MyAccountChannel, Authenticated: true, Pairs: currency.Pairs{unlisted}},
			{Enabled: true, Asset: asset.All, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: currency.Pairs{currency.NewBTCUSD(), testUSDCPerpetual}},
		}
		// The tickers on all assets get each pair only on the asset listing it, and the spot candles subscription keeps both
		// its pairs and claims the futures product's candles stream before the candles on all assets reach it
		exp := map[string]subscription.List{
			websocketMarketDataConnection: {
				testGenerateSubscription(subscription.TickerChannel, wsChannelTicker, asset.Spot, currency.Pairs{testETHUSDC}, false),
				testGenerateSubscription(subscription.TickerChannel, wsChannelTicker, asset.Spot, currency.Pairs{xrp}, false),
				testGenerateSubscription(subscription.TickerChannel, wsChannelTicker, asset.Spot, currency.Pairs{otherSpelling}, false),
				testGenerateSubscription(subscription.TickerChannel, wsChannelTicker, asset.Futures, currency.Pairs{testFuturesPair}, false),
				testGenerateSubscription(subscription.CandlesChannel, wsChannelCandles, asset.Spot, currency.Pairs{testFuturesPair}, false),
				testGenerateSubscription(subscription.CandlesChannel, wsChannelCandles, asset.Spot, currency.Pairs{unlisted}, false),
				testGenerateSubscription(subscription.AllTradesChannel, wsChannelMarketTrades, asset.Spot, currency.Pairs{testETHUSDC}, false),
			},
			websocketUserConnection: {
				testGenerateSubscription(subscription.MyAccountChannel, wsChannelUser, asset.Empty, nil, true),
			},
			derivativesStreamsConnection: {
				testGenerateSubscription(subscription.TickerChannel, "ticker.BTC_USDC-PERPETUAL.100ms", asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual}, false),
			},
			derivativesPrivateConnection: {
				testGenerateSubscription(subscription.MyOrdersChannel, "user.orders.BTC_USDC-PERPETUAL.100ms", asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual}, true),
			},
		}
		for filter, generate := range map[string]func(context.Context) (subscription.List, error){
			websocketMarketDataConnection: ex.generateMarketDataSubscriptions,
			websocketUserConnection:       ex.generateUserSubscriptions,
			derivativesStreamsConnection:  ex.generateDerivativesStreamsSubscriptions,
			derivativesPrivateConnection:  ex.generateDerivativesPrivateSubscriptions,
		} {
			subs, err := generate(t.Context())
			require.NoErrorf(t, err, "generating the %s connection's subscriptions must not error", filter)
			assert.ElementsMatchf(t, exp[filter], subs, "the %s connection should carry an all-asset subscription's pairs on the assets listing them", filter)
		}
	})

	t.Run("a pair named by a subscription to all assets with one asset enabled", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		for _, a := range ex.GetAssetTypes(true) {
			if a != asset.Spot {
				require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
			}
		}
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel, Pairs: currency.Pairs{currency.NewPairWithDelimiter("DOGE", "EUR", currency.DashDelimiter)}},
			{Enabled: true, Asset: asset.All, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{testETHUSDC}},
		}
		subs, err := ex.generateMarketDataSubscriptions(t.Context())
		require.NoError(t, err, "generating the market data connection's subscriptions must not error")
		exp := subscription.List{testGenerateSubscription(subscription.AllTradesChannel, wsChannelMarketTrades, asset.Spot, currency.Pairs{testETHUSDC}, false)}
		assert.ElementsMatch(t, exp, subs, "the market data connection should carry an all-asset subscription's pair only if spot lists it")
	})
}

func TestGetSubscriptionTemplate(t *testing.T) {
	t.Parallel()
	tmpl, err := new(Exchange).GetSubscriptionTemplate(nil)
	require.NoError(t, err, "GetSubscriptionTemplate must not error")
	require.NotNil(t, tmpl, "GetSubscriptionTemplate must return a template")

	ex := newWebsocketTestExchange(t)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	xrpPerpetual := currency.NewPairWithDelimiter("XRP", "PERPETUAL", currency.DashDelimiter)
	expanded, err := subscription.List{
		{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: subscription.TickerChannel, Pairs: currency.Pairs{testCoinPerpetual, xrpPerpetual}},
		{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Pairs: currency.Pairs{testFuturesPair}, Authenticated: true},
		{Enabled: true, Asset: asset.CoinMarginedFutures, Channel: ChannelDerivativesUserPortfolio, Pairs: currency.Pairs{testCoinPerpetual, xrpPerpetual}, Authenticated: true},
	}.ExpandTemplates(ex)
	require.NoError(t, err, "expanding subscriptions with the template must not error")
	assert.ElementsMatch(t, subscription.List{
		testGenerateSubscription(subscription.TickerChannel, "ticker.BTC-PERPETUAL.100ms", asset.CoinMarginedFutures, currency.Pairs{testCoinPerpetual}, false),
		testGenerateSubscription(subscription.TickerChannel, "ticker.XRP-PERPETUAL.100ms", asset.CoinMarginedFutures, currency.Pairs{xrpPerpetual}, false),
		testGenerateSubscription(subscription.MyAccountChannel, wsChannelUser, asset.Futures, currency.Pairs{testFuturesPair}, true),
		testGenerateSubscription(ChannelDerivativesUserPortfolio, "user.portfolio.any", asset.CoinMarginedFutures, currency.Pairs{testCoinPerpetual, xrpPerpetual}, true),
	}, expanded, "the template should qualify a channel taking pairs for each pair, and any other once")
}

func TestSubscriptionPerPair(t *testing.T) { //nolint:tparallel // the cases share the subscriptions in order
	t.Parallel()
	tickerSub := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.All}
	user := &subscription.Subscription{Channel: subscription.MyAccountChannel, Asset: asset.All, Authenticated: true}
	platform := &subscription.Subscription{Channel: ChannelDerivativesPlatformState, Asset: asset.All}
	for _, tc := range []struct {
		name string
		s    *subscription.Subscription
		a    asset.Item
		exp  bool
	}{
		{"ticker on spot", tickerSub, asset.Spot, true},
		{"ticker on USDC margined futures", tickerSub, asset.USDCMarginedFutures, true},
		{"ticker without an asset", tickerSub, asset.Empty, false},
		{"account on spot", user, asset.Spot, false},
		{"account on coin margined futures", user, asset.CoinMarginedFutures, false},
		{"platform state on coin margined futures", platform, asset.CoinMarginedFutures, false},
		{"account without authentication on spot", &subscription.Subscription{Channel: subscription.MyAccountChannel, Asset: asset.All}, asset.Spot, false},
		{"status for all assets on spot", &subscription.Subscription{Channel: ChannelStatus, Asset: asset.All}, asset.Spot, true},
		{"quotes for all assets on coin margined futures", &subscription.Subscription{Channel: ChannelDerivativesQuote, Asset: asset.All}, asset.CoinMarginedFutures, true},
		{"quotes for all assets on spot", &subscription.Subscription{Channel: ChannelDerivativesQuote, Asset: asset.All}, asset.Spot, false},
		{"books for all assets on coin margined futures", &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.All}, asset.CoinMarginedFutures, true},
		{"orders for all assets on coin margined futures", &subscription.Subscription{Channel: subscription.MyOrdersChannel, Asset: asset.All, Authenticated: true}, asset.CoinMarginedFutures, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equalf(t, tc.exp, subscriptionPerPair(tc.s, tc.a), "subscriptionPerPair should report %s on %s correctly", tc.s.Channel, tc.a)
		})
	}
}

func TestQualifyPairChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		s    *subscription.Subscription
		a    asset.Item
		pair currency.Pair
		exp  string
		err  error
	}{
		{name: "five minute candles", s: &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.FiveMin}, a: asset.Spot, pair: currency.NewBTCUSD(), exp: wsChannelCandles},
		{name: "candles without an interval", s: &subscription.Subscription{Channel: subscription.CandlesChannel}, a: asset.Spot, pair: currency.NewBTCUSD(), exp: wsChannelCandles},
		{name: "one minute candles", s: &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.OneMin}, a: asset.Spot, pair: currency.NewBTCUSD(), err: kline.ErrUnsupportedInterval},
		{name: "one hour candles", s: &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.OneHour}, a: asset.Spot, pair: currency.NewBTCUSD(), err: kline.ErrUnsupportedInterval},
		{name: "trades on futures", s: &subscription.Subscription{Channel: subscription.AllTradesChannel}, a: asset.Futures, pair: testFuturesPair, exp: wsChannelMarketTrades},
		// Only the gateway's tickers take an interval
		{name: "a ticker for all assets with an interval on spot", s: &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.All, Interval: kline.HundredMilliseconds}, a: asset.Spot, pair: currency.NewBTCUSD(), exp: wsChannelTicker},
		{name: "a ticker on USDC margined futures", s: &subscription.Subscription{Channel: subscription.TickerChannel}, a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, exp: "ticker.BTC_USDC-PERPETUAL.100ms"},
		{name: "a ticker on coin margined futures", s: &subscription.Subscription{Channel: subscription.TickerChannel}, a: asset.CoinMarginedFutures, pair: testCoinPerpetual, exp: "ticker.BTC-PERPETUAL.100ms"},
		{name: "a channel the gateway does not stream", s: &subscription.Subscription{Channel: ChannelStatus}, a: asset.USDCMarginedFutures, pair: testUSDCPerpetual, err: subscription.ErrNotSupported},
		{name: "a book of a depth the gateway does not stream", s: &subscription.Subscription{Channel: subscription.OrderbookChannel, Levels: 5}, a: asset.CoinMarginedFutures, pair: testCoinPerpetual, err: subscription.ErrInvalidLevel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			qualified, err := qualifyPairChannel(tc.s, tc.a, tc.pair)
			require.ErrorIsf(t, err, tc.err, "qualifyPairChannel must refuse only a channel, interval or depth its venue does not stream, given %s on %s", tc.s.Channel, tc.a)
			assert.Equalf(t, tc.exp, qualified, "qualifyPairChannel should name the venue's channel for %s on %s, or none with an error", tc.s.Channel, tc.a)
		})
	}
}

func TestQualifyChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		s    *subscription.Subscription
		a    asset.Item
		exp  string
		err  error
	}{
		{name: "heartbeat", s: &subscription.Subscription{Channel: subscription.HeartbeatChannel}, a: asset.Empty},
		{name: "account without an asset", s: &subscription.Subscription{Channel: subscription.MyAccountChannel, Authenticated: true}, a: asset.Empty, exp: wsChannelUser},
		{name: "account without an asset or authentication", s: &subscription.Subscription{Channel: subscription.MyAccountChannel}, a: asset.Empty, exp: wsChannelUser},
		{name: "balances without an asset", s: &subscription.Subscription{Channel: ChannelFuturesBalanceSummary, Authenticated: true}, a: asset.Empty, exp: ChannelFuturesBalanceSummary},
		{name: "status without an asset", s: &subscription.Subscription{Channel: ChannelStatus}, a: asset.Empty, err: errChannelNeedsPairs},
		{name: "platform state without an asset", s: &subscription.Subscription{Channel: ChannelDerivativesPlatformState}, a: asset.Empty, exp: ChannelDerivativesPlatformState},
		{name: "unknown channel", s: &subscription.Subscription{Channel: "nonsense"}, a: asset.Empty, err: subscription.ErrNotSupported},
		{name: "status for all assets on USDC margined futures", s: &subscription.Subscription{Channel: ChannelStatus, Asset: asset.All}, a: asset.USDCMarginedFutures},
		{name: "status on USDC margined futures", s: &subscription.Subscription{Channel: ChannelStatus, Asset: asset.USDCMarginedFutures}, a: asset.USDCMarginedFutures, err: subscription.ErrNotSupported},
		{name: "user portfolio on coin margined futures without authentication", s: &subscription.Subscription{Channel: ChannelDerivativesUserPortfolio, Asset: asset.CoinMarginedFutures}, a: asset.CoinMarginedFutures, err: errDerivativesChannelNeedsAuth},
		{name: "user portfolio for all assets on coin margined futures without authentication", s: &subscription.Subscription{Channel: ChannelDerivativesUserPortfolio, Asset: asset.All}, a: asset.CoinMarginedFutures, err: errDerivativesChannelNeedsAuth},
		{name: "user portfolio on coin margined futures", s: &subscription.Subscription{Channel: ChannelDerivativesUserPortfolio, Asset: asset.CoinMarginedFutures, Authenticated: true}, a: asset.CoinMarginedFutures, exp: "user.portfolio.any"},
		{name: "derivatives book for all assets on spot", s: &subscription.Subscription{Channel: ChannelDerivativesBook, Asset: asset.All}, a: asset.Spot},
		{name: "derivatives book on spot", s: &subscription.Subscription{Channel: ChannelDerivativesBook, Asset: asset.Spot}, a: asset.Spot, err: subscription.ErrNotSupported},
		{name: "account on futures", s: &subscription.Subscription{Channel: subscription.MyAccountChannel, Asset: asset.Futures, Authenticated: true}, a: asset.Futures, exp: wsChannelUser},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			qualified, err := qualifyChannel(tc.s, tc.a)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "qualifyChannel should error for %s on %s", tc.s.Channel, tc.a)
				assert.Emptyf(t, qualified, "qualifyChannel should return no channel with an error for %s on %s", tc.s.Channel, tc.a)
				return
			}
			require.NoErrorf(t, err, "qualifyChannel must not error for %s on %s", tc.s.Channel, tc.a)
			assert.Equalf(t, tc.exp, qualified, "qualifyChannel should qualify %s on %s", tc.s.Channel, tc.a)
		})
	}
}

func TestUnstreamedChannel(t *testing.T) {
	t.Parallel()
	unstreamed := errors.New("not streamed")
	for a, exp := range map[asset.Item]error{asset.All: nil, asset.Spot: unstreamed, asset.Empty: unstreamed} {
		t.Run(subtestName(a.String()), func(t *testing.T) {
			t.Parallel()
			channel, err := unstreamedChannel(&subscription.Subscription{Asset: a}, unstreamed)
			assert.ErrorIs(t, err, exp, "unstreamedChannel should return the error it is given for any subscription but one to all assets")
			assert.Empty(t, channel, "unstreamedChannel should return no channel")
		})
	}
}

func TestIsDerivativesAsset(t *testing.T) {
	t.Parallel()
	for a, exp := range map[asset.Item]bool{asset.USDCMarginedFutures: true, asset.CoinMarginedFutures: true, asset.Spot: false, asset.Futures: false, asset.Empty: false} {
		t.Run(subtestName(a.String()), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, isDerivativesAsset(a), "isDerivativesAsset should report %s correctly", a)
		})
	}
}

func TestGroupByChannel(t *testing.T) {
	t.Parallel()
	btcTicker := &subscription.Subscription{QualifiedChannel: wsChannelTicker, Pairs: currency.Pairs{currency.NewBTCUSD()}}
	book := &subscription.Subscription{QualifiedChannel: wsChannelLevel2}
	ethTicker := &subscription.Subscription{QualifiedChannel: wsChannelTicker, Pairs: currency.Pairs{testETHUSD}}
	assert.Equal(t, []subscription.List{{btcTicker, ethTicker}, {book}}, groupByChannel(subscription.List{btcTicker, book, ethTicker}), "groupByChannel should group subscriptions by channel in order")
	assert.Empty(t, groupByChannel(nil), "groupByChannel should return nothing for no subscriptions")
}

// advancedTradeVenue mocks Advanced Trade's websocket: it confirms subscribe and unsubscribe requests with the
// connection's subscriptions, streams a USDC alias under its USD product as Coinbase does, refuses an unknown channel
// or a product channel's request without products, and records the requests it receives
type advancedTradeVenue struct {
	mu       sync.Mutex
	requests []WebsocketWireRequest
	// refuse holds channels the venue refuses, with its refusal
	refuse map[string]string
	// ignore holds products the venue leaves out of its subscriptions, as it does an unknown product
	ignore map[string]bool
	// skip is how many sequence numbers the venue skips before its next message, as if it had sent messages the
	// client dropped
	skip uint64
	// delayOnce holds channels whose next confirmation the venue sends late, by the time held, as it does under load
	delayOnce map[string]time.Duration
	// holdOnce holds channels whose next confirmation the venue sends only once their channel closes
	holdOnce map[string]chan struct{}
	// refuseOnce holds channels whose next request the venue refuses, with its refusal
	refuseOnce map[string]string
	// snapshotOnce holds products whose next level2 subscription the venue answers with their snapshot ahead of its
	// confirmation, as Coinbase does
	snapshotOnce map[string]*WebsocketEnvelope
}

// skipSequence has the venue skip sequence numbers before its next message
func (v *advancedTradeVenue) skipSequence(n uint64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.skip += n
}

// requestsFor returns the requests the mock received for a channel
func (v *advancedTradeVenue) requestsFor(channel string) []WebsocketWireRequest {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(v.requests), func(r WebsocketWireRequest) bool { return r.Channel != channel })
}

// allRequests returns every request the mock received, in order
func (v *advancedTradeVenue) allRequests() []WebsocketWireRequest {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.requests)
}

// advancedTradeVenueRequestLimit is well above the 9 requests the busiest exchange test's mock venue receives in a run
// of the package, and the one request each test double takes in TestWebsocketSendRequest; past it the venue and the
// doubles refuse a request, and timedOutConnection reports itself disconnected, so a loop that sends or checks again
// until refused or disconnected stops there and fails its test rather than running until go test's timeout
const advancedTradeVenueRequestLimit = 100

// useAdvancedTradeVenue points every websocket connection of an exchange at a new server of a mock venue and lifts the
// exchange's rate limits. The test's cleanup checks that the venue received no more requests than its limit, as the
// venue refuses one past it on the server's goroutine, which may run after the test has ended
func useAdvancedTradeVenue(t *testing.T, ex *Exchange, venue *advancedTradeVenue) {
	t.Helper()
	// Registered before the exchange's cleanup, so it runs once the exchange has stopped sending
	t.Cleanup(func() {
		assert.LessOrEqual(t, len(venue.allRequests()), advancedTradeVenueRequestLimit, "the mock venue should receive no more requests than its limit")
	})
	server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, venue.upgrader()))
	// The exchange dials with its own dialer, which reaches a listener but not the in-memory network
	server.Start()
	liftRateLimits(ex)
	require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(server.URL, "http")), "SetAllConnectionURLs must not error")
}

// upgrader returns the handler of a connection to the mock, which keeps each connection's subscriptions; past
// advancedTradeVenueRequestLimit it refuses a request and closes the connection
func (v *advancedTradeVenue) upgrader() func(testing.TB, []byte, *gws.Conn) error {
	var mu sync.Mutex
	state := make(map[*gws.Conn]map[string][]string)
	sequence := make(map[*gws.Conn]uint64)
	return func(_ testing.TB, msg []byte, conn *gws.Conn) error {
		var req WebsocketWireRequest
		if err := json.Unmarshal(msg, &req); err != nil {
			return err
		}
		v.mu.Lock()
		v.requests = append(v.requests, req)
		received := len(v.requests)
		v.mu.Unlock()
		if received > advancedTradeVenueRequestLimit {
			// A client that has gone gets neither the refusal nor the close
			_ = conn.WriteJSON(map[string]string{"type": wsMessageError, "message": errRequestPastLimit.Error()})
			_ = conn.Close()
			return nil
		}
		v.mu.Lock()
		refusal, refused := v.refuse[req.Channel]
		skip := v.skip
		v.skip = 0
		delay := v.delayOnce[req.Channel]
		delete(v.delayOnce, req.Channel)
		hold := v.holdOnce[req.Channel]
		delete(v.holdOnce, req.Channel)
		if refusalOnce, ok := v.refuseOnce[req.Channel]; ok {
			refusal, refused = refusalOnce, true
			delete(v.refuseOnce, req.Channel)
		}
		v.mu.Unlock()
		// A late confirmation holds up the connection's later requests too, as the venue reads them in turn
		time.Sleep(delay)
		if hold != nil {
			<-hold
		}
		mu.Lock()
		defer mu.Unlock()
		subs, ok := state[conn]
		if !ok {
			subs = make(map[string][]string)
			state[conn] = subs
		}
		known := slices.Contains([]string{wsChannelHeartbeats, wsChannelTicker, ChannelTickerBatch, wsChannelCandles, wsChannelMarketTrades, wsChannelLevel2, ChannelStatus, wsChannelUser, ChannelFuturesBalanceSummary}, req.Channel)
		product := req.Channel != wsChannelHeartbeats && req.Channel != wsChannelUser && req.Channel != ChannelFuturesBalanceSummary
		if refused || !known || (product && len(req.ProductIDs) == 0 && req.Type == wsRequestSubscribe) {
			if !refused {
				refusal = "authentication failure"
			}
			return conn.WriteJSON(map[string]string{"type": wsMessageError, "message": refusal})
		}
		var snapshots []*WebsocketEnvelope
		for _, id := range req.ProductIDs {
			if base, ok := strings.CutSuffix(id, "-USDC"); ok && req.Channel != wsChannelUser && base != "USDT" && base != "EURC" {
				id = base + "-USD"
			}
			v.mu.Lock()
			ignored := v.ignore[id]
			if snapshot, ok := v.snapshotOnce[id]; ok && !ignored && req.Channel == wsChannelLevel2 && req.Type == wsRequestSubscribe {
				delete(v.snapshotOnce, id)
				snapshots = append(snapshots, snapshot)
			}
			v.mu.Unlock()
			switch {
			case ignored:
			case req.Type == wsRequestSubscribe && !slices.Contains(subs[req.Channel], id):
				subs[req.Channel] = append(subs[req.Channel], id)
			case req.Type == wsRequestUnsubscribe:
				subs[req.Channel] = slices.DeleteFunc(subs[req.Channel], func(s string) bool { return s == id })
			}
		}
		if !product {
			if req.Type == wsRequestSubscribe {
				subs[req.Channel] = []string{req.Channel}
			} else {
				delete(subs, req.Channel)
			}
		}
		for channel, products := range subs {
			if len(products) == 0 {
				delete(subs, channel)
			}
		}
		events, err := json.Marshal([]WebsocketSubscriptionsEvent{{Subscriptions: subs}})
		if err != nil {
			return err
		}
		sequence[conn] += skip
		for _, snapshot := range snapshots {
			snapshot.Sequence = sequence[conn]
			sequence[conn]++
			frame, err := json.Marshal(snapshot)
			if err != nil {
				return err
			}
			if err := conn.WriteMessage(gws.TextMessage, frame); err != nil {
				return err
			}
		}
		frame, err := json.Marshal(&WebsocketEnvelope{Channel: wsChannelSubscriptions, Sequence: sequence[conn], Events: events})
		sequence[conn]++
		if err != nil {
			return err
		}
		return conn.WriteMessage(gws.TextMessage, frame)
	}
}

// connectAdvancedTradeTestExchange connects a websocket test exchange's Advanced Trade connections to a new mock venue,
// with the subscriptions given; the gateway assets have no pairs, so its connections carry nothing
func connectAdvancedTradeTestExchange(t *testing.T, venue *advancedTradeVenue, subs subscription.List) (*Exchange, error) {
	t.Helper()
	ex := newWebsocketTestExchange(t)
	for _, a := range []asset.Item{asset.USDCMarginedFutures, asset.CoinMarginedFutures} {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, nil, true), "StorePairs must not error for %s", a)
	}
	useAdvancedTradeVenue(t, ex, venue)
	ex.Features.Subscriptions = subs
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	err := ex.Websocket.Connect(t.Context())
	t.Cleanup(func() { stopWebsocketTestExchange(t, ex) })
	return ex, err
}

func TestWebsocketConnect(t *testing.T) {
	t.Parallel()
	t.Run("connects to Advanced Trade", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		if mockTests {
			useAdvancedTradeVenue(t, ex, new(advancedTradeVenue))
		}
		conn, err := ex.Websocket.CreateTestConnection(websocketMarketDataConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		require.NoError(t, ex.wsConnect(t.Context(), conn), "wsConnect must not error")
		assert.True(t, isConnected(conn), "wsConnect should connect the connection")
		assert.NoError(t, conn.Shutdown(), "Shutdown should not error")
	})
	t.Run("waits on the connection limit and forgets closed connections", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		limit, admitted := newCountingRateLimit()
		ex.rateLimits[websocketConnectEPL] = limit
		open := &stateConnection{connected: true}
		ex.wsConnections.get(open)
		ex.wsConnections.get(new(stateConnection))
		conn := new(dialConnection)
		require.NoError(t, ex.wsConnect(t.Context(), conn), "wsConnect must not error")
		assert.Equal(t, 1, admitted(), "wsConnect should wait on the connection limit once")
		assert.Equal(t, 1, conn.dials, "wsConnect should dial the connection once")
		assert.Len(t, ex.wsConnections.states, 1, "wsConnect should forget the state of closed connections")
		assert.Contains(t, ex.wsConnections.states, websocket.Connection(open), "wsConnect should keep the state of an open connection")
	})
	t.Run("does not dial past the connection limit", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		limit, _ := newCountingRateLimit()
		ex.rateLimits[websocketConnectEPL] = limit
		drainRateLimit(t, limit)
		conn := new(dialConnection)
		assert.ErrorIs(t, ex.wsConnect(request.WithDelayNotAllowed(t.Context()), conn), request.ErrDelayNotAllowed, "wsConnect should return the connection limit's refusal")
		assert.Zero(t, conn.dials, "wsConnect should not dial a connection the limit refuses")
	})
	t.Run("returns a failed dial's error", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.wsConnections.get(new(stateConnection))
		refused := &dialConnection{dialErr: errors.New("refused")}
		assert.ErrorIs(t, ex.wsConnect(t.Context(), refused), refused.dialErr, "wsConnect should return the dial's error")
		assert.Empty(t, ex.wsConnections.states, "wsConnect should forget the state of closed connections whether or not it connects")
	})
}

func TestWebsocketSubscribe(t *testing.T) {
	t.Parallel()
	venue := new(advancedTradeVenue)
	ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{
		{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
		{Enabled: true, Asset: asset.All, Channel: subscription.OrderbookChannel},
		{Enabled: true, Asset: asset.All, Channel: subscription.MyAccountChannel, Authenticated: true},
	})
	require.NoError(t, err, "Connect must subscribe to the mock venue")
	assert.Len(t, ex.Websocket.GetSubscriptions(), 6, "every subscription should be recorded")

	requests := venue.allRequests()
	require.NotEmpty(t, requests, "the venue must receive requests")
	assert.Len(t, venue.requestsFor(wsChannelHeartbeats), 2, "each connection should subscribe to its heartbeats")
	for _, r := range venue.requestsFor(wsChannelHeartbeats) {
		assert.Equal(t, wsRequestSubscribe, r.Type, "heartbeats should be subscribed")
	}
	tickers := venue.requestsFor(wsChannelTicker)
	require.Len(t, tickers, 1, "the ticker channel must be subscribed in one request")
	assert.ElementsMatch(t, []string{"BTC-USD", "ETH-USD"}, tickers[0].ProductIDs, "the ticker request should name each product once, the alias streaming as its USD product")
	assert.Empty(t, tickers[0].JWT, "a market data request should carry no JWT")
	books := venue.requestsFor(wsChannelLevel2)
	require.Len(t, books, 1, "the level2 channel must be subscribed in one request")
	assert.ElementsMatch(t, []string{"BTC-USD", "ETH-USD", "BIP-20DEC30-CDE"}, books[0].ProductIDs, "the level2 request should name every asset's products")
	users := venue.requestsFor(wsChannelUser)
	require.Len(t, users, 1, "the user channel must be subscribed once")
	assert.Empty(t, users[0].ProductIDs, "the user channel should be subscribed for all products")
	verifyTestJWT(t, users[0].JWT)

	// Only the user connection's requests carry a JWT
	for connection, authenticated := range map[string]bool{websocketMarketDataConnection: false, websocketUserConnection: true} {
		first := slices.IndexFunc(requests, func(r WebsocketWireRequest) bool { return (r.JWT != "") == authenticated })
		require.NotEqualf(t, -1, first, "the %s connection must send requests", connection)
		assert.Equalf(t, wsChannelHeartbeats, requests[first].Channel, "the %s connection should subscribe to its heartbeats before its channels", connection)
	}

	var bookSubs subscription.List
	for _, s := range ex.Websocket.GetSubscriptions() {
		if s.QualifiedChannel == wsChannelLevel2 && s.Asset == asset.Futures {
			bookSubs = append(bookSubs, s)
		}
	}
	require.Len(t, bookSubs, 1, "the future's book must be subscribed")
	conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
	require.NoError(t, err, "GetConnection must not error")
	require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, bookSubs), "UnsubscribeChannels must not error")
	unsubscribe := venue.requestsFor(wsChannelLevel2)
	require.Len(t, unsubscribe, 2, "the level2 channel must receive the unsubscribe request")
	assert.Equal(t, WebsocketWireRequest{Type: wsRequestUnsubscribe, Channel: wsChannelLevel2, ProductIDs: []string{"BIP-20DEC30-CDE"}}, unsubscribe[1], "the unsubscribe request should name the product")
	assert.Len(t, ex.Websocket.GetSubscriptions(), 5, "the unsubscribed subscription should be removed")

	t.Run("reports refused and unconfirmed subscriptions", func(t *testing.T) {
		t.Parallel()
		venue := &advancedTradeVenue{refuse: map[string]string{ChannelTickerBatch: "rate limit exceeded"}, ignore: map[string]bool{"ETH-USD": true}}
		ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: ChannelTickerBatch},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
		})
		assert.ErrorIs(t, err, errWebsocketRequestRefused, "Connect should report a refused request")
		assert.ErrorIs(t, err, errWebsocketSubscribeUnconfirmed, "Connect should report a product the confirmation leaves out")
		subs := ex.Websocket.GetSubscriptions()
		require.Len(t, subs, 1, "only the confirmed subscription must be recorded")
		assert.Equal(t, currency.Pairs{currency.NewBTCUSD().Format(productIDFormat)}, subs[0].Pairs, "the confirmed product's subscription should be recorded")
	})

	t.Run("a USDC alias named by a subscription to all assets", func(t *testing.T) {
		t.Parallel()
		venue := new(advancedTradeVenue)
		ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{
			{Enabled: true, Asset: asset.All, Channel: subscription.TickerChannel, Pairs: currency.Pairs{testETHUSDC}},
		})
		require.NoError(t, err, "Connect must subscribe the alias for spot, the asset listing it, alone")
		tickers := venue.requestsFor(wsChannelTicker)
		require.Len(t, tickers, 1, "the ticker channel must be subscribed in one request")
		assert.Len(t, tickers[0].ProductIDs, 1, "the ticker request should name the alias's product once")
		ex.Features.Subscriptions = append(ex.Features.Subscriptions, &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: subscription.MyAccountChannel, Authenticated: true})
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
		assert.Len(t, venue.requestsFor(wsChannelUser), 1, "FlushChannels should go on to subscribe the user connection's channel")
	})

	t.Run("a USDC alias named by a subscription to all assets at the connection limit", func(t *testing.T) {
		t.Parallel()
		venue := new(advancedTradeVenue)
		products := make(currency.Pairs, websocketMaxSubscriptionsPerConnection-1)
		for i := range products {
			products[i] = currency.NewPairWithDelimiter("T"+strconv.Itoa(i), "USD", currency.DashDelimiter)
		}
		ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Pairs: products},
			{Enabled: true, Asset: asset.All, Channel: subscription.OrderbookChannel, Pairs: currency.Pairs{testETHUSDC}},
		})
		require.NoError(t, err, "Connect must subscribe the alias's book for spot alone")
		assert.Len(t, venue.requestsFor(wsChannelHeartbeats), 1, "the subscriptions should fill one connection")
		books := venue.requestsFor(wsChannelLevel2)
		require.Len(t, books, 1, "the level2 channel must be subscribed in one request")
		assert.Len(t, books[0].ProductIDs, 1, "the level2 request should name the alias's product once")
		assert.Len(t, ex.Websocket.GetSubscriptions(), websocketMaxSubscriptionsPerConnection, "every subscription should be recorded")
	})

	t.Run("holds the connection's request lock for each request", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := new(payloadConnection)
		checkRequestLocks(t, ex, conn)
		subs := subscription.List{{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}}}
		err := ex.wsSubscribe(t.Context(), conn, subs)
		assert.Equal(t, []string{wsChannelHeartbeats, wsChannelTicker}, conn.channels(), "wsSubscribe should request its heartbeats and then the channel")
		assertRefusals(t, err, wsChannelHeartbeats, subscription.TickerChannel)
	})
}

func TestWebsocketUnsubscribe(t *testing.T) {
	t.Parallel()
	t.Run("unsubscribes from Advanced Trade", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		if mockTests {
			useAdvancedTradeVenue(t, ex, new(advancedTradeVenue))
		}
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Pairs: currency.Pairs{currency.NewBTCUSD()}}}
		t.Cleanup(func() { stopWebsocketTestExchange(t, ex) })
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must subscribe to the ticker")
		conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
		require.NoError(t, err, "GetConnection must not error")
		subs := ex.Websocket.GetSubscriptions()
		require.Len(t, subs, 1, "the ticker must be subscribed")
		require.NoError(t, ex.wsUnsubscribe(t.Context(), conn, subs), "wsUnsubscribe must not error")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "wsUnsubscribe should remove the subscription")
	})
	t.Run("sends one request for each channel and goes on past a refused one", func(t *testing.T) {
		t.Parallel()
		venue := new(advancedTradeVenue)
		ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel},
		})
		require.NoError(t, err, "Connect must subscribe to the mock venue")
		conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
		require.NoError(t, err, "GetConnection must not error")
		var tickers, books subscription.List
		for _, s := range ex.Websocket.GetSubscriptions() {
			if s.QualifiedChannel == wsChannelTicker {
				tickers = append(tickers, s)
			} else {
				books = append(books, s)
			}
		}
		require.Len(t, tickers, 2, "both tickers must be subscribed")
		require.Len(t, books, 2, "both books must be subscribed")
		subscribed := len(venue.allRequests())
		venue.mu.Lock()
		venue.refuseOnce = map[string]string{wsChannelTicker: "temporary failure"}
		venue.mu.Unlock()
		// The channels are mixed, so one request for each must gather its products
		unknown := &subscription.Subscription{Channel: "nonsense", QualifiedChannel: "nonsense"}
		err = ex.wsUnsubscribe(t.Context(), conn, subscription.List{tickers[0], books[0], unknown, tickers[1], books[1]})
		assert.ErrorIs(t, err, errWebsocketRequestRefused, "wsUnsubscribe should report a refused request")
		assert.ErrorIs(t, err, errWebsocketChannelUnknown, "wsUnsubscribe should report a channel Advanced Trade does not stream beside a refused request")
		requests := venue.allRequests()[subscribed:]
		require.Len(t, requests, 2, "wsUnsubscribe must send one request for each channel")
		for i, channel := range []string{wsChannelTicker, wsChannelLevel2} {
			assert.Equalf(t, wsRequestUnsubscribe, requests[i].Type, "wsUnsubscribe should unsubscribe from the %s channel", channel)
			assert.Equal(t, channel, requests[i].Channel, "wsUnsubscribe should request the channels in the order given")
			assert.ElementsMatchf(t, []string{"BTC-USD", "ETH-USD"}, requests[i].ProductIDs, "wsUnsubscribe should name every product of the %s channel", channel)
		}
		assert.ElementsMatch(t, tickers, ex.Websocket.GetSubscriptions(), "wsUnsubscribe should remove the subscriptions confirmed and keep those refused")
	})
	t.Run("holds the connection's request lock for each request", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := new(payloadConnection)
		checkRequestLocks(t, ex, conn)
		subs := subscription.List{
			{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}},
			{Channel: subscription.OrderbookChannel, QualifiedChannel: wsChannelLevel2, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}},
		}
		err := ex.wsUnsubscribe(t.Context(), conn, subs)
		assert.Equal(t, []string{wsChannelTicker, wsChannelLevel2}, conn.channels(), "wsUnsubscribe should send one request for each channel, in the order given")
		assertRefusals(t, err, subscription.TickerChannel, subscription.OrderbookChannel)
	})
}

func TestWebsocketHandleChannel(t *testing.T) {
	t.Parallel()
	const tickers = `[{"type":"update","tickers":[{"product_id":"BTC-USD","price":"82376.78"}]}]`
	for channel, tc := range map[string]struct {
		events string
		exp    any
	}{
		wsChannelTicker:              {tickers, []ticker.Price{}},
		ChannelTickerBatch:           {tickers, []ticker.Price{}},
		wsChannelCandles:             {`[{"type":"update","candles":[{"product_id":"BTC-USD","start":"1792330500","open":"1","high":"2","low":"1","close":"2","volume":"3"}]}]`, []kline.Item{}},
		wsChannelMarketTrades:        {`[{"type":"update","trades":[{"product_id":"BTC-USD","trade_id":"1","price":"1","size":"1","time":"2026-10-19T01:25:16Z","side":"SELL"}]}]`, []trade.Data{}},
		wsChannelLevel2Data:          {`[{"type":"snapshot","product_id":"BTC-USD","updates":[{"side":"bid","event_time":"2026-10-19T01:25:16Z","price_level":"1","new_quantity":"1"},{"side":"offer","event_time":"2026-10-19T01:25:16Z","price_level":"2","new_quantity":"1"}]}]`, new(orderbook.Depth)},
		ChannelStatus:                {`[{"type":"snapshot","products":[{"product_type":"SPOT","id":"BTC-USD"}]}]`, []WebsocketProductStatus{}},
		wsChannelUser:                {`[{"type":"update","orders":[{"order_id":"1","order_side":"SELL","order_type":"MARKET","status":"FILLED","product_id":"BTC-USD","product_type":"SPOT","time_in_force":"IMMEDIATE_OR_CANCEL"}]}]`, []order.Detail{}},
		ChannelFuturesBalanceSummary: {`[{"type":"snapshot","fcm_balance_summary":{}}]`, new(WebsocketFuturesBalanceSummary)},
		"nonsense":                   {`[]`, websocket.UnhandledMessageWarning{}},
	} {
		t.Run(subtestName(channel), func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			envelope := &WebsocketEnvelope{Channel: channel, Timestamp: time.Now(), Events: json.RawMessage(tc.events)}
			message := []byte(`{"channel":"` + channel + `","events":` + tc.events + `}`)
			require.NoErrorf(t, ex.wsHandleChannel(t.Context(), new(stateConnection), envelope, message), "wsHandleChannel must not error for %s", channel)
			got := relayed[any](ex)
			require.Lenf(t, got, 1, "wsHandleChannel must relay the %s message once", channel)
			assert.IsTypef(t, tc.exp, got[0], "wsHandleChannel should pass the %s message to its channel's handler", channel)
			if warning, ok := got[0].(websocket.UnhandledMessageWarning); ok {
				assert.Equal(t, ex.Name+websocket.UnhandledMessage+string(message), warning.Message, "wsHandleChannel should relay an unknown channel's message whole")
			}
			fillDataHandler(t, ex)
			assert.ErrorContainsf(t, ex.wsHandleChannel(t.Context(), new(stateConnection), envelope, message), "channel buffer is full", "wsHandleChannel should return the %s handler's error", channel)
		})
	}
	const unknownTicker = `[{"tickers":[{"product_id":"NOPE-USD","price":"1"}]}]`
	for channel, tc := range map[string]struct {
		events string
		err    error
	}{
		wsChannelTicker:              {unknownTicker, errWebsocketUnknownProduct},
		ChannelTickerBatch:           {unknownTicker, errWebsocketUnknownProduct},
		wsChannelCandles:             {`[{"candles":[{"product_id":"NOPE-USD","start":"1792330500"}]}]`, errWebsocketUnknownProduct},
		wsChannelMarketTrades:        {`[{"trades":[{"product_id":"NOPE-USD","trade_id":"1","price":"1","size":"1","side":"SELL"}]}]`, errWebsocketUnknownProduct},
		wsChannelLevel2Data:          {`[{"type":"snapshot","product_id":"NOPE-USD"}]`, errWebsocketUnknownProduct},
		wsChannelUser:                {`[{"type":"update","orders":[{"order_id":"1","status":"FILLED","product_type":"UNKNOWN_PRODUCT_TYPE"}]}]`, errUnknownProductType},
		ChannelFuturesBalanceSummary: {`[{"fcm_balance_summary":{"futures_buying_power":"NaN"}}]`, types.ErrNonFiniteNumber},
	} {
		t.Run("returns the cause of a "+channel+" message it cannot read", func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			envelope := &WebsocketEnvelope{Channel: channel, Timestamp: time.Now(), Events: json.RawMessage(tc.events)}
			assert.ErrorIsf(t, ex.wsHandleChannel(t.Context(), new(stateConnection), envelope, nil), tc.err, "wsHandleChannel should return the %s handler's error whole", channel)
			assert.Emptyf(t, relayed[any](ex), "wsHandleChannel should relay nothing of a %s message it cannot read", channel)
		})
	}
	t.Run("passes a confirmation to the request awaiting it", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(websocketMarketDataConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		envelope, confirmation := &WebsocketEnvelope{Channel: wsChannelSubscriptions}, []byte(`{"channel":"subscriptions"}`)
		require.NoError(t, ex.wsHandleChannel(t.Context(), conn, envelope, confirmation), "wsHandleChannel must accept a confirmation no request awaits")
		awaited, err := conn.MatchReturnResponses(t.Context(), wsChannelSubscriptions, 1)
		require.NoError(t, err, "MatchReturnResponses must not error")
		require.NoError(t, ex.wsHandleChannel(t.Context(), conn, envelope, confirmation), "wsHandleChannel must accept a confirmation a request awaits")
		select {
		case matched := <-awaited:
			require.NoError(t, matched.Err, "the request must receive its confirmation")
			assert.Equal(t, [][]byte{confirmation}, matched.Responses, "wsHandleChannel should pass the confirmation on whole")
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the request must receive its confirmation")
		}
		assert.Empty(t, relayed[any](ex), "wsHandleChannel should relay no confirmation")
	})
	t.Run("relays an open order whose size is known", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.orderSizes.set("a", 1, 0)
		require.NoError(t, ex.wsHandleChannel(t.Context(), new(stateConnection), userOrderEnvelope("a", OrderTypeLimit, OrderStatusOpen, "0", "1"), nil), "wsHandleChannel must not error for an open order")
		got := relayed[[]order.Detail](ex)
		require.Len(t, got, 1, "wsHandleChannel must relay the user channel's message once")
		require.Len(t, got[0], 1, "wsHandleChannel must relay the order")
		assert.Equal(t, order.Open, got[0][0].Status, "wsHandleChannel should relay the order as reported")
	})
	t.Run("ignores an update to a book its connection awaits a snapshot of", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(websocketMarketDataConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		// The manager's own connection awaits nothing, so an update handled as its would be refused
		ex.Websocket.Conn, err = ex.Websocket.CreateTestConnection(websocketUserConnection)
		require.NoError(t, err, "CreateTestConnection must not error for another connection")
		book := testBookSubscription(currency.NewBTCUSD())
		require.NoError(t, conn.Subscriptions().Add(book), "Add must not error")
		require.Len(t, ex.wsConnections.get(conn).claimResubscription(subscription.List{book}), 1, "claimResubscription must claim the book")
		envelope := &WebsocketEnvelope{
			Channel:   wsChannelLevel2Data,
			Timestamp: time.Now(),
			Events:    json.RawMessage(`[{"type":"update","product_id":"BTC-USD","updates":[{"side":"bid","price_level":"1","new_quantity":"1"}]}]`),
		}
		assert.NoError(t, ex.wsHandleChannel(t.Context(), conn, envelope, nil), "wsHandleChannel should give the level2 handler the connection the message came on")
	})
	t.Run("ignores a heartbeat", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		require.NoError(t, ex.wsHandleChannel(t.Context(), new(stateConnection), &WebsocketEnvelope{Channel: wsChannelHeartbeats}, nil), "wsHandleChannel must not error for a heartbeat")
		assert.Empty(t, relayed[any](ex), "wsHandleChannel should relay no heartbeat")
	})
}

// rawMessage is a message sent on a connection as it is, with its limit and type
type rawMessage struct {
	epl         request.EndpointLimit
	messageType int
	message     []byte
}

// rawMessageConnection is a connection keeping the raw messages it sends, returning err for each
type rawMessageConnection struct {
	websocket.Connection
	err      error
	messages []rawMessage
}

func (c *rawMessageConnection) SendRawMessage(_ context.Context, epl request.EndpointLimit, messageType int, message []byte) error {
	c.messages = append(c.messages, rawMessage{epl: epl, messageType: messageType, message: message})
	return c.err
}

func TestWebsocketCloseForReconnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		epl    request.EndpointLimit
		reason string
		err    error
	}{
		{name: "a frame an Advanced Trade connection sends", epl: websocketMessageEPL, reason: "request unanswered"},
		{name: "a frame a gateway connection sends", epl: derivativesNonMatchingEPL, reason: "session expired"},
		{name: "a frame the connection cannot send", epl: websocketMessageEPL, reason: "resubscription failed", err: errors.New("refused")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn := &rawMessageConnection{err: tc.err}
			newWebsocketTestExchange(t).wsCloseForReconnection(t.Context(), conn, tc.epl, tc.reason)
			assert.Equal(t, []rawMessage{{epl: tc.epl, messageType: gws.CloseMessage, message: gws.FormatCloseMessage(gws.CloseNormalClosure, tc.reason)}}, conn.messages, "wsCloseForReconnection should send one close frame on the connection's limit, giving its reason")
		})
	}
}

func TestWebsocketRequestTimeoutReconnects(t *testing.T) { //nolint:tparallel // the cases read the one live ex in order
	t.Parallel()
	// The level2 confirmation arrives once the request has timed out, and would be taken for the next request's
	venue := &advancedTradeVenue{delayOnce: map[string]time.Duration{wsChannelLevel2: 3 * time.Second}}
	ex := newWebsocketTestExchange(t)
	exchCfg := *ex.Config
	exchCfg.WebsocketResponseMaxLimit = time.Second
	ex.Websocket = sharedtestvalues.NewTestWebsocket()
	require.NoError(t, ex.setupWebsocket(&exchCfg), "setupWebsocket must not error")
	useAdvancedTradeVenue(t, ex, venue)
	for _, a := range []asset.Item{asset.Futures, asset.USDCMarginedFutures, asset.CoinMarginedFutures} {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, nil, true), "StorePairs must not error for %s", a)
	}
	ex.Features.Subscriptions = subscription.List{
		{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
		{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel},
		{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel},
	}
	err := ex.Websocket.Connect(t.Context())
	t.Cleanup(func() { stopWebsocketTestExchange(t, ex) })
	assert.ErrorIs(t, err, websocket.ErrSignatureTimeout, "Connect should report the request that timed out")
	// The connection is closed, then dialled and subscribed again
	require.Eventually(t, func() bool {
		return len(venue.requestsFor(wsChannelHeartbeats)) >= 2 && len(ex.Websocket.GetSubscriptions()) == 6
	}, 30*time.Second, 10*time.Millisecond, "the websocket must reconnect and subscribe afresh")
	// The cases read the live ex's subscriptions in order, so each also checks that a read keeps nothing from the last
	for _, channel := range []string{wsChannelTicker, wsChannelLevel2, wsChannelMarketTrades} {
		t.Run(subtestName(channel), func(t *testing.T) {
			var held int
			for _, s := range ex.Websocket.GetSubscriptions() {
				if s.QualifiedChannel == channel {
					held++
				}
			}
			// The USDC alias streams as its USD product, so two products are subscribed
			assert.Equalf(t, 2, held, "the websocket should hold the %s subscriptions it streams once it reconnects", channel)
		})
	}
}

// closeCountingConnection counts the close frames sent on a connection
type closeCountingConnection struct {
	websocket.Connection
	closes atomic.Int32
}

// SendRawMessage counts a close frame, then sends the message
func (c *closeCountingConnection) SendRawMessage(ctx context.Context, epl request.EndpointLimit, messageType int, message []byte) error {
	if messageType == gws.CloseMessage {
		c.closes.Add(1)
	}
	return c.Connection.SendRawMessage(ctx, epl, messageType, message)
}

// IsConnected reports whether the connection it wraps is connected
func (c *closeCountingConnection) IsConnected() bool { return isConnected(c.Connection) }

// timedOutConnection is a connection whose requests time out, counting its requests, connection checks, frames and the
// close frames among them; it refuses a request or a frame past the limit, and past the limit of requests or checks
// reports itself disconnected, so a wait on its state ends
type timedOutConnection struct {
	websocket.Connection
	mu        sync.Mutex
	connected bool
	requests  atomic.Int32
	checks    atomic.Int32
	frames    atomic.Int32
	closes    atomic.Int32
}

// IsConnected reports whether the connection is connected, disconnecting it past the limit
func (c *timedOutConnection) IsConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.checks.Add(1) > advancedTradeVenueRequestLimit {
		c.connected = false
	}
	return c.connected
}

// SendMessageReturnResponse times out, or past the limit refuses the request and disconnects
func (c *timedOutConnection) SendMessageReturnResponse(context.Context, request.EndpointLimit, any, any) ([]byte, error) {
	if c.requests.Add(1) > advancedTradeVenueRequestLimit {
		c.mu.Lock()
		c.connected = false
		c.mu.Unlock()
		return nil, errRequestPastLimit
	}
	return nil, websocket.ErrSignatureTimeout
}

// SendRawMessage counts a frame, refusing it past the limit, and a close frame, which leaves the connection's state as it
// was, as sending one leaves a real connection's
func (c *timedOutConnection) SendRawMessage(_ context.Context, _ request.EndpointLimit, messageType int, _ []byte) error {
	if c.frames.Add(1) > advancedTradeVenueRequestLimit {
		return errRequestPastLimit
	}
	if messageType == gws.CloseMessage {
		c.closes.Add(1)
	}
	return nil
}

func TestWebsocketResynchronise(t *testing.T) {
	t.Parallel()
	venue := new(advancedTradeVenue)
	ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{
		{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel},
		{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
	})
	require.NoError(t, err, "Connect must subscribe to the mock venue")
	conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
	require.NoError(t, err, "GetConnection must not error")
	require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
		Exchange: ex.Name, Pair: testFuturesPair, Asset: asset.Futures, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, Asks: orderbook.Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now(),
	}), "LoadSnapshot must not error")

	// The venue has confirmed 3 requests, numbered from 0, so its next message is 3; one that is 4 follows a message
	// the connection dropped, after which the venue goes on from 5
	venue.skipSequence(2)
	err = ex.wsHandleData(t.Context(), conn, []byte(`{"channel":"heartbeats","sequence_num":4,"events":[]}`))
	require.ErrorIs(t, err, errWebsocketSequenceGap, "a dropped message must be reported")
	_, err = ex.Websocket.Orderbook.GetOrderbook(testFuturesPair, asset.Futures)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the connection's books should be invalidated until resubscribing reloads them")
	require.Eventually(t, func() bool { return len(venue.requestsFor(wsChannelLevel2)) == 3 }, 30*time.Second, time.Millisecond, "the books must be unsubscribed and subscribed again")
	books := venue.requestsFor(wsChannelLevel2)
	assert.Equal(t, []string{wsRequestSubscribe, wsRequestUnsubscribe, wsRequestSubscribe}, []string{books[0].Type, books[1].Type, books[2].Type}, "the books should be resubscribed")
	assert.Len(t, venue.requestsFor(wsChannelTicker), 1, "a channel without state should not be resubscribed")
}

func TestWebsocketManageChannel(t *testing.T) {
	t.Parallel()

	t.Run("errors for an unknown channel", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(websocketMarketDataConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		err = ex.wsManageChannel(t.Context(), conn, wsRequestSubscribe, subscription.List{{Channel: "nonsense", QualifiedChannel: "nonsense"}})
		assert.ErrorIs(t, err, errWebsocketChannelUnknown, "wsManageChannel should error for a channel Advanced Trade does not stream")
	})

	t.Run("reports an unsubscribe the reply does not confirm", func(t *testing.T) {
		t.Parallel()
		venue := new(advancedTradeVenue)
		ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}})
		require.NoError(t, err, "Connect must subscribe to the mock venue")
		conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
		require.NoError(t, err, "GetConnection must not error")
		var tickers subscription.List
		for _, s := range ex.Websocket.GetSubscriptions() {
			if s.QualifiedChannel == wsChannelTicker {
				tickers = append(tickers, s)
			}
		}
		require.NotEmpty(t, tickers, "the ticker channel must be subscribed")
		// The venue's reply to the unsubscribe goes on listing BTC-USD
		venue.mu.Lock()
		venue.ignore = map[string]bool{"BTC-USD": true}
		venue.mu.Unlock()
		err = ex.wsManageChannel(t.Context(), conn, wsRequestUnsubscribe, tickers)
		assert.ErrorIs(t, err, errWebsocketUnsubscribeUnconfirmed, "wsManageChannel should report an unsubscribe the reply does not confirm")
		var remaining currency.Pairs
		for _, s := range ex.Websocket.GetSubscriptions() {
			if s.QualifiedChannel == wsChannelTicker {
				remaining = append(remaining, s.Pairs...)
			}
		}
		assert.Equal(t, currency.Pairs{currency.NewBTCUSD().Format(productIDFormat)}, remaining, "wsManageChannel should keep the subscription the reply still lists and remove the others")
	})
}

func TestConfirmationLists(t *testing.T) { //nolint:tparallel // the cases share ex and confirmation in order
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	confirmation := &WebsocketSubscriptionsEvent{Subscriptions: map[string][]string{wsChannelTicker: {"ETH-USD", "TGBP-USDC"}, wsChannelUser: {wsChannelUser}}}
	// The cases share ex and confirmation in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		s   *subscription.Subscription
		exp bool
	}{
		{&subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{testETHUSDC.Format(currency.PairFormat{Uppercase: true, Delimiter: "-"})}}, true},
		{&subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter("TGBP", "USDC", "-")}}, true},
		{&subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{currency.NewPairWithDelimiter("BTC", "USD", "-")}}, false},
	} {
		t.Run(tc.s.Pairs[0].String(), func(t *testing.T) {
			assert.Equalf(t, tc.exp, ex.confirmationLists(confirmation, wsChannelTicker, tc.s), "confirmationLists should report %s correctly", tc.s.Pairs)
		})
	}
	assert.True(t, ex.confirmationLists(confirmation, wsChannelUser, &subscription.Subscription{}), "confirmationLists should report an account channel by name")
	assert.False(t, ex.confirmationLists(confirmation, ChannelFuturesBalanceSummary, &subscription.Subscription{}), "confirmationLists should report an account channel left out")
}

func TestWebsocketSendRequest(t *testing.T) {
	t.Parallel()

	t.Run("errors without credentials or a connection", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.SetCredentials(nil)
		conn, err := ex.Websocket.CreateTestConnection(websocketUserConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		_, err = ex.wsSendRequest(t.Context(), conn, wsRequestSubscribe, wsChannelUser, nil, true)
		assert.Error(t, err, "wsSendRequest should error without credentials for an authenticated request")
		_, err = ex.wsSendRequest(t.Context(), conn, wsRequestSubscribe, wsChannelHeartbeats, nil, false)
		assert.Error(t, err, "wsSendRequest should error on a connection that is not connected")
	})

	t.Run("reports send failures and unusable replies", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		failure := errors.New("send failure")
		failing := &errorConnection{err: failure}
		_, err := ex.wsSendRequest(t.Context(), failing, wsRequestSubscribe, wsChannelHeartbeats, nil, false)
		assert.ErrorIs(t, err, failure, "wsSendRequest should return the send failure")
		assert.Equal(t, int32(1), failing.requests.Load(), "wsSendRequest should send the failing request once")
		answering := make([]*responseConnection, 0, 5)
		// The cases share ex in order, so each also checks that a request keeps nothing from the last
		for response, exp := range map[string]error{
			`[`: nil,
			`{"channel":"subscriptions","events":{}}`: nil,
			`{"channel":"subscriptions","events":[]}`: common.ErrNoResponse,
			`null`:                              common.ErrNoResponse,
			`{"type":"error","message":"nope"}`: errWebsocketRequestRefused,
		} {
			t.Run(subtestName(response), func(t *testing.T) {
				conn := &responseConnection{response: []byte(response)}
				answering = append(answering, conn)
				_, err := ex.wsSendRequest(t.Context(), conn, wsRequestSubscribe, wsChannelHeartbeats, nil, false)
				if exp == nil {
					assert.Errorf(t, err, "wsSendRequest should error for %s", response)
				} else {
					assert.ErrorIsf(t, err, exp, "wsSendRequest should error for %s", response)
				}
				assert.Equalf(t, int32(1), conn.requests.Load(), "wsSendRequest should send the request once for %s", response)
			})
		}
		assert.Equal(t, int32(1), failing.requests.Load(), "a later request should not send on the failing connection")
		for _, conn := range answering {
			assert.Equalf(t, int32(1), conn.requests.Load(), "a later request should not send on the connection answering %s", conn.response)
		}
	})

	t.Run("reconnects when its context ends before the reply", func(t *testing.T) {
		t.Parallel()
		// connected subscribes a websocket to a mock venue that holds the level2 confirmation until confirm closes, so the
		// confirmation can only come once its caller has stopped waiting
		connected := func(t *testing.T) (ex *Exchange, conn websocket.Connection, venue *advancedTradeVenue, confirm chan struct{}) {
			t.Helper()
			venue = new(advancedTradeVenue)
			ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}})
			require.NoError(t, err, "Connect must subscribe to the mock venue")
			conn, err = ex.Websocket.GetConnection(websocketMarketDataConnection)
			require.NoError(t, err, "GetConnection must not error")
			confirm = make(chan struct{})
			venue.mu.Lock()
			venue.holdOnce = map[string]chan struct{}{wsChannelLevel2: confirm}
			venue.mu.Unlock()
			return ex, conn, venue, confirm
		}
		// The connection is closed, then dialled and subscribed again, rather than reused for the next request
		reconnects := func(t *testing.T, ex *Exchange, venue *advancedTradeVenue) {
			t.Helper()
			require.Eventually(t, func() bool {
				return len(venue.requestsFor(wsChannelHeartbeats)) >= 2 && len(ex.Websocket.GetSubscriptions()) == 2
			}, 30*time.Second, 10*time.Millisecond, "the websocket must reconnect and subscribe afresh")
		}

		t.Run("cancelled once the venue has the request", func(t *testing.T) {
			t.Parallel()
			ex, conn, venue, confirm := connected(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go func() {
				defer cancel()
				// A request that never arrives is cancelled after the bound, for the checks below to fail
				bound := time.Now().Add(30 * time.Second)
				for len(venue.requestsFor(wsChannelLevel2)) == 0 && time.Now().Before(bound) {
					time.Sleep(time.Millisecond)
				}
			}()
			_, err := ex.wsSendRequest(ctx, conn, wsRequestSubscribe, wsChannelLevel2, []string{"BTC-USD"}, false)
			close(confirm)
			require.ErrorIs(t, err, context.Canceled, "wsSendRequest must return its context's error")
			require.Len(t, venue.requestsFor(wsChannelLevel2), 1, "the venue must receive the level2 request")
			reconnects(t, ex, venue)
		})

		t.Run("past its deadline", func(t *testing.T) {
			t.Parallel()
			ex, conn, venue, confirm := connected(t)
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			_, err := ex.wsSendRequest(ctx, conn, wsRequestSubscribe, wsChannelLevel2, []string{"BTC-USD"}, false)
			ended := ctx.Err()
			close(confirm)
			require.ErrorIs(t, err, context.DeadlineExceeded, "wsSendRequest must return its context's error")
			if len(venue.requestsFor(wsChannelLevel2)) == 0 {
				// A test held up past the deadline before the request went out leaves no reply to come late, while a request
				// refused before its deadline has passed is a fault
				require.ErrorIs(t, ended, context.DeadlineExceeded, "wsSendRequest must send a request whose deadline has not passed")
				t.Skip("the deadline passed before the request was sent")
			}
			reconnects(t, ex, venue)
		})
	})

	t.Run("sends nothing once its context is cancelled", func(t *testing.T) {
		t.Parallel()
		venue := new(advancedTradeVenue)
		ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}})
		require.NoError(t, err, "Connect must subscribe to the mock venue")
		conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
		require.NoError(t, err, "GetConnection must not error")
		counting := &closeCountingConnection{Connection: conn}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = ex.wsSendRequest(ctx, counting, wsRequestSubscribe, wsChannelLevel2, []string{"BTC-USD"}, false)
		require.ErrorIs(t, err, context.Canceled, "wsSendRequest must return its context's error")
		// A request never sent has no reply to arrive late, so the connection stays up
		assert.Empty(t, venue.requestsFor(wsChannelLevel2), "wsSendRequest should not send a request its caller stopped waiting for")
		assert.Zero(t, counting.closes.Load(), "wsSendRequest should not close the connection for a request it did not send")
	})

	t.Run("closes a connection still up on timeout", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conns := make(map[bool]*timedOutConnection, 2)
		ended := make(map[bool][4]int32, 2)
		// The cases share ex in order, so each also checks that a request keeps nothing from the last
		for _, connected := range []bool{true, false} {
			t.Run("connected "+strconv.FormatBool(connected), func(t *testing.T) {
				conn := &timedOutConnection{connected: connected}
				conns[connected] = conn
				_, err := ex.wsSendRequest(t.Context(), conn, wsRequestSubscribe, wsChannelHeartbeats, nil, false)
				require.ErrorIsf(t, err, websocket.ErrSignatureTimeout, "wsSendRequest must return the timeout on a connection connected %t", connected)
				assert.Equalf(t, int32(1), conn.requests.Load(), "wsSendRequest should send the request once on a connection connected %t", connected)
				assert.LessOrEqualf(t, conn.checks.Load(), int32(advancedTradeVenueRequestLimit), "wsSendRequest should not check the connection past the limit, connected %t", connected)
				// A connection already down, such as one shut down while the request waited, has nothing to close
				exp := int32(0)
				if connected {
					exp = 1
				}
				assert.Equalf(t, exp, conn.closes.Load(), "wsSendRequest should close the connection only while it is up, connected %t", connected)
				assert.Equalf(t, exp, conn.frames.Load(), "wsSendRequest should send no frame but the close, connected %t", connected)
				ended[connected] = [4]int32{conn.requests.Load(), conn.checks.Load(), conn.frames.Load(), conn.closes.Load()}
			})
		}
		for connected, exp := range ended {
			conn := conns[connected]
			assert.Equalf(t, exp, [4]int32{conn.requests.Load(), conn.checks.Load(), conn.frames.Load(), conn.closes.Load()}, "a later request should leave the connection connected %t alone", connected)
		}
	})
}

func TestAdvancedTradeVenueRequestLimit(t *testing.T) {
	t.Parallel()
	req := &WebsocketWireRequest{Type: wsRequestSubscribe, Channel: wsChannelHeartbeats}

	t.Run("advancedTradeVenue", func(t *testing.T) {
		t.Parallel()
		venue := new(advancedTradeVenue)
		handler := venue.upgrader()
		handled := make(chan error, advancedTradeVenueRequestLimit+2)
		server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, msg []byte, conn *gws.Conn) error {
			handled <- handler(t, msg, conn)
			return nil
		}))
		dialer.HandshakeTimeout = 30 * time.Second
		// The limit counts the requests of all the venue's connections, so the requests alternate between two
		conns := make([]*gws.Conn, 2)
		for i := range conns {
			conn, resp, err := dialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			require.NoError(t, err, "DialContext must not error")
			require.NoError(t, resp.Body.Close(), "closing the handshake response's body must not error")
			t.Cleanup(func() { _ = conn.Close() })
			conns[i] = conn
		}
		// reply sends a request on a connection and returns the venue's reply once it has taken the handler's result, so a
		// request on the other connection cannot take it
		reply := func(t *testing.T, conn *gws.Conn) []byte {
			t.Helper()
			require.NoError(t, conn.SetWriteDeadline(time.Now().Add(30*time.Second)), "SetWriteDeadline must not error")
			require.NoError(t, conn.WriteJSON(req), "WriteJSON must not error")
			require.NoError(t, conn.SetReadDeadline(time.Now().Add(30*time.Second)), "SetReadDeadline must not error")
			_, frame, err := conn.ReadMessage()
			require.NoError(t, err, "ReadMessage must not error")
			select {
			case err := <-handled:
				require.NoError(t, err, "the venue must handle the request")
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the venue must finish handling the request")
			}
			return frame
		}
		// The limit is spelt out, so a limit changed in the venue fails here
		for n := 1; n <= 100; n++ {
			frame := reply(t, conns[n%2])
			var envelope *WebsocketEnvelope
			require.NoErrorf(t, json.Unmarshal(frame, &envelope), "request %d's reply must decode", n)
			require.NotNilf(t, envelope, "request %d's reply must not be null", n)
			require.Equalf(t, wsChannelSubscriptions, envelope.Channel, "request %d's reply must be on the subscriptions channel", n)
			var confirmation *WebsocketSubscriptionsResponse
			require.NoErrorf(t, json.Unmarshal(frame, &confirmation), "request %d's reply must decode", n)
			require.NotNilf(t, confirmation, "request %d's reply must not be null", n)
			require.NotEqualf(t, wsMessageError, confirmation.Type, "request %d, within the limit, must not be refused", n)
			require.Lenf(t, confirmation.Events, 1, "request %d's reply must carry one subscriptions event", n)
			require.Equalf(t, []string{wsChannelHeartbeats}, confirmation.Events[0].Subscriptions[wsChannelHeartbeats], "request %d, within the limit, must be confirmed", n)
		}
		var refusal *WebsocketEnvelope
		require.NoError(t, json.Unmarshal(reply(t, conns[1]), &refusal), "the refusal must decode")
		require.NotNil(t, refusal, "the refusal must not be null")
		assert.Equal(t, wsMessageError, refusal.Type, "a request past the limit should be refused")
		require.NoError(t, conns[1].SetReadDeadline(time.Now().Add(30*time.Second)), "SetReadDeadline must not error")
		_, _, err := conns[1].ReadMessage()
		var closeErr *gws.CloseError
		assert.ErrorAs(t, err, &closeErr, "a request past the limit should close the connection")
		assert.Len(t, venue.allRequests(), 101, "the venue should record each request")
	})

	t.Run("timedOutConnection", func(t *testing.T) {
		t.Parallel()
		conn := &timedOutConnection{connected: true}
		for n := 1; n <= 100; n++ {
			_, err := conn.SendMessageReturnResponse(t.Context(), websocketMessageEPL, wsChannelSubscriptions, req)
			require.ErrorIsf(t, err, websocket.ErrSignatureTimeout, "request %d, within the limit, must time out", n)
		}
		require.True(t, conn.IsConnected(), "the connection must stay connected up to its limit")
		_, err := conn.SendMessageReturnResponse(t.Context(), websocketMessageEPL, wsChannelSubscriptions, req)
		assert.ErrorIs(t, err, errRequestPastLimit, "a request past the limit should be refused")
		assert.False(t, conn.IsConnected(), "a request past the limit should disconnect the connection")

		closing := &timedOutConnection{connected: true}
		require.NoError(t, closing.SendRawMessage(t.Context(), websocketMessageEPL, gws.CloseMessage, nil), "SendRawMessage must accept the close frame")
		assert.Equal(t, int32(1), closing.closes.Load(), "the close frame should be counted")
		// The limit is spelt out here too, and the close frame above leaves the connection up
		for n := 1; n <= 100; n++ {
			require.Truef(t, closing.IsConnected(), "check %d, within the limit, must find the connection connected", n)
		}
		assert.False(t, closing.IsConnected(), "a check past the limit should find the connection disconnected")
	})

	t.Run("timedOutConnection frames", func(t *testing.T) {
		t.Parallel()
		// The limit counts frames of every type, so one sequence alternates pings and close frames
		for _, tc := range []struct {
			name        string
			messageType func(n int) int
			closes      int32
		}{
			{name: "close frames", messageType: func(int) int { return gws.CloseMessage }, closes: 100},
			{name: "pings and close frames alternating", messageType: func(n int) int {
				if n%2 == 0 {
					return gws.CloseMessage
				}
				return gws.PingMessage
			}, closes: 50},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				conn := &timedOutConnection{connected: true}
				for n := 1; n <= 100; n++ {
					require.NoErrorf(t, conn.SendRawMessage(t.Context(), websocketMessageEPL, tc.messageType(n), nil), "frame %d, within the limit, must be accepted", n)
				}
				assert.ErrorIs(t, conn.SendRawMessage(t.Context(), websocketMessageEPL, gws.CloseMessage, nil), errRequestPastLimit, "a close frame past the limit should be refused")
				assert.ErrorIs(t, conn.SendRawMessage(t.Context(), websocketMessageEPL, gws.PingMessage, nil), errRequestPastLimit, "a ping past the limit should be refused")
				assert.Equal(t, tc.closes, conn.closes.Load(), "only the close frames within the limit should be counted")
				assert.True(t, conn.IsConnected(), "frames past the limit should leave the connection connected")
			})
		}
	})

	failure := errors.New("send failure")
	for _, tc := range []struct {
		name   string
		conn   websocket.Connection
		answer func(*testing.T, []byte, error)
	}{
		{
			name: "errorConnection",
			conn: &errorConnection{err: failure},
			answer: func(t *testing.T, _ []byte, err error) {
				t.Helper()
				require.ErrorIs(t, err, failure, "a request within the limit must fail with the connection's error")
			},
		},
		{
			name: "responseConnection",
			conn: &responseConnection{response: []byte(`{"type":"error","message":"nope"}`)},
			answer: func(t *testing.T, resp []byte, err error) {
				t.Helper()
				require.NoError(t, err, "a request within the limit must not error")
				require.JSONEq(t, `{"type":"error","message":"nope"}`, string(resp), "a request within the limit must be answered")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for range 100 {
				resp, err := tc.conn.SendMessageReturnResponse(t.Context(), websocketMessageEPL, wsChannelSubscriptions, req)
				tc.answer(t, resp, err)
			}
			_, err := tc.conn.SendMessageReturnResponse(t.Context(), websocketMessageEPL, wsChannelSubscriptions, req)
			assert.ErrorIs(t, err, errRequestPastLimit, "a request past the limit should be refused")
		})
	}
}

func TestAdvancedTradeChannelOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		s       *subscription.Subscription
		ok      bool
		account bool
	}{
		{&subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: wsChannelTicker, Asset: asset.Spot}, true, false},
		{&subscription.Subscription{Channel: subscription.MyAccountChannel, QualifiedChannel: wsChannelUser}, true, true},
		{&subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: "ticker.BTC-PERPETUAL.100ms", Asset: asset.CoinMarginedFutures}, false, false},
		{&subscription.Subscription{Channel: ChannelDerivativesPlatformState, QualifiedChannel: ChannelDerivativesPlatformState}, false, false},
	} {
		t.Run(subtestName(tc.s.QualifiedChannel), func(t *testing.T) {
			t.Parallel()
			ch, ok := advancedTradeChannelOf(tc.s)
			assert.Equalf(t, tc.ok, ok, "advancedTradeChannelOf should report %s correctly", tc.s.QualifiedChannel)
			assert.Equalf(t, tc.account, ch.account, "advancedTradeChannelOf should report whether %s is an account channel", tc.s.QualifiedChannel)
		})
	}
}

// errorConnection is a connection returning its error to each request within the limit, counting them
type errorConnection struct {
	websocket.Connection
	err      error
	requests atomic.Int32
}

// SendMessageReturnResponse returns the connection's error, or past the limit refuses the request
func (c *errorConnection) SendMessageReturnResponse(context.Context, request.EndpointLimit, any, any) ([]byte, error) {
	if c.requests.Add(1) > advancedTradeVenueRequestLimit {
		return nil, errRequestPastLimit
	}
	return nil, c.err
}

// responseConnection is a connection answering each request within the limit with one response, counting them
type responseConnection struct {
	websocket.Connection
	response []byte
	requests atomic.Int32
}

// SendMessageReturnResponse answers with the connection's response, or past the limit refuses the request
func (c *responseConnection) SendMessageReturnResponse(context.Context, request.EndpointLimit, any, any) ([]byte, error) {
	if c.requests.Add(1) > advancedTradeVenueRequestLimit {
		return nil, errRequestPastLimit
	}
	return c.response, nil
}

func TestTypesBooleanPostOnly(t *testing.T) {
	t.Parallel()
	var o WebsocketUserOrder
	require.NoError(t, json.Unmarshal([]byte(`{"post_only":"true"}`), &o), "a post only flag must decode")
	assert.Equal(t, types.Boolean(true), o.PostOnly, "a post only flag sent as a string should decode")
}

// previousVersionPairs are the spot and futures pairs alone, as the version before Coinbase's migration saved them
const previousVersionPairs = `{"futures":{"assetEnabled":true,"enabled":"BIP-20DEC30-CDE","available":"BIP-20DEC30-CDE,BIT-30OCT26-CDE"},` +
	`"spot":{"assetEnabled":true,"enabled":"BTC-USD","available":"BTC-USD,ETH-USD"}}`

// previousVersionConfig returns Coinbase's configuration as the config loader upgrades the test config saved by the
// version before Coinbase's migration, with Coinbase's subscriptions and pairs replaced. That version saved the pairs
// in the global format, so Setup must give each asset its own, such as USDC-margined futures' underscore delimiter
func previousVersionConfig(t *testing.T, subscriptions, pairs string) *config.Exchange {
	t.Helper()
	saved := configversion.SavedConfig(t, configversion.Number(t, new(migration.Version))-1)
	coinbase := -1
	var i int
	_, err := jsonparser.ArrayEach(saved, func(exch []byte, _ jsonparser.ValueType, _ int, _ error) {
		// The entry GetExchangeConfig returns below
		if name, _ := jsonparser.GetString(exch, "name"); coinbase == -1 && strings.EqualFold(name, "Coinbase") {
			coinbase = i
		}
		i++
	}, "exchanges")
	require.NoError(t, err, "ArrayEach must read the saved exchanges")
	require.NotEqual(t, -1, coinbase, "the saved config must hold Coinbase")
	index := "[" + strconv.Itoa(coinbase) + "]"
	saved, err = jsonparser.Set(saved, []byte(subscriptions), "exchanges", index, "features", "subscriptions")
	require.NoError(t, err, "jsonparser.Set must not error for the subscriptions")
	saved, err = jsonparser.Set(saved, []byte(`{"bypassConfigFormatUpgrades":false,"requestFormat":{"uppercase":true,"delimiter":"-"},`+
		`"configFormat":{"uppercase":true,"delimiter":"-"},"useGlobalFormat":true,"pairs":`+pairs+`}`), "exchanges", index, "currencyPairs")
	require.NoError(t, err, "jsonparser.Set must not error for the pairs")
	// A display format unlike Coinbase's, so that an upgrade taking one for the other cannot pass
	saved, err = jsonparser.Set(saved, []byte(`{"uppercase":false,"delimiter":"/"}`), "currencyConfig", "currencyPairFormat")
	require.NoError(t, err, "jsonparser.Set must not error for the display format")
	latest, err := versions.Manager.Latest()
	require.NoError(t, err, "Latest must not error")
	// The previous version saved its configs indented, and one compacted by hand must upgrade alike
	indented, compact := json.RawMessage(saved), json.RawMessage(bytes.Clone(saved))
	require.NoError(t, indented.Indent(), "Indent must format the previous version's config")
	require.NoError(t, compact.Compact(), "Compact must format the previous version's config")
	loaded := make([]*config.Exchange, 0, 2)
	for _, doc := range []json.RawMessage{indented, compact} {
		path := filepath.Join(t.TempDir(), "config.json")
		require.NoError(t, os.WriteFile(path, doc, 0o600), "WriteFile must save the previous version's config")
		var cfg config.Config
		require.NoError(t, cfg.ReadConfigFromFile(path, true), "ReadConfigFromFile must upgrade the previous version's config")
		assert.Equal(t, int(latest), cfg.Version, "ReadConfigFromFile should upgrade the config to the latest version")
		exchCfg, err := cfg.GetExchangeConfig("Coinbase")
		require.NoError(t, err, "GetExchangeConfig must not error")
		loaded = append(loaded, exchCfg)
	}
	require.Equal(t, loaded[0], loaded[1], "the indented and compact configs must upgrade alike")
	return loaded[0]
}

func TestSetupFromPreviousVersionConfig(t *testing.T) {
	t.Parallel()
	// A configuration the previous version saved: its default subscriptions, and spot and futures pairs alone, in the
	// global format
	exchCfg := previousVersionConfig(t, `[{"enabled":true,"channel":"heartbeat"},{"enabled":true,"channel":"status","asset":"all"},`+
		`{"enabled":true,"channel":"ticker","asset":"spot"},{"enabled":true,"channel":"candles","asset":"spot"},`+
		`{"enabled":true,"channel":"allTrades","asset":"spot"},{"enabled":true,"channel":"orderbook","asset":"spot"},`+
		`{"enabled":true,"channel":"myAccount","asset":"all","authenticated":true},{"enabled":true,"channel":"ticker_batch","asset":"spot"}]`, previousVersionPairs)
	testsubs.EqualLists(t, defaultSubscriptions.Clone(), exchCfg.Features.Subscriptions.Clone())

	ex := new(Exchange)
	ex.SetDefaults()
	ex.Websocket = sharedtestvalues.NewTestWebsocket()
	ex.Accounts = accounts.MustNewAccounts(ex)
	require.NoError(t, ex.Setup(exchCfg), "Setup must not error for the upgraded configuration")
	ex.Name = t.Name()
	// The cases share ex, whose pairs the statements after the loop store, so they run in order before them
	for a, exp := range map[asset.Item]string{asset.Spot: "-", asset.Futures: "-", asset.USDCMarginedFutures: "_", asset.CoinMarginedFutures: "-"} {
		t.Run(a.String()+" pair format", func(t *testing.T) {
			f, err := ex.GetPairFormat(a, true)
			require.NoErrorf(t, err, "GetPairFormat must not error for %s", a)
			assert.Equalf(t, exp, f.Delimiter, "Setup should give %s's requests their own delimiter in place of the saved global format", a)
		})
	}
	enabled, err := ex.GetEnabledPairs(asset.Futures)
	require.NoError(t, err, "GetEnabledPairs must not error for futures")
	assert.True(t, enabled.Contains(testFuturesPair, true), "Setup should keep the saved futures pairs")
	for a, pairs := range map[asset.Item]currency.Pairs{asset.USDCMarginedFutures: {testUSDCPerpetual}, asset.CoinMarginedFutures: {testCoinPerpetual}} {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, false), "StorePairs must not error for available %s pairs", a)
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, pairs, true), "StorePairs must not error for enabled %s pairs", a)
	}
	marketData, err := ex.generateMarketDataSubscriptions(t.Context())
	require.NoError(t, err, "generateMarketDataSubscriptions must not error for the upgraded configuration")
	streams, err := ex.generateDerivativesStreamsSubscriptions(t.Context())
	require.NoError(t, err, "generateDerivativesStreamsSubscriptions must not error for the upgraded configuration")
	subs := slices.Concat(marketData, streams)
	for _, a := range []asset.Item{asset.Spot, asset.Futures, asset.USDCMarginedFutures, asset.CoinMarginedFutures} {
		t.Run(a.String()+" channels", func(t *testing.T) {
			t.Parallel()
			for _, channel := range []string{subscription.TickerChannel, subscription.CandlesChannel, subscription.AllTradesChannel, subscription.OrderbookChannel} {
				t.Run(subtestName(channel), func(t *testing.T) {
					t.Parallel()
					assert.Truef(t, slices.ContainsFunc(subs, func(s *subscription.Subscription) bool { return s.Channel == channel && s.Asset == a }), "the upgraded configuration should subscribe %s's %s channel", a, channel)
				})
			}
		})
	}
}

func TestSetupFromPreviousVersionCustomisedConfig(t *testing.T) {
	t.Parallel()
	// The previous version's subscriptions with two changes it streamed past: one minute candles, which it requested
	// with no interval, and a ticker without an asset, which it requested for no products, which Coinbase refuses
	exchCfg := previousVersionConfig(t, `[{"enabled":true,"channel":"heartbeat"},{"enabled":true,"channel":"status","asset":"all"},`+
		`{"enabled":true,"channel":"ticker","asset":"spot"},{"enabled":true,"channel":"candles","asset":"spot","interval":"1m"},`+
		`{"enabled":true,"channel":"allTrades","asset":"spot"},{"enabled":true,"channel":"orderbook","asset":"spot"},`+
		`{"enabled":true,"channel":"myAccount","asset":"all","authenticated":true},{"enabled":true,"channel":"ticker_batch","asset":"spot"},`+
		`{"enabled":true,"channel":"ticker"}]`, previousVersionPairs)
	ex := new(Exchange)
	ex.SetDefaults()
	ex.Websocket = sharedtestvalues.NewTestWebsocket()
	ex.Accounts = accounts.MustNewAccounts(ex)
	require.NoError(t, ex.Setup(exchCfg), "Setup must not error for the upgraded configuration")
	ex.Name = t.Name()
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	marketData, err := ex.generateMarketDataSubscriptions(t.Context())
	require.NoError(t, err, "generateMarketDataSubscriptions must not error for the upgraded customised configuration")
	user, err := ex.generateUserSubscriptions(t.Context())
	require.NoError(t, err, "generateUserSubscriptions must not error for the upgraded customised configuration")
	assert.True(t, slices.ContainsFunc(user, func(s *subscription.Subscription) bool { return s.Channel == subscription.MyAccountChannel }), "the upgraded configuration should subscribe the account channel")
	for _, s := range marketData {
		if s.Channel == subscription.CandlesChannel {
			assert.Equal(t, kline.FiveMin, s.Interval, "the upgraded configuration should subscribe five minute candles")
		}
	}
	for _, channel := range []string{subscription.TickerChannel, subscription.CandlesChannel, subscription.AllTradesChannel, subscription.OrderbookChannel, ChannelStatus} {
		t.Run(subtestName(channel), func(t *testing.T) {
			t.Parallel()
			assert.Truef(t, slices.ContainsFunc(marketData, func(s *subscription.Subscription) bool { return s.Channel == channel && s.Asset == asset.Spot }), "the upgraded configuration should subscribe spot's %s channel", channel)
		})
	}

	t.Run("a product channel with pairs and no asset", func(t *testing.T) {
		t.Parallel()
		// The previous version requested candles without an asset for their pairs, whatever their asset, so the upgrade
		// moves them to the assets whose available pairs hold them, and leaves a pair neither holds disabled
		exchCfg := previousVersionConfig(t, `[{"enabled":true,"channel":"ticker","asset":"spot"},`+
			`{"enabled":true,"channel":"candles","pairs":"BTC-USD,BIT-30OCT26-CDE,DOGE-EUR"}]`,
			`{"futures":{"assetEnabled":true,"enabled":"BIP-20DEC30-CDE,BIT-30OCT26-CDE","available":"BIP-20DEC30-CDE,BIT-30OCT26-CDE"},`+
				`"spot":{"assetEnabled":true,"enabled":"BTC-USD","available":"BTC-USD,ETH-USD"}}`)
		ex := new(Exchange)
		ex.SetDefaults()
		ex.Websocket = sharedtestvalues.NewTestWebsocket()
		ex.Accounts = accounts.MustNewAccounts(ex)
		require.NoError(t, ex.Setup(exchCfg), "Setup must not error for the upgraded configuration")
		ex.Name = t.Name()
		marketData, err := ex.generateMarketDataSubscriptions(t.Context())
		require.NoError(t, err, "generateMarketDataSubscriptions must not error for the upgraded configuration")
		var candles []string
		for _, s := range marketData {
			if s.Channel == subscription.CandlesChannel {
				candles = append(candles, s.Asset.String()+" "+s.Pairs.Join())
			}
		}
		assert.ElementsMatch(t, []string{"spot BTC-USD", "futures BIT-30OCT26-CDE"}, candles, "the upgraded configuration should generate candles subscriptions for the pairs on their assets")
	})

	t.Run("all-asset entries the gateway refuses", func(t *testing.T) {
		t.Parallel()
		// The previous version streamed an entry on all assets on spot and futures, ignoring its interval and levels, so
		// the upgrade keeps such an entry generating once a gateway pair is enabled, and one the gateway takes streams there
		previous := `[{"enabled":true,"channel":"heartbeat"},{"enabled":true,"channel":"status","asset":"all"},` +
			`{"enabled":true,"channel":"ticker","asset":"spot"},{"enabled":true,"channel":"candles","asset":"spot"},` +
			`{"enabled":true,"channel":"allTrades","asset":"spot"},{"enabled":true,"channel":"orderbook","asset":"spot"},` +
			`{"enabled":true,"channel":"myAccount","asset":"all","authenticated":true},{"enabled":false,"channel":"ticker_batch","asset":"spot"}]`
		spotEntries := map[string]string{
			subscription.TickerChannel:    `{"enabled":true,"channel":"ticker","asset":"spot"}`,
			subscription.CandlesChannel:   `{"enabled":true,"channel":"candles","asset":"spot"}`,
			subscription.AllTradesChannel: `{"enabled":true,"channel":"allTrades","asset":"spot"}`,
			subscription.OrderbookChannel: `{"enabled":true,"channel":"orderbook","asset":"spot"}`,
		}
		withoutGateway := []asset.Item{asset.Spot, asset.Futures}
		withGateway := []asset.Item{asset.Spot, asset.Futures, asset.USDCMarginedFutures}
		for name, tc := range map[string]struct {
			channel, entry string
			assets         []asset.Item
			products       []string
		}{
			"candles without an interval":         {subscription.CandlesChannel, `{"enabled":true,"channel":"candles","asset":"all"}`, withGateway, nil},
			"candles with a zero interval":        {subscription.CandlesChannel, `{"enabled":true,"channel":"candles","asset":"ALL","interval":0}`, withGateway, nil},
			"ticker interval":                     {subscription.TickerChannel, `{"enabled":true,"channel":"ticker","asset":"all","interval":"1m"}`, withoutGateway, nil},
			"trades interval":                     {subscription.AllTradesChannel, `{"enabled":true,"channel":"allTrades","asset":"all","interval":"1m"}`, withoutGateway, nil},
			"order book interval":                 {subscription.OrderbookChannel, `{"enabled":true,"channel":"orderbook","asset":"all","interval":"1m"}`, withoutGateway, nil},
			"order book levels":                   {subscription.OrderbookChannel, `{"enabled":true,"channel":"orderbook","asset":"all","levels":50}`, withoutGateway, nil},
			"order book grouping":                 {subscription.OrderbookChannel, `{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":"3"}}`, withoutGateway, nil},
			"order book levels the gateway takes": {subscription.OrderbookChannel, `{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":5}}`, withGateway, nil},
			"ticker interval the gateway takes":   {subscription.TickerChannel, `{"enabled":true,"channel":"ticker","asset":"all","interval":"1s"}`, withGateway, nil},
			"explicit pairs split by asset": {
				subscription.OrderbookChannel, `{"enabled":true,"channel":"orderbook","asset":"all","levels":50,"pairs":"BIT-30OCT26-CDE,BTC-USD"}`,
				withoutGateway,
				[]string{"spot BTC-USD", "futures BIT-30OCT26-CDE"},
			},
			"a USDC alias's pair": {subscription.TickerChannel, `{"enabled":true,"channel":"ticker","asset":"all","interval":"1m","pairs":"ETH-USDC"}`, []asset.Item{asset.Spot}, []string{"spot ETH-USDC"}},
			"explicit pairs the gateway takes": {
				subscription.TickerChannel, `{"enabled":true,"channel":"ticker","asset":"all","pairs":"ETH-USDC,BIT-30OCT26-CDE"}`,
				withoutGateway,
				[]string{"spot ETH-USDC", "futures BIT-30OCT26-CDE"},
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				entries := strings.Replace(previous, spotEntries[tc.channel], tc.entry, 1)
				require.NotEqual(t, previous, entries, "the entry must replace the spot entry of its channel")
				exchCfg := previousVersionConfig(t, entries, `{"futures":{"assetEnabled":true,"enabled":"BIP-20DEC30-CDE","available":"BIP-20DEC30-CDE,BIT-30OCT26-CDE"},`+
					`"spot":{"assetEnabled":true,"enabled":"BTC-USD","available":"BTC-USD,ETH-USD,ETH-USDC"}}`)
				ex := new(Exchange)
				ex.SetDefaults()
				ex.Websocket = sharedtestvalues.NewTestWebsocket()
				ex.Accounts = accounts.MustNewAccounts(ex)
				require.NoError(t, ex.Setup(exchCfg), "Setup must not error for the upgraded configuration")
				ex.Name = t.Name()
				ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual}, false), "StorePairs must not error for the available perpetual")
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual}, true), "StorePairs must not error for the enabled perpetual")
				var subs subscription.List
				for _, generator := range []struct {
					name     string
					generate func(context.Context) (subscription.List, error)
				}{
					{"market data", ex.generateMarketDataSubscriptions},
					{"user", ex.generateUserSubscriptions},
					{"gateway streams", ex.generateDerivativesStreamsSubscriptions},
					{"gateway private", ex.generateDerivativesPrivateSubscriptions},
				} {
					generated, err := generator.generate(t.Context())
					require.NoErrorf(t, err, "%s generation must not error once a gateway pair is enabled", generator.name)
					subs = append(subs, generated...)
				}
				var assets []asset.Item
				var products []string
				for _, s := range subs {
					if s.Channel != tc.channel {
						continue
					}
					if !slices.Contains(assets, s.Asset) {
						assets = append(assets, s.Asset)
					}
					products = append(products, s.Asset.String()+" "+s.Pairs.Join())
					if tc.channel == subscription.CandlesChannel {
						assert.Equalf(t, kline.FiveMin, s.Interval, "the upgraded configuration should subscribe five minute candles on %s", s.Asset)
					}
				}
				assert.ElementsMatch(t, tc.assets, assets, "the upgraded entry should generate its channel on the assets the gateway's settings allow")
				if tc.products != nil {
					assert.ElementsMatch(t, tc.products, products, "the upgraded entry should generate each explicit pair on the asset listing it")
				}
			})
		}
	})
}

func TestWebsocketResubscribe(t *testing.T) {
	t.Parallel()

	t.Run("holds its claim while it runs", func(t *testing.T) {
		t.Parallel()
		venue := new(advancedTradeVenue)
		ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel}})
		require.NoError(t, err, "Connect must subscribe to the mock venue")
		conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
		require.NoError(t, err, "GetConnection must not error")
		books := ex.Websocket.GetSubscriptions()
		require.Len(t, books, 2, "both books must be subscribed")
		// The venue holds its answer to the resubscription's unsubscribe until the claim is checked, or the test ends
		release := make(chan struct{})
		releaseOnce := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseOnce)
		venue.mu.Lock()
		venue.holdOnce = map[string]chan struct{}{wsChannelLevel2: release}
		venue.mu.Unlock()
		ex.wsResubscribe(t.Context(), conn, books, websocketMessageEPL)
		state := ex.wsConnections.get(conn)
		require.Eventually(t, func() bool { return len(venue.requestsFor(wsChannelLevel2)) == 2 }, 30*time.Second, time.Millisecond, "the books must be unsubscribed")
		assert.True(t, state.isResubscribing(books[0]), "the resubscription should hold its claim while it runs")
		assert.Empty(t, state.claimResubscription(books), "another resubscription should not claim books one holds")
		// An overlapping resubscription leaves the books to the one under way
		ex.wsResubscribe(t.Context(), conn, books, websocketMessageEPL)
		releaseOnce()
		require.Eventually(t, func() bool { return !state.isResubscribing(books[0]) }, 30*time.Second, time.Millisecond, "the resubscription must release its claim once done")
		assert.Len(t, venue.requestsFor(wsChannelLevel2), 3, "the books should be resubscribed once")
		assert.Len(t, venue.requestsFor(wsChannelHeartbeats), 1, "the connection should stay up")
		for _, s := range ex.Websocket.GetSubscriptions() {
			assert.Equalf(t, subscription.SubscribedState, s.State(), "%s should be subscribed once resubscribed", s)
		}
	})

	t.Run("reconnects when it fails", func(t *testing.T) {
		t.Parallel()
		venue := new(advancedTradeVenue)
		ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel},
			{Enabled: true, Asset: asset.All, Channel: subscription.MyAccountChannel, Authenticated: true},
		})
		require.NoError(t, err, "Connect must subscribe to the mock venue")
		conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
		require.NoError(t, err, "GetConnection must not error")
		var books subscription.List
		for _, s := range ex.Websocket.GetSubscriptions() {
			if s.QualifiedChannel == wsChannelLevel2 {
				books = append(books, s)
			}
		}
		require.Len(t, books, 2, "both books must be subscribed")
		heartbeats := len(venue.requestsFor(wsChannelHeartbeats))
		// A refused unsubscribe leaves the books neither resubscribed nor unsubscribed
		venue.mu.Lock()
		venue.refuseOnce = map[string]string{wsChannelLevel2: "temporary failure"}
		venue.mu.Unlock()
		ex.wsResubscribe(t.Context(), conn, books, websocketMessageEPL)
		// The connection is closed, so the manager reconnects and subscribes afresh
		require.Eventually(t, func() bool {
			return len(venue.requestsFor(wsChannelHeartbeats)) > heartbeats && len(ex.Websocket.GetSubscriptions()) == 3
		}, 30*time.Second, time.Millisecond, "the websocket must reconnect and subscribe afresh")
		for _, s := range ex.Websocket.GetSubscriptions() {
			assert.Equalf(t, subscription.SubscribedState, s.State(), "%s should be subscribed once the websocket reconnects", s)
		}
	})
}

func TestWebsocketResubscribeBook(t *testing.T) {
	t.Parallel()

	t.Run("leaves a claimed book to its resubscription", func(t *testing.T) {
		t.Parallel()
		ex, err := connectAdvancedTradeTestExchange(t, new(advancedTradeVenue), subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel}})
		require.NoError(t, err, "Connect must subscribe to the mock venue")
		conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
		require.NoError(t, err, "GetConnection must not error")
		require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
			Exchange: ex.Name, Pair: currency.NewBTCUSD(), Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, Asks: orderbook.Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now(),
		}), "LoadSnapshot must not error")
		// A resubscription claims its books before the manager marks them resubscribing
		state := ex.wsConnections.get(conn)
		claimed := state.claimResubscription(ex.Websocket.GetSubscriptions())
		t.Cleanup(func() { state.releaseResubscription(claimed) })
		assert.True(t, ex.wsResubscribeBook(t.Context(), conn, "BTC-USD"), "wsResubscribeBook should handle an update for a book being resubscribed")
		_, err = ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Spot)
		assert.NoError(t, err, "wsResubscribeBook should leave a claimed book to the resubscription holding it")
	})

	t.Run("a subscription labelled with another asset", func(t *testing.T) {
		t.Parallel()
		venue := new(advancedTradeVenue)
		ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Pairs: currency.Pairs{testFuturesPair}}})
		require.NoError(t, err, "Connect must subscribe to the mock venue")
		conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
		require.NoError(t, err, "GetConnection must not error")
		require.Len(t, venue.requestsFor(wsChannelLevel2), 1, "the book must be subscribed once")
		assert.True(t, ex.wsResubscribeBook(t.Context(), conn, "BIP-20DEC30-CDE"), "wsResubscribeBook should resubscribe the book streaming the product whatever asset labels it")
		require.Eventually(t, func() bool { return len(venue.requestsFor(wsChannelLevel2)) == 3 }, 30*time.Second, time.Millisecond, "the book must be unsubscribed and subscribed again")
	})

	t.Run("only the level2 subscription streaming the product", func(t *testing.T) {
		t.Parallel()
		venue := new(advancedTradeVenue)
		btcEUR := currency.NewPair(currency.BTC, currency.EUR)
		ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{
			{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel, Pairs: currency.Pairs{currency.NewBTCUSD()}},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Pairs: currency.Pairs{btcEUR}},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Pairs: currency.Pairs{testETHUSD}},
		})
		require.NoError(t, err, "Connect must subscribe to the mock venue")
		conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
		require.NoError(t, err, "GetConnection must not error")
		books, tickers := len(venue.requestsFor(wsChannelLevel2)), len(venue.requestsFor(wsChannelTicker))
		assert.False(t, ex.wsResubscribeBook(t.Context(), conn, "ETH-USD"), "wsResubscribeBook should leave a product only a ticker subscription streams")
		assert.False(t, ex.wsResubscribeBook(t.Context(), conn, "BTC-GBP"), "wsResubscribeBook should leave a product no level2 subscription streams")
		assert.True(t, ex.wsResubscribeBook(t.Context(), conn, "BTC-USD"), "wsResubscribeBook should resubscribe the futures-labelled book streaming the spot product")
		require.Eventually(t, func() bool { return len(venue.requestsFor(wsChannelLevel2)) == books+2 }, 30*time.Second, time.Millisecond, "the book must be unsubscribed and subscribed again")
		for _, r := range venue.requestsFor(wsChannelLevel2)[books:] {
			assert.Equalf(t, []string{"BTC-USD"}, r.ProductIDs, "the %s request should name only the product resubscribed", r.Type)
		}
		assert.Len(t, venue.requestsFor(wsChannelTicker), tickers, "wsResubscribeBook should not resubscribe the ticker")
	})

	t.Run("a USDC alias's subscription", func(t *testing.T) {
		t.Parallel()
		venue := new(advancedTradeVenue)
		ex, err := connectAdvancedTradeTestExchange(t, venue, subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Pairs: currency.Pairs{testETHUSDC}}})
		require.NoError(t, err, "Connect must subscribe to the mock venue")
		conn, err := ex.Websocket.GetConnection(websocketMarketDataConnection)
		require.NoError(t, err, "GetConnection must not error")
		require.Len(t, venue.requestsFor(wsChannelLevel2), 1, "the book must be subscribed once")
		assert.True(t, ex.wsResubscribeBook(t.Context(), conn, "ETH-USD"), "wsResubscribeBook should resubscribe an alias's book for the USD product Coinbase streams it as")
		require.Eventually(t, func() bool { return len(venue.requestsFor(wsChannelLevel2)) == 3 }, 30*time.Second, time.Millisecond, "the book must be unsubscribed and subscribed again")
	})
}
