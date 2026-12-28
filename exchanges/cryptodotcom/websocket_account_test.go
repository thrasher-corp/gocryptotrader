package cryptodotcom

import (
	"bytes"
	"context"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/cache"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// accountFile holds the user channels' documented push examples by channel, laid out as testdata/wsPublic.json is and
// made consistent with each other and with the documented REST examples of the same schemas; the account risk and
// position balance channels, which have no documented examples, are composed from their schemas and those values
const accountFile = "testdata/wsAccount.json"

// accountFrames returns the frames testdata/wsAccount.json holds, loaded once
var accountFrames = recordedFrames(accountFile)

// documentedAccountID is the account the documented examples name
const documentedAccountID = "52e7c00f-1324-5a6z-bfgt-de445bde21a5"

// accountFrame returns the frame at index i of the frames answering a user channel's first subscription
func accountFrame(t *testing.T, channel string, i int) []byte {
	t.Helper()
	return recordedFrame(t, accountFrames, channel, i)
}

// enableFillsFeed has an exchange relay the fills its websocket receives through its fills feed
func enableFillsFeed(ex *Exchange) {
	setFillsFeed(ex, true)
}

// setFillsFeed sets whether an exchange relays the fills its websocket receives through its fills feed
func setFillsFeed(ex *Exchange, enabled bool) {
	ex.SetFillsFeedStatus(enabled)
	ex.Websocket.Fills.Setup(enabled, ex.Websocket.DataHandler)
}

// documentedOrderDetails returns the order details of the documented perpetual swap order and the margin order
// testdata/wsAccount.json holds, as an exchange relays them
func documentedOrderDetails(exchangeName string) (perpetual, marginOrder order.Detail) {
	perpetual = order.Detail{
		Exchange:           exchangeName,
		OrderID:            "19848525",
		ClientOrderID:      "1613571154900",
		AccountID:          documentedAccountID,
		Pair:               perpBTCUSD,
		AssetType:          asset.PerpetualSwap,
		Side:               order.Buy,
		Type:               order.Limit,
		Status:             order.Active,
		TimeInForce:        order.GoodTillCancel,
		Price:              50000,
		Amount:             0.01,
		RemainingAmount:    0.01,
		CostAsset:          currency.USD,
		FeeAsset:           currency.USD,
		SettlementCurrency: currency.USD,
		MarginType:         margin.Multi,
		Date:               time.Unix(0, 1613575617173123456),
		LastUpdated:        time.UnixMilli(1613575617173),
	}
	marginOrder = order.Detail{
		Exchange:             exchangeName,
		OrderID:              "19848530",
		ClientOrderID:        "1613571154910",
		AccountID:            documentedAccountID,
		Pair:                 spotBTCUSD,
		AssetType:            asset.Margin,
		Side:                 order.Sell,
		Type:                 order.Market,
		Status:               order.Filled,
		TimeInForce:          order.ImmediateOrCancel,
		Amount:               0.005,
		AverageExecutedPrice: 51200,
		ExecutedAmount:       0.005,
		Cost:                 256,
		CostAsset:            currency.USD,
		Fee:                  0.1024,
		FeeAsset:             currency.USD,
		MarginType:           margin.Multi,
		Date:                 time.Unix(0, 1613575617273123456),
		LastUpdated:          time.UnixMilli(1613575617280),
		CloseTime:            time.UnixMilli(1613575617280),
	}
	return perpetual, marginOrder
}

// documentedAdvancedOrderLegs returns the order details of the legs of the advanced order testdata/wsAccount.json holds,
// as an exchange relays them: the documented perpetual swap order and the stop loss and take profit orders closing it
func documentedAdvancedOrderLegs(exchangeName string) []order.Detail {
	entry, _ := documentedOrderDetails(exchangeName)
	stopLoss := entry
	stopLoss.OrderID, stopLoss.ClientOrderID = "19848526", "1613571154901"
	stopLoss.Side, stopLoss.Type, stopLoss.Price, stopLoss.TriggerPrice = order.Sell, order.StopMarket, 0, 45000
	takeProfit := stopLoss
	takeProfit.OrderID, takeProfit.ClientOrderID = "19848527", "1613571154902"
	takeProfit.Type, takeProfit.TriggerPrice = order.TakeProfitMarket, 55000
	return []order.Detail{entry, stopLoss, takeProfit}
}

func TestUserChannel(t *testing.T) {
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for channel, exp := range map[string]string{
		subscription.MyOrdersChannel:  "user.order",
		subscription.MyTradesChannel:  "user.trade",
		subscription.MyAccountChannel: "user.balance",
		AdvancedOrdersChannel:         "user.advance.order",
		TransactionsChannel:           "user.transactions",
		PositionsChannel:              "user.positions",
		AccountRiskChannel:            "user.account_risk",
		PositionBalanceChannel:        "user.position_balance",
		OTCQuoteRequestsChannel:       "user.otc_qr.requests",
		OTCQuotesChannel:              "user.otc_qr.quotes",
		OTCDealsChannel:               "user.otc.deals",
	} {
		t.Run(channel, func(t *testing.T) {
			got, err := userChannel(&subscription.Subscription{Channel: channel})
			require.NoErrorf(t, err, "userChannel must not error for %s", channel)
			assert.Equalf(t, exp, got, "userChannel should name the %s channel as Crypto.com does", channel)
		})
	}
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, channel := range []string{"user.order", "user.trade", "user.balance"} {
		t.Run(channel, func(t *testing.T) {
			_, err := userChannel(&subscription.Subscription{Channel: channel})
			assert.ErrorIsf(t, err, subscription.ErrUseConstChannelName, "userChannel should refuse Crypto.com's name for %s", channel)
		})
	}
	// A parallel subtest waits for its parent to return, so these follow the cases above
	for _, channel := range []string{"nope", subscription.TickerChannel, "user.advanced.order"} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			_, err := userChannel(&subscription.Subscription{Channel: channel})
			assert.ErrorIsf(t, err, subscription.ErrNotSupported, "userChannel should refuse the %s channel", channel)
		})
	}
}

func TestUserChannelByInstrument(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same function
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		channel string
		a       asset.Item
		exp     bool
	}{
		{subscription.MyOrdersChannel, asset.Spot, true},
		{subscription.MyOrdersChannel, asset.Empty, false},
		{AdvancedOrdersChannel, asset.PerpetualSwap, true},
		{subscription.MyTradesChannel, asset.Futures, true},
		{subscription.MyAccountChannel, asset.Spot, false},
		{OTCDealsChannel, asset.Empty, false},
	} {
		t.Run(tc.channel+" "+subtestName(tc.a.String()), func(t *testing.T) {
			got, err := userChannelByInstrument(&subscription.Subscription{Channel: tc.channel}, tc.a)
			require.NoErrorf(t, err, "userChannelByInstrument must not error for %s of %q", tc.channel, tc.a)
			assert.Equalf(t, tc.exp, got, "userChannelByInstrument should report whether %s of %q names a channel of each instrument", tc.channel, tc.a)
		})
	}
	_, err := userChannelByInstrument(&subscription.Subscription{Channel: "nope"}, asset.Spot)
	assert.ErrorIs(t, err, subscription.ErrNotSupported, "userChannelByInstrument should refuse a channel Crypto.com does not serve")
}

func TestUserInstrumentChannel(t *testing.T) {
	t.Parallel()
	got, err := e.userInstrumentChannel(&subscription.Subscription{Channel: subscription.MyTradesChannel}, asset.Futures, futureBTCUSD)
	require.NoError(t, err, "userInstrumentChannel must not error")
	assert.Equal(t, "user.trade.BTCUSD-261030", got, "userInstrumentChannel should name the channel of the instrument")
	got, err = e.userInstrumentChannel(&subscription.Subscription{Channel: subscription.MyOrdersChannel}, asset.Spot, currency.NewBTCUSD())
	require.NoError(t, err, "userInstrumentChannel must not error for a pair not in Crypto.com's format")
	assert.Equal(t, "user.order.BTC_USD", got, "userInstrumentChannel should name the instrument as Crypto.com does")
	_, err = e.userInstrumentChannel(&subscription.Subscription{Channel: "nope"}, asset.Spot, spotBTCUSD)
	assert.ErrorIs(t, err, subscription.ErrNotSupported, "userInstrumentChannel should refuse a channel Crypto.com does not serve")
	_, err = e.userInstrumentChannel(&subscription.Subscription{Channel: subscription.MyOrdersChannel}, asset.Options, spotBTCUSD)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "userInstrumentChannel should refuse an asset Crypto.com does not trade")
}

func TestGenerateUserSubscriptions(t *testing.T) {
	t.Parallel()
	user := func(channel string, a asset.Item, pairs ...currency.Pair) *subscription.Subscription {
		return &subscription.Subscription{Enabled: true, Asset: a, Channel: channel, Pairs: pairs, Authenticated: true}
	}
	qualified := func(s *subscription.Subscription, a asset.Item, channel string, pairs ...currency.Pair) *subscription.Subscription {
		expanded := s.Clone()
		expanded.Asset, expanded.Pairs, expanded.QualifiedChannel = a, pairs, channel
		return expanded
	}
	defaults := make(subscription.List, 0, len(defaultSubscriptions))
	for _, s := range defaultSubscriptions {
		if s.Authenticated {
			defaults = append(defaults, s)
		}
	}
	require.Len(t, defaults, 5, "the default user subscriptions must be the orders, advanced orders, trades, balances and positions")
	orders, trades := user(subscription.MyOrdersChannel, asset.Spot), user(subscription.MyTradesChannel, asset.PerpetualSwap)
	everyOrder := user(subscription.MyOrdersChannel, asset.All)
	everyBalance := user(subscription.MyAccountChannel, asset.All)
	advanced, advancedOfPair := user(AdvancedOrdersChannel, asset.Empty), user(AdvancedOrdersChannel, asset.PerpetualSwap, perpBTCUSD)
	ticker := &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Pairs: currency.Pairs{spotBTCUSD}}
	accountChannels := subscription.List{
		user(TransactionsChannel, asset.Empty), user(PositionsChannel, asset.Empty), user(AccountRiskChannel, asset.Empty),
		user(PositionBalanceChannel, asset.Empty), user(OTCQuoteRequestsChannel, asset.Empty), user(OTCQuotesChannel, asset.Empty),
		user(OTCDealsChannel, asset.Empty),
	}
	for _, tc := range []struct {
		name string
		subs subscription.List
		exp  subscription.List
	}{
		{
			name: "the default user channels, each for every instrument",
			subs: defaultSubscriptions,
			exp: subscription.List{
				qualified(defaults[0], asset.Empty, "user.order"),
				qualified(defaults[1], asset.Empty, "user.advance.order"),
				qualified(defaults[2], asset.Empty, "user.trade"),
				qualified(defaults[3], asset.Empty, "user.balance"),
				qualified(defaults[4], asset.Empty, "user.positions"),
			},
		},
		{
			name: "orders and trades of each pair of an asset",
			subs: subscription.List{orders, trades},
			exp: subscription.List{
				qualified(orders, asset.Spot, "user.order.BTC_USD", spotBTCUSD),
				qualified(orders, asset.Spot, "user.order.BTC_USDT", spotBTCUSDT),
				qualified(orders, asset.Spot, "user.order.CRO_USD", spotCROUSD),
				qualified(orders, asset.Spot, "user.order.ETH_USD", spotETHUSD),
				qualified(trades, asset.PerpetualSwap, "user.trade.BTCUSD-PERP", perpBTCUSD),
				qualified(trades, asset.PerpetualSwap, "user.trade.ETHUSD-PERP", perpETHUSD),
			},
		},
		{
			name: "the orders of an instrument spot and margin share once",
			subs: subscription.List{everyOrder},
			exp: subscription.List{
				qualified(everyOrder, asset.Spot, "user.order.BTC_USD", spotBTCUSD),
				qualified(everyOrder, asset.Spot, "user.order.BTC_USDT", spotBTCUSDT),
				qualified(everyOrder, asset.Spot, "user.order.CRO_USD", spotCROUSD),
				qualified(everyOrder, asset.Spot, "user.order.ETH_USD", spotETHUSD),
				qualified(everyOrder, asset.Futures, "user.order.BTCUSD-261030", futureBTCUSD),
				qualified(everyOrder, asset.PerpetualSwap, "user.order.BTCUSD-PERP", perpBTCUSD),
				qualified(everyOrder, asset.PerpetualSwap, "user.order.ETHUSD-PERP", perpETHUSD),
			},
		},
		{
			name: "the balances once, whatever their subscription's asset",
			subs: subscription.List{everyBalance},
			exp:  subscription.List{qualified(everyBalance, asset.Spot, "user.balance", spotBTCUSD, spotBTCUSDT, spotCROUSD, spotETHUSD)},
		},
		{
			name: "the advanced orders of every instrument and of a pair",
			subs: subscription.List{advanced, advancedOfPair},
			exp: subscription.List{
				qualified(advanced, asset.Empty, "user.advance.order"),
				qualified(advancedOfPair, asset.PerpetualSwap, "user.advance.order.BTCUSD-PERP", perpBTCUSD),
			},
		},
		{
			name: "every other user channel",
			subs: accountChannels,
			exp: subscription.List{
				qualified(accountChannels[0], asset.Empty, "user.transactions"),
				qualified(accountChannels[1], asset.Empty, "user.positions"),
				qualified(accountChannels[2], asset.Empty, "user.account_risk"),
				qualified(accountChannels[3], asset.Empty, "user.position_balance"),
				qualified(accountChannels[4], asset.Empty, "user.otc_qr.requests"),
				qualified(accountChannels[5], asset.Empty, "user.otc_qr.quotes"),
				qualified(accountChannels[6], asset.Empty, "user.otc.deals"),
			},
		},
		{
			name: "user channels alongside market data, which the market data connections carry",
			subs: subscription.List{ticker, advanced},
			exp:  subscription.List{qualified(advanced, asset.Empty, "user.advance.order")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			ex.Features.Subscriptions = tc.subs.Clone()
			got, err := ex.generateUserSubscriptions(t.Context())
			require.NoError(t, err, "generateUserSubscriptions must not error")
			testsubs.EqualLists(t, tc.exp, got)
		})
	}

	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		err  error
	}{
		{"Crypto.com's name of a channel GoCryptoTrader names", user("user.order", asset.Empty), subscription.ErrUseConstChannelName},
		{"a channel Crypto.com does not serve", user("nope", asset.Empty), subscription.ErrNotSupported},
		{"a market data channel", user(subscription.TickerChannel, asset.Spot), subscription.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			ex.Features.Subscriptions = subscription.List{tc.sub}
			_, err := ex.generateUserSubscriptions(t.Context())
			assert.ErrorIs(t, err, tc.err, "generateUserSubscriptions should refuse the subscription")
		})
	}

	t.Run("without authentication", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		ex.Features.Subscriptions = defaultSubscriptions.Clone()
		got, err := ex.generateUserSubscriptions(t.Context())
		require.NoError(t, err, "generateUserSubscriptions must not error without authentication")
		assert.Empty(t, got, "generateUserSubscriptions should subscribe no user channels without authentication")
	})

	t.Run("a user channel left unauthenticated", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.MyOrdersChannel}}
		_, err := ex.generateMarketDataSubscriptions(t.Context())
		assert.ErrorIs(t, err, subscription.ErrNotSupported, "generateMarketDataSubscriptions should refuse a user channel")
	})
}

func TestWebsocketUserOrders(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.order", 0)), "wsHandleChannelData must not error for the open orders")
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.order", 1)), "wsHandleChannelData must not error for an order")
	perpetual, marginOrder := documentedOrderDetails(ex.Name)
	exp := []any{[]order.Detail{perpetual}, []order.Detail{marginOrder}}
	assert.Equal(t, exp, relayedData(ex), "the orders should be relayed as the details of the assets they trade as")

	// An order whose detail cannot be told is reported, and the others relayed
	push := `{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.order","channel":"user.order","data":[{"order_id":"1","order_type":"NOPE","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD"},{"order_id":"2","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC"},{"order_id":"3","order_type":"LIMIT","side":"SELL","time_in_force":"GOOD_TILL_CANCEL","exec_inst":[],"quantity":"0.0100","limit_price":"60000.0","status":"ACTIVE","instrument_name":"BTC_USD","fee_instrument_name":"USD","create_time":1613575617173,"update_time":1613575617173}]}}`
	err := ex.wsHandleChannelData(t.Context(), nil, []byte(push))
	assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "wsHandleChannelData should report an order of a type it does not know")
	assert.ErrorIs(t, err, errMalformedInstrumentName, "wsHandleChannelData should report an order of an instrument it cannot name")
	exp = []any{[]order.Detail{{
		Exchange:        ex.Name,
		OrderID:         "3",
		Pair:            spotBTCUSD,
		AssetType:       asset.Spot,
		Side:            order.Sell,
		Type:            order.Limit,
		Status:          order.Active,
		TimeInForce:     order.GoodTillCancel,
		Price:           60000,
		Amount:          0.01,
		RemainingAmount: 0.01,
		CostAsset:       currency.USD,
		FeeAsset:        currency.USD,
		Date:            time.UnixMilli(1613575617173),
		LastUpdated:     time.UnixMilli(1613575617173),
	}}}
	assert.Equal(t, exp, relayedData(ex), "the orders whose details can be told should be relayed")

	push = `{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.order","channel":"user.order","data":[{"order_id":"1","order_type":"NOPE","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD"}]}}`
	assert.ErrorIs(t, ex.wsHandleChannelData(t.Context(), nil, []byte(push)), order.ErrUnrecognisedOrderType, "wsHandleChannelData should report orders none of whose details can be told")
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, []byte(`{"id":1,"method":"subscribe","code":0,"result":{"subscription":"user.order","channel":"user.order","data":[]}}`)), "wsHandleChannelData must not error without open orders")
	assert.ErrorIs(t, ex.wsHandleChannelData(t.Context(), nil, []byte(`{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.order","channel":"user.order","data":{}}}`)), errMalformedWebsocketMessage, "wsHandleChannelData should refuse orders it cannot decode")
	assert.Empty(t, relayedData(ex), "nothing should be relayed without an order whose detail can be told")

	t.Run("advanced orders", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		frame := accountFrame(t, "user.advance.order", 0)
		legs := documentedAdvancedOrderLegs(ex.Name)
		require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, frame), "wsHandleChannelData must not error")
		assert.Equal(t, []any{legs}, relayedData(ex), "the legs of the advanced order should be relayed as order details")

		// Some of Crypto.com's docs name the channel user.advanced.order
		advanced := bytes.ReplaceAll(frame, []byte(`"channel":"user.advance.order"`), []byte(`"channel":"user.advanced.order"`))
		require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, advanced), "wsHandleChannelData must not error for a push of the user.advanced.order channel")
		assert.Equal(t, []any{legs}, relayedData(ex), "a push of the user.advanced.order channel should be relayed as an advanced order's")

		// Crypto.com's AsyncAPI document gives the list and leg IDs as bare integers, the list ID one a float cannot hold
		bare := frame
		for quoted, integer := range map[string]string{
			`"list_id":"6498090546073120152"`: `"list_id":6498090546073120152`,
			`"leg_id":"1"`:                    `"leg_id":1`,
			`"leg_id":"2"`:                    `"leg_id":2`,
			`"leg_id":"3"`:                    `"leg_id":3`,
		} {
			bare = bytes.ReplaceAll(bare, []byte(quoted), []byte(integer))
		}
		require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, bare), "wsHandleChannelData must not error for bare list and leg IDs")
		assert.Equal(t, []any{legs}, relayedData(ex), "the legs of an advanced order with bare list and leg IDs should be relayed")
		data, _, _, err := jsonparser.Get(bare, "result", "data")
		require.NoError(t, err, "the push must hold its legs")
		var orders []OrderResponse
		require.NoError(t, json.Unmarshal(data, &orders), "Unmarshal must not error for bare list and leg IDs")
		require.Len(t, orders, len(legs), "the push must hold every leg")
		for i, legID := range []NumericID{"1", "2", "3"} {
			assert.Equalf(t, NumericID("6498090546073120152"), orders[i].ListID, "leg %d should keep its list ID digit for digit", i)
			assert.Equalf(t, legID, orders[i].LegID, "leg %d should keep its leg ID", i)
		}
	})
}

func TestWebsocketUserTrades(t *testing.T) { //nolint:tparallel // the cases share one exchange and its data handler in order
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.trade", 0)), "wsHandleChannelData must not error without a fills feed")
	exp := []any{[]WebsocketUserTrade{{
		AccountID:         documentedAccountID,
		EventDate:         "2021-02-17",
		JournalType:       JournalTypeTrading,
		TradedQuantity:    preciseNumber("0.0500"),
		TradedPrice:       preciseNumber("51278.5"),
		Fees:              preciseNumber("-1.025570"),
		FeeCredits:        preciseNumber("-0.500000"),
		OrderID:           "19708564",
		TradeID:           "38554669",
		TradeMatchID:      "76423",
		ClientOrderID:     "6ac2421d-5078-4ef6-a9d5-9680602ce123",
		TakerSide:         TakerSideMaker,
		Side:              SideBuy,
		InstrumentName:    "BTCUSD-PERP",
		FeeInstrumentName: currency.USD,
		CreateTime:        types.Time(time.UnixMilli(1613570791060)),
		CreateTimeNano:    types.Time(time.Unix(0, 1613570791060123456)),
		TransactionTime:   types.Time(time.Unix(0, 1613570791060827635)),
	}}}
	assert.Equal(t, exp, relayedData(ex), "the trades should be relayed as Crypto.com reports them without a fills feed")
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, []byte(`{"id":1,"method":"subscribe","code":0,"result":{"subscription":"user.trade","channel":"user.trade","data":[]}}`)), "wsHandleChannelData must not error without trades")
	assert.Empty(t, relayedData(ex), "nothing should be relayed without trades")

	enableFillsFeed(ex)
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.trade", 0)), "wsHandleChannelData must not error")
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.trade", 1)), "wsHandleChannelData must not error for a margin order's trade")
	marginOrderFill := fill.Data{
		Timestamp:     time.Unix(0, 1613575617280123456),
		Exchange:      ex.Name,
		AssetType:     asset.Spot,
		CurrencyPair:  spotBTCUSD,
		Side:          order.Sell,
		OrderID:       "19848530",
		ClientOrderID: "1613571154910",
		TradeID:       "38554670",
		Price:         51200,
		Amount:        0.005,
	}
	exp = []any{
		[]fill.Data{{
			Timestamp:     time.Unix(0, 1613570791060123456),
			Exchange:      ex.Name,
			AssetType:     asset.PerpetualSwap,
			CurrencyPair:  perpBTCUSD,
			Side:          order.Buy,
			OrderID:       "19708564",
			ClientOrderID: "6ac2421d-5078-4ef6-a9d5-9680602ce123",
			TradeID:       "38554669",
			Price:         51278.5,
			Amount:        0.05,
		}},
		// A trade carries no execution instructions, so the trade of a margin order not yet tracked is filled as spot
		[]fill.Data{marginOrderFill},
	}
	assert.Equal(t, exp, relayedData(ex), "the trades should be relayed as fills through the fills feed")

	// The order channel reports the order as a margin order, whose trades are then filled as margin
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.order", 1)), "wsHandleChannelData must not error for the margin order")
	require.Len(t, relayedData(ex), 1, "the margin order's details must be relayed")
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.trade", 1)), "wsHandleChannelData must not error for a margin order's trade")
	marginOrderFill.AssetType = asset.Margin
	assert.Equal(t, []any{[]fill.Data{marginOrderFill}}, relayedData(ex), "the trade of an order tracked as a margin order should be filled as margin")

	// The advanced order channel reports legs sent as margin orders, each with the exchange order ID Crypto.com assigned
	// it once accepted: the filled SPOT_ATTACH legs of the documented advanced order history, the documented open leg
	// partly filled, and a leg like it cancelled after a partial fill, before its trade arrives
	for _, tc := range []struct {
		name  string
		leg   string
		trade string
		exp   fill.Data
	}{
		{
			name:  "a filled leg's trade, naming its exchange order ID",
			leg:   `{"account_id":"5207a638-b79a-4c13-9d41-323be7556c17","order_id":"5755600460443880501","client_oid":"1792746942215","order_type":"LIMIT","time_in_force":"GOOD_TILL_CANCEL","side":"BUY","exec_inst":["MARGIN_ORDER"],"quantity":"0.0100","limit_price":"81500.0","order_value":"815.000000","maker_fee_rate":"0.000250","taker_fee_rate":"0.000400","avg_price":"81500.0","cumulative_quantity":"0.0100","cumulative_value":"815.000000","cumulative_fee":"0.203750","status":"FILLED","update_user_id":"5207a638-b79a-4c13-9d41-323be7556c17","order_date":"2026-10-23","instrument_name":"BTC_USD","fee_instrument_name":"USD","list_id":"6498090546073120152","contingency_type":"SPOT_ATTACH","leg_id":"1","exchange_order_id":"5755600460443880577","create_time":"1792746942217","create_time_ns":"1792746942217123456","update_time":"1792753328904"}`,
			trade: `{"trade_id":"38554672","order_id":"5755600460443880577","traded_quantity":"0.0100","traded_price":"81500.0","side":"BUY","instrument_name":"BTC_USD","create_time":1792753328904}`,
			exp:   fill.Data{Timestamp: time.UnixMilli(1792753328904), Exchange: ex.Name, AssetType: asset.Margin, CurrencyPair: spotBTCUSD, Side: order.Buy, OrderID: "5755600460443880577", TradeID: "38554672", Price: 81500, Amount: 0.01},
		},
		{
			name:  "a filled stop loss leg's trade, naming its exchange order ID",
			leg:   `{"account_id":"5207a638-b79a-4c13-9d41-323be7556c17","order_id":"5755600460443880502","client_oid":"1792746942216","order_type":"STOP_LOSS","time_in_force":"GOOD_TILL_CANCEL","side":"SELL","exec_inst":["MARGIN_ORDER"],"quantity":"0.0100","ref_price":"79000.00","ref_price_type":"MARK_PRICE","maker_fee_rate":"0.000250","taker_fee_rate":"0.000400","avg_price":"78990.0","cumulative_quantity":"0.0100","cumulative_value":"789.900000","cumulative_fee":"0.315960","status":"FILLED","update_user_id":"5207a638-b79a-4c13-9d41-323be7556c17","order_date":"2026-10-23","instrument_name":"BTC_USD","fee_instrument_name":"USD","list_id":"6498090546073120152","contingency_type":"SPOT_ATTACH","leg_id":"2","exchange_order_id":"5755600460443880578","create_time":"1792746942217","create_time_ns":"1792746942217123456","update_time":"1792766851560"}`,
			trade: `{"trade_id":"38554673","order_id":"5755600460443880578","traded_quantity":"0.0100","traded_price":"78990.0","side":"SELL","instrument_name":"BTC_USD","create_time":1792766851560}`,
			exp:   fill.Data{Timestamp: time.UnixMilli(1792766851560), Exchange: ex.Name, AssetType: asset.Margin, CurrencyPair: spotBTCUSD, Side: order.Sell, OrderID: "5755600460443880578", TradeID: "38554673", Price: 78990, Amount: 0.01},
		},
		{
			name:  "an active leg's trade, naming its exchange order ID",
			leg:   `{"account_id":"5207a638-b79a-4c13-9d41-323be7556c17","order_id":"5755600460443890101","client_oid":"1792836351900","order_type":"LIMIT","time_in_force":"GOOD_TILL_CANCEL","side":"BUY","exec_inst":["MARGIN_ORDER"],"quantity":"0.0100","limit_price":"78000.0","order_value":"780.000000","maker_fee_rate":"0.000250","taker_fee_rate":"0.000400","avg_price":"78000.0","cumulative_quantity":"0.0040","cumulative_value":"312.000000","cumulative_fee":"0.078000","status":"ACTIVE","update_user_id":"5207a638-b79a-4c13-9d41-323be7556c17","order_date":"2026-10-24","instrument_name":"BTC_USD","fee_instrument_name":"USD","list_id":"6498090546073120187","contingency_type":"SPOT_ATTACH","leg_id":"1","exchange_order_id":"5755600460443890177","create_time":"1792836351902","create_time_ns":"1792836351902118356","update_time":"1792836405000"}`,
			trade: `{"trade_id":"38554674","order_id":"5755600460443890177","traded_quantity":"0.0040","traded_price":"78000.0","side":"BUY","instrument_name":"BTC_USD","create_time":1792836405000}`,
			exp:   fill.Data{Timestamp: time.UnixMilli(1792836405000), Exchange: ex.Name, AssetType: asset.Margin, CurrencyPair: spotBTCUSD, Side: order.Buy, OrderID: "5755600460443890177", TradeID: "38554674", Price: 78000, Amount: 0.004},
		},
		{
			name:  "a cancelled leg's trade arriving after the cancellation, naming its exchange order ID",
			leg:   `{"account_id":"5207a638-b79a-4c13-9d41-323be7556c17","order_id":"5755600460443890201","client_oid":"1792836351910","order_type":"LIMIT","time_in_force":"GOOD_TILL_CANCEL","side":"BUY","exec_inst":["MARGIN_ORDER"],"quantity":"0.0100","limit_price":"78000.0","order_value":"780.000000","maker_fee_rate":"0.000250","taker_fee_rate":"0.000400","avg_price":"78000.0","cumulative_quantity":"0.0040","cumulative_value":"312.000000","cumulative_fee":"0.078000","status":"CANCELED","update_user_id":"5207a638-b79a-4c13-9d41-323be7556c17","order_date":"2026-10-24","instrument_name":"BTC_USD","fee_instrument_name":"USD","list_id":"6498090546073120190","contingency_type":"SPOT_ATTACH","leg_id":"1","exchange_order_id":"5755600460443890277","create_time":"1792836351912","create_time_ns":"1792836351912118356","update_time":"1792836410000"}`,
			trade: `{"trade_id":"38554675","order_id":"5755600460443890277","traded_quantity":"0.0040","traded_price":"78000.0","side":"BUY","instrument_name":"BTC_USD","create_time":1792836406000}`,
			exp:   fill.Data{Timestamp: time.UnixMilli(1792836406000), Exchange: ex.Name, AssetType: asset.Margin, CurrencyPair: spotBTCUSD, Side: order.Buy, OrderID: "5755600460443890277", TradeID: "38554675", Price: 78000, Amount: 0.004},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legPush := `{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.advance.order","channel":"user.advance.order","data":[` + tc.leg + `]}}`
			require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, []byte(legPush)), "wsHandleChannelData must not error for an advanced order's margin leg")
			require.Len(t, relayedData(ex), 1, "the margin leg's details must be relayed")
			tradePush := `{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.trade","channel":"user.trade","data":[` + tc.trade + `]}}`
			require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, []byte(tradePush)), "wsHandleChannelData must not error for a margin leg's trade")
			assert.Equal(t, []any{[]fill.Data{tc.exp}}, relayedData(ex), "a margin leg's trade naming its exchange order ID should be filled as margin")
		})
	}

	// A trade whose fill cannot be told is reported, and the others filled
	push := `{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.trade","channel":"user.trade","data":[{"trade_id":"1","side":"NOPE","instrument_name":"BTC_USD"},{"trade_id":"2","side":"BUY","instrument_name":"BTCUSD"},{"trade_id":"3","traded_quantity":"0.0010","traded_price":"51000.00","side":"BUY","instrument_name":"BTC_USD","create_time":1613575617290}]}}`
	err := ex.wsHandleChannelData(t.Context(), nil, []byte(push))
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "wsHandleChannelData should report a trade of a side it does not know")
	assert.ErrorIs(t, err, errMalformedInstrumentName, "wsHandleChannelData should report a trade of an instrument it cannot name")
	exp = []any{[]fill.Data{{
		Timestamp:    time.UnixMilli(1613575617290),
		Exchange:     ex.Name,
		AssetType:    asset.Spot,
		CurrencyPair: spotBTCUSD,
		Side:         order.Buy,
		TradeID:      "3",
		Price:        51000,
		Amount:       0.001,
	}}}
	assert.Equal(t, exp, relayedData(ex), "the trades whose fills can be told should be filled, timed to the millisecond without a nanosecond time")

	// The cases share ex in order, and the check after them covers what they relayed
	for _, tc := range []struct{ name, frame string }{
		{"a push without trades", `{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.trade","channel":"user.trade","data":[]}}`},
		{"an acknowledgement without a result", `{"id":1,"method":"subscribe","code":0,"channel":"user.trade"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoErrorf(t, ex.wsHandleChannelData(t.Context(), nil, []byte(tc.frame)), "wsHandleChannelData must not error for %s", tc.frame)
		})
	}
	assert.Empty(t, relayedData(ex), "nothing should be relayed without trades")
	assert.ErrorIs(t, ex.wsHandleChannelData(t.Context(), nil, []byte(`{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.trade","channel":"user.trade","data":{}}}`)), errMalformedWebsocketMessage, "wsHandleChannelData should refuse trades it cannot decode")

	// The order channel tracks a margin order by its order ID too, so its trades naming no client order ID are margin's
	withoutClientOrderID := bytes.ReplaceAll(accountFrame(t, "user.trade", 1), []byte(`"client_oid":"1613571154910"`), []byte(`"client_oid":""`))
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, withoutClientOrderID), "wsHandleChannelData must not error for a margin order's trade naming no client order ID")
	marginOrderFill.ClientOrderID = ""
	assert.Equal(t, []any{[]fill.Data{marginOrderFill}}, relayedData(ex), "the trade of an order tracked as a margin order by its order ID should be filled as margin")

	// A margin order's trade can arrive while the order is placed, before its order ID, and is filled as margin by the
	// client order ID it is placed with
	placing := func(_ context.Context, r *CreateOrderRequest) (*OrderIDResponse, error) {
		trade := `{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.trade","channel":"user.trade","data":[{"trade_id":"38554671","order_id":"19848531","client_oid":"` + r.ClientOrderID + `","traded_quantity":"0.0010","traded_price":"51000.00","side":"BUY","instrument_name":"BTC_USD","create_time":1613575617290}]}}`
		require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, []byte(trade)), "wsHandleChannelData must not error for the trade of an order being placed")
		return &OrderIDResponse{OrderID: "19848531", ClientOrderID: r.ClientOrderID}, nil
	}
	_, err = ex.submitOrderWith(t.Context(), &order.Submit{Exchange: ex.Name, Type: order.Market, Side: order.Buy, Pair: spotBTCUSD, AssetType: asset.Margin, Amount: 0.001, ClientOrderID: "margin_placing"}, placing, nil)
	require.NoError(t, err, "submitOrderWith must not error")
	exp = []any{[]fill.Data{{
		Timestamp:     time.UnixMilli(1613575617290),
		Exchange:      ex.Name,
		AssetType:     asset.Margin,
		CurrencyPair:  spotBTCUSD,
		Side:          order.Buy,
		OrderID:       "19848531",
		ClientOrderID: "margin_placing",
		TradeID:       "38554671",
		Price:         51000,
		Amount:        0.001,
	}}}
	assert.Equal(t, exp, relayedData(ex), "a margin order's trade arriving while the order is placed should be filled as margin")
}

func TestTrackMarginOrder(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.trackMarginOrder(asset.Margin, "1")
	assert.True(t, ex.isMarginOrder("1", "", "", ""), "isMarginOrder should report an order tracked as a margin order by its order ID")
	assert.True(t, ex.isMarginOrder("1", "c1", "", ""), "isMarginOrder should report an order tracked as a margin order by its order ID whatever its client order ID")
	assert.False(t, ex.isMarginOrder("2", "", "", ""), "trackMarginOrder should track no order it is not given")
	assert.False(t, ex.isMarginOrder("", "1", "", ""), "isMarginOrder should keep order IDs and client order IDs apart")

	ex.trackMarginOrder(asset.PerpetualSwap, "3")
	ex.trackMarginOrder(asset.Futures, "1")
	assert.False(t, ex.isMarginOrder("3", "", "", ""), "trackMarginOrder should not track a derivative's order")
	assert.True(t, ex.isMarginOrder("1", "", "", ""), "trackMarginOrder should leave a margin order tracked for a derivative's order")

	ex.trackMarginOrder(asset.Spot, "1")
	assert.False(t, ex.isMarginOrder("1", "", "", ""), "trackMarginOrder should track an order trading as spot as no margin order by its order ID")
	ex.trackMarginOrder(asset.Margin, "1")
	assert.True(t, ex.isMarginOrder("1", "", "", ""), "trackMarginOrder should track an order by the asset it was tracked with last")

	length := ex.marginOrders.Len()
	ex.trackMarginOrder(asset.Margin, "")
	assert.Equal(t, length, ex.marginOrders.Len(), "trackMarginOrder should not track an empty order ID")

	// Orders can share a client order ID, so once the margin order's order ID is known neither an order known to trade as
	// spot by its order ID nor one not known by its order ID is taken for it
	ex.trackMarginOrder(asset.Spot, "101")
	ex.trackMarginOrder(asset.Margin, "102")
	assert.False(t, ex.isMarginOrder("101", "shared", "", ""), "isMarginOrder should tell an order known by its order ID by that alone")
	assert.False(t, ex.isMarginOrder("103", "shared", "", ""), "isMarginOrder should not take an order not known by its order ID for the margin order sharing its client order ID once that order's ID is known")

	var untracked Exchange
	untracked.trackMarginOrder(asset.Margin, "1")
	assert.False(t, untracked.isMarginOrder("1", "", "", ""), "isMarginOrder should report no order without a margin order cache")
}

func TestTrackClientOrderID(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	// Order 1 is known by its order ID, and the margin order sent with client order ID c1 awaits its outcome
	ex.trackMarginOrder(asset.Margin, "1")
	sent := ex.trackClientOrderID(asset.Margin, "c1", "BTC_USD", "BUY")
	assert.Equal(t, clientOrderSend{clientOrderID: "c1", instrument: "BTC_USD", side: "BUY", seq: sent.seq, margin: true}, sent, "trackClientOrderID should return the margin order it tracks, on its instrument and side")
	assert.NotZero(t, sent.seq, "trackClientOrderID should number the order it tracks")
	assert.True(t, ex.isMarginOrder("", "c1", "BTC_USD", "BUY"), "isMarginOrder should report an order tracked as a margin order by its client order ID")
	assert.True(t, ex.isMarginOrder("2", "c1", "BTC_USD", "BUY"), "isMarginOrder should report an order whose client order ID is tracked")
	assert.False(t, ex.isMarginOrder("c1", "1", "BTC_USD", "BUY"), "isMarginOrder should keep order IDs and client order IDs apart")
	assert.False(t, ex.isMarginOrder("", "", "BTC_USD", "BUY"), "isMarginOrder should not report an order without IDs")
	next := ex.trackClientOrderID(asset.Margin, "c2", "", "")
	assert.Greater(t, next.seq, sent.seq, "trackClientOrderID should number each order it tracks after those tracked before it")

	for _, tc := range []struct {
		name          string
		a             asset.Item
		clientOrderID string
	}{
		{"a perpetual swap's order", asset.PerpetualSwap, "c3"},
		{"a future's order", asset.Futures, "c3"},
		{"a margin order without a client order ID", asset.Margin, ""},
		{"a spot order without a margin order sharing its client order ID", asset.Spot, "c3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Zero(t, ex.trackClientOrderID(tc.a, tc.clientOrderID, "", ""), "trackClientOrderID should not track the order")
			assert.False(t, ex.isMarginOrder("", tc.clientOrderID, "", ""), "isMarginOrder should not report the order as a margin order")
		})
	}

	t.Run("no margin order cache", func(t *testing.T) {
		t.Parallel()
		var untracked Exchange
		assert.Zero(t, untracked.trackClientOrderID(asset.Margin, "c1", "", ""), "trackClientOrderID should track nothing without a margin order cache")
		assert.False(t, untracked.isMarginOrder("", "c1", "", ""), "isMarginOrder should report no order without a margin order cache")
	})

	t.Run("client ID fallback expires when exchange ID is known", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sent := ex.trackClientOrderID(asset.Margin, "shared", "", "")
		assert.True(t, ex.isMarginOrder("102", "shared", "", ""), "isMarginOrder should report a margin order awaiting its order ID by its client order ID")
		ex.trackMarginOrder(asset.Margin, "102")
		ex.untrackClientOrderID(sent)
		assert.True(t, ex.isMarginOrder("102", "", "", ""), "isMarginOrder should report the margin order by its order ID once known")
		assert.False(t, ex.isMarginOrder("103", "shared", "", ""), "isMarginOrder should not take another order sharing the client order ID for the margin order once its order ID is known")
	})

	// Each step sends an order with the shared client order ID, as +m1 for a margin order and +s1 for a spot one, or gives
	// the order sent at that step its outcome, as -m1 and -s1
	for _, tc := range []struct {
		name  string
		steps []string
		// margin is whether the client order ID is tracked as a margin order's after each step
		margin []bool
	}{
		{"a margin order", []string{"+m1", "-m1"}, []bool{true, false}},
		{"a spot order alone", []string{"+s1", "-s1"}, []bool{false, false}},
		{"a spot order sent behind a margin order and given its outcome first", []string{"+m1", "+s1", "-s1", "-m1"}, []bool{true, false, true, false}},
		{"a spot order sent behind a margin order given its outcome first", []string{"+m1", "+s1", "-m1", "-s1"}, []bool{true, false, false, false}},
		{"a margin order sent behind a spot order", []string{"+s1", "+m1", "-s1", "-m1"}, []bool{false, true, true, false}},
		{"a margin order sent behind a spot order awaiting its outcome", []string{"+m1", "+s1", "+m2", "-s1", "-m2", "-m1"}, []bool{true, false, true, true, true, false}},
		{"the latest order still awaiting its outcome", []string{"+m1", "+s1", "+m2", "-m2", "-s1", "-m1"}, []bool{true, false, true, false, true, false}},
		{"margin orders given their outcomes in the order sent", []string{"+m1", "+m2", "-m1", "-m2"}, []bool{true, true, true, false}},
		{"margin orders given their outcomes in reverse", []string{"+m1", "+m2", "-m2", "-m1"}, []bool{true, true, true, false}},
		{"a margin order given its outcome twice", []string{"+m1", "+m2", "-m1", "-m1", "-m2"}, []bool{true, true, true, true, false}},
		{"a spot order whose outcome stays unknown", []string{"+m1", "+s1", "-m1", "+m2", "-m2"}, []bool{true, false, false, true, false}},
		{"a margin order whose outcome stays unknown", []string{"+m1", "+s1", "-s1", "+s2", "-s2"}, []bool{true, false, true, false, true}},
		{"spot orders sent behind a margin order", []string{"+m1", "+s1", "+s2", "-s1", "-s2", "-m1"}, []bool{true, false, false, false, true, false}},
		{"spot orders sent behind margin orders", []string{"+m1", "+s1", "+m2", "+s2", "-s2", "-m2", "-s1", "-m1"}, []bool{true, false, true, false, true, false, true, false}},
		{"a margin order sent behind a spot order behind a margin order given its outcome first", []string{"+m1", "+s1", "+m2", "-m1", "-s1", "-m2"}, []bool{true, false, true, true, true, false}},
		{"an order given its outcome again after another is sent", []string{"+m1", "+m2", "-m2", "+s1", "-m2", "-s1", "-m1"}, []bool{true, true, true, false, false, true, false}},
		{"a spot order given its outcome after the client order ID is tracked again", []string{"+m1", "+s1", "-m1", "+m2", "+s2", "-s1", "-s2", "-m2"}, []bool{true, false, false, true, false, false, true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Len(t, tc.margin, len(tc.steps), "each step must have its expectation")
			ex := newTestExchange(t)
			sent := make(map[string]clientOrderSend)
			for i, step := range tc.steps {
				a := asset.Margin
				if step[1] == 's' {
					a = asset.Spot
				}
				if step[0] == '+' {
					sent[step[1:]] = ex.trackClientOrderID(a, "shared", "", "")
				} else {
					ex.untrackClientOrderID(sent[step[1:]])
				}
				assert.Equalf(t, tc.margin[i], ex.isMarginOrder("", "shared", "", ""), "isMarginOrder should report whether the client order ID is a margin order's after %s", strings.Join(tc.steps[:i+1], " "))
				assert.Falsef(t, ex.isMarginOrder("", "other", "", ""), "isMarginOrder should not report another client order ID as a margin order's after %s", strings.Join(tc.steps[:i+1], " "))
			}
		})
	}

	t.Run("margin orders sharing a client order ID sent and answered concurrently", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for range 500 {
					sent := ex.trackClientOrderID(asset.Margin, "shared", "", "")
					if !assert.True(t, ex.isMarginOrder("", "shared", "", ""), "a client order ID should stay tracked while a margin order sent with it awaits its outcome") {
						return
					}
					ex.untrackClientOrderID(sent)
				}
			})
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(mockRequestTimeout):
			require.FailNow(t, "the margin orders must be tracked and untracked")
		}
		assert.False(t, ex.isMarginOrder("", "shared", "", ""), "the client order ID should not be tracked once every margin order sent with it has its outcome")
	})
}

func TestWebsocketTransactions(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.transactions", 0)), "wsHandleChannelData must not error for the acknowledgement")
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.transactions", 1)), "wsHandleChannelData must not error")
	exp := []any{[]TransactionResponse{
		{
			AccountID:           documentedAccountID,
			EventDate:           "2021-02-18",
			JournalType:         JournalTypeTrading,
			JournalID:           "187078",
			TransactionQuantity: preciseNumber("-0.0005"),
			TransactionCost:     preciseNumber("-24.500000"),
			RealisedPNL:         preciseNumber("-0.006125"),
			OrderID:             "72062",
			TradeID:             "71497",
			TradeMatchID:        "8625",
			EventTime:           types.Time(time.UnixMilli(1613640752166)),
			EventTimeNano:       types.Time(time.Unix(0, 1613640752166234567)),
			ClientOrderID:       "6ac2421d-5078-4ef6-a9d5-9680602ce123",
			TakerSide:           TakerSideMaker,
			Side:                SideSell,
			InstrumentName:      "BTCUSD-PERP",
		},
		{
			AccountID:           documentedAccountID,
			EventDate:           "2021-02-18",
			JournalType:         JournalTypeSessionSettle,
			JournalID:           "186959",
			TransactionQuantity: preciseNumber("0"),
			TransactionCost:     preciseNumber("0.000000"),
			RealisedPNL:         preciseNumber("-0.007800"),
			TradeMatchID:        "0",
			EventTime:           types.Time(time.UnixMilli(1613638800002)),
			EventTimeNano:       types.Time(time.Unix(0, 1613638800002124563)),
			InstrumentName:      "BTCUSD-PERP",
			IsolationID:         "19848526",
			IsolationType:       IsolationTypeIsolatedMargin,
		},
	}}
	assert.Equal(t, exp, relayedData(ex), "the transactions should be relayed")

	// Crypto.com's AsyncAPI document gives a transaction's journal ID as a bare integer
	push := `{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.transactions","channel":"user.transactions","data":[{"journal_id":55512345,"instrument_name":"BTCUSD-PERP","transaction_qty":"-1.0","transaction_cost":"62500.00","realized_pnl":"120.25","journal_type":"TRADING"}]}}`
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, []byte(push)), "wsHandleChannelData must not error for a bare journal ID")
	exp = []any{[]TransactionResponse{{
		JournalType:         JournalTypeTrading,
		JournalID:           "55512345",
		TransactionQuantity: preciseNumber("-1.0"),
		TransactionCost:     preciseNumber("62500.00"),
		RealisedPNL:         preciseNumber("120.25"),
		InstrumentName:      "BTCUSD-PERP",
	}}}
	assert.Equal(t, exp, relayedData(ex), "a transaction with a bare journal ID should be relayed")
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, []byte(`{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.transactions","channel":"user.transactions","data":[]}}`)), "wsHandleChannelData must not error without transactions")
	assert.Empty(t, relayedData(ex), "nothing should be relayed without transactions")
}

func TestWebsocketUserBalance(t *testing.T) { //nolint:tparallel // the cases change one exchange's stored balances in order
	t.Parallel()
	ex := newTestExchange(t)
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")

	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.balance", 0)), "wsHandleChannelData must not error")
	relayed := relayedData(ex)
	require.Len(t, relayed, 1, "the balances must be relayed once")
	subAccts, ok := relayed[0].(accounts.SubAccounts)
	require.True(t, ok, "the balances must be relayed as sub accounts")
	for _, subAcct := range subAccts {
		for c, b := range subAcct.Balances {
			// The push leaves the update time out, so the account store stamps it
			assert.WithinDurationf(t, time.Now(), b.UpdatedAt, time.Minute, "the %s %s balance should be stamped when it was saved", subAcct.AssetType, c)
			b.UpdatedAt = time.Time{}
			subAcct.Balances[c] = b
		}
	}
	exp := accounts.SubAccounts{{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{
		currency.CRO: {Currency: currency.CRO, Total: 24422.72427884, Free: 24422.72427884},
		currency.USD: {Currency: currency.USD, Total: 3113.50747209, Free: 3113.50747209},
	}}}
	assert.Equal(t, exp, subAccts, "the balances should be relayed once, as every asset trades from the one wallet")
	all, err := ex.Accounts.CurrencyBalances(nil, asset.All)
	require.NoError(t, err, "CurrencyBalances must not error")
	assert.Equal(t, 3113.50747209, all[currency.USD].Total, "every asset's balances together should hold the one wallet once")

	// Crypto.com's docs leave out whether a push holds every currency, so a push leaving one out keeps it
	usdOnly := `{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.balance","channel":"user.balance","data":[{"instrument_name":"USD","position_balances":[{"instrument_name":"USD","quantity":"3113.50747209","reserved_qty":"0.00000000"}]}]}}`

	// The cases change the balances ex stores in order, so the second checks the currency it leaves out is kept
	for _, tc := range []struct {
		name  string
		frame []byte
		usd   accounts.Balance
	}{
		{"a change", accountFrame(t, "user.balance", 1), accounts.Balance{Currency: currency.USD, Total: 3113.50747209, Hold: 100, Free: 3013.50747209}},
		{"a change leaving a currency out", []byte(usdOnly), accounts.Balance{Currency: currency.USD, Total: 3113.50747209, Free: 3113.50747209}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoErrorf(t, ex.wsHandleChannelData(t.Context(), nil, tc.frame), "wsHandleChannelData must not error for %s", tc.name)
			assert.Lenf(t, relayedData(ex), 1, "%s should be relayed once", tc.name)
			stored, err := ex.Accounts.CurrencyBalances(creds, asset.Spot)
			require.NoError(t, err, "the balances must be stored")
			for c, b := range stored {
				b.UpdatedAt = time.Time{}
				stored[c] = b
			}
			exp := accounts.CurrencyBalances{
				currency.CRO: {Currency: currency.CRO, Total: 24422.72427884, Free: 24422.72427884},
				currency.USD: tc.usd,
			}
			assert.Equalf(t, exp, stored, "the balances should take %s, keeping any currency it leaves out", tc.name)
		})
	}

	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, []byte(`{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.balance","channel":"user.balance","data":[]}}`)), "wsHandleChannelData must not error without balances")
	assert.ErrorIs(t, ex.wsHandleChannelData(t.Context(), nil, []byte(`{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.balance","channel":"user.balance","data":{}}}`)), errMalformedWebsocketMessage, "wsHandleChannelData should refuse balances it cannot decode")
	assert.Empty(t, relayedData(ex), "nothing should be relayed without balances, or for balances that cannot be decoded")

	unauthenticated := newTestExchange(t)
	sharedtestvalues.SetTestCredentials(unauthenticated, &accounts.Credentials{})
	// Checking the credentials, which the mock skips, refuses empty ones with an error the account store's check does not
	// export
	unauthenticated.SkipAuthCheck = false
	assert.ErrorIs(t, unauthenticated.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.balance", 0)), exchange.ErrCredentialsAreEmpty, "wsHandleChannelData should report balances it cannot store")
	assert.Empty(t, relayedData(unauthenticated), "balances that cannot be stored should not be relayed")
}

// documentedPositions returns the documented positions testdata/wsAccount.json holds, as the user.positions channel
// reports them
func documentedPositions() (cross, isolated PositionResponse) {
	cross = PositionResponse{
		AccountID:                 documentedAccountID,
		InstrumentName:            "BTCUSD-PERP",
		InstrumentType:            InstrumentTypePerpetualSwap,
		Quantity:                  preciseNumber("-0.1984"),
		Cost:                      preciseNumber("-10159.573500"),
		OpenPositionPNL:           preciseNumber("-497.743736"),
		OpenPositionCost:          preciseNumber("-10159.352200"),
		SessionPNL:                preciseNumber("2.236145"),
		UpdateTime:                types.Time(time.UnixMilli(1613552240770)),
		SessionUnrealisedPNL:      preciseNumber("-497.743736"),
		PositionInitialMargin:     preciseNumber("1065.731724"),
		PositionMaintenanceMargin: preciseNumber("532.865862"),
		MarketValue:               preciseNumber("-10657.315904"),
		MarkPrice:                 53716.31,
		TargetLeverage:            10,
		Leverage:                  10,
		LiquidationPrice:          88765.80,
	}
	isolated = cross
	isolated.UpdateTime = types.Time(time.UnixMilli(1613552240771))
	isolated.IsolationID = "19848526"
	isolated.IsolationType = IsolationTypeIsolatedMargin
	isolated.LiquidationPrice = 58700.00
	isolated.IsolatedMarginBalance = preciseNumber("1100.00000000")
	return cross, isolated
}

// documentedPositionCores returns the documented positions' core fields, which the user.position_balance channel
// reports alone
func documentedPositionCores() (cross, isolated PositionResponse) {
	cross = PositionResponse{
		AccountID:        documentedAccountID,
		InstrumentName:   "BTCUSD-PERP",
		InstrumentType:   InstrumentTypePerpetualSwap,
		Quantity:         preciseNumber("-0.1984"),
		Cost:             preciseNumber("-10159.573500"),
		OpenPositionPNL:  preciseNumber("-497.743736"),
		OpenPositionCost: preciseNumber("-10159.352200"),
		SessionPNL:       preciseNumber("2.236145"),
		UpdateTime:       types.Time(time.UnixMilli(1613552240770)),
	}
	isolated = cross
	isolated.UpdateTime = types.Time(time.UnixMilli(1613552240771))
	isolated.IsolationID = "19848526"
	isolated.IsolationType = IsolationTypeIsolatedMargin
	return cross, isolated
}

func TestWebsocketPositions(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.positions", 0)), "wsHandleChannelData must not error")
	cross, isolated := documentedPositions()
	exp := []any{[]PositionResponse{cross, isolated}}
	assert.Equal(t, exp, relayedData(ex), "the positions should be relayed")
}

func TestWebsocketAccountRisk(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.account_risk", 0)), "wsHandleChannelData must not error for the acknowledgement")
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.account_risk", 1)), "wsHandleChannelData must not error")
	exp := []any{[]WebsocketAccountRisk{documentedAccountRisk()}}
	assert.Equal(t, exp, relayedData(ex), "the account's risk should be relayed with the account the push names")
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, []byte(`{"id":-1,"method":"subscribe","code":0,"result":{"account_id":"`+documentedAccountID+`","subscription":"user.account_risk","channel":"user.account_risk","data":[]}}`)), "wsHandleChannelData must not error without risk")
	assert.Empty(t, relayedData(ex), "nothing should be relayed without risk")
	assert.ErrorIs(t, ex.wsHandleChannelData(t.Context(), nil, []byte(`{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.account_risk","channel":"user.account_risk","data":{}}}`)), errMalformedWebsocketMessage, "wsHandleChannelData should refuse risk it cannot decode")
}

// documentedAccountRisk returns the account's risk testdata/wsAccount.json holds, with the account its push names
func documentedAccountRisk() WebsocketAccountRisk {
	cross, isolated := documentedPositions()
	return WebsocketAccountRisk{
		AccountID:                  documentedAccountID,
		InstrumentName:             "USD",
		TotalAvailableBalance:      preciseNumber("4721.05898582"),
		TotalMarginBalance:         preciseNumber("7595.42571782"),
		TotalInitialMargin:         preciseNumber("2874.36673202"),
		TotalMaintenanceMargin:     preciseNumber("1437.18336601"),
		TotalPositionCost:          preciseNumber("14517.54641301"),
		TotalCashBalance:           preciseNumber("7890.00320721"),
		TotalCollateralValue:       preciseNumber("7651.18811483"),
		TotalSessionUnrealisedPNL:  preciseNumber("-55.76239701"),
		TotalSessionRealisedPNL:    preciseNumber("0.00000000"),
		TotalEffectiveLeverage:     1.9040123,
		PositionLimit:              preciseNumber("3000000.00000000"),
		UsedPositionLimit:          preciseNumber("40674.69622001"),
		TotalIsolatedCashBalance:   preciseNumber("1100.00000000"),
		TotalPositionInitialMargin: preciseNumber("486.31273202"),
		TotalHaircut:               preciseNumber("2388.054"),
		TotalRiskExposure:          preciseNumber("21314.63358080"),
		TotalBorrow:                preciseNumber("0"),
		MarginScore:                0.18922,
		CreditLimits:               []json.RawMessage{},
		Balances: []CollateralBalance{
			{
				InstrumentName:           "CRO",
				Quantity:                 preciseNumber("24422.72427884"),
				MarketValue:              preciseNumber("4776.107959969951"),
				CollateralEligible:       true,
				Haircut:                  0.5,
				CollateralAmount:         preciseNumber("2388.053979984976"),
				MaximumWithdrawalBalance: preciseNumber("24422.72427884"),
				ReservedQuantity:         preciseNumber("0.00000000"),
			},
			{
				InstrumentName:           "USD",
				Quantity:                 preciseNumber("3113.50747209"),
				MarketValue:              preciseNumber("3113.50747209"),
				CollateralEligible:       true,
				CollateralAmount:         preciseNumber("3113.50747209"),
				MaximumWithdrawalBalance: preciseNumber("3113.50747209"),
				ReservedQuantity:         preciseNumber("0.00000000"),
			},
		},
		Positions: []PositionResponse{cross},
		IsolatedPositions: []AccountRiskIsolatedPosition{{
			InstrumentName:             "USD",
			TotalAvailableBalance:      preciseNumber("34.26827600"),
			TotalMarginBalance:         preciseNumber("602.25626400"),
			TotalInitialMargin:         preciseNumber("567.98798800"),
			TotalMaintenanceMargin:     preciseNumber("283.99399400"),
			TotalPositionCost:          preciseNumber("10159.57350000"),
			TotalCashBalance:           preciseNumber("1100.00000000"),
			TotalCollateralValue:       preciseNumber("1100.00000000"),
			TotalSessionUnrealisedPNL:  preciseNumber("-497.74373600"),
			TotalSessionRealisedPNL:    preciseNumber("0.00000000"),
			TotalEffectiveLeverage:     17.695111,
			PositionLimit:              preciseNumber("3000000.00000000"),
			UsedPositionLimit:          preciseNumber("10657.31679040"),
			TotalIsolatedCashBalance:   preciseNumber("0.00000000"),
			TotalPositionInitialMargin: preciseNumber("567.98798800"),
			TotalHaircut:               preciseNumber("0"),
			IsolationID:                "19848526",
			Leverage:                   10,
			IsolationType:              IsolationTypeIsolatedMargin,
			Balances: []CollateralBalance{{
				InstrumentName:           "USD",
				Quantity:                 preciseNumber("1100.00000000"),
				MarketValue:              preciseNumber("1100.00000000"),
				CollateralEligible:       true,
				CollateralAmount:         preciseNumber("1100.00000000"),
				MaximumWithdrawalBalance: preciseNumber("34.26827600"),
				ReservedQuantity:         preciseNumber("0.00000000"),
			}},
			Positions: []PositionResponse{isolated},
		}},
	}
}

func TestWebsocketPositionBalance(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.position_balance", 0)), "wsHandleChannelData must not error for the acknowledgement")
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.position_balance", 1)), "wsHandleChannelData must not error")
	cross, isolated := documentedPositionCores()
	exp := []any{[]WebsocketPositionBalance{{
		Balances: []CollateralBalance{
			{InstrumentName: "CRO", Quantity: preciseNumber("24422.72427884"), UpdateTime: types.Time(time.UnixMilli(1613552240770))},
			{InstrumentName: "USD", Quantity: preciseNumber("3113.50747209"), UpdateTime: types.Time(time.UnixMilli(1613552240770))},
		},
		Positions: []PositionResponse{cross},
		IsolatedPositions: []PositionBalanceIsolatedPosition{{
			IsolationID:   "19848526",
			Leverage:      10,
			IsolationType: IsolationTypeIsolatedMargin,
			Balances:      []CollateralBalance{{InstrumentName: "USD", Quantity: preciseNumber("1100.00000000"), UpdateTime: types.Time(time.UnixMilli(1613552240771))}},
			Positions:     []PositionResponse{isolated},
		}},
	}}}
	assert.Equal(t, exp, relayedData(ex), "the collateral balances and positions should be relayed")
}

func TestWebsocketOTCQuoteRequests(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	for i := range 3 {
		require.NoErrorf(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.otc_qr.requests", i)), "wsHandleChannelData must not error for frame %d", i)
	}
	exp := []any{
		[]OTCQuoteRequestResponse{{QuoteRequestID: "88997712345", ClientQuoteRequestID: "abcd13456", Status: OTCQuoteRequestStatusActive}},
		[]OTCQuoteRequestResponse{{QuoteRequestID: "88997712345", ClientQuoteRequestID: "abcd13456", Status: OTCQuoteRequestStatusCompleted}},
	}
	assert.Equal(t, exp, relayedData(ex), "the quote requests should be relayed as their statuses change")
}

func TestWebsocketOTCQuotes(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.otc_qr.quotes", 1)), "wsHandleChannelData must not error")
	exp := []any{[]OTCQuoteResponse{{
		QuoteID:              "11223344556677",
		QuoteRequestID:       "88997712345",
		ClientQuoteRequestID: "abcd13456",
		Status:               OTCQuoteStatusActive,
		Reason:               "NO_ERROR",
		ResponseTime:         types.Time(time.Unix(0, 1695153400000000000)),
		ExpiryTime:           types.Time(time.Unix(0, 1695153405000000000)),
		Legs:                 []OTCQuoteLeg{{InstrumentName: "BTC_USD", Quantity: 1, Bid: 95085.99, Ask: 96086.01, Type: OTCLegTypePrice}},
	}}}
	assert.Equal(t, exp, relayedData(ex), "the quote should be relayed")
}

func TestWebsocketOTCDeals(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	for i := 1; i < 3; i++ {
		require.NoErrorf(t, ex.wsHandleChannelData(t.Context(), nil, accountFrame(t, "user.otc.deals", i)), "wsHandleChannelData must not error for frame %d", i)
	}
	deal := OTCDealResponse{
		DealID:         "111222333444555777",
		ClientDealID:   "external_deal_id_123",
		QuoteID:        "11223344556677",
		QuoteRequestID: "88997712345",
		DealType:       OTCDealTypeQuoteRequest,
		DealStatus:     OTCDealStatusAccepted,
		Reason:         "NO_ERROR",
		UpdateTime:     types.Time(time.Unix(0, 1695153401000000000)),
		Legs:           []OTCDealLeg{{InstrumentName: "BTC_USD", Side: SideBuy, Price: preciseNumber("96086.01"), Quantity: preciseNumber("1"), Type: OTCLegTypePrice}},
	}
	settled := deal
	settled.DealStatus = OTCDealStatusSettled
	settled.UpdateTime = types.Time(time.Unix(0, 1695153402000000000))
	settled.Legs = []OTCDealLeg{{InstrumentName: "BTC_USD", Side: SideBuy, Price: preciseNumber("96086.01"), Quantity: preciseNumber("1"), ExecutedQuantity: preciseNumber("1"), ExecutedNotional: preciseNumber("96086.01"), Type: OTCLegTypePrice}}
	exp := []any{[]OTCDealResponse{deal}, []OTCDealResponse{settled}}
	assert.Equal(t, exp, relayedData(ex), "the deal should be relayed as its status changes")
}

func TestWebsocketUserDataConnect(t *testing.T) {
	t.Parallel()
	venue := newUserDataVenue(t)
	subs := make(subscription.List, 0, len(defaultSubscriptions))
	for _, s := range defaultSubscriptions {
		if s.Authenticated {
			subs = append(subs, s.Clone())
		}
	}
	ex, err := newUserDataTestExchange(t, venue, subs)
	require.NoError(t, err, "Connect must subscribe the user channels")

	stored := ex.Websocket.GetSubscriptions()
	require.Len(t, stored, len(subs), "each user channel must be stored")
	for _, s := range stored {
		assert.Equalf(t, subscription.SubscribedState, s.State(), "%s should be subscribed", s.QualifiedChannel)
	}
	assert.Len(t, venue.received(websocketMethodAuth), 2, "the user and trade connections should authenticate")
	requests := venue.received(websocketMethodSubscribe)
	require.Len(t, requests, 1, "the user channels must be subscribed in one request")
	assert.JSONEq(t, `{"channels":["user.order","user.advance.order","user.trade","user.balance","user.positions"]}`, string(requests[0].Params), "the user channels should be subscribed for every instrument")
	_, err = ex.Websocket.GetConnection(websocketMarketDataConnection)
	assert.Error(t, err, "no market data connection should be dialled for the user channels")

	// The positions are answered last, so every user channel's frames have been handled once they are relayed
	var relayed []any
	require.Eventually(t, func() bool {
		relayed = append(relayed, relayedData(ex)...)
		return slices.ContainsFunc(relayed, func(data any) bool {
			_, ok := data.([]PositionResponse)
			return ok
		})
	}, 10*time.Second, 10*time.Millisecond, "the positions must be relayed")
	var orders [][]order.Detail
	var tradeIDs []string
	for _, data := range relayed {
		switch d := data.(type) {
		case []order.Detail:
			orders = append(orders, d)
		case []WebsocketUserTrade:
			for i := range d {
				tradeIDs = append(tradeIDs, d[i].TradeID)
			}
		case accounts.SubAccounts, []PositionResponse:
		default:
			assert.Failf(t, "only the user channels' data should be relayed", "relayed %T: %v", data, data)
		}
	}
	perpetual, marginOrder := documentedOrderDetails(ex.Name)
	exp := [][]order.Detail{{perpetual}, {marginOrder}, documentedAdvancedOrderLegs(ex.Name)}
	assert.Equal(t, exp, orders, "the open orders each acknowledgement carries and the orders pushed after should be relayed")
	assert.Equal(t, []string{"38554669", "38554670"}, tradeIDs, "the trades the acknowledgement carries and the trade pushed after should be relayed")

	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	balances, err := ex.Accounts.CurrencyBalances(creds, asset.Spot)
	require.NoError(t, err, "the balances must be stored")
	usd := balances[currency.USD]
	usd.UpdatedAt = time.Time{}
	assert.Equal(t, accounts.Balance{Currency: currency.USD, Total: 3113.50747209, Hold: 100, Free: 3013.50747209}, usd, "the balances the acknowledgement carries should be stored, then changed by the push after")
}

// documentedOrders returns the orders a recorded order channel frame holds
func documentedOrders(t *testing.T, frame []byte) []OrderResponse {
	t.Helper()
	var orders []OrderResponse
	require.NoError(t, json.Unmarshal(channelPush(t, frame).Data, &orders), "the frame's orders must decode")
	return orders
}

// documentedTrades returns the trades a recorded user.trade frame holds
func documentedTrades(t *testing.T, frame []byte) []WebsocketUserTrade {
	t.Helper()
	var trades []WebsocketUserTrade
	require.NoError(t, json.Unmarshal(channelPush(t, frame).Data, &trades), "the frame's trades must decode")
	return trades
}

// userChannelPush returns a user channel's push of data
func userChannelPush(channel, data string) *websocketChannelPush {
	return &websocketChannelPush{Subscription: channel, Channel: channel, Data: json.RawMessage(data)}
}

func TestWebsocketHandleUserOrders(t *testing.T) { //nolint:tparallel // the cases share one exchange, the margin orders it tracks and its data handler in order
	t.Parallel()
	ex := newTestExchange(t)
	perpetual, marginOrder := documentedOrderDetails(ex.Name)
	untold := `{"order_id":"1","order_type":"NOPE","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD"},{"order_id":"2","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC"}`
	told := `{"order_id":"3","order_type":"LIMIT","side":"SELL","time_in_force":"GOOD_TILL_CANCEL","exec_inst":[],"quantity":"0.0100","limit_price":"60000.0","status":"ACTIVE","instrument_name":"BTC_USD","fee_instrument_name":"USD","create_time":1613575617173,"update_time":1613575617173}`
	toldDetail := order.Detail{
		Exchange:        ex.Name,
		OrderID:         "3",
		Pair:            spotBTCUSD,
		AssetType:       asset.Spot,
		Side:            order.Sell,
		Type:            order.Limit,
		Status:          order.Active,
		TimeInForce:     order.GoodTillCancel,
		Price:           60000,
		Amount:          0.01,
		RemainingAmount: 0.01,
		CostAsset:       currency.USD,
		FeeAsset:        currency.USD,
		Date:            time.UnixMilli(1613575617173),
		LastUpdated:     time.UnixMilli(1613575617173),
	}
	untoldErrors := []error{order.ErrUnrecognisedOrderType, errMalformedInstrumentName}
	untoldOrders := []string{"user.order order 1:", "user.order order 2:"}
	// The cases share ex, which tracks the margin orders it is told of, and drain its data handler in order
	for _, tc := range []struct {
		name    string
		push    *websocketChannelPush
		relayed []any
		// errs are the errors reported, and reported what the error says of the orders it is about
		errs     []error
		reported []string
	}{
		{name: "the open orders on subscribing", push: channelPush(t, accountFrame(t, "user.order", 0)), relayed: []any{[]order.Detail{perpetual}}},
		{name: "an order pushed as it changes", push: channelPush(t, accountFrame(t, "user.order", 1)), relayed: []any{[]order.Detail{marginOrder}}},
		{name: "an advanced order's legs", push: channelPush(t, accountFrame(t, "user.advance.order", 0)), relayed: []any{documentedAdvancedOrderLegs(ex.Name)}},
		{name: "orders whose details cannot be told reported, the others relayed", push: userChannelPush(channelUserOrder, `[`+untold+`,`+told+`]`), relayed: []any{[]order.Detail{toldDetail}}, errs: untoldErrors, reported: untoldOrders},
		{name: "orders none of whose details can be told", push: userChannelPush(channelUserOrder, `[`+untold+`]`), errs: untoldErrors, reported: untoldOrders},
		{name: "no orders", push: userChannelPush(channelUserOrder, `[]`)},
		{name: "orders that cannot be decoded", push: userChannelPush(channelUserOrder, `{}`), errs: []error{errMalformedWebsocketMessage}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ex.wsHandleUserOrders(t.Context(), tc.push)
			if len(tc.errs) == 0 {
				assert.NoError(t, err, "wsHandleUserOrders should not error")
			}
			for _, want := range tc.errs {
				assert.ErrorIs(t, err, want, "wsHandleUserOrders should report each order whose detail it cannot tell")
			}
			for _, text := range tc.reported {
				assert.ErrorContains(t, err, text, "wsHandleUserOrders should name the channel and each order whose detail it cannot tell")
			}
			assert.Equal(t, tc.relayed, relayedData(ex), "wsHandleUserOrders should relay the details of the orders it can tell")
		})
	}
	assert.True(t, ex.isMarginOrder(marginOrder.OrderID, "", "", ""), "wsHandleUserOrders should track a margin order as one for its trades")

	t.Run("orders that cannot be relayed", func(t *testing.T) {
		full := fillDataHandler(t, ex)
		assert.ErrorIs(t, ex.wsHandleUserOrders(t.Context(), channelPush(t, accountFrame(t, "user.order", 0))), full, "wsHandleUserOrders should report orders it cannot relay")
	})
}

func TestUserOrderDetail(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	perpetualOrder := documentedOrders(t, accountFrame(t, "user.order", 0))[0]
	marginOrder := documentedOrders(t, accountFrame(t, "user.order", 1))[0]
	perpetualDetail, marginDetail := documentedOrderDetails(ex.Name)
	spotOrder := marginOrder
	spotOrder.ExecutionInstructions = nil
	spotDetail := marginDetail
	spotDetail.AssetType, spotDetail.MarginType = asset.Spot, margin.Unset
	futureOrder := perpetualOrder
	futureOrder.InstrumentName = "BTCUSD-261030"
	futureDetail := perpetualDetail
	futureDetail.Pair, futureDetail.AssetType = futureBTCUSD, asset.Futures
	marginPerpetualOrder := perpetualOrder
	marginPerpetualOrder.ExecutionInstructions = []string{ExecutionInstructionMarginOrder}
	unnamedOrder := spotOrder
	unnamedOrder.InstrumentName = "BTC"
	untypedOrder := spotOrder
	untypedOrder.OrderType = "NOPE"
	marginLeg := marginOrder
	marginLeg.OrderID, marginLeg.ExchangeOrderID = "5755600460443890101", "5755600460443890177"
	marginLeg.ListID, marginLeg.ContingencyType, marginLeg.LegID = "6498090546073120187", ContingencyTypeSpotAttach, "1"
	marginLegDetail := marginDetail
	marginLegDetail.OrderID = marginLeg.OrderID
	spotLeg := spotOrder
	spotLeg.OrderID, spotLeg.ExchangeOrderID = "5755600460443890102", "5755600460443890178"
	spotLeg.ListID, spotLeg.ContingencyType, spotLeg.LegID = "6498090546073120188", ContingencyTypeSpotAttach, "1"
	spotLegDetail := spotDetail
	spotLegDetail.OrderID = spotLeg.OrderID
	triggerLeg := marginOrder
	triggerLeg.OrderID, triggerLeg.ExchangeOrderID = "5755600460443890104", "5755600460443890180"
	triggerLeg.ListID, triggerLeg.ContingencyType, triggerLeg.LegID = "6498090546073120189", ContingencyTypeOneCancelsTheOther, "2"
	triggerLeg.OrderType, triggerLeg.TimeInForce, triggerLeg.ReferencePrice = OrderTypeStopLoss, TimeInForceGoodTillCancel, preciseNumber("51250.00")
	triggerLegDetail := marginDetail
	triggerLegDetail.OrderID, triggerLegDetail.Type, triggerLegDetail.TimeInForce, triggerLegDetail.TriggerPrice = triggerLeg.OrderID, order.StopMarket, order.GoodTillCancel, 51250
	untypedLeg := marginLeg
	untypedLeg.OrderID, untypedLeg.ExchangeOrderID, untypedLeg.OrderType = "5755600460443890103", "5755600460443890179", "NOPE"
	// trackedOrder is an order's IDs, and whether it is tracked as a margin order
	type trackedOrder struct {
		orderID, clientOrderID string
		isMargin               bool
	}
	// The margin order was sent with its client order ID, which is tracked until its submission learns its outcome
	ex.trackClientOrderID(asset.Margin, marginOrder.ClientOrderID, "", "")
	// The cases share ex and the margin orders it tracks in order
	for _, tc := range []struct {
		name     string
		response *OrderResponse
		exp      *order.Detail
		err      error
		tracked  []trackedOrder
	}{
		{name: "a perpetual swap's order", response: &perpetualOrder, exp: &perpetualDetail, tracked: []trackedOrder{{orderID: perpetualOrder.OrderID}}},
		{
			name: "a spot instrument's order trading on margin", response: &marginOrder, exp: &marginDetail,
			tracked: []trackedOrder{{orderID: marginOrder.OrderID, isMargin: true}, {clientOrderID: marginOrder.ClientOrderID, isMargin: true}},
		},
		{
			name: "the order trading as spot, its client order ID left to the submission that sent it", response: &spotOrder, exp: &spotDetail,
			tracked: []trackedOrder{{orderID: spotOrder.OrderID}, {clientOrderID: spotOrder.ClientOrderID, isMargin: true}, {orderID: spotOrder.OrderID, clientOrderID: spotOrder.ClientOrderID}},
		},
		{
			name: "an advanced order's accepted leg trading on margin, by its order ID and its exchange order ID", response: &marginLeg, exp: &marginLegDetail,
			tracked: []trackedOrder{{orderID: marginLeg.OrderID, isMargin: true}, {orderID: marginLeg.ExchangeOrderID, isMargin: true}},
		},
		{
			name: "an advanced order's accepted leg trading as spot, by its order ID and its exchange order ID", response: &spotLeg, exp: &spotLegDetail,
			tracked: []trackedOrder{{clientOrderID: spotLeg.ClientOrderID, isMargin: true}, {orderID: spotLeg.OrderID, clientOrderID: spotLeg.ClientOrderID}, {orderID: spotLeg.ExchangeOrderID, clientOrderID: spotLeg.ClientOrderID}},
		},
		{
			name: "an OCO's triggered stop loss trading on margin, by its order ID and its exchange order ID", response: &triggerLeg, exp: &triggerLegDetail,
			tracked: []trackedOrder{{orderID: triggerLeg.OrderID, isMargin: true}, {orderID: triggerLeg.ExchangeOrderID, isMargin: true}},
		},
		{name: "a future's order", response: &futureOrder, exp: &futureDetail, tracked: []trackedOrder{{orderID: futureOrder.OrderID}}},
		{name: "a derivative's order naming margin, which trades as the derivative", response: &marginPerpetualOrder, exp: &perpetualDetail, tracked: []trackedOrder{{orderID: marginPerpetualOrder.OrderID}}},
		{name: "an order of an instrument that cannot be named", response: &unnamedOrder, err: errMalformedInstrumentName},
		{name: "an order of a type Crypto.com does not name", response: &untypedOrder, err: order.ErrUnrecognisedOrderType},
		{
			name: "an accepted margin leg of a type Crypto.com does not name, tracked for its trades all the same", response: &untypedLeg, err: order.ErrUnrecognisedOrderType,
			tracked: []trackedOrder{{orderID: untypedLeg.OrderID, isMargin: true}, {orderID: untypedLeg.ExchangeOrderID, isMargin: true}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ex.userOrderDetail(tc.response)
			require.ErrorIs(t, err, tc.err, "userOrderDetail must return the expected error")
			assert.Equal(t, tc.exp, got, "userOrderDetail should return the order's detail as the asset it trades as")
			for _, o := range tc.tracked {
				assert.Equalf(t, o.isMargin, ex.isMarginOrder(o.orderID, o.clientOrderID, "", ""), "userOrderDetail should leave order %q of client order %q tracked as a margin order or not", o.orderID, o.clientOrderID)
			}
		})
	}

	t.Run("an accepted leg pushed again is kept over an order tracked before that push", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		// Room for the leg's two IDs and one other order
		ex.marginOrders = cache.New(3)
		_, err := ex.userOrderDetail(&marginLeg)
		require.NoError(t, err, "userOrderDetail must not error")
		ex.trackMarginOrder(asset.Margin, "19848600")
		_, err = ex.userOrderDetail(&marginLeg)
		require.NoError(t, err, "userOrderDetail must not error for the leg pushed again")
		ex.trackMarginOrder(asset.Margin, "19848601")
		assert.True(t, ex.isMarginOrder(marginLeg.OrderID, "", "", ""), "userOrderDetail should keep a leg pushed again tracked by its order ID")
		assert.True(t, ex.isMarginOrder(marginLeg.ExchangeOrderID, "", "", ""), "userOrderDetail should keep a leg pushed again tracked by its exchange order ID")
		assert.False(t, ex.isMarginOrder("19848600", "", "", ""), "the order tracked least recently should be forgotten")
	})
}

func TestUntrackClientOrderID(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	// Client order ID c1 is tracked as a margin order's, with a spot order sent behind it, and c2 as two margin orders',
	// and c1 is a margin order's order ID too
	c1 := ex.trackClientOrderID(asset.Margin, "c1", "", "")
	c1Spot := ex.trackClientOrderID(asset.Spot, "c1", "", "")
	c2 := ex.trackClientOrderID(asset.Margin, "c2", "", "")
	c2Again := ex.trackClientOrderID(asset.Margin, "c2", "", "")
	ex.trackMarginOrder(asset.Margin, "c1")
	// The cases call untrackClientOrderID on ex in order, each checking what ex still tracks after
	for _, tc := range []struct {
		name string
		sent clientOrderSend
		// tracked are the client order IDs tracked as margin orders' after
		tracked []string
	}{
		{"an order not tracked", clientOrderSend{}, []string{"c2"}},
		{"an order of a client order ID not tracked", clientOrderSend{clientOrderID: "c3", seq: c1.seq, margin: true}, []string{"c2"}},
		{"an order another client order ID was sent with", clientOrderSend{clientOrderID: "c1", seq: c2.seq, margin: true}, []string{"c2"}},
		{"a spot order sent behind a margin order awaiting its outcome", c1Spot, []string{"c1", "c2"}},
		{"a margin order", c1, []string{"c2"}},
		{"a margin order untracked already", c1, []string{"c2"}},
		{"a margin order beside another awaiting its outcome", c2, []string{"c2"}},
		{"the last margin order awaiting its outcome", c2Again, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex.untrackClientOrderID(tc.sent)
			for _, id := range []string{"c1", "c2", "c3"} {
				assert.Equalf(t, slices.Contains(tc.tracked, id), ex.isMarginOrder("", id, "", ""), "untrackClientOrderID should leave client order ID %s tracked as a margin order's or not", id)
			}
			assert.True(t, ex.isMarginOrder("c1", "", "", ""), "untrackClientOrderID should leave an order ID of the same name tracked")
		})
	}

	t.Run("a spot order left behind once no margin order awaits its outcome", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		marginSent := ex.trackClientOrderID(asset.Margin, "c1", "", "")
		spotSent := ex.trackClientOrderID(asset.Spot, "c1", "", "")
		require.NotZero(t, spotSent, "trackClientOrderID must track a spot order sent behind a margin order")
		ex.untrackClientOrderID(marginSent)
		assert.False(t, ex.marginOrders.Contains(marginOrderKey{id: "c1", client: true}), "untrackClientOrderID should stop tracking the client order ID once no margin order sent with it awaits its outcome")
		assert.Zero(t, ex.trackClientOrderID(asset.Spot, "c1", "", ""), "trackClientOrderID should not track a later spot order whose client order ID no margin order awaits")
		ex.untrackClientOrderID(spotSent)
		assert.False(t, ex.isMarginOrder("", "c1", "", ""), "untrackClientOrderID should leave the client order ID untracked")
	})

	t.Run("a late outcome of an order its client order ID no longer tracks", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		// Room for the client order ID, tracked again for another margin order, and two order IDs, the client order ID used
		// least recently
		ex.marginOrders = cache.New(3)
		marginSent := ex.trackClientOrderID(asset.Margin, "c1", "", "")
		spotSent := ex.trackClientOrderID(asset.Spot, "c1", "", "")
		ex.untrackClientOrderID(marginSent)
		require.NotZero(t, ex.trackClientOrderID(asset.Margin, "c1", "", ""), "trackClientOrderID must track the client order ID again for another margin order")
		ex.trackMarginOrder(asset.Margin, "m1")
		ex.trackMarginOrder(asset.Margin, "m2")
		ex.untrackClientOrderID(spotSent)
		require.True(t, ex.marginOrders.Contains(marginOrderKey{id: "c1", client: true}), "untrackClientOrderID must leave the client order ID tracked for the other margin order")
		ex.trackMarginOrder(asset.Spot, "s1")
		assert.True(t, ex.marginOrders.Contains(marginOrderKey{id: "m1"}), "untrackClientOrderID should leave an order ID used more recently than the client order ID in the cache")
		assert.False(t, ex.marginOrders.Contains(marginOrderKey{id: "c1", client: true}), "untrackClientOrderID should leave the client order ID, which no longer tracked the order it was given, to be forgotten first")
	})

	t.Run("no margin order cache", func(t *testing.T) {
		t.Parallel()
		var untracked Exchange
		assert.NotPanics(t, func() { untracked.untrackClientOrderID(clientOrderSend{clientOrderID: "c1", seq: 1, margin: true}) }, "untrackClientOrderID should pass over an exchange tracking no orders")
	})
}

func TestIsMarginOrder(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	// Order m1 trades on margin and order s1 as spot, known by their order IDs, and the margin order sent with client
	// order ID c1 awaits its order ID
	ex.trackMarginOrder(asset.Margin, "m1")
	ex.trackMarginOrder(asset.Spot, "s1")
	ex.trackClientOrderID(asset.Margin, "c1", "", "")
	// A spot order was sent behind the margin order sent with client order ID c3, both awaiting their outcomes
	ex.trackClientOrderID(asset.Margin, "c3", "", "")
	ex.trackClientOrderID(asset.Spot, "c3", "", "")
	ex.trackClientOrderID(asset.Margin, "c4", "ETH_USD", "BUY")
	ex.trackClientOrderID(asset.Margin, "c5", "BTC_USD", "BUY")
	ex.trackClientOrderID(asset.Spot, "c5", "ETH_USD", "BUY")
	ex.trackClientOrderID(asset.Spot, "c5", "BTC_USD", "SELL")
	ex.trackClientOrderID(asset.Margin, "c6", "eth_usd", "Buy")
	ex.trackClientOrderID(asset.Margin, "c7", "BTC_USD", "BUY")
	ex.trackClientOrderID(asset.Spot, "c7", "btc_usd", "BUY")
	ex.trackClientOrderID(asset.Margin, "c7", "BTC_USD", "SELL")
	for _, tc := range []struct {
		name                   string
		orderID, clientOrderID string
		instrument, side       string
		exp                    bool
	}{
		{name: "an order tracked as a margin order by its order ID", orderID: "m1", clientOrderID: "c2", exp: true},
		{name: "an order tracked as trading as spot by its order ID", orderID: "s1"},
		{name: "an order told apart by its order ID from the margin order sharing its client order ID", orderID: "s1", clientOrderID: "c1"},
		{name: "an order not tracked, of a client order ID tracked as a margin order's", orderID: "o1", clientOrderID: "c1", exp: true},
		{name: "a margin order by its client order ID alone", clientOrderID: "c1", exp: true},
		{name: "an order tracked by neither ID", orderID: "o1", clientOrderID: "c2"},
		{name: "no IDs"},
		{name: "an order ID not taken for a client order ID", clientOrderID: "m1"},
		{name: "a client order ID not taken for an order ID", orderID: "c1"},
		{name: "a client order ID whose latest order awaiting its outcome trades as spot", clientOrderID: "c3"},
		{name: "an order tracked as a margin order by its order ID, of a client order ID whose latest order trades as spot", orderID: "m1", clientOrderID: "c3", exp: true},
		{name: "an order on the instrument and side of the margin order sharing its client order ID", orderID: "o1", clientOrderID: "c4", instrument: "ETH_USD", side: "BUY", exp: true},
		{name: "an order on the instrument and side of the margin order sharing its client order ID, named in another case", orderID: "o1", clientOrderID: "c4", instrument: "eth_usd", side: "Buy", exp: true},
		{name: "an order on the instrument and side of the margin order sharing its client order ID, tracked in another case", orderID: "o1", clientOrderID: "c6", instrument: "ETH_USD", side: "BUY", exp: true},
		{name: "an order on another instrument than the margin order sharing its client order ID", orderID: "o1", clientOrderID: "c4", instrument: "BTC_USD", side: "BUY"},
		{name: "an order on the other side from the margin order sharing its client order ID", orderID: "o1", clientOrderID: "c4", instrument: "ETH_USD", side: "SELL"},
		{name: "an order tracked as a margin order by its order ID, on another instrument than the margin order sharing its client order ID", orderID: "m1", clientOrderID: "c4", instrument: "BTC_USD", side: "BUY", exp: true},
		{name: "an order on the instrument and side of a margin order sent before spot orders on others sharing its client order ID", orderID: "o1", clientOrderID: "c5", instrument: "BTC_USD", side: "BUY", exp: true},
		{name: "an order on the instrument and side of a spot order sent behind a margin order on another instrument", orderID: "o1", clientOrderID: "c5", instrument: "ETH_USD", side: "BUY"},
		{name: "an order on the instrument and side of a spot order sent behind a margin order on its other side", orderID: "o1", clientOrderID: "c5", instrument: "BTC_USD", side: "SELL"},
		{name: "an order on an instrument sharing its base currency with the margin order sharing its client order ID", orderID: "o1", clientOrderID: "c5", instrument: "BTC_USDT", side: "BUY"},
		{name: "an order on the instrument and side of a spot order, tracked in another case, sent between margin orders sharing its client order ID", orderID: "o1", clientOrderID: "c7", instrument: "BTC_USD", side: "BUY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, ex.isMarginOrder(tc.orderID, tc.clientOrderID, tc.instrument, tc.side), "isMarginOrder should report whether order %q of client order %q on %q %q is tracked as a margin order", tc.orderID, tc.clientOrderID, tc.instrument, tc.side)
		})
	}

	t.Run("no margin order cache", func(t *testing.T) {
		t.Parallel()
		var untracked Exchange
		assert.False(t, untracked.isMarginOrder("m1", "c1", "", ""), "isMarginOrder should report no margin order without a margin order cache")
	})

	t.Run("a full cache keeps the ID that tells an order", func(t *testing.T) {
		t.Parallel()
		// The client order ID of a margin order awaiting its outcome, used least recently, and two order IDs
		clientOrderIDFirst := func(ex *Exchange) {
			ex.trackClientOrderID(asset.Margin, "c1", "", "")
			ex.trackMarginOrder(asset.Margin, "m1")
			ex.trackMarginOrder(asset.Spot, "s1")
		}
		for _, tc := range []struct {
			name            string
			track           func(*Exchange)
			orderID         string
			exp             bool
			kept, forgotten marginOrderKey
		}{
			{name: "told by its order ID as trading as spot", track: clientOrderIDFirst, orderID: "s1", kept: marginOrderKey{id: "m1"}, forgotten: marginOrderKey{id: "c1", client: true}},
			{name: "told by its order ID as a margin order", track: clientOrderIDFirst, orderID: "m1", exp: true, kept: marginOrderKey{id: "m1"}, forgotten: marginOrderKey{id: "c1", client: true}},
			{name: "told by its order ID, used least recently, as a margin order", track: func(ex *Exchange) {
				ex.trackMarginOrder(asset.Margin, "m1")
				ex.trackClientOrderID(asset.Margin, "c1", "", "")
				ex.trackMarginOrder(asset.Spot, "s1")
			}, orderID: "m1", exp: true, kept: marginOrderKey{id: "m1"}, forgotten: marginOrderKey{id: "c1", client: true}},
			{name: "told by its client order ID", track: clientOrderIDFirst, orderID: "o1", exp: true, kept: marginOrderKey{id: "c1", client: true}, forgotten: marginOrderKey{id: "m1"}},
			{name: "told by its client order ID as trading as spot", track: func(ex *Exchange) {
				ex.trackClientOrderID(asset.Margin, "c1", "", "")
				ex.trackClientOrderID(asset.Spot, "c1", "", "")
				ex.trackMarginOrder(asset.Margin, "m1")
				ex.trackMarginOrder(asset.Spot, "s1")
			}, orderID: "o1", kept: marginOrderKey{id: "c1", client: true}, forgotten: marginOrderKey{id: "m1"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				// Room for the three IDs tracked, so tracking a fourth forgets the one used least recently
				ex.marginOrders = cache.New(3)
				tc.track(ex)
				require.Equalf(t, tc.exp, ex.isMarginOrder(tc.orderID, "c1", "", ""), "isMarginOrder must tell whether order %q is a margin order", tc.orderID)
				ex.trackMarginOrder(asset.Spot, "s2")
				assert.Truef(t, ex.marginOrders.Contains(tc.kept), "isMarginOrder should keep %+v, which told the order, in the cache", tc.kept)
				assert.Falsef(t, ex.marginOrders.Contains(tc.forgotten), "isMarginOrder should leave %+v, which did not tell the order, to be forgotten first", tc.forgotten)
			})
		}
	})

	t.Run("a full cache keeps a client order ID whose orders are on other instruments or sides", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, instrument, side string
		}{
			{name: "an order on another instrument", instrument: "BTC_USD", side: "BUY"},
			{name: "an order on the other side", instrument: "ETH_USD", side: "SELL"},
			{name: "an order on another instrument and the other side", instrument: "BTC_USD", side: "SELL"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				// Room for the client order ID, used least recently, and two order IDs, so tracking a fourth forgets the one
				// used least recently
				ex.marginOrders = cache.New(3)
				ex.trackClientOrderID(asset.Margin, "c1", "ETH_USD", "BUY")
				ex.trackMarginOrder(asset.Margin, "m1")
				ex.trackMarginOrder(asset.Spot, "s1")
				require.Falsef(t, ex.isMarginOrder("o1", "c1", tc.instrument, tc.side), "isMarginOrder must not take an order on %s %s for the margin order sharing its client order ID", tc.instrument, tc.side)
				ex.trackMarginOrder(asset.Spot, "s2")
				assert.True(t, ex.marginOrders.Contains(marginOrderKey{id: "c1", client: true}), "isMarginOrder should keep the client order ID, whose margin order awaits its outcome, in the cache")
				assert.False(t, ex.marginOrders.Contains(marginOrderKey{id: "m1"}), "isMarginOrder should leave the order ID used least recently to be forgotten first")
				assert.True(t, ex.isMarginOrder("o2", "c1", "ETH_USD", "BUY"), "isMarginOrder should still tell the margin order's trades by its client order ID")
			})
		}
	})

	t.Run("a full cache keeps a client order ID whose margin orders are on two instruments", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, side string
			exp        bool
		}{
			{name: "an order on neither order's instrument and side", side: "SELL"},
			{name: "an order on the instrument and side of the order sent first", side: "BUY", exp: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				ex.marginOrders = cache.New(2)
				ex.trackClientOrderID(asset.Margin, "c1", "BTC_USD", "BUY")
				ex.trackClientOrderID(asset.Margin, "c1", "ETH_USD", "BUY")
				ex.trackMarginOrder(asset.Margin, "m1")
				require.Equalf(t, tc.exp, ex.isMarginOrder("o1", "c1", "BTC_USD", tc.side), "isMarginOrder must tell whether an order on BTC_USD %s is a margin order", tc.side)
				ex.trackMarginOrder(asset.Spot, "s1")
				assert.False(t, ex.marginOrders.Contains(marginOrderKey{id: "m1"}), "isMarginOrder should leave the order ID used least recently to be forgotten first")
				assert.True(t, ex.isMarginOrder("o2", "c1", "BTC_USD", "BUY"), "isMarginOrder should still tell the margin order's trades by its client order ID")
			})
		}
	})

	t.Run("a margin order read while its answer replaces its client order ID", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		for range 200 {
			ex.marginOrders.Clear()
			sent := ex.trackClientOrderID(asset.Margin, "c1", "", "")
			stop := readMarginOrder(t, ex, "m1", "c1", "", "")
			ex.trackMarginOrder(asset.Margin, "m1")
			ex.untrackClientOrderID(sent)
			stop()
		}
	})
}

// readMarginOrder reads a margin order on another goroutine as fast as it can until the function it returns is called,
// so that with more than one CPU some reads land within an answer tracked meanwhile; that function stops the reads and
// fails the test if any read did not report a margin order
func readMarginOrder(t *testing.T, ex *Exchange, orderID, clientOrderID, instrument, side string) (stop func()) {
	t.Helper()
	var stopped, misread atomic.Bool
	reading, read := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { stopped.Store(true) })
	go func() {
		defer close(read)
		for reads := 1; !stopped.Load(); reads++ {
			if !ex.isMarginOrder(orderID, clientOrderID, instrument, side) {
				misread.Store(true)
			}
			if reads == 1 {
				close(reading)
			}
			if reads%1024 == 0 {
				// Lets the answer run on a single CPU too
				runtime.Gosched()
			}
		}
	}()
	select {
	case <-reading:
	case <-time.After(mockRequestTimeout):
		require.FailNow(t, "the order must be read before it is answered")
	}
	return func() {
		t.Helper()
		stopped.Store(true)
		select {
		case <-read:
		case <-time.After(mockRequestTimeout):
			require.FailNow(t, "the reads must stop")
		}
		require.False(t, misread.Load(), "isMarginOrder must report a margin order read while its answer is tracked")
	}
}

func TestWebsocketHandleUserTrades(t *testing.T) { //nolint:tparallel // the cases share one exchange, its fills feed and its data handler in order
	t.Parallel()
	ex := newTestExchange(t)
	documented := channelPush(t, accountFrame(t, "user.trade", 0))
	reported := documentedTrades(t, accountFrame(t, "user.trade", 0))
	perpetualFill := fill.Data{
		Timestamp:     time.Unix(0, 1613570791060123456),
		Exchange:      ex.Name,
		AssetType:     asset.PerpetualSwap,
		CurrencyPair:  perpBTCUSD,
		Side:          order.Buy,
		OrderID:       "19708564",
		ClientOrderID: "6ac2421d-5078-4ef6-a9d5-9680602ce123",
		TradeID:       "38554669",
		Price:         51278.5,
		Amount:        0.05,
	}
	untold := `{"trade_id":"1","side":"NOPE","instrument_name":"BTC_USD"},{"trade_id":"2","side":"BUY","instrument_name":"BTCUSD"}`
	told := `{"trade_id":"3","traded_quantity":"0.0010","traded_price":"51000.00","side":"BUY","instrument_name":"BTC_USD","create_time":1613575617290}`
	toldFill := fill.Data{Timestamp: time.UnixMilli(1613575617290), Exchange: ex.Name, AssetType: asset.Spot, CurrencyPair: spotBTCUSD, Side: order.Buy, TradeID: "3", Price: 51000, Amount: 0.001}
	untoldErrors := []error{order.ErrSideIsInvalid, errMalformedInstrumentName}
	untoldTrades := []string{"user.trade trade 1:", "user.trade trade 2:"}
	// The cases share ex, setting its fills feed in turn, and drain its data handler in order
	for _, tc := range []struct {
		name      string
		fillsFeed bool
		push      *websocketChannelPush
		relayed   []any
		// errs are the errors reported, and reported what the error says of the trades it is about
		errs     []error
		reported []string
	}{
		{name: "trades relayed as Crypto.com reports them without a fills feed", push: documented, relayed: []any{reported}},
		{name: "no trades without a fills feed", push: userChannelPush(channelUserTrade, `[]`)},
		{name: "trades that cannot be decoded without a fills feed", push: userChannelPush(channelUserTrade, `{}`), errs: []error{errMalformedWebsocketMessage}},
		{name: "trades filled through the fills feed", fillsFeed: true, push: documented, relayed: []any{[]fill.Data{perpetualFill}}},
		{name: "trades whose fills cannot be told reported, the others filled", fillsFeed: true, push: userChannelPush(channelUserTrade, `[`+untold+`,`+told+`]`), relayed: []any{[]fill.Data{toldFill}}, errs: untoldErrors, reported: untoldTrades},
		{name: "trades none of whose fills can be told", fillsFeed: true, push: userChannelPush(channelUserTrade, `[`+untold+`]`), errs: untoldErrors, reported: untoldTrades},
		{name: "no trades with a fills feed", fillsFeed: true, push: userChannelPush(channelUserTrade, `[]`)},
		{name: "trades that cannot be decoded with a fills feed", fillsFeed: true, push: userChannelPush(channelUserTrade, `{}`), errs: []error{errMalformedWebsocketMessage}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setFillsFeed(ex, tc.fillsFeed)
			err := ex.wsHandleUserTrades(t.Context(), tc.push)
			if len(tc.errs) == 0 {
				assert.NoError(t, err, "wsHandleUserTrades should not error")
			}
			for _, want := range tc.errs {
				assert.ErrorIs(t, err, want, "wsHandleUserTrades should report each trade whose fill it cannot tell")
			}
			for _, text := range tc.reported {
				assert.ErrorContains(t, err, text, "wsHandleUserTrades should name the channel and each trade whose fill it cannot tell")
			}
			assert.Equal(t, tc.relayed, relayedData(ex), "wsHandleUserTrades should relay the trades, or the fills it can tell through the fills feed")
		})
	}

	// The cases share ex, setting its fills feed in turn
	for _, fillsFeed := range []bool{false, true} {
		t.Run("trades that cannot be relayed, the fills feed enabled "+strconv.FormatBool(fillsFeed), func(t *testing.T) {
			setFillsFeed(ex, fillsFeed)
			full := fillDataHandler(t, ex)
			assert.ErrorIs(t, ex.wsHandleUserTrades(t.Context(), documented), full, "wsHandleUserTrades should report trades it cannot relay")
		})
	}
}

func TestUserTradeFill(t *testing.T) { //nolint:tparallel // the cases run in order on one exchange, so each also checks that a call keeps nothing from the last
	t.Parallel()
	ex := newTestExchange(t)
	perpetualTrade := documentedTrades(t, accountFrame(t, "user.trade", 0))[0]
	spotTrade := documentedTrades(t, accountFrame(t, "user.trade", 1))[0]
	perpetualFill := fill.Data{
		Timestamp:     time.Unix(0, 1613570791060123456),
		Exchange:      ex.Name,
		AssetType:     asset.PerpetualSwap,
		CurrencyPair:  perpBTCUSD,
		Side:          order.Buy,
		OrderID:       "19708564",
		ClientOrderID: "6ac2421d-5078-4ef6-a9d5-9680602ce123",
		TradeID:       "38554669",
		Price:         51278.5,
		Amount:        0.05,
	}
	spotFill := fill.Data{
		Timestamp:     time.Unix(0, 1613575617280123456),
		Exchange:      ex.Name,
		AssetType:     asset.Spot,
		CurrencyPair:  spotBTCUSD,
		Side:          order.Sell,
		OrderID:       "19848530",
		ClientOrderID: "1613571154910",
		TradeID:       "38554670",
		Price:         51200,
		Amount:        0.005,
	}
	// tradeWith and fillWith return a copy of a trade or a fill with change made to it
	tradeWith := func(base *WebsocketUserTrade, change func(*WebsocketUserTrade)) *WebsocketUserTrade {
		c := *base
		change(&c)
		return &c
	}
	fillWith := func(base *fill.Data, change func(*fill.Data)) *fill.Data {
		c := *base
		change(&c)
		return &c
	}
	// Order 19848530 trades on margin and order 19848600 as spot, known by their order IDs, and the margin order sent with
	// client order ID c-margin on the spot trade's instrument and side awaits its order ID
	ex.trackMarginOrder(asset.Margin, spotTrade.OrderID)
	ex.trackMarginOrder(asset.Spot, "19848600")
	ex.trackClientOrderID(asset.Margin, "c-margin", "BTC_USD", "SELL")
	// The cases run in order on ex, whose tracked orders the spot trades' cases read, so each also checks that a call
	// keeps nothing from the last
	for _, tc := range []struct {
		name  string
		trade *WebsocketUserTrade
		exp   *fill.Data
		err   error
	}{
		{name: "a perpetual swap's trade, timed to the nanosecond", trade: &perpetualTrade, exp: &perpetualFill},
		{name: "a spot trade of an order tracked as a margin order", trade: &spotTrade, exp: fillWith(&spotFill, func(f *fill.Data) { f.AssetType = asset.Margin })},
		{
			name:  "a spot trade of an order not tracked",
			trade: tradeWith(&spotTrade, func(c *WebsocketUserTrade) { c.OrderID, c.ClientOrderID = "19848601", "c-spot" }),
			exp:   fillWith(&spotFill, func(f *fill.Data) { f.OrderID, f.ClientOrderID = "19848601", "c-spot" }),
		},
		{
			name:  "a spot trade of a margin order known by its client order ID",
			trade: tradeWith(&spotTrade, func(c *WebsocketUserTrade) { c.OrderID, c.ClientOrderID = "19848602", "c-margin" }),
			exp:   fillWith(&spotFill, func(f *fill.Data) { f.AssetType, f.OrderID, f.ClientOrderID = asset.Margin, "19848602", "c-margin" }),
		},
		{
			name: "a spot trade on another instrument than the margin order sharing its client order ID",
			trade: tradeWith(&spotTrade, func(c *WebsocketUserTrade) {
				c.OrderID, c.ClientOrderID, c.InstrumentName = "19848603", "c-margin", "ETH_USD"
			}),
			exp: fillWith(&spotFill, func(f *fill.Data) { f.CurrencyPair, f.OrderID, f.ClientOrderID = spotETHUSD, "19848603", "c-margin" }),
		},
		{
			name:  "a spot trade on the other side from the margin order sharing its client order ID",
			trade: tradeWith(&spotTrade, func(c *WebsocketUserTrade) { c.OrderID, c.ClientOrderID, c.Side = "19848604", "c-margin", "BUY" }),
			exp:   fillWith(&spotFill, func(f *fill.Data) { f.Side, f.OrderID, f.ClientOrderID = order.Buy, "19848604", "c-margin" }),
		},
		{
			name:  "a spot trade naming its side in lower case, of a margin order known by its client order ID",
			trade: tradeWith(&spotTrade, func(c *WebsocketUserTrade) { c.OrderID, c.ClientOrderID, c.Side = "19848605", "c-margin", "sell" }),
			exp:   fillWith(&spotFill, func(f *fill.Data) { f.AssetType, f.OrderID, f.ClientOrderID = asset.Margin, "19848605", "c-margin" }),
		},
		{
			name:  "a spot trade of an order known to trade as spot, whatever its client order ID",
			trade: tradeWith(&spotTrade, func(c *WebsocketUserTrade) { c.OrderID, c.ClientOrderID = "19848600", "c-margin" }),
			exp:   fillWith(&spotFill, func(f *fill.Data) { f.OrderID, f.ClientOrderID = "19848600", "c-margin" }),
		},
		{
			name:  "a derivative's trade of an order ID tracked as a margin order's",
			trade: tradeWith(&perpetualTrade, func(c *WebsocketUserTrade) { c.OrderID = spotTrade.OrderID }),
			exp:   fillWith(&perpetualFill, func(f *fill.Data) { f.OrderID = spotTrade.OrderID }),
		},
		{
			name:  "a future's trade",
			trade: tradeWith(&perpetualTrade, func(c *WebsocketUserTrade) { c.InstrumentName = "BTCUSD-261030" }),
			exp:   fillWith(&perpetualFill, func(f *fill.Data) { f.AssetType, f.CurrencyPair = asset.Futures, futureBTCUSD }),
		},
		{
			name:  "a trade timed to the millisecond",
			trade: tradeWith(&perpetualTrade, func(c *WebsocketUserTrade) { c.CreateTimeNano = types.Time{} }),
			exp:   fillWith(&perpetualFill, func(f *fill.Data) { f.Timestamp = time.UnixMilli(1613570791060) }),
		},
		{
			name:  "a trade without a time",
			trade: tradeWith(&perpetualTrade, func(c *WebsocketUserTrade) { c.CreateTime, c.CreateTimeNano = types.Time{}, types.Time{} }),
			exp:   fillWith(&perpetualFill, func(f *fill.Data) { f.Timestamp = time.Time{} }),
		},
		{
			name:  "a trade naming its side in lower case",
			trade: tradeWith(&perpetualTrade, func(c *WebsocketUserTrade) { c.Side = "buy" }),
			exp:   &perpetualFill,
		},
		{name: "a trade of an instrument that cannot be named", trade: tradeWith(&spotTrade, func(c *WebsocketUserTrade) { c.InstrumentName = "BTC" }), err: errMalformedInstrumentName},
		{name: "a trade of a side Crypto.com does not name", trade: tradeWith(&spotTrade, func(c *WebsocketUserTrade) { c.Side = "NOPE" }), err: order.ErrSideIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ex.userTradeFill(tc.trade)
			require.ErrorIs(t, err, tc.err, "userTradeFill must return the expected error")
			if tc.exp == nil {
				assert.Equal(t, fill.Data{}, got, "userTradeFill should return no fill with its error")
				return
			}
			assert.Equal(t, *tc.exp, got, "userTradeFill should return the trade as a fill of the asset its order trades as")
		})
	}
}

// countedWalletSaves returns how many saves of the wallet of credentials an exchange has counted
func countedWalletSaves(ex *Exchange, creds *accounts.Credentials) uint64 {
	ex.walletMu.Lock()
	defer ex.walletMu.Unlock()
	return ex.walletSaves[*creds]
}

// walletUnlocked reports whether nothing holds an exchange's wallet lock
func walletUnlocked(ex *Exchange) bool {
	if !ex.walletMu.TryLock() {
		return false
	}
	ex.walletMu.Unlock()
	return true
}

// withoutUpdateTimes returns balances without the times the account store stamps them with as it saves them, having
// checked those are recent
func withoutUpdateTimes(t *testing.T, balances accounts.CurrencyBalances) accounts.CurrencyBalances {
	t.Helper()
	for c, b := range balances {
		assert.WithinDurationf(t, time.Now(), b.UpdatedAt, time.Minute, "the %s balance should be stamped when it was saved", c)
		b.UpdatedAt = time.Time{}
		balances[c] = b
	}
	return balances
}

func TestWebsocketHandleUserBalance(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	cro := accounts.Balance{Currency: currency.CRO, Total: 24422.72427884, Free: 24422.72427884}
	usd := accounts.Balance{Currency: currency.USD, Total: 3113.50747209, Free: 3113.50747209}
	heldUSD := accounts.Balance{Currency: currency.USD, Total: 3113.50747209, Hold: 100, Free: 3013.50747209}
	usdOnly := `[{"instrument_name":"USD","position_balances":[{"instrument_name":"USD","quantity":"3113.50747209","reserved_qty":"0.00000000"}]}]`
	// The cases run in order on ex, each counting its balance saves and draining its data handler
	for _, tc := range []struct {
		name string
		push *websocketChannelPush
		// relayed are the balances relayed, and stored those stored after, when the push holds any
		relayed, stored accounts.CurrencyBalances
		err             error
	}{
		{
			name:    "the balances on subscribing",
			push:    channelPush(t, accountFrame(t, "user.balance", 0)),
			relayed: accounts.CurrencyBalances{currency.CRO: cro, currency.USD: usd},
			stored:  accounts.CurrencyBalances{currency.CRO: cro, currency.USD: usd},
		},
		{
			name:    "the balances as they change",
			push:    channelPush(t, accountFrame(t, "user.balance", 1)),
			relayed: accounts.CurrencyBalances{currency.CRO: cro, currency.USD: heldUSD},
			stored:  accounts.CurrencyBalances{currency.CRO: cro, currency.USD: heldUSD},
		},
		{
			name:    "a change leaving a currency out, which is kept",
			push:    userChannelPush(channelUserBalance, usdOnly),
			relayed: accounts.CurrencyBalances{currency.USD: usd},
			stored:  accounts.CurrencyBalances{currency.CRO: cro, currency.USD: usd},
		},
		{name: "no balances", push: userChannelPush(channelUserBalance, `[]`)},
		{name: "balances that cannot be decoded", push: userChannelPush(channelUserBalance, `{}`), err: errMalformedWebsocketMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saves := countedWalletSaves(ex, creds)
			require.ErrorIs(t, ex.wsHandleUserBalance(t.Context(), tc.push), tc.err, "wsHandleUserBalance must return the expected error")
			relayed := relayedData(ex)
			if tc.relayed == nil {
				assert.Empty(t, relayed, "wsHandleUserBalance should relay nothing without balances")
				assert.Equal(t, saves, countedWalletSaves(ex, creds), "wsHandleUserBalance should count no save without balances")
				return
			}
			require.Len(t, relayed, 1, "wsHandleUserBalance must relay the balances once")
			subAccts, ok := relayed[0].(accounts.SubAccounts)
			require.True(t, ok, "wsHandleUserBalance must relay the balances as sub accounts")
			require.Len(t, subAccts, 1, "wsHandleUserBalance must relay the one wallet")
			subAccts[0].Balances = withoutUpdateTimes(t, subAccts[0].Balances)
			assert.Equal(t, accounts.SubAccounts{{AssetType: asset.Spot, Balances: tc.relayed}}, subAccts, "wsHandleUserBalance should relay the push's balances once, under spot, as every asset trades from the one wallet")
			stored, err := ex.Accounts.CurrencyBalances(creds, asset.Spot)
			require.NoError(t, err, "CurrencyBalances must not error")
			assert.Equal(t, tc.stored, withoutUpdateTimes(t, stored), "wsHandleUserBalance should store the push's balances, keeping those it leaves out")
			assert.Equal(t, saves+1, countedWalletSaves(ex, creds), "wsHandleUserBalance should count the wallet's save")
		})
	}

	// A parallel subtest waits for its parent to return, so this follows the cases above on ex
	t.Run("balances that cannot be relayed", func(t *testing.T) {
		t.Parallel()
		full := fillDataHandler(t, ex)
		saves := countedWalletSaves(ex, creds)
		assert.ErrorIs(t, ex.wsHandleUserBalance(t.Context(), channelPush(t, accountFrame(t, "user.balance", 1))), full, "wsHandleUserBalance should report balances it cannot relay")
		stored, err := ex.Accounts.CurrencyBalances(creds, asset.Spot)
		require.NoError(t, err, "CurrencyBalances must not error")
		assert.Equal(t, accounts.CurrencyBalances{currency.CRO: cro, currency.USD: heldUSD}, withoutUpdateTimes(t, stored), "wsHandleUserBalance should store the balances it cannot relay")
		assert.Equal(t, saves+1, countedWalletSaves(ex, creds), "wsHandleUserBalance should count the save of balances it cannot relay")
	})

	t.Run("balances without credentials", func(t *testing.T) {
		t.Parallel()
		unauthenticated := newTestExchange(t)
		sharedtestvalues.SetTestCredentials(unauthenticated, &accounts.Credentials{})
		// Checking the credentials, which the mock skips, refuses empty ones
		unauthenticated.SkipAuthCheck = false
		assert.ErrorIs(t, unauthenticated.wsHandleUserBalance(t.Context(), channelPush(t, accountFrame(t, "user.balance", 0))), exchange.ErrCredentialsAreEmpty, "wsHandleUserBalance should report balances it has no credentials to store under")
		assert.Empty(t, relayedData(unauthenticated), "wsHandleUserBalance should relay no balances it cannot store")
		assert.Empty(t, unauthenticated.walletSaves, "wsHandleUserBalance should count no save without credentials")
		assert.True(t, walletUnlocked(unauthenticated), "wsHandleUserBalance should leave the wallet unlocked when it refuses the credentials")
	})

	t.Run("balances saved under the wallet lock", func(t *testing.T) {
		t.Parallel()
		locked := newTestExchange(t)
		sharedtestvalues.SetTestCredentials(locked, &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
		probe := &walletLockProbe{Exchange: locked}
		locked.Accounts = accounts.MustNewAccounts(probe)
		require.NoError(t, locked.wsHandleUserBalance(t.Context(), channelPush(t, accountFrame(t, "user.balance", 0))), "wsHandleUserBalance must save the balances")
		assert.Equal(t, []bool{true}, probe.lockHeld, "wsHandleUserBalance should hold the wallet lock while it saves the balances, so that no snapshot is saved between its save and its count")
	})

	t.Run("balances the account store refuses", func(t *testing.T) {
		t.Parallel()
		refused := newTestExchange(t)
		sharedtestvalues.SetTestCredentials(refused, &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
		refusedCreds, err := refused.GetCredentials(t.Context())
		require.NoError(t, err, "GetCredentials must not error")
		refused.Accounts = nil
		assert.ErrorIs(t, refused.wsHandleUserBalance(t.Context(), channelPush(t, accountFrame(t, "user.balance", 0))), common.ErrNilPointer, "wsHandleUserBalance should report balances the account store refuses")
		assert.Empty(t, relayedData(refused), "wsHandleUserBalance should relay no balances it cannot store")
		assert.Equal(t, uint64(1), countedWalletSaves(refused, refusedCreds), "wsHandleUserBalance should count a save that fails, as one may change some balances before failing")
	})
}

func TestWebsocketHandleAccountRisk(t *testing.T) { //nolint:tparallel // the cases share one exchange and its data handler in order
	t.Parallel()
	ex := newTestExchange(t)
	documented := documentedAccountRisk()
	unnamed := documented
	unnamed.AccountID = ""
	documentedPush := channelPush(t, accountFrame(t, "user.account_risk", 1))
	accountRisk := func(accountID, data string) *websocketChannelPush {
		return &websocketChannelPush{AccountID: accountID, Subscription: AccountRiskChannel, Channel: AccountRiskChannel, Data: json.RawMessage(data)}
	}
	// The cases share ex and drain its data handler in order
	for _, tc := range []struct {
		name    string
		push    *websocketChannelPush
		relayed []any
		err     error
	}{
		{name: "the account's risk with the account the push names", push: documentedPush, relayed: []any{[]WebsocketAccountRisk{documented}}},
		{name: "the risk of a push naming no account", push: accountRisk("", string(documentedPush.Data)), relayed: []any{[]WebsocketAccountRisk{unnamed}}},
		{
			name:    "several risks, each with the account the push names",
			push:    accountRisk(documentedAccountID, `[{"total_available_balance":"1"},{"total_available_balance":"2","account_id":"another"}]`),
			relayed: []any{[]WebsocketAccountRisk{{AccountID: documentedAccountID, TotalAvailableBalance: preciseNumber("1")}, {AccountID: documentedAccountID, TotalAvailableBalance: preciseNumber("2")}}},
		},
		{name: "no risk", push: accountRisk(documentedAccountID, `[]`)},
		{name: "risk that cannot be decoded", push: accountRisk(documentedAccountID, `{}`), err: errMalformedWebsocketMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorIs(t, ex.wsHandleAccountRisk(t.Context(), tc.push), tc.err, "wsHandleAccountRisk must return the expected error")
			assert.Equal(t, tc.relayed, relayedData(ex), "wsHandleAccountRisk should relay the risk with the account the push names")
		})
	}

	t.Run("risk that cannot be relayed", func(t *testing.T) {
		full := fillDataHandler(t, ex)
		assert.ErrorIs(t, ex.wsHandleAccountRisk(t.Context(), documentedPush), full, "wsHandleAccountRisk should report risk it cannot relay")
	})
}

func TestRelayUserData(t *testing.T) { //nolint:tparallel // the cases share one exchange and its data handler in order
	t.Parallel()
	ex := newTestExchange(t)
	cross, isolated := documentedPositions()
	positions := func(ctx context.Context, push *websocketChannelPush) error {
		return relayUserData[PositionResponse](ctx, ex, push)
	}
	quoteRequests := func(ctx context.Context, push *websocketChannelPush) error {
		return relayUserData[OTCQuoteRequestResponse](ctx, ex, push)
	}
	transactions := func(ctx context.Context, push *websocketChannelPush) error {
		return relayUserData[TransactionResponse](ctx, ex, push)
	}
	// The cases share ex and drain its data handler in order
	for _, tc := range []struct {
		name    string
		relay   func(context.Context, *websocketChannelPush) error
		push    *websocketChannelPush
		relayed []any
		err     error
	}{
		{name: "positions", relay: positions, push: channelPush(t, accountFrame(t, "user.positions", 0)), relayed: []any{[]PositionResponse{cross, isolated}}},
		{
			name: "quote requests", relay: quoteRequests, push: channelPush(t, accountFrame(t, "user.otc_qr.requests", 1)),
			relayed: []any{[]OTCQuoteRequestResponse{{QuoteRequestID: "88997712345", ClientQuoteRequestID: "abcd13456", Status: OTCQuoteRequestStatusActive}}},
		},
		{
			name: "transactions", relay: transactions, push: userChannelPush(TransactionsChannel, `[{"journal_id":"187078","instrument_name":"BTCUSD-PERP","journal_type":"TRADING"}]`),
			relayed: []any{[]TransactionResponse{{JournalID: "187078", InstrumentName: "BTCUSD-PERP", JournalType: JournalTypeTrading}}},
		},
		{name: "no data", relay: positions, push: userChannelPush(PositionsChannel, `[]`)},
		{name: "null data", relay: positions, push: userChannelPush(PositionsChannel, `null`)},
		{name: "data that cannot be decoded", relay: positions, push: userChannelPush(PositionsChannel, `{}`), err: errMalformedWebsocketMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorIs(t, tc.relay(t.Context(), tc.push), tc.err, "relayUserData must return the expected error")
			assert.Equal(t, tc.relayed, relayedData(ex), "relayUserData should relay the data as the type asked for, unless there is none")
		})
	}

	t.Run("data that cannot be relayed", func(t *testing.T) {
		full := fillDataHandler(t, ex)
		assert.ErrorIs(t, positions(t.Context(), channelPush(t, accountFrame(t, "user.positions", 0))), full, "relayUserData should report data it cannot relay")
	})
}
