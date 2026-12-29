package gate

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestProcessOptionsContractTickers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		payload string
		wantErr bool
	}{
		{
			name:    "mocked mark and index prices",
			payload: `{"name":"BTC_USDT-20261225-100000-C","last_price":"118.4","mark_price":"118.35","index_price":"100000.25"}`,
		},
		{
			name:    "mocked malformed response",
			payload: `{`,
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			err := ex.processOptionsContractTickers(t.Context(), []byte(tc.payload))
			if tc.wantErr {
				require.Error(t, err, "malformed response must fail")
				return
			}
			require.NoError(t, err, "options ticker processing must succeed")
			select {
			case msg := <-ex.Websocket.DataHandler.C:
				got, ok := msg.Data.(*ticker.Price)
				require.True(t, ok, "message must contain a ticker price")
				assert.Equal(t, 118.35, got.MarkPrice, "mark price should match")
				assert.Equal(t, 100000.25, got.IndexPrice, "index price should match")
				assert.Equal(t, asset.Options, got.AssetType, "asset should be options")
				assert.Equal(t, currency.NewPairWithDelimiter("BTC", "USDT-20261225-100000-C", currency.UnderscoreDelimiter), got.Pair, "contract should match")
			default:
				require.Fail(t, "options ticker must be emitted")
			}
		})
	}
}

func TestProcessResponse(t *testing.T) {
	t.Parallel()

	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")

	var malformed websocketResponse[[]*WebsocketPositionClose]
	require.Error(t, ex.processResponse(t.Context(), []byte(`{`), &malformed), "processResponse must error on malformed JSON")

	var data websocketResponse[[]*WebsocketPositionClose]
	require.NoError(t, ex.processResponse(t.Context(), []byte(`{"time":1541505434,"channel":"options.position_closes","event":"update","result":[{"contract":"BTC_USDT-20211130-65000-C","pnl":-0.0001,"side":"long","text":"web","time_ms":1547198562123,"user":"9xxx","settle_size":"1","underlying":"BTC_USDT"}]}`), &data), "processResponse must not error")
	select {
	case msg := <-ex.Websocket.DataHandler.C:
		exp := &websocketResponse[[]*WebsocketPositionClose]{
			Time:    types.Time(time.Unix(1541505434, 0)),
			Channel: "options.position_closes",
			Event:   "update",
			Result: []*WebsocketPositionClose{{
				Contract:      currency.NewPairWithDelimiter("BTC", "USDT-20211130-65000-C", currency.UnderscoreDelimiter),
				ProfitAndLoss: -0.0001,
				Side:          "long",
				Text:          "web",
				Time:          types.Time(time.UnixMilli(1547198562123)),
				User:          "9xxx",
				SettleSize:    1,
				Underlying:    "BTC_USDT",
			}},
		}
		assert.Equal(t, exp, msg.Data, "processResponse should relay the decoded payload")
	default:
		require.Fail(t, "processResponse must relay the decoded payload")
	}
}

func TestProcessOptionsCandlestickPushData(t *testing.T) {
	t.Parallel()

	t.Run("malformed push", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		assert.Error(t, ex.processOptionsCandlestickPushData(t.Context(), []byte(`{`)), "processOptionsCandlestickPushData should reject malformed JSON")
		assert.Empty(t, ex.Websocket.DataHandler.C, "processOptionsCandlestickPushData should not relay a malformed push")
	})

	for _, tc := range []struct {
		name        string
		subscribed  string
		err         error
		errContains string
	}{
		{name: "name without a contract", subscribed: "10s", errContains: "malformed options candlestick websocket push data"},
		{name: "unknown interval", subscribed: "9x_BTC_USDT-20211231-59800-C", err: kline.ErrInvalidInterval},
		{name: "invalid contract", subscribed: "10s__", err: currency.ErrCreatingPair},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			err := ex.processOptionsCandlestickPushData(t.Context(), []byte(`{"time":1630650451,"channel":"options.contract_candlesticks","event":"update","result":[{"t":1639039260,"v":100,"c":"1042.5","h":"1043","l":"1040","o":"1041.4","a":"2.5","n":"`+tc.subscribed+`"}]}`))
			if tc.errContains != "" {
				assert.ErrorContains(t, err, tc.errContains, "processOptionsCandlestickPushData should reject a name it cannot split")
			} else {
				assert.ErrorIs(t, err, tc.err, "processOptionsCandlestickPushData should return the expected error")
			}
			assert.Empty(t, ex.Websocket.DataHandler.C, "processOptionsCandlestickPushData should not relay a rejected candle")
		})
	}

	for _, tc := range []struct {
		name    string
		channel string
		subject string
		pair    currency.Pair
	}{
		{name: "contract candle", channel: optionsContractCandlesticksChannel, subject: "BTC_USDT-20211231-59800-C", pair: currency.NewPairWithDelimiter("BTC", "USDT-20211231-59800-C", currency.UnderscoreDelimiter)},
		{name: "underlying candle", channel: optionsUnderlyingCandlesticksChannel, subject: "BTC_USDT", pair: currency.NewPairWithDelimiter("BTC", "USDT", currency.UnderscoreDelimiter)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			push := `{"time":1630650451,"channel":"` + tc.channel + `","event":"update","result":[{"t":1639039260,"v":100,"c":"1042.5","h":"1043","l":"1040","o":"1041.4","a":"2.5","n":"10s_` + tc.subject + `"}]}`
			require.NoError(t, ex.processOptionsCandlestickPushData(t.Context(), []byte(push)), "processOptionsCandlestickPushData must not error")
			require.Len(t, ex.Websocket.DataHandler.C, 1, "processOptionsCandlestickPushData must relay the candle")
			exp := []kline.Item{{
				Pair:     tc.pair,
				Asset:    asset.Options,
				Exchange: ex.Name,
				Interval: kline.TenSecond,
				Candles:  []kline.Candle{{Time: time.Unix(1639039260, 0), Open: 1041.4, Close: 1042.5, High: 1043, Low: 1040, Volume: 2.5}},
			}}
			assert.Equal(t, exp, (<-ex.Websocket.DataHandler.C).Data, "processOptionsCandlestickPushData should relay the candle with its amount as the volume")
		})
	}
}

func TestGenerateOptionsPayload(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.API.AuthenticatedWebsocketSupport = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	contract := currency.NewPairWithDelimiter("BTC", "USDT-20211130-65000-C", currency.UnderscoreDelimiter)

	_, err := ex.generateOptionsPayload(t.Context(), subscribeEvent, nil)
	require.ErrorIs(t, err, errNoChannelsSupplied, "generateOptionsPayload must reject an empty list")
	_, err = ex.generateOptionsPayload(t.Context(), subscribeEvent, subscription.List{{Channel: optionsTradesChannel, Pairs: currency.Pairs{contract, contract}}})
	require.ErrorIs(t, err, subscription.ErrNotSinglePair, "generateOptionsPayload must reject a subscription to several contracts")

	for _, tc := range []struct {
		name    string
		channel string
		pair    currency.Pair
		params  map[string]any
		payload []string
		auth    bool
		err     error
		errText string
	}{
		{name: "contract channel", channel: optionsTradesChannel, pair: contract, payload: []string{"BTC_USDT-20211130-65000-C"}},
		{name: "underlying channel", channel: optionsUnderlyingTickersChannel, pair: contract, payload: []string{"BTC_USDT"}},
		{name: "underlying channel without an underlying", channel: optionsUnderlyingPriceChannel, pair: currency.Pair{Base: currency.BTC}, errText: "invalid currency pair"},
		{name: "balances", channel: optionsBalancesChannel, pair: contract, params: map[string]any{"user_id": uint64(666)}, payload: []string{"666"}, auth: true},
		{name: "user channel", channel: optionsOrdersChannel, pair: contract, params: map[string]any{"user_id": uint64(666)}, payload: []string{"666", "BTC_USDT-20211130-65000-C"}, auth: true},
		{name: "user channel without a user ID", channel: optionsOrdersChannel, pair: contract, err: errUserIDRequired},
		{name: "balances without a user ID", channel: optionsBalancesChannel, pair: contract, err: errUserIDRequired},
		{name: "user trades with a mistyped user ID", channel: optionsUserTradesChannel, pair: contract, params: map[string]any{"user_id": "666"}, err: errUserIDRequired},
		{name: "liquidates without a user ID", channel: optionsLiquidatesChannel, pair: contract, err: errUserIDRequired},
		{name: "user settlements without a user ID", channel: optionsUserSettlementChannel, pair: contract, err: errUserIDRequired},
		{name: "position closes without a user ID", channel: optionsPositionCloseChannel, pair: contract, err: errUserIDRequired},
		{name: "positions without a user ID", channel: optionsPositionsChannel, pair: contract, err: errUserIDRequired},
		{name: "order book", channel: optionsOrderbookChannel, pair: contract, params: map[string]any{"accuracy": "0", "level": "20"}, payload: []string{"BTC_USDT-20211130-65000-C", "20", "0"}},
		{name: "order book without accuracy", channel: optionsOrderbookChannel, pair: contract, params: map[string]any{"level": "20"}, err: orderbook.ErrOrderbookInvalid},
		{name: "order book without level", channel: optionsOrderbookChannel, pair: contract, params: map[string]any{"accuracy": "0"}, err: orderbook.ErrOrderbookInvalid},
		{name: "order book update", channel: optionsOrderbookUpdateChannel, pair: contract, params: map[string]any{"interval": kline.HundredMilliseconds, "level": 20}, payload: []string{"BTC_USDT-20211130-65000-C", "100ms", "20"}},
		{name: "order book update without level", channel: optionsOrderbookUpdateChannel, pair: contract, params: map[string]any{"interval": kline.HundredMilliseconds}, payload: []string{"BTC_USDT-20211130-65000-C", "100ms"}},
		{name: "order book update without interval", channel: optionsOrderbookUpdateChannel, pair: contract, err: orderbook.ErrOrderbookInvalid},
		{name: "order book update with an unsupported interval", channel: optionsOrderbookUpdateChannel, pair: contract, params: map[string]any{"interval": kline.ThreeMin}, err: kline.ErrUnsupportedInterval},
		{name: "contract candles", channel: optionsContractCandlesticksChannel, pair: contract, params: map[string]any{"interval": kline.FiveMin}, payload: []string{"5m", "BTC_USDT-20211130-65000-C"}},
		{name: "underlying candles", channel: optionsUnderlyingCandlesticksChannel, pair: contract, params: map[string]any{"interval": kline.FiveMin}, payload: []string{"5m", "BTC_USDT"}},
		{name: "candles without interval", channel: optionsContractCandlesticksChannel, pair: contract, errText: "missing options underlying candlesticks interval"},
		{name: "candles with an unsupported interval", channel: optionsContractCandlesticksChannel, pair: contract, params: map[string]any{"interval": kline.ThreeMin}, err: kline.ErrUnsupportedInterval},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payloads, err := ex.generateOptionsPayload(t.Context(), subscribeEvent, subscription.List{{Channel: tc.channel, Pairs: currency.Pairs{tc.pair}, Asset: asset.Options, Params: tc.params}})
			switch {
			case tc.errText != "":
				require.ErrorContains(t, err, tc.errText, "generateOptionsPayload must return the expected error")
				return
			default:
				require.ErrorIs(t, err, tc.err, "generateOptionsPayload must return the expected error")
				if tc.err != nil {
					return
				}
			}
			require.Len(t, payloads, 1, "generateOptionsPayload must return one payload")
			assert.Equal(t, tc.channel, payloads[0].Channel, "generateOptionsPayload should name the channel")
			assert.Equal(t, subscribeEvent, payloads[0].Event, "generateOptionsPayload should set the event")
			assert.Equal(t, tc.payload, payloads[0].Payload, "generateOptionsPayload should build the payload")
			if !tc.auth {
				assert.Nil(t, payloads[0].Auth, "generateOptionsPayload should not sign a public channel")
				return
			}
			require.NotNil(t, payloads[0].Auth, "generateOptionsPayload must sign a user channel")
			assert.Equal(t, "mock-api-key", payloads[0].Auth.Key, "generateOptionsPayload should sign with the API key")
		})
	}

	noCredentials := new(Exchange)
	require.NoError(t, testexch.Setup(noCredentials), "Setup must not error")
	_, err = noCredentials.generateOptionsPayload(t.Context(), subscribeEvent, subscription.List{{Channel: optionsOrdersChannel, Pairs: currency.Pairs{contract}, Asset: asset.Options, Params: map[string]any{"user_id": uint64(666)}}})
	assert.Error(t, err, "generateOptionsPayload should need credentials to sign a user channel")
}

func TestGenerateOptionsDefaultSubscriptions(t *testing.T) {
	t.Parallel()

	t.Run("disabled asset skipped before authentication", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		ex.API.AuthenticatedWebsocketSupport = true
		ex.Websocket.SetAuthenticatedWebsocketSupport(true)

		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Options, false), "SetAssetEnabled must not error")
		got, err := ex.GenerateOptionsDefaultSubscriptions(t.Context())
		require.NoError(t, err, "GenerateOptionsDefaultSubscriptions must not error for disabled asset")
		require.Empty(t, got, "disabled options asset must not generate subscriptions")
		require.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "authenticated endpoints must not be changed when disabled options are skipped before auth")
	})

	ex := newIsolatedExchange(t)
	ex.Websocket.SetAuthenticatedWebsocketSupport(true)
	subs, err := ex.GenerateOptionsDefaultSubscriptions(t.Context())
	require.NoError(t, err, "GenerateOptionsDefaultSubscriptions must not error")
	require.NotEmpty(t, subs, "public options subscriptions must be generated")
	for _, sub := range subs {
		assert.False(t, sub.Authenticated, "public generation should not include signed channels")
		assert.NotContains(t, sub.Params, "user_id", "public generation should not require an account ID")
	}
}

func TestGenerateOptionsSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newIsolatedExchange(t)
	subs, err := ex.generateOptionsSubscriptions([]string{optionsBalancesChannel}, 42)
	require.NoError(t, err, "generation must succeed")
	require.NotEmpty(t, subs, "signed subscriptions must be generated")
	for _, sub := range subs {
		assert.True(t, sub.Authenticated, "signed subscriptions should be marked authenticated")
		assert.Equal(t, uint64(42), sub.Params["user_id"], "account ID should be preserved")
	}
}

func TestGenerateOptionsAccountSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newIsolatedExchange(t)
	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, ex)
	}
	ex.Websocket.SetAuthenticatedWebsocketSupport(true)
	subs, err := ex.generateOptionsAccountSubscriptions(t.Context())
	require.NoError(t, err, "private generation must succeed")
	var userChannels int
	for _, s := range subs {
		if s.Channel != optionsUserTradesChannel && s.Channel != optionsBalancesChannel {
			continue
		}
		userChannels++
		assert.True(t, s.Authenticated, "private generation should mark signed channels")
		userID, ok := s.Params["user_id"].(uint64)
		require.Truef(t, ok, "generateOptionsAccountSubscriptions must set a user ID for %s", s.Channel)
		if mockTests {
			assert.Equalf(t, uint64(666), userID, "generateOptionsAccountSubscriptions should use the options account's user ID for %s", s.Channel)
		}
	}
	assert.NotZero(t, userChannels, "generateOptionsAccountSubscriptions should add the authenticated channels")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = ex.generateOptionsAccountSubscriptions(ctx)
	assert.ErrorIs(t, err, context.Canceled, "private generation should request the options account under the context it is given")
	ex.Websocket.SetAuthenticatedWebsocketSupport(false)
	subs, err = ex.generateOptionsAccountSubscriptions(t.Context())
	require.NoError(t, err, "disabled private support must skip the lookup")
	assert.Empty(t, subs, "disabled private support should not produce signed subscriptions")
}

func TestProcessOptionsTradesPushData(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.SetTradeFeedStatus(false)
	ex.SetSaveTradeDataStatus(false)
	require.NoError(t, ex.processOptionsTradesPushData([]byte(`{`)), "processOptionsTradesPushData must ignore pushes while the trade feed and saving are off")
	ex.SetTradeFeedStatus(true)
	assert.Error(t, ex.processOptionsTradesPushData([]byte(`{`)), "processOptionsTradesPushData should reject malformed JSON")
	ex.Websocket.Trade.Setup(true, ex.Websocket.DataHandler)
	// Gate signs the size by the taker's side, so a negative size is a taker sell
	require.NoError(t, ex.processOptionsTradesPushData([]byte(`{"time":1630576356,"channel":"options.trades","event":"update","result":[{"id":1,"create_time":1639144526,"create_time_ms":1639144526597,"contract":"BTC_USDT-20211231-59800-C","size":-1,"price":"0.1","underlying":"BTC_USDT","is_call":true},{"id":2,"create_time_ms":1639144527597,"contract":"BTC_USDT-20211231-59800-C","size":3,"price":"0.2","underlying":"BTC_USDT","is_call":true}]}`)), "processOptionsTradesPushData must not error")
	require.Len(t, ex.Websocket.DataHandler.C, 1, "processOptionsTradesPushData must relay the trades")
	contract := currency.NewPairWithDelimiter("BTC", "USDT-20211231-59800-C", currency.UnderscoreDelimiter)
	exp := []trade.Data{
		{TID: "1", Exchange: ex.Name, CurrencyPair: contract, AssetType: asset.Options, Side: order.Sell, Price: 0.1, Amount: 1, Timestamp: time.UnixMilli(1639144526597)},
		{TID: "2", Exchange: ex.Name, CurrencyPair: contract, AssetType: asset.Options, Side: order.Buy, Price: 0.2, Amount: 3, Timestamp: time.UnixMilli(1639144527597)},
	}
	assert.Equal(t, exp, (<-ex.Websocket.DataHandler.C).Data, "processOptionsTradesPushData should relay the taker side and an unsigned amount")
}

func TestProcessOptionsOrderPushData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		size float64
		side order.Side
	}{
		{name: "a bid filled over three pushes keeps no remainder in the order store", size: 10, side: order.Long},
		{name: "an ask filled over three pushes keeps no remainder in the order store", size: -10, side: order.Short},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			var stored order.Detail
			// Gate signs an ask's remainder as it signs its size
			for i, push := range []struct {
				left             float64
				status, finishAs string
				executed         float64
			}{
				{left: tc.size, status: "open"},
				{left: tc.size * 0.4, status: "open", executed: 6},
				{status: "finished", finishAs: "filled", executed: 10},
			} {
				data := fmt.Sprintf(`{"time":1630654851,"channel":"options.orders","event":"update","result":[{"contract":"BTC_USDT-20211130-65000-C","create_time":1637897000,"id":106,"price":100,"size":%v,"left":%v,"status":%q,"finish_as":%q,"user":"9xxx","time_ms":1637897000123}]}`, tc.size, push.left, push.status, push.finishAs)
				require.NoErrorf(t, ex.processOptionsOrderPushData(t.Context(), []byte(data)), "processOptionsOrderPushData must not error for push %d", i)
				require.Lenf(t, ex.Websocket.DataHandler.C, 1, "processOptionsOrderPushData must relay push %d", i)
				details, ok := (<-ex.Websocket.DataHandler.C).Data.([]order.Detail)
				require.Truef(t, ok, "processOptionsOrderPushData must relay order details for push %d", i)
				require.Lenf(t, details, 1, "processOptionsOrderPushData must relay one order for push %d", i)
				assert.Equalf(t, tc.side, details[0].Side, "processOptionsOrderPushData should relay the side of push %d", i)
				assert.Equalf(t, push.executed, details[0].ExecutedAmount, "processOptionsOrderPushData should relay the executed amount of push %d", i)
				assert.Zerof(t, details[0].RemainingAmount, "processOptionsOrderPushData should relay no remainder for push %d", i)
				if i == 0 {
					stored = details[0]
					continue
				}
				require.NoErrorf(t, stored.UpdateOrderFromDetail(&details[0]), "UpdateOrderFromDetail must not error for push %d", i)
			}
			assert.Equal(t, order.Filled, stored.Status, "the stored order should be filled")
			assert.Equal(t, 10.0, stored.ExecutedAmount, "the stored order should be fully executed")
			assert.Zero(t, stored.RemainingAmount, "the stored order should keep no remainder")
		})
	}
	t.Run("order fields", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		push := func(fields string) []byte {
			return []byte(`{"time":1630654851,"channel":"options.orders","event":"update","result":[{"contract":"BTC_USDT-20211130-65000-C","create_time":1637897000,"id":106,"size":10,"left":4,"status":"open","user":"9xxx","time_ms":1637897000123,` + fields + `}]}`)
		}
		// The orders in one push differ in every field read from the push and take every status and time in force
		// branch after the first, so each is read from its own order
		orders := []byte(`{"time":1630654851,"channel":"options.orders","event":"update","result":[` +
			`{"contract":"BTC_USDT-20211130-65000-C","create_time":1637897000,"id":106,"size":10,"left":4,"status":"finished","finish_as":"","user":"9xxx","time_ms":1637897000123,"price":100,"fill_price":90,"is_reduce_only":true,"text":"t-probe"},` +
			`{"contract":"BTC_USDT-20211130-75000-P","create_time":1637897001,"id":107,"size":-5,"left":-2,"status":"open","user":"9yyy","time_ms":1637897001123,"price":0,"fill_price":110,"tif":"ioc","is_reduce_only":false,"text":"t-other"},` +
			`{"contract":"BTC_USDT-20211130-70000-C","create_time":1637897002,"id":108,"size":3,"left":0,"status":"finished","finish_as":"filled","user":"9zzz","time_ms":1637897002123,"price":50,"fill_price":45,"tif":"poc","is_reduce_only":true,"text":"web"}]}`)
		require.NoError(t, ex.processOptionsOrderPushData(t.Context(), orders), "processOptionsOrderPushData must not error")
		require.Len(t, ex.Websocket.DataHandler.C, 1, "processOptionsOrderPushData must relay the orders")
		exp := []order.Detail{{
			Amount:               10,
			Exchange:             ex.Name,
			OrderID:              "106",
			ClientOrderID:        "t-probe",
			Side:                 order.Long,
			Type:                 order.Limit,
			TimeInForce:          order.GoodTillCancel,
			ReduceOnly:           true,
			Status:               order.Cancelled,
			Pair:                 currency.NewPairWithDelimiter("BTC", "USDT-20211130-65000-C", currency.UnderscoreDelimiter),
			Date:                 time.Unix(1637897000, 0),
			LastUpdated:          time.UnixMilli(1637897000123),
			ExecutedAmount:       6,
			Price:                100,
			AverageExecutedPrice: 90,
			AssetType:            asset.Options,
			AccountID:            "9xxx",
		}, {
			Amount:               5,
			Exchange:             ex.Name,
			OrderID:              "107",
			ClientOrderID:        "t-other",
			Side:                 order.Short,
			Type:                 order.Market,
			TimeInForce:          order.ImmediateOrCancel,
			Status:               order.Open,
			Pair:                 currency.NewPairWithDelimiter("BTC", "USDT-20211130-75000-P", currency.UnderscoreDelimiter),
			Date:                 time.Unix(1637897001, 0),
			LastUpdated:          time.UnixMilli(1637897001123),
			ExecutedAmount:       3,
			AverageExecutedPrice: 110,
			AssetType:            asset.Options,
			AccountID:            "9yyy",
		}, {
			Amount:               3,
			Exchange:             ex.Name,
			OrderID:              "108",
			Side:                 order.Long,
			Type:                 order.Limit,
			TimeInForce:          order.PostOnly,
			ReduceOnly:           true,
			Status:               order.Filled,
			Pair:                 currency.NewPairWithDelimiter("BTC", "USDT-20211130-70000-C", currency.UnderscoreDelimiter),
			Date:                 time.Unix(1637897002, 0),
			LastUpdated:          time.UnixMilli(1637897002123),
			ExecutedAmount:       3,
			Price:                50,
			AverageExecutedPrice: 45,
			AssetType:            asset.Options,
			AccountID:            "9zzz",
		}}
		assert.Equal(t, exp, (<-ex.Websocket.DataHandler.C).Data, "processOptionsOrderPushData should relay each order's fill price, type, time in force, reduce-only flag and client order ID")

		require.NoError(t, ex.processOptionsOrderPushData(t.Context(), push(`"price":100,"text":"web"`)), "processOptionsOrderPushData must not error without a time in force")
		require.Len(t, ex.Websocket.DataHandler.C, 1, "processOptionsOrderPushData must relay the order without a time in force")
		details, ok := (<-ex.Websocket.DataHandler.C).Data.([]order.Detail)
		require.True(t, ok, "processOptionsOrderPushData must relay order details")
		require.Len(t, details, 1, "processOptionsOrderPushData must relay one order")
		assert.Equal(t, order.GoodTillCancel, details[0].TimeInForce, "processOptionsOrderPushData should default a missing time in force to good till cancel")
		assert.Equal(t, order.Limit, details[0].Type, "processOptionsOrderPushData should relay a priced order as a limit order")
		assert.Empty(t, details[0].ClientOrderID, "processOptionsOrderPushData should relay no client order ID for text Gate set")

		assert.ErrorIs(t, ex.processOptionsOrderPushData(t.Context(), push(`"price":100,"tif":"bogus"`)), order.ErrUnsupportedTimeInForce, "processOptionsOrderPushData should reject an unknown time in force")
		assert.Empty(t, ex.Websocket.DataHandler.C, "processOptionsOrderPushData should not relay a rejected push")
	})
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	assert.Error(t, ex.processOptionsOrderPushData(t.Context(), []byte(`{`)), "processOptionsOrderPushData should reject malformed JSON")
	assert.ErrorContains(t, ex.processOptionsOrderPushData(t.Context(), []byte(`{"time":1630654851,"channel":"options.orders","event":"update","result":[{"id":106,"status":"bogus"}]}`)), "unrecognised order status", "processOptionsOrderPushData should reject an unknown status")
	require.Empty(t, ex.Websocket.DataHandler.C, "processOptionsOrderPushData must not relay a rejected push")
	contract := currency.NewPairWithDelimiter("BTC", "USDT-20211130-65000-C", currency.UnderscoreDelimiter)
	ctx := t.Context()
	// Cases share ex's relay and run in order
	for _, tc := range []struct {
		name     string
		order    string
		status   order.Status
		side     order.Side
		executed float64
	}{
		{name: "open bid", order: `"size":10,"left":4,"status":"open","finish_as":""`, status: order.Open, side: order.Long, executed: 6},
		{name: "filled ask", order: `"size":-10,"left":0,"status":"finished","finish_as":"filled"`, status: order.Filled, side: order.Short, executed: 10},
		{name: "cancelled ask", order: `"size":-10,"left":-7,"status":"finished","finish_as":"cancelled"`, status: order.Cancelled, side: order.Short, executed: 3},
		{name: "market maker protection", order: `"size":5,"left":5,"status":"finished","finish_as":"mmp_cancelled"`, status: order.Cancelled, side: order.Long},
		{name: "finished without finish_as", order: `"size":5,"left":5,"status":"finished","finish_as":""`, status: order.Cancelled, side: order.Long},
	} {
		push := `{"time":1630654851,"channel":"options.orders","event":"update","result":[{"contract":"BTC_USDT-20211130-65000-C","create_time":1637897000,"fill_price":0,"id":106,"is_close":false,"is_liq":false,"is_reduce_only":false,"price":100,"text":"-","tif":"gtc","underlying":"BTC_USDT","user":"9xxx","time_ms":1637897000123,` + tc.order + `}]}`
		t.Run(tc.name, func(t *testing.T) {
			require.NoErrorf(t, ex.processOptionsOrderPushData(ctx, []byte(push)), "processOptionsOrderPushData must not error for %s", tc.name)
			require.Lenf(t, ex.Websocket.DataHandler.C, 1, "processOptionsOrderPushData must relay the %s order", tc.name)
			amount := 10.0
			if tc.name == "market maker protection" || tc.name == "finished without finish_as" {
				amount = 5
			}
			exp := []order.Detail{{
				Amount:         amount,
				Exchange:       ex.Name,
				OrderID:        "106",
				Side:           tc.side,
				Type:           order.Limit,
				TimeInForce:    order.GoodTillCancel,
				Status:         tc.status,
				Pair:           contract,
				Date:           time.Unix(1637897000, 0),
				LastUpdated:    time.UnixMilli(1637897000123),
				ExecutedAmount: tc.executed,
				Price:          100,
				AssetType:      asset.Options,
				AccountID:      "9xxx",
			}}
			assert.Equalf(t, exp, (<-ex.Websocket.DataHandler.C).Data, "processOptionsOrderPushData should relay the %s order", tc.name)
		})
	}
}

func TestProcessOptionsUserTradesPushData(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.SetFillsFeedStatus(false)
	require.NoError(t, ex.processOptionsUserTradesPushData([]byte(`{`)), "processOptionsUserTradesPushData must ignore pushes while the fills feed is off")
	ex.SetFillsFeedStatus(true)
	assert.Error(t, ex.processOptionsUserTradesPushData([]byte(`{`)), "processOptionsUserTradesPushData should reject malformed JSON")
	ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
	// The size is signed by the user's side of the trade
	require.NoError(t, ex.processOptionsUserTradesPushData([]byte(`{"time":1639144214,"channel":"options.usertrades","event":"update","result":[{"id":"1","underlying":"BTC_USDT","order":"557940","contract":"BTC_USDT-20211216-44800-C","create_time":1639144214,"create_time_ms":1639144214583,"price":"4999","role":"taker","size":-2,"fee":"0.001","text":"t-xer01sax4yu"},{"id":"2","underlying":"BTC_USDT","order":"557941","contract":"BTC_USDT-20211216-44800-C","create_time_ms":1639144215583,"price":"5000","role":"maker","size":3}]}`)), "processOptionsUserTradesPushData must not error")
	require.Len(t, ex.Websocket.DataHandler.C, 1, "processOptionsUserTradesPushData must relay the fills")
	contract := currency.NewPairWithDelimiter("BTC", "USDT-20211216-44800-C", currency.UnderscoreDelimiter)
	exp := []fill.Data{
		{Timestamp: time.UnixMilli(1639144214583), Exchange: ex.Name, AssetType: asset.Options, CurrencyPair: contract, Side: order.Short, OrderID: "557940", TradeID: "1", Price: 4999, Amount: 2},
		{Timestamp: time.UnixMilli(1639144215583), Exchange: ex.Name, AssetType: asset.Options, CurrencyPair: contract, Side: order.Long, OrderID: "557941", TradeID: "2", Price: 5000, Amount: 3},
	}
	assert.Equal(t, exp, (<-ex.Websocket.DataHandler.C).Data, "processOptionsUserTradesPushData should relay each fill's side and unsigned amount")
}

// matchRecorderConnection records the reply it is asked to route
type matchRecorderConnection struct {
	websocket.Connection
	signature any
	data      []byte
}

func (c *matchRecorderConnection) RequireMatchWithData(signature any, data []byte) error {
	c.signature, c.data = signature, data
	return nil
}

func TestProcessOptionsOrderbookSnapshotPushData(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	call := currency.NewPairWithDelimiter("BTC", "USDT-20211130-65000-C", currency.UnderscoreDelimiter)
	put := currency.NewPairWithDelimiter("BTC", "USDT-20211130-65000-P", currency.UnderscoreDelimiter)

	assert.Error(t, ex.processOptionsOrderbookSnapshotPushData(t.Context(), "all", []byte(`{`), time.Now()), "processOptionsOrderbookSnapshotPushData should reject a malformed snapshot")
	require.NoError(t, ex.processOptionsOrderbookSnapshotPushData(t.Context(), "all", []byte(`{"t":1639144526597,"contract":"BTC_USDT-20211130-65000-C","id":2,"asks":[{"p":"6","s":1}],"bids":[{"p":"5","s":2}]}`), time.Now()), "processOptionsOrderbookSnapshotPushData must load a full snapshot")
	ob, err := ex.Websocket.Orderbook.GetOrderbook(call, asset.Options)
	require.NoError(t, err, "GetOrderbook must find the snapshot")
	assert.Equal(t, orderbook.Levels{{Price: 5, Amount: 2}}, ob.Bids, "processOptionsOrderbookSnapshotPushData should load the snapshot's bids")
	assert.Equal(t, orderbook.Levels{{Price: 6, Amount: 1}}, ob.Asks, "processOptionsOrderbookSnapshotPushData should load the snapshot's asks")

	assert.Error(t, ex.processOptionsOrderbookSnapshotPushData(t.Context(), "update", []byte(`{`), time.Now()), "processOptionsOrderbookSnapshotPushData should reject a malformed update")
	assert.ErrorContains(t, ex.processOptionsOrderbookSnapshotPushData(t.Context(), "update", []byte(`[]`), time.Now()), "missing orderbook ask and bid data", "processOptionsOrderbookSnapshotPushData should reject an empty update")
	assert.ErrorIs(t, ex.processOptionsOrderbookSnapshotPushData(t.Context(), "update", []byte(`[{"p":"1","s":1,"c":"_"}]`), time.Now()), currency.ErrCreatingPair, "processOptionsOrderbookSnapshotPushData should reject an invalid contract")
	// A positive size is a bid and a negative one an ask; each contract gets its own book
	require.NoError(t, ex.processOptionsOrderbookSnapshotPushData(t.Context(), "update", []byte(`[{"p":"7","s":3,"c":"BTC_USDT-20211130-65000-P"},{"p":"8","s":-4,"c":"BTC_USDT-20211130-65000-P"},{"p":"9","s":-1,"c":"BTC_USDT-20211130-65000-C"},{"p":"6","s":5,"c":"BTC_USDT-20211130-65000-P"},{"p":"8.5","s":-2,"c":"BTC_USDT-20211130-65000-P"}]`), time.Now()), "processOptionsOrderbookSnapshotPushData must load an update event")
	ob, err = ex.Websocket.Orderbook.GetOrderbook(put, asset.Options)
	require.NoError(t, err, "GetOrderbook must find the put's book")
	assert.Equal(t, orderbook.Levels{{Price: 7, Amount: 3}, {Price: 6, Amount: 5}}, ob.Bids, "processOptionsOrderbookSnapshotPushData should load every positive size as a bid")
	assert.Equal(t, orderbook.Levels{{Price: 8, Amount: 4}, {Price: 8.5, Amount: 2}}, ob.Asks, "processOptionsOrderbookSnapshotPushData should load every negative size as an unsigned ask")
	ob, err = ex.Websocket.Orderbook.GetOrderbook(call, asset.Options)
	require.NoError(t, err, "GetOrderbook must find the call's book")
	assert.Equal(t, orderbook.Levels{{Price: 9, Amount: 1}}, ob.Asks, "processOptionsOrderbookSnapshotPushData should replace the call's asks")

	ex.ValidateOrderbook = true
	assert.ErrorIs(t, ex.processOptionsOrderbookSnapshotPushData(t.Context(), "update", []byte(`[{"p":"0","s":1,"c":"BTC_USDT-20211130-65000-C"}]`), time.Now()), orderbook.ErrPriceZero, "processOptionsOrderbookSnapshotPushData should return a failure to load the book")
}

func TestProcessOptionsOrderbookUpdate(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	assert.Error(t, ex.processOptionsOrderbookUpdate(t.Context(), []byte(`{`), asset.Options, time.Now()), "processOptionsOrderbookUpdate should reject malformed JSON")
	assert.ErrorIs(t, ex.processOptionsOrderbookUpdate(t.Context(), []byte(`{"t":1615366381417,"s":"","U":2517661101,"u":2517661113}`), asset.Options, time.Now()), currency.ErrCurrencyPairEmpty, "processOptionsOrderbookUpdate should reject an update without a contract")
}

var wsOptionsPushDataHandler = map[string]string{
	"options.contract_tickers":      `{"time": 1630576352,	"channel": "options.contract_tickers",	"event": "update",	"result": {"name": "BTC_USDT-20211231-59800-P",    "last_price": "11349.5",    "mark_price": "11170.19",    "index_price": "",    "position_size": 993,    "bid1_price": "10611.7",    "bid1_size": 100,    "ask1_price": "11728.7",    "ask1_size": 100,    "vega": "34.8731",    "theta": "-72.80588",    "rho": "-28.53331",    "gamma": "0.00003",    "delta": "-0.78311",    "mark_iv": "0.86695",    "bid_iv": "0.65481",    "ask_iv": "0.88145",    "leverage": "3.5541112718136"	}}`,
	"options.ul_tickers":            `{"time": 1630576352,	"channel": "options.ul_tickers",	"event": "update",	"result": {"trade_put": 800,	   "trade_call": 41700,	   "index_price": "50695.43",	   "name": "BTC_USDT"	}}`,
	"options.trades":                `{"time": 1630576356,	"channel": "options.trades",	"event": "update",	"result": [{"contract": "BTC_USDT-20211231-59800-C",        "create_time": 1639144526,        "id": 12279,        "price": 997.8,        "size": -100,        "create_time_ms": 1639144526597,        "underlying": "BTC_USDT"    }	]}`,
	"options.ul_trades":             `{"time": 1630576356,	"channel": "options.ul_trades",	"event": "update",	"result": [{"contract": "BTC_USDT-20211231-59800-C","create_time": 1639144526,"id": 12279,"price": 997.8,"size": -100,"create_time_ms": 1639144526597,"underlying": "BTC_USDT","is_call": true}	]}`,
	"options.ul_price":              `{"time": 1630576356,	"channel": "options.ul_price",	"event": "update",	"result": {"underlying": "BTC_USDT",	   "price": 49653.24,"time": 1639143988,"time_ms": 1639143988931}}`,
	"options.mark_price":            `{"time": 1630576356,	"channel": "options.mark_price",	"event": "update",	"result": {"contract": "BTC_USDT-20211231-59800-P",    "price": 11021.27,    "time": 1639143401,    "time_ms": 1639143401676}}`,
	"options.settlements":           `{"time": 1630576356,	"channel": "options.settlements",	"event": "update",	"result": {"contract": "BTC_USDT-20211130-55000-P",	   "orderbook_id": 2,	   "position_size": 1,	   "profit": 0.5,"settle_price": 70000,	   "strike_price": 65000,	   "tag": "WEEK",	   "trade_id": 1,	   "trade_size": 1,	   "underlying": "BTC_USDT",	   "time": 1639051907,	   "time_ms": 1639051907000}}`,
	"options.contracts":             `{"time": 1630576356,	"channel": "options.contracts",	"event": "update",	"result": {	   "contract": "BTC_USDT-20211130-50000-P",	   "create_time": 1637917026,	   "expiration_time": 1638230400,"init_margin_high": 0.15,	   "init_margin_low": 0.1,	   "is_call": false,	   "maint_margin_base": 0.075,	   "maker_fee_rate": 0.0004,	   "mark_price_round": 0.1,	   "min_balance_short": 0.5,	   "min_order_margin": 0.1,	   "multiplier": 0.0001,	   "order_price_deviate": 0,	   "order_price_round": 0.1,	   "order_size_max": 1,	   "order_size_min": 10,	   "orders_limit": 100000,	   "ref_discount_rate": 0.1,	   "ref_rebate_rate": 0,	   "strike_price": 50000,	   "tag": "WEEK",	   "taker_fee_rate": 0.0004,	   "underlying": "BTC_USDT",	   "time": 1639051907,	   "time_ms": 1639051907000}}`,
	"options.contract_candlesticks": `{	"time": 1630650451,	"channel": "options.contract_candlesticks",	"event": "update",	"result": [{"t": 1639039260,       "v": 100,       "c": "1041.4",       "h": "1041.4",       "l": "1041.4","o": "1041.4",       "a": "0",       "n": "10s_BTC_USDT-20211231-59800-C"   }	]}`,
	"options.ul_candlesticks":       `{"time": 1630650451,	"channel": "options.ul_candlesticks",	"event": "update",	"result": [{"t": 1639039260,        "v": 100,        "c": "1041.4",        "h": "1041.4",        "l": "1041.4","o": "1041.4",        "a": "0",        "n": "10s_BTC_USDT"    }	]}`,
	"options.book_ticker":           `{"time": 1630650452,	"channel": "options.book_ticker",	"event": "update",	"result": {    "t": 1615366379123,    "u": 2517661076,    "s": "BTC_USDT-20211130-50000-C",    "b": "54696.6",    "B": 37000,    "a": "54696.7",    "A": 47061	}}`,
	"options.order_book_update":     `{"time": 1630650445,	"channel": "options.order_book_update",	"event": "update",	"result": {    "t": 1615366381417,    "s": "BTC_USDT-20211130-50000-C",    "U": 2517661101,    "u": 2517661113,    "b": [{"p": "54672.1","s": 95        },        {            "p": "54664.5",            "s": 58794        }    ],    "a": [        {            "p": "54743.6",            "s": 95        },        {            "p": "54742",            "s": 95        }    ]	}}`,
	"options.order_book":            `{"time": 1630650445,	"channel": "options.order_book",	"event": "all",	"result": {"t": 1541500161123,    "contract": "BTC_USDT-20211130-50000-C",    "id": 93973511,    "asks": [{"p": "97.1","s": 2245},{"p": "97.2",            "s": 2245        }    ],    "bids": [		{            "p": "97.2",            "s": 2245        },        {            "p": "97.1",            "s": 2245        }    ]	}}`,
	"options.order_book-1":          `{"channel": "options.order_book",	"event": "update",	"time": 1630650445,	"result": [{"p": "49525.6",		"s": 7726,		"c": "BTC_USDT-20211130-50000-C",		"id": 93973511	  }	]}`,
	"options.book_ticker-2":         `{"time": 1630650452,	"channel": "options.book_ticker",	"event": "update",	"result": {"t": 1615366379123,    "u": 2517661076,    "s": "BTC_USDT-20211130-50000-C",    "b": "54696.6",    "B": 37000,    "a": "54696.7",    "A": 47061	}}`,
	"options.order_book_update-3":   `{"time": 1630650445,	"channel": "options.order_book_update",	"event": "update",	"result": {"t": 1615366381417,    "s": "BTC_USDT-20211130-50000-C",    "U": 2517661101,"u": 2517661113,    "b": [{"p": "54672.1","s": 95},{"p": "54664.5","s": 58794}],"a": [{"p": "54743.6","s": 95},{"p": "54742","s": 95}]}}`,
	"options.order_book-4":          `{"time": 1630650445,	"channel": "options.order_book",	"event": "all",	"result": {"t": 1541500161123,    "contract": "BTC_USDT-20211130-50000-C",    "id": 93973511,    "asks": [{"p": "97.1","s": 2245},{"p": "97.2","s": 2245}    ],    "bids": [{"p": "97.2",            "s": 2245        },        {            "p": "97.1",            "s": 2245        }    ]	}}`,
	"options.order_book-5":          `{"channel": "options.order_book",	"event": "update",	"time": 1630650445,	"result": [{"p": "49525.6",		"s": 7726,		"c": "BTC_USDT-20211130-50000-C",		"id": 93973511	  }	]}`,
	"options.liquidates":            `{"channel": "options.liquidates",	"event": "update",	"time": 1630654851,	"result": [{"user": "1xxxx",		  "init_margin": 1190,		  "maint_margin": 1042.5,		  "order_margin": 0,		  "time": 1639051907,		  "time_ms": 1639051907000}	]}`,
	"options.positions":             `{"time": 1630654851,	"channel": "options.positions",	"event": "update",	"error": null,	"result": [	   {		  "entry_price": 0,		  "realised_pnl": -13.028,		  "size": 0,		  "contract": "BTC_USDT-20211130-65000-C",		  "user": "9010",		  "time": 1639051907,		  "time_ms": 1639051907000}	]}`,
	"options.pong":                  `{"time":1756700469,"channel":"options.pong","event":"","result":null}`,
}

func TestWebsocketHandleOptionsData(t *testing.T) {
	t.Parallel()

	t.Run("relays the decoded result", func(t *testing.T) {
		t.Parallel()
		contract := currency.NewPairWithDelimiter("BTC", "USDT-20211130-50000-P", currency.UnderscoreDelimiter)
		// The envelope's times differ from the result's, so relaying the envelope instead of the result shows
		for _, tc := range []struct {
			channel string
			result  string
			exp     any
		}{
			{
				channel: optionsUnderlyingTickersChannel,
				result:  `{"trade_put":800,"trade_call":41700,"index_price":"50695.43","name":"BTC_USDT"}`,
				exp:     &WebsocketOptionUnderlyingTicker{TradePut: 800, TradeCall: 41700, IndexPrice: 50695.43, Name: "BTC_USDT"},
			},
			{
				channel: optionsUnderlyingPriceChannel,
				result:  `{"underlying":"BTC_USDT","price":49653.24,"time":1639143988,"time_ms":1639143988931}`,
				exp:     &WebsocketOptionsUnderlyingPrice{Underlying: "BTC_USDT", Price: 49653.24, UpdateTime: types.Time(time.UnixMilli(1639143988931))},
			},
			{
				channel: optionsMarkPriceChannel,
				result:  `{"contract":"BTC_USDT-20211130-50000-P","price":11021.27,"time":1639143401,"time_ms":1639143401676}`,
				exp:     &WebsocketOptionsMarkPrice{Contract: contract, Price: 11021.27, UpdateTime: types.Time(time.UnixMilli(1639143401676))},
			},
			{
				channel: optionsSettlementChannel,
				result:  `{"contract":"BTC_USDT-20211130-50000-P","orderbook_id":2,"position_size":1,"profit":0.5,"settle_price":70000,"strike_price":65000,"tag":"WEEK","trade_id":3,"trade_size":4,"underlying":"BTC_USDT","time":1639051907,"time_ms":1639051907000}`,
				exp:     &WebsocketOptionsSettlement{Contract: contract, OrderbookID: 2, PositionSize: 1, Profit: 0.5, SettlePrice: 70000, StrikePrice: 65000, Tag: "WEEK", TradeID: 3, TradeSize: 4, Underlying: "BTC_USDT", UpdateTime: types.Time(time.UnixMilli(1639051907000))},
			},
			{
				channel: optionsContractsChannel,
				result:  `{"contract":"BTC_USDT-20211130-50000-P","create_time":1637917026,"expiration_time":1638230400,"init_margin_high":0.15,"init_margin_low":0.1,"is_call":true,"maint_margin_base":0.075,"maker_fee_rate":0.0004,"mark_price_round":0.1,"min_balance_short":0.5,"min_order_margin":0.1,"multiplier":0.0001,"order_price_deviate":0.2,"order_price_round":0.1,"order_size_max":1,"order_size_min":10,"orders_limit":100000,"ref_discount_rate":0.1,"ref_rebate_rate":0.3,"strike_price":50000,"tag":"WEEK","taker_fee_rate":0.0004,"underlying":"BTC_USDT","time":1639051907,"time_ms":1639051907000}`,
				exp: &WebsocketOptionsContract{
					Contract: contract, CreateTime: types.Time(time.Unix(1637917026, 0)), ExpirationTime: types.Time(time.Unix(1638230400, 0)),
					InitMarginHigh: 0.15, InitMarginLow: 0.1, IsCall: true, MaintMarginBase: 0.075, MakerFeeRate: 0.0004, MarkPriceRound: 0.1,
					MinBalanceShort: 0.5, MinOrderMargin: 0.1, Multiplier: 0.0001, OrderPriceDeviate: 0.2, OrderPriceRound: 0.1, OrderSizeMax: 1,
					OrderSizeMin: 10, OrdersLimit: 100000, RefDiscountRate: 0.1, RefRebateRate: 0.3, StrikePrice: 50000, Tag: "WEEK",
					TakerFeeRate: 0.0004, Underlying: "BTC_USDT", Time: types.Time(time.UnixMilli(1639051907000)),
				},
			},
			{
				channel: optionsOrderbookTickerChannel,
				result:  `{"t":1615366379123,"u":2517661076,"s":"BTC_USDT-20211130-50000-C","b":"54696.6","B":37000,"a":"54696.7","A":47061}`,
				exp:     &WebsocketOptionsOrderbookTicker{UpdateTimestamp: types.Time(time.UnixMilli(1615366379123)), UpdateID: 2517661076, ContractName: "BTC_USDT-20211130-50000-C", BidPrice: 54696.6, BidSize: 37000, AskPrice: 54696.7, AskSize: 47061},
			},
		} {
			t.Run(tc.channel, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				push := `{"time":1630576300,"time_ms":1630576300123,"channel":"` + tc.channel + `","event":"update","result":` + tc.result + `}`
				require.NoError(t, ex.WebsocketHandleOptionsData(t.Context(), nil, []byte(push)), "WebsocketHandleOptionsData must not error")
				require.Len(t, ex.Websocket.DataHandler.C, 1, "WebsocketHandleOptionsData must relay the push")
				assert.Equal(t, tc.exp, (<-ex.Websocket.DataHandler.C).Data, "WebsocketHandleOptionsData should relay the decoded result")
			})
		}
	})

	t.Run("null result", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			channel     string
			event       string
			err         error
			errContains string
		}{
			{channel: optionsContractTickersChannel, event: "update", errContains: "currency pair not set"},
			{channel: optionsOrderbookUpdateChannel, event: "update", err: currency.ErrCurrencyPairEmpty},
			{channel: optionsOrderbookChannel, event: "all", errContains: "currency pair not set"},
		} {
			t.Run(tc.channel, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				var err error
				require.NotPanics(t, func() {
					err = ex.WebsocketHandleOptionsData(t.Context(), nil, []byte(`{"time":1,"channel":"`+tc.channel+`","event":"`+tc.event+`","result":null}`))
				}, "WebsocketHandleOptionsData must not panic on a null result")
				if tc.errContains != "" {
					assert.ErrorContains(t, err, tc.errContains, "WebsocketHandleOptionsData should reject a null result")
					return
				}
				assert.ErrorIs(t, err, tc.err, "WebsocketHandleOptionsData should return the expected error for a null result")
			})
		}
	})

	t.Run("invalid header and subscription reply", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		assert.ErrorIs(t, ex.WebsocketHandleOptionsData(t.Context(), nil, []byte(`{"time_ms":"x","channel":"options.ul_price"}`)), strconv.ErrSyntax, "WebsocketHandleOptionsData should reject an invalid header")

		conn := &matchRecorderConnection{}
		reply := []byte(`{"time":1630576352,"id":7,"channel":"options.ul_price","event":"subscribe","result":{"status":"success"}}`)
		require.NoError(t, ex.WebsocketHandleOptionsData(t.Context(), conn, reply), "WebsocketHandleOptionsData must route a subscription reply")
		assert.Equal(t, int64(7), conn.signature, "WebsocketHandleOptionsData should route the reply by its ID")
		assert.Equal(t, reply, conn.data, "WebsocketHandleOptionsData should route the whole reply")
	})

	// Private pushes share e with the public ones below, so run first
	t.Run("private pushes", func(t *testing.T) {
		for k, v := range wsOptionsAuthenticatedDataHandler {
			t.Run(k, func(t *testing.T) {
				t.Parallel()
				ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "test", Secret: "test"})
				err := e.WebsocketHandleOptionsData(ctx, nil, []byte(v))
				require.NoError(t, err)
			})
		}
	})

	for k, v := range wsOptionsPushDataHandler {
		t.Run(k, func(t *testing.T) {
			t.Parallel()
			err := e.WebsocketHandleOptionsData(t.Context(), nil, []byte(v))
			require.NoError(t, err)
		})
	}
}

var wsOptionsAuthenticatedDataHandler = map[string]string{
	"options.orders":           `{"time": 1630654851,"channel": "options.orders",	"event": "update",	"result": [{"contract": "BTC_USDT-20211130-65000-C",		  "create_time": 1637897000,		  "fill_price": 0,"finish_as": "cancelled",		  "iceberg": 0,		  "id": 106,		  "is_close": false,		  "is_liq": false,		  "is_reduce_only": false,		  "left": -10,		  "mkfr": 0.0004,		  "price": 15000,		  "refr": 0,		  "refu": 0,		  "size": -10,		  "status": "finished",		  "text": "web",		  "tif": "gtc",		  "tkfr": 0.0004,		  "underlying": "BTC_USDT",		  "user": "9xxx",		  "time": 1639051907,"time_ms": 1639051907000}]}`,
	"options.usertrades":       `{"time": 1639144214,	"channel": "options.usertrades",	"event": "update",	"result": [{"id": "1","underlying": "BTC_USDT","order": "557940","contract": "BTC_USDT-20211216-44800-C","create_time": 1639144214,"create_time_ms": 1639144214583,"price": "4999","role": "taker","size": -1}]}`,
	"options.user_settlements": `{"channel": "options.user_settlements","event": "update",	"time": 1639051907,	"result": [{"contract": "BTC_USDT-20211130-65000-C","realised_pnl": -13.028,"settle_price": 70000,"settle_profit": 5,"size": 10,"strike_price": 65000,"underlying": "BTC_USDT","user": "9xxx","time": 1639051907,"time_ms": 1639051907000}]}`,
	"options.position_closes":  `{"channel": "options.position_closes","event": "update",	"time": 1630654851,	"result": [{"contract": "BTC_USDT-20211130-50000-C","pnl": -0.0056,"settle_size": 0,"side": "long","text": "web","underlying": "BTC_USDT","user": "11xxxxx","time": 1639051907,"time_ms": 1639051907000}]}`,
	"options.balances":         `{"channel": "options.balances",	"event": "update",	"time": 1630654851,	"result": [{"balance": 60.79009,"change": -0.5,"text": "BTC_USDT-20211130-55000-P","type": "set","user": "11xxxx","time": 1639051907,"time_ms": 1639051907000}]}`,
}

func TestWebsocketOptionsConnect(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mock build serves no Gate websocket")
		}
		ex, _ := newLiveWebsocketConnection(t, asset.Options)
		assert.True(t, ex.Websocket.IsConnected(), "WebsocketOptionsConnect should connect")
	})
}

func TestOptionsSubscribe(t *testing.T) {
	t.Parallel()
	t.Run("live channel subscribed again", func(t *testing.T) {
		t.Parallel()
		liveSubscriptionCase(t, asset.Options, (*Exchange).OptionsUnsubscribe, (*Exchange).OptionsSubscribe)
	})
}

func TestOptionsUnsubscribe(t *testing.T) {
	t.Parallel()
	t.Run("live channel", func(t *testing.T) {
		t.Parallel()
		liveSubscriptionCase(t, asset.Options, (*Exchange).OptionsUnsubscribe, nil)
	})
}
