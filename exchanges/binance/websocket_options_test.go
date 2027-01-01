package binance

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func TestGenerateOptionsPublicSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	subs, err := ex.generateOptionsPublicSubscriptions(t.Context())
	require.NoError(t, err, "generateOptionsPublicSubscriptions must not error")
	testsubs.EqualLists(t, subscription.List{
		{Channel: subscription.TickerChannel, Asset: asset.Options, Pairs: currency.Pairs{testOptionsPair}, QualifiedChannel: "btc-261030-85000-c@optionTicker"},
		{Channel: subscription.AllTradesChannel, Asset: asset.Options, Pairs: currency.Pairs{testOptionsPair}, QualifiedChannel: "btc-261030-85000-c@optionTrade"},
		{Channel: subscription.OrderbookChannel, Asset: asset.Options, Pairs: currency.Pairs{testOptionsPair}, Interval: kline.HundredMilliseconds, QualifiedChannel: "btc-261030-85000-c@depth@100ms"},
	}, subs)

	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Options, false), "SetAssetEnabled must not error")
	subs, err = ex.generateOptionsPublicSubscriptions(t.Context())
	require.NoError(t, err, "generating subscriptions for a disabled asset must not error")
	assert.Empty(t, subs, "a disabled asset should generate no subscriptions, so its connection is skipped")
}

func TestGenerateOptionsMarketSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	subs, err := ex.generateOptionsMarketSubscriptions(t.Context())
	require.NoError(t, err, "generateOptionsMarketSubscriptions must not error")
	testsubs.EqualLists(t, subscription.List{
		{Channel: subscription.CandlesChannel, Asset: asset.Options, Pairs: currency.Pairs{testOptionsPair}, Interval: kline.OneMin, QualifiedChannel: "btc-261030-85000-c@kline_1m"},
	}, subs)

	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Options, false), "SetAssetEnabled must not error")
	subs, err = ex.generateOptionsMarketSubscriptions(t.Context())
	require.NoError(t, err, "generating subscriptions for a disabled asset must not error")
	assert.Empty(t, subs, "a disabled asset should generate no subscriptions, so its connection is skipped")

	require.NoError(t, ex.CurrencyPairs.Store(asset.Options, &currency.PairStore{AssetEnabled: true, Available: currency.Pairs{testOptionsPair}, Enabled: currency.Pairs{testOptionsPair}}), "Store must not error")
	_, err = ex.generateOptionsMarketSubscriptions(t.Context())
	assert.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateOptionsMarketSubscriptions should return the error of pairs without a format")
}

func TestGenerateOptionsUserDataSubscriptions(t *testing.T) {
	t.Parallel()
	testUserDataSubscriptionGenerator(t, asset.Options, (*Exchange).generateOptionsUserDataSubscriptions)
}

func TestWebsocketHandleOptionsData(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	useTestOrderbookSync(ex, func(context.Context, currency.Pair, asset.Item) (*orderbook.Book, error) {
		return nil, errTestNoSnapshot
	})
	require.NoError(t, handleFramesWithin(t.Context(), ex.wsHandleOptionsData, fixtureFrames(t, "testdata/wsOptions.jsonl")), "handling the fixture must return")
	exp := []any{
		&OptionsBookTicker{
			EventType: "bookTicker", UpdateID: 42788078076, Symbol: "BTC-261030-85000-C", BestBidPrice: 3645, BestBidQuantity: 2.17, BestAskPrice: 3675,
			BestAskQuantity: 6.18, TransactionTime: fixtureTime(1791283337764), EventTime: fixtureTime(1791283337765),
		},
		&ticker.Price{
			Last: 3660, LastSize: 1.25, VolumeWeightedAveragePrice: 3650.092, High: 4085, Low: 3540, Bid: 3645, Ask: 3670, BaseVolume: 175, QuoteVolume: 643766.05, Open: 3904,
			PercentChange24Hour: -6.25, Pair: testOptionsPair, ExchangeName: ex.Name, AssetType: asset.Options, LastUpdated: time.UnixMilli(1791283461766),
		},
		[]trade.Data{{
			TID: "467", Exchange: ex.Name, CurrencyPair: testOptionsPair, AssetType: asset.Options, Side: order.Buy, Price: 3660, Amount: 1,
			Timestamp: time.UnixMilli(1791283461746),
		}},
		[]OptionsIndexPrice{
			{EventType: "indexPrice", EventTime: fixtureTime(1791283430989), UnderlyingSymbol: "BTCUSDT", IndexPrice: 86176.8923913},
			{EventType: "indexPrice", EventTime: fixtureTime(1791283430989), UnderlyingSymbol: "ETHUSDT", IndexPrice: 2716.86162791},
		},
		kline.Item{
			Exchange: ex.Name, Pair: testOptionsPair, Asset: asset.Options, Interval: kline.OneMin,
			Candles: []kline.Candle{{Time: time.UnixMilli(1791283440000), Open: 3610, High: 3620, Low: 3605, Close: 3615, Volume: 1.2}},
		},
		[]OptionsMarkPrice{{
			Symbol: "BTC-261030-85000-C", MarkPrice: 3889.71, EventTime: fixtureTime(1791283430983), EventType: "markPrice", IndexPrice: 86176.8923913,
			EstimatedSettlePrice: 3880.5, BestBuyPrice: 3885, BestSellPrice: 3895, BestBuyQuantity: 2.4, BestSellQuantity: 4.62, BuyImpliedVolatility: 0.36169887,
			SellImpliedVolatility: 0.36233783, BuyMaximumPrice: 7000, SellMinimumPrice: 780, Volatility: 0.362, RiskFreeRate: 0.0525, Delta: 0.40766128,
			Theta: -35.46280967, Gamma: 0.0000266, Vega: 156.51083319,
		}},
		&OptionsNewSymbol{
			EventType: "optionSymbol", EventTime: fixtureTime(1669356423908), Symbol: "BTC-261127-90000-C", Underlying: "BTCUSDT", QuotationAsset: currency.USDT,
			OptionType: "CALL", StrikePrice: 90000, DeliveryDateTime: fixtureTime(1798012800000), Unit: 1, OnboardDateTime: fixtureTime(1791283200000),
			ContractStatus: "TRADING",
		},
		[]WebsocketOptionsOpenInterest{{
			EventType: "openInterest", EventTime: fixtureTime(1791283200045), Symbol: "BTC-261030-85000-C", OpenInterestInContracts: 1580.87, OpenInterestUSDT: 136129592.178168204,
		}},
	}
	assert.Equal(t, exp, relayedPayloads(ex), "wsHandleOptionsData should relay every stream of enabled pairs")

	got, err := storedOrderbookState(ex, testOptionsPair, asset.Options)
	require.NoError(t, err, "the partial depth snapshot must be stored")
	assert.Equal(t, &orderbookState{
		Bids:         orderbook.Levels{{Price: 3645, Amount: 2.17}, {Price: 3640, Amount: 5.12}},
		Asks:         orderbook.Levels{{Price: 3670, Amount: 0.56}, {Price: 3675, Amount: 5.62}},
		LastUpdateID: 42788078248,
		LastUpdated:  time.UnixMilli(1791283337855),
		LastPushed:   time.UnixMilli(1791283337870),
	}, got, "partial depth should load the top levels into the options order book")
	testFramesOnFullRelay(t, ex, slices.DeleteFunc(fixtureFrames(t, "testdata/wsOptions.jsonl"), func(frame []byte) bool {
		return isEventFrame(frame, "depthUpdate") || isEventFrame(frame, "trade") // the order book and the trade feed relay these
	}), ex.wsHandleOptionsData)
}

func TestProcessOptionsDepth(t *testing.T) {
	t.Parallel()
	const diffStream, partialStream = "btc-261030-85000-c@depth@100ms", "btc-261030-85000-c@depth10@100ms"
	partial := fixtureFrameData(t, "testdata/wsOptions.jsonl", partialStream)
	var diffs [][]byte
	for _, frame := range fixtureFrames(t, "testdata/wsOptions.jsonl") {
		if stream, data, _, err := decodeStreamFrame(frame); err == nil && stream == diffStream {
			diffs = append(diffs, data)
		}
	}
	require.Len(t, diffs, 2, "the fixture must hold two diff depth events")

	zeroPrice := bytes.Replace(partial, []byte(`["3640.000","5.12"]`), []byte(`["0.000","5.12"]`), 1)
	// A partial depth payload is loaded as a snapshot, which needs no synchronisation, so these exchanges have none
	for _, tc := range []struct {
		name               string
		data               []byte
		bypassVerification bool
		err                error
		exp                *orderbook.Book // the stored book without its exchange name, or nil for none
	}{
		{
			name: "partial depth loads the top levels", data: partial,
			exp: &orderbook.Book{
				Bids:              orderbook.Levels{{Price: 3645, Amount: 2.17}, {Price: 3640, Amount: 5.12}},
				Asks:              orderbook.Levels{{Price: 3670, Amount: 0.56}, {Price: 3675, Amount: 5.62}},
				Pair:              testOptionsPair,
				Asset:             asset.Options,
				LastUpdated:       time.UnixMilli(1791283337855),
				LastPushed:        time.UnixMilli(1791283337870),
				LastUpdateID:      42788078248,
				ValidateOrderbook: true,
			},
		},
		{
			name: "partial depth without asks", data: bytes.Replace(partial, []byte(`"a":[["3670.000","0.56"],["3675.000","5.62"]]`), []byte(`"a":[]`), 1),
			exp: &orderbook.Book{
				Bids:              orderbook.Levels{{Price: 3645, Amount: 2.17}, {Price: 3640, Amount: 5.12}},
				Asks:              orderbook.Levels{},
				Pair:              testOptionsPair,
				Asset:             asset.Options,
				LastUpdated:       time.UnixMilli(1791283337855),
				LastPushed:        time.UnixMilli(1791283337870),
				LastUpdateID:      42788078248,
				ValidateOrderbook: true,
			},
		},
		{
			name: "partial depth without bids", data: bytes.Replace(partial, []byte(`"b":[["3645.000","2.17"],["3640.000","5.12"]]`), []byte(`"b":[]`), 1),
			exp: &orderbook.Book{
				Bids:              orderbook.Levels{},
				Asks:              orderbook.Levels{{Price: 3670, Amount: 0.56}, {Price: 3675, Amount: 5.62}},
				Pair:              testOptionsPair,
				Asset:             asset.Options,
				LastUpdated:       time.UnixMilli(1791283337855),
				LastPushed:        time.UnixMilli(1791283337870),
				LastUpdateID:      42788078248,
				ValidateOrderbook: true,
			},
		},
		{name: "partial depth with a zero price", data: zeroPrice, err: orderbook.ErrPriceZero},
		{
			name: "partial depth with a zero price and verification bypassed", data: zeroPrice, bypassVerification: true,
			exp: &orderbook.Book{
				Bids:         orderbook.Levels{{Price: 3645, Amount: 2.17}, {Price: 0, Amount: 5.12}},
				Asks:         orderbook.Levels{{Price: 3670, Amount: 0.56}, {Price: 3675, Amount: 5.62}},
				Pair:         testOptionsPair,
				Asset:        asset.Options,
				LastUpdated:  time.UnixMilli(1791283337855),
				LastPushed:   time.UnixMilli(1791283337870),
				LastUpdateID: 42788078248,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newDerivativesTestExchange(t)
			ex.orderbookSync = nil
			ex.ValidateOrderbook = !tc.bypassVerification
			before := time.Now()
			err := ex.processOptionsDepth(t.Context(), partialStream, tc.data)
			after := time.Now()
			assert.ErrorIs(t, err, tc.err, "processOptionsDepth should return the expected error")
			book, err := ex.Websocket.Orderbook.GetOrderbook(testOptionsPair, asset.Options)
			if tc.exp == nil {
				assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "processOptionsDepth should store no book")
				assert.Empty(t, ex.Websocket.DataHandler.C, "processOptionsDepth should relay nothing")
				return
			}
			require.NoError(t, err, "processOptionsDepth must store the book")
			books, others := relayedBooks(t, ex)
			assert.Empty(t, others, "processOptionsDepth should relay nothing but the book")
			assert.Equal(t, []*orderbook.Book{book}, books, "processOptionsDepth should relay the stored book once")
			assert.WithinRange(t, book.InsertedAt, before, after, "processOptionsDepth should load the book during the call rather than keep one an earlier run of the test stored")
			book.InsertedAt = time.Time{}
			exp := *tc.exp
			exp.Exchange = ex.Name
			assert.Equal(t, &exp, book, "processOptionsDepth should load the payload as the whole book")
		})
	}

	empty := []byte(`{"e":"depthUpdate","E":1791283338036,"T":1791283337955,"s":"BTC-261030-85000-C","U":42788078249,"u":42788078260,"pu":42788078248,"b":[],"a":[]}`)
	bidsAlone := []byte(`{"e":"depthUpdate","E":1791283338036,"T":1791283337955,"s":"BTC-261030-85000-C","U":42788078249,"u":42788078260,"pu":42788078248,"b":[["3645.000","3.25"]],"a":[]}`)
	const snapshotUpdateID = 42788078000
	for _, tc := range []struct {
		name   string
		events [][]byte
		exp    *orderbookState
	}{
		{
			name: "diff depth synchronises the book", events: diffs,
			exp: &orderbookState{
				Bids:         orderbook.Levels{{Price: 3645, Amount: 2.17}, {Price: 3640, Amount: 5.12}},
				Asks:         orderbook.Levels{{Price: 3670, Amount: 0.56}, {Price: 3680, Amount: 4.01}, {Price: 3690, Amount: 4.01}},
				LastUpdateID: 42788078248,
				LastUpdated:  time.UnixMilli(1791283337855),
				LastPushed:   time.UnixMilli(1791283337936),
			},
		},
		{
			// The event still moves the book's update ID on, or the next event would not follow it
			name: "diff depth without level changes", events: append(slices.Clone(diffs), empty),
			exp: &orderbookState{
				Bids:         orderbook.Levels{{Price: 3645, Amount: 2.17}, {Price: 3640, Amount: 5.12}},
				Asks:         orderbook.Levels{{Price: 3670, Amount: 0.56}, {Price: 3680, Amount: 4.01}, {Price: 3690, Amount: 4.01}},
				LastUpdateID: 42788078260,
				LastUpdated:  time.UnixMilli(1791283337955),
				LastPushed:   time.UnixMilli(1791283338036),
			},
		},
		{
			name: "diff depth with bids alone", events: append(slices.Clone(diffs), bidsAlone),
			exp: &orderbookState{
				Bids:         orderbook.Levels{{Price: 3645, Amount: 3.25}, {Price: 3640, Amount: 5.12}},
				Asks:         orderbook.Levels{{Price: 3670, Amount: 0.56}, {Price: 3680, Amount: 4.01}, {Price: 3690, Amount: 4.01}},
				LastUpdateID: 42788078260,
				LastUpdated:  time.UnixMilli(1791283337955),
				LastPushed:   time.UnixMilli(1791283338036),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, delivery := range []struct {
				name  string
				paced bool // each event is sent once the book holds the one before
			}{
				{name: "events back to back"},
				{name: "one event at a time", paced: true},
			} {
				t.Run(delivery.name, func(t *testing.T) {
					t.Parallel()
					ex := newDerivativesTestExchange(t)
					var fetches atomic.Int32
					useTestOrderbookSync(ex, func(_ context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error) {
						fetches.Add(1)
						return &orderbook.Book{
							Exchange:     ex.Name,
							Pair:         p,
							Asset:        a,
							Bids:         orderbook.Levels{{Price: 3645, Amount: 1}, {Price: 3640, Amount: 5.12}},
							Asks:         orderbook.Levels{{Price: 3675, Amount: 5}, {Price: 3680, Amount: 4.01}, {Price: 3690, Amount: 4.01}},
							LastUpdateID: snapshotUpdateID,
							LastUpdated:  time.UnixMilli(1),
						}, nil
					})
					var (
						sentMu sync.Mutex
						// sent holds the update ID the book had as each relay sent with ctx was about to be queued, by
						// the number of relays queued before it
						sent    = map[int]int64{}
						expSent = map[int]int64{0: snapshotUpdateID}
						ctx     = t.Context()
					)
					if delivery.paced {
						registerRelayPauseKey()
						ctx = &relayPauseContext{Context: ctx, pause: func() {
							id, err := ex.Websocket.Orderbook.LastUpdateID(testOptionsPair, asset.Options)
							if err != nil {
								return
							}
							sentMu.Lock()
							sent[len(ex.Websocket.DataHandler.C)] = id
							sentMu.Unlock()
						}}
					}
					for i, event := range tc.events {
						require.NoError(t, returnWithin(func() error { return ex.processOptionsDepth(ctx, diffStream, event) }), "processOptionsDepth must not error")
						if !delivery.paced {
							continue
						}
						finalUpdateID, err := jsonparser.GetInt(event, "u")
						require.NoError(t, err, "the event's final update ID must decode")
						require.Eventually(t, func() bool {
							id, err := ex.Websocket.Orderbook.LastUpdateID(testOptionsPair, asset.Options)
							return err == nil && id == finalUpdateID
						}, 30*time.Second, 10*time.Millisecond, "the order book must take each event before the next is sent")
						// The first event is applied from the queue holding it until the snapshot loads, with a frozen
						// copy of ctx that cannot pause, so its relay, the second, is not recorded
						if i > 0 {
							expSent[i+1] = finalUpdateID
						}
					}
					var got *orderbookState
					require.Eventually(t, func() bool {
						var err error
						got, err = storedOrderbookState(ex, testOptionsPair, asset.Options)
						return err == nil && got.LastUpdateID == tc.exp.LastUpdateID
					}, 30*time.Second, 10*time.Millisecond, "the order book must synchronise to the last event")
					assert.Equal(t, tc.exp, got, "processOptionsDepth should apply each event to the snapshot")
					assert.Equal(t, int32(1), fetches.Load(), "processOptionsDepth should synchronise events that follow each other from one snapshot")
					// The book takes an event's update ID before the event's relay is queued
					relays := len(tc.events) + 1
					require.Eventually(t, func() bool { return len(ex.Websocket.DataHandler.C) >= relays }, 30*time.Second, 10*time.Millisecond, "processOptionsDepth must relay the book on its snapshot and on each event")
					books, others := relayedBooks(t, ex)
					assert.Empty(t, others, "processOptionsDepth should relay nothing but the book")
					for _, book := range books {
						book.InsertedAt = time.Time{}
					}
					exp := &orderbook.Book{
						Exchange: ex.Name, Pair: testOptionsPair, Asset: asset.Options, Bids: tc.exp.Bids, Asks: tc.exp.Asks,
						LastUpdateID: tc.exp.LastUpdateID, LastUpdated: tc.exp.LastUpdated, LastPushed: tc.exp.LastPushed,
					}
					assert.Equal(t, slices.Repeat([]*orderbook.Book{exp}, relays), books, "processOptionsDepth should relay the exchange's synchronised options book once on its snapshot and once on each event")
					if delivery.paced {
						sentMu.Lock()
						assert.Equal(t, expSent, sent, "processOptionsDepth should relay the snapshot first, and each event once the book holds it")
						sentMu.Unlock()
					}
					assert.Never(t, func() bool { return len(ex.Websocket.DataHandler.C) != 0 }, 500*time.Millisecond, time.Millisecond, "processOptionsDepth should relay nothing more once its snapshot and events are relayed")
				})
			}
		})
	}

	for _, tc := range []struct {
		name      string
		stream    string
		data      []byte
		err       error
		decodeErr bool
	}{
		{name: "undecodable", stream: diffStream, data: []byte(`"undecodable"`), decodeErr: true},
		{name: "unknown symbol", stream: "btc-261231-150000-c@depth@100ms", data: bytes.ReplaceAll(diffs[0], []byte("BTC-261030-85000-C"), []byte("BTC-261231-150000-C")), err: currency.ErrPairNotFound},
		{name: "disabled pair diff depth", stream: "eth-261009-2700-c@depth@100ms", data: bytes.ReplaceAll(diffs[0], []byte("BTC-261030-85000-C"), []byte("ETH-261009-2700-C"))},
		{name: "disabled pair partial depth", stream: "eth-261009-2700-c@depth10@100ms", data: bytes.ReplaceAll(partial, []byte("BTC-261030-85000-C"), []byte("ETH-261009-2700-C"))},
		{name: "diff depth without the order book synchronisation", stream: diffStream, data: diffs[0], err: errOrderbookSyncNotSetUp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newDerivativesTestExchange(t)
			// Without a synchronisation, a diff depth event that reached it would error
			ex.orderbookSync = nil
			err := ex.processOptionsDepth(t.Context(), tc.stream, tc.data)
			if tc.decodeErr {
				assert.Error(t, err, "processOptionsDepth should reject an undecodable payload")
			} else {
				assert.ErrorIs(t, err, tc.err, "processOptionsDepth should return the expected error")
			}
			for _, p := range []currency.Pair{testOptionsPair, testOptionsDisabledPair} {
				_, err := ex.Websocket.Orderbook.GetOrderbook(p, asset.Options)
				assert.ErrorIsf(t, err, orderbook.ErrDepthNotFound, "processOptionsDepth should store no %s book", p)
			}
			assert.Empty(t, ex.Websocket.DataHandler.C, "processOptionsDepth should relay nothing")
		})
	}
}

func TestProcessOptionsTicker(t *testing.T) {
	t.Parallel()
	const frame = `{"stream":"btc-261030-85000-c@optionTicker","data":{"e":"24hrTicker","E":1791283461766,"s":"BTC-261030-85000-C","p":"-244.000","P":"-0.0625","w":"3650.092","c":"3660.000","Q":"1.25","o":"3904.000","h":"4085.000","l":"3540.000","v":"175.00","q":"643766.050","O":1791201120000,"C":1791283461766,"F":62,"L":468,"n":407}}`
	streamBook := func(ctx context.Context, ex *Exchange, book *orderbook.Book) error {
		return ex.Websocket.Orderbook.LoadSnapshot(ctx, book)
	}
	for _, tc := range []struct {
		name           string
		load           func(context.Context, *Exchange, *orderbook.Book) error
		bids, asks     orderbook.Levels
		expBid, expAsk float64
	}{
		{name: "no book"},
		{
			name: "both sides", load: streamBook, expBid: 3645, expAsk: 3675,
			bids: orderbook.Levels{{Price: 3645, Amount: 1}, {Price: 3640, Amount: 3}},
			asks: orderbook.Levels{{Price: 3675, Amount: 2}, {Price: 3680, Amount: 4}},
		},
		{name: "bids only", load: streamBook, bids: orderbook.Levels{{Price: 3645, Amount: 1}}, expBid: 3645},
		{name: "asks only", load: streamBook, asks: orderbook.Levels{{Price: 3675, Amount: 2}}, expAsk: 3675},
		// The ticker store refuses a ticker whose bid is not below its ask, so a crossed or locked book gives neither
		{name: "crossed", load: streamBook, bids: orderbook.Levels{{Price: 3700, Amount: 1}}, asks: orderbook.Levels{{Price: 3675, Amount: 2}}},
		{name: "locked", load: streamBook, bids: orderbook.Levels{{Price: 3675, Amount: 1}}, asks: orderbook.Levels{{Price: 3675, Amount: 2}}},
		{
			name: "resynchronising", bids: orderbook.Levels{{Price: 3645, Amount: 1}}, asks: orderbook.Levels{{Price: 3675, Amount: 2}},
			load: func(ctx context.Context, ex *Exchange, book *orderbook.Book) error {
				if err := ex.Websocket.Orderbook.LoadSnapshot(ctx, book); err != nil {
					return err
				}
				return ex.Websocket.Orderbook.InvalidateOrderbook(book.Pair, book.Asset)
			},
		},
		// Nothing keeps a book only REST stored up to date, so it can be far older than the ticker
		{
			name: "REST book only", bids: orderbook.Levels{{Price: 3645, Amount: 1}}, asks: orderbook.Levels{{Price: 3675, Amount: 2}},
			load: func(_ context.Context, _ *Exchange, book *orderbook.Book) error { return book.Process() },
		},
		// Diff updates are not applied to a book REST wrote last, so it is left out until the websocket loads a snapshot over
		// it
		{
			name: "REST wrote last", bids: orderbook.Levels{{Price: 3645, Amount: 1}}, asks: orderbook.Levels{{Price: 3675, Amount: 2}},
			load: func(ctx context.Context, ex *Exchange, book *orderbook.Book) error {
				if err := ex.Websocket.Orderbook.LoadSnapshot(ctx, book); err != nil {
					return err
				}
				return book.Process()
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newDerivativesTestExchange(t)
			if tc.load != nil {
				book := &orderbook.Book{Exchange: ex.Name, Pair: testOptionsPair, Asset: asset.Options, Bids: tc.bids, Asks: tc.asks, LastUpdated: time.Now()}
				require.NoError(t, tc.load(t.Context(), ex, book), "loading the order book must not error")
			}
			require.NoError(t, ex.wsHandleOptionsData(t.Context(), nil, []byte(frame)), "wsHandleOptionsData must not error")
			got, err := ticker.GetTicker(ex.Name, testOptionsPair, asset.Options)
			require.NoError(t, err, "GetTicker must not error")
			assert.Equal(t, &ticker.Price{
				Last: 3660, LastSize: 1.25, VolumeWeightedAveragePrice: 3650.092, High: 4085, Low: 3540, Bid: tc.expBid, Ask: tc.expAsk, BaseVolume: 175, QuoteVolume: 643766.05,
				Open: 3904, PercentChange24Hour: -6.25, Pair: testOptionsPair, ExchangeName: ex.Name, AssetType: asset.Options, LastUpdated: time.UnixMilli(1791283461766),
			}, got, "the stored ticker should take its best bid and ask from a usable order book")
		})
	}

	t.Run("contract of 100 coins", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		require.NoError(t, limits.Load([]limits.MinMaxLevel{{Key: key.NewExchangeAssetPair(ex.Name, asset.Options, testOptionsPair), MultiplierDecimal: 100}}), "Load must not error")
		require.NoError(t, ex.wsHandleOptionsData(t.Context(), nil, []byte(frame)), "wsHandleOptionsData must not error")
		got, err := ticker.GetTicker(ex.Name, testOptionsPair, asset.Options)
		require.NoError(t, err, "GetTicker must not error")
		assert.Equal(t, 17500.0, got.BaseVolume, "processOptionsTicker should count the base volume in coins")
	})

	t.Run("disabled pair", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		other := strings.NewReplacer("btc-261030-85000-c", "eth-261009-2700-c", "BTC-261030-85000-C", "ETH-261009-2700-C").Replace(frame)
		require.NoError(t, ex.wsHandleOptionsData(t.Context(), nil, []byte(other)), "wsHandleOptionsData must not error")
		_, err := ticker.GetTicker(ex.Name, testOptionsDisabledPair, asset.Options)
		assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "processOptionsTicker should store no ticker of a disabled pair")
	})
}

func TestProcessOptionsTrade(t *testing.T) {
	// Serial: the cases that save trades start the trade package's processor, which is package-level state
	data := fixtureFrameData(t, "testdata/wsOptions.jsonl", "btcusdt@optionTrade")
	undecodable := []byte(`"undecodable"`)
	// The trade buffer cannot be read, so a trade it refuses shows whether a trade was offered to it
	zeroQuantity := bytes.Replace(data, []byte(`"q":"1.00"`), []byte(`"q":"0.00"`), 1)
	largeIDFractional := []byte(strings.NewReplacer(`"t":467`, `"t":4294967297`, `"p":"3660.000"`, `"p":"3660.125"`, `"q":"1.00"`, `"q":"1.25"`).Replace(string(data)))
	for _, tc := range []struct {
		name                     string
		tradeFeed, saveTradeData bool
		data                     []byte
		err                      error
		decodeErr                bool
		errText                  string
		relayed                  *trade.Data // the relayed trade without its exchange name, or nil for none
	}{
		{
			name: "taker bought", tradeFeed: true, data: data,
			relayed: &trade.Data{TID: "467", CurrencyPair: testOptionsPair, AssetType: asset.Options, Side: order.Buy, Price: 3660, Amount: 1, Timestamp: time.UnixMilli(1791283461746)},
		},
		{
			name: "trade ID above 32 bits with a fractional price and quantity", tradeFeed: true, data: largeIDFractional,
			relayed: &trade.Data{TID: "4294967297", CurrencyPair: testOptionsPair, AssetType: asset.Options, Side: order.Buy, Price: 3660.125, Amount: 1.25, Timestamp: time.UnixMilli(1791283461746)},
		},
		{
			name: "trade ID above 63 bits", tradeFeed: true, data: bytes.Replace(data, []byte(`"t":467`), []byte(`"t":9223372036854775808`), 1),
			relayed: &trade.Data{TID: "9223372036854775808", CurrencyPair: testOptionsPair, AssetType: asset.Options, Side: order.Buy, Price: 3660, Amount: 1, Timestamp: time.UnixMilli(1791283461746)},
		},
		{
			name: "quantity with more precision than float32", tradeFeed: true, data: bytes.Replace(data, []byte(`"q":"1.00"`), []byte(`"q":"1.23"`), 1),
			relayed: &trade.Data{TID: "467", CurrencyPair: testOptionsPair, AssetType: asset.Options, Side: order.Buy, Price: 3660, Amount: 1.23, Timestamp: time.UnixMilli(1791283461746)},
		},
		{
			name: "taker sold", tradeFeed: true, data: bytes.Replace(data, []byte(`"S":"BUY"`), []byte(`"S":"SELL"`), 1),
			relayed: &trade.Data{TID: "467", CurrencyPair: testOptionsPair, AssetType: asset.Options, Side: order.Sell, Price: 3660, Amount: 1, Timestamp: time.UnixMilli(1791283461746)},
		},
		{name: "trade feed and saving off", data: undecodable},
		{name: "undecodable", tradeFeed: true, data: undecodable, decodeErr: true},
		{name: "undecodable while saving trades", saveTradeData: true, data: undecodable, decodeErr: true},
		{name: "saves trades with saving on", saveTradeData: true, data: zeroQuantity, errText: "received invalid trade data"},
		{
			name: "does not save trades with saving off", tradeFeed: true, data: zeroQuantity,
			relayed: &trade.Data{TID: "467", CurrencyPair: testOptionsPair, AssetType: asset.Options, Side: order.Buy, Price: 3660, Timestamp: time.UnixMilli(1791283461746)},
		},
		{
			name: "relays and saves trades with the trade feed and saving on", tradeFeed: true, saveTradeData: true, data: zeroQuantity, errText: "received invalid trade data",
			relayed: &trade.Data{TID: "467", CurrencyPair: testOptionsPair, AssetType: asset.Options, Side: order.Buy, Price: 3660, Timestamp: time.UnixMilli(1791283461746)},
		},
		{name: "invalid side", tradeFeed: true, data: bytes.Replace(data, []byte(`"S":"BUY"`), []byte(`"S":"UP"`), 1), err: order.ErrSideIsInvalid},
		{name: "unknown symbol", tradeFeed: true, data: bytes.ReplaceAll(data, []byte("BTC-261030-85000-C"), []byte("BTC-261231-150000-C")), err: currency.ErrPairNotFound},
		{name: "disabled pair", tradeFeed: true, data: bytes.ReplaceAll(data, []byte("BTC-261030-85000-C"), []byte("ETH-261009-2700-C"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := newDerivativesTestExchange(t)
			ex.Features.Enabled.TradeFeed, ex.Features.Enabled.SaveTradeData = tc.tradeFeed, tc.saveTradeData
			ex.Websocket.Trade.Setup(tc.tradeFeed, ex.Websocket.DataHandler)
			err := ex.processOptionsTrade(tc.data)
			switch {
			case tc.decodeErr:
				assert.Error(t, err, "processOptionsTrade should reject an undecodable payload")
			case tc.errText != "":
				assert.ErrorContains(t, err, tc.errText, "processOptionsTrade should offer the trade to the trade buffer, which refuses it")
			default:
				assert.ErrorIs(t, err, tc.err, "processOptionsTrade should return the expected error")
			}
			var exp []any
			if tc.relayed != nil {
				relayed := *tc.relayed
				relayed.Exchange = ex.Name
				exp = []any{[]trade.Data{relayed}}
			}
			assert.Equal(t, exp, relayedPayloads(ex), "processOptionsTrade should relay an enabled pair's trade with the trade feed on")
		})
	}
}

func TestProcessOptionsKline(t *testing.T) {
	t.Parallel()
	closed := fixtureFrameData(t, "testdata/wsOptions.jsonl", "btc-261030-85000-c@kline_1m")
	for _, tc := range []struct {
		name      string
		data      []byte
		err       error
		decodeErr bool
		candle    *kline.Candle // the relayed candle, or nil for none
	}{
		{
			name: "closed candle", data: closed,
			candle: &kline.Candle{Time: time.UnixMilli(1791283440000), Open: 3610, High: 3620, Low: 3605, Close: 3615, Volume: 1.2},
		},
		{
			name: "open candle", data: bytes.Replace(closed, []byte(`"x":true`), []byte(`"x":false`), 1),
			candle: &kline.Candle{Time: time.UnixMilli(1791283440000), Open: 3610, High: 3620, Low: 3605, Close: 3615, Volume: 1.2, ValidationIssues: kline.PartialCandle},
		},
		{name: "unknown interval", data: bytes.Replace(closed, []byte(`"i":"1m"`), []byte(`"i":"2m"`), 1), err: kline.ErrInvalidInterval},
		{name: "undecodable", data: []byte(`"undecodable"`), decodeErr: true},
		{name: "unknown symbol", data: bytes.ReplaceAll(closed, []byte("BTC-261030-85000-C"), []byte("BTC-261231-150000-C")), err: currency.ErrPairNotFound},
		{name: "disabled pair", data: bytes.ReplaceAll(closed, []byte("BTC-261030-85000-C"), []byte("ETH-261009-2700-C"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newDerivativesTestExchange(t)
			err := ex.processOptionsKline(t.Context(), tc.data)
			if tc.decodeErr {
				assert.Error(t, err, "processOptionsKline should reject an undecodable payload")
			} else {
				assert.ErrorIs(t, err, tc.err, "processOptionsKline should return the expected error")
			}
			var exp []any
			if tc.candle != nil {
				exp = []any{kline.Item{Exchange: ex.Name, Pair: testOptionsPair, Asset: asset.Options, Interval: kline.OneMin, Candles: []kline.Candle{*tc.candle}}}
			}
			assert.Equal(t, exp, relayedPayloads(ex), "processOptionsKline should relay an enabled pair's candle")
		})
	}
}

func TestHandleOptionsErrors(t *testing.T) { //nolint:tparallel // The cases share ex and conn, and the test then checks that they relayed nothing
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	conn := &matchRecordingConnection{}
	require.NoError(t, ex.wsHandleOptionsData(t.Context(), conn, []byte(`{"result":null,"id":11}`)), "a request reply must be routed")
	require.NoError(t, ex.wsHandleOptionsUserData(t.Context(), conn, []byte(`{"result":null,"id":12}`)), "a request reply must be routed")
	assert.Equal(t, []any{int64(11), int64(12)}, conn.signatures, "request replies should be routed by their id")
	unmatched := &matchRecordingConnection{err: websocket.ErrSignatureNotMatched}
	assert.ErrorIs(t, ex.wsHandleOptionsData(t.Context(), unmatched, []byte(`{"result":null,"id":13}`)), websocket.ErrSignatureNotMatched, "a request reply no request awaits should be reported")
	assert.ErrorIs(t, ex.wsHandleOptionsUserData(t.Context(), unmatched, []byte(`{"result":null,"id":14}`)), websocket.ErrSignatureNotMatched, "a request reply no request awaits should be reported")

	// The cases share ex and conn, so each also checks that a rejected frame leaves nothing for the next
	for name, tc := range map[string]struct {
		frame   string
		wantErr error
	}{
		"unknown stream event":             {`{"stream":"btcusdt@unknown","data":{"e":"unknownEvent"}}`, errUnhandledStreamEvent},
		"stream frame without data":        {`{"stream":"btcusdt@unknown"}`, errUnhandledStreamEvent},
		"ticker of an unlisted symbol":     {`{"stream":"x@optionTicker","data":{"e":"24hrTicker","s":"NOT-LISTED"}}`, currency.ErrPairNotFound},
		"trade of an unlisted symbol":      {`{"stream":"x@optionTrade","data":{"e":"trade","s":"NOT-LISTED"}}`, currency.ErrPairNotFound},
		"trade with an invalid side":       {`{"stream":"x@optionTrade","data":{"e":"trade","s":"BTC-261030-85000-C","S":"UP"}}`, order.ErrSideIsInvalid},
		"kline of an unlisted symbol":      {`{"stream":"x@kline_1m","data":{"e":"kline","s":"NOT-LISTED","k":{"i":"1m"}}}`, currency.ErrPairNotFound},
		"kline with an invalid interval":   {`{"stream":"x@kline_1m","data":{"e":"kline","s":"BTC-261030-85000-C","k":{"i":"1x"}}}`, kline.ErrInvalidInterval},
		"diff depth of an unlisted symbol": {`{"stream":"x@depth@100ms","data":{"e":"depthUpdate","s":"NOT-LISTED"}}`, currency.ErrPairNotFound},
		"unknown user data event":          {`{"stream":"` + testListenKey + `","data":{"e":"UNKNOWN_EVENT"}}`, errUnhandledStreamEvent},
		"user data event without a type":   {`{"stream":"` + testListenKey + `","data":{"E":1}}`, errUnhandledStreamEvent},
		"user data frame without data":     {`{"stream":"` + testListenKey + `"}`, errUnhandledStreamEvent},
	} {
		t.Run(name, func(t *testing.T) {
			handle := ex.wsHandleOptionsData
			if strings.HasPrefix(tc.frame, `{"stream":"`+testListenKey) {
				handle = ex.wsHandleOptionsUserData
			}
			err := handle(t.Context(), conn, []byte(tc.frame))
			require.ErrorIsf(t, err, tc.wantErr, "options handlers must reject %s", tc.frame)
			assert.NotContains(t, err.Error(), testListenKey, "errors should never quote the listen key")
		})
	}
	// The cases share ex and conn in order, so each also checks that a rejected frame leaves nothing for the next
	for _, tc := range []struct{ name, frame string }{
		{"undecodable diff depth", `{"stream":"x@depth@100ms","data":{"e":"depthUpdate","s":"BTC-261030-85000-C","U":"invalid"}}`},
		{"undecodable ticker", `{"stream":"x@optionTicker","data":{"e":"24hrTicker","s":"BTC-261030-85000-C","E":"invalid"}}`},
		{"undecodable trade", `{"stream":"x@optionTrade","data":{"e":"trade","s":"BTC-261030-85000-C","S":"BUY","t":"invalid"}}`},
		{"undecodable kline", `{"stream":"x@kline_1m","data":{"e":"kline","s":"BTC-261030-85000-C","k":{"i":"1m"},"E":"invalid"}}`},
		{"undecodable index price", `{"stream":"!index@arr","data":[{"e":"indexPrice","E":"invalid"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Errorf(t, ex.wsHandleOptionsData(t.Context(), conn, []byte(tc.frame)), "wsHandleOptionsData should report the decoding error of %s", tc.frame)
		})
	}
	// The cases share ex and conn, so each also checks that a rejected update leaves nothing for the next
	for name, tc := range map[string]struct {
		data    string
		wantErr error
	}{
		"order update with an invalid side":          {`{"e":"ORDER_TRADE_UPDATE","o":{"s":"BTC-261030-85000-C","S":"UP"}}`, order.ErrSideIsInvalid},
		"order update with an unknown type":          {`{"e":"ORDER_TRADE_UPDATE","o":{"s":"BTC-261030-85000-C","S":"SELL","o":"ICEBERG"}}`, order.ErrUnrecognisedOrderType},
		"order update with an unknown status":        {`{"e":"ORDER_TRADE_UPDATE","o":{"s":"BTC-261030-85000-C","S":"SELL","o":"LIMIT","X":"SUSPENDED"}}`, errUnknownOrderStatus},
		"order update with an invalid time in force": {`{"e":"ORDER_TRADE_UPDATE","o":{"s":"BTC-261030-85000-C","S":"SELL","o":"LIMIT","X":"NEW","f":"GTE"}}`, order.ErrInvalidTimeInForce},
	} {
		t.Run(name, func(t *testing.T) {
			assert.ErrorIsf(t, ex.wsHandleOptionsUserData(t.Context(), conn, []byte(`{"stream":"`+testListenKey+`","data":`+tc.data+`}`)), tc.wantErr, "wsHandleOptionsUserData should reject %s", tc.data)
		})
	}
	// The cases share ex and conn in order, so each also checks that a rejected update leaves nothing for the next
	for _, tc := range []struct{ name, data string }{
		{"undecodable balance and position update", `{"e":"BALANCE_POSITION_UPDATE","E":"invalid"}`},
		{"undecodable order update", `{"e":"ORDER_TRADE_UPDATE","E":"invalid"}`},
		{"undecodable listen key expiry", `{"e":"listenKeyExpired","E":"invalid"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Errorf(t, ex.wsHandleOptionsUserData(t.Context(), conn, []byte(`{"stream":"`+testListenKey+`","data":`+tc.data+`}`)), "wsHandleOptionsUserData should reject %s", tc.data)
		})
	}
	// Disabled pairs are skipped
	require.NoError(t, ex.wsHandleOptionsData(t.Context(), conn, []byte(`{"stream":"x@kline_1m","data":{"e":"kline","s":"ETH-261009-2700-C","k":{"i":"1m"}}}`)), "a disabled pair must be skipped")
	assert.Empty(t, relayedPayloads(ex), "nothing should be relayed for rejected or disabled frames")
}

func TestWebsocketHandleOptionsUserData(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	frames := slices.DeleteFunc(fixtureFrames(t, "testdata/wsOptionsUserData.jsonl"), func(frame []byte) bool {
		return isEventFrame(frame, "listenKeyExpired") // TestProcessListenKeyExpired renews the stream over a connection
	})
	for _, frame := range frames {
		require.NoErrorf(t, ex.wsHandleOptionsUserData(t.Context(), nil, frame), "wsHandleOptionsUserData must not error for %s", frame)
	}
	exp := []any{
		&OptionsAccountUpdate{
			EventType: "ACCOUNT_UPDATE", EventTime: fixtureTime(1762914568643), TransactionTime: fixtureTime(1762914568619), Equity: 10000371.61462086,
			AdjustedEquity: 10000475.51032086, WalletBalance: 10000475.51032086, PositionValue: -103.8957, UnrealisedPNL: 16.1043,
			InitialMargin: 32354.38562539, MaintenanceMargin: 6089.28766956,
		},
		&OptionsBalancePositionUpdate{
			EventType: "BALANCE_POSITION_UPDATE", EventTime: fixtureTime(1762917544216), TransactionTime: fixtureTime(1762917544206), EventReasonType: "ORDER",
			Balances:  []OptionsBalanceUpdate{{MarginAsset: currency.USDT, AccountBalance: 10000471.379409, BalanceChange: -120.5}},
			Positions: []OptionsPositionUpdate{{Symbol: "BTC-261030-85000-C", PositionQuantity: -0.1, PositionValue: -366, AverageEntryPrice: 3660}},
		},
		[]futures.Position{{
			Exchange: ex.Name, Asset: asset.Options, Pair: testOptionsPair, NotionalSize: decimal.MustFromFloat(-366).Abs(), Status: order.Open,
			OpeningPrice: decimal.MustFromFloat(3660), OpeningDirection: order.Short, LatestSize: decimal.MustFromFloat(-0.1).Abs(),
			LatestDirection: order.Short, LastUpdated: time.UnixMilli(1762917544206),
		}},
		&order.Detail{
			TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 3660, Amount: 0.2, AverageExecutedPrice: 3660, ExecutedAmount: 0.1, Cost: 366, CostAsset: currency.USDT,
			RemainingAmount: 0.1, Fee: 0.0732, FeeAsset: currency.USDT, Exchange: ex.Name, OrderID: "4611869636869226548", ClientOrderID: "TEST",
			Type: order.Limit, Side: order.Sell, Status: order.PartiallyFilled, AssetType: asset.Options, Date: time.UnixMilli(1762917544206),
			LastUpdated: time.UnixMilli(1762917544206), Pair: testOptionsPair,
			Trades: []order.TradeHistory{{
				Price: 3660, Amount: 0.1, Fee: 0.0732, Exchange: ex.Name, TID: "467", Type: order.Limit, Side: order.Sell,
				Timestamp: time.UnixMilli(1762917544206), IsMaker: true, FeeAsset: "USDT",
			}},
		},
		&OptionsGreekUpdate{
			EventType: "GREEK_UPDATE", EventTime: fixtureTime(1762917544216), TransactionTime: fixtureTime(1762917544215),
			Greeks: []OptionsGreekUpdateItem{{Underlying: "BTCUSDT", Delta: -0.01304097, Gamma: -0.00000124, Theta: 16.116481, Vega: -3.83444011}},
		},
		&OptionsRiskLevelChange{EventType: "RISK_LEVEL_CHANGE", EventTime: fixtureTime(1587727187525), RiskLevel: "REDUCE_ONLY", MarginBalance: 1534.11708371, MaintenanceMargin: 254789.11708371},
	}
	assert.Equal(t, exp, relayedPayloads(ex), "wsHandleOptionsUserData should relay every user data event")
	_, err := ex.Accounts.SubAccounts(ex.GetDefaultCredentials(), asset.Options)
	assert.ErrorIs(t, err, accounts.ErrNoSubAccounts, "the balance update should store no balance")
	testFramesOnFullRelay(t, ex, frames, ex.wsHandleOptionsUserData)
}

func TestProcessOptionsOrderTradeUpdate(t *testing.T) {
	t.Parallel()
	ex := newDerivativesTestExchange(t)
	// A limit sell of 0.3 is placed, then filled by two trades, each charged a fee that options report as negative
	for _, u := range []struct {
		execution, status, last, cumulative, averagePrice, commission string
		tradeID                                                       uint64
		tradeTime                                                     int64
	}{
		{"NEW", "NEW", "0", "0", "0", "0", 0, 1791300000000},
		{"TRADE", "PARTIALLY_FILLED", "0.1", "0.1", "3660", "-0.1098", 468, 1791300000100},
		{"TRADE", "FILLED", "0.2", "0.3", "3660", "-0.2196", 469, 1791300000200},
	} {
		frame := fmt.Appendf(nil, `{"stream":%q,"data":{"e":"ORDER_TRADE_UPDATE","E":%d,"T":%d,"o":{"s":"BTC-261030-85000-C","c":"two-fills","S":"SELL","o":"LIMIT","f":"GTC","q":"0.3","p":"3660","ap":%q,"x":%q,"X":%q,"i":4611869636869226549,"l":%q,"z":%q,"L":"3660","N":"USDT","n":%q,"T":%d,"t":%d,"b":"0","a":"0.3","m":true,"R":false,"ot":"LIMIT","rp":"0","V":"NONE"}}}`,
			testListenKey, u.tradeTime+1, u.tradeTime, u.averagePrice, u.execution, u.status, u.last, u.cumulative, u.commission, u.tradeTime, u.tradeID)
		require.NoErrorf(t, ex.wsHandleOptionsUserData(t.Context(), nil, frame), "wsHandleOptionsUserData must not error for the %s update", u.status)
	}
	trades := []order.TradeHistory{
		{
			Price: 3660, Amount: 0.1, Fee: 0.1098, Exchange: ex.Name, TID: "468", Type: order.Limit, Side: order.Sell,
			Timestamp: time.UnixMilli(1791300000100), IsMaker: true, FeeAsset: "USDT",
		},
		{
			Price: 3660, Amount: 0.2, Fee: 0.2196, Exchange: ex.Name, TID: "469", Type: order.Limit, Side: order.Sell,
			Timestamp: time.UnixMilli(1791300000200), IsMaker: true, FeeAsset: "USDT",
		},
	}
	exp := []any{
		&order.Detail{
			TimeInForce: order.GoodTillCancel, Price: 3660, Amount: 0.3, RemainingAmount: 0.3, CostAsset: currency.USDT, FeeAsset: currency.USDT, Exchange: ex.Name,
			OrderID: "4611869636869226549", ClientOrderID: "two-fills", Type: order.Limit, Side: order.Sell, Status: order.New,
			AssetType: asset.Options, Date: time.UnixMilli(1791300000000), LastUpdated: time.UnixMilli(1791300000000), Pair: testOptionsPair,
		},
		&order.Detail{
			TimeInForce: order.GoodTillCancel, Price: 3660, Amount: 0.3, AverageExecutedPrice: 3660, ExecutedAmount: 0.1, Cost: 366, CostAsset: currency.USDT,
			RemainingAmount: 0.2, Fee: 0.1098, FeeAsset: currency.USDT, Exchange: ex.Name, OrderID: "4611869636869226549", ClientOrderID: "two-fills", Type: order.Limit,
			Side: order.Sell, Status: order.PartiallyFilled, AssetType: asset.Options, Date: time.UnixMilli(1791300000100),
			LastUpdated: time.UnixMilli(1791300000100), Pair: testOptionsPair, Trades: trades[:1],
		},
		&order.Detail{
			TimeInForce: order.GoodTillCancel, Price: 3660, Amount: 0.3, AverageExecutedPrice: 3660, ExecutedAmount: 0.3, Cost: 1098, CostAsset: currency.USDT,
			Fee: 0.2196, FeeAsset: currency.USDT, Exchange: ex.Name, OrderID: "4611869636869226549", ClientOrderID: "two-fills", Type: order.Limit, Side: order.Sell,
			Status: order.Filled, AssetType: asset.Options, Date: time.UnixMilli(1791300000200), LastUpdated: time.UnixMilli(1791300000200),
			CloseTime: time.UnixMilli(1791300000200), Pair: testOptionsPair, Trades: trades[1:],
		},
	}
	payloads := relayedPayloads(ex)
	require.Equal(t, exp, payloads, "wsHandleOptionsUserData must relay each update with its own fill")

	// Order stores keep the first detail of an order and merge later ones into it
	first, ok := payloads[0].(*order.Detail)
	require.True(t, ok, "the first payload must be an order detail")
	stored := first.Copy()
	for _, p := range payloads[1:] {
		d, ok := p.(*order.Detail)
		require.True(t, ok, "every payload must be an order detail")
		require.NoError(t, stored.UpdateOrderFromDetail(d), "UpdateOrderFromDetail must not error")
	}
	assert.Equal(t, trades, stored.Trades, "the stored order should keep every fill with its own fee")
	assert.Equal(t, 0.2196, stored.Fee, "the stored order should keep the fee of its latest trade")
	assert.Equal(t, 1098.0, stored.Cost, "the stored order should keep the cost of its latest update")
	assert.Equal(t, time.UnixMilli(1791300000000), stored.Date, "the stored order should be dated when it was placed")

	t.Run("leaves the balances to REST", func(t *testing.T) {
		t.Parallel()
		event := []byte(`{"e":"ORDER_TRADE_UPDATE","E":1791300000001,"T":1791300000000,"o":{"s":"BTC-261030-85000-C","S":"SELL","o":"LIMIT","f":"GTC","q":"0.3","p":"3660","x":"NEW","X":"NEW","i":1,"T":1791300000000}}`)
		testEventLeavesBalances(t, asset.Options, func(ctx context.Context, ex *Exchange) error {
			return ex.processOptionsOrderTradeUpdate(ctx, event)
		}, new(order.Detail))
	})

	t.Run("relays each execution with its own fill", func(t *testing.T) {
		t.Parallel()
		// Each row is an update of its own limit order of 0.3 at 3660. Takers fill at better prices than the limit and at it,
		// and makers at it, and a sell's later fills follow 0.1 filled at 3680, so the rows tell a fill's own price and
		// quantity from the order's limit, average price and cumulative quantity, and its maker flag from its price
		const sell = `"S":"SELL",`
		for _, tc := range []struct {
			name, event    string
			maker          bool
			reduceOnly     bool
			omitCommission bool
			exp            order.Detail
		}{
			{
				name:  "fill above the limit price",
				event: sell + `"f":"GTC","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3670","ap":"3670","n":"-0.1101","t":470`,
				exp: order.Detail{
					AverageExecutedPrice: 3670, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 367, Side: order.Sell, Status: order.PartiallyFilled,
					TimeInForce: order.GoodTillCancel, Trades: []order.TradeHistory{{Price: 3670, Amount: 0.1, Fee: 0.1101, TID: "470"}},
				},
			},
			{
				name:  "partial fill of an immediate-or-cancel order",
				event: sell + `"f":"IOC","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3670","ap":"3670","n":"-0.1101","t":475`,
				exp: order.Detail{
					AverageExecutedPrice: 3670, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 367, Side: order.Sell, Status: order.PartiallyFilled,
					TimeInForce: order.ImmediateOrCancel, Trades: []order.TradeHistory{{Price: 3670, Amount: 0.1, Fee: 0.1101, TID: "475"}},
				},
			},
			{
				name:  "second fill above the limit price",
				event: sell + `"f":"GTC","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3670","ap":"3675","n":"-0.1101","t":471`,
				exp: order.Detail{
					AverageExecutedPrice: 3675, ExecutedAmount: 0.2, RemainingAmount: 0.1, Cost: 735, Side: order.Sell, Status: order.PartiallyFilled,
					TimeInForce: order.GoodTillCancel, Trades: []order.TradeHistory{{Price: 3670, Amount: 0.1, Fee: 0.1101, TID: "471"}},
				},
			},
			{
				name:  "final fill above the limit price",
				event: sell + `"f":"GTC","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3665","ap":"3670","n":"-0.2199","t":472`,
				exp: order.Detail{
					AverageExecutedPrice: 3670, ExecutedAmount: 0.3, Cost: 1101, Side: order.Sell, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3665, Amount: 0.2, Fee: 0.2199, TID: "472"}},
				},
			},
			{
				name:  "final fill of an immediate-or-cancel order",
				event: sell + `"f":"IOC","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3665","ap":"3670","n":"-0.2199","t":473`,
				exp: order.Detail{
					AverageExecutedPrice: 3670, ExecutedAmount: 0.3, Cost: 1101, Side: order.Sell, Status: order.Filled, TimeInForce: order.ImmediateOrCancel,
					Trades: []order.TradeHistory{{Price: 3665, Amount: 0.2, Fee: 0.2199, TID: "473"}},
				},
			},
			{
				name:  "final fill of a fill-or-kill order",
				event: sell + `"f":"FOK","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3665","ap":"3670","n":"-0.2199","t":474`,
				exp: order.Detail{
					AverageExecutedPrice: 3670, ExecutedAmount: 0.3, Cost: 1101, Side: order.Sell, Status: order.Filled, TimeInForce: order.FillOrKill,
					Trades: []order.TradeHistory{{Price: 3665, Amount: 0.2, Fee: 0.2199, TID: "474"}},
				},
			},
			{
				name:  "fill of a buy below the limit price",
				event: `"S":"BUY","f":"GTC","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3650","ap":"3650","n":"-0.1095","t":476`,
				exp: order.Detail{
					AverageExecutedPrice: 3650, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 365, Side: order.Buy, Status: order.PartiallyFilled,
					TimeInForce: order.GoodTillCancel, Trades: []order.TradeHistory{{Price: 3650, Amount: 0.1, Fee: 0.1095, TID: "476"}},
				},
			},
			{
				name:  "post-only order accepted",
				event: sell + `"f":"GTX","x":"NEW","X":"NEW","l":"0","z":"0","L":"0","ap":"0","n":"0","t":0`,
				exp:   order.Detail{RemainingAmount: 0.3, Side: order.Sell, Status: order.New, TimeInForce: order.PostOnly},
			},
			{
				name:  "maker fill of a post-only order",
				event: sell + `"f":"GTX","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3660","ap":"3660","n":"-0.0732","t":477`,
				maker: true,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 366, Side: order.Sell, Status: order.PartiallyFilled,
					TimeInForce: order.PostOnly, Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, Fee: 0.0732, TID: "477", IsMaker: true}},
				},
			},
			{
				name:  "maker fill with a rebate",
				event: sell + `"f":"GTX","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3660","ap":"3660","n":"0.0366","t":497`,
				maker: true,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 366, Side: order.Sell, Status: order.PartiallyFilled,
					TimeInForce: order.PostOnly, Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, Fee: -0.0366, TID: "497", IsMaker: true}},
				},
			},
			{
				name:  "maker fill after a taker fill",
				event: sell + `"f":"GTC","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3660","ap":"3670","n":"-0.0732","t":478`,
				maker: true,
				exp: order.Detail{
					AverageExecutedPrice: 3670, ExecutedAmount: 0.2, RemainingAmount: 0.1, Cost: 734, Side: order.Sell, Status: order.PartiallyFilled,
					TimeInForce: order.GoodTillCancel, Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, Fee: 0.0732, TID: "478", IsMaker: true}},
				},
			},
			{
				name:  "fill with no commission",
				event: sell + `"f":"GTC","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3670","ap":"3670","n":"0","t":479`,
				exp: order.Detail{
					AverageExecutedPrice: 3670, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 367, Side: order.Sell, Status: order.PartiallyFilled,
					TimeInForce: order.GoodTillCancel, Trades: []order.TradeHistory{{Price: 3670, Amount: 0.1, TID: "479"}},
				},
			},
			{
				name:  "taker fill at the limit price",
				event: sell + `"f":"IOC","x":"TRADE","X":"FILLED","l":"0.3","z":"0.3","L":"3660","ap":"3660","n":"-0.3294","t":480`,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.3, Cost: 1098, Side: order.Sell, Status: order.Filled,
					TimeInForce: order.ImmediateOrCancel, Trades: []order.TradeHistory{{Price: 3660, Amount: 0.3, Fee: 0.3294, TID: "480"}},
				},
			},
			{
				name:       "reduce-only buy closing a short",
				event:      `"S":"BUY","f":"GTC","x":"TRADE","X":"FILLED","l":"0.3","z":"0.3","L":"3650","ap":"3650","n":"-0.3285","t":481`,
				reduceOnly: true,
				exp: order.Detail{
					ReduceOnly: true, AverageExecutedPrice: 3650, ExecutedAmount: 0.3, Cost: 1095, Side: order.Buy, Status: order.Filled,
					TimeInForce: order.GoodTillCancel, Trades: []order.TradeHistory{{Price: 3650, Amount: 0.3, Fee: 0.3285, TID: "481"}},
				},
			},
			{
				name:  "cancelled before a fill",
				event: sell + `"f":"GTC","x":"CANCELED","X":"CANCELED","l":"0","z":"0","L":"0","ap":"0","n":"0","t":0`,
				exp:   order.Detail{RemainingAmount: 0.3, Side: order.Sell, Status: order.Cancelled, TimeInForce: order.GoodTillCancel},
			},
			{
				name:  "cancelled after a partial fill",
				event: sell + `"f":"GTC","x":"CANCELED","X":"CANCELED","l":"0","z":"0.1","L":"0","ap":"3670","n":"0","t":0`,
				exp: order.Detail{
					AverageExecutedPrice: 3670, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 367, Side: order.Sell, Status: order.Cancelled,
					TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "expired after a partial fill",
				event: sell + `"f":"IOC","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0.1","L":"0","ap":"3670","n":"0","t":0`,
				exp: order.Detail{
					AverageExecutedPrice: 3670, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 367, Side: order.Sell, Status: order.Expired,
					TimeInForce: order.ImmediateOrCancel,
				},
			},
			{
				name:  "immediate-or-cancel order expired unfilled",
				event: sell + `"f":"IOC","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0","L":"0","ap":"0","n":"0","t":0`,
				exp:   order.Detail{RemainingAmount: 0.3, Side: order.Sell, Status: order.Expired, TimeInForce: order.ImmediateOrCancel},
			},
			{
				name:  "fill-or-kill order expired unfilled",
				event: sell + `"f":"FOK","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0","L":"0","ap":"0","n":"0","t":0`,
				exp:   order.Detail{RemainingAmount: 0.3, Side: order.Sell, Status: order.Expired, TimeInForce: order.FillOrKill},
			},
			{
				name:  "expired by self-trade prevention before a fill",
				event: sell + `"f":"GTC","x":"EXPIRED","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","ap":"0","n":"0","t":0`,
				exp:   order.Detail{RemainingAmount: 0.3, Side: order.Sell, Status: order.Expired, TimeInForce: order.GoodTillCancel},
			},
			{
				name:  "expired by self-trade prevention after a partial fill",
				event: sell + `"f":"GTC","x":"EXPIRED","X":"EXPIRED_IN_MATCH","l":"0","z":"0.1","L":"0","ap":"3670","n":"0","t":0`,
				exp: order.Detail{
					AverageExecutedPrice: 3670, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 367, Side: order.Sell, Status: order.Expired,
					TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "buy expired by self-trade prevention after a partial fill",
				event: `"S":"BUY","f":"GTC","x":"EXPIRED","X":"EXPIRED_IN_MATCH","l":"0","z":"0.1","L":"0","ap":"3650","n":"0","t":0`,
				exp: order.Detail{
					AverageExecutedPrice: 3650, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 365, Side: order.Buy, Status: order.Expired,
					TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:           "STP expiry without commission fields",
				event:          `"S":"BUY","f":"GTC","x":"EXPIRED","X":"EXPIRED_IN_MATCH","l":"0","z":"0","L":"0","ap":"0","t":0`,
				omitCommission: true,
				exp:            order.Detail{RemainingAmount: 0.3, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel},
			},
			{
				name:  "taker buy at the limit with GTC",
				event: `"S":"BUY","f":"GTC","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3660","ap":"3660","n":"-0.1098","t":482`,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 366, Side: order.Buy, Status: order.PartiallyFilled,
					TimeInForce: order.GoodTillCancel, Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, Fee: 0.1098, TID: "482", IsMaker: false}},
				},
			},
			{
				name:       "reduce-only buy before a fill",
				event:      `"S":"BUY","f":"GTC","x":"NEW","X":"NEW","l":"0","z":"0","L":"0","ap":"0","n":"0","t":0`,
				reduceOnly: true,
				exp:        order.Detail{ReduceOnly: true, RemainingAmount: 0.3, Side: order.Buy, Status: order.New, TimeInForce: order.GoodTillCancel},
			},
			{
				name:           "STP expiry without commission fields after a partial fill",
				event:          `"S":"BUY","f":"GTC","x":"EXPIRED","X":"EXPIRED_IN_MATCH","l":"0","z":"0.1","L":"0","ap":"3650","t":0`,
				omitCommission: true,
				exp: order.Detail{
					AverageExecutedPrice: 3650, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 365, Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:  "later taker fill at the buy limit",
				event: `"S":"BUY","f":"GTC","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3660","ap":"3650","n":"-0.2196","t":483`,
				exp: order.Detail{
					AverageExecutedPrice: 3650, ExecutedAmount: 0.3, Cost: 1095, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3660, Amount: 0.2, Fee: 0.2196, TID: "483"}},
				},
			},
			{
				name:       "final fill of a reduce-only buy",
				event:      `"S":"BUY","f":"GTC","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3650","ap":"3650","n":"-0.219","t":484`,
				reduceOnly: true,
				exp: order.Detail{
					ReduceOnly: true, AverageExecutedPrice: 3650, ExecutedAmount: 0.3, Cost: 1095, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3650, Amount: 0.2, Fee: 0.219, TID: "484"}},
				},
			},
			{
				name:           "new order without commission fields",
				event:          `"S":"BUY","f":"GTC","x":"NEW","X":"NEW","l":"0","z":"0","L":"0","ap":"0","t":0`,
				omitCommission: true,
				exp: order.Detail{
					RemainingAmount: 0.3, Side: order.Buy, Status: order.New, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:           "cancellation without commission fields after a fill",
				event:          `"S":"BUY","f":"GTC","x":"CANCELED","X":"CANCELED","l":"0","z":"0.1","L":"0","ap":"3650","t":0`,
				omitCommission: true,
				exp: order.Detail{
					AverageExecutedPrice: 3650, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 365,
					Side: order.Buy, Status: order.Cancelled, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:           "IOC expiry without commission fields after a fill",
				event:          `"S":"BUY","f":"IOC","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0.1","L":"0","ap":"3650","t":0`,
				omitCommission: true,
				exp: order.Detail{
					AverageExecutedPrice: 3650, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 365,
					Side: order.Buy, Status: order.Expired, TimeInForce: order.ImmediateOrCancel,
				},
			},
			{
				name:           "partial fill without commission fields",
				event:          `"S":"BUY","f":"GTC","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3650","ap":"3650","t":485`,
				omitCommission: true,
				exp: order.Detail{
					AverageExecutedPrice: 3650, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 365,
					Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3650, Amount: 0.1, TID: "485"}},
				},
			},
			{
				name:           "final fill without commission fields",
				event:          `"S":"BUY","f":"GTC","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3660","ap":"3650","t":486`,
				omitCommission: true,
				exp: order.Detail{
					AverageExecutedPrice: 3650, ExecutedAmount: 0.3, Cost: 1095, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3660, Amount: 0.2, TID: "486"}},
				},
			},
			{
				name:       "final maker fill of a reduce-only buy at the limit",
				event:      `"S":"BUY","f":"GTC","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3660","ap":"3650","n":"-0.1464","t":487`,
				maker:      true,
				reduceOnly: true,
				exp: order.Detail{
					ReduceOnly: true, AverageExecutedPrice: 3650, ExecutedAmount: 0.3, Cost: 1095,
					Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3660, Amount: 0.2, Fee: 0.1464, TID: "487", IsMaker: true}},
				},
			},
			{
				name:  "later maker fill of a post-only buy",
				event: `"S":"BUY","f":"GTX","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3660","ap":"3660","n":"-0.0732","t":488`,
				maker: true,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.2, RemainingAmount: 0.1, Cost: 732,
					Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.PostOnly,
					Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, Fee: 0.0732, TID: "488", IsMaker: true}},
				},
			},
			{
				name:       "final maker fill of a reduce-only post-only buy",
				event:      `"S":"BUY","f":"GTX","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3660","ap":"3660","n":"-0.1464","t":489`,
				maker:      true,
				reduceOnly: true,
				exp: order.Detail{
					ReduceOnly: true, AverageExecutedPrice: 3660, ExecutedAmount: 0.3, Cost: 1098,
					Side: order.Buy, Status: order.Filled, TimeInForce: order.PostOnly,
					Trades: []order.TradeHistory{{Price: 3660, Amount: 0.2, Fee: 0.1464, TID: "489", IsMaker: true}},
				},
			},
			{
				name:       "partial fill of a reduce-only buy",
				event:      `"S":"BUY","f":"IOC","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3650","ap":"3650","n":"-0.1095","t":490`,
				reduceOnly: true,
				exp: order.Detail{
					ReduceOnly: true, AverageExecutedPrice: 3650, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 365,
					Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.ImmediateOrCancel,
					Trades: []order.TradeHistory{{Price: 3650, Amount: 0.1, Fee: 0.1095, TID: "490"}},
				},
			},
			{
				name:           "reduce-only post-only buy cancelled",
				event:          `"S":"BUY","f":"GTX","x":"CANCELED","X":"CANCELED","l":"0","z":"0","L":"0","ap":"0","t":0`,
				reduceOnly:     true,
				omitCommission: true,
				exp: order.Detail{
					ReduceOnly: true, RemainingAmount: 0.3, Side: order.Buy, Status: order.Cancelled, TimeInForce: order.PostOnly,
				},
			},
			{
				name:           "reduce-only IOC expires after a fill",
				event:          `"S":"BUY","f":"IOC","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0.1","L":"0","ap":"3650","t":0`,
				reduceOnly:     true,
				omitCommission: true,
				exp: order.Detail{
					ReduceOnly: true, AverageExecutedPrice: 3650, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 365,
					Side: order.Buy, Status: order.Expired, TimeInForce: order.ImmediateOrCancel,
				},
			},
			{
				name:           "reduce-only fill-or-kill expires unfilled",
				event:          `"S":"BUY","f":"FOK","x":"EXPIRED","X":"EXPIRED","l":"0","z":"0","L":"0","ap":"0","t":0`,
				reduceOnly:     true,
				omitCommission: true,
				exp: order.Detail{
					ReduceOnly: true, RemainingAmount: 0.3, Side: order.Buy, Status: order.Expired, TimeInForce: order.FillOrKill,
				},
			},
			{
				name:           "reduce-only buy expires by self-trade prevention",
				event:          `"S":"BUY","f":"GTC","x":"EXPIRED","X":"EXPIRED_IN_MATCH","l":"0","z":"0.1","L":"0","ap":"3650","t":0`,
				reduceOnly:     true,
				omitCommission: true,
				exp: order.Detail{
					ReduceOnly: true, AverageExecutedPrice: 3650, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 365,
					Side: order.Buy, Status: order.Expired, TimeInForce: order.GoodTillCancel,
				},
			},
			{
				name:           "maker fill without commission fields",
				event:          `"S":"BUY","f":"GTC","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3660","ap":"3660","t":491`,
				maker:          true,
				omitCommission: true,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 366, Side: order.Buy, Status: order.PartiallyFilled,
					TimeInForce: order.GoodTillCancel, Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, TID: "491", IsMaker: true}},
				},
			},
			{
				name:           "final maker fill without commission fields",
				event:          `"S":"BUY","f":"GTC","x":"TRADE","X":"FILLED","l":"0.2","z":"0.3","L":"3660","ap":"3650","t":492`,
				maker:          true,
				omitCommission: true,
				exp: order.Detail{
					AverageExecutedPrice: 3650, ExecutedAmount: 0.3, Cost: 1095, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel,
					Trades: []order.TradeHistory{{Price: 3660, Amount: 0.2, TID: "492", IsMaker: true}},
				},
			},
			{
				name:           "maker fill of a post-only buy without commission fields",
				event:          `"S":"BUY","f":"GTX","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3660","ap":"3660","t":493`,
				maker:          true,
				omitCommission: true,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 366, Side: order.Buy, Status: order.PartiallyFilled,
					TimeInForce: order.PostOnly, Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, TID: "493", IsMaker: true}},
				},
			},
			{
				name:           "maker fill of a reduce-only buy without commission fields",
				event:          `"S":"BUY","f":"GTC","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3660","ap":"3660","t":494`,
				maker:          true,
				reduceOnly:     true,
				omitCommission: true,
				exp: order.Detail{
					ReduceOnly: true, AverageExecutedPrice: 3660, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 366, Side: order.Buy,
					Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel, Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, TID: "494", IsMaker: true}},
				},
			},
			{
				name:           "maker fill of a sell without commission fields",
				event:          sell + `"f":"GTC","x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3660","ap":"3660","t":495`,
				maker:          true,
				omitCommission: true,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.1, RemainingAmount: 0.2, Cost: 366, Side: order.Sell, Status: order.PartiallyFilled,
					TimeInForce: order.GoodTillCancel, Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, TID: "495", IsMaker: true}},
				},
			},
			{
				name:       "reduce-only sell closing a long",
				event:      sell + `"f":"IOC","x":"TRADE","X":"FILLED","l":"0.3","z":"0.3","L":"3670","ap":"3670","n":"-0.3303","t":496`,
				reduceOnly: true,
				exp: order.Detail{
					ReduceOnly: true, AverageExecutedPrice: 3670, ExecutedAmount: 0.3, Cost: 1101, Side: order.Sell, Status: order.Filled,
					TimeInForce: order.ImmediateOrCancel, Trades: []order.TradeHistory{{Price: 3670, Amount: 0.3, Fee: 0.3303, TID: "496"}},
				},
			},
			{
				name:           "reduce-only sell cancelled without commission fields",
				event:          sell + `"f":"GTC","x":"CANCELED","X":"CANCELED","l":"0","z":"0","L":"0","ap":"0","t":0`,
				reduceOnly:     true,
				omitCommission: true,
				exp: order.Detail{
					ReduceOnly: true, RemainingAmount: 0.3, Side: order.Sell, Status: order.Cancelled, TimeInForce: order.GoodTillCancel,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newDerivativesTestExchange(t)
				commissionAsset := `"N":"USDT",`
				if tc.omitCommission {
					commissionAsset = ""
				}
				event := fmt.Appendf(nil, `{"e":"ORDER_TRADE_UPDATE","E":1791300000301,"T":1791300000300,"o":{"s":"BTC-261030-85000-C","c":"limit",%s,"o":"LIMIT","q":"0.3","p":"3660","i":4611869636869226550,%s"T":1791300000300,"m":%t,"R":%t,"ot":"LIMIT","rp":"0","V":"EXPIRE_TAKER"}}`, tc.event, commissionAsset, tc.maker, tc.reduceOnly)
				require.NoError(t, ex.processOptionsOrderTradeUpdate(t.Context(), event), "processOptionsOrderTradeUpdate must not error")
				d := relayedOrder(t, ex)
				got := d.Copy()
				exp := tc.exp.Copy()
				exp.Price = 3660
				exp.Amount = 0.3
				exp.CostAsset = currency.USDT
				if !tc.omitCommission {
					exp.FeeAsset = currency.USDT
				}
				exp.Exchange = ex.Name
				exp.OrderID = "4611869636869226550"
				exp.ClientOrderID = "limit"
				exp.Type = order.Limit
				exp.AssetType = asset.Options
				exp.Date = time.UnixMilli(1791300000300)
				exp.LastUpdated = exp.Date
				if exp.Status.IsInactive() {
					exp.CloseTime = exp.LastUpdated
				}
				exp.Pair = testOptionsPair
				for i := range exp.Trades {
					if !tc.omitCommission {
						exp.Trades[i].FeeAsset = "USDT"
					}
				}
				fillTrades(&exp)
				assert.Equal(t, exp, got, "processOptionsOrderTradeUpdate should relay the update's order with its own fill")
			})
		}
	})

	t.Run("relays each kind of update for each kind of order", func(t *testing.T) {
		t.Parallel()
		// Each order is a limit order for 0.4 at 3660. Takers fill buys below the limit and sells above it, best price
		// first, and at the limit, where makers fill. Each update is sent with the commission fields and without them, as
		// Binance leaves them out when there is no commission
		const (
			takes = 1 << iota
			rests
			expires
			expiresAfterFill
			prevents
		)
		type update struct {
			name, event, commission string
			needs                   int
			maker                   bool
			exp                     order.Detail
		}
		const noFill = `"l":"0","L":"0","t":0`
		accepted := update{name: "accepted", event: `"x":"NEW","X":"NEW","z":"0","ap":"0",` + noFill, exp: order.Detail{RemainingAmount: 0.4, Status: order.New}}
		shared := []update{
			{
				name: "taker fill at the limit", needs: takes, commission: "-0.1098",
				event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3660","ap":"3660","t":607`,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 366, Status: order.PartiallyFilled,
					Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, Fee: 0.1098, TID: "607"}},
				},
			},
			{
				name: "first maker fill", needs: rests, maker: true, commission: "-0.0366",
				event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3660","ap":"3660","t":604`,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 366, Status: order.PartiallyFilled,
					Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, Fee: 0.0366, TID: "604"}},
				},
			},
			{
				name: "later maker fill", needs: rests, maker: true, commission: "-0.0366",
				event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3660","ap":"3660","t":605`,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 732, Status: order.PartiallyFilled,
					Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, Fee: 0.0366, TID: "605"}},
				},
			},
			{
				name: "final maker fill", needs: rests, maker: true, commission: "-0.0732",
				event: `"x":"TRADE","X":"FILLED","l":"0.2","z":"0.4","L":"3660","ap":"3660","t":606`,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.4, Cost: 1464, Status: order.Filled,
					Trades: []order.TradeHistory{{Price: 3660, Amount: 0.2, Fee: 0.0732, TID: "606"}},
				},
			},
			{
				name: "maker fill of the whole order", needs: rests, maker: true, commission: "-0.1464",
				event: `"x":"TRADE","X":"FILLED","l":"0.4","z":"0.4","L":"3660","ap":"3660","t":621`,
				exp: order.Detail{
					AverageExecutedPrice: 3660, ExecutedAmount: 0.4, Cost: 1464, Status: order.Filled,
					Trades: []order.TradeHistory{{Price: 3660, Amount: 0.4, Fee: 0.1464, TID: "621"}},
				},
			},
			{
				name: "cancelled before a fill", needs: rests, event: `"x":"CANCELED","X":"CANCELED","z":"0","ap":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.Cancelled},
			},
			{
				name: "cancelled after a maker fill", needs: rests, event: `"x":"CANCELED","X":"CANCELED","z":"0.1","ap":"3660",` + noFill,
				exp: order.Detail{AverageExecutedPrice: 3660, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 366, Status: order.Cancelled},
			},
			{
				name: "expired unfilled", needs: expires, event: `"x":"EXPIRED","X":"EXPIRED","z":"0","ap":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.Expired},
			},
			{
				name: "expired by self-trade prevention before a fill", needs: prevents, event: `"x":"EXPIRED","X":"EXPIRED_IN_MATCH","z":"0","ap":"0",` + noFill,
				exp: order.Detail{RemainingAmount: 0.4, Status: order.Expired},
			},
			{
				name: "expired by self-trade prevention after a maker fill", needs: rests | prevents,
				event: `"x":"EXPIRED","X":"EXPIRED_IN_MATCH","z":"0.1","ap":"3660",` + noFill,
				exp:   order.Detail{AverageExecutedPrice: 3660, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 366, Status: order.Expired},
			},
		}
		for _, k := range []struct {
			wire, selfTradePrevention string
			timeInForce               order.TimeInForce
			can                       int
		}{
			{wire: "GTC", selfTradePrevention: "EXPIRE_TAKER", timeInForce: order.GoodTillCancel, can: takes | rests | prevents},
			{wire: "GTC", selfTradePrevention: "EXPIRE_MAKER", timeInForce: order.GoodTillCancel, can: takes | rests | prevents},
			{wire: "IOC", selfTradePrevention: "EXPIRE_BOTH", timeInForce: order.ImmediateOrCancel, can: takes | expires | expiresAfterFill | prevents},
			{wire: "FOK", selfTradePrevention: "EXPIRE_MAKER", timeInForce: order.FillOrKill, can: takes | expires},
			{wire: "GTX", selfTradePrevention: "NONE", timeInForce: order.PostOnly, can: rests},
		} {
			for _, s := range []struct {
				wire    string
				side    order.Side
				updates []update
			}{
				{
					wire: "BUY", side: order.Buy,
					updates: []update{
						{
							name: "first taker fill", needs: takes, commission: "-0.1089",
							event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3630","ap":"3630","t":601`,
							exp: order.Detail{
								AverageExecutedPrice: 3630, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 363, Status: order.PartiallyFilled,
								Trades: []order.TradeHistory{{Price: 3630, Amount: 0.1, Fee: 0.1089, TID: "601"}},
							},
						},
						{
							name: "later taker fill", needs: takes, commission: "-0.1092",
							event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3640","ap":"3635","t":602`,
							exp: order.Detail{
								AverageExecutedPrice: 3635, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 727, Status: order.PartiallyFilled,
								Trades: []order.TradeHistory{{Price: 3640, Amount: 0.1, Fee: 0.1092, TID: "602"}},
							},
						},
						{
							name: "final taker fill", needs: takes, commission: "-0.219",
							event: `"x":"TRADE","X":"FILLED","l":"0.2","z":"0.4","L":"3650","ap":"3642.5","t":603`,
							exp: order.Detail{
								AverageExecutedPrice: 3642.5, ExecutedAmount: 0.4, Cost: 1457, Status: order.Filled,
								Trades: []order.TradeHistory{{Price: 3650, Amount: 0.2, Fee: 0.219, TID: "603"}},
							},
						},
						{
							name: "expired after a taker fill", needs: takes | expiresAfterFill, event: `"x":"EXPIRED","X":"EXPIRED","z":"0.1","ap":"3630",` + noFill,
							exp: order.Detail{AverageExecutedPrice: 3630, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 363, Status: order.Expired},
						},
						{
							name: "expired by self-trade prevention after a taker fill", needs: takes | prevents,
							event: `"x":"EXPIRED","X":"EXPIRED_IN_MATCH","z":"0.1","ap":"3630",` + noFill,
							exp:   order.Detail{AverageExecutedPrice: 3630, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 363, Status: order.Expired},
						},
						{
							name: "cancelled after a taker fill", needs: takes | rests, event: `"x":"CANCELED","X":"CANCELED","z":"0.1","ap":"3630",` + noFill,
							exp: order.Detail{AverageExecutedPrice: 3630, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 363, Status: order.Cancelled},
						},
						{
							name: "maker fill after a taker fill", needs: takes | rests, maker: true, commission: "-0.0366",
							event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3660","ap":"3645","t":608`,
							exp: order.Detail{
								AverageExecutedPrice: 3645, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 729, Status: order.PartiallyFilled,
								Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, Fee: 0.0366, TID: "608"}},
							},
						},
						{
							name: "later taker fill at the limit", needs: takes, commission: "-0.1098",
							event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3660","ap":"3645","t":609`,
							exp: order.Detail{
								AverageExecutedPrice: 3645, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 729, Status: order.PartiallyFilled,
								Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, Fee: 0.1098, TID: "609"}},
							},
						},
						{
							name: "final taker fill at the limit", needs: takes, commission: "-0.3294",
							event: `"x":"TRADE","X":"FILLED","l":"0.3","z":"0.4","L":"3660","ap":"3652.5","t":610`,
							exp: order.Detail{
								AverageExecutedPrice: 3652.5, ExecutedAmount: 0.4, Cost: 1461, Status: order.Filled,
								Trades: []order.TradeHistory{{Price: 3660, Amount: 0.3, Fee: 0.3294, TID: "610"}},
							},
						},
						{
							name: "taker fill with a fractional cost", needs: takes, commission: "-0.10971",
							event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3657","ap":"3657","t":622`,
							exp: order.Detail{
								AverageExecutedPrice: 3657, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 365.7, Status: order.PartiallyFilled,
								Trades: []order.TradeHistory{{Price: 3657, Amount: 0.1, Fee: 0.10971, TID: "622"}},
							},
						},
					},
				},
				{
					wire: "SELL", side: order.Sell,
					updates: []update{
						{
							name: "first taker fill", needs: takes, commission: "-0.1107",
							event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3690","ap":"3690","t":611`,
							exp: order.Detail{
								AverageExecutedPrice: 3690, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 369, Status: order.PartiallyFilled,
								Trades: []order.TradeHistory{{Price: 3690, Amount: 0.1, Fee: 0.1107, TID: "611"}},
							},
						},
						{
							name: "later taker fill", needs: takes, commission: "-0.1104",
							event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3680","ap":"3685","t":612`,
							exp: order.Detail{
								AverageExecutedPrice: 3685, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 737, Status: order.PartiallyFilled,
								Trades: []order.TradeHistory{{Price: 3680, Amount: 0.1, Fee: 0.1104, TID: "612"}},
							},
						},
						{
							name: "final taker fill", needs: takes, commission: "-0.2202",
							event: `"x":"TRADE","X":"FILLED","l":"0.2","z":"0.4","L":"3670","ap":"3677.5","t":613`,
							exp: order.Detail{
								AverageExecutedPrice: 3677.5, ExecutedAmount: 0.4, Cost: 1471, Status: order.Filled,
								Trades: []order.TradeHistory{{Price: 3670, Amount: 0.2, Fee: 0.2202, TID: "613"}},
							},
						},
						{
							name: "expired after a taker fill", needs: takes | expiresAfterFill, event: `"x":"EXPIRED","X":"EXPIRED","z":"0.1","ap":"3690",` + noFill,
							exp: order.Detail{AverageExecutedPrice: 3690, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 369, Status: order.Expired},
						},
						{
							name: "expired by self-trade prevention after a taker fill", needs: takes | prevents,
							event: `"x":"EXPIRED","X":"EXPIRED_IN_MATCH","z":"0.1","ap":"3690",` + noFill,
							exp:   order.Detail{AverageExecutedPrice: 3690, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 369, Status: order.Expired},
						},
						{
							name: "cancelled after a taker fill", needs: takes | rests, event: `"x":"CANCELED","X":"CANCELED","z":"0.1","ap":"3690",` + noFill,
							exp: order.Detail{AverageExecutedPrice: 3690, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 369, Status: order.Cancelled},
						},
						{
							name: "maker fill after a taker fill", needs: takes | rests, maker: true, commission: "-0.0366",
							event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3660","ap":"3675","t":618`,
							exp: order.Detail{
								AverageExecutedPrice: 3675, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 735, Status: order.PartiallyFilled,
								Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, Fee: 0.0366, TID: "618"}},
							},
						},
						{
							name: "later taker fill at the limit", needs: takes, commission: "-0.1098",
							event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.2","L":"3660","ap":"3675","t":619`,
							exp: order.Detail{
								AverageExecutedPrice: 3675, ExecutedAmount: 0.2, RemainingAmount: 0.2, Cost: 735, Status: order.PartiallyFilled,
								Trades: []order.TradeHistory{{Price: 3660, Amount: 0.1, Fee: 0.1098, TID: "619"}},
							},
						},
						{
							name: "final taker fill at the limit", needs: takes, commission: "-0.3294",
							event: `"x":"TRADE","X":"FILLED","l":"0.3","z":"0.4","L":"3660","ap":"3667.5","t":620`,
							exp: order.Detail{
								AverageExecutedPrice: 3667.5, ExecutedAmount: 0.4, Cost: 1467, Status: order.Filled,
								Trades: []order.TradeHistory{{Price: 3660, Amount: 0.3, Fee: 0.3294, TID: "620"}},
							},
						},
						{
							name: "taker fill with a fractional cost", needs: takes, commission: "-0.11001",
							event: `"x":"TRADE","X":"PARTIALLY_FILLED","l":"0.1","z":"0.1","L":"3667","ap":"3667","t":623`,
							exp: order.Detail{
								AverageExecutedPrice: 3667, ExecutedAmount: 0.1, RemainingAmount: 0.3, Cost: 366.7, Status: order.PartiallyFilled,
								Trades: []order.TradeHistory{{Price: 3667, Amount: 0.1, Fee: 0.11001, TID: "623"}},
							},
						},
					},
				},
			} {
				for _, reduceOnly := range []bool{false, true} {
					for _, u := range append(append([]update{accepted}, s.updates...), shared...) {
						if k.can&u.needs != u.needs {
							continue
						}
						for _, charged := range []bool{true, false} {
							name := k.wire + " " + k.selfTradePrevention + " " + s.wire
							if reduceOnly {
								name += " reduce-only"
							}
							name += " " + u.name
							if !charged {
								name += " without commission fields"
							}
							t.Run(name, func(t *testing.T) {
								t.Parallel()
								ex := newDerivativesTestExchange(t)
								var commission string
								if charged {
									commission = fmt.Sprintf(`"N":"USDT","n":%q,`, cmp.Or(u.commission, "0"))
								}
								event := fmt.Appendf(nil, `{"e":"ORDER_TRADE_UPDATE","E":1791300000401,"T":1791300000400,"o":{"s":"BTC-261030-85000-C","c":"gct-order","S":%q,"o":"LIMIT","f":%q,"q":"0.4","p":"3660",%s,"i":4611869636869226551,%s"T":1791300000400,"b":"0.9","a":"1.1","m":%t,"R":%t,"ot":"LIMIT","rp":"0","V":%q}}`,
									s.wire, k.wire, u.event, commission, u.maker, reduceOnly, k.selfTradePrevention)
								require.NoError(t, ex.processOptionsOrderTradeUpdate(t.Context(), event), "processOptionsOrderTradeUpdate must not error")
								d := relayedOrder(t, ex)
								exp := u.exp.Copy()
								exp.TimeInForce = k.timeInForce
								exp.ReduceOnly = reduceOnly
								exp.Price = 3660
								exp.Amount = 0.4
								exp.CostAsset = currency.USDT
								exp.Exchange = ex.Name
								exp.OrderID = "4611869636869226551"
								exp.ClientOrderID = "gct-order"
								exp.Type = order.Limit
								exp.Side = s.side
								exp.AssetType = asset.Options
								exp.Date = time.UnixMilli(1791300000400)
								exp.LastUpdated = exp.Date
								if exp.Status.IsInactive() {
									exp.CloseTime = exp.LastUpdated
								}
								exp.Pair = testOptionsPair
								if charged {
									exp.FeeAsset = currency.USDT
								}
								for i := range exp.Trades {
									exp.Trades[i].IsMaker = u.maker
									if charged {
										exp.Trades[i].FeeAsset = "USDT"
									} else {
										exp.Trades[i].Fee = 0
									}
								}
								fillTrades(&exp)
								assert.Equal(t, exp, d.Copy(), "processOptionsOrderTradeUpdate should relay the update's order with its own fill")
							})
						}
					}
				}
			}
		}
	})
}

func TestOptionsPayloadDecoding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		fixture string
		key     string
		target  any
		exp     any
	}{
		{
			name: "diff depth", fixture: "testdata/wsOptions.jsonl", key: "btc-261030-85000-c@depth@100ms", target: new(OptionsDepthUpdate),
			exp: &OptionsDepthUpdate{
				EventType: "depthUpdate", EventTime: fixtureTime(1791283337817), TransactionTime: fixtureTime(1791283337764), Symbol: "BTC-261030-85000-C",
				FirstUpdateID: 42788077974, FinalUpdateID: 42788078076, PreviousFinalUpdateID: 42788074837,
				Bids: orderbook.LevelsArrayPriceAmount{{Price: 3645, Amount: 2.17}},
				Asks: orderbook.LevelsArrayPriceAmount{{Price: 3675, Amount: 6.18}, {Price: 3680, Amount: 4.01}},
			},
		},
		{
			name: "ticker", fixture: "testdata/wsOptions.jsonl", key: "btc-261030-85000-c@optionTicker", target: new(OptionsTicker),
			exp: &OptionsTicker{
				EventType: "24hrTicker", EventTime: fixtureTime(1791283461766), Symbol: "BTC-261030-85000-C", PriceChange: -244, PriceChangePercent: -0.0625,
				WeightedAveragePrice: 3650.092, LastPrice: 3660, LastQuantity: 1.25, OpenPrice: 3904, HighPrice: 4085, LowPrice: 3540, TradingVolumeInContracts: 175,
				TradeAmountInQuoteAsset: 643766.05, StatisticsOpenTime: fixtureTime(1791201120000), StatisticsCloseTime: fixtureTime(1791283461766), FirstTradeID: 62,
				LastTradeID: 468, TotalNumberOfTrades: 407,
			},
		},
		{
			name: "trade", fixture: "testdata/wsOptions.jsonl", key: "btcusdt@optionTrade", target: new(WebsocketOptionsTrade),
			exp: &WebsocketOptionsTrade{
				EventType: "trade", EventTime: fixtureTime(1791283461747), TradeCompletedTime: fixtureTime(1791283461746), Symbol: "BTC-261030-85000-C",
				TradeID: 467, Price: 3660, Quantity: 1, TradeType: "MARKET", Direction: "BUY", IsBuyerMaker: true,
			},
		},
		{
			name: "kline", fixture: "testdata/wsOptions.jsonl", key: "btc-261030-85000-c@kline_1m", target: new(OptionsKline),
			exp: &OptionsKline{
				EventType: "kline", EventTime: fixtureTime(1791283502013), Symbol: "BTC-261030-85000-C",
				Kline: OptionsCandle{
					StartTime: fixtureTime(1791283440000), EndTime: fixtureTime(1791283499999), Symbol: "BTC-261030-85000-C", CandlePeriod: "1m",
					FirstTradeID: -1, LastTradeID: -1, Open: 3610, Close: 3615, High: 3620, Low: 3605, VolumeInContracts: 1.2, NumberOfTrades: 2, IsCompleted: true,
					CompletedTradeAmountInQuoteAsset: 4335, TakerCompletedTradeVolumeInContracts: 0.8, TakerTradeAmountInQuoteAsset: 2892,
				},
			},
		},
		{
			name: "balance and position update", fixture: "testdata/wsOptionsUserData.jsonl", key: "BALANCE_POSITION_UPDATE", target: new(OptionsBalancePositionUpdate),
			exp: &OptionsBalancePositionUpdate{
				EventType: "BALANCE_POSITION_UPDATE", EventTime: fixtureTime(1762917544216), TransactionTime: fixtureTime(1762917544206), EventReasonType: "ORDER",
				Balances:  []OptionsBalanceUpdate{{MarginAsset: currency.USDT, AccountBalance: 10000471.379409, BalanceChange: -120.5}},
				Positions: []OptionsPositionUpdate{{Symbol: "BTC-261030-85000-C", PositionQuantity: -0.1, PositionValue: -366, AverageEntryPrice: 3660}},
			},
		},
		{
			name: "order trade update", fixture: "testdata/wsOptionsUserData.jsonl", key: "ORDER_TRADE_UPDATE", target: new(OptionsOrderTradeUpdate),
			exp: &OptionsOrderTradeUpdate{
				EventType: "ORDER_TRADE_UPDATE", EventTime: fixtureTime(1762917544216), TransactionTime: fixtureTime(1762917544206),
				Order: OptionsOrderTradeUpdateOrder{
					Symbol: "BTC-261030-85000-C", ClientOrderID: "TEST", Side: "SELL", OrderType: "LIMIT", TimeInForce: "GTC", OriginalQuantity: 0.2,
					OriginalPrice: 3660, AveragePrice: 3660, ExecutionType: "TRADE", OrderStatus: "PARTIALLY_FILLED", OrderID: 4611869636869226548,
					OrderLastFilledQuantity: 0.1, OrderFilledAccumulatedQuantity: 0.1, LastFilledPrice: 3660, CommissionAsset: currency.USDT, Commission: -0.0732,
					OrderTradeTime: fixtureTime(1762917544206), TradeID: 467, BidsQuantity: 0.1, AskQuantity: 0.3, IsMaker: true, IsReduceOnly: true,
					OriginalOrderType: "LIMIT", RealisedProfit: 1.5, SelfTradePreventionMode: "EXPIRE_BOTH",
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.NoErrorf(t, json.Unmarshal(fixtureFrameData(t, tc.fixture, tc.key), tc.target), "Unmarshal must not error for the %s", tc.name)
			assert.Equalf(t, tc.exp, tc.target, "the %s should decode every field", tc.name)
		})
	}
}

func TestProcessOptionsBalancePositionUpdate(t *testing.T) {
	t.Parallel()
	const balance, position = `{"a":"BTC","b":"3","bc":"1"}`, `{"s":"BTC-261030-85000-C","c":"1","p":"500","a":"500"}`
	update := func(balances, positions string) []byte {
		return fmt.Appendf(nil, `{"e":"BALANCE_POSITION_UPDATE","E":1791300000002,"T":1791300000001,"m":"ORDER","B":[%s],"P":[%s]}`, balances, positions)
	}
	for _, tc := range []struct {
		name, balances, positions string
		relayed                   []any
	}{
		{"balance and position", balance, position, []any{new(OptionsBalancePositionUpdate), []futures.Position{}}},
		{"balance alone", balance, "", []any{new(OptionsBalancePositionUpdate)}},
		{"position alone", "", position, []any{[]futures.Position{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testEventLeavesBalances(t, asset.Options, func(ctx context.Context, ex *Exchange) error {
				return ex.processOptionsBalancePositionUpdate(ctx, update(tc.balances, tc.positions))
			}, tc.relayed...)
		})
	}
	t.Run("consumer changing the event", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		var relayed OptionsBalanceUpdate
		testConsumerChangesEvent(t, ex, func(event *OptionsBalancePositionUpdate) {
			relayed = event.Balances[0]
			// The race detector misses what clear writes
			event.Balances[0], event.Positions[0] = OptionsBalanceUpdate{}, OptionsPositionUpdate{}
			*event = OptionsBalancePositionUpdate{}
		}, func() error {
			return ex.processOptionsBalancePositionUpdate(t.Context(), update(balance, position))
		})
		assert.Equal(t, OptionsBalanceUpdate{MarginAsset: currency.BTC, AccountBalance: 3, BalanceChange: 1}, relayed, "the event should be relayed with its balances")
	})
	t.Run("closed, long and short positions", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		require.NoError(t, ex.processOptionsBalancePositionUpdate(t.Context(), update("", `{"s":"BTC-261030-90000-P","c":"0","p":"0","a":"0"},`+position+`,{"s":"BTC-261030-95000-C","c":"-2","p":"-800","a":"400"}`)), "processOptionsBalancePositionUpdate must not error")
		payloads := relayedPayloads(ex)
		require.Len(t, payloads, 1, "processOptionsBalancePositionUpdate must relay the positions together")
		positions, ok := payloads[0].([]futures.Position)
		require.True(t, ok, "processOptionsBalancePositionUpdate must relay positions")
		require.Len(t, positions, 3, "processOptionsBalancePositionUpdate must relay each position")
		assert.Equal(t, order.Closed, positions[0].Status, "a position without a quantity should be relayed as closed")
		assert.Equal(t, "BTC-261030-90000-P", positions[0].Pair.String(), "a closed position should be relayed under its own pair")
		for i, exp := range []struct {
			pair                  string
			side                  order.Side
			size, price, notional float64
		}{
			{"BTC-261030-85000-C", order.Long, 1, 500, 500},
			{"BTC-261030-95000-C", order.Short, 2, 400, 800},
		} {
			position := positions[i+1]
			assert.Equal(t, order.Open, position.Status, "a position with a quantity should be relayed as open")
			assert.Equal(t, exp.pair, position.Pair.String(), "a position should be relayed under its own pair")
			assert.Equal(t, exp.side, position.LatestDirection, "a position should be relayed with the direction of its quantity's sign")
			assert.Equal(t, exp.size, position.LatestSize.InexactFloat64(), "a position should be relayed with its quantity's magnitude")
			assert.Equal(t, exp.price, position.OpeningPrice.InexactFloat64(), "a position should be relayed with its average entry price")
			assert.Equal(t, exp.notional, position.NotionalSize.InexactFloat64(), "a position should be relayed with its value's magnitude")
		}
	})
	t.Run("full relay", func(t *testing.T) {
		t.Parallel()
		ex := newDerivativesTestExchange(t)
		testFullRelay(t, ex, func(ctx context.Context) error {
			return ex.processOptionsBalancePositionUpdate(ctx, update(balance, position))
		}, new(OptionsBalancePositionUpdate), []futures.Position{})
		testFullRelay(t, ex, func(ctx context.Context) error {
			return ex.processOptionsBalancePositionUpdate(ctx, update(balance, ""))
		}, new(OptionsBalancePositionUpdate))
	})
}
