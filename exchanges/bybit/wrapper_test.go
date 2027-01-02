package bybit

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	migration "github.com/thrasher-corp/gocryptotrader/config/versions/v25"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/deposit"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/configversion"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func TestDeriveSubmitOrderArguments(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		submit *order.Submit
		exp    *PlaceOrderRequest
		err    error
	}{
		{name: "nil submission", err: order.ErrSubmissionIsNil},
		{
			name: "asset Bybit does not trade",
			submit: &order.Submit{
				Exchange:  e.GetName(),
				Pair:      currency.NewBTCUSDT(),
				AssetType: asset.Binary,
				Side:      order.Buy,
				Type:      order.Market,
				Amount:    1,
			},
			err: asset.ErrNotSupported,
		},
		{
			name: "USDC margined market buy",
			submit: &order.Submit{
				Exchange:  e.GetName(),
				Pair:      currency.NewBTCUSDT(),
				AssetType: asset.USDCMarginedFutures,
				Side:      order.Buy,
				Type:      order.Market,
				Amount:    1,
			},
			exp: &PlaceOrderRequest{
				Category:    getCategoryName(asset.USDCMarginedFutures),
				Symbol:      currency.NewBTCUSDT().Format(currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}).String(),
				Side:        sideBuy,
				OrderType:   orderTypeToString(order.Market),
				Quantity:    1,
				TimeInForce: "IOC",
			},
		},
		{
			name: "USDC margined market buy with take profit and stop loss",
			submit: &order.Submit{
				Exchange:  e.GetName(),
				Pair:      currency.NewBTCUSDT(),
				AssetType: asset.USDCMarginedFutures,
				Side:      order.Buy,
				Type:      order.Market,
				Amount:    1,
				RiskManagementModes: order.RiskManagementModes{
					TakeProfit: order.RiskManagement{Price: 100},
					StopLoss:   order.RiskManagement{Price: 200},
				},
			},
			exp: &PlaceOrderRequest{
				Category:    getCategoryName(asset.USDCMarginedFutures),
				Symbol:      currency.NewBTCUSDT().Format(currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}).String(),
				Side:        sideBuy,
				OrderType:   orderTypeToString(order.Market),
				Quantity:    1,
				TimeInForce: "IOC",
				TakeProfit:  100,
				TPTriggerBy: "LastPrice",
				StopLoss:    200,
				SLTriggerBy: "LastPrice",
			},
		},
		{
			name: "USDC margined conditional limit sell, fill or kill",
			submit: &order.Submit{
				Exchange:     e.GetName(),
				Pair:         currency.NewBTCUSDT(),
				AssetType:    asset.USDCMarginedFutures,
				Side:         order.Sell,
				Type:         order.Limit,
				Amount:       1,
				Price:        5000,
				TriggerPrice: 150,
				TimeInForce:  order.FillOrKill,
			},
			exp: &PlaceOrderRequest{
				Category:         getCategoryName(asset.USDCMarginedFutures),
				Symbol:           currency.NewBTCUSDT().Format(currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}).String(),
				Side:             sideSell,
				OrderType:        orderTypeToString(order.Limit),
				Quantity:         1,
				TimeInForce:      "FOK",
				TriggerPrice:     150,
				TriggerDirection: 2,
				Price:            5000,
				TriggerBy:        "LastPrice",
			},
		},
		{
			name: "USDC margined conditional limit sell, post only",
			submit: &order.Submit{
				Exchange:     e.GetName(),
				Pair:         currency.NewBTCUSDT(),
				AssetType:    asset.USDCMarginedFutures,
				Side:         order.Sell,
				Type:         order.Limit,
				Amount:       1,
				Price:        5000,
				TriggerPrice: 150,
				TimeInForce:  order.PostOnly,
			},
			exp: &PlaceOrderRequest{
				Category:         getCategoryName(asset.USDCMarginedFutures),
				Symbol:           currency.NewBTCUSDT().Format(currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}).String(),
				Side:             sideSell,
				OrderType:        orderTypeToString(order.Limit),
				Quantity:         1,
				TimeInForce:      "PostOnly",
				TriggerPrice:     150,
				TriggerDirection: 2,
				Price:            5000,
				TriggerBy:        "LastPrice",
			},
		},
		{
			name: "spot conditional limit sell, immediate or cancel",
			submit: &order.Submit{
				Exchange:     e.GetName(),
				Pair:         currency.NewBTCUSDT(),
				AssetType:    asset.Spot,
				Side:         order.Sell,
				Type:         order.Limit,
				Amount:       1,
				Price:        5000,
				TriggerPrice: 150,
				TimeInForce:  order.ImmediateOrCancel,
			},
			exp: &PlaceOrderRequest{
				Category:     getCategoryName(asset.Spot),
				Symbol:       currency.NewBTCUSDT().Format(currency.PairFormat{Uppercase: true}).String(),
				Side:         sideSell,
				OrderType:    orderTypeToString(order.Limit),
				Quantity:     1,
				TimeInForce:  "IOC",
				TriggerPrice: 150,
				Price:        5000,
				OrderFilter:  "tpslOrder",
				TriggerBy:    "LastPrice",
			},
		},
		{
			// Spot market buys are sized in the quote currency, which Bybit takes by default
			name: "spot market buy",
			submit: &order.Submit{
				Exchange:    e.GetName(),
				Pair:        currency.NewBTCUSDT(),
				AssetType:   asset.Spot,
				Side:        order.Buy,
				Type:        order.Market,
				Amount:      0.001,
				QuoteAmount: 25,
			},
			exp: &PlaceOrderRequest{
				Category:    cSpot,
				Symbol:      "BTCUSDT",
				Side:        sideBuy,
				OrderType:   "Market",
				Quantity:    25,
				TimeInForce: "IOC",
			},
		},
		{
			// A spot market buy with a trigger price is sized by value like any spot market buy, so it sends its quote
			// amount without a market unit, unlike a stop market buy
			name: "spot market buy with a trigger price",
			submit: &order.Submit{
				Exchange:     e.GetName(),
				Pair:         currency.NewBTCUSDT(),
				AssetType:    asset.Spot,
				Side:         order.Buy,
				Type:         order.Market,
				Amount:       0.001,
				QuoteAmount:  25,
				TriggerPrice: 90000,
			},
			exp: &PlaceOrderRequest{
				Category:     cSpot,
				Symbol:       "BTCUSDT",
				Side:         sideBuy,
				OrderType:    "Market",
				Quantity:     25,
				TimeInForce:  "IOC",
				TriggerPrice: 90000,
				TriggerBy:    "LastPrice",
				OrderFilter:  "tpslOrder",
			},
		},
		{
			// A spot market sell is sized in the base currency whatever quote amount it carries
			name: "spot market sell",
			submit: &order.Submit{
				Exchange:    e.GetName(),
				Pair:        currency.NewBTCUSDT(),
				AssetType:   asset.Spot,
				Side:        order.Sell,
				Type:        order.Market,
				Amount:      0.001,
				QuoteAmount: 25,
			},
			exp: &PlaceOrderRequest{
				Category:    cSpot,
				Symbol:      "BTCUSDT",
				Side:        sideSell,
				OrderType:   "Market",
				Quantity:    0.001,
				TimeInForce: "IOC",
			},
		},
		{
			name: "spot limit sell with auto borrow",
			submit: &order.Submit{
				Exchange:   e.GetName(),
				Pair:       currency.NewBTCUSDT(),
				AssetType:  asset.Spot,
				Side:       order.Sell,
				Type:       order.Limit,
				Amount:     0.5,
				Price:      90000,
				AutoBorrow: true,
			},
			exp: &PlaceOrderRequest{
				Category:    cSpot,
				Symbol:      "BTCUSDT",
				Side:        sideSell,
				OrderType:   "Limit",
				Quantity:    0.5,
				Price:       90000,
				TimeInForce: "GTC",
				IsLeverage:  true,
			},
		},
		{
			name: "USDT margined limit buy with a limit take profit and a market stop loss",
			submit: &order.Submit{
				Exchange:  e.GetName(),
				Pair:      currency.NewBTCUSDT(),
				AssetType: asset.USDTMarginedFutures,
				Side:      order.Buy,
				Type:      order.Limit,
				Amount:    1,
				Price:     80000,
				RiskManagementModes: order.RiskManagementModes{
					TakeProfit: order.RiskManagement{Price: 90000, TriggerPriceType: order.MarkPrice, OrderType: order.Limit, LimitPrice: 89990},
					StopLoss:   order.RiskManagement{Price: 75000, TriggerPriceType: order.IndexPrice, OrderType: order.Market},
				},
			},
			exp: &PlaceOrderRequest{
				Category:               cLinear,
				Symbol:                 "BTCUSDT",
				Side:                   sideBuy,
				OrderType:              "Limit",
				Quantity:               1,
				Price:                  80000,
				TimeInForce:            "GTC",
				TakeProfit:             90000,
				TPTriggerBy:            "MarkPrice",
				TPOrderType:            "Limit",
				TPLimitPrice:           89990,
				StopLoss:               75000,
				SLTriggerBy:            "IndexPrice",
				SLOrderType:            "Market",
				TakeProfitStopLossMode: "Partial",
			},
		},
		{
			// Bybit places stop orders as market or limit orders with a trigger price
			name: "USDT margined stop limit sell",
			submit: &order.Submit{
				Exchange:     e.GetName(),
				Pair:         currency.NewBTCUSDT(),
				AssetType:    asset.USDTMarginedFutures,
				Side:         order.Sell,
				Type:         order.StopLimit,
				Amount:       1,
				Price:        79000,
				TriggerPrice: 79500,
			},
			exp: &PlaceOrderRequest{
				Category:         cLinear,
				Symbol:           "BTCUSDT",
				Side:             sideSell,
				OrderType:        "Limit",
				Quantity:         1,
				Price:            79000,
				TimeInForce:      "GTC",
				TriggerPrice:     79500,
				TriggerDirection: 2,
				TriggerBy:        "LastPrice",
			},
		},
		{
			// A futures conditional order says which way the price must cross its trigger, whatever its side
			name: "USDT margined stop market sell triggered upwards",
			submit: &order.Submit{
				Exchange:      e.GetName(),
				Pair:          currency.NewBTCUSDT(),
				AssetType:     asset.USDTMarginedFutures,
				Side:          order.Sell,
				Type:          order.StopMarket,
				Amount:        1,
				TriggerPrice:  90000,
				StopDirection: order.StopUp,
			},
			exp: &PlaceOrderRequest{
				Category:         cLinear,
				Symbol:           "BTCUSDT",
				Side:             sideSell,
				OrderType:        "Market",
				Quantity:         1,
				TimeInForce:      "IOC",
				TriggerPrice:     90000,
				TriggerDirection: 1,
				TriggerBy:        "LastPrice",
			},
		},
		{
			name: "USDT margined stop market buy",
			submit: &order.Submit{
				Exchange:     e.GetName(),
				Pair:         currency.NewBTCUSDT(),
				AssetType:    asset.USDTMarginedFutures,
				Side:         order.Buy,
				Type:         order.StopMarket,
				Amount:       1,
				TriggerPrice: 70000,
			},
			exp: &PlaceOrderRequest{
				Category:         cLinear,
				Symbol:           "BTCUSDT",
				Side:             sideBuy,
				OrderType:        "Market",
				Quantity:         1,
				TimeInForce:      "IOC",
				TriggerPrice:     70000,
				TriggerDirection: 2,
				TriggerBy:        "LastPrice",
			},
		},
		{
			// A spot stop market buy is sized in the base currency, which Bybit takes only when the order says so
			name: "spot stop market buy",
			submit: &order.Submit{
				Exchange:     e.GetName(),
				Pair:         currency.NewBTCUSDT(),
				AssetType:    asset.Spot,
				Side:         order.Buy,
				Type:         order.StopMarket,
				Amount:       0.01,
				TriggerPrice: 90000,
			},
			exp: &PlaceOrderRequest{
				Category:     getCategoryName(asset.Spot),
				Symbol:       "BTCUSDT",
				Side:         sideBuy,
				OrderType:    "Market",
				Quantity:     0.01,
				MarketUnit:   "baseCoin",
				TimeInForce:  "IOC",
				TriggerPrice: 90000,
				TriggerBy:    "LastPrice",
				OrderFilter:  "tpslOrder",
			},
		},
		{
			// A spot stop order is a stop market order, sized in the base currency too
			name:   "spot stop buy",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Stop, Amount: 0.01, TriggerPrice: 90000},
			exp: &PlaceOrderRequest{
				Category: getCategoryName(asset.Spot), Symbol: "BTCUSDT", Side: sideBuy, OrderType: "Market", Quantity: 0.01, MarketUnit: "baseCoin",
				TimeInForce: "IOC", TriggerPrice: 90000, TriggerBy: "LastPrice", OrderFilter: "tpslOrder",
			},
		},
		{
			// A limit order is sized in the base currency already, so its stop order names no unit
			name:   "spot stop limit buy",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.StopLimit, Amount: 0.01, Price: 90100, TriggerPrice: 90000},
			exp: &PlaceOrderRequest{
				Category: getCategoryName(asset.Spot), Symbol: "BTCUSDT", Side: sideBuy, OrderType: "Limit", Quantity: 0.01, Price: 90100,
				TimeInForce: "GTC", TriggerPrice: 90000, TriggerBy: "LastPrice", OrderFilter: "tpslOrder",
			},
		},
		{
			name:   "spot stop market sell",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.StopMarket, Amount: 0.01, TriggerPrice: 80000},
			exp: &PlaceOrderRequest{
				Category: getCategoryName(asset.Spot), Symbol: "BTCUSDT", Side: sideSell, OrderType: "Market", Quantity: 0.01, MarketUnit: "baseCoin",
				TimeInForce: "IOC", TriggerPrice: 80000, TriggerBy: "LastPrice", OrderFilter: "tpslOrder",
			},
		},
		{
			// Coin margined conditional orders say which way the price must cross their trigger, as other futures do
			name:   "coin margined stop market sell triggered upwards",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewPair(currency.ADA, currency.USD), AssetType: asset.CoinMarginedFutures, Side: order.Sell, Type: order.StopMarket, Amount: 100, TriggerPrice: 0.6, StopDirection: order.StopUp},
			exp: &PlaceOrderRequest{
				Category: cInverse, Symbol: "ADAUSD", Side: sideSell, OrderType: "Market", Quantity: 100, TimeInForce: "IOC",
				TriggerPrice: 0.6, TriggerDirection: 1, TriggerBy: "LastPrice",
			},
		},
		{
			// A short futures order sells, a reduce only one may only reduce the position, and only spot orders borrow
			name:   "USDT margined reduce only short with auto borrow",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Short, Type: order.Limit, Amount: 1, Price: 80000, ReduceOnly: true, AutoBorrow: true},
			exp:    &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: sideSell, OrderType: "Limit", Quantity: 1, Price: 80000, TimeInForce: "GTC", ReduceOnly: true},
		},
		{
			// A limit stop loss on its own needs partial mode as a limit take profit does
			name: "USDT margined limit buy with a limit stop loss alone",
			submit: &order.Submit{
				Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Limit, Amount: 1, Price: 80000,
				RiskManagementModes: order.RiskManagementModes{StopLoss: order.RiskManagement{Price: 75000, OrderType: order.Limit, LimitPrice: 74990}},
			},
			exp: &PlaceOrderRequest{
				Category: cLinear, Symbol: "BTCUSDT", Side: sideBuy, OrderType: "Limit", Quantity: 1, Price: 80000, TimeInForce: "GTC",
				StopLoss: 75000, SLTriggerBy: "LastPrice", SLOrderType: "Limit", SLLimitPrice: 74990, TakeProfitStopLossMode: "Partial",
			},
		},
		{
			// A market take profit or stop loss can cover the filled quantity or the entire position
			name:   "USDT margined limit buy with a market take profit in partial mode",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Limit, Amount: 1, Price: 80000, RiskManagementModes: order.RiskManagementModes{Mode: "Partial", TakeProfit: order.RiskManagement{Price: 90000, OrderType: order.Market}}},
			exp:    &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: sideBuy, OrderType: "Limit", Quantity: 1, Price: 80000, TimeInForce: "GTC", TakeProfit: 90000, TPTriggerBy: "LastPrice", TPOrderType: "Market", TakeProfitStopLossMode: "Partial"},
		},
		{
			name:   "coin margined limit buy with a market stop loss in full mode",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSD(), AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Limit, Amount: 1, Price: 80000, RiskManagementModes: order.RiskManagementModes{Mode: "Full", StopLoss: order.RiskManagement{Price: 75000, OrderType: order.Market}}},
			exp:    &PlaceOrderRequest{Category: cInverse, Symbol: "BTCUSD", Side: sideBuy, OrderType: "Limit", Quantity: 1, Price: 80000, TimeInForce: "GTC", StopLoss: 75000, SLTriggerBy: "LastPrice", SLOrderType: "Market", TakeProfitStopLossMode: "Full"},
		},
		{
			name:   "USDT margined limit buy in full mode without a take profit or stop loss",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Limit, Amount: 1, Price: 80000, RiskManagementModes: order.RiskManagementModes{Mode: "Full"}},
			exp:    &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: sideBuy, OrderType: "Limit", Quantity: 1, Price: 80000, TimeInForce: "GTC", TakeProfitStopLossMode: "Full"},
		},
		{
			// Spot limit orders take limit take profits and stop losses without a TP/SL mode, which only futures have
			name: "spot limit buy with a limit take profit and stop loss",
			submit: &order.Submit{
				Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Amount: 0.01, Price: 28000,
				RiskManagementModes: order.RiskManagementModes{
					TakeProfit: order.RiskManagement{Price: 35000, OrderType: order.Limit, LimitPrice: 36000},
					StopLoss:   order.RiskManagement{Price: 27000, OrderType: order.Limit, LimitPrice: 27500},
				},
			},
			exp: &PlaceOrderRequest{
				Category: cSpot, Symbol: "BTCUSDT", Side: sideBuy, OrderType: "Limit", Quantity: 0.01, Price: 28000, TimeInForce: "GTC",
				TakeProfit: 35000, TPTriggerBy: "LastPrice", TPOrderType: "Limit", TPLimitPrice: 36000,
				StopLoss: 27000, SLTriggerBy: "LastPrice", SLOrderType: "Limit", SLLimitPrice: 27500,
			},
		},
		{
			name:   "USDT margined stop market sell without a trigger price",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Sell, Type: order.StopMarket, Amount: 1},
			err:    errTriggerPriceRequired,
		},
		{
			name:   "spot stop limit buy without a trigger price or a price",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.StopLimit, Amount: 1},
			err:    errTriggerPriceRequired,
		},
		{
			name:   "spot stop limit sell without a price",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.StopLimit, Amount: 1, TriggerPrice: 79500},
			err:    order.ErrPriceMustBeSetIfLimitOrder,
		},
		{
			name:   "spot stop limit buy without a price",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.StopLimit, Amount: 1, TriggerPrice: 79500},
			err:    order.ErrPriceMustBeSetIfLimitOrder,
		},
		{
			name:   "USDT margined reduce-only stop limit sell with a negative price",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Sell, Type: order.StopLimit, Amount: 1, Price: -1, TriggerPrice: 79500, ReduceOnly: true},
			err:    order.ErrPriceMustBeSetIfLimitOrder,
		},
		{
			name:   "USDT margined trailing stop sell",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Sell, Type: order.TrailingStop, Amount: 1, TriggerPrice: 79500},
			err:    order.ErrUnsupportedOrderType,
		},
		{
			name: "take profit as a stop limit order",
			submit: &order.Submit{
				Exchange:  e.GetName(),
				Pair:      currency.NewBTCUSDT(),
				AssetType: asset.USDTMarginedFutures,
				Side:      order.Buy,
				Type:      order.Market,
				Amount:    1,
				RiskManagementModes: order.RiskManagementModes{
					TakeProfit: order.RiskManagement{Price: 90000, OrderType: order.StopLimit},
				},
			},
			err: order.ErrUnsupportedOrderType,
		},
		{
			// Bybit triggers a stop loss as a market or limit order only
			name: "stop loss as a trailing stop",
			submit: &order.Submit{
				Exchange:  e.GetName(),
				Pair:      currency.NewBTCUSDT(),
				AssetType: asset.USDTMarginedFutures,
				Side:      order.Buy,
				Type:      order.Market,
				Amount:    1,
				RiskManagementModes: order.RiskManagementModes{
					StopLoss: order.RiskManagement{Price: 75000, OrderType: order.TrailingStop},
				},
			},
			err: order.ErrUnsupportedOrderType,
		},
		{
			name:   "spot market order sided both ways",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy | order.Sell, Type: order.Market, Amount: 25},
			err:    order.ErrSideIsInvalid,
		},
		{
			name:   "USDT margined limit order sided long and short",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Long | order.Short, Type: order.Limit, Amount: 1, Price: 80000},
			err:    order.ErrSideIsInvalid,
		},
		{
			name:   "spot market order sided buy and bid",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy | order.Bid, Type: order.Market, Amount: 0.001, QuoteAmount: 25},
			exp:    &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: sideBuy, OrderType: "Market", Quantity: 25, TimeInForce: "IOC"},
		},
		{
			name:   "spot market order sided sell and ask",
			submit: &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell | order.Ask, Type: order.Market, Amount: 0.001, QuoteAmount: 25},
			exp:    &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: sideSell, OrderType: "Market", Quantity: 0.001, TimeInForce: "IOC"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.deriveSubmitOrderArguments(tc.submit)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "deriveSubmitOrderArguments must return the expected error")
				return
			}
			require.NoError(t, err, "deriveSubmitOrderArguments must not error")
			assert.Equal(t, tc.exp, got, "deriveSubmitOrderArguments should derive the expected request")
		})
	}

	// The RPC server takes only the first of these errors for a mistake in the order, and the second tells what it lacks
	for _, orderType := range []order.Type{order.Stop, order.StopLimit, order.StopMarket} {
		t.Run(orderType.String()+" without a trigger price", func(t *testing.T) {
			t.Parallel()
			_, err := e.deriveSubmitOrderArguments(&order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: orderType, Amount: 1, Price: 80000})
			require.ErrorIs(t, err, order.ErrTypeIsInvalid, "deriveSubmitOrderArguments must refuse the order")
			assert.ErrorIs(t, err, errTriggerPriceRequired, "deriveSubmitOrderArguments should name what the order lacks")
		})
	}

	// A conditional order takes the times in force of the order type Bybit places it as
	for _, tc := range []struct {
		orderType order.Type
		market    bool
	}{
		{orderType: order.Limit},
		{orderType: order.StopLimit},
		{orderType: order.Market, market: true},
		{orderType: order.Stop, market: true},
		{orderType: order.StopMarket, market: true},
	} {
		t.Run(tc.orderType.String(), func(t *testing.T) {
			t.Parallel()
			for _, tif := range timeInForceTestCases {
				t.Run(fmt.Sprintf("%q", tif.timeInForce), func(t *testing.T) {
					t.Parallel()
					s := &order.Submit{Exchange: e.GetName(), Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: tc.orderType, Amount: 1, Price: 80000, TimeInForce: tif.timeInForce}
					if tc.orderType.Is(order.Stop) {
						s.TriggerPrice = 79000
					}
					exp := tif.limit
					if tc.market {
						exp = tif.market
					}
					got, err := e.deriveSubmitOrderArguments(s)
					if exp == "" {
						assert.ErrorIsf(t, err, order.ErrUnsupportedTimeInForce, "deriveSubmitOrderArguments should refuse a %s order with time in force %q", tc.orderType, tif.timeInForce)
						return
					}
					require.NoErrorf(t, err, "deriveSubmitOrderArguments must not error for a %s order with time in force %q", tc.orderType, tif.timeInForce)
					assert.Equalf(t, exp, got.TimeInForce, "deriveSubmitOrderArguments should send Bybit's time in force for a %s order with time in force %q", tc.orderType, tif.timeInForce)
				})
			}
		})
	}

	// Bybit requires a client order ID on every options order, so one is generated when none is given
	option := currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-")
	got, err := e.deriveSubmitOrderArguments(&order.Submit{Exchange: e.GetName(), Pair: option, AssetType: asset.Options, Side: order.Buy, Type: order.Limit, Amount: 0.01, Price: 500})
	require.NoError(t, err, "deriveSubmitOrderArguments must not error for an options order")
	_, err = uuid.Parse(got.OrderLinkID)
	assert.NoError(t, err, "deriveSubmitOrderArguments should generate a UUID client order ID for an options order")
	// Bybit requires each options order's client order ID to be unique
	again, err := e.deriveSubmitOrderArguments(&order.Submit{Exchange: e.GetName(), Pair: option, AssetType: asset.Options, Side: order.Buy, Type: order.Limit, Amount: 0.01, Price: 500})
	require.NoError(t, err, "deriveSubmitOrderArguments must not error for an options order")
	assert.NotEqual(t, got.OrderLinkID, again.OrderLinkID, "deriveSubmitOrderArguments should generate a new client order ID for each options order")
	got, err = e.deriveSubmitOrderArguments(&order.Submit{Exchange: e.GetName(), Pair: option, AssetType: asset.Options, Side: order.Buy, Type: order.Limit, Amount: 0.01, Price: 500, ClientOrderID: "option-buy-001"})
	require.NoError(t, err, "deriveSubmitOrderArguments must not error for an options order")
	assert.Equal(t, "option-buy-001", got.OrderLinkID, "deriveSubmitOrderArguments should keep a given client order ID")
}

func TestRiskOrderType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderType order.Type
		exp       string
	}{
		// No order type sends none, which leaves Bybit's default of a market order
		{orderType: order.UnknownType},
		{orderType: order.Limit, exp: "Limit"},
		{orderType: order.Market, exp: "Market"},
	} {
		t.Run(tc.orderType.String(), func(t *testing.T) {
			t.Parallel()
			got, err := riskOrderType(tc.orderType)
			require.NoErrorf(t, err, "riskOrderType must not error for %s", tc.orderType)
			assert.Equalf(t, tc.exp, got, "riskOrderType should return Bybit's name for %s", tc.orderType)
		})
	}
	// Bybit triggers a take profit or stop loss as a market or limit order only
	for _, orderType := range []order.Type{order.StopLimit, order.TrailingStop} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			_, err := riskOrderType(orderType)
			assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "riskOrderType should reject %s", orderType)
		})
	}
}

func TestOrderTypeToString(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[order.Type]string{
		order.Limit:  "Limit",
		order.Market: "Market",
		// Types Bybit has no name for keep GCT's
		order.StopLimit: "STOP LIMIT",
	} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, orderTypeToString(orderType), "orderTypeToString should name %s", orderType)
		})
	}
}

func TestBybitOrderType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderType   order.Type
		exp         string
		conditional bool
	}{
		{orderType: order.Limit, exp: "Limit"},
		{orderType: order.Market, exp: "Market"},
		// Bybit places a stop order as a market or limit order with a trigger price
		{orderType: order.StopLimit, exp: "Limit", conditional: true},
		{orderType: order.Stop, exp: "Market", conditional: true},
		{orderType: order.StopMarket, exp: "Market", conditional: true},
	} {
		t.Run(tc.orderType.String(), func(t *testing.T) {
			t.Parallel()
			got, conditional, err := bybitOrderType(tc.orderType)
			require.NoErrorf(t, err, "bybitOrderType must not error for %s", tc.orderType)
			assert.Equalf(t, tc.exp, got, "bybitOrderType should return Bybit's order type for %s", tc.orderType)
			assert.Equalf(t, tc.conditional, conditional, "bybitOrderType should report whether %s is conditional", tc.orderType)
		})
	}
	// An order needs a type, and Place Order takes no trailing stop, which Bybit sets on a position instead
	for _, orderType := range []order.Type{order.UnknownType, order.TrailingStop} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			_, _, err := bybitOrderType(orderType)
			assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "bybitOrderType should reject %s", orderType)
		})
	}
}

// timeInForceTestCases holds each valid time in force with the name Bybit takes it by for a limit and for a market
// order, or none where Bybit cannot honour it: Bybit takes GTC, PostOnly, IOC or FOK for a limit order and executes
// every market order as IOC
var timeInForceTestCases = []struct {
	timeInForce   order.TimeInForce
	limit, market string
}{
	{timeInForce: order.UnknownTIF, limit: "GTC", market: "IOC"},
	{timeInForce: order.GoodTillCancel, limit: "GTC"},
	{timeInForce: order.PostOnly, limit: "PostOnly"},
	{timeInForce: order.GoodTillCancel | order.PostOnly, limit: "PostOnly"},
	{timeInForce: order.ImmediateOrCancel, limit: "IOC", market: "IOC"},
	{timeInForce: order.FillOrKill, limit: "FOK"},
	{timeInForce: order.GoodTillDay},
	{timeInForce: order.GoodTillTime},
	{timeInForce: order.GoodTillCrossing},
	{timeInForce: order.StopOrReduce},
	{timeInForce: order.GoodTillCancel | order.GoodTillDay},
	{timeInForce: order.GoodTillCancel | order.StopOrReduce},
	{timeInForce: order.GoodTillDay | order.PostOnly},
	{timeInForce: order.GoodTillTime | order.PostOnly},
	{timeInForce: order.GoodTillCrossing | order.PostOnly},
	{timeInForce: order.StopOrReduce | order.PostOnly},
	{timeInForce: order.GoodTillCancel | order.GoodTillCrossing | order.PostOnly},
}

func TestBybitTimeInForce(t *testing.T) {
	t.Parallel()
	for _, tc := range timeInForceTestCases {
		t.Run(fmt.Sprintf("%q", tc.timeInForce), func(t *testing.T) {
			t.Parallel()
			for _, o := range []struct {
				kind   string
				market bool
				exp    string
			}{{kind: "limit", exp: tc.limit}, {kind: "market", market: true, exp: tc.market}} {
				t.Run(o.kind, func(t *testing.T) {
					t.Parallel()
					got, err := bybitTimeInForce(tc.timeInForce, o.market)
					if o.exp == "" {
						assert.ErrorIsf(t, err, order.ErrUnsupportedTimeInForce, "bybitTimeInForce should refuse a %s order with time in force %q", o.kind, tc.timeInForce)
						return
					}
					require.NoErrorf(t, err, "bybitTimeInForce must not error for a %s order with time in force %q", o.kind, tc.timeInForce)
					assert.Equalf(t, o.exp, got, "bybitTimeInForce should return Bybit's time in force for a %s order with time in force %q", o.kind, tc.timeInForce)
				})
			}
		})
	}
	// Combinations that order.Submit's validation already refuses
	for _, tif := range []order.TimeInForce{order.ImmediateOrCancel | order.FillOrKill, order.ImmediateOrCancel | order.GoodTillCancel, order.FillOrKill | order.PostOnly} {
		t.Run(fmt.Sprintf("%q", tif), func(t *testing.T) {
			t.Parallel()
			for _, market := range []bool{false, true} {
				t.Run(fmt.Sprintf("market %t", market), func(t *testing.T) {
					t.Parallel()
					_, err := bybitTimeInForce(tif, market)
					assert.ErrorIsf(t, err, order.ErrUnsupportedTimeInForce, "bybitTimeInForce should refuse time in force %q, market %t", tif, market)
				})
			}
		})
	}
}

func TestDeriveAmendOrderArguments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		action *order.Modify
		exp    *AmendOrderRequest
		err    error
	}{
		{name: "nil modification", err: order.ErrModifyOrderIsNil},
		{
			name: "asset Bybit does not trade",
			action: &order.Modify{
				OrderID:   "69420",
				Pair:      currency.NewBTCUSDT(),
				AssetType: asset.Binary,
			},
			err: asset.ErrNotSupported,
		},
		{name: "new client order ID of an order named by its old one", action: &order.Modify{ClientOrderID: "linear-tp-001", NewClientOrderID: "linear-tp-002", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures}, err: errClientOrderIDNotAmendable},
		{name: "quantity, mode and all three trigger types without their prices", action: &order.Modify{OrderID: "69420", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Amount: 2, TriggerPriceType: order.IndexPrice, RiskManagementModes: order.RiskManagementModes{Mode: "Partial", TakeProfit: order.RiskManagement{TriggerPriceType: order.MarkPrice}, StopLoss: order.RiskManagement{TriggerPriceType: order.IndexPrice}}}, exp: &AmendOrderRequest{Category: cLinear, Symbol: "BTCUSDT", OrderID: "69420", Quantity: 2, TriggerBy: "IndexPrice", TPTriggerBy: "MarkPrice", SLTriggerBy: "IndexPrice", TakeProfitStopLossMode: "Partial"}},
		{name: "trigger price alone", action: &order.Modify{OrderID: "69420", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, TriggerPrice: 80500}, exp: &AmendOrderRequest{Category: cLinear, Symbol: "BTCUSDT", OrderID: "69420", TriggerPrice: 80500, TriggerBy: "LastPrice"}},
		{name: "take profit price alone", action: &order.Modify{OrderID: "69420", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, RiskManagementModes: order.RiskManagementModes{TakeProfit: order.RiskManagement{Price: 90000}}}, exp: &AmendOrderRequest{Category: cLinear, Symbol: "BTCUSDT", OrderID: "69420", TakeProfit: new(90000.0), TPTriggerBy: "LastPrice"}},
		{name: "stop loss price alone", action: &order.Modify{OrderID: "69420", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, RiskManagementModes: order.RiskManagementModes{StopLoss: order.RiskManagement{Price: 75000}}}, exp: &AmendOrderRequest{Category: cLinear, Symbol: "BTCUSDT", OrderID: "69420", StopLoss: new(75000.0), SLTriggerBy: "LastPrice"}},
		{name: "take profit price and stop loss trigger type", action: &order.Modify{OrderID: "69420", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, RiskManagementModes: order.RiskManagementModes{TakeProfit: order.RiskManagement{Price: 90000}, StopLoss: order.RiskManagement{TriggerPriceType: order.MarkPrice}}}, exp: &AmendOrderRequest{Category: cLinear, Symbol: "BTCUSDT", OrderID: "69420", TakeProfit: new(90000.0), TPTriggerBy: "LastPrice", SLTriggerBy: "MarkPrice"}},
		{name: "stop loss price and take profit trigger type", action: &order.Modify{OrderID: "69420", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, RiskManagementModes: order.RiskManagementModes{TakeProfit: order.RiskManagement{TriggerPriceType: order.MarkPrice}, StopLoss: order.RiskManagement{Price: 75000}}}, exp: &AmendOrderRequest{Category: cLinear, Symbol: "BTCUSDT", OrderID: "69420", StopLoss: new(75000.0), TPTriggerBy: "MarkPrice", SLTriggerBy: "LastPrice"}},
		{
			name: "order without trigger, take profit or stop loss",
			action: &order.Modify{
				OrderID:   "69420",
				Pair:      currency.NewBTCUSDT(),
				AssetType: asset.USDCMarginedFutures,
			},
			// Amending neither trigger nor take profit nor stop loss leaves their trigger types alone
			exp: &AmendOrderRequest{
				Category: getCategoryName(asset.USDCMarginedFutures),
				Symbol:   currency.NewBTCUSDT().Format(currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}).String(),
				OrderID:  "69420",
			},
		},
		{
			name: "USDT margined futures by client order ID with trigger, take profit and stop loss",
			action: &order.Modify{
				ClientOrderID:    "linear-tp-001",
				Pair:             currency.NewBTCUSDT(),
				AssetType:        asset.USDTMarginedFutures,
				Amount:           2,
				Price:            81000,
				TriggerPrice:     80500,
				TriggerPriceType: order.IndexPrice,
				RiskManagementModes: order.RiskManagementModes{
					TakeProfit: order.RiskManagement{Price: 90000, TriggerPriceType: order.MarkPrice, OrderType: order.Limit, LimitPrice: 89990},
					StopLoss:   order.RiskManagement{Price: 75000, LimitPrice: 74990},
				},
			},
			exp: &AmendOrderRequest{
				Category:     cLinear,
				Symbol:       "BTCUSDT",
				OrderLinkID:  "linear-tp-001",
				Quantity:     2,
				Price:        81000,
				TriggerPrice: 80500,
				TriggerBy:    "IndexPrice",
				TakeProfit:   new(90000.0),
				TPTriggerBy:  "MarkPrice",
				TPLimitPrice: 89990,
				StopLoss:     new(75000.0),
				SLTriggerBy:  "LastPrice",
				SLLimitPrice: 74990,
			},
		},
		{
			name: "partial take profit limit price",
			action: &order.Modify{
				OrderID:             "69420",
				Pair:                currency.NewBTCUSDT(),
				AssetType:           asset.USDTMarginedFutures,
				RiskManagementModes: order.RiskManagementModes{TakeProfit: order.RiskManagement{LimitPrice: 89990}},
			},
			// A partial TP/SL order's limit prices are amended without their unchanged trigger prices or types, each on
			// its own
			exp: &AmendOrderRequest{Category: cLinear, Symbol: "BTCUSDT", OrderID: "69420", TPLimitPrice: 89990},
		},
		{
			name: "partial stop loss limit price",
			action: &order.Modify{
				OrderID:             "69420",
				Pair:                currency.NewBTCUSDT(),
				AssetType:           asset.USDTMarginedFutures,
				RiskManagementModes: order.RiskManagementModes{StopLoss: order.RiskManagement{LimitPrice: 74990}},
			},
			exp: &AmendOrderRequest{Category: cLinear, Symbol: "BTCUSDT", OrderID: "69420", SLLimitPrice: 74990},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.deriveAmendOrderArguments(tc.action)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "deriveAmendOrderArguments must return the expected error")
				return
			}
			require.NoError(t, err, "deriveAmendOrderArguments must not error")
			assert.Equal(t, tc.exp, got, "deriveAmendOrderArguments should derive the expected request")
		})
	}

	for _, a := range []struct {
		asset    asset.Item
		pair     currency.Pair
		category string
		symbol   string
		modeErr  error
	}{
		{asset: asset.Spot, pair: currency.NewBTCUSDT(), category: cSpot, symbol: "BTCUSDT", modeErr: errTakeProfitStopLossModeUnsupported},
		{asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), category: cLinear, symbol: "BTCUSDT"},
		{asset: asset.USDCMarginedFutures, pair: currency.NewPair(currency.BTC, currency.PERP), category: cLinear, symbol: "BTCPERP"},
		{asset: asset.CoinMarginedFutures, pair: currency.NewBTCUSD(), category: cInverse, symbol: "BTCUSD"},
		{asset: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"), category: cOption, symbol: "BTC-26NOV24-92000-C", modeErr: errTakeProfitStopLossModeUnsupported},
	} {
		for _, tc := range []struct {
			name string
			set  func(*order.Modify)
			exp  func(*AmendOrderRequest)
			err  error
		}{
			{name: "new client order ID", set: func(m *order.Modify) { m.NewClientOrderID = "linear-tp-002" }, err: errClientOrderIDNotAmendable},
			{name: "stop entry enabled", set: func(m *order.Modify) { m.RiskManagementModes.StopEntry.Enabled = true }, err: errStopEntryUnsupported},
			{name: "stop entry trigger type", set: func(m *order.Modify) { m.RiskManagementModes.StopEntry.TriggerPriceType = order.MarkPrice }, err: errStopEntryUnsupported},
			{name: "stop entry price", set: func(m *order.Modify) { m.RiskManagementModes.StopEntry.Price = 90000 }, err: errStopEntryUnsupported},
			{name: "stop entry limit price", set: func(m *order.Modify) { m.RiskManagementModes.StopEntry.LimitPrice = 90000 }, err: errStopEntryUnsupported},
			{name: "stop entry order type", set: func(m *order.Modify) { m.RiskManagementModes.StopEntry.OrderType = order.Market }, err: errStopEntryUnsupported},
			{name: "slippage tolerance without an order type", set: func(m *order.Modify) { m.SlippageTolerance = 0.001 }, err: errSlippageToleranceUnsupported},
			{name: "slippage tolerance of a market order", set: func(m *order.Modify) { m.Type, m.SlippageTolerance = order.Market, 0.001 }, err: errSlippageToleranceUnsupported},
			{name: "slippage tolerance of a stop order", set: func(m *order.Modify) { m.Type, m.SlippageTolerance = order.Stop, 0.001 }, err: errSlippageToleranceUnsupported},
			{name: "slippage tolerance of a stop market order", set: func(m *order.Modify) { m.Type, m.SlippageTolerance = order.StopMarket, 0.001 }, err: errSlippageToleranceUnsupported},
			{name: "slippage tolerance of a limit order", set: func(m *order.Modify) { m.Type, m.SlippageTolerance = order.Limit, 0.001 }, exp: func(*AmendOrderRequest) {}},
			{name: "slippage tolerance of a stop limit order", set: func(m *order.Modify) { m.Type, m.SlippageTolerance = order.StopLimit, 0.001 }, exp: func(*AmendOrderRequest) {}},
			{name: "full mode", set: func(m *order.Modify) { m.RiskManagementModes.Mode = "Full" }, exp: func(r *AmendOrderRequest) { r.TakeProfitStopLossMode = "Full" }, err: a.modeErr},
			{name: "partial mode", set: func(m *order.Modify) { m.RiskManagementModes.Mode = "Partial" }, exp: func(r *AmendOrderRequest) { r.TakeProfitStopLossMode = "Partial" }, err: a.modeErr},
			{name: "mark price trigger type without its price", set: func(m *order.Modify) { m.TriggerPriceType = order.MarkPrice }, exp: func(r *AmendOrderRequest) { r.TriggerBy = "MarkPrice" }},
			{name: "index price trigger type without its price", set: func(m *order.Modify) { m.TriggerPriceType = order.IndexPrice }, exp: func(r *AmendOrderRequest) { r.TriggerBy = "IndexPrice" }},
			{name: "take profit trigger type without its price", set: func(m *order.Modify) { m.RiskManagementModes.TakeProfit.TriggerPriceType = order.IndexPrice }, exp: func(r *AmendOrderRequest) { r.TPTriggerBy = "IndexPrice" }},
			{name: "stop loss trigger type without its price", set: func(m *order.Modify) { m.RiskManagementModes.StopLoss.TriggerPriceType = order.MarkPrice }, exp: func(r *AmendOrderRequest) { r.SLTriggerBy = "MarkPrice" }},
		} {
			t.Run(a.asset.String()+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				action := &order.Modify{OrderID: "69420", AssetType: a.asset, Pair: a.pair}
				tc.set(action)
				got, err := e.deriveAmendOrderArguments(action)
				if tc.err != nil {
					require.ErrorIs(t, err, tc.err, "deriveAmendOrderArguments must return the expected error")
					return
				}
				require.NoError(t, err, "deriveAmendOrderArguments must not error")
				exp := &AmendOrderRequest{OrderID: "69420", Category: a.category, Symbol: a.symbol}
				tc.exp(exp)
				assert.Equal(t, exp, got, "deriveAmendOrderArguments should derive the expected request")
			})
		}
	}
}

func TestOrderIDRequired(t *testing.T) {
	t.Parallel()
	// Bybit names an order by its order ID or client order ID, and takes either or both
	for _, c := range []*order.Cancel{
		{OrderID: "1321003749386327552"},
		{ClientOrderID: "spot-test-01"},
		{OrderID: "1321003749386327552", ClientOrderID: "spot-test-01"},
	} {
		t.Run(fmt.Sprintf("order ID %q and client order ID %q", c.OrderID, c.ClientOrderID), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, orderIDRequired(c).Check(), "orderIDRequired should accept order ID %q and client order ID %q", c.OrderID, c.ClientOrderID)
		})
	}
	err := orderIDRequired(&order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot}).Check()
	assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "orderIDRequired should reject a cancellation that names no order")
}

func TestDeriveCancelOrderArguments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		action *order.Cancel
		exp    *CancelOrderRequest
		err    error
	}{
		{name: "nil cancellation", err: order.ErrCancelOrderIsNil},
		{
			name: "asset Bybit does not trade",
			action: &order.Cancel{
				OrderID:   "69420",
				Pair:      currency.NewBTCUSDT(),
				AssetType: asset.Binary,
			},
			err: asset.ErrNotSupported,
		},
		{
			name: "USDC margined futures order",
			action: &order.Cancel{
				OrderID:   "69420",
				Pair:      currency.NewBTCUSDT(),
				AssetType: asset.USDCMarginedFutures,
			},
			exp: &CancelOrderRequest{
				Category: getCategoryName(asset.USDCMarginedFutures),
				Symbol:   currency.NewBTCUSDT().Format(currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}).String(),
				OrderID:  "69420",
			},
		},
		{
			name:   "order without an ID",
			action: &order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot},
			err:    order.ErrOrderIDNotSet,
		},
		{
			name:   "order without a pair",
			action: &order.Cancel{OrderID: "69420", AssetType: asset.Spot},
			err:    order.ErrPairIsEmpty,
		},
		{
			// SubmitOrder places a spot stop order as a TP/SL order, which Bybit cancels only when told to look there
			name:   "spot stop limit order",
			action: &order.Cancel{OrderID: "69420", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Type: order.StopLimit},
			exp: &CancelOrderRequest{
				Category:    cSpot,
				Symbol:      "BTCUSDT",
				OrderID:     "69420",
				OrderFilter: "tpslOrder",
			},
		},
		{
			name:   "spot stop market order",
			action: &order.Cancel{OrderID: "69420", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Type: order.StopMarket},
			exp:    &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderID: "69420", OrderFilter: "tpslOrder"},
		},
		{
			name:   "spot stop order",
			action: &order.Cancel{OrderID: "69420", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Type: order.Stop},
			exp:    &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderID: "69420", OrderFilter: "tpslOrder"},
		},
		{
			name:   "USDT margined stop market order",
			action: &order.Cancel{OrderID: "69420", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Type: order.StopMarket},
			exp: &CancelOrderRequest{
				Category: cLinear,
				Symbol:   "BTCUSDT",
				OrderID:  "69420",
			},
		},
		{
			// Bybit cancels by client order ID alone
			name:   "spot order by client order ID",
			action: &order.Cancel{ClientOrderID: "spot-buy-001", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot},
			exp: &CancelOrderRequest{
				Category:    cSpot,
				Symbol:      "BTCUSDT",
				OrderLinkID: "spot-buy-001",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.deriveCancelOrderArguments(tc.action)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "deriveCancelOrderArguments must return the expected error")
				return
			}
			require.NoError(t, err, "deriveCancelOrderArguments must not error")
			assert.Equal(t, tc.exp, got, "deriveCancelOrderArguments should derive the expected request")
		})
	}
}

func TestSetDefaults(t *testing.T) {
	t.Parallel()
	t.Run("rate limits", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		assert.Same(t, rateLimits[defaultEPL], ex.GetRateLimiterDefinitions()[defaultEPL], "SetDefaults should hold REST requests to the limits every exchange shares")
	})
	t.Run("features", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		supports := ex.GetSupportedFeatures()
		// GCT checks these before it uses them: without the first, the order manager doesn't look up by itself the
		// orders that have left the list of open orders
		for feature, supported := range map[string]bool{
			"order look-ups":             supports.RESTCapabilities.GetOrder,
			"REST":                       supports.REST,
			"pair updates":               supports.RESTCapabilities.AutoPairUpdates,
			"deposit addresses by chain": supports.RESTCapabilities.MultiChainDeposits,
			"funding rates":              supports.FuturesCapabilities.FundingRates,
			"open interest":              supports.FuturesCapabilities.OpenInterest.Supported,
			"open interest from tickers": supports.FuturesCapabilities.OpenInterest.SupportedViaTicker,
		} {
			t.Run(feature, func(t *testing.T) {
				t.Parallel()
				assert.True(t, supported, "SetDefaults should report the feature as supported")
			})
		}
	})
	t.Run("kline intervals", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		// The intervals Get Kline serves; the request builder makes any other interval from one of them
		served := []kline.Interval{kline.OneMin, kline.ThreeMin, kline.FiveMin, kline.FifteenMin, kline.ThirtyMin, kline.OneHour, kline.TwoHour, kline.FourHour, kline.SixHour, kline.TwelveHour, kline.OneDay, kline.OneWeek, kline.OneMonth}
		for _, interval := range kline.SupportedIntervals {
			t.Run(interval.String(), func(t *testing.T) {
				t.Parallel()
				assert.Equalf(t, slices.Contains(served, interval), ex.Features.Enabled.Kline.Intervals.ExchangeSupported(interval), "SetDefaults should enable %s only if Bybit serves candles at it", interval)
			})
		}
	})
}

func TestSetDefaultsRetryPolicy(t *testing.T) {
	t.Parallel()
	// stall holds a request until the HTTP client gives up on it, as a real timeout does
	stall := func(r *http.Request) (standin.Reply, error) {
		<-r.Context().Done()
		return standin.Reply{}, r.Context().Err()
	}
	rateLimited := func(*http.Request) (standin.Reply, error) {
		time.Sleep(time.Millisecond) // In a synctest bubble the reply would otherwise arrive at the instant the request was sent
		return standin.Reply{Status: http.StatusTooManyRequests}, nil
	}
	placeOrder := func(ctx context.Context, ex *Exchange) error {
		_, err := ex.PlaceOrder(ctx, &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: sideBuy, OrderType: "Limit", Quantity: 0.001, Price: 80000, TimeInForce: "GTC"})
		return err
	}
	serverTime := func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetBybitServerTime(ctx)
		return err
	}
	for _, tc := range []struct {
		name     string
		age      time.Duration
		first    standin.Transport
		send     func(context.Context, *Exchange) error
		requests int64 // Requests sent: 1 if the first is not retried
		timedOut bool  // Whether the caller gets the client's timeout
	}{
		// Bybit may have applied a POST that timed out, so it is sent once
		{name: "POST timed out", first: stall, send: placeOrder, requests: 1, timedOut: true},
		{name: "GET timed out", first: stall, send: serverTime, requests: 2},
		// Bybit applied no POST it turned away with 429
		{name: "POST rate limited", first: rateLimited, send: placeOrder, requests: 2},
		// The policy must not depend on the exchange's age
		{name: "POST timed out a year after set-up", age: 365 * 24 * time.Hour, first: stall, send: placeOrder, requests: 1, timedOut: true},
		{name: "GET timed out a year after set-up", age: 365 * 24 * time.Hour, first: stall, send: serverTime, requests: 2},
		{name: "POST rate limited a year after set-up", age: 365 * 24 * time.Hour, first: rateLimited, send: placeOrder, requests: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int64
			client := standin.Client(func(r *http.Request) (standin.Reply, error) {
				if requests.Add(1) == 1 {
					return tc.first(r)
				}
				return standin.Reply{Status: http.StatusOK, Body: emptyReply}, nil
			})
			client.Timeout = 50 * time.Millisecond
			var err error
			// The bubble's clock moves only while every goroutine in it waits, so a stall of the test cannot time out a
			// request that is answered. The exchange is made inside it, as a wait on a channel made outside would stop
			// that clock
			synctest.Test(t, func(t *testing.T) {
				ex := newTransportTestExchange(t, func(http.ResponseWriter, *http.Request) {})
				require.NoError(t, ex.SetHTTPClient(client), "SetHTTPClient must not error")
				time.Sleep(tc.age)
				err = tc.send(t.Context(), ex)
			})
			if tc.timedOut {
				var urlErr *url.Error
				require.ErrorAs(t, err, &urlErr, "the request must return the HTTP client's error")
				assert.True(t, urlErr.Timeout(), "the request should return the client's timeout")
			} else {
				require.NoError(t, err, "the request must not error once a retry is answered")
			}
			assert.Equal(t, tc.requests, requests.Load(), "SetDefaults' retry policy should send the expected requests")
		})
	}
}

func TestSetup(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	require.Error(t, ex.Setup(nil), "Setup must reject a missing configuration")
	cfg, err := ex.GetStandardConfig()
	require.NoError(t, err, "GetStandardConfig must not error")
	cfg.Enabled = false
	require.NoError(t, ex.Setup(cfg), "Setup must not error for a disabled exchange")
	assert.False(t, ex.IsEnabled(), "Setup should leave a disabled exchange disabled")

	withoutURL := func(missing exchange.URL) func(*testing.T, *Exchange, *config.Exchange) {
		return func(t *testing.T, ex *Exchange, _ *config.Exchange) {
			t.Helper()
			urls := ex.API.Endpoints.GetURLMap()
			ex.API.Endpoints = ex.NewEndpoints()
			for k, v := range urls {
				if k != missing.String() {
					require.NoError(t, ex.API.Endpoints.SetRunningURL(k, v), "SetRunningURL must not error")
				}
			}
		}
	}
	withURL := func(endpoint exchange.URL, url string) func(*testing.T, *Exchange, *config.Exchange) {
		return func(_ *testing.T, _ *Exchange, cfg *config.Exchange) {
			cfg.API.Endpoints = map[string]string{endpoint.String(): url}
		}
	}
	for _, tc := range []struct {
		name      string
		configure func(*testing.T, *Exchange, *config.Exchange)
		err       error
		// errText is matched in the error's message; the websocket manager does not export its errors
		errText string
		// registered are the streams of the connections Setup registers before the failing step; every URL resolves
		// before any connection is registered, so a missing URL registers none
		registered []string
	}{
		{name: "proxy address", configure: func(_ *testing.T, _ *Exchange, cfg *config.Exchange) { cfg.ProxyAddress = string(rune(0x7f)) }, err: exchange.ErrSettingProxyAddress},
		{name: "websocket traffic timeout", configure: func(_ *testing.T, _ *Exchange, cfg *config.Exchange) { cfg.WebsocketTrafficTimeout = time.Millisecond }, errText: "invalid traffic timeout"},
		{name: "no spot stream URL", configure: withoutURL(exchange.WebsocketSpot), err: exchange.ErrEndpointPathNotFound, errText: exchange.WebsocketSpot.String()},
		{name: "no options stream URL", configure: withoutURL(exchange.WebsocketOptions), err: exchange.ErrEndpointPathNotFound, errText: exchange.WebsocketOptions.String()},
		{name: "no USDT margined stream URL", configure: withoutURL(exchange.WebsocketUSDTMargined), err: exchange.ErrEndpointPathNotFound, errText: exchange.WebsocketUSDTMargined.String()},
		{name: "no USDC margined stream URL", configure: withoutURL(exchange.WebsocketUSDCMargined), err: exchange.ErrEndpointPathNotFound, errText: exchange.WebsocketUSDCMargined.String()},
		{name: "no coin margined stream URL", configure: withoutURL(exchange.WebsocketCoinMargined), err: exchange.ErrEndpointPathNotFound, errText: exchange.WebsocketCoinMargined.String()},
		{
			name: "no trade stream URL", configure: withoutURL(exchange.WebsocketTrade), err: exchange.ErrEndpointPathNotFound, errText: exchange.WebsocketTrade.String(),
		},
		{
			name: "no private stream URL", configure: withoutURL(exchange.WebsocketPrivate), err: exchange.ErrEndpointPathNotFound, errText: exchange.WebsocketPrivate.String(),
		},
		{
			// The private connection is registered first, so it is refused only by a websocket manager that cannot take one
			name: "private connection refused", configure: func(_ *testing.T, ex *Exchange, _ *config.Exchange) { ex.Websocket.TrafficAlert = nil }, errText: "traffic alert is nil",
		},
		{name: "options stream on the spot URL", configure: withURL(exchange.WebsocketOptions, spotPublic), errText: "duplicate connection setup", registered: []string{websocketPrivate, spotPublic}},
		{name: "coin margined stream on the spot URL", configure: withURL(exchange.WebsocketCoinMargined, spotPublic), errText: "duplicate connection setup", registered: []string{websocketPrivate, spotPublic, optionPublic, linearPublic}},
		{
			// The RFQ connection is one of those that subscribe only to the channels a user configures
			name: "coin margined stream on the RFQ URL", configure: withURL(exchange.WebsocketCoinMargined, mainnetStreamOrigin+rfqPublicPath), errText: "duplicate connection setup",
			registered: []string{websocketPrivate, spotPublic, optionPublic, linearPublic, mainnetStreamOrigin + rfqPublicPath, mainnetStreamOrigin + advancedEarnPath},
		},
		{
			// The streams without an endpoint of their own are placed on the spot stream's origin
			name: "spot stream URL without a host", configure: withURL(exchange.WebsocketSpot, "/v5/public/spot"), err: common.ErrInvalidURL, errText: exchange.WebsocketSpot.String(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.SetDefaults()
			cfg, err := ex.GetStandardConfig()
			require.NoError(t, err, "GetStandardConfig must not error")
			tc.configure(t, ex, cfg)
			err = ex.Setup(cfg)
			require.Error(t, err, "Setup must fail")
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "Setup should return the failing step's error")
			}
			if tc.errText != "" {
				assert.ErrorContains(t, err, tc.errText, "Setup should return the failing step's error")
			}
			registered, err := ex.Websocket.GetConfiguredWebsocketURLs()
			require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
			assert.ElementsMatch(t, tc.registered, registered, "Setup should register only the connections before the failing step")
		})
	}

	t.Run("connections", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		cfg, err := ex.GetStandardConfig()
		require.NoError(t, err, "GetStandardConfig must not error")
		require.NoError(t, ex.Setup(cfg), "Setup must not error")
		registered, err := ex.Websocket.GetConfiguredWebsocketURLs()
		require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
		// The manager connects the streams in this order, one after another, so the account's comes first
		exp := []string{
			websocketPrivate, spotPublic, optionPublic, linearPublic, inversePublic, mainnetStreamOrigin + advancedEarnPath,
			mainnetStreamOrigin + rfqPublicPath, mainnetStreamOrigin + eventPublicPath, websocketTrade,
		}
		assert.Equal(t, exp, registered, "Setup should register a connection to every stream, the account's first")
		// USDT and USDC margined futures share the linear stream, so their connections are told apart by message filter
		for filter, url := range map[any]string{
			asset.USDTMarginedFutures:    linearPublic,
			asset.USDCMarginedFutures:    linearPublic,
			AdvancedEarnOffersConnection: mainnetStreamOrigin + advancedEarnPath,
			OutboundTradeConnection:      websocketTrade,
			InboundPrivateConnection:     websocketPrivate,
		} {
			t.Run(fmt.Sprint(filter), func(t *testing.T) {
				t.Parallel()
				conn, err := ex.Websocket.CreateTestConnection(filter)
				require.NoErrorf(t, err, "CreateTestConnection must not error for %v", filter)
				assert.Equalf(t, url, conn.GetURL(), "Setup should connect %v to its stream", filter)
				// The connection's type is not exported, so its limits are read by name
				definitions := reflect.ValueOf(conn).Elem().FieldByName("RateLimitDefinitions")
				assert.Equalf(t, reflect.ValueOf(rateLimits).Pointer(), definitions.Pointer(), "Setup should hold requests over %v to the limits every exchange shares", filter)
			})
		}
	})

	t.Run("default subscriptions, with the trade feed on", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		cfg, err := ex.GetStandardConfig()
		require.NoError(t, err, "GetStandardConfig must not error")
		cfg.Features = &config.FeaturesConfig{Enabled: config.FeaturesEnabledConfig{Websocket: true, TradeFeed: true}}
		require.NoError(t, ex.Setup(cfg), "Setup must not error")
		testsubs.EqualLists(t, subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 50},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.OneHour},
		}, ex.Features.Subscriptions)
		trades := []trade.Data{{TID: "1"}}
		require.NoError(t, ex.Websocket.Trade.Update(false, trades...), "Update must not error")
		assert.Equal(t, []any{trades}, relayed(ex), "Setup should have trades relayed")
	})

	// Before the migration, a config names the interval of Bybit's twelve hour candles seven hours. Bybit has no ten minute
	// candles, which must cost no other topic
	saved := string(configversion.SavedConfig(t, configversion.Number(t, new(migration.Version))-1))
	bybit := strings.Index(saved, `"name": "Bybit"`)
	require.NotEqual(t, -1, bybit, "the saved config must hold Bybit")
	for interval, candles := range map[string][]string{"7h": {"kline.720.BTCUSDT"}, "10m": nil} {
		t.Run("candles saved at "+interval, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "config.json")
			edited := saved[:bybit] + strings.Replace(saved[bybit:], `"interval": "1h"`, `"interval": "`+interval+`"`, 1)
			require.NoError(t, os.WriteFile(path, []byte(edited), 0o600), "WriteFile must not error")
			loaded := new(config.Config)
			require.NoError(t, loaded.ReadConfigFromFile(path, true), "ReadConfigFromFile must not error")
			cfg, err := loaded.GetExchangeConfig("Bybit")
			require.NoError(t, err, "GetExchangeConfig must not error")
			ex := new(Exchange)
			require.NoError(t, testexch.SetupWithConfig(ex, func(c *config.Exchange) { c.Features = cfg.Features }), "Setup must not error")
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, true), "StorePairs must not error")
			subs, err := ex.generateSubscriptions(t.Context())
			require.NoError(t, err, "generateSubscriptions must not error")
			exp := append([]string{"tickers.BTCUSDT", "orderbook.50.BTCUSDT", "publicTrade.BTCUSDT"}, candles...)
			assert.ElementsMatch(t, exp, subs.QualifiedChannels(), "Setup should leave every topic that Bybit has to subscribe to")
		})
	}

	t.Run("public connections capped by the length of their topics", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		cfg, err := ex.GetStandardConfig()
		require.NoError(t, err, "GetStandardConfig must not error")
		require.NoError(t, ex.Setup(cfg), "Setup must not error")
		registered, err := ex.Websocket.GetConfiguredWebsocketURLs()
		require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
		topic := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: "tickers.BTCUSDT"}
		caps := make(map[string]map[any]int, len(registered))
		weights := make(map[string]map[any]int, len(registered))
		for _, u := range registered {
			caps[u], err = ex.Websocket.ConnectionSubscriptionCaps(u)
			require.NoErrorf(t, err, "ConnectionSubscriptionCaps must not error for %s", u)
			weights[u], err = ex.Websocket.ConnectionSubscriptionWeights(u, topic)
			require.NoErrorf(t, err, "ConnectionSubscriptionWeights must not error for %s", u)
		}
		assert.Equal(t, map[string]map[any]int{
			spotPublic:                             {nil: 21000},
			optionPublic:                           {nil: 21000},
			linearPublic:                           {asset.USDTMarginedFutures: 21000, asset.USDCMarginedFutures: 21000},
			inversePublic:                          {nil: 21000},
			mainnetStreamOrigin + advancedEarnPath: {AdvancedEarnOffersConnection: 0},
			mainnetStreamOrigin + rfqPublicPath:    {nil: 0},
			mainnetStreamOrigin + eventPublicPath:  {nil: 0},
			websocketTrade:                         {OutboundTradeConnection: 0},
			websocketPrivate:                       {InboundPrivateConnection: 0},
		}, caps, "Setup should cap the spot, futures and option connections at 21,000 characters of topics and leave the rest uncapped")
		assert.Equal(t, map[string]map[any]int{
			spotPublic:                             {nil: 15},
			optionPublic:                           {nil: 15},
			linearPublic:                           {asset.USDTMarginedFutures: 15, asset.USDCMarginedFutures: 15},
			inversePublic:                          {nil: 15},
			mainnetStreamOrigin + advancedEarnPath: {AdvancedEarnOffersConnection: 1},
			mainnetStreamOrigin + rfqPublicPath:    {nil: 1},
			mainnetStreamOrigin + eventPublicPath:  {nil: 1},
			websocketTrade:                         {OutboundTradeConnection: 1},
			websocketPrivate:                       {InboundPrivateConnection: 1},
		}, weights, "Setup should weigh a subscription on the capped connections by the characters of its topic and count it once elsewhere")
	})

	t.Run("trade connection", func(t *testing.T) {
		t.Parallel()
		for name, authenticated := range map[string]bool{"with authentication": true, "without authentication": false} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := withMockCredentials(websocketTestInstance(t))
				ex.Websocket.SetCanUseAuthenticatedEndpoints(authenticated)
				ex.Websocket.SetSubscriptionsNotRequired()
				server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, new(tradeStreamMock).handle))
				server.Start()
				require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(server.URL, "http")), "SetAllConnectionURLs must not error")
				t.Cleanup(func() { stopWebsocket(t, ex) })
				require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
				_, err := ex.Websocket.GetConnection(asset.USDTMarginedFutures)
				assert.NoError(t, err, "Setup should register public connections that are made whether or not authenticated endpoints can be used")
				_, err = ex.Websocket.GetConnection(OutboundTradeConnection)
				if authenticated {
					assert.NoError(t, err, "Setup should register a trade connection that is made when authenticated endpoints can be used")
					return
				}
				assert.ErrorIs(t, err, websocket.ErrNotConnected, "Setup should register a trade connection that is left out when authenticated endpoints cannot be used")
			})
		}
	})

	t.Run("order books once the websocket shuts down", func(t *testing.T) {
		t.Parallel()
		ex := websocketTestInstance(t)
		ex.Name = t.Name()
		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		ex.Websocket.SetSubscriptionsNotRequired()
		server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, new(tradeStreamMock).handle))
		server.Start()
		require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(server.URL, "http")), "SetAllConnectionURLs must not error")
		t.Cleanup(func() { stopWebsocket(t, ex) })
		require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
		require.NoError(t, ex.wsHandleData(t.Context(), nil, asset.Spot, []byte(`{"topic":"orderbook.50.BTCUSDT","type":"snapshot","ts":1793406613771,"data":{"s":"BTCUSDT","b":[["1","1"]],"a":[["2","1"]],"u":101,"seq":101},"cts":1793406613768}`)), "wsHandleData must not error for a snapshot")
		_, err := orderbook.Get(ex.Name, currency.NewBTCUSDT(), asset.Spot)
		require.NoError(t, err, "Get must return the book the websocket loaded")
		require.NoError(t, ex.Websocket.Shutdown(), "Shutdown must not error")
		_, err = orderbook.Get(ex.Name, currency.NewBTCUSDT(), asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "Setup should have the websocket invalidate its books when it shuts down")
	})

	// The streams without an endpoint of their own follow the configured spot stream to testnet or another host, but
	// not to a regional host
	t.Run("spot stream origin", func(t *testing.T) {
		t.Parallel()
		for spotOrigin, origin := range map[string]string{
			"wss://stream-testnet.bybit.com": "wss://stream-testnet.bybit.com",
			"ws://127.0.0.1:8443":            "ws://127.0.0.1:8443",
			"wss://stream.bybit.tr":          mainnetStreamOrigin,
			"wss://stream.bybit.eu":          mainnetStreamOrigin,
		} {
			// Each case is named by its host, since the slashes of a scheme would split a subtest name
			_, host, _ := strings.Cut(spotOrigin, "://")
			t.Run(host, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				ex.SetDefaults()
				cfg, err := ex.GetStandardConfig()
				require.NoError(t, err, "GetStandardConfig must not error")
				cfg.API.Endpoints = map[string]string{exchange.WebsocketSpot.String(): spotOrigin + "/v5/public/spot"}
				require.NoErrorf(t, ex.Setup(cfg), "Setup must not error for a spot stream on %s", spotOrigin)
				registered, err := ex.Websocket.GetConfiguredWebsocketURLs()
				require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
				exp := []string{
					spotOrigin + "/v5/public/spot", optionPublic, linearPublic, inversePublic, origin + advancedEarnPath,
					origin + rfqPublicPath, origin + eventPublicPath, websocketTrade, websocketPrivate,
				}
				assert.ElementsMatchf(t, exp, registered, "Setup should register the streams without an endpoint of their own on %s for a spot stream on %s", origin, spotOrigin)
			})
		}
	})

	// The account's topics are subscribed to before any public ones, and its connection relays and unsubscribes them. Each
	// public connection subscribes to its asset's topics and handles them as that asset, and the two linear ones
	// unsubscribe only their own; the tickers pushed are live frames from each stream
	t.Run("streams", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		cfg, err := ex.GetStandardConfig()
		require.NoError(t, err, "GetStandardConfig must not error")
		cfg.WebsocketResponseMaxLimit = time.Minute
		cfg.Features = &config.FeaturesConfig{Enabled: config.FeaturesEnabledConfig{Websocket: true}}
		require.NoError(t, ex.Setup(cfg), "Setup must not error")
		ex.Name = t.Name()
		withMockCredentials(ex).Websocket.SetCanUseAuthenticatedEndpoints(true)
		// Spot subscribes only to the channels configured; the other connections subscribe to their pairs' defaults
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}}
		pairs := map[asset.Item]currency.Pair{
			asset.Spot:                currency.NewPair(currency.ETH, currency.USDT),
			asset.USDTMarginedFutures: currency.NewBTCUSDT(),
			asset.USDCMarginedFutures: currency.NewPair(currency.BTC, currency.PERP),
			asset.CoinMarginedFutures: currency.NewBTCUSD(),
			asset.Options:             fixtureOptionPair,
		}
		for a, p := range pairs {
			require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{p}, false), "StorePairs must not error for %s available pairs", a)
			require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{p}, true), "StorePairs must not error for %s enabled pairs", a)
		}
		pushes := make(map[string][]byte)
		for _, frame := range fixtureFrames(t, "testdata/wsSetupTickers.jsonl") {
			var push WebsocketTickerUpdate
			require.NoError(t, json.Unmarshal(frame, &push), "Unmarshal must not error")
			pushes[push.Topic] = frame
		}
		for topic, path := range map[string]string{
			"position": "testdata/wsPrivatePosition.jsonl", "execution": "testdata/wsPrivateExecution.jsonl",
			"order": "testdata/wsPrivateOrder.jsonl", "wallet": "testdata/wsPrivateWallet.jsonl",
		} {
			pushes[topic] = fixtureFrames(t, path)[0]
		}
		var held sync.Map // The topics that each connection subscribed to
		logins := new(tradeStreamMock)
		first := make(chan []string, 1) // The topics first subscribed to
		server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, msg []byte, c *gws.Conn) error {
			if operation, err := jsonparser.GetString(msg, "op"); err != nil || operation == authOperation {
				return logins.handle(t, msg, c)
			}
			var req SubscriptionRequest
			if err := json.Unmarshal(msg, &req); err != nil {
				return err
			}
			if req.Operation != subscribeOperation && req.Operation != unsubscribeOperation {
				return nil
			}
			select {
			case first <- req.Arguments:
			default:
			}
			reply := &SubscriptionResponse{Success: true, ConnectionID: "d9avrat34tmf5pih98i0-gsmne", RequestID: req.RequestID, Operation: req.Operation}
			if slices.Contains(req.Arguments, "tickers.BTC-24SEP27-170000-P-USDT") {
				// The option stream answers with the topics it applied rather than the request ID
				reply = &SubscriptionResponse{Success: true, ConnectionID: "aa01fbfffe80af37-00000001-000b37b9-7147f432704fd28c-00e1c172", Type: commandResponseType, Data: SubscriptionTopics{FailTopics: []string{}, SuccessTopics: req.Arguments}}
			}
			if slices.Contains(req.Arguments, "wallet") {
				reply.Success = logins.private == c // Only a connection that has logged in gets the account's topics
			}
			for _, topic := range req.Arguments {
				if req.Operation == subscribeOperation {
					held.Store([2]any{c, topic}, topic)
					continue
				}
				_, ok := held.LoadAndDelete([2]any{c, topic})
				assert.Truef(t, ok, "an unsubscribe request should name a topic that its connection subscribed to, not %q", topic)
			}
			if err := c.WriteJSON(reply); err != nil {
				return err
			}
			for _, topic := range req.Arguments {
				if push, ok := pushes[topic]; ok && req.Operation == subscribeOperation {
					if err := c.WriteMessage(gws.TextMessage, push); err != nil {
						return err
					}
				}
			}
			return nil
		}))
		server.Start()
		require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(server.URL, "http")), "SetAllConnectionURLs must not error")
		t.Cleanup(func() { stopWebsocket(t, ex) })
		require.NoError(t, ex.Websocket.Connect(context.WithoutCancel(t.Context())), "Connect must not error")
		require.Len(t, first, 1, "Connect must subscribe to topics")
		assert.Equal(t, []string{"position", "execution", "order", "wallet"}, <-first, "Connect should subscribe to the account's topics before any public ones")

		subscribed := func() map[asset.Item][]string {
			topics := make(map[asset.Item][]string)
			for _, s := range ex.Websocket.GetSubscriptions() {
				topics[s.Asset] = append(topics[s.Asset], s.QualifiedChannel)
			}
			for _, channels := range topics {
				slices.Sort(channels)
			}
			return topics
		}
		expTopics := map[asset.Item][]string{
			asset.All:                 {"execution", "order", "position", "wallet"},
			asset.Spot:                {"tickers.ETHUSDT"},
			asset.USDTMarginedFutures: {"orderbook.50.BTCUSDT", "publicTrade.BTCUSDT", "tickers.BTCUSDT"},
			asset.USDCMarginedFutures: {"orderbook.50.BTCPERP", "publicTrade.BTCPERP", "tickers.BTCPERP"},
			asset.CoinMarginedFutures: {"orderbook.50.BTCUSD", "publicTrade.BTCUSD", "tickers.BTCUSD"},
			// An option trade topic covers every contract of its base coin
			asset.Options: {"orderbook.25.BTC-24SEP27-170000-P-USDT", "publicTrade.BTC", "tickers.BTC-24SEP27-170000-P-USDT"},
		}
		assert.Equal(t, expTopics, subscribed(), "each connection should subscribe to its asset's topics")

		got := make(map[asset.Item]ticker.Price, len(pairs))
		account := make(map[string]int) // How many of each of the account's updates are relayed
		timeout := time.After(time.Minute)
		for len(got) < len(pairs) || len(account) < 4 {
			select {
			case payload := <-ex.Websocket.DataHandler.C:
				switch data := payload.Data.(type) {
				case *ticker.Price:
					assert.NotContains(t, got, data.AssetType, "each stream should relay its ticker once")
					got[data.AssetType] = ticker.Price{Pair: data.Pair, AssetType: data.AssetType, Last: data.Last, MarkPrice: data.MarkPrice}
				case []futures.Position, []fill.Data, []order.Detail, accounts.SubAccounts:
					account[fmt.Sprintf("%T", data)] += reflect.ValueOf(data).Len()
				case error:
					require.NoError(t, data, "the streams must not relay errors")
				}
			case <-timeout:
				require.FailNow(t, "every stream's ticker and the account's position, fill, order and balances must be relayed within a minute")
			}
		}
		// Spot tickers carry no mark price, and the option has not traded
		expTickers := map[asset.Item]ticker.Price{
			asset.Spot:                {Pair: currency.NewPair(currency.ETH, currency.USDT), AssetType: asset.Spot, Last: 2511.64},
			asset.USDTMarginedFutures: {Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Last: 83596.8, MarkPrice: 83589.82},
			asset.USDCMarginedFutures: {Pair: currency.NewPair(currency.BTC, currency.PERP), AssetType: asset.USDCMarginedFutures, Last: 83480.6, MarkPrice: 83490.11},
			asset.CoinMarginedFutures: {Pair: currency.NewBTCUSD(), AssetType: asset.CoinMarginedFutures, Last: 83474.9, MarkPrice: 83476.81},
			asset.Options:             {Pair: fixtureOptionPair, AssetType: asset.Options, MarkPrice: 83345.2503722},
		}
		assert.Equal(t, expTickers, got, "each connection should handle its stream's tickers as its own asset")
		assert.Equal(t, map[string]int{"[]futures.Position": 1, "[]fill.Data": 1, "[]order.Detail": 1, "accounts.SubAccounts": 1}, account, "the account's connection should relay its position, fill, order and balances")

		for _, a := range []asset.Item{asset.CoinMarginedFutures, asset.Options} {
			require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, nil, true), "StorePairs must not error for no enabled %s pairs", a)
			delete(expTopics, a)
		}
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error")
		assert.Equal(t, expTopics, subscribed(), "FlushChannels should unsubscribe from the topics of pairs no longer enabled")

		// USDT and USDC margined futures share the linear stream, so each must unsubscribe through its own connection
		for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.USDCMarginedFutures} {
			conn, err := ex.Websocket.GetConnection(a)
			require.NoErrorf(t, err, "GetConnection must not error for %s", a)
			subs := slices.DeleteFunc(ex.Websocket.GetSubscriptions(), func(s *subscription.Subscription) bool { return s.Asset != a })
			require.NoErrorf(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, subs), "UnsubscribeChannels must not error for %s", a)
		}
		delete(expTopics, asset.USDTMarginedFutures)
		delete(expTopics, asset.USDCMarginedFutures)
		assert.Equal(t, expTopics, subscribed(), "UnsubscribeChannels should unsubscribe only the topics of the connection's asset")

		conn, err := ex.Websocket.GetConnection(InboundPrivateConnection)
		require.NoError(t, err, "GetConnection must not error for the account's connection")
		subs := make(subscription.List, 0, len(expTopics[asset.All]))
		for _, channel := range expTopics[asset.All] {
			subs = append(subs, &subscription.Subscription{Asset: asset.All, Channel: channel})
		}
		require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, subs), "UnsubscribeChannels must not error for the account's topics")
		delete(expTopics, asset.All)
		assert.Equal(t, expTopics, subscribed(), "UnsubscribeChannels should unsubscribe the account's topics")
		var left []string
		held.Range(func(_, topic any) bool { left = append(left, fmt.Sprint(topic)); return true })
		assert.Equal(t, expTopics[asset.Spot], left, "the server should hold only the spot topic once the others are unsubscribed")
		assert.Empty(t, relayed(ex), "the streams should relay each update once")
	})
}

// marketErrorReply is the envelope Bybit answers a request it refuses with
const marketErrorReply = `{"retCode":10001,"retMsg":"params error","result":{},"retExtInfo":{},"time":1760000000000}`

// noCandlesReply is Bybit's answer to a request for the candles of a period it has none for
const noCandlesReply = `{"retCode":0,"retMsg":"OK","result":{"category":"spot","symbol":"BTCUSDT","list":[]},"retExtInfo":{},"time":1798877278116}`

// btcOptionBaseCoinsReply is Bybit's reply listing the base coins of crypto options, trimmed to BTC
const btcOptionBaseCoinsReply = `{"retCode":0,"retMsg":"success","result":{"list":[{"baseCoin":"BTC","quoteCoin":"USDT","settleCoin":"USDT","optionShowName":"BTC-Options","optionOnlineTime":1739952000000,"hasSymbol":1,"underlyingType":0}]},"retExtInfo":{},"time":1791899082770}`

// btcETHOptionBaseCoinsReply is Bybit's reply listing BTC and ETH as the base coins of crypto options
const btcETHOptionBaseCoinsReply = `{"retCode":0,"retMsg":"success","result":{"list":[{"baseCoin":"BTC","hasSymbol":1,"underlyingType":0},{"baseCoin":"ETH","hasSymbol":1,"underlyingType":0}]},"retExtInfo":{},"time":1760000000000}`

// marketReplyInstance returns an exchange of its own, named for the test, whose REST requests are each answered once,
// with the reply keyed by their path and query; any other request fails the test
func marketReplyInstance(t *testing.T, replies map[string]string) *Exchange {
	t.Helper()
	var asked sync.Map
	return newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		request := r.URL.Path + "?" + r.URL.RawQuery
		reply, ok := replies[request]
		if _, again := asked.LoadOrStore(request, true); !assert.Truef(t, ok && !again, "%s should be a request the test expects, once", request) {
			reply = marketErrorReply
		}
		_, err := fmt.Fprint(w, reply)
		assert.NoError(t, err, "writing the reply should not error")
	})
}

// newInstrumentPagingTestExchange returns an exchange whose server answers the first request for each base coin and
// cursor in pages with that page, provided the rest of its query is query, and lists BTC and ETH as the option base
// coins once, when pages are keyed by base coin. Any other request is refused, and it or a page never asked for fails
// the test, so a listing that stops short, pages on past its last page or asks for other instruments fails rather than
// asking forever
func newInstrumentPagingTestExchange(t *testing.T, query string, pages map[string]map[string]string) *Exchange {
	t.Helper()
	listing, err := url.ParseQuery(query)
	require.NoError(t, err, "ParseQuery must not error")
	byBaseCoin := pages[""] == nil
	var (
		mu             sync.Mutex
		baseCoinsAsked bool
		asked          = make(map[string]bool)
	)
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		if byBaseCoin {
			assert.True(t, baseCoinsAsked, "the option base coins should be asked for")
		}
		for baseCoin, cursors := range pages {
			for cursor := range cursors {
				assert.Truef(t, asked[baseCoin+"/"+cursor], "page %q of base coin %q should be asked for", cursor, baseCoin)
			}
		}
	})
	ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		reply := marketErrorReply
		if r.URL.Path == "/v5/market/option-base-coins" {
			mu.Lock()
			again := baseCoinsAsked
			baseCoinsAsked = true
			mu.Unlock()
			if assert.Equal(t, http.MethodGet+" underlyingType=0", r.Method+" "+r.URL.RawQuery, "the request should be for the base coins of crypto options") &&
				assert.True(t, byBaseCoin && !again, "the option base coins should be asked for once, by a listing by base coin") {
				reply = btcETHOptionBaseCoinsReply
			}
		} else {
			q := r.URL.Query()
			baseCoin, cursor := q.Get("baseCoin"), q.Get("cursor")
			exp := maps.Clone(listing)
			if baseCoin != "" {
				exp.Set("baseCoin", baseCoin)
			}
			if cursor != "" {
				exp.Set("cursor", cursor)
			}
			mu.Lock()
			again := asked[baseCoin+"/"+cursor]
			asked[baseCoin+"/"+cursor] = true
			mu.Unlock()
			page, ok := pages[baseCoin][cursor]
			if assert.Equal(t, http.MethodGet+" /v5/market/instruments-info?"+exp.Encode(), r.Method+" "+r.URL.Path+"?"+q.Encode(), "the request should be for the listing's instruments") &&
				assert.Truef(t, ok && !again, "page %q of base coin %q should be a page of the listing, asked for once", cursor, baseCoin) {
				reply = page
			}
		}
		_, err := fmt.Fprint(w, reply)
		assert.NoError(t, err, "writing the reply should not error")
	})
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	return ex
}

func instrumentsPage(category, nextPageCursor string, instruments ...string) string {
	return `{"retCode":0,"retMsg":"OK","result":{"category":"` + category + `","list":[` + strings.Join(instruments, ",") + `],"nextPageCursor":"` + nextPageCursor + `"},"retExtInfo":{},"time":1760000000000}`
}

func tradingInstrument(symbol, baseCoin, quoteCoin, tickSize string) string {
	return `{"symbol":"` + symbol + `","status":"Trading","baseCoin":"` + baseCoin + `","quoteCoin":"` + quoteCoin + `","priceFilter":{"tickSize":"` + tickSize + `"}}`
}

// Instrument cursors in the escaped forms Bybit sends: symbol bounds for linear and inverse listings, and offsets for
// options, the same for every base coin
const (
	symbolsCursor1 = "first%3DBTCUSDT%26last%3DETHUSDT"
	symbolsCursor2 = "first%3DBTCPERP%26last%3DBTCPERP"
	offsetsCursor1 = "0%2C1000"
	offsetsCursor2 = "1000%2C2000"
)

// instrumentListingEnds holds listings of the instruments of each asset Bybit lists a page at a time, ending at a page
// without a cursor, a page repeating the cursor it was asked with or a page without instruments, whatever cursor the
// latter holds, with the pairs listed up to there and their price steps. Pages are keyed by base coin, which only
// options are listed by, and cursor. A linear listing ending without a cursor holds a page of the other quote's
// instruments only, first for USDT and in the middle for USDC, a repeating page holds two instruments, the inverse one
// repeating its second cursor, ETH options page with BTC's cursors, and one BTC listing holds no instruments, so a
// listing that stops at a page adding none of its pairs, cuts a page short, checks only its first cursor for a repeat,
// mixes up base coins or stops at a base coin without instruments shows. Spot is left out, as Bybit lists it in one
// page
var instrumentListingEnds = []struct {
	name      string
	asset     asset.Item
	category  string
	pages     map[string]map[string]string
	pairs     currency.Pairs
	tickSizes []float64
	// otherQuotePair matches the other quote's instrument, which loads no limits even when the pair is available
	otherQuotePair currency.Pair
}{
	{
		name: "a page without a cursor", asset: asset.CoinMarginedFutures, category: "inverse",
		pages: map[string]map[string]string{"": {
			"":             instrumentsPage("inverse", symbolsCursor1, tradingInstrument("BTCUSD", "BTC", "USD", "0.5")),
			symbolsCursor1: instrumentsPage("inverse", symbolsCursor2, tradingInstrument("ETHUSD", "ETH", "USD", "0.05")),
			symbolsCursor2: instrumentsPage("inverse", "", tradingInstrument("SOLUSD", "SOL", "USD", "0.005")),
		}},
		pairs:     currency.Pairs{currency.NewPairWithDelimiter("BTC", "USD", "_"), currency.NewPairWithDelimiter("ETH", "USD", "_"), currency.NewPairWithDelimiter("SOL", "USD", "_")},
		tickSizes: []float64{0.5, 0.05, 0.005},
	},
	{
		name: "a page repeating its cursor", asset: asset.CoinMarginedFutures, category: "inverse",
		pages: map[string]map[string]string{"": {
			"":             instrumentsPage("inverse", symbolsCursor1, tradingInstrument("BTCUSD", "BTC", "USD", "0.5")),
			symbolsCursor1: instrumentsPage("inverse", symbolsCursor2, tradingInstrument("ETHUSD", "ETH", "USD", "0.05")),
			symbolsCursor2: instrumentsPage("inverse", symbolsCursor2, tradingInstrument("SOLUSD", "SOL", "USD", "0.005"), tradingInstrument("XRPUSD", "XRP", "USD", "0.0001")),
		}},
		pairs:     currency.Pairs{currency.NewPairWithDelimiter("BTC", "USD", "_"), currency.NewPairWithDelimiter("ETH", "USD", "_"), currency.NewPairWithDelimiter("SOL", "USD", "_"), currency.NewPairWithDelimiter("XRP", "USD", "_")},
		tickSizes: []float64{0.5, 0.05, 0.005, 0.0001},
	},
	{
		name: "a page without instruments", asset: asset.CoinMarginedFutures, category: "inverse",
		pages: map[string]map[string]string{"": {
			"":             instrumentsPage("inverse", symbolsCursor1, tradingInstrument("BTCUSD", "BTC", "USD", "0.5")),
			symbolsCursor1: instrumentsPage("inverse", symbolsCursor2),
		}},
		pairs:     currency.Pairs{currency.NewPairWithDelimiter("BTC", "USD", "_")},
		tickSizes: []float64{0.5},
	},
	{
		name: "a page without a cursor", asset: asset.USDCMarginedFutures, category: "linear",
		pages: map[string]map[string]string{"": {
			"":             instrumentsPage("linear", symbolsCursor1, tradingInstrument("BTCPERP", "BTC", "USDC", "0.5"), tradingInstrument("ETHPERP", "ETH", "USDC", "0.05")),
			symbolsCursor1: instrumentsPage("linear", symbolsCursor2, tradingInstrument("BTCUSDT", "BTC", "USDT", "0.1")),
			symbolsCursor2: instrumentsPage("linear", "", tradingInstrument("SOLPERP", "SOL", "USDC", "0.005")),
		}},
		pairs:          currency.Pairs{currency.NewPairWithDelimiter("BTC", "PERP", "-"), currency.NewPairWithDelimiter("ETH", "PERP", "-"), currency.NewPairWithDelimiter("SOL", "PERP", "-")},
		tickSizes:      []float64{0.5, 0.05, 0.005},
		otherQuotePair: currency.NewPairWithDelimiter("BTC", "USDT", "-"),
	},
	{
		name: "a page repeating its cursor", asset: asset.USDCMarginedFutures, category: "linear",
		pages: map[string]map[string]string{"": {
			"":             instrumentsPage("linear", symbolsCursor1, tradingInstrument("BTCPERP", "BTC", "USDC", "0.5")),
			symbolsCursor1: instrumentsPage("linear", symbolsCursor1, tradingInstrument("ETHPERP", "ETH", "USDC", "0.05"), tradingInstrument("SOLPERP", "SOL", "USDC", "0.005")),
		}},
		pairs:     currency.Pairs{currency.NewPairWithDelimiter("BTC", "PERP", "-"), currency.NewPairWithDelimiter("ETH", "PERP", "-"), currency.NewPairWithDelimiter("SOL", "PERP", "-")},
		tickSizes: []float64{0.5, 0.05, 0.005},
	},
	{
		name: "a page without instruments", asset: asset.USDCMarginedFutures, category: "linear",
		pages: map[string]map[string]string{"": {
			"":             instrumentsPage("linear", symbolsCursor1, tradingInstrument("BTCPERP", "BTC", "USDC", "0.5")),
			symbolsCursor1: instrumentsPage("linear", symbolsCursor2),
		}},
		pairs:     currency.Pairs{currency.NewPairWithDelimiter("BTC", "PERP", "-")},
		tickSizes: []float64{0.5},
	},
	{
		name: "a page without a cursor", asset: asset.USDTMarginedFutures, category: "linear",
		pages: map[string]map[string]string{"": {
			"":             instrumentsPage("linear", symbolsCursor1, tradingInstrument("BTCPERP", "BTC", "USDC", "0.5")),
			symbolsCursor1: instrumentsPage("linear", symbolsCursor2, tradingInstrument("BTCUSDT", "BTC", "USDT", "0.1"), tradingInstrument("ETHUSDT", "ETH", "USDT", "0.01")),
			symbolsCursor2: instrumentsPage("linear", "", tradingInstrument("SOLUSDT", "SOL", "USDT", "0.001")),
		}},
		pairs:          currency.Pairs{currency.NewPairWithDelimiter("BTC", "USDT", "_"), currency.NewPairWithDelimiter("ETH", "USDT", "_"), currency.NewPairWithDelimiter("SOL", "USDT", "_")},
		tickSizes:      []float64{0.1, 0.01, 0.001},
		otherQuotePair: currency.NewPairWithDelimiter("BTC", "PERP", "_"),
	},
	{
		name: "a page repeating its cursor", asset: asset.USDTMarginedFutures, category: "linear",
		pages: map[string]map[string]string{"": {
			"":             instrumentsPage("linear", symbolsCursor1, tradingInstrument("BTCUSDT", "BTC", "USDT", "0.1")),
			symbolsCursor1: instrumentsPage("linear", symbolsCursor1, tradingInstrument("ETHUSDT", "ETH", "USDT", "0.01"), tradingInstrument("SOLUSDT", "SOL", "USDT", "0.001")),
		}},
		pairs:     currency.Pairs{currency.NewPairWithDelimiter("BTC", "USDT", "_"), currency.NewPairWithDelimiter("ETH", "USDT", "_"), currency.NewPairWithDelimiter("SOL", "USDT", "_")},
		tickSizes: []float64{0.1, 0.01, 0.001},
	},
	{
		name: "a page without instruments", asset: asset.USDTMarginedFutures, category: "linear",
		pages: map[string]map[string]string{"": {
			"":             instrumentsPage("linear", symbolsCursor1, tradingInstrument("BTCUSDT", "BTC", "USDT", "0.1")),
			symbolsCursor1: instrumentsPage("linear", symbolsCursor2),
		}},
		pairs:     currency.Pairs{currency.NewPairWithDelimiter("BTC", "USDT", "_")},
		tickSizes: []float64{0.1},
	},
	{
		name: "a page without a cursor", asset: asset.Options, category: "option",
		pages: map[string]map[string]string{
			"BTC": {
				"":             instrumentsPage("option", offsetsCursor1, tradingInstrument("BTC-14MAR26-95000-C", "BTC", "USDC", "5")),
				offsetsCursor1: instrumentsPage("option", offsetsCursor2, tradingInstrument("BTC-14MAR26-90000-P", "BTC", "USDC", "2"), tradingInstrument("BTC-24SEP27-170000-C-USDT", "BTC", "USDT", "10")),
				offsetsCursor2: instrumentsPage("option", "", tradingInstrument("BTC-14MAR26-85000-C", "BTC", "USDC", "1")),
			},
			"ETH": {
				"":             instrumentsPage("option", offsetsCursor1, tradingInstrument("ETH-14MAR26-3000-C", "ETH", "USDC", "0.1")),
				offsetsCursor1: instrumentsPage("option", "", tradingInstrument("ETH-14MAR26-2800-P", "ETH", "USDC", "0.05")),
			},
		},
		pairs:     currency.Pairs{currency.NewPairWithDelimiter("BTC", "14MAR26-95000-C", "-"), currency.NewPairWithDelimiter("BTC", "14MAR26-90000-P", "-"), currency.NewPairWithDelimiter("BTC", "24SEP27-170000-C-USDT", "-"), currency.NewPairWithDelimiter("BTC", "14MAR26-85000-C", "-"), currency.NewPairWithDelimiter("ETH", "14MAR26-3000-C", "-"), currency.NewPairWithDelimiter("ETH", "14MAR26-2800-P", "-")},
		tickSizes: []float64{5, 2, 10, 1, 0.1, 0.05},
	},
	{
		name: "a page repeating its cursor", asset: asset.Options, category: "option",
		pages: map[string]map[string]string{
			"BTC": {
				"":             instrumentsPage("option", offsetsCursor1, tradingInstrument("BTC-14MAR26-95000-C", "BTC", "USDC", "5")),
				offsetsCursor1: instrumentsPage("option", offsetsCursor1, tradingInstrument("BTC-14MAR26-90000-P", "BTC", "USDC", "2"), tradingInstrument("BTC-14MAR26-85000-C", "BTC", "USDC", "1")),
			},
			"ETH": {
				"":             instrumentsPage("option", offsetsCursor1, tradingInstrument("ETH-14MAR26-3000-C", "ETH", "USDC", "0.1")),
				offsetsCursor1: instrumentsPage("option", "", tradingInstrument("ETH-14MAR26-2800-P", "ETH", "USDC", "0.05")),
			},
		},
		pairs:     currency.Pairs{currency.NewPairWithDelimiter("BTC", "14MAR26-95000-C", "-"), currency.NewPairWithDelimiter("BTC", "14MAR26-90000-P", "-"), currency.NewPairWithDelimiter("BTC", "14MAR26-85000-C", "-"), currency.NewPairWithDelimiter("ETH", "14MAR26-3000-C", "-"), currency.NewPairWithDelimiter("ETH", "14MAR26-2800-P", "-")},
		tickSizes: []float64{5, 2, 1, 0.1, 0.05},
	},
	{
		name: "a page without instruments", asset: asset.Options, category: "option",
		pages: map[string]map[string]string{
			"BTC": {
				"":             instrumentsPage("option", offsetsCursor1, tradingInstrument("BTC-14MAR26-95000-C", "BTC", "USDC", "5")),
				offsetsCursor1: instrumentsPage("option", offsetsCursor2),
			},
			"ETH": {
				"":             instrumentsPage("option", offsetsCursor1, tradingInstrument("ETH-14MAR26-3000-C", "ETH", "USDC", "0.1")),
				offsetsCursor1: instrumentsPage("option", "", tradingInstrument("ETH-14MAR26-2800-P", "ETH", "USDC", "0.05")),
			},
		},
		pairs:     currency.Pairs{currency.NewPairWithDelimiter("BTC", "14MAR26-95000-C", "-"), currency.NewPairWithDelimiter("ETH", "14MAR26-3000-C", "-"), currency.NewPairWithDelimiter("ETH", "14MAR26-2800-P", "-")},
		tickSizes: []float64{5, 0.1, 0.05},
	},
	{
		name: "a first page without instruments", asset: asset.Options, category: "option",
		pages: map[string]map[string]string{
			"BTC": {"": instrumentsPage("option", offsetsCursor1)},
			"ETH": {
				"":             instrumentsPage("option", offsetsCursor1, tradingInstrument("ETH-14MAR26-3000-C", "ETH", "USDC", "0.1")),
				offsetsCursor1: instrumentsPage("option", "", tradingInstrument("ETH-14MAR26-2800-P", "ETH", "USDC", "0.05")),
			},
		},
		pairs:     currency.Pairs{currency.NewPairWithDelimiter("ETH", "14MAR26-3000-C", "-"), currency.NewPairWithDelimiter("ETH", "14MAR26-2800-P", "-")},
		tickSizes: []float64{0.1, 0.05},
	},
}

func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()
	_, err := e.FetchTradablePairs(t.Context(), asset.Futures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "FetchTradablePairs must reject an asset Bybit does not trade")

	for _, tc := range []struct {
		asset asset.Item
		exp   currency.Pairs
	}{
		{asset: asset.Spot, exp: currency.Pairs{currency.NewPairWithDelimiter("BTC", "USDT", "_"), currency.NewPairWithDelimiter("ETH", "USDT", "_")}},
		// Linear instruments come in two pages; the USDT settled ones include a dated contract, whose quote holds its expiry
		{asset: asset.USDTMarginedFutures, exp: currency.Pairs{currency.NewPairWithDelimiter("BTC", "USDT", "_"), currency.NewPairWithDelimiter("10000LADYS", "USDT", "_"), currency.NewPairWithDelimiter("BTC", "USDT-25DEC26", "_")}},
		{asset: asset.USDCMarginedFutures, exp: currency.Pairs{currency.NewPairWithDelimiter("BTC", "PERP", "-"), currency.NewPairWithDelimiter("ETH", "PERP", "-")}},
		{asset: asset.CoinMarginedFutures, exp: currency.Pairs{currency.NewPairWithDelimiter("ADA", "USD", "_"), currency.NewPairWithDelimiter("BTC", "USD", "_"), currency.NewPairWithDelimiter("BTC", "USDH26", "_")}},
		// Options are listed by base coin, of the base coins Bybit reports having symbols, and BTC options come in two pages
		{asset: asset.Options, exp: currency.Pairs{currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"), currency.NewPairWithDelimiter("BTC", "26NOV24-90000-P", "-"), currency.NewPairWithDelimiter("ETH", "26SEP25-14000-P", "-"), currency.NewPairWithDelimiter("SOL", "27DEC24-440-P", "-")}},
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			pairs, err := e.FetchTradablePairs(t.Context(), tc.asset)
			require.NoError(t, err, "FetchTradablePairs must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, pairs, "FetchTradablePairs should return the asset's trading instruments")
				return
			}
			assert.NotEmpty(t, pairs, "FetchTradablePairs should return the asset's pairs")
		})
	}

	// Neither an asset without a pair format nor one Bybit lists no instruments for makes a request
	ex := marketReplyInstance(t, nil)
	ps, err := ex.CurrencyPairs.Get(asset.Spot)
	require.NoError(t, err, "Get must not error")
	ps.ConfigFormat = nil
	require.NoError(t, ex.CurrencyPairs.Store(asset.Spot, ps), "Store must not error")
	_, err = ex.FetchTradablePairs(t.Context(), asset.Spot)
	require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "FetchTradablePairs must report an asset without a pair format")
	require.NoError(t, ex.CurrencyPairs.Store(asset.Margin, &currency.PairStore{AssetEnabled: true, RequestFormat: &currency.PairFormat{Uppercase: true}, ConfigFormat: &currency.PairFormat{Uppercase: true, Delimiter: "_"}}), "Store must not error")
	_, err = ex.FetchTradablePairs(t.Context(), asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "FetchTradablePairs must reject an asset Bybit lists no instruments for")

	for _, tc := range []struct {
		name    string
		asset   asset.Item
		replies map[string]string
		err     error
	}{
		{name: "instruments refused", asset: asset.Spot, replies: map[string]string{"/v5/market/instruments-info?category=spot&limit=1000&status=Trading": marketErrorReply}, err: errAPIResponse},
		{name: "option base coins refused", asset: asset.Options, replies: map[string]string{"/v5/market/option-base-coins?underlyingType=0": marketErrorReply}, err: errAPIResponse},
		{
			name: "option instruments refused", asset: asset.Options, err: errAPIResponse,
			replies: map[string]string{"/v5/market/option-base-coins?underlyingType=0": btcOptionBaseCoinsReply, "/v5/market/instruments-info?baseCoin=BTC&category=option&limit=1000&status=Trading": marketErrorReply},
		},
		{
			name: "instrument without a symbol", asset: asset.Spot, err: currency.ErrCreatingPair,
			replies: map[string]string{"/v5/market/instruments-info?category=spot&limit=1000&status=Trading": `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[{"symbol":"","baseCoin":"","quoteCoin":"USDT","status":"Trading"}]},"retExtInfo":{},"time":1791897731347}`},
		},
		{
			name: "instrument whose symbol is shorter than its base coin", asset: asset.Spot, err: currency.ErrCreatingPair,
			replies: map[string]string{"/v5/market/instruments-info?category=spot&limit=1000&status=Trading": `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[{"symbol":"BT","baseCoin":"BTC","quoteCoin":"USDT","status":"Trading"}]},"retExtInfo":{},"time":1791897731347}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := marketReplyInstance(t, tc.replies).FetchTradablePairs(t.Context(), tc.asset)
			assert.ErrorIs(t, err, tc.err, "FetchTradablePairs should return the error")
		})
	}

	for _, tc := range instrumentListingEnds {
		t.Run(tc.asset.String()+" "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newInstrumentPagingTestExchange(t, "category="+tc.category+"&limit=1000&status=Trading", tc.pages)
			pairs, err := ex.FetchTradablePairs(t.Context(), tc.asset)
			require.NoError(t, err, "FetchTradablePairs must stop at the last page")
			assert.Equal(t, tc.pairs, pairs, "FetchTradablePairs should return the pairs of each page up to the last")
		})
	}
}

func TestFetchTradablePairsFiltersNonTradingOptions(t *testing.T) {
	t.Parallel()

	tradingPair := currency.NewPairWithDelimiter("BTC", "14MAR26-95000-C", "-")
	settlingPair := currency.NewPairWithDelimiter("BTC", "14MAR26-90000-C", "-")
	preLaunchPair := currency.NewPairWithDelimiter("BTC", "14MAR26-85000-C", "-")
	tradingInstrument := newOptionInstrumentInfo("BTC14MAR26-95000-C", tradingStatus)
	settlingInstrument := newOptionInstrumentInfo("BTC14MAR26-90000-C", "Settling")
	preLaunchInstrument := newOptionInstrumentInfo("BTC14MAR26-85000-C", "PreLaunch")

	var queries []url.Values
	ex := newInstrumentInfoTestExchange(t, "BybitOptionsFetchTradablePairsTest", cOption, map[string][]InstrumentInfo{
		"BTC": {tradingInstrument, settlingInstrument, preLaunchInstrument},
	}, &queries)

	pairs, err := ex.FetchTradablePairs(t.Context(), asset.Options)
	require.NoError(t, err, "FetchTradablePairs must not error")
	assert.Equal(t, currency.Pairs{tradingPair}, pairs, "FetchTradablePairs should only include trading option pairs")

	require.NoError(t, ex.UpdatePairs(pairs, asset.Options, false), "UpdatePairs must not error for available option pairs")
	available, err := ex.GetAvailablePairs(asset.Options)
	require.NoError(t, err, "GetAvailablePairs must not error")
	assert.Equal(t, currency.Pairs{tradingPair}, available, "Available option pairs should only include trading instruments")

	enabled, err := ex.GetEnabledPairs(asset.Options)
	require.NoError(t, err, "GetEnabledPairs must not error")
	assert.Equal(t, currency.Pairs{tradingPair}, enabled, "Enabled option pairs should only include trading instruments")

	err = ex.CurrencyPairs.EnablePair(asset.Options, settlingPair)
	require.ErrorIs(t, err, currency.ErrPairNotFound, "EnablePair must error for a settling option pair")

	err = ex.CurrencyPairs.EnablePair(asset.Options, preLaunchPair)
	require.ErrorIs(t, err, currency.ErrPairNotFound, "EnablePair must error for a pre-launch option pair")

	assertOptionsInstrumentQueries(t, queries, "FetchTradablePairs", "BTC")
}

func TestOptionBaseCoins(t *testing.T) {
	t.Parallel()
	// Only crypto underlyings are asked for; stock, commodity, forex and oil options need TradFi agreements
	_, err := marketReplyInstance(t, map[string]string{"/v5/market/option-base-coins?underlyingType=0": marketErrorReply}).optionBaseCoins(t.Context())
	require.ErrorIs(t, err, errAPIResponse, "optionBaseCoins must return the error of a refused request")

	coins, err := e.optionBaseCoins(t.Context())
	require.NoError(t, err, "optionBaseCoins must not error")
	if mockTests && !e.HTTPRecording {
		// XAUT is recorded with no option contracts listed yet
		assert.Equal(t, []currency.Code{currency.BTC, currency.ETH, currency.SOL}, coins, "optionBaseCoins should return the base coins that have option contracts")
		return
	}
	assert.Contains(t, coins, currency.BTC, "optionBaseCoins should return BTC, which Bybit lists options of")
}

func TestUpdateTradablePairs(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
	for _, tc := range []struct {
		asset              asset.Item
		available, enabled currency.Pairs
	}{
		{asset: asset.Spot, available: currency.Pairs{currency.NewPairWithDelimiter("BTC", "USDT", "_"), currency.NewPairWithDelimiter("ETH", "USDT", "_")}, enabled: currency.Pairs{currency.NewPairWithDelimiter("BTC", "USDT", "_")}},
		{asset: asset.USDTMarginedFutures, available: currency.Pairs{currency.NewPairWithDelimiter("BTC", "USDT", "_"), currency.NewPairWithDelimiter("10000LADYS", "USDT", "_"), currency.NewPairWithDelimiter("BTC", "USDT-25DEC26", "_")}, enabled: currency.Pairs{currency.NewPairWithDelimiter("BTC", "USDT", "_"), currency.NewPairWithDelimiter("10000LADYS", "USDT", "_")}},
		{asset: asset.USDCMarginedFutures, available: currency.Pairs{currency.NewPairWithDelimiter("BTC", "PERP", "-"), currency.NewPairWithDelimiter("ETH", "PERP", "-")}, enabled: currency.Pairs{currency.NewPairWithDelimiter("BTC", "PERP", "-"), currency.NewPairWithDelimiter("ETH", "PERP", "-")}},
		{asset: asset.CoinMarginedFutures, available: currency.Pairs{currency.NewPairWithDelimiter("ADA", "USD", "_"), currency.NewPairWithDelimiter("BTC", "USD", "_"), currency.NewPairWithDelimiter("BTC", "USDH26", "_")}, enabled: currency.Pairs{currency.NewPairWithDelimiter("BTC", "USD", "_"), currency.NewPairWithDelimiter("ADA", "USD", "_")}},
		// The configured SOL option is no longer listed, so it is disabled
		{asset: asset.Options, available: currency.Pairs{currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"), currency.NewPairWithDelimiter("BTC", "26NOV24-90000-P", "-"), currency.NewPairWithDelimiter("ETH", "26SEP25-14000-P", "-"), currency.NewPairWithDelimiter("SOL", "27DEC24-440-P", "-")}, enabled: currency.Pairs{currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-")}},
	} {
		available, err := ex.GetAvailablePairs(tc.asset)
		require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", tc.asset)
		enabled, err := ex.GetEnabledPairs(tc.asset)
		require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", tc.asset)
		if mockTests && !ex.HTTPRecording {
			assert.Equalf(t, tc.available, available, "UpdateTradablePairs should store the %s pairs Bybit lists", tc.asset)
			assert.Equalf(t, tc.enabled, enabled, "UpdateTradablePairs should keep the enabled %s pairs Bybit still lists", tc.asset)
			continue
		}
		assert.NotEmptyf(t, available, "UpdateTradablePairs should store %s pairs", tc.asset)
		assert.NotEmptyf(t, enabled, "UpdateTradablePairs should leave a %s pair enabled", tc.asset)
	}

	// Spot alone is enabled, so its instruments are the only ones requested
	for _, tc := range []struct {
		name  string
		reply string
		err   error
	}{
		{name: "instruments refused", reply: marketErrorReply, err: errAPIResponse},
		// A category without a trading instrument would otherwise remove every pair
		{name: "no trading instruments", reply: `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[]},"retExtInfo":{},"time":1791897731347}`, err: currency.ErrCurrencyPairsEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := marketReplyInstance(t, map[string]string{"/v5/market/instruments-info?category=spot&limit=1000&status=Trading": tc.reply})
			for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
				require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
			}
			before, err := ex.GetAvailablePairs(asset.Spot)
			require.NoError(t, err, "GetAvailablePairs must not error")
			err = ex.UpdateTradablePairs(t.Context())
			require.ErrorIs(t, err, tc.err, "UpdateTradablePairs must return the error")
			after, err := ex.GetAvailablePairs(asset.Spot)
			require.NoError(t, err, "GetAvailablePairs must not error")
			assert.Equal(t, before, after, "UpdateTradablePairs should keep the available pairs it could not update")
		})
	}

	t.Run("no pair enabled", func(t *testing.T) {
		t.Parallel()
		ex := marketReplyInstance(t, map[string]string{"/v5/market/instruments-info?category=spot&limit=1000&status=Trading": `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[{"symbol":"ETHUSDT","baseCoin":"ETH","quoteCoin":"USDT","status":"Trading"}]},"retExtInfo":{},"time":1791897731347}`})
		for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
			require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
		}
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, nil, true), "StorePairs must not error")
		require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
		enabled, err := ex.GetEnabledPairs(asset.Spot)
		require.NoError(t, err, "GetEnabledPairs must not error")
		assert.Equal(t, currency.Pairs{currency.NewPairWithDelimiter("ETH", "USDT", "_")}, enabled, "UpdateTradablePairs should enable a pair when none is enabled")
	})
}

// TestUpdateTickerInverseVolumes covers the websocket path, which merges partial updates into the
// cached ticker and so has to map the pair the same way the REST path does
func TestUpdateTickerInverseVolumes(t *testing.T) {
	t.Parallel()
	wsTicker := func(volume24Hour, turnover24Hour types.Number) *WebsocketTicker {
		t := new(WebsocketTicker)
		t.Volume24Hour, t.Turnover24Hour = volume24Hour, turnover24Hour
		return t
	}
	volumes := map[string]bool{"volume24h": true, "turnover24h": true}

	tick := &ticker.Price{AssetType: asset.CoinMarginedFutures}
	updateTicker(tick, wsTicker(147122986, 1873.7925), volumes)
	assert.Equal(t, 1873.7925, tick.BaseVolume, "an inverse ticker's turnover24h should be recorded as the base volume")
	assert.Equal(t, 147122986.0, tick.QuoteVolume, "an inverse ticker's volume24h should be recorded as the quote volume")

	// a delta carrying only the volumes must not overwrite the base figure with the quote one
	updateTicker(tick, wsTicker(140241671, 1787.3508), volumes)
	assert.Equal(t, 1787.3508, tick.BaseVolume, "a later update should keep mapping turnover24h to the base volume")
	assert.Equal(t, 140241671.0, tick.QuoteVolume, "a later update should keep mapping volume24h to the quote volume")

	linear := &ticker.Price{AssetType: asset.USDTMarginedFutures}
	updateTicker(linear, wsTicker(52633.7910, 4129941840.8562), volumes)
	assert.Equal(t, 52633.7910, linear.BaseVolume, "a linear ticker's volume24h should be recorded as the base volume")
	assert.Equal(t, 4129941840.8562, linear.QuoteVolume, "a linear ticker's turnover24h should be recorded as the quote volume")
}

func TestBaseQuoteVolumes(t *testing.T) {
	t.Parallel()
	// The volume24h and turnover24h of a ticker of each category
	for _, tc := range []struct {
		asset            asset.Item
		volume, turnover types.Number
		exp              [2]float64
	}{
		// An inverse contract is worth one unit of its quote currency, so volume counts that currency and turnover the base
		{asset: asset.CoinMarginedFutures, volume: 147122986, turnover: 1873.7925, exp: [2]float64{1873.7925, 147122986}},
		{asset: asset.USDTMarginedFutures, volume: 52633.7910, turnover: 4129941840.8562, exp: [2]float64{52633.7910, 4129941840.8562}},
		{asset: asset.Spot, volume: 8125.606399, turnover: 638025011.4045, exp: [2]float64{8125.606399, 638025011.4045}},
		{asset: asset.Options, volume: 0.08, turnover: 6269.45554303, exp: [2]float64{0.08, 6269.45554303}},
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			baseVolume, quoteVolume := baseQuoteVolumes(tc.volume, tc.turnover, tc.asset)
			assert.Equalf(t, tc.exp, [2]float64{baseVolume, quoteVolume}, "baseQuoteVolumes should return the base and quote volumes of %s", tc.asset)
		})
	}
}

// tickerTestCase is an enabled pair whose ticker the fixtures record
type tickerTestCase struct {
	asset asset.Item
	pair  currency.Pair
	exp   *ticker.Price
}

// tickerTestCases returns the test pair of each asset and, in mock tests, its ticker; call ensureTradablePairs first
func tickerTestCases() []tickerTestCase {
	return []tickerTestCase{
		{
			asset: asset.Spot,
			pair:  spotTradablePair,
			exp:   &ticker.Price{Last: 34466.01, High: 34724, Low: 34029.55, Bid: 34466, BidSize: 0.879803, Ask: 34466.01, AskSize: 0.68816, BaseVolume: 6993.899145, QuoteVolume: 240396884.49893426, Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot},
		},
		{
			asset: asset.USDTMarginedFutures,
			pair:  usdtMarginedTradablePair,
			exp:   &ticker.Price{Last: 0.0007338, High: 0.0007971, Low: 0.0006665, Bid: 0.0007338, BidSize: 42500, Ask: 0.0007342, AskSize: 325700, BaseVolume: 24211728200, QuoteVolume: 17938033.6173, MarkPrice: 0.0007334, IndexPrice: 0.0007318, Pair: currency.NewPairWithDelimiter("10000LADYS", "USDT", "_"), AssetType: asset.USDTMarginedFutures},
		},
		{
			asset: asset.USDCMarginedFutures,
			pair:  usdcMarginedTradablePair,
			exp:   &ticker.Price{Last: 2508.57, High: 2541.73, Low: 2404.47, Bid: 2507.69, BidSize: 0.25, Ask: 2507.7, AskSize: 0.09, BaseVolume: 9443.02, QuoteVolume: 23600073.7027, OpenInterest: 6910.6, OpenInterestValue: 17335723.84, MarkPrice: 2508.57, IndexPrice: 2509.1, Pair: currency.NewPairWithDelimiter("ETH", "PERP", "-"), AssetType: asset.USDCMarginedFutures},
		},
		{
			// An inverse contract is worth one unit of the quote currency, so turnover24h is the base volume
			asset: asset.CoinMarginedFutures,
			pair:  inverseTradablePair,
			exp:   &ticker.Price{Last: 0.2353, High: 0.2482, Low: 0.2237, Bid: 0.2351, BidSize: 304, Ask: 0.2352, AskSize: 301, BaseVolume: 18168059.7354, QuoteVolume: 4313313, OpenInterest: 1742253, OpenInterestValue: 7401244.69, MarkPrice: 0.2354, IndexPrice: 0.2355, Pair: currency.NewPairWithDelimiter("ADA", "USD", "_"), AssetType: asset.CoinMarginedFutures},
		},
		{
			// Option tickers are requested by the base coins of the enabled pairs
			asset: asset.Options,
			pair:  optionsTradablePair,
			exp:   &ticker.Price{Last: 10, High: 10, Low: 5, Ask: 30, AskSize: 0.1, BaseVolume: 0.09, QuoteVolume: 3383.89479203, OpenInterest: 250.98, MarkPrice: 24.25743516, IndexPrice: 37577.65, Pair: currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"), AssetType: asset.Options},
		},
	}
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()
	err := e.UpdateTickers(t.Context(), asset.Futures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateTickers must reject an asset Bybit does not trade")

	ensureTradablePairs(t)
	for _, tc := range tickerTestCases() {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			ex := storeTestInstance(t)
			require.NoError(t, ex.UpdateTickers(t.Context(), tc.asset), "UpdateTickers must not error")
			tick, err := ticker.GetTicker(ex.Name, tc.pair, tc.asset)
			require.NoError(t, err, "GetTicker must find the enabled pair's ticker")
			if !mockTests || ex.HTTPRecording {
				assert.Truef(t, tick.Pair.Equal(tc.pair), "UpdateTickers should store the ticker of %s", tc.pair)
				return
			}
			tc.exp.ExchangeName = ex.Name
			tick.LastUpdated = time.Time{}
			assert.Equal(t, tc.exp, tick, "UpdateTickers should store the enabled pair's ticker")
		})
	}
	t.Run("USDT margined open interest", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the open interest checked is the fixture's BTCUSDT ticker's")
		}
		// The USDT margined test pair's ticker predates Bybit's one-side figures
		ex := storeTestInstance(t)
		require.NoError(t, ex.UpdateTickers(t.Context(), asset.USDTMarginedFutures), "UpdateTickers must not error")
		tick, err := ticker.GetTicker(ex.Name, currency.NewBTCUSDT(), asset.USDTMarginedFutures)
		require.NoError(t, err, "GetTicker must find the BTCUSDT ticker")
		assert.Equal(t, 28333.457, tick.OpenInterest, "UpdateTickers should store BTCUSDT's one-side open interest")
		assert.Equal(t, 2364509437.01, tick.OpenInterestValue, "UpdateTickers should store the value of BTCUSDT's one-side open interest")
	})

	ex := storeTestInstance(t)
	require.NoError(t, ex.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must not error")
	_, err = ticker.GetTicker(ex.Name, currency.NewPairWithDelimiter("ETH", "USDT", "_"), asset.Spot)
	assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "UpdateTickers should store only the enabled pairs' tickers")
	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
	err = ex.UpdateTickers(t.Context(), asset.Spot)
	assert.ErrorIs(t, err, asset.ErrNotEnabled, "UpdateTickers should reject a disabled asset")

	// An asset whose pairs Bybit has no tickers for is refused before any request
	ex = marketReplyInstance(t, nil)
	require.NoError(t, ex.CurrencyPairs.Store(asset.Margin, &currency.PairStore{AssetEnabled: true, Available: currency.Pairs{currency.NewBTCUSDT()}, Enabled: currency.Pairs{currency.NewBTCUSDT()}, RequestFormat: &currency.PairFormat{Uppercase: true}, ConfigFormat: &currency.PairFormat{Uppercase: true, Delimiter: "_"}}), "Store must not error")
	err = ex.UpdateTickers(t.Context(), asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateTickers must reject an asset Bybit has no tickers for")

	// Option tickers come for every contract of a base coin, and only those of the enabled contracts are stored
	call := currency.NewPairWithDelimiter("BTC", "24SEP27-170000-C-USDT", currency.DashDelimiter)
	ex = marketReplyInstance(t, map[string]string{"/v5/market/tickers?baseCoin=BTC&category=option": `{"retCode":0,"retMsg":"OK","result":{"category":"option","list":[{"symbol":"BTC-24SEP27-170000-C-USDT","bid1Price":"1060","bid1Size":"38","bid1Iv":"0.4182","ask1Price":"1565","ask1Size":"38","ask1Iv":"0.455","lastPrice":"1160","highPrice24h":"1160","lowPrice24h":"1160","markPrice":"1222.57618805","indexPrice":"83360.7469723","markIv":"0.431","underlyingPrice":"87578.5","openInterest":"0.25","turnover24h":"0","volume24h":"0","totalVolume":"1","totalTurnover":"25944","delta":"0.08507457","gamma":"0.00000424","vega":"132.72640173","theta":"-8.27084263","predictedDeliveryPrice":"0","change24h":"0"},{"symbol":"BTC-24SEP27-170000-P-USDT","bid1Price":"82440","bid1Size":"18.55","bid1Iv":"0.2395","ask1Price":"84715","ask1Size":"18.55","ask1Iv":"0.4989","lastPrice":"0","highPrice24h":"0","lowPrice24h":"0","markPrice":"83644.07618805","indexPrice":"83360.7469723","markIv":"0.431","underlyingPrice":"87578.5","openInterest":"0","turnover24h":"0","volume24h":"0","totalVolume":"0","totalTurnover":"0","delta":"-0.91492544","gamma":"0.00000424","vega":"132.72640173","theta":"-8.27084263","predictedDeliveryPrice":"0","change24h":"0"}]},"retExtInfo":{},"time":1791899228444}`})
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{call, fixtureOptionPair}, false), "StorePairs must not error for available pairs")
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{fixtureOptionPair}, true), "StorePairs must not error for enabled pairs")
	require.NoError(t, ex.UpdateTickers(t.Context(), asset.Options), "UpdateTickers must not error")
	tick, err := ticker.GetTicker(ex.Name, fixtureOptionPair, asset.Options)
	require.NoError(t, err, "GetTicker must find the enabled option's ticker")
	tick.LastUpdated = time.Time{}
	exp := &ticker.Price{Bid: 82440, BidSize: 18.55, Ask: 84715, AskSize: 18.55, MarkPrice: 83644.07618805, IndexPrice: 83360.7469723, Pair: fixtureOptionPair, ExchangeName: ex.Name, AssetType: asset.Options}
	assert.Equal(t, exp, tick, "UpdateTickers should store the enabled option's ticker")
	_, err = ticker.GetTicker(ex.Name, call, asset.Options)
	assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "UpdateTickers should not store the ticker of an option that is not enabled")

	t.Run("several contracts of a base coin", func(t *testing.T) {
		t.Parallel()
		var asked atomic.Int64
		ex := newTransportTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			asked.Add(1)
			_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{"category":"option","list":[{"symbol":"BTC-24SEP27-170000-C-USDT","bid1Price":"1","ask1Price":"2"},{"symbol":"BTC-24SEP27-170000-P-USDT","bid1Price":"1","ask1Price":"2"}]},"retExtInfo":{},"time":1791898223522}`)
			assert.NoError(t, err, "writing the reply should not error")
		})
		enabled := currency.Pairs{call, fixtureOptionPair}
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Options, enabled.Format(currency.PairFormat{Uppercase: true, Delimiter: "_"}), false), "StorePairs must not error for available pairs")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Options, enabled, true), "StorePairs must not error for enabled pairs")
		require.NoError(t, ex.UpdateTickers(t.Context(), asset.Options), "UpdateTickers must not error")
		assert.Equal(t, int64(1), asked.Load(), "UpdateTickers should ask for each base coin once")
		for _, p := range enabled {
			tick, err := ticker.GetTicker(ex.Name, p, asset.Options)
			require.NoErrorf(t, err, "GetTicker must find the ticker of %s", p)
			assert.Equalf(t, p, tick.Pair, "UpdateTickers should store the ticker of %s in the configured format", p)
		}
	})

	// Each locked market is Bybit's ticker with its best bid raised to its best ask
	for _, tc := range []struct {
		name    string
		asset   asset.Item
		replies map[string]string
		err     error
	}{
		{name: "tickers refused", asset: asset.Spot, replies: map[string]string{"/v5/market/tickers?category=spot": marketErrorReply}, err: errAPIResponse},
		{
			name: "locked market", asset: asset.Spot, err: ticker.ErrBidEqualsAsk,
			replies: map[string]string{"/v5/market/tickers?category=spot": `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[{"symbol":"BTCUSDT","bid1Price":"83357.5","bid1Size":"1.441468","ask1Price":"83357.5","ask1Size":"0.570892","lastPrice":"83357.5","prevPrice24h":"82737.9","price24hPcnt":"0.0075","highPrice24h":"84172.6","lowPrice24h":"81031.2","turnover24h":"857094249.58053143","volume24h":"10348.591662","usdIndexPrice":"83253.998511"}]},"retExtInfo":{},"time":1791899227170}`},
		},
		{name: "option tickers refused", asset: asset.Options, replies: map[string]string{"/v5/market/tickers?baseCoin=BTC&category=option": marketErrorReply}, err: errAPIResponse},
		{
			name: "locked option market", asset: asset.Options, err: ticker.ErrBidEqualsAsk,
			replies: map[string]string{"/v5/market/tickers?baseCoin=BTC&category=option": `{"retCode":0,"retMsg":"OK","result":{"category":"option","list":[{"symbol":"BTC-24SEP27-170000-P-USDT","bid1Price":"84715","bid1Size":"18.55","bid1Iv":"0.2395","ask1Price":"84715","ask1Size":"18.55","ask1Iv":"0.4989","lastPrice":"0","highPrice24h":"0","lowPrice24h":"0","markPrice":"83644.07618805","indexPrice":"83360.7469723","markIv":"0.431","underlyingPrice":"87578.5","openInterest":"0","turnover24h":"0","volume24h":"0","totalVolume":"0","totalTurnover":"0","delta":"-0.91492544","gamma":"0.00000424","vega":"132.72640173","theta":"-8.27084263","predictedDeliveryPrice":"0","change24h":"0"}]},"retExtInfo":{},"time":1791899228444}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := marketReplyInstance(t, tc.replies)
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{fixtureOptionPair}, false), "StorePairs must not error for available pairs")
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{fixtureOptionPair}, true), "StorePairs must not error for enabled pairs")
			err := ex.UpdateTickers(t.Context(), tc.asset)
			assert.ErrorIs(t, err, tc.err, "UpdateTickers should return the error")
		})
	}
}

func TestUpdateTicker(t *testing.T) {
	t.Parallel()
	_, err := e.UpdateTicker(t.Context(), currency.NewBTCUSDT(), asset.Futures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateTicker must reject an asset Bybit does not trade")

	ensureTradablePairs(t)
	for _, tc := range tickerTestCases() {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			ex := storeTestInstance(t)
			tick, err := ex.UpdateTicker(t.Context(), tc.pair, tc.asset)
			require.NoError(t, err, "UpdateTicker must not error")
			if !mockTests || ex.HTTPRecording {
				assert.Truef(t, tick.Pair.Equal(tc.pair), "UpdateTicker should return the ticker of %s", tc.pair)
				return
			}
			tc.exp.ExchangeName = ex.Name
			tick.LastUpdated = time.Time{}
			assert.Equal(t, tc.exp, tick, "UpdateTicker should return the pair's ticker")
		})
	}

	ex := storeTestInstance(t)
	_, err = ex.UpdateTicker(t.Context(), currency.NewPairWithDelimiter("ETH", "USDT", "_"), asset.Spot)
	assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "UpdateTicker should not find the ticker of a pair that is not enabled")
}

func TestUpdateOrderbook(t *testing.T) {
	t.Parallel()
	// The reply for an option's book that has no orders, whose u and seq are -1, replaces a book stored earlier with an
	// empty one
	t.Run("option book without orders", func(t *testing.T) {
		t.Parallel()
		ex := newTransportTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"SUCCESS","result":{"s":"BTC-24SEP27-170000-P-USDT","b":[],"a":[],"u":-1,"ts":1793406613771,"seq":-1,"cts":1793406613771},"retExtInfo":{},"time":1793406621231}`)
			assert.NoError(t, err, "writing the reply should not error")
		})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{fixtureOptionPair}, false), "StorePairs must not error for the available pairs")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{fixtureOptionPair}, true), "StorePairs must not error for the enabled pairs")
		stored := &orderbook.Book{
			Exchange:     ex.Name,
			Pair:         fixtureOptionPair,
			Asset:        asset.Options,
			LastUpdated:  time.UnixMilli(1793406600000),
			LastUpdateID: 99,
			Bids:         []orderbook.Level{{Price: 1, Amount: 1}},
			Asks:         []orderbook.Level{{Price: 2, Amount: 1}},
		}
		require.NoError(t, stored.Process(), "Process must store the earlier book")
		book, err := ex.UpdateOrderbook(t.Context(), fixtureOptionPair, asset.Options)
		require.NoError(t, err, "UpdateOrderbook must not error for a book without orders")
		stored, err = orderbook.Get(ex.Name, fixtureOptionPair, asset.Options)
		require.NoError(t, err, "Get must return the stored book")
		for _, b := range []*orderbook.Book{book, stored} {
			assert.Empty(t, b.Bids, "the book should hold no bids")
			assert.Empty(t, b.Asks, "the book should hold no asks")
			assert.Equal(t, int64(-1), b.LastUpdateID, "the book should hold the reply's update ID")
		}
	})

	for _, a := range e.GetAssetTypes(false) {
		for name, levels := range map[string]string{
			"book time":                `"b":[["1","1"]],"a":[["2","1"]]`,
			"book time without bids":   `"b":[],"a":[["2","1"]]`,
			"book time without asks":   `"b":[["1","1"]],"a":[]`,
			"book time without orders": `"b":[],"a":[]`,
		} {
			t.Run(a.String()+" "+name, func(t *testing.T) {
				t.Parallel()
				ex := newTransportTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{`+levels+`,"u":1,"ts":1793406613771,"seq":1,"cts":1793406613768},"retExtInfo":{},"time":1793406613780}`)
					assert.NoError(t, err, "writing the reply should not error")
				})
				pairs, err := ex.GetEnabledPairs(a)
				require.NoError(t, err, "GetEnabledPairs must not error")
				require.NotEmpty(t, pairs, "GetEnabledPairs must return a pair")
				book, err := ex.UpdateOrderbook(t.Context(), pairs[0], a)
				require.NoError(t, err, "UpdateOrderbook must not error")
				assert.Equal(t, time.UnixMilli(1793406613768), book.LastUpdated, "UpdateOrderbook should take the time the matching engine produced the book, not the reply's")
			})
		}
	}

	// websocketBook returns a push of a symbol's book on its asset's stream, a snapshot or an update, with the update ID as
	// its bid's amount
	websocketBook := func(a asset.Item, symbol, pushType string, updateID int) []byte {
		depth, asks := "50", `["2","1"]`
		if a == asset.Options {
			// Option books come in 25 and 100 levels, and can lack orders on one side
			depth, asks = "25", ""
		}
		return fmt.Appendf(nil, `{"topic":"orderbook.%[1]s.%[2]s","type":%[3]q,"ts":1793406613771,"data":{"s":"%[2]s","b":[["1","%[4]d"]],"a":[%[5]s],"u":%[4]d,"seq":%[4]d},"cts":1793406613768}`, depth, symbol, pushType, updateID, asks)
	}
	// A bubble's clock moves only while every goroutine in it waits, so a stall of these tests cannot age a book
	for _, a := range e.GetAssetTypes(false) {
		t.Run(a.String()+" book the websocket loads while the request is in flight", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var ex *Exchange
				var symbol string
				ex = newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.NoError(t, ex.wsHandleData(r.Context(), nil, a, websocketBook(a, symbol, "snapshot", 101)), "wsHandleData should not error for a snapshot")
					_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{"b":[["1","1"]],"a":[["2","1"]],"u":100,"ts":1793406613751,"seq":100,"cts":1793406613748},"retExtInfo":{},"time":1793406613780}`)
					assert.NoError(t, err, "writing the reply should not error")
				})
				pairs, err := ex.GetEnabledPairs(a)
				require.NoError(t, err, "GetEnabledPairs must not error")
				require.NotEmpty(t, pairs, "GetEnabledPairs must return a pair")
				symbol, err = ex.orderSymbol(pairs[0], a)
				require.NoError(t, err, "orderSymbol must not error")
				book, err := ex.UpdateOrderbook(t.Context(), pairs[0], a)
				require.NoError(t, err, "UpdateOrderbook must not error")
				assert.Equal(t, int64(100), book.LastUpdateID, "UpdateOrderbook should return the REST snapshot")
				stored, err := orderbook.Get(ex.Name, pairs[0], a)
				require.NoError(t, err, "Get must return the stored book")
				assert.Equal(t, orderbook.Levels{{Price: 1, Amount: 101}}, stored.Bids, "UpdateOrderbook should leave the websocket's book in place")
				require.NoError(t, ex.wsHandleData(t.Context(), nil, a, websocketBook(a, symbol, "delta", 102)), "wsHandleData must apply an update that follows the websocket's snapshot")
				stored, err = orderbook.Get(ex.Name, pairs[0], a)
				require.NoError(t, err, "Get must return the updated book")
				assert.Equal(t, orderbook.Levels{{Price: 1, Amount: 102}}, stored.Bids, "the update should change the websocket's book")
			})
		})
	}
	t.Run("book the websocket has stopped updating", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// The REST snapshot is newer than the websocket's book throughout
			ex := newTransportTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{"b":[["1","1"]],"a":[["2","1"]],"u":103,"ts":1793406613791,"seq":103,"cts":1793406613788},"retExtInfo":{},"time":1793406613800}`)
				assert.NoError(t, err, "writing the reply should not error")
			})
			require.NoError(t, ex.wsHandleData(t.Context(), nil, asset.Spot, websocketBook(asset.Spot, "BTCUSDT", "snapshot", 101)), "wsHandleData must not error for a snapshot")
			for _, tc := range []struct {
				age time.Duration
				exp int64
			}{
				{age: time.Minute - time.Nanosecond, exp: 101},
				{age: time.Minute, exp: 103},
			} {
				stored, err := orderbook.Get(ex.Name, currency.NewBTCUSDT(), asset.Spot)
				require.NoError(t, err, "Get must return the stored book")
				time.Sleep(tc.age - time.Since(stored.InsertedAt))
				book, err := ex.UpdateOrderbook(t.Context(), currency.NewBTCUSDT(), asset.Spot)
				require.NoError(t, err, "UpdateOrderbook must not error")
				assert.Equal(t, int64(103), book.LastUpdateID, "UpdateOrderbook should return the REST snapshot")
				stored, err = orderbook.Get(ex.Name, currency.NewBTCUSDT(), asset.Spot)
				require.NoError(t, err, "Get must return the stored book")
				assert.Equalf(t, tc.exp, stored.LastUpdateID, "UpdateOrderbook should leave a websocket's book in place for a minute after its last update, now %s ago", tc.age)
			}
		})
	})

	_, err := e.UpdateOrderbook(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateOrderbook must reject an empty pair")
	_, err = e.UpdateOrderbook(t.Context(), currency.NewBTCUSDT(), asset.Futures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateOrderbook must reject an asset Bybit does not trade")

	ensureTradablePairs(t)
	for _, tc := range []struct {
		asset asset.Item
		pair  currency.Pair
		exp   *orderbook.Book
	}{
		{
			// Bybit returns one level of a spot book unless asked for more, so UpdateOrderbook asks for 1000
			asset: asset.Spot,
			pair:  spotTradablePair,
			exp: &orderbook.Book{
				Bids:         orderbook.Levels{{Price: 83465.5, Amount: 0.462911}},
				Asks:         orderbook.Levels{{Price: 83465.6, Amount: 0.824568}},
				Pair:         currency.NewBTCUSDT(),
				Asset:        asset.Spot,
				LastUpdated:  time.UnixMilli(1791898229150),
				LastUpdateID: 60122406,
			},
		},
		{
			asset: asset.USDTMarginedFutures,
			pair:  usdtMarginedTradablePair,
			exp: &orderbook.Book{
				Bids:         orderbook.Levels{{Price: 0.000428, Amount: 1402800}, {Price: 0.0004275, Amount: 9126600}, {Price: 0.000427, Amount: 10330600}},
				Asks:         orderbook.Levels{{Price: 0.000429, Amount: 5450600}, {Price: 0.0004295, Amount: 5663600}, {Price: 0.00043, Amount: 12162400}},
				Pair:         currency.NewPairWithDelimiter("10000LADYS", "USDT", ""),
				Asset:        asset.USDTMarginedFutures,
				LastUpdated:  time.UnixMilli(1693087746322),
				LastUpdateID: 44717580,
			},
		},
		{
			asset: asset.USDCMarginedFutures,
			pair:  usdcMarginedTradablePair,
			exp: &orderbook.Book{
				Bids:         orderbook.Levels{{Price: 2507.59, Amount: 0.06}, {Price: 2507.41, Amount: 0.03}, {Price: 2507.12, Amount: 0.09}},
				Asks:         orderbook.Levels{{Price: 2507.6, Amount: 0.82}, {Price: 2507.61, Amount: 0.25}, {Price: 2507.68, Amount: 0.04}},
				Pair:         currency.NewPairWithDelimiter("ETH", "PERP", ""),
				Asset:        asset.USDCMarginedFutures,
				LastUpdated:  time.UnixMilli(1791898230470),
				LastUpdateID: 91531,
			},
		},
		{
			asset: asset.CoinMarginedFutures,
			pair:  inverseTradablePair,
			exp: &orderbook.Book{
				Bids:         orderbook.Levels{{Price: 0.235, Amount: 4158}, {Price: 0.2349, Amount: 11468}, {Price: 0.2348, Amount: 10523}},
				Asks:         orderbook.Levels{{Price: 0.2352, Amount: 3892}, {Price: 0.2353, Amount: 10061}, {Price: 0.2354, Amount: 13363}},
				Pair:         currency.NewPairWithDelimiter("ADA", "USD", ""),
				Asset:        asset.CoinMarginedFutures,
				LastUpdated:  time.UnixMilli(1791898231669),
				LastUpdateID: 61581,
			},
		},
		{
			// Option books are 25 levels deep at most
			asset: asset.Options,
			pair:  optionsTradablePair,
			exp: &orderbook.Book{
				Bids:         orderbook.Levels{{Price: 500, Amount: 0.03}},
				Asks:         orderbook.Levels{},
				Pair:         currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"),
				Asset:        asset.Options,
				LastUpdated:  time.UnixMilli(1700502830097),
				LastUpdateID: 5426736984,
			},
		},
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			ex := storeTestInstance(t)
			book, err := ex.UpdateOrderbook(t.Context(), tc.pair, tc.asset)
			require.NoError(t, err, "UpdateOrderbook must not error")
			if !mockTests || ex.HTTPRecording {
				// A live option's book can be empty on either side
				if tc.asset != asset.Options {
					assert.NotEmpty(t, book.Bids, "UpdateOrderbook should return bids")
					assert.NotEmpty(t, book.Asks, "UpdateOrderbook should return asks")
				}
				return
			}
			tc.exp.Exchange, tc.exp.ValidateOrderbook, tc.exp.RestSnapshot, tc.exp.DeferToWebsocketWithin = ex.Name, true, true, time.Minute
			assert.Equal(t, tc.exp, book, "UpdateOrderbook should return the pair's book")
			stored, err := orderbook.Get(ex.Name, tc.pair, tc.asset)
			require.NoError(t, err, "Get must return the stored book")
			assert.NotZero(t, stored.InsertedAt, "UpdateOrderbook should time when the book was stored")
			stored.InsertedAt, tc.exp.DeferToWebsocketWithin = time.Time{}, 0
			assert.Equal(t, tc.exp, stored, "UpdateOrderbook should store the pair's book")
		})
	}

	ex := storeTestInstance(t)
	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
	_, err = ex.UpdateOrderbook(t.Context(), spotTradablePair, asset.Spot)
	assert.ErrorIs(t, err, asset.ErrNotEnabled, "UpdateOrderbook should reject a disabled asset")

	// A USDC margined futures contract is asked for by its dashed symbol. Bybit lists none now, but still answers for
	// the delivered BTC-26DEC25 with an empty book and no timestamp, which is stamped when it is stored
	ex = storeTestInstance(t)
	usdcFutures := currency.NewPair(currency.BTC, currency.NewCode("26DEC25"))
	book, err := ex.UpdateOrderbook(t.Context(), usdcFutures, asset.USDCMarginedFutures)
	require.NoError(t, err, "UpdateOrderbook must not error for a USDC margined futures contract")
	assert.WithinDuration(t, time.Now(), book.LastUpdated, time.Minute, "UpdateOrderbook should stamp a book Bybit sends without a time")
	if !ex.HTTPRecording {
		book.LastUpdated = time.Time{}
		exp := &orderbook.Book{Exchange: ex.Name, Pair: currency.NewPairWithDelimiter("BTC", "26DEC25", currency.DashDelimiter), Asset: asset.USDCMarginedFutures, Bids: orderbook.Levels{}, Asks: orderbook.Levels{}, ValidateOrderbook: true, RestSnapshot: true, DeferToWebsocketWithin: time.Minute}
		assert.Equal(t, exp, book, "UpdateOrderbook should return the contract's book")
	}

	// Neither an asset without a request format nor one Bybit has no books for makes a request
	ex = marketReplyInstance(t, nil)
	ps, err := ex.CurrencyPairs.Get(asset.Spot)
	require.NoError(t, err, "Get must not error")
	ps.RequestFormat = nil
	require.NoError(t, ex.CurrencyPairs.Store(asset.Spot, ps), "Store must not error")
	_, err = ex.UpdateOrderbook(t.Context(), currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "UpdateOrderbook must report an asset without a request format")
	require.NoError(t, ex.CurrencyPairs.Store(asset.Margin, &currency.PairStore{AssetEnabled: true, RequestFormat: &currency.PairFormat{Uppercase: true}, ConfigFormat: &currency.PairFormat{Uppercase: true, Delimiter: "_"}}), "Store must not error")
	_, err = ex.UpdateOrderbook(t.Context(), currency.NewBTCUSDT(), asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateOrderbook must reject an asset Bybit has no books for")

	ex = marketReplyInstance(t, map[string]string{"/v5/market/orderbook?category=spot&limit=1000&symbol=BTCUSDT": marketErrorReply})
	_, err = ex.UpdateOrderbook(t.Context(), currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, errAPIResponse, "UpdateOrderbook must return the error of a refused request")

	// Bybit's book with its best bid priced at zero, which the orderbook store refuses
	ex = marketReplyInstance(t, map[string]string{"/v5/market/orderbook?category=spot&limit=1000&symbol=BTCUSDT": `{"retCode":0,"retMsg":"OK","result":{"s":"BTCUSDT","a":[["83465.6","0.824568"]],"b":[["0","0.462911"]],"ts":1791898229153,"u":60122406,"seq":115367826202,"cts":1791898229150},"retExtInfo":{},"time":1791898229225}`})
	book, err = ex.UpdateOrderbook(t.Context(), currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, orderbook.ErrPriceZero, "UpdateOrderbook must return the store's refusal")
	exp := &orderbook.Book{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), Asset: asset.Spot, Bids: orderbook.Levels{{Amount: 0.462911}}, Asks: orderbook.Levels{{Price: 83465.6, Amount: 0.824568}}, LastUpdated: time.UnixMilli(1791898229150), LastUpdateID: 60122406, ValidateOrderbook: true, DeferToWebsocketWithin: time.Minute}
	assert.Equal(t, exp, book, "UpdateOrderbook should return the book the store refused")
}

func TestOrderbookDepth(t *testing.T) {
	t.Parallel()
	// Get Orderbook serves up to 1000 levels of spot, linear and inverse books, and 25 of option books
	for a, exp := range map[asset.Item]uint64{
		asset.Spot:                1000,
		asset.USDTMarginedFutures: 1000,
		asset.USDCMarginedFutures: 1000,
		asset.CoinMarginedFutures: 1000,
		asset.Options:             25,
	} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, orderbookDepth(a), "orderbookDepth should return the deepest %s book Bybit serves", a)
		})
	}
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	// Without a coin filter Get Wallet Balance lists only the coins holding assets or liabilities, so a coin left out
	// of a later reply has nothing left and must not keep its earlier balance
	t.Run("drops unreported coins", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var calls int
		ex := newTransportTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			calls++
			first := calls == 1
			mu.Unlock()
			coins := `{"coin":"USDT","walletBalance":"100"}`
			if first {
				coins = `{"coin":"BTC","walletBalance":"0.5"},` + coins
			}
			_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{"list":[{"accountType":"UNIFIED","coin":[`+coins+`]}]},"retExtInfo":{},"time":1760000000000}`)
			assert.NoError(t, err, "writing the reply should not error")
		})
		for range 2 {
			_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
			require.NoError(t, err, "UpdateAccountBalances must not error")
		}
		cached, err := ex.GetCachedCurrencyBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "GetCachedCurrencyBalances must not error")
		assert.NotContains(t, cached, currency.BTC, "UpdateAccountBalances should drop a coin Bybit no longer reports")
		assert.Contains(t, cached, currency.USDT, "UpdateAccountBalances should keep the coins Bybit still reports")
	})

	_, err := e.UpdateAccountBalances(t.Context(), asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateAccountBalances must reject an asset Bybit does not trade")
	refused, err := restReplyTestInstance(t, nil).UpdateAccountBalances(t.Context(), asset.Spot)
	require.ErrorIs(t, err, errAPIResponse, "UpdateAccountBalances must return Bybit's refusal")
	assert.Nil(t, refused, "UpdateAccountBalances should return no balances when Bybit refuses to report them")
	unstored := restReplyTestInstance(t, map[string]string{"/v5/account/wallet-balance": `{"retCode":0,"retMsg":"OK","result":{"list":[{"accountType":"UNIFIED","coin":[{"coin":"USDT","walletBalance":"100"}]}]},"retExtInfo":{},"time":1760000000000}`})
	unstored.Accounts = nil
	_, err = unstored.UpdateAccountBalances(t.Context(), asset.Spot)
	require.ErrorIs(t, err, common.ErrNilPointer, "UpdateAccountBalances must report balances it cannot store")
	ex := testInstance(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	var last accounts.CurrencyBalances
	ctx := t.Context()
	// The cases share ex, whose stored account the checks after them read, so they run in order
	for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
		t.Run(a.String(), func(t *testing.T) {
			subAccts, err := ex.UpdateAccountBalances(ctx, a)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s", a)
			require.Lenf(t, subAccts, 1, "UpdateAccountBalances must return the unified account for %s", a)
			assert.Equalf(t, asset.Spot, subAccts[0].AssetType, "UpdateAccountBalances should return the unified account as the spot sub account for %s", a)
			cached, err := ex.GetCachedCurrencyBalances(ctx, a)
			require.NoErrorf(t, err, "GetCachedCurrencyBalances must not error for %s", a)
			assert.Equalf(t, subAccts[0].Balances, cached, "UpdateAccountBalances should store the balances it returns for %s", a)
			last = maps.Clone(subAccts[0].Balances)
			if !mockTests || ex.HTTPRecording {
				return
			}
			// BTC's wallet balance includes its spot borrowing, its orders and positions hold margin, and USDC owes
			// derivatives losses
			btcWallet, btcLocked, btcOrderMargin, btcPositionMargin, btcSpotBorrow, btcBonus := 0.01792413, 0.002, 0.0001, 0.00025, 0.001, 0.0005
			btcHold := btcLocked + btcOrderMargin + btcPositionMargin
			exp := accounts.CurrencyBalances{
				currency.BTC:  {Currency: currency.BTC, Total: btcWallet, Hold: btcHold, Free: btcWallet - btcHold, Borrowed: 0.001, AvailableWithoutBorrow: btcWallet - btcSpotBorrow - btcHold - btcBonus},
				currency.USDT: {Currency: currency.USDT, Total: 0.80486234, Free: 0.80486234, AvailableWithoutBorrow: 0.80486234},
				currency.USDC: {Currency: currency.USDC, Total: -12.5, Borrowed: 12.5},
			}
			for code, balance := range subAccts[0].Balances {
				balance.UpdatedAt = time.Time{}
				subAccts[0].Balances[code] = balance
			}
			assert.Equalf(t, exp, subAccts[0].Balances, "UpdateAccountBalances should map every unified balance for %s", a)
		})
	}
	// The unified account is stored once, so balances across every asset type count it once
	stored, err := ex.Accounts.SubAccounts(nil, asset.All)
	require.NoError(t, err, "SubAccounts must not error")
	require.Len(t, stored, 1, "UpdateAccountBalances must store the unified account once for every asset type asked for")
	all, err := ex.Accounts.CurrencyBalances(nil, asset.All)
	require.NoError(t, err, "CurrencyBalances must not error")
	assert.Equal(t, last, all, "balances across every asset type should be the unified account's")
}

func TestUpdateAccountBalancesKeepsNewerWalletPush(t *testing.T) { //nolint:tparallel // The cases share ex and the balances each leaves stored, so they run in order
	t.Parallel()
	var mu sync.Mutex
	var push, coins string // The wallet push arriving during the next request, if any, and the coins its reply lists
	var ex *Exchange
	ex = newTransportTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		pushed, listed := push, coins
		mu.Unlock()
		if pushed != "" {
			// Only a push stored after the request is kept, and Windows' clock can read the same time for both
			for start := time.Now(); !time.Now().After(start); {
				time.Sleep(time.Millisecond)
			}
			assert.NoError(t, ex.wsProcessWalletPushData(t.Context(), []byte(`{"id":"wallet-push","topic":"wallet","creationTime":1787197420650,"data":[{"accountType":"UNIFIED","coin":[`+pushed+`]}]}`)), "a wallet push arriving during the request should not error")
		}
		_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{"list":[{"accountType":"UNIFIED","coin":[`+listed+`]}]},"retExtInfo":{},"time":1760000000000}`)
		assert.NoError(t, err, "writing the reply should not error")
	})
	withoutTimes := func(b accounts.CurrencyBalances) accounts.CurrencyBalances {
		for code, balance := range b {
			balance.UpdatedAt = time.Time{}
			b[code] = balance
		}
		return b
	}
	usdt := func(total float64) accounts.Balance {
		return accounts.Balance{Currency: currency.USDT, Total: total, Free: total, AvailableWithoutBorrow: total}
	}
	btc := accounts.Balance{Currency: currency.BTC, Total: 1, Free: 1, AvailableWithoutBorrow: 1}
	listed := `{"coin":"USDT","walletBalance":"50"},{"coin":"BTC","walletBalance":"1"}`
	ctx := t.Context()
	// The cases share ex and the balances each leaves stored for the next, so they run in order
	for _, tc := range []struct {
		name  string
		push  string
		coins string
		exp   accounts.CurrencyBalances
	}{
		// The push arrived after the snapshot was requested, so its USDT and its ETH, which the snapshot leaves out, stay
		{
			name: "a push arriving during the request", push: `{"coin":"USDT","walletBalance":"100"},{"coin":"ETH","walletBalance":"2"}`, coins: listed,
			exp: accounts.CurrencyBalances{currency.USDT: usdt(100), currency.BTC: btc, currency.ETH: {Currency: currency.ETH, Total: 2, Free: 2, AvailableWithoutBorrow: 2}},
		},
		{name: "a snapshot requested after the push", coins: listed, exp: accounts.CurrencyBalances{currency.USDT: usdt(50), currency.BTC: btc}},
		// Bybit lists no coin that holds nothing, so an empty reply still empties the coins stored before the request
		{name: "an empty reply after a push arriving during the request", push: `{"coin":"USDT","walletBalance":"70"}`, exp: accounts.CurrencyBalances{currency.USDT: usdt(70)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			push, coins = tc.push, tc.coins
			mu.Unlock()
			subAccts, err := ex.UpdateAccountBalances(ctx, asset.Spot)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s", tc.name)
			require.Lenf(t, subAccts, 1, "UpdateAccountBalances must return the unified account for %s", tc.name)
			cached, err := ex.GetCachedCurrencyBalances(ctx, asset.Spot)
			require.NoErrorf(t, err, "GetCachedCurrencyBalances must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, withoutTimes(cached), "UpdateAccountBalances should store the newest balances for %s", tc.name)
			assert.Equalf(t, tc.exp, withoutTimes(subAccts[0].Balances), "UpdateAccountBalances should return the balances it stores for %s", tc.name)
		})
	}
}

// storeAccounts stores 100 USDT for the account of ex and 5 USDT for the one in the context that it returns. It also
// stores 7 USDT under USDT margined futures, which nothing may return, since the unified account holds every asset's funds
func storeAccounts(t *testing.T, ex *Exchange) (callerCtx context.Context, unified, caller *accounts.SubAccount) {
	t.Helper()
	callerCtx = accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "caller", Secret: "secret"})
	unified, caller = accounts.NewSubAccount(asset.Spot, ""), accounts.NewSubAccount(asset.Spot, "")
	futuresCopy := accounts.NewSubAccount(asset.USDTMarginedFutures, "")
	unified.Balances.Set(currency.USDT, accounts.Balance{Total: 100})
	futuresCopy.Balances.Set(currency.USDT, accounts.Balance{Total: 7})
	caller.Balances.Set(currency.USDT, accounts.Balance{Total: 5})
	require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{unified, futuresCopy}, true), "Accounts.Save must not error")
	require.NoError(t, ex.Accounts.Save(callerCtx, accounts.SubAccounts{caller}, true), "Accounts.Save must not error for the caller's account")
	return callerCtx, unified, caller
}

func TestGetCachedSubAccounts(t *testing.T) {
	t.Parallel()
	ex := withMockCredentials(websocketTestInstance(t))
	_, err := ex.GetCachedSubAccounts(t.Context(), asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetCachedSubAccounts must reject an asset Bybit does not trade")
	t.Run("account not stored", func(t *testing.T) {
		t.Parallel()
		_, err := withMockCredentials(websocketTestInstance(t)).GetCachedSubAccounts(t.Context(), asset.Spot)
		require.ErrorIs(t, err, accounts.ErrNoSubAccounts, "GetCachedSubAccounts must error before the account is stored")
	})
	ctx := t.Context()
	callerCtx, unified, caller := storeAccounts(t, ex)
	for _, a := range []asset.Item{asset.All, asset.Spot, asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			got, err := ex.GetCachedSubAccounts(ctx, a)
			require.NoErrorf(t, err, "GetCachedSubAccounts must not error for %s", a)
			assert.Equalf(t, accounts.SubAccounts{unified}, got, "GetCachedSubAccounts should return the unified account for %s", a)
			got, err = ex.GetCachedSubAccounts(callerCtx, a)
			require.NoErrorf(t, err, "GetCachedSubAccounts must not error for %s and the caller's account", a)
			assert.Equalf(t, accounts.SubAccounts{caller}, got, "GetCachedSubAccounts should return the caller's account for %s", a)
		})
	}
}

func TestGetCachedCurrencyBalances(t *testing.T) {
	t.Parallel()
	ex := withMockCredentials(websocketTestInstance(t))
	_, err := ex.GetCachedCurrencyBalances(t.Context(), asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetCachedCurrencyBalances must reject an asset Bybit does not trade")
	t.Run("account not stored", func(t *testing.T) {
		t.Parallel()
		_, err := withMockCredentials(websocketTestInstance(t)).GetCachedCurrencyBalances(t.Context(), asset.Spot)
		require.ErrorIs(t, err, accounts.ErrNoBalances, "GetCachedCurrencyBalances must error before the account is stored")
	})
	ctx := t.Context()
	callerCtx, unified, caller := storeAccounts(t, ex)
	for _, a := range []asset.Item{asset.All, asset.Spot, asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			got, err := ex.GetCachedCurrencyBalances(ctx, a)
			require.NoErrorf(t, err, "GetCachedCurrencyBalances must not error for %s", a)
			assert.Equalf(t, unified.Balances, got, "GetCachedCurrencyBalances should return the unified account's balances for %s", a)
			got, err = ex.GetCachedCurrencyBalances(callerCtx, a)
			require.NoErrorf(t, err, "GetCachedCurrencyBalances must not error for %s and the caller's account", a)
			assert.Equalf(t, caller.Balances, got, "GetCachedCurrencyBalances should return the caller's account's balances for %s", a)
		})
	}
}

func TestUnifiedBalance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		coin WalletBalanceCoin
		exp  accounts.Balance
	}{
		{
			name: "no borrowing", coin: WalletBalanceCoin{WalletBalance: 0.80486234},
			exp: accounts.Balance{Total: 0.80486234, Free: 0.80486234, AvailableWithoutBorrow: 0.80486234},
		},
		{
			// The wallet balance includes what spot margin trading borrowed, which cannot be used without borrowing
			name: "spot borrowing", coin: WalletBalanceCoin{WalletBalance: 2.5, Locked: 0.5, BorrowAmount: 1.25, SpotBorrow: 1.25},
			exp: accounts.Balance{Total: 2.5, Hold: 0.5, Free: 2, Borrowed: 1.25, AvailableWithoutBorrow: 0.75},
		},
		{
			// Derivatives liabilities count as borrowed, but only spot borrowing sits in the wallet balance
			name: "derivatives borrowing", coin: WalletBalanceCoin{WalletBalance: 10, BorrowAmount: 4, SpotBorrow: 1},
			exp: accounts.Balance{Total: 10, Free: 10, Borrowed: 4, AvailableWithoutBorrow: 9},
		},
		{
			// Spot borrowing beyond what is free leaves nothing to use without borrowing
			name: "more spot borrowing than is free", coin: WalletBalanceCoin{WalletBalance: 1, Locked: 0.25, BorrowAmount: 1, SpotBorrow: 1},
			exp: accounts.Balance{Total: 1, Hold: 0.25, Free: 0.75, Borrowed: 1},
		},
		{
			// Derivatives orders and positions hold their initial margin as spot orders hold their locks, and the bonus
			// cannot be used without borrowing
			name: "derivatives margin and a bonus", coin: WalletBalanceCoin{WalletBalance: 1000, Locked: 50, TotalOrderInitialMargin: 100, TotalPositionInitialMargin: 600, Bonus: 25},
			exp: accounts.Balance{Total: 1000, Hold: 750, Free: 250, AvailableWithoutBorrow: 225},
		},
		{
			// In cross margin a coin's margin can exceed its wallet balance, which leaves nothing free
			name: "more margin than the wallet holds", coin: WalletBalanceCoin{WalletBalance: 500, TotalPositionInitialMargin: 600},
			exp: accounts.Balance{Total: 500, Hold: 600},
		},
		{
			// A negative wallet balance is a derivatives loss the account owes, which leaves nothing free
			name: "derivatives losses owed", coin: WalletBalanceCoin{WalletBalance: -12.5, BorrowAmount: 12.5},
			exp: accounts.Balance{Total: -12.5, Borrowed: 12.5},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, unifiedBalance(&tc.coin), "unifiedBalance should return the balance of a wallet with %s", tc.name)
		})
	}
}

func TestGetAccountFundingHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetAccountFundingHistory(t.Context())
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetAccountFundingHistory should not be supported")
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Futures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetWithdrawalsHistory must reject an asset Bybit does not trade")
	refused, err := restReplyTestInstance(t, nil).GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Spot)
	require.ErrorIs(t, err, errAPIResponse, "GetWithdrawalsHistory must return Bybit's refusal")
	assert.Nil(t, refused, "GetWithdrawalsHistory should return no withdrawals when Bybit refuses to list them")

	// The history ends at a page without a cursor, a page repeating the cursor it was asked with, or a page without
	// rows, whatever cursor the last two hold
	for _, tc := range []struct {
		name  string
		pages map[string]string
		exp   []string
	}{
		{
			name: "a page repeating its cursor",
			pages: map[string]string{
				"":   `{"rows":[{"withdrawId":"1"}],"nextPageCursor":"c1"}`,
				"c1": `{"rows":[{"withdrawId":"2"}],"nextPageCursor":"c1"}`,
			},
			exp: []string{"1", "2"},
		},
		{
			name: "a page without rows",
			pages: map[string]string{
				"":   `{"rows":[{"withdrawId":"1"}],"nextPageCursor":"c1"}`,
				"c1": `{"rows":[],"nextPageCursor":"c2"}`,
			},
			exp: []string{"1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			history, err := newPagingTestExchange(t, tc.pages).GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Spot)
			require.NoError(t, err, "GetWithdrawalsHistory must stop at the last page")
			ids := make([]string, len(history))
			for i := range history {
				ids[i] = history[i].TransferID
			}
			assert.Equal(t, tc.exp, ids, "GetWithdrawalsHistory should return the withdrawals of each page up to the last")
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	history, err := e.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Spot)
	require.NoError(t, err, "GetWithdrawalsHistory must not error")
	if !mockTests || e.HTTPRecording {
		return
	}
	// Both on-chain withdrawals and internal transfers to other Bybit accounts
	exp := []exchange.WithdrawalHistory{
		{Status: "success", TransferID: "131629076", Currency: "BTC", Amount: 0.0015, Fee: 0.0001, CryptoToAddress: "XXXXXX", CryptoTxID: "3d7bddb797f0e86420c982c0723653b8b728fd0ec9953b6b354445848d83a185", CryptoChain: "BTC", Timestamp: time.UnixMilli(1742738340000)},
		{Status: "success", TransferID: "131603458", Currency: "BTC", Amount: 0.002, CryptoToAddress: "100000001", Timestamp: time.UnixMilli(1742729437000)},
		{Status: "success", TransferID: "131500001", Currency: "BTC", Amount: 0.01, Fee: 0.0002, CryptoToAddress: "XXXXXX", CryptoTxID: "9e0a1d6c3b5f4e2a8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d9c8b7a6f5e", CryptoChain: "BTC", Timestamp: time.UnixMilli(1742700100000)},
	}
	assert.Equal(t, exp, history, "GetWithdrawalsHistory should return the withdrawals of every page")
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetRecentTrades(t.Context(), currency.NewBTCUSDT(), asset.Futures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetRecentTrades must reject an asset Bybit does not trade")

	ensureTradablePairs(t)
	for _, tc := range []struct {
		asset asset.Item
		pair  currency.Pair
		exp   []trade.Data
	}{
		{
			// Spot serves at most 60 recent trades
			asset: asset.Spot,
			pair:  spotTradablePair,
			exp: []trade.Data{
				{TID: "2290000001231863417", Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Price: 83482.3, Amount: 0.014733, Timestamp: time.UnixMilli(1791898238736)},
				{TID: "2290000001231863432", Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Price: 83482.3, Amount: 0.00006, Timestamp: time.UnixMilli(1791898238959)},
				{TID: "2290000001231863435", Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Price: 83486.3, Amount: 0.00006, Timestamp: time.UnixMilli(1791898238975)},
			},
		},
		{
			asset: asset.USDTMarginedFutures,
			pair:  usdtMarginedTradablePair,
			exp: []trade.Data{
				{TID: "d9fe7a5c-d718-5fd4-b6d4-cc456e3db511", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("10000LADYS", "USDT", ""), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Price: 0.000415, Amount: 259200, Timestamp: time.UnixMilli(1693086704010)},
				{TID: "3d4c6367-b5b1-5dee-8039-f0cdd4116226", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("10000LADYS", "USDT", ""), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Price: 0.000415, Amount: 237600, Timestamp: time.UnixMilli(1693086704012)},
			},
		},
		{
			asset: asset.USDCMarginedFutures,
			pair:  usdcMarginedTradablePair,
			exp: []trade.Data{
				{TID: "20788e62-3f02-58d7-9ac1-a92095126e4b", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("ETH", "PERP", ""), AssetType: asset.USDCMarginedFutures, Side: order.Sell, Price: 2507.71, Amount: 0.03, Timestamp: time.UnixMilli(1791898234331)},
				{TID: "1b31198f-785d-582c-b88c-2fc8551229c5", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("ETH", "PERP", ""), AssetType: asset.USDCMarginedFutures, Side: order.Sell, Price: 2507.33, Amount: 0.01, Timestamp: time.UnixMilli(1791898239352)},
			},
		},
		{
			asset: asset.CoinMarginedFutures,
			pair:  inverseTradablePair,
			exp: []trade.Data{
				{TID: "f3cf0c33-130d-55ea-876a-aac956f2e388", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("ADA", "USD", ""), AssetType: asset.CoinMarginedFutures, Side: order.Sell, Price: 0.2351, Amount: 100, Timestamp: time.UnixMilli(1791898227546)},
				{TID: "e2c1017a-7676-574b-9f52-de2d5195b401", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("ADA", "USD", ""), AssetType: asset.CoinMarginedFutures, Side: order.Buy, Price: 0.2352, Amount: 8, Timestamp: time.UnixMilli(1791898234183)},
			},
		},
		{
			// Option trades are requested with the option's base coin
			asset: asset.Options,
			pair:  optionsTradablePair,
			exp: []trade.Data{
				{TID: "f41969b7-bb1e-5dfa-8d41-56af7fb36631", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"), AssetType: asset.Options, Side: order.Sell, Price: 40, Amount: 1.46, Timestamp: time.UnixMilli(1692899613925)},
				{TID: "7cb8afae-d5cc-5833-ad14-6d6dc08c3d32", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"), AssetType: asset.Options, Side: order.Buy, Price: 35, Amount: 0.02, Timestamp: time.UnixMilli(1692943393092)},
			},
		},
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			trades, err := e.GetRecentTrades(t.Context(), tc.pair, tc.asset)
			require.NoError(t, err, "GetRecentTrades must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, trades, "GetRecentTrades should return the pair's trades, oldest first")
				return
			}
			// A live option can go without trades
			if tc.asset != asset.Options {
				assert.NotEmpty(t, trades, "GetRecentTrades should return trades")
			}
		})
	}

	// A USDC margined futures contract is asked for by its dashed symbol. Bybit's reply for the delivered BTC-26DEC25 can
	// hold no trades, so a live run requires only that the call succeeds
	t.Run("USDC margined futures contract", func(t *testing.T) {
		t.Parallel()
		usdcFutures := currency.NewPairWithDelimiter("BTC", "26DEC25", currency.DashDelimiter)
		trades, err := e.GetRecentTrades(t.Context(), currency.NewPair(currency.BTC, currency.NewCode("26DEC25")), asset.USDCMarginedFutures)
		require.NoError(t, err, "GetRecentTrades must not error")
		if !mockTests || e.HTTPRecording {
			return
		}
		exp := []trade.Data{
			{TID: "3b24043f-00de-50cd-b131-1e34c19f7b4e", Exchange: e.Name, CurrencyPair: usdcFutures, AssetType: asset.USDCMarginedFutures, Side: order.Buy, Price: 88750.5, Amount: 0.011, Timestamp: time.UnixMilli(1766735821433)},
			{TID: "86d2fcd3-5506-5449-9bcd-2973b332b51c", Exchange: e.Name, CurrencyPair: usdcFutures, AssetType: asset.USDCMarginedFutures, Side: order.Buy, Price: 88750.5, Amount: 0.01, Timestamp: time.UnixMilli(1766735821642)},
		}
		assert.Equal(t, exp, trades, "GetRecentTrades should return the contract's trades, oldest first")
	})
	t.Run("lower case option", func(t *testing.T) {
		t.Parallel()
		ex := marketReplyInstance(t, map[string]string{"/v5/market/recent-trade?baseCoin=BTC&category=option&limit=500&symbol=BTC-2JAN27-46000-P-USDT": `{"retCode":0,"retMsg":"Success","result":{"category":"option","list":[{"execId":"265a7f36-0573-514f-b34c-c3f37994d94a","symbol":"BTC-2JAN27-46000-P-USDT","price":"1","size":"0.01","side":"Buy","time":"1798875353689","isBlockTrade":false,"mP":"0.17233316","iP":"46837.04450939","mIv":"1.0078","iv":"1.2114","seq":"87742632430"}]},"retExtInfo":{},"time":1798877277767}`})
		trades, err := ex.GetRecentTrades(t.Context(), currency.NewPairWithDelimiter("btc", "2jan27-46000-p-usdt", currency.DashDelimiter), asset.Options)
		require.NoError(t, err, "GetRecentTrades must not error")
		exp := []trade.Data{{TID: "265a7f36-0573-514f-b34c-c3f37994d94a", Exchange: ex.Name, CurrencyPair: currency.NewPairWithDelimiter("BTC", "2JAN27-46000-P-USDT", currency.DashDelimiter), AssetType: asset.Options, Side: order.Buy, Price: 1, Amount: 0.01, Timestamp: time.UnixMilli(1798875353689)}}
		assert.Equal(t, exp, trades, "GetRecentTrades should return the trades of an option named in lower case")
	})

	ex := marketReplyInstance(t, nil)
	require.NoError(t, ex.CurrencyPairs.Store(asset.Margin, &currency.PairStore{AssetEnabled: true, RequestFormat: &currency.PairFormat{Uppercase: true}, ConfigFormat: &currency.PairFormat{Uppercase: true, Delimiter: "_"}}), "Store must not error")
	_, err = ex.GetRecentTrades(t.Context(), currency.NewBTCUSDT(), asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetRecentTrades must reject an asset Bybit has no trades for")

	const spotTrades = "/v5/market/recent-trade?category=spot&limit=60&symbol=BTCUSDT"
	ex = marketReplyInstance(t, map[string]string{spotTrades: marketErrorReply})
	_, err = ex.GetRecentTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, errAPIResponse, "GetRecentTrades must return the error of a refused request")

	// Bybit's trades with the side of one left out
	ex = marketReplyInstance(t, map[string]string{spotTrades: `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[{"execId":"2290000001231863435","symbol":"BTCUSDT","price":"83486.3","size":"0.00006","side":"","time":"1791898238975","isBlockTrade":false,"isRPITrade":false,"seq":"115367841488"}]},"retExtInfo":{},"time":1791898239934}`})
	_, err = ex.GetRecentTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "GetRecentTrades must reject a trade without a side")

	// Saved trades go to the trade store, which refuses Bybit's trade with its price zeroed
	ex = marketReplyInstance(t, map[string]string{spotTrades: `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[{"execId":"2290000001231863435","symbol":"BTCUSDT","price":"0","size":"0.00006","side":"Buy","time":"1791898238975","isBlockTrade":false,"isRPITrade":false,"seq":"115367841488"}]},"retExtInfo":{},"time":1791898239934}`})
	ex.SetSaveTradeDataStatus(true)
	_, err = ex.GetRecentTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot)
	assert.ErrorContains(t, err, "received invalid trade data", "GetRecentTrades should report a trade the trade store refuses")
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, time.Time{}, time.Time{})
	require.ErrorIs(t, err, common.ErrDateUnset, "GetHistoricTrades must require a time range")
	_, err = e.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Spot, time.UnixMilli(1693087633000), time.UnixMilli(1693087632000))
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetHistoricTrades must reject a start after the end")
	// The range ends ahead of now so that live trades made while the test runs stay within it
	start, end := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), time.Now().Add(time.Hour)
	_, err = e.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Futures, start, end)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricTrades must reject an asset Bybit does not trade")

	ensureTradablePairs(t)
	for _, tc := range []struct {
		asset asset.Item
		pair  currency.Pair
		exp   []trade.Data
	}{
		{
			asset: asset.Spot,
			pair:  spotTradablePair,
			exp: []trade.Data{
				{TID: "2290000001231863435", Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Price: 83486.3, Amount: 0.00006, Timestamp: time.UnixMilli(1791898238975)},
				{TID: "2290000001231863432", Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Price: 83482.3, Amount: 0.00006, Timestamp: time.UnixMilli(1791898238959)},
				{TID: "2290000001231863417", Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Price: 83482.3, Amount: 0.014733, Timestamp: time.UnixMilli(1791898238736)},
			},
		},
		{
			asset: asset.USDTMarginedFutures,
			pair:  usdtMarginedTradablePair,
			exp: []trade.Data{
				{TID: "7edbd23b-a693-5666-8411-14f34644ad1d", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("10000LADYS", "USDT", ""), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Price: 0.000437, Amount: 136200, Timestamp: time.UnixMilli(1693087638127)},
				{TID: "dbb948b1-f6cf-5171-b419-edf96bb0889d", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("10000LADYS", "USDT", ""), AssetType: asset.USDTMarginedFutures, Side: order.Sell, Price: 0.000436, Amount: 31600, Timestamp: time.UnixMilli(1693087638098)},
			},
		},
		{
			asset: asset.USDCMarginedFutures,
			pair:  usdcMarginedTradablePair,
			exp: []trade.Data{
				{TID: "1b31198f-785d-582c-b88c-2fc8551229c5", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("ETH", "PERP", ""), AssetType: asset.USDCMarginedFutures, Side: order.Sell, Price: 2507.33, Amount: 0.01, Timestamp: time.UnixMilli(1791898239352)},
				{TID: "20788e62-3f02-58d7-9ac1-a92095126e4b", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("ETH", "PERP", ""), AssetType: asset.USDCMarginedFutures, Side: order.Sell, Price: 2507.71, Amount: 0.03, Timestamp: time.UnixMilli(1791898234331)},
			},
		},
		{
			asset: asset.CoinMarginedFutures,
			pair:  inverseTradablePair,
			exp: []trade.Data{
				{TID: "e2c1017a-7676-574b-9f52-de2d5195b401", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("ADA", "USD", ""), AssetType: asset.CoinMarginedFutures, Side: order.Buy, Price: 0.2352, Amount: 8, Timestamp: time.UnixMilli(1791898234183)},
				{TID: "f3cf0c33-130d-55ea-876a-aac956f2e388", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("ADA", "USD", ""), AssetType: asset.CoinMarginedFutures, Side: order.Sell, Price: 0.2351, Amount: 100, Timestamp: time.UnixMilli(1791898227546)},
			},
		},
		{
			asset: asset.Options,
			pair:  optionsTradablePair,
			exp: []trade.Data{
				{TID: "7cb8afae-d5cc-5833-ad14-6d6dc08c3d32", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"), AssetType: asset.Options, Side: order.Buy, Price: 35, Amount: 0.02, Timestamp: time.UnixMilli(1692943393092)},
				{TID: "f41969b7-bb1e-5dfa-8d41-56af7fb36631", Exchange: e.Name, CurrencyPair: currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"), AssetType: asset.Options, Side: order.Sell, Price: 40, Amount: 1.46, Timestamp: time.UnixMilli(1692899613925)},
			},
		},
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			trades, err := e.GetHistoricTrades(t.Context(), tc.pair, tc.asset, start, end)
			require.NoError(t, err, "GetHistoricTrades must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, trades, "GetHistoricTrades should return the pair's trades in the time range")
				return
			}
			if tc.asset != asset.Options {
				assert.NotEmpty(t, trades, "GetHistoricTrades should return the recent trades")
			}
			for i := range trades {
				assert.Truef(t, trades[i].Timestamp.After(start) && trades[i].Timestamp.Before(end), "GetHistoricTrades should return only trades within the time range, not %s", trades[i].Timestamp)
			}
		})
	}

	// A USDC margined futures contract is asked for by its dashed symbol. Bybit's reply for the delivered BTC-26DEC25 can
	// hold no trades, so a live run requires only that the call succeeds
	t.Run("USDC margined futures contract", func(t *testing.T) {
		t.Parallel()
		usdcFutures := currency.NewPairWithDelimiter("BTC", "26DEC25", currency.DashDelimiter)
		trades, err := e.GetHistoricTrades(t.Context(), currency.NewPair(currency.BTC, currency.NewCode("26DEC25")), asset.USDCMarginedFutures, start, end)
		require.NoError(t, err, "GetHistoricTrades must not error")
		if !mockTests || e.HTTPRecording {
			return
		}
		exp := []trade.Data{
			{TID: "86d2fcd3-5506-5449-9bcd-2973b332b51c", Exchange: e.Name, CurrencyPair: usdcFutures, AssetType: asset.USDCMarginedFutures, Side: order.Buy, Price: 88750.5, Amount: 0.01, Timestamp: time.UnixMilli(1766735821642)},
			{TID: "3b24043f-00de-50cd-b131-1e34c19f7b4e", Exchange: e.Name, CurrencyPair: usdcFutures, AssetType: asset.USDCMarginedFutures, Side: order.Buy, Price: 88750.5, Amount: 0.011, Timestamp: time.UnixMilli(1766735821433)},
		}
		assert.Equal(t, exp, trades, "GetHistoricTrades should return the contract's trades in the time range")
	})

	ex := marketReplyInstance(t, nil)
	require.NoError(t, ex.CurrencyPairs.Store(asset.Margin, &currency.PairStore{AssetEnabled: true, RequestFormat: &currency.PairFormat{Uppercase: true}, ConfigFormat: &currency.PairFormat{Uppercase: true, Delimiter: "_"}}), "Store must not error")
	_, err = ex.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Margin, start, end)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricTrades must reject an asset Bybit has no trades for")

	for _, tc := range []struct {
		name    string
		asset   asset.Item
		pair    currency.Pair
		replies map[string]string
		err     error
	}{
		{name: "trades refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), replies: map[string]string{"/v5/market/recent-trade?category=spot&limit=60&symbol=BTCUSDT": marketErrorReply}, err: errAPIResponse},
		{name: "trades refused for a pair in the configured format", asset: asset.Spot, pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), replies: map[string]string{"/v5/market/recent-trade?category=spot&limit=60&symbol=BTCUSDT": marketErrorReply}, err: errAPIResponse},
		{name: "option trades refused", asset: asset.Options, pair: fixtureOptionPair, replies: map[string]string{"/v5/market/recent-trade?baseCoin=BTC&category=option&limit=1000&symbol=BTC-24SEP27-170000-P-USDT": marketErrorReply}, err: errAPIResponse},
		{
			// Bybit's trades with the side of one left out
			name: "trade without a side", asset: asset.Spot, pair: currency.NewBTCUSDT(), err: order.ErrSideIsInvalid,
			replies: map[string]string{"/v5/market/recent-trade?category=spot&limit=60&symbol=BTCUSDT": `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[{"execId":"2290000001231863435","symbol":"BTCUSDT","price":"83486.3","size":"0.00006","side":"","time":"1791898238975","isBlockTrade":false,"isRPITrade":false,"seq":"115367841488"}]},"retExtInfo":{},"time":1791898239934}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := marketReplyInstance(t, tc.replies).GetHistoricTrades(t.Context(), tc.pair, tc.asset, start, end)
			assert.ErrorIs(t, err, tc.err, "GetHistoricTrades should return the error")
		})
	}

	trades, err := e.GetHistoricTrades(t.Context(), spotTradablePair, asset.Spot, time.UnixMilli(1), time.UnixMilli(2))
	require.NoError(t, err, "GetHistoricTrades must not error")
	assert.Empty(t, trades, "GetHistoricTrades should leave out trades before the time range")
	if !mockTests {
		return
	}
	trades, err = e.GetHistoricTrades(t.Context(), spotTradablePair, asset.Spot, time.UnixMilli(1791898238950), time.UnixMilli(1791898238970))
	require.NoError(t, err, "GetHistoricTrades must not error")
	if e.HTTPRecording {
		return
	}
	exp := []trade.Data{{TID: "2290000001231863432", Exchange: e.Name, CurrencyPair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Price: 83482.3, Amount: 0.00006, Timestamp: time.UnixMilli(1791898238959)}}
	assert.Equal(t, exp, trades, "GetHistoricTrades should leave out the trades on either side of the time range")
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	_, err := e.SubmitOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrSubmissionIsNil, "SubmitOrder must reject a nil order")
	_, err = e.SubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 0.001})
	require.ErrorIs(t, err, order.ErrAmountMustBeSet, "SubmitOrder must require a quote amount for a spot market buy")
	_, err = e.SubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Binary, Side: order.Buy, Type: order.Limit, Price: 1, Amount: 1})
	require.ErrorIs(t, err, asset.ErrNotSupported, "SubmitOrder must reject an asset Bybit does not trade")
	_, err = e.SubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 1, TimeInForce: order.FillOrKill})
	require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "SubmitOrder must refuse a time in force Bybit cannot honour before sending")
	// Bybit applies the account's margin mode and the symbol's leverage, so an order naming a margin type other than cash
	// for a spot order that does not borrow, or a leverage other than 1, is refused before anything is sent, while the
	// orders it can apply are placed
	refusing := newTransportTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
		assert.Failf(t, "nothing should be sent", "%s %s was sent for an order SubmitOrder refuses", r.Method, r.URL.Path)
	})
	accepting := newTransportTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
		_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{"orderId":"1321003749386327578","orderLinkId":""},"retExtInfo":{},"time":1760000000000}`)
		assert.NoError(t, err, "writing the reply should not error")
	})
	require.NoError(t, accepting.DisableRateLimiter(), "DisableRateLimiter must not error")
	for _, a := range []struct {
		asset asset.Item
		pair  currency.Pair
	}{
		{asset.Spot, currency.NewBTCUSDT()},
		{asset.USDTMarginedFutures, currency.NewBTCUSDT()},
		{asset.USDCMarginedFutures, currency.NewPair(currency.BTC, currency.PERP)},
		{asset.CoinMarginedFutures, currency.NewBTCUSD()},
		{asset.Options, currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-")},
	} {
		for name, tc := range unappliedSubmissions(refusing.Name, a.asset, a.pair) {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, err := refusing.SubmitOrder(t.Context(), tc.submit)
				assert.ErrorIs(t, err, tc.err, "SubmitOrder should refuse an order Bybit cannot apply")
			})
		}
		for name, submit := range appliedSubmissions(accepting.Name, a.asset, a.pair) {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, err := accepting.SubmitOrder(t.Context(), submit)
				assert.NoError(t, err, "SubmitOrder should place an order Bybit can apply")
			})
		}
	}
	for name, side := range sidesBothWays {
		t.Run("spot market order sided "+name, func(t *testing.T) {
			t.Parallel()
			_, err := refusing.SubmitOrder(t.Context(), &order.Submit{Exchange: refusing.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: side, Type: order.Market, Amount: 25})
			assert.ErrorIs(t, err, order.ErrSideIsInvalid, "SubmitOrder should refuse a side that trades both ways")
		})
	}
	for name, modes := range limitExitsWithoutPrice {
		t.Run("spot order with "+name, func(t *testing.T) {
			t.Parallel()
			_, err := refusing.SubmitOrder(t.Context(), &order.Submit{Exchange: refusing.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 80000, Amount: 1, RiskManagementModes: modes})
			assert.ErrorIs(t, err, errLimitPriceRequired, "SubmitOrder should refuse a limit take profit or stop loss without its limit price")
		})
	}
	t.Run("spot stop limit order without a price", func(t *testing.T) {
		t.Parallel()
		_, err := refusing.SubmitOrder(t.Context(), &order.Submit{Exchange: refusing.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.StopLimit, TriggerPrice: 75000, Amount: 1})
		assert.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder, "SubmitOrder should refuse a stop limit order without a price")
	})
	var sizedMu sync.Mutex
	sizedOrders := make(map[string]map[string]any)
	sized := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err, "reading the order should not error")
		var placed map[string]any
		assert.NoError(t, json.Unmarshal(body, &placed), "the order should decode")
		linkID, _ := placed["orderLinkId"].(string)
		sizedMu.Lock()
		sizedOrders[linkID] = placed
		sizedMu.Unlock()
		_, err = fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{"orderId":"1321003749386327576","orderLinkId":"`+linkID+`"},"retExtInfo":{},"time":1760000000000}`)
		assert.NoError(t, err, "writing the reply should not error")
	})
	require.NoError(t, sized.DisableRateLimiter(), "DisableRateLimiter must not error")
	for _, tc := range sizedSubmissions(sized.Name) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, err := sized.SubmitOrder(t.Context(), tc.submit)
			require.NoError(t, err, "SubmitOrder must not error")
			sizedMu.Lock()
			placed := sizedOrders[tc.submit.ClientOrderID]
			sizedMu.Unlock()
			require.NotNil(t, placed, "SubmitOrder must send the order")
			tc.assertSent(t, placed)
			assert.Equal(t, tc.amount, resp.Amount, "SubmitOrder should report only the base amount it sent")
			assert.Equal(t, tc.quoteAmount, resp.QuoteAmount, "SubmitOrder should report the quote amount")
		})
	}
	// A spot order trading cash, as every spot order that does not borrow does, may say so
	cash, sentCash := newRequestCapture(t, `{"retCode":0,"retMsg":"OK","result":{"orderId":"1321003749386327577","orderLinkId":""},"retExtInfo":{},"time":1760000000000}`)
	placedCash, err := cash.SubmitOrder(t.Context(), &order.Submit{Exchange: cash.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 1, Amount: 1, MarginType: margin.NoMargin})
	require.NoError(t, err, "SubmitOrder must not error for a spot order trading cash")
	assert.Equal(t, margin.NoMargin, placedCash.MarginType, "SubmitOrder should report the cash margin type it placed the order with")
	assert.JSONEq(t, `{"category":"spot","orderType":"Limit","price":"1","qty":"1","side":"Buy","symbol":"BTCUSDT","timeInForce":"GTC"}`, sentCash(), "SubmitOrder should place a spot order trading cash without borrowing")
	noOrderID := restReplyTestInstance(t, map[string]string{"/v5/order/create": `{"retCode":0,"retMsg":"OK","result":{"orderId":"","orderLinkId":"spot-test-10"},"retExtInfo":{},"time":1760000000000}`})
	_, err = noOrderID.SubmitOrder(t.Context(), &order.Submit{Exchange: noOrderID.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 1, Amount: 1, ClientOrderID: "spot-test-10"})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "SubmitOrder must not report an order placed without Bybit's order ID")
	// A spot limit order with a trigger price is placed as a TP/SL order, so it is stored as a stop limit order and its
	// cancellation names the TP/SL filter
	conditional := restReplyTestInstance(t, map[string]string{"/v5/order/create": `{"retCode":0,"retMsg":"OK","result":{"orderId":"1321003749386327599","orderLinkId":"spot-tpsl-01"},"retExtInfo":{},"time":1760000000000}`})
	submitted, err := conditional.SubmitOrder(t.Context(), &order.Submit{Exchange: conditional.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Limit, Price: 89000, Amount: 0.01, TriggerPrice: 90000, ClientOrderID: "spot-tpsl-01"})
	require.NoError(t, err, "SubmitOrder must not error for a limit order with a trigger price")
	assert.Equal(t, order.StopLimit, submitted.Type, "SubmitOrder should report a limit order with a trigger price as a stop limit order")
	stored, err := submitted.DeriveDetail(uuid.Nil())
	require.NoError(t, err, "DeriveDetail must not error")
	cancel, err := stored.DeriveCancel()
	require.NoError(t, err, "DeriveCancel must not error")
	cancelArg, err := conditional.deriveCancelOrderArguments(cancel)
	require.NoError(t, err, "deriveCancelOrderArguments must not error")
	assert.Equal(t, "tpslOrder", cancelArg.OrderFilter, "the cancellation of a stored spot conditional order should name the TP/SL filter")
	// Bybit requires a client order ID on every options order, so SubmitOrder returns the one it generated and sent
	generated, sentGenerated := newRequestCapture(t, `{"retCode":0,"retMsg":"OK","result":{"orderId":"9f1a3b5c-7d9e-4f1a-8b3c-5d7e9f1a3b5d","orderLinkId":""},"retExtInfo":{},"time":1760000000000}`)
	placed, err := generated.SubmitOrder(t.Context(), &order.Submit{Exchange: generated.Name, Pair: currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"), AssetType: asset.Options, Side: order.Sell, Type: order.Limit, Price: 500, Amount: 0.01})
	require.NoError(t, err, "SubmitOrder must not error for an options order without a client order ID")
	var optionsOrder struct {
		OrderLinkID string `json:"orderLinkId"`
	}
	require.NoError(t, json.Unmarshal([]byte(sentGenerated()), &optionsOrder), "SubmitOrder must send one request")
	assert.NotEmpty(t, optionsOrder.OrderLinkID, "SubmitOrder should send a client order ID with an options order")
	assert.Equal(t, optionsOrder.OrderLinkID, placed.ClientOrderID, "SubmitOrder should return the client order ID it sent")

	if !mockTests || e.HTTPRecording {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ensureWriteTestPairs(t)
		// A buy below the market rests on the book until it is cancelled; Bybit refuses prices too far from the market
		tick, err := e.UpdateTicker(t.Context(), spotTradablePair, asset.Spot)
		require.NoError(t, err, "UpdateTicker must not error")
		s := &order.Submit{Exchange: e.Name, Pair: spotTradablePair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: math.Floor(tick.Last * 0.97), Amount: 0.0001}
		resp, err := e.SubmitOrder(t.Context(), s)
		require.NoError(t, err, "SubmitOrder must not error")
		require.NotEmpty(t, resp.OrderID, "SubmitOrder must return the order ID")
		require.NoError(t, e.CancelOrder(t.Context(), &order.Cancel{OrderID: resp.OrderID, Pair: s.Pair, AssetType: s.AssetType}), "CancelOrder must not error")
		return
	}

	// Bybit refuses an order the account cannot pay for
	_, err = e.SubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: spotTradablePair, AssetType: asset.Spot, Side: order.Sell, Type: order.Limit, Price: 90000, Amount: 10})
	require.ErrorIs(t, err, errAPIResponse, "SubmitOrder must return Bybit's refusal")
	assert.ErrorContains(t, err, "Balance insufficient", "SubmitOrder should return Bybit's reason")
	for _, tc := range []struct {
		name   string
		submit *order.Submit
		exp    *order.SubmitResponse
	}{
		{
			name:   "spot limit",
			submit: &order.Submit{Exchange: e.Name, Pair: spotTradablePair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 1, Amount: 1, ClientOrderID: "1234"},
			exp:    &order.SubmitResponse{Exchange: e.Name, Pair: spotTradablePair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 1, Amount: 1, ClientOrderID: "1234", Status: order.New, OrderID: "1321003749386327580"},
		},
		{
			// Bybit takes a spot market buy's size in the quote currency
			name:   "spot market buy",
			submit: &order.Submit{Exchange: e.Name, Pair: spotTradablePair, AssetType: asset.Spot, Side: order.Buy, Type: order.Market, QuoteAmount: 25, ClientOrderID: "spot-buy-001"},
			exp:    &order.SubmitResponse{Exchange: e.Name, Pair: spotTradablePair, AssetType: asset.Spot, Side: order.Buy, Type: order.Market, QuoteAmount: 25, ClientOrderID: "spot-buy-001", Status: order.New, OrderID: "1321003749386327581"},
		},
		{
			// A limit take profit makes the take profit and stop loss apply to the filled quantity, Bybit's partial mode
			name: "USDT margined futures limit with take profit and stop loss",
			submit: &order.Submit{
				Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Limit, Price: 80000, Amount: 0.01, ClientOrderID: "linear-tp-001",
				RiskManagementModes: order.RiskManagementModes{
					TakeProfit: order.RiskManagement{Price: 90000, TriggerPriceType: order.MarkPrice, OrderType: order.Limit, LimitPrice: 89990},
					StopLoss:   order.RiskManagement{Price: 75000, TriggerPriceType: order.IndexPrice, OrderType: order.Market},
				},
			},
			exp: &order.SubmitResponse{Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Limit, Price: 80000, Amount: 0.01, ClientOrderID: "linear-tp-001", Status: order.New, OrderID: "c1956690-b731-4191-97c0-94b00422231b"},
		},
		{
			name:   "options market",
			submit: &order.Submit{Exchange: e.Name, Pair: optionsTradablePair, AssetType: asset.Options, Side: order.Sell, Type: order.Market, Price: 1, Amount: 1, Leverage: 1, ClientOrderID: "1234"},
			exp:    &order.SubmitResponse{Exchange: e.Name, Pair: optionsTradablePair, AssetType: asset.Options, Side: order.Sell, Type: order.Market, Price: 1, Amount: 1, Leverage: 1, ClientOrderID: "1234", Status: order.New, OrderID: "9f1a3b5c-7d9e-4f1a-8b3c-5d7e9f1a3b5c"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, err := e.SubmitOrder(t.Context(), tc.submit)
			require.NoError(t, err, "SubmitOrder must not error")
			assert.NotZero(t, resp.Date, "SubmitOrder should date the order")
			resp.Date, resp.LastUpdated = time.Time{}, time.Time{}
			assert.Equal(t, tc.exp, resp, "SubmitOrder should return Bybit's order ID with the order")
		})
	}
}

// unappliedSubmission is an order with a setting that would not take effect, with the error SubmitOrder and
// WebsocketSubmitOrder refuse it with
type unappliedSubmission struct {
	submit *order.Submit
	err    error
}

// sizedSubmission is a market order with the side, sizing and trigger fields it must send and the amounts its
// submission must report
type sizedSubmission struct {
	name   string
	submit *order.Submit
	// sent holds the side, qty, marketUnit, triggerPrice and orderFilter the order must send; it must send none of
	// those left out
	sent        map[string]string
	amount      float64
	quoteAmount float64
}

// sizedSubmissions returns market orders sized each way Bybit sizes them, for SubmitOrder and WebsocketSubmitOrder.
// Only the base amount an order sends is reported: Bybit sizes a spot market buy by its quote amount, with or without
// a trigger price, and a spot stop market buy, a sell or a futures order by its base amount
func sizedSubmissions(exchangeName string) []sizedSubmission {
	return []sizedSubmission{
		{name: "spot market buy reports no base amount", submit: &order.Submit{Exchange: exchangeName, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 0.001, QuoteAmount: 100, ClientOrderID: "sized-spot-buy"}, sent: map[string]string{"side": "Buy", "qty": "100"}, quoteAmount: 100},
		{name: "spot market buy with a trigger price reports no base amount", submit: &order.Submit{Exchange: exchangeName, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 0.001, QuoteAmount: 100, TriggerPrice: 90000, ClientOrderID: "sized-spot-triggered-buy"}, sent: map[string]string{"side": "Buy", "qty": "100", "triggerPrice": "90000", "orderFilter": "tpslOrder"}, quoteAmount: 100},
		{name: "spot market buy and bid reports no base amount", submit: &order.Submit{Exchange: exchangeName, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy | order.Bid, Type: order.Market, Amount: 0.001, QuoteAmount: 100, ClientOrderID: "sized-spot-buy-bid"}, sent: map[string]string{"side": "Buy", "qty": "100"}, quoteAmount: 100},
		{name: "spot stop market buy reports its base amount", submit: &order.Submit{Exchange: exchangeName, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.StopMarket, Amount: 0.001, QuoteAmount: 100, TriggerPrice: 90000, ClientOrderID: "sized-spot-stop-buy"}, sent: map[string]string{"side": "Buy", "qty": "0.001", "marketUnit": "baseCoin", "triggerPrice": "90000", "orderFilter": "tpslOrder"}, amount: 0.001, quoteAmount: 100},
		{name: "spot market sell reports its base amount", submit: &order.Submit{Exchange: exchangeName, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Market, Amount: 0.001, ClientOrderID: "sized-spot-sell"}, sent: map[string]string{"side": "Sell", "qty": "0.001"}, amount: 0.001},
		{name: "USDT margined futures market buy reports its base amount", submit: &order.Submit{Exchange: exchangeName, Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 0.001, ClientOrderID: "sized-futures-buy"}, sent: map[string]string{"side": "Buy", "qty": "0.001"}, amount: 0.001},
	}
}

// assertSent checks that placed, an order as sent, holds the side, sizing and trigger fields the submission must send
// and none of those it must not
func (s *sizedSubmission) assertSent(t *testing.T, placed map[string]any) {
	t.Helper()
	for _, field := range []string{"side", "qty", "marketUnit", "triggerPrice", "orderFilter"} {
		if want, ok := s.sent[field]; ok {
			assert.Equalf(t, want, placed[field], "the order should send %s %s", field, want)
		} else {
			assert.NotContainsf(t, placed, field, "the order should not send %s", field)
		}
	}
}

// limitExitsWithoutPrice holds, by name, a take profit and a stop loss that rest as limit orders but give no limit
// price, which Bybit requires for a spot order
var limitExitsWithoutPrice = map[string]order.RiskManagementModes{
	"a limit take profit without its limit price": {TakeProfit: order.RiskManagement{Price: 90000, OrderType: order.Limit}},
	"a limit stop loss without its limit price":   {StopLoss: order.RiskManagement{Price: 75000, OrderType: order.Limit}},
}

// sidesBothWays holds, by name, side masks order.Submit.Validate takes that hold a long side and a short side, so name no
// side Bybit trades
var sidesBothWays = map[string]order.Side{
	"buy and sell":   order.Buy | order.Sell,
	"buy and ask":    order.Buy | order.Ask,
	"buy and short":  order.Buy | order.Short,
	"bid and sell":   order.Bid | order.Sell,
	"bid and ask":    order.Bid | order.Ask,
	"bid and short":  order.Bid | order.Short,
	"long and sell":  order.Long | order.Sell,
	"long and ask":   order.Long | order.Ask,
	"long and short": order.Long | order.Short,
	"every side":     order.Buy | order.Sell | order.Bid | order.Ask | order.Long | order.Short,
}

// placeableOrders returns, by side and order type, an asset's order of each side order.Submit.Validate takes and each
// order type Bybit places, priced, sized and triggered as that type needs
func placeableOrders(exchangeName string, a asset.Item, pair currency.Pair) map[string]*order.Submit {
	orders := make(map[string]*order.Submit)
	for _, side := range []order.Side{order.Buy, order.Sell, order.Bid, order.Ask, order.Long, order.Short} {
		for _, orderType := range []order.Type{order.Limit, order.Market, order.StopLimit, order.Stop, order.StopMarket} {
			s := &order.Submit{Exchange: exchangeName, Pair: pair, AssetType: a, Side: side, Type: orderType, Amount: 1}
			switch orderType {
			case order.Limit:
				s.Price = 1
			case order.Market:
				// Bybit sizes a spot market buy in the quote currency
				s.QuoteAmount = 1
			case order.StopLimit:
				s.Price, s.TriggerPrice = 1, 1
			case order.Stop, order.StopMarket:
				s.TriggerPrice = 1
			}
			orders[side.Lower()+" "+orderType.Lower()] = s
		}
	}
	return orders
}

// submissionFields returns, by name, edits giving an asset's limit order one more of the fields an order.Submit carries,
// another value of its amount, price or pair, or many of those fields at once, each set to a value Bybit's Place Order
// takes or does not read
func submissionFields(a asset.Item) map[string]func(*order.Submit) {
	fields := map[string]func(*order.Submit){
		"good till cancel":                    func(s *order.Submit) { s.TimeInForce = order.GoodTillCancel },
		"post only":                           func(s *order.Submit) { s.TimeInForce = order.PostOnly },
		"good till cancel and post only":      func(s *order.Submit) { s.TimeInForce = order.GoodTillCancel | order.PostOnly },
		"immediate or cancel":                 func(s *order.Submit) { s.TimeInForce = order.ImmediateOrCancel },
		"fill or kill":                        func(s *order.Submit) { s.TimeInForce = order.FillOrKill },
		"reduce only":                         func(s *order.Submit) { s.ReduceOnly = true },
		"a client order ID":                   func(s *order.Submit) { s.ClientOrderID = "client-order-1" },
		"a client ID":                         func(s *order.Submit) { s.ClientID = "client-1" },
		"a quote amount":                      func(s *order.Submit) { s.QuoteAmount = 1 },
		"a trigger at the last price, rising": func(s *order.Submit) { s.TriggerPrice, s.StopDirection = 2, order.StopUp },
		"a trigger at the mark price, falling": func(s *order.Submit) {
			s.TriggerPrice, s.TriggerPriceType, s.StopDirection = 0.5, order.MarkPrice, order.StopDown
		},
		"a trigger at the index price": func(s *order.Submit) { s.TriggerPrice, s.TriggerPriceType = 2, order.IndexPrice },
		"a market take profit": func(s *order.Submit) {
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Price: 2, OrderType: order.Market, TriggerPriceType: order.MarkPrice}
		},
		"a limit take profit": func(s *order.Submit) {
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Price: 2, OrderType: order.Limit, LimitPrice: 2}
		},
		"a market stop loss": func(s *order.Submit) {
			s.RiskManagementModes.StopLoss = order.RiskManagement{Price: 0.5, OrderType: order.Market, TriggerPriceType: order.IndexPrice}
		},
		"a limit stop loss": func(s *order.Submit) {
			s.RiskManagementModes.StopLoss = order.RiskManagement{Price: 0.5, OrderType: order.Limit, LimitPrice: 0.5}
		},
		"borrowing":          func(s *order.Submit) { s.AutoBorrow = true },
		"repaying":           func(s *order.Submit) { s.AutoRepay = true },
		"its fees retrieved": func(s *order.Submit) { s.RetrieveFees, s.RetrieveFeeDelay = true, time.Second },
		"an end time":        func(s *order.Submit) { s.EndTime = time.Unix(1760000000, 0) },
		"price tracking": func(s *order.Submit) {
			s.TrackingMode, s.TrackingValue, s.LimitTrackingMode, s.LimitTrackingValue = order.Distance, 1, order.Percentage, 1
		},
		"RFQ disabled":         func(s *order.Submit) { s.RFQDisabled = true },
		"a slippage tolerance": func(s *order.Submit) { s.SlippageTolerance = 0.01 },
		"a larger amount":      func(s *order.Submit) { s.Amount = 2 },
		"a smaller amount":     func(s *order.Submit) { s.Amount = 0.01 },
		"a higher price":       func(s *order.Submit) { s.Price = 80000 },
		"a lower price":        func(s *order.Submit) { s.Price = 0.5 },
		"a trigger at its own price": func(s *order.Submit) {
			s.TriggerPrice = s.Price
		},
		"a take profit and a stop loss": func(s *order.Submit) {
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Price: 2, OrderType: order.Market}
			s.RiskManagementModes.StopLoss = order.RiskManagement{Price: 0.5, OrderType: order.Market}
		},
		"many fields at once": func(s *order.Submit) {
			s.Amount, s.Price, s.QuoteAmount = 2, 80000, 1
			s.TimeInForce, s.ReduceOnly, s.ClientOrderID, s.ClientID = order.ImmediateOrCancel, true, "client-order-1", "client-1"
			s.TriggerPrice, s.TriggerPriceType, s.StopDirection = 70000, order.MarkPrice, order.StopDown
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Price: 90000, OrderType: order.Limit, LimitPrice: 90000}
			s.RiskManagementModes.StopLoss = order.RiskManagement{Price: 60000, OrderType: order.Market, TriggerPriceType: order.IndexPrice}
			s.AutoRepay, s.RetrieveFees, s.RetrieveFeeDelay, s.EndTime = true, true, time.Second, time.Unix(1760000000, 0)
			s.TrackingMode, s.TrackingValue, s.LimitTrackingMode, s.LimitTrackingValue = order.Distance, 1, order.Percentage, 1
			s.RFQDisabled, s.SlippageTolerance = true, 0.01
		},
	}
	if a == asset.Spot {
		fields["a pair quoted in USDC"] = func(s *order.Submit) { s.Pair = currency.NewPair(currency.BTC, currency.USDC) }
		fields["a take profit limit price but no order type"] = func(s *order.Submit) {
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Price: 2, LimitPrice: 2}
		}
		fields["a stop loss limit price but no order type"] = func(s *order.Submit) {
			s.RiskManagementModes.StopLoss = order.RiskManagement{Price: 0.5, LimitPrice: 0.5}
		}
		fields["take profit and stop loss limit prices but no order types"] = func(s *order.Submit) {
			s.RiskManagementModes.TakeProfit = order.RiskManagement{Price: 2, LimitPrice: 2}
			s.RiskManagementModes.StopLoss = order.RiskManagement{Price: 0.5, LimitPrice: 0.5}
		}
	}
	return fields
}

// unappliedSubmissions returns, by name, an asset's orders with a setting Bybit would not apply. Those naming a margin
// type or a leverage are buy and sell limit orders with every margin type but cash for a spot order that does not borrow,
// and with a leverage other than 1; an order of each side and order type, and buy and sell limit orders with each of
// submissionFields, with a margin type and with a leverage of 2; and orders Bybit also refuses for another reason, which
// get the same refusal. The rest are an order of each side and order type with risk settings that would not take effect
// on it, and one of each type that fills at market with a slippage tolerance
func unappliedSubmissions(exchangeName string, a asset.Item, pair currency.Pair) map[string]unappliedSubmission {
	orders := make(map[string]unappliedSubmission)
	add := func(name string, edit func(*order.Submit), err error) {
		for _, side := range []order.Side{order.Buy, order.Sell} {
			s := &order.Submit{Exchange: exchangeName, Pair: pair, AssetType: a, Side: side, Type: order.Limit, Price: 1, Amount: 1}
			edit(s)
			orders[a.String()+" "+side.Lower()+" order "+name] = unappliedSubmission{submit: s, err: err}
		}
	}
	modes := []margin.Type{margin.Isolated | margin.Multi, margin.NoMargin | margin.Multi, margin.NoMargin | margin.Isolated, margin.NoMargin | margin.SpotIsolated}
	for mode := margin.Type(1); mode != 0; mode <<= 1 {
		if mode != margin.NoMargin || a != asset.Spot {
			modes = append(modes, mode)
		}
	}
	for _, mode := range modes {
		add(fmt.Sprintf("with margin type %s (%d)", mode, mode), func(s *order.Submit) { s.MarginType = mode }, margin.ErrMarginTypeUnsupported)
	}
	add("with margin type multi, borrowing", func(s *order.Submit) { s.MarginType, s.AutoBorrow = margin.Multi, true }, margin.ErrMarginTypeUnsupported)
	add("with margin type no margin, borrowing", func(s *order.Submit) { s.MarginType, s.AutoBorrow = margin.NoMargin, true }, margin.ErrMarginTypeUnsupported)
	for _, leverage := range []float64{0.5, 1.5, 2, 10, 1234, -1, math.NaN(), math.Inf(1), math.Inf(-1), 1.001, 0.999, 1.00000001, 0.99999999, math.Nextafter(1, 2), math.Nextafter(1, 0)} {
		add(fmt.Sprintf("with leverage %v", leverage), func(s *order.Submit) { s.Leverage = leverage }, order.ErrSubmitLeverageNotSupported)
		if a == asset.Spot {
			add(fmt.Sprintf("with leverage %v, borrowing", leverage), func(s *order.Submit) { s.Leverage, s.AutoBorrow = leverage, true }, order.ErrSubmitLeverageNotSupported)
			add(fmt.Sprintf("with leverage %v, trading cash", leverage), func(s *order.Submit) { s.Leverage, s.MarginType = leverage, margin.NoMargin }, order.ErrSubmitLeverageNotSupported)
		}
	}
	for shape, placeable := range placeableOrders(exchangeName, a, pair) {
		isolated, leveraged := *placeable, *placeable
		isolated.MarginType, leveraged.Leverage = margin.Isolated, 2
		orders[a.String()+" "+shape+" order with margin type isolated"] = unappliedSubmission{submit: &isolated, err: margin.ErrMarginTypeUnsupported}
		orders[a.String()+" "+shape+" order with leverage 2"] = unappliedSubmission{submit: &leveraged, err: order.ErrSubmitLeverageNotSupported}
		refuse := func(name string, modes order.RiskManagementModes, err error) {
			refused := *placeable
			refused.RiskManagementModes = modes
			orders[a.String()+" "+shape+" order with "+name] = unappliedSubmission{submit: &refused, err: err}
		}
		for name, stopEntry := range map[string]order.RiskManagement{
			"a stop entry enabled": {Enabled: true}, "a stop entry trigger type": {TriggerPriceType: order.MarkPrice}, "a stop entry price": {Price: 1},
			"a stop entry limit price": {LimitPrice: 1}, "a stop entry order type": {OrderType: order.Market},
		} {
			refuse(name, order.RiskManagementModes{StopEntry: stopEntry}, errStopEntryUnsupported)
		}
		for name, exit := range map[string]order.RiskManagement{
			"is enabled":                 {Enabled: true},
			"is enabled at market":       {Enabled: true, OrderType: order.Market},
			"has a limit price":          {LimitPrice: 1},
			"has a limit type and price": {OrderType: order.Limit, LimitPrice: 1},
		} {
			refuse("a take profit that "+name+" but has no trigger price", order.RiskManagementModes{TakeProfit: exit}, errTriggerPriceRequired)
			refuse("a stop loss that "+name+" but has no trigger price", order.RiskManagementModes{StopLoss: exit}, errTriggerPriceRequired)
		}
		takeProfit, stopLoss := order.RiskManagement{Price: 2, OrderType: order.Limit, LimitPrice: 2}, order.RiskManagement{Price: 0.5, OrderType: order.Limit, LimitPrice: 0.5}
		if a.IsFutures() {
			refuse("a limit take profit in Full mode", order.RiskManagementModes{Mode: "Full", TakeProfit: takeProfit}, errPartialModeRequired)
			refuse("a limit stop loss in Full mode", order.RiskManagementModes{Mode: "Full", StopLoss: stopLoss}, errPartialModeRequired)
			for _, exitType := range []order.Type{order.UnknownType, order.Market} {
				otherTakeProfit, otherStopLoss := takeProfit, stopLoss
				otherTakeProfit.OrderType, otherStopLoss.OrderType = exitType, exitType
				refuse(fmt.Sprintf("a limit price on a take profit of type %s", exitType), order.RiskManagementModes{TakeProfit: otherTakeProfit}, errLimitTypeRequired)
				refuse(fmt.Sprintf("a limit price on a stop loss of type %s", exitType), order.RiskManagementModes{StopLoss: otherStopLoss}, errLimitTypeRequired)
				refuse(fmt.Sprintf("a limit stop loss and a limit price on a take profit of type %s", exitType), order.RiskManagementModes{TakeProfit: otherTakeProfit, StopLoss: stopLoss}, errLimitTypeRequired)
				refuse(fmt.Sprintf("a limit take profit and a limit price on a stop loss of type %s", exitType), order.RiskManagementModes{TakeProfit: takeProfit, StopLoss: otherStopLoss}, errLimitTypeRequired)
			}
		} else {
			for _, mode := range []string{"Full", "Partial"} {
				refuse(mode+" mode", order.RiskManagementModes{Mode: mode}, errTakeProfitStopLossModeUnsupported)
				refuse("a limit take profit in "+mode+" mode", order.RiskManagementModes{Mode: mode, TakeProfit: takeProfit}, errTakeProfitStopLossModeUnsupported)
			}
		}
		if placeable.Type != order.Limit && placeable.Type != order.StopLimit {
			tolerant := *placeable
			tolerant.SlippageTolerance = 0.001
			orders[a.String()+" "+shape+" order with a slippage tolerance"] = unappliedSubmission{submit: &tolerant, err: errSlippageToleranceUnsupported}
		}
	}
	addEach := func(name string, edit func(*order.Submit)) {
		for _, side := range []order.Side{order.Buy, order.Sell} {
			isolated := &order.Submit{Exchange: exchangeName, Pair: pair, AssetType: a, Side: side, Type: order.Limit, Price: 1, Amount: 1, MarginType: margin.Isolated}
			leveraged := &order.Submit{Exchange: exchangeName, Pair: pair, AssetType: a, Side: side, Type: order.Limit, Price: 1, Amount: 1, Leverage: 2}
			edit(isolated)
			edit(leveraged)
			orders[a.String()+" "+side.Lower()+" order with "+name+" and margin type isolated"] = unappliedSubmission{submit: isolated, err: margin.ErrMarginTypeUnsupported}
			orders[a.String()+" "+side.Lower()+" order with "+name+" and leverage 2"] = unappliedSubmission{submit: leveraged, err: order.ErrSubmitLeverageNotSupported}
		}
	}
	for name, edit := range submissionFields(a) {
		addEach(name, edit)
	}
	addEach("a time in force Bybit cannot honour", func(s *order.Submit) { s.TimeInForce = order.GoodTillDay })
	addEach("an order type Bybit does not place", func(s *order.Submit) { s.Type = order.TrailingStop })
	addEach("a stop limit type but no trigger price", func(s *order.Submit) { s.Type = order.StopLimit })
	addEach("a take profit order type Bybit does not take", func(s *order.Submit) {
		s.RiskManagementModes.TakeProfit = order.RiskManagement{Price: 2, OrderType: order.TrailingStop}
	})
	return orders
}

// appliedSubmissions returns, by name, an asset's orders naming a margin type or a leverage Bybit applies: buy and sell
// limit orders with a leverage of 1, and for spot borrowing or trading cash, with or without that leverage; an order of
// each side and order type with a leverage of 1, and for spot borrowing or trading cash; and buy and sell limit orders
// with each of submissionFields, with a leverage of 1, and for spot trading cash
func appliedSubmissions(exchangeName string, a asset.Item, pair currency.Pair) map[string]*order.Submit {
	orders := make(map[string]*order.Submit)
	add := func(name string, edit func(*order.Submit)) {
		for _, side := range []order.Side{order.Buy, order.Sell} {
			s := &order.Submit{Exchange: exchangeName, Pair: pair, AssetType: a, Side: side, Type: order.Limit, Price: 1, Amount: 1}
			edit(s)
			orders[a.String()+" "+side.Lower()+" order "+name] = s
		}
	}
	add("with leverage 1", func(s *order.Submit) { s.Leverage = 1 })
	if a == asset.Spot {
		add("borrowing", func(s *order.Submit) { s.AutoBorrow = true })
		add("borrowing with leverage 1", func(s *order.Submit) { s.AutoBorrow, s.Leverage = true, 1 })
		add("trading cash", func(s *order.Submit) { s.MarginType = margin.NoMargin })
		add("trading cash with leverage 1", func(s *order.Submit) { s.MarginType, s.Leverage = margin.NoMargin, 1 })
	}
	for shape, placeable := range placeableOrders(exchangeName, a, pair) {
		unlevered := *placeable
		unlevered.Leverage = 1
		orders[a.String()+" "+shape+" order with leverage 1"] = &unlevered
		if a == asset.Spot {
			cash, borrowing := *placeable, *placeable
			cash.MarginType, borrowing.AutoBorrow = margin.NoMargin, true
			orders[a.String()+" "+shape+" order trading cash"] = &cash
			orders[a.String()+" "+shape+" order borrowing"] = &borrowing
		}
	}
	for name, edit := range submissionFields(a) {
		for _, side := range []order.Side{order.Buy, order.Sell} {
			unlevered := &order.Submit{Exchange: exchangeName, Pair: pair, AssetType: a, Side: side, Type: order.Limit, Price: 1, Amount: 1, Leverage: 1}
			edit(unlevered)
			orders[a.String()+" "+side.Lower()+" order with "+name+" and leverage 1"] = unlevered
			// A spot order trading cash may not borrow
			if a == asset.Spot && name != "borrowing" {
				cash := &order.Submit{Exchange: exchangeName, Pair: pair, AssetType: a, Side: side, Type: order.Limit, Price: 1, Amount: 1, MarginType: margin.NoMargin}
				edit(cash)
				orders[a.String()+" "+side.Lower()+" order with "+name+" and trading cash"] = cash
			}
		}
	}
	return orders
}

func TestWebsocketOrderEntrySupported(t *testing.T) {
	t.Parallel()
	// Bybit's websocket order entry trades spot, USDT and USDC contracts, inverse contracts and options
	for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, websocketOrderEntrySupported(a), "websocketOrderEntrySupported should accept %s", a)
		})
	}
	// Bybit's websocket order entry does not take spread trading, nor assets the exchange does not trade
	for _, a := range []asset.Item{asset.Spread, asset.Margin, asset.Futures} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, websocketOrderEntrySupported(a), common.ErrFunctionNotSupported, "websocketOrderEntrySupported should refuse %s", a)
		})
	}
}

// unpricedChange is a change of an order's take profit and stop loss mode and of its three trigger types, without the
// prices they apply to, and what an amendment sends for it
type unpricedChange struct {
	change *order.Modify
	sent   map[string]any
}

// unpricedChanges returns, by name, a change for each of two trigger types of the stop loss, so that each of the three
// types differs from each other one in at least one change
func unpricedChanges() map[string]unpricedChange {
	changes := make(map[string]unpricedChange)
	for stopLossType, name := range map[order.PriceType]string{order.IndexPrice: "IndexPrice", order.MarkPrice: "MarkPrice"} {
		changes["mode and trigger types alone, the stop loss's "+name] = unpricedChange{
			change: &order.Modify{
				OrderID: "c1956690-b731-4191-97c0-94b00422231b", AssetType: asset.USDTMarginedFutures, Pair: currency.NewBTCUSDT(), TriggerPriceType: order.IndexPrice,
				RiskManagementModes: order.RiskManagementModes{Mode: "Partial", TakeProfit: order.RiskManagement{TriggerPriceType: order.MarkPrice}, StopLoss: order.RiskManagement{TriggerPriceType: stopLossType}},
			},
			sent: map[string]any{
				"category": "linear", "symbol": "BTCUSDT", "orderId": "c1956690-b731-4191-97c0-94b00422231b", "triggerBy": "IndexPrice", "tpTriggerBy": "MarkPrice", "slTriggerBy": name, "tpslMode": "Partial",
			},
		}
	}
	return changes
}

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.ModifyOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrModifyOrderIsNil, "ModifyOrder must reject a nil modification")
	_, err = e.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Price: 1})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "ModifyOrder must require an order ID or client order ID")

	if !mockTests || e.HTTPRecording {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ensureWriteTestPairs(t)
		_, err = e.ModifyOrder(t.Context(), &order.Modify{OrderID: "1234", Type: order.Limit, Side: order.Buy, AssetType: asset.Spot, Pair: spotTradablePair, Price: 1234, Amount: 0.15})
		require.ErrorIs(t, err, order.ErrOrderNotFound, "ModifyOrder must report an unknown order as not found")
		return
	}

	for name, tc := range unpricedChanges() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestCapture(t, `{"retCode":0,"retMsg":"OK","result":{"orderId":"c1956690-b731-4191-97c0-94b00422231b","orderLinkId":""},"retExtInfo":{},"time":1760000000000}`)
			_, err := ex.ModifyOrder(t.Context(), tc.change)
			require.NoError(t, err, "ModifyOrder must not error")
			var body map[string]any
			require.NoError(t, json.Unmarshal([]byte(sent()), &body), "ModifyOrder must send one request")
			assert.Equal(t, tc.sent, body, "ModifyOrder should send the mode and trigger types without their prices")
		})
	}

	// A filled order can no longer be amended
	_, err = e.ModifyOrder(t.Context(), &order.Modify{Exchange: e.Name, OrderID: "c1956690-b731-4191-97c0-94b00422231b", AssetType: asset.USDTMarginedFutures, Pair: currency.NewBTCUSDT(), Price: 82000})
	require.ErrorIs(t, err, order.ErrOrderNotFound, "ModifyOrder must report an order Bybit cannot find")
	for _, tc := range []struct {
		name   string
		modify *order.Modify
		exp    *order.ModifyResponse
	}{
		{
			name:   "options by order ID",
			modify: &order.Modify{Exchange: e.Name, OrderID: "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a", Type: order.Limit, Side: order.Buy, AssetType: asset.Options, Pair: optionsTradablePair, Price: 1234, Amount: 0.15},
			exp:    &order.ModifyResponse{Exchange: e.Name, OrderID: "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a", Type: order.Limit, Side: order.Buy, AssetType: asset.Options, Pair: optionsTradablePair, Price: 1234, Amount: 0.15},
		},
		{
			// Each trigger type is sent with the price it applies to; Bybit returns the order ID of a client order ID
			name: "USDT margined futures by client order ID",
			modify: &order.Modify{
				Exchange: e.Name, ClientOrderID: "linear-tp-001", AssetType: asset.USDTMarginedFutures, Pair: currency.NewBTCUSDT(), Price: 81000, Amount: 2,
				TriggerPrice: 80500, TriggerPriceType: order.IndexPrice,
				RiskManagementModes: order.RiskManagementModes{
					TakeProfit: order.RiskManagement{Price: 90000, TriggerPriceType: order.MarkPrice, OrderType: order.Limit, LimitPrice: 89990},
					StopLoss:   order.RiskManagement{Price: 75000, LimitPrice: 74990},
				},
			},
			exp: &order.ModifyResponse{Exchange: e.Name, OrderID: "c1956690-b731-4191-97c0-94b00422231b", ClientOrderID: "linear-tp-001", AssetType: asset.USDTMarginedFutures, Pair: currency.NewBTCUSDT(), Price: 81000, Amount: 2, TriggerPrice: 80500},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, err := e.ModifyOrder(t.Context(), tc.modify)
			require.NoError(t, err, "ModifyOrder must not error")
			assert.Equal(t, tc.exp, resp, "ModifyOrder should return the amended order")
		})
	}
}

func TestCancelOrder(t *testing.T) {
	t.Parallel()
	err := e.CancelOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelOrder must reject a nil cancellation")
	err = e.CancelOrder(t.Context(), &order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelOrder must require an order ID or client order ID")
	err = e.CancelOrder(t.Context(), &order.Cancel{OrderID: "1321003749386327552", AssetType: asset.Spot})
	require.ErrorIs(t, err, order.ErrPairIsEmpty, "CancelOrder must require a pair")
	// A spot conditional order placed with Bybit's StopOrder filter reads back as a stop order, as a TP/SL order does, so
	// a stop order Bybit cannot find among TP/SL orders is looked for among conditional orders, and then among ordinary
	// orders, which either joins when it triggers
	for _, tc := range []struct {
		name    string
		cancel  *order.Cancel
		found   string
		filters []string
		err     error
	}{
		{name: "a TP/SL order", cancel: &order.Cancel{AssetType: asset.Spot, Pair: currency.NewBTCUSDT(), OrderID: "1", Type: order.StopLimit}, found: "tpslOrder", filters: []string{"tpslOrder"}},
		{name: "a conditional order", cancel: &order.Cancel{AssetType: asset.Spot, Pair: currency.NewBTCUSDT(), OrderID: "1", Type: order.StopMarket}, found: "StopOrder", filters: []string{"tpslOrder", "StopOrder"}},
		{name: "a triggered stop order", cancel: &order.Cancel{AssetType: asset.Spot, Pair: currency.NewBTCUSDT(), OrderID: "1", Type: order.StopLimit}, found: "Order", filters: []string{"tpslOrder", "StopOrder", "Order"}},
		{name: "a stop order under no filter", cancel: &order.Cancel{AssetType: asset.Spot, Pair: currency.NewBTCUSDT(), OrderID: "1", Type: order.StopLimit}, filters: []string{"tpslOrder", "StopOrder", "Order"}, err: order.ErrOrderNotFound},
		{name: "a plain spot order", cancel: &order.Cancel{AssetType: asset.Spot, Pair: currency.NewBTCUSDT(), OrderID: "1", Type: order.Limit}, filters: []string{""}, err: order.ErrOrderNotFound},
		{name: "a futures stop order", cancel: &order.Cancel{AssetType: asset.USDTMarginedFutures, Pair: currency.NewBTCUSDT(), OrderID: "1", Type: order.StopMarket}, filters: []string{""}, err: order.ErrOrderNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var filters []string
			ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					OrderFilter string `json:"orderFilter"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "decoding the cancellation should not error")
				mu.Lock()
				filters = append(filters, body.OrderFilter)
				mu.Unlock()
				reply := `{"retCode":110001,"retMsg":"Order does not exist","result":{},"retExtInfo":{},"time":1760000000000}`
				if tc.found != "" && body.OrderFilter == tc.found {
					reply = `{"retCode":0,"retMsg":"OK","result":{"orderId":"1","orderLinkId":""},"retExtInfo":{},"time":1760000000000}`
				}
				_, err := fmt.Fprint(w, reply)
				assert.NoError(t, err, "writing the reply should not error")
			})
			require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
			assert.ErrorIs(t, ex.CancelOrder(t.Context(), tc.cancel), tc.err, "CancelOrder should return the outcome of the cancellation Bybit found")
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, tc.filters, filters, "CancelOrder should look for the order under each filter it can have")
		})
	}

	if !mockTests || e.HTTPRecording {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ensureWriteTestPairs(t)
		err = e.CancelOrder(t.Context(), &order.Cancel{Exchange: e.Name, AssetType: asset.USDTMarginedFutures, Pair: usdtMarginedTradablePair, OrderID: "1234"})
		require.ErrorIs(t, err, order.ErrOrderNotFound, "CancelOrder must report an unknown order as not found")
		return
	}

	// A filled order can no longer be cancelled
	err = e.CancelOrder(t.Context(), &order.Cancel{Exchange: e.Name, AssetType: asset.USDTMarginedFutures, Pair: currency.NewBTCUSDT(), OrderID: "c1956690-b731-4191-97c0-94b00422231b"})
	require.ErrorIs(t, err, order.ErrOrderNotFound, "CancelOrder must report an order Bybit cannot find")
	ctx := t.Context()
	for _, tc := range []struct {
		name   string
		cancel *order.Cancel
	}{
		{name: "spot", cancel: &order.Cancel{Exchange: e.Name, AssetType: asset.Spot, Pair: spotTradablePair, OrderID: "1321003749386327552"}},
		{name: "spot by client order ID", cancel: &order.Cancel{Exchange: e.Name, AssetType: asset.Spot, Pair: spotTradablePair, ClientOrderID: "spot-test-01"}},
		{name: "USDT margined futures", cancel: &order.Cancel{Exchange: e.Name, AssetType: asset.USDTMarginedFutures, Pair: usdtMarginedTradablePair, OrderID: "fd4300ae-7847-404e-b947-b46980a4d140"}},
		{name: "USDC margined futures", cancel: &order.Cancel{Exchange: e.Name, AssetType: asset.USDCMarginedFutures, Pair: usdcMarginedTradablePair, OrderID: "9a3c6f8e-5d21-4b7a-8c3e-1f2d4a6b8c90"}},
		{name: "coin margined futures", cancel: &order.Cancel{Exchange: e.Name, AssetType: asset.CoinMarginedFutures, Pair: inverseTradablePair, OrderID: "8e1a2b3c-4d5e-4f60-8172-93a4b5c6d7e8"}},
		{name: "options", cancel: &order.Cancel{Exchange: e.Name, AssetType: asset.Options, Pair: optionsTradablePair, OrderID: "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, e.CancelOrder(ctx, tc.cancel), "CancelOrder should not error for %s", tc.name)
		})
	}
}

func TestCancelWithStopOrderFallback(t *testing.T) {
	t.Parallel()
	notFound := &APIError{Code: 170213, Message: "Order does not exist."}
	for _, tc := range []struct {
		name    string
		filter  string
		replies map[string]error
		filters []string
		err     error
	}{
		{name: "a TP/SL order", filter: "tpslOrder", filters: []string{"tpslOrder"}},
		{name: "a conditional order", filter: "tpslOrder", replies: map[string]error{"tpslOrder": notFound}, filters: []string{"tpslOrder", "StopOrder"}},
		{name: "a triggered order", filter: "tpslOrder", replies: map[string]error{"tpslOrder": notFound, "StopOrder": notFound}, filters: []string{"tpslOrder", "StopOrder", "Order"}},
		{name: "a triggered order cancellation failing", filter: "tpslOrder", replies: map[string]error{"tpslOrder": notFound, "StopOrder": notFound, "Order": context.DeadlineExceeded}, filters: []string{"tpslOrder", "StopOrder", "Order"}, err: context.DeadlineExceeded},
		{name: "an order under no filter", filter: "tpslOrder", replies: map[string]error{"tpslOrder": notFound, "StopOrder": notFound, "Order": notFound}, filters: []string{"tpslOrder", "StopOrder", "Order"}, err: order.ErrOrderNotFound},
		{name: "a conditional order cancellation failing", filter: "tpslOrder", replies: map[string]error{"tpslOrder": notFound, "StopOrder": context.DeadlineExceeded}, filters: []string{"tpslOrder", "StopOrder"}, err: context.DeadlineExceeded},
		{name: "a TP/SL order cancellation failing otherwise", filter: "tpslOrder", replies: map[string]error{"tpslOrder": context.DeadlineExceeded}, filters: []string{"tpslOrder"}, err: context.DeadlineExceeded},
		{name: "an order not found without the TP/SL filter", replies: map[string]error{"": notFound}, filters: []string{""}, err: order.ErrOrderNotFound},
		{name: "a conditional order not found", filter: "StopOrder", replies: map[string]error{"StopOrder": notFound}, filters: []string{"StopOrder"}, err: order.ErrOrderNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var filters []string
			send := func(_ context.Context, r *CancelOrderRequest) (*OrderResponse, error) {
				filters = append(filters, r.OrderFilter)
				return &OrderResponse{}, tc.replies[r.OrderFilter]
			}
			err := cancelWithStopOrderFallback(t.Context(), &CancelOrderRequest{OrderFilter: tc.filter}, send)
			assert.ErrorIs(t, err, tc.err, "cancelWithStopOrderFallback should return the last cancellation's outcome")
			assert.Equal(t, tc.filters, filters, "cancelWithStopOrderFallback should resend only a TP/SL cancellation Bybit finds no order for")
		})
	}
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()
	noCancellations, err := e.CancelBatchOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelBatchOrders must reject no cancellations")
	assert.Nil(t, noCancellations, "CancelBatchOrders should return no response for no cancellations")
	for _, tc := range []struct {
		name   string
		cancel order.Cancel
		err    error
	}{
		{name: "an order without an ID", cancel: order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot}, err: order.ErrOrderIDNotSet},
		{name: "an order without a pair", cancel: order.Cancel{OrderID: "1321003749386327552", AssetType: asset.Spot}, err: order.ErrPairIsEmpty},
		{name: "an order without an asset", cancel: order.Cancel{OrderID: "1321003749386327552", Pair: currency.NewBTCUSDT()}, err: order.ErrAssetNotSet},
		{name: "an asset Bybit does not trade", cancel: order.Cancel{OrderID: "1321003749386327552", Pair: currency.NewBTCUSDT(), AssetType: asset.Margin}, err: asset.ErrNotSupported},
		{name: "an order of an asset Bybit does not trade without an ID", cancel: order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.Margin}, err: order.ErrOrderIDNotSet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, err := e.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1321003749386327552", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot}, tc.cancel})
			require.ErrorIsf(t, err, tc.err, "CancelBatchOrders must reject %s before sending anything", tc.name)
			assert.Nilf(t, resp, "CancelBatchOrders should return no response when it rejects %s", tc.name)
		})
	}
	option := currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-")
	unwritable, err := noRequestFormatTestInstance(t, asset.Options).CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "3f8a2c1e-5b7d-4e9f-a1c3-5e7f9a1b3c01", Pair: option, AssetType: asset.Options}})
	require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "CancelBatchOrders must not send an order whose symbol it cannot write")
	assert.Nil(t, unwritable, "CancelBatchOrders should return no response for an order whose symbol it cannot write")
	t.Run("an unwritable option after a spot order", func(t *testing.T) {
		t.Parallel()
		// The per-order checks come before the batch checks, so an unwritable symbol is reported ahead of a mixed list
		resp, err := noRequestFormatTestInstance(t, asset.Options).CancelBatchOrders(t.Context(), []order.Cancel{
			{OrderID: "1321003749386327552", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot},
			{OrderID: "3f8a2c1e-5b7d-4e9f-a1c3-5e7f9a1b3c01", Pair: option, AssetType: asset.Options},
		})
		require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "CancelBatchOrders must report an unwritable symbol ahead of a mixed list")
		assert.Nil(t, resp, "CancelBatchOrders should return no response for a list it refuses")
	})
	t.Run("a margin order whose symbol can be written, after spot and USDT margined orders", func(t *testing.T) {
		t.Parallel()
		ex := newTransportTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "nothing should be sent", "%s %s was sent for a list CancelBatchOrders refuses", r.Method, r.URL.Path)
		})
		format := &currency.PairFormat{Uppercase: true}
		require.NoError(t, ex.CurrencyPairs.Store(asset.Margin, &currency.PairStore{ConfigFormat: format, RequestFormat: format}), "Store must not error")
		resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{
			{OrderID: "1321003749386327552", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot},
			{OrderID: "fd4300ae-7847-404e-b947-b46980a4d140", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures},
			{OrderID: "1321003749386327589", Pair: currency.NewBTCUSDT(), AssetType: asset.Margin},
		})
		require.ErrorIs(t, err, asset.ErrNotSupported, "CancelBatchOrders must refuse an asset Bybit cannot cancel in a batch ahead of a mixed list")
		assert.Nil(t, resp, "CancelBatchOrders should return no response for a list it refuses")
	})
	refused, err := restReplyTestInstance(t, nil).CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "3f8a2c1e-5b7d-4e9f-a1c3-5e7f9a1b3c01", Pair: option, AssetType: asset.Options}})
	require.ErrorIs(t, err, errAPIResponse, "CancelBatchOrders must return Bybit's refusal")
	assert.Nil(t, refused, "CancelBatchOrders should return no response when Bybit refuses the request")
	// Bybit gives one result and one outcome for each order, so a reply that leaves one out cannot be matched to them
	short := restReplyTestInstance(t, map[string]string{"/v5/order/cancel-batch": `{"retCode":0,"retMsg":"OK","result":{"list":[{"category":"option","symbol":"BTC-26NOV24-92000-C","orderId":"3f8a2c1e-5b7d-4e9f-a1c3-5e7f9a1b3c01","orderLinkId":""}]},"retExtInfo":{"list":[{"code":0,"msg":"OK"}]},"time":1760000000000}`})
	unmatched, err := short.CancelBatchOrders(t.Context(), []order.Cancel{
		{OrderID: "3f8a2c1e-5b7d-4e9f-a1c3-5e7f9a1b3c01", Pair: option, AssetType: asset.Options},
		{OrderID: "3f8a2c1e-5b7d-4e9f-a1c3-5e7f9a1b3c02", Pair: option, AssetType: asset.Options},
	})
	require.ErrorIs(t, err, errBatchOutcomeMismatch, "CancelBatchOrders must reject a reply that leaves out some of its orders")
	assert.Nil(t, unmatched, "CancelBatchOrders should return no response for a reply it cannot match to its orders")
	// A request carries at most 5 options, or 10 orders of any other category: Bybit's limit for options and spot, and the
	// order budget's for linear and inverse. A full batch is one request, and a list with one order more, or with orders
	// of two categories, is refused with nothing sent. IDs starting gct- are client order IDs, an order ID and a client
	// order ID joined by | name one order by both, and a client order ID after a bare | names one alone. Bybit refuses the
	// orders at the refused positions with the code and message given
	spotOrder := order.Cancel{OrderID: "1321003749386327588", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot}
	futuresOrder := order.Cancel{OrderID: "fd4300ae-7847-404e-b947-b46980a4d140", Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures}
	marginOrder := order.Cancel{OrderID: "1321003749386327589", Pair: currency.NewBTCUSDT(), AssetType: asset.Margin}
	usdcPerpetual := currency.NewPairWithDelimiter("BTC", "PERP", "-")
	usdcFuturesOrders := func(n int) []order.Cancel {
		orders := make([]order.Cancel, n)
		for i := range orders {
			orders[i] = order.Cancel{OrderID: "c" + strconv.Itoa(i), Pair: usdcPerpetual, AssetType: asset.USDCMarginedFutures}
		}
		return orders
	}
	ethOrders := make([]order.Cancel, 5)
	for i := range ethOrders {
		ethOrders[i] = order.Cancel{OrderID: strconv.FormatUint(1321003749386327700+uint64(i), 10), Pair: currency.NewPair(currency.ETH, currency.USDT), AssetType: asset.Spot}
	}
	orderIDs := func(n int) []string {
		ids := make([]string, n)
		for i := range ids {
			ids[i] = strconv.FormatUint(1321003749386327600+uint64(i), 10)
		}
		return ids
	}
	symbols := map[currency.Pair]string{
		currency.NewBTCUSDT():                         "BTCUSDT",
		currency.NewPair(currency.ETH, currency.USDT): "ETHUSDT",
		option:        "BTC-26NOV24-92000-C",
		usdcPerpetual: "BTCPERP",
		currency.NewPairWithDelimiter("BTC", "26DEC25", "-"):        "BTC-26DEC25",
		currency.NewPair(currency.BTC, currency.NewCode("26DEC25")): "BTC-26DEC25",
		currency.NewPair(currency.ADA, currency.USD):                "ADAUSD",
		currency.NewPair(currency.ETH, currency.USD):                "ETHUSD",
		currency.NewBTCUSD():                                        "BTCUSD",
	}
	categories := map[asset.Item]string{
		asset.Spot:                "spot",
		asset.USDTMarginedFutures: "linear",
		asset.USDCMarginedFutures: "linear",
		asset.CoinMarginedFutures: "inverse",
		asset.Options:             "option",
	}
	for _, tc := range []struct {
		name    string
		asset   asset.Item
		pair    currency.Pair
		lead    []order.Cancel
		ids     []string
		trail   []order.Cancel
		refused map[int][2]string
		replied []int // The places in the request of the orders that the reply lists, if not in request order
		sizes   []int
		err     error
		shared  string // The ID that err names, for errBatchIDShared
	}{
		{name: "five options in one request", asset: asset.Options, pair: option, ids: []string{"c5", "a1", "gct-e4", "b2", "gct-d3"}, sizes: []int{5}},
		{name: "five options answered out of request order, one refused", asset: asset.Options, pair: option, ids: []string{"c5", "a1", "gct-e4", "b2", "gct-d3"}, refused: map[int][2]string{1: {"110001", "Order does not exist"}}, replied: []int{4, 0, 3, 2, 1}, sizes: []int{5}},
		{name: "ten spot orders in one request, two refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: []string{"1321003749386327561", "gct-b", "1321003749386327552", "1321003749386327580", "gct-a", "1321003749386327553", "1321003749386327599", "gct-c", "1321003749386327570", "1321003749386327555"}, refused: map[int][2]string{2: {"170213", "Order does not exist."}, 6: {"170142", "Order has been cancelled"}}, sizes: []int{10}},
		{name: "eleven spot orders, refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: []string{"1321003749386327561", "gct-b", "1321003749386327552", "1321003749386327580", "gct-a", "1321003749386327553", "1321003749386327599", "gct-c", "1321003749386327570", "1321003749386327555", "gct-d"}, err: errBatchTooLarge},
		{name: "twenty spot orders, refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: orderIDs(20), err: errBatchTooLarge},
		{name: "eleven spot orders naming one twice, refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: append(orderIDs(10), "1321003749386327600"), err: errBatchTooLarge},
		{name: "eleven spot orders naming one client order ID twice, refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: append(orderIDs(9), "gct-x", "gct-x"), err: errBatchTooLarge},
		{name: "twenty USDT margined futures orders, refused", asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), ids: orderIDs(20), err: errBatchTooLarge},
		{name: "eleven USDT margined futures orders, refused", asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), ids: []string{"f9", "gct-f1", "f3", "f7|gct-f7", "gct-f2", "f5", "f2", "f8", "gct-f3", "f4", "f6"}, err: errBatchTooLarge},
		{name: "ten options, refused", asset: asset.Options, pair: option, ids: []string{"c5", "a1", "gct-e4", "b2", "gct-d3", "f6", "g7", "gct-h8", "i9", "j10"}, err: errBatchTooLarge},
		{name: "eleven coin margined futures orders, refused", asset: asset.CoinMarginedFutures, pair: currency.NewPair(currency.ADA, currency.USD), ids: []string{"i9", "gct-i1", "i3", "i7", "gct-i2", "i5", "i2", "i8", "gct-i3", "i4", "i6"}, err: errBatchTooLarge},
		{name: "ten USDT margined futures orders and a coin margined one, refused", asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), ids: []string{"f9", "gct-f1", "f3", "f7|gct-f7", "gct-f2", "f5", "f2", "f8", "gct-f3", "f4"}, trail: []order.Cancel{{OrderID: "i1", Pair: currency.NewPair(currency.ADA, currency.USD), AssetType: asset.CoinMarginedFutures}}, err: errBatchCategoriesMixed},
		{name: "ten spot orders and a USDT margined futures order, refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: orderIDs(10), trail: []order.Cancel{futuresOrder}, err: errBatchCategoriesMixed},
		{name: "ten spot orders and a margin order, refused as unsupported", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: orderIDs(10), trail: []order.Cancel{marginOrder}, err: asset.ErrNotSupported},
		{name: "eleven spot orders and a margin order, refused as unsupported", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: orderIDs(11), trail: []order.Cancel{marginOrder}, err: asset.ErrNotSupported},
		{name: "spot, USDT margined futures and margin orders, refused as unsupported", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: orderIDs(1), trail: []order.Cancel{futuresOrder, marginOrder}, err: asset.ErrNotSupported},
		{name: "a margin order, then a spot order without an ID, refused as unsupported", asset: asset.Spot, pair: currency.NewBTCUSDT(), lead: []order.Cancel{marginOrder}, trail: []order.Cancel{{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot}}, err: asset.ErrNotSupported},
		{name: "ten spot orders and one without an ID, refused for the missing ID", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: orderIDs(10), trail: []order.Cancel{{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot}}, err: order.ErrOrderIDNotSet},
		{name: "a spot order and a USDT margined futures order without an ID, refused for the missing ID", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: orderIDs(1), trail: []order.Cancel{{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures}}, err: order.ErrOrderIDNotSet},
		{name: "six BTC and five ETH spot orders, refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: orderIDs(6), trail: ethOrders, err: errBatchTooLarge},
		{name: "six USDC and five USDT margined futures orders, refused", asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), lead: usdcFuturesOrders(6), ids: []string{"u1", "u2", "u3", "u4", "u5"}, err: errBatchTooLarge},
		{name: "a spot order and a USDC margined futures order, refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: orderIDs(1), trail: usdcFuturesOrders(1), err: errBatchCategoriesMixed},
		{name: "two spot orders, both refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: orderIDs(2), refused: map[int][2]string{0: {"170213", "Order does not exist."}, 1: {"170142", "Order has been cancelled"}}, sizes: []int{2}},
		{name: "one spot order, refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: []string{"gct-x"}, refused: map[int][2]string{0: {"170213", "Order does not exist."}}, sizes: []int{1}},
		{name: "one spot order, refused with a negative code", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: []string{"gct-x"}, refused: map[int][2]string{0: {"-1", "request expired"}}, sizes: []int{1}},
		{name: "a spot order named by a numeric client order ID", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: []string{"1321003749386327561", "|1666800494330512129"}, sizes: []int{2}},
		{name: "two spot orders naming one twice, refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: []string{"1321003749386327600", "1321003749386327600"}, err: errBatchIDShared, shared: "1321003749386327600"},
		{name: "two spot orders naming one client order ID twice, refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: []string{"gct-x", "gct-x"}, err: errBatchIDShared, shared: "gct-x"},
		{name: "one client order ID on two spot symbols, refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), lead: []order.Cancel{{ClientOrderID: "gct-x", Pair: currency.NewPair(currency.ETH, currency.USDT), AssetType: asset.Spot}}, ids: []string{"gct-x"}, err: errBatchIDShared, shared: "gct-x"},
		{name: "an order ID that a later option has as its client order ID, refused", asset: asset.Options, pair: option, ids: []string{"a1", "b2", "|a1"}, err: errBatchIDShared, shared: "a1"},
		{name: "a client order ID that a later option has as its order ID, refused", asset: asset.Options, pair: option, ids: []string{"b2|c3", "|a1", "a1", "d4"}, err: errBatchIDShared, shared: "a1"},
		{name: "one USDT margined futures order ID beside two client order IDs, refused", asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), ids: []string{"f1|gct-f1", "f1|gct-f2"}, err: errBatchIDShared, shared: "f1"},
		{name: "one coin margined futures order ID twice, refused", asset: asset.CoinMarginedFutures, pair: currency.NewBTCUSD(), ids: []string{"i1", "i1"}, err: errBatchIDShared, shared: "i1"},
		{name: "a spot order and a USDT margined futures order naming one ID, refused as mixed", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: []string{futuresOrder.OrderID}, trail: []order.Cancel{futuresOrder}, err: errBatchCategoriesMixed},
		{name: "five options, two beside a client order ID that names another, the second refused", asset: asset.Options, pair: option, ids: []string{"a1|b2", "b2", "|gct-c3", "d4|gct-c3", "|gct-C3"}, refused: map[int][2]string{1: {"110001", "Order does not exist"}}, sizes: []int{5}},
		{name: "a USDC and a USDT margined futures order sharing a key, refused", asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), lead: usdcFuturesOrders(1), ids: []string{"|c0"}, err: errBatchIDShared, shared: "c0"},
		{name: "an option named by both IDs and another naming its order ID as a client order ID, refused", asset: asset.Options, pair: option, ids: []string{"a1|entry", "b2", "|a1"}, err: errBatchIDShared, shared: "a1"},
		{name: "ten spot orders, the last naming the first order ID as a client order ID, refused", asset: asset.Spot, pair: currency.NewBTCUSDT(), ids: append(orderIDs(9), "|1321003749386327600"), err: errBatchIDShared, shared: "1321003749386327600"},
		{name: "two options, the second's client order ID naming the first beside its own order ID", asset: asset.Options, pair: option, ids: []string{"a1", "b2|a1"}, sizes: []int{2}},
		{name: "six dated USDC margined futures orders in one request", asset: asset.USDCMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "26DEC25", "-"), ids: []string{"d1", "d2", "gct-d3", "d4", "d5|gct-d5", "d6"}, sizes: []int{6}},
		{name: "dated USDC margined futures orders named without a delimiter in one request", asset: asset.USDCMarginedFutures, pair: currency.NewPair(currency.BTC, currency.NewCode("26DEC25")), ids: []string{"d1", "gct-d2"}, sizes: []int{2}},
		{name: "ten USDT margined futures orders in one request", asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), ids: []string{"f9", "gct-f1", "f3", "f7|gct-f7", "gct-f2", "f5", "f2", "f8", "gct-f3", "f4"}, sizes: []int{10}},
		{name: "ten USDT margined futures orders in one request, two refused", asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), ids: []string{"f9", "gct-f1", "f3", "f7|gct-f7", "gct-f2", "f5", "f2", "f8", "gct-f3", "f4"}, refused: map[int][2]string{1: {"110001", "Order does not exist"}, 3: {"110010", "Order has been cancelled"}}, sizes: []int{10}},
		{name: "a USDC and two USDT margined futures orders in one request", asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), lead: usdcFuturesOrders(1), ids: []string{"u2", "gct-u3"}, sizes: []int{3}},
		{name: "a dated USDC and two USDT margined futures orders in one request", asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), lead: []order.Cancel{{OrderID: "d0", Pair: currency.NewPairWithDelimiter("BTC", "26DEC25", "-"), AssetType: asset.USDCMarginedFutures}}, ids: []string{"u2", "gct-u3"}, sizes: []int{3}},
		{name: "ETHUSD and BTCUSD coin margined futures orders in one request", asset: asset.CoinMarginedFutures, pair: currency.NewBTCUSD(), lead: []order.Cancel{{OrderID: "e1", Pair: currency.NewPair(currency.ETH, currency.USD), AssetType: asset.CoinMarginedFutures}}, ids: []string{"b1", "gct-b2"}, sizes: []int{3}},
		{name: "ten coin margined futures orders in one request", asset: asset.CoinMarginedFutures, pair: currency.NewPair(currency.ADA, currency.USD), ids: []string{"i9", "gct-i1", "i3", "i7", "gct-i2", "i5", "i2", "i8", "gct-i3", "i4"}, sizes: []int{10}},
		{name: "a spot order, then six options, refused", asset: asset.Options, pair: option, lead: []order.Cancel{spotOrder}, ids: []string{"c5", "a1", "gct-e4", "b2", "gct-d3", "f6"}, err: errBatchCategoriesMixed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sizes []int
			var sentCategories []string
			var sent [][]map[string]string
			ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Category string              `json:"category"`
					Request  []map[string]string `json:"request"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "decoding the batch should not error")
				mu.Lock()
				sizes = append(sizes, len(body.Request))
				sentCategories = append(sentCategories, body.Category)
				sent = append(sent, body.Request)
				request := len(sizes) - 1
				mu.Unlock()
				// Each reply holds a result and an outcome for as many orders as the request should carry. An accepted
				// order's result repeats the IDs sent, adding the order or client order ID that was not sent, and a
				// refused order's gives none
				var results, outcomes []string
				if request < len(tc.sizes) {
					position := -len(tc.lead)
					for _, size := range tc.sizes[:request] {
						position += size
					}
					for i := range tc.sizes[request] {
						var orderID, clientOrderID string
						if i < len(body.Request) {
							orderID, clientOrderID = body.Request[i]["orderId"], body.Request[i]["orderLinkId"]
							if clientOrderID == "" {
								clientOrderID = "link-" + orderID
							}
							if orderID == "" {
								orderID = "id-" + clientOrderID
							}
						}
						outcome := `{"code":0,"msg":"OK"}`
						if refusal, ok := tc.refused[position+i]; ok {
							orderID, clientOrderID = "", ""
							outcome = `{"code":` + refusal[0] + `,"msg":"` + refusal[1] + `"}`
						}
						results = append(results, `{"orderId":"`+orderID+`","orderLinkId":"`+clientOrderID+`"}`)
						outcomes = append(outcomes, outcome)
					}
					if tc.replied != nil {
						sentResults, sentOutcomes := slices.Clone(results), slices.Clone(outcomes)
						for i, place := range tc.replied {
							results[i], outcomes[i] = sentResults[place], sentOutcomes[place]
						}
					}
				}
				_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{"list":[`+strings.Join(results, ",")+`]},"retExtInfo":{"list":[`+strings.Join(outcomes, ",")+`]},"time":1760000000000}`)
				assert.NoError(t, err, "writing the reply should not error")
			})
			require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
			cancel := slices.Clone(tc.lead)
			exp := &order.CancelBatchResponse{Status: make(map[string]string, len(tc.lead)+len(tc.ids))}
			for i, o := range tc.lead {
				id := cmp.Or(o.OrderID, o.ClientOrderID)
				exp.Status[id] = "success"
				if refusal, ok := tc.refused[i-len(tc.lead)]; ok {
					exp.Status[id] = refusal[1]
				}
			}
			for i, id := range tc.ids {
				c := order.Cancel{OrderID: id, Pair: tc.pair, AssetType: tc.asset}
				if orderID, clientOrderID, both := strings.Cut(id, "|"); both {
					c.OrderID, c.ClientOrderID, id = orderID, clientOrderID, cmp.Or(orderID, clientOrderID)
				} else if strings.HasPrefix(id, "gct-") {
					c = order.Cancel{ClientOrderID: id, Pair: tc.pair, AssetType: tc.asset}
				}
				cancel = append(cancel, c)
				exp.Status[id] = "success"
				if refusal, ok := tc.refused[i]; ok {
					exp.Status[id] = refusal[1]
				}
			}
			cancel = append(cancel, tc.trail...)
			items := make([]map[string]string, len(cancel))
			for i := range cancel {
				items[i] = map[string]string{"symbol": symbols[cancel[i].Pair]}
				if cancel[i].OrderID != "" {
					items[i]["orderId"] = cancel[i].OrderID
				}
				if cancel[i].ClientOrderID != "" {
					items[i]["orderLinkId"] = cancel[i].ClientOrderID
				}
			}
			asked := slices.Clone(cancel)
			resp, err := ex.CancelBatchOrders(t.Context(), cancel)
			assert.Equal(t, asked, cancel, "CancelBatchOrders should leave the caller's cancellations as they were")
			mu.Lock()
			defer mu.Unlock()
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "CancelBatchOrders must refuse the list")
				if tc.shared != "" {
					assert.ErrorContains(t, err, tc.shared, "CancelBatchOrders should name the ID that orders share")
				}
				assert.Nil(t, resp, "CancelBatchOrders should return no response for a list it refuses")
				assert.Empty(t, sizes, "CancelBatchOrders should send nothing for a list it refuses")
				return
			}
			require.NoError(t, err, "CancelBatchOrders must not error")
			assert.Equal(t, exp, resp, "CancelBatchOrders should report each order's outcome")
			assert.Equal(t, tc.sizes, sizes, "CancelBatchOrders should send as many orders in each request as Bybit takes")
			assert.Equal(t, [][]map[string]string{items}, sent, "CancelBatchOrders should send each order with its own symbol and IDs, in order")
			assert.Equal(t, []string{categories[tc.asset]}, sentCategories, "CancelBatchOrders should send the orders' category")
		})
	}
	t.Run("ten spot orders over two symbols keep each order's symbol and IDs", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var sent [][]map[string]string
		ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Request []map[string]string `json:"request"`
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "decoding the batch should not error")
			mu.Lock()
			sent = append(sent, body.Request)
			mu.Unlock()
			results := make([]string, len(body.Request))
			outcomes := make([]string, len(body.Request))
			for i, item := range body.Request {
				results[i] = `{"orderId":"` + item["orderId"] + `","orderLinkId":"` + item["orderLinkId"] + `"}`
				outcomes[i] = `{"code":0,"msg":"OK"}`
			}
			_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{"list":[`+strings.Join(results, ",")+`]},"retExtInfo":{"list":[`+strings.Join(outcomes, ",")+`]},"time":1760000000000}`)
			assert.NoError(t, err, "writing the reply should not error")
		})
		require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
		cancel := make([]order.Cancel, 0, 10)
		exp := make([][]map[string]string, 1)
		for i := range 9 {
			id := strconv.FormatUint(1321003749386327560+uint64(i), 10)
			cancel = append(cancel, order.Cancel{OrderID: id, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot})
			exp[0] = append(exp[0], map[string]string{"symbol": "BTCUSDT", "orderId": id})
		}
		cancel = append(cancel, order.Cancel{ClientOrderID: "gct-eth", Pair: currency.NewPair(currency.ETH, currency.USDT), AssetType: asset.Spot})
		exp[0] = append(exp[0], map[string]string{"symbol": "ETHUSDT", "orderLinkId": "gct-eth"})
		_, err := ex.CancelBatchOrders(t.Context(), cancel)
		require.NoError(t, err, "CancelBatchOrders must not error")
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, exp, sent, "CancelBatchOrders should send each order with its own symbol and IDs, in order")
	})
	t.Run("an order named by its order ID and a stale client order ID", func(t *testing.T) {
		t.Parallel()
		// Bybit takes the order ID over the client order ID, and its result gives the order's own client order ID
		ex := restReplyTestInstance(t, map[string]string{"/v5/order/cancel-batch": `{"retCode":0,"retMsg":"OK","result":{"list":[{"category":"spot","symbol":"BTCUSDT","orderId":"1321003749386327600","orderLinkId":"gct-current"}]},"retExtInfo":{"list":[{"code":0,"msg":"OK"}]},"time":1760000000000}`})
		resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1321003749386327600", ClientOrderID: "gct-stale", Pair: currency.NewBTCUSDT(), AssetType: asset.Spot}})
		require.NoError(t, err, "CancelBatchOrders must not error")
		assert.Equal(t, &order.CancelBatchResponse{Status: map[string]string{"1321003749386327600": "success"}}, resp, "CancelBatchOrders should report the order's outcome under its order ID")
	})

	if !mockTests || e.HTTPRecording {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ensureWriteTestPairs(t)
		resp, err := e.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1", AccountID: "1", Pair: optionsTradablePair, AssetType: asset.Options}, {OrderID: "2", Pair: optionsTradablePair, AssetType: asset.Options}})
		require.NoError(t, err, "CancelBatchOrders must not error")
		require.Len(t, resp.Status, 2, "CancelBatchOrders must report each order's outcome")
		for id, status := range resp.Status {
			assert.NotEqualf(t, "success", status, "CancelBatchOrders should report that unknown order %s was not cancelled", id)
		}
		return
	}

	optionIDs := []string{"3f8a2c1e-5b7d-4e9f-a1c3-5e7f9a1b3c01", "3f8a2c1e-5b7d-4e9f-a1c3-5e7f9a1b3c02", "3f8a2c1e-5b7d-4e9f-a1c3-5e7f9a1b3c03", "3f8a2c1e-5b7d-4e9f-a1c3-5e7f9a1b3c04", "3f8a2c1e-5b7d-4e9f-a1c3-5e7f9a1b3c05", "3f8a2c1e-5b7d-4e9f-a1c3-5e7f9a1b3c06"}
	options := make([]order.Cancel, len(optionIDs))
	optionStatus := make(map[string]string, len(optionIDs))
	for i, id := range optionIDs {
		options[i] = order.Cancel{OrderID: id, Pair: optionsTradablePair, AssetType: asset.Options}
		optionStatus[id] = "success"
	}
	recordedSpotOrders := []order.Cancel{
		{OrderID: "1321003749386327552", Pair: spotTradablePair, AssetType: asset.Spot},
		{ClientOrderID: "spot-test-09", Pair: spotTradablePair, AssetType: asset.Spot},
	}
	recordedFuturesOrder := order.Cancel{OrderID: "fd4300ae-7847-404e-b947-b46980a4d140", Pair: usdtMarginedTradablePair, AssetType: asset.USDTMarginedFutures}
	for _, tc := range []struct {
		name    string
		cancel  []order.Cancel
		err     error
		batches [][]order.Cancel
		exp     *order.CancelBatchResponse
	}{
		{
			// Bybit takes one category a request
			name:    "spot and USDT margined futures",
			cancel:  []order.Cancel{recordedSpotOrders[0], recordedFuturesOrder, recordedSpotOrders[1]},
			err:     errBatchCategoriesMixed,
			batches: [][]order.Cancel{recordedSpotOrders, {recordedFuturesOrder}},
			exp: &order.CancelBatchResponse{Status: map[string]string{
				"1321003749386327552":                  "success",
				"fd4300ae-7847-404e-b947-b46980a4d140": "success",
				"spot-test-09":                         "Order does not exist.",
			}},
		},
		{
			// Bybit cancels at most five options a request
			name:    "six options",
			cancel:  options,
			err:     errBatchTooLarge,
			batches: [][]order.Cancel{options[:5], options[5:]},
			exp:     &order.CancelBatchResponse{Status: optionStatus},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refused, err := e.CancelBatchOrders(t.Context(), tc.cancel)
			require.ErrorIs(t, err, tc.err, "CancelBatchOrders must refuse the list before sending it")
			assert.Nil(t, refused, "CancelBatchOrders should return no response for a list it refuses")
			resp := &order.CancelBatchResponse{Status: make(map[string]string, len(tc.cancel))}
			for _, batch := range tc.batches {
				batchResp, err := e.CancelBatchOrders(t.Context(), batch)
				require.NoError(t, err, "CancelBatchOrders must accept a batch of one category within Bybit's limit")
				maps.Copy(resp.Status, batchResp.Status)
			}
			assert.Equal(t, tc.exp, resp, "CancelBatchOrders should report each order's outcome over the caller's batches")
		})
	}

	t.Run("more outcomes than orders", func(t *testing.T) {
		t.Parallel()
		resp, err := e.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "8e1a2b3c-4d5e-4f60-8172-93a4b5c6d7e8", Pair: inverseTradablePair, AssetType: asset.CoinMarginedFutures}})
		assert.ErrorIs(t, err, errBatchOutcomeMismatch, "CancelBatchOrders should reject a reply whose outcomes do not match its orders")
		assert.Nil(t, resp, "CancelBatchOrders should return no response for a reply it cannot match to its orders")
	})
}

func TestMatchBatchResults(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// orders holds the order ID, client order ID and symbol each order is sent with, and results those each result
		// gives. The symbol is BTCUSDT where it is left out. The orders' own IDs are a and w, b and x, and c and y
		orders, results [][3]string
		exp             []int // The place of each order's result
	}{
		{name: "results in request order", orders: [][3]string{{"a", ""}, {"", "x"}}, results: [][3]string{{"a", "w"}, {"b", "x"}}, exp: []int{0, 1}},
		{name: "results out of request order", orders: [][3]string{{"a", ""}, {"", "x"}, {"c", "y"}}, results: [][3]string{{"c", "y"}, {"b", "x"}, {"a", "w"}}, exp: []int{2, 1, 0}},
		{name: "refused orders by their client order IDs alone", orders: [][3]string{{"a", "w"}, {"b", "x"}, {"", "y"}}, results: [][3]string{{"", "y"}, {"", "x"}, {"", "w"}}, exp: []int{2, 1, 0}},
		{name: "a refused order without its IDs", orders: [][3]string{{"a", ""}, {"b", ""}, {"", "y"}}, results: [][3]string{{"c", "y"}, {"", ""}, {"a", "w"}}, exp: []int{2, 1, 0}},
		{name: "refused orders without their IDs in turn", orders: [][3]string{{"a", ""}, {"b", ""}, {"c", ""}}, results: [][3]string{{"", ""}, {"c", "y"}, {"", ""}}, exp: []int{0, 2, 1}},
		{name: "a refused order whose result gives a client order ID it was not sent with", orders: [][3]string{{"a", ""}, {"b", "x"}}, results: [][3]string{{"", "w"}, {"", ""}}, exp: []int{0, 1}},
		{name: "an order whose result gives only an order ID it was not sent with", orders: [][3]string{{"", "w"}, {"b", ""}}, results: [][3]string{{"b", "x"}, {"a", ""}}, exp: []int{1, 0}},
		{name: "an order sent with the client order ID of another", orders: [][3]string{{"a", "x"}, {"b", ""}}, results: [][3]string{{"b", "x"}, {"", ""}}, exp: []int{1, 0}},
		{name: "an order sent with the client order ID that the one before was sent by", orders: [][3]string{{"", "x"}, {"a", "x"}}, results: [][3]string{{"", "x"}, {"b", "x"}}, exp: []int{1, 0}},
		{name: "an order sent with the client order ID that the one after was sent by", orders: [][3]string{{"a", "x"}, {"", "x"}}, results: [][3]string{{"b", "x"}, {"", "x"}}, exp: []int{1, 0}},
		{name: "two refused orders sent with one client order ID", orders: [][3]string{{"a", "x"}, {"", "x"}}, results: [][3]string{{"", ""}, {"", "x"}}, exp: []int{0, 1}},
		{name: "an order sent with the order ID of another pair's", orders: [][3]string{{"", "w"}, {"a", "", "ETHUSDT"}}, results: [][3]string{{"a", "w"}, {"", "", "ETHUSDT"}}, exp: []int{0, 1}},
		{name: "an order sent with the client order ID of another pair's", orders: [][3]string{{"a", ""}, {"", "w", "ETHUSDT"}}, results: [][3]string{{"", "w"}, {"", "", "ETHUSDT"}}, exp: []int{0, 1}},
		{name: "refused orders without their IDs by their symbols", orders: [][3]string{{"a", ""}, {"b", "", "ETHUSDT"}}, results: [][3]string{{"", "", "ETHUSDT"}, {"", ""}}, exp: []int{1, 0}},
		{name: "a result for a symbol that no order was sent with", orders: [][3]string{{"a", ""}}, results: [][3]string{{"a", "w", "ETHUSDT"}}, exp: []int{0}},
		{name: "an order by its order ID in a result without a symbol", orders: [][3]string{{"a", ""}, {"b", ""}}, results: [][3]string{{"", ""}, {"a", "w", "none"}}, exp: []int{1, 0}},
		{name: "an order by its client order ID in a result without a symbol", orders: [][3]string{{"", "w"}, {"b", ""}}, results: [][3]string{{"", ""}, {"a", "w", "none"}}, exp: []int{1, 0}},
		{name: "a refused order without its IDs or symbol", orders: [][3]string{{"a", ""}, {"b", "", "ETHUSDT"}}, results: [][3]string{{"", "", "none"}, {"", ""}}, exp: []int{1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			orders := make([]BatchCancelOrderItem, len(tc.orders))
			for i, ids := range tc.orders {
				orders[i] = BatchCancelOrderItem{Symbol: cmp.Or(ids[2], "BTCUSDT"), OrderID: ids[0], OrderLinkID: ids[1]}
			}
			results := make([]BatchOrderResult, len(tc.results))
			for i, ids := range tc.results {
				results[i] = BatchOrderResult{Symbol: cmp.Or(ids[2], "BTCUSDT"), OrderID: ids[0], OrderLinkID: ids[1]}
				if ids[2] == "none" {
					results[i].Symbol = ""
				}
				if ids[0] == "" {
					results[i].Code = 110001 // The order Bybit's example refuses has no order ID
				}
			}
			matched := matchBatchResults(orders, results)
			require.Len(t, matched, len(tc.exp), "matchBatchResults must return one result for each order")
			for i, place := range tc.exp {
				assert.Samef(t, &results[place], matched[i], "matchBatchResults should give order %d its result", i)
			}
		})
	}
}

func TestBatchOrderSize(t *testing.T) {
	t.Parallel()
	for category, exp := range map[string]int{cOption: 5, cSpot: 10, cLinear: 10, cInverse: 10} {
		t.Run(category, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, batchOrderSize(category), "batchOrderSize should allow as many %s orders as Bybit takes in a batch and counts in a second", category)
		})
	}
}

func TestCancelAllOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelAllOrders must reject a nil cancellation")
	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{Exchange: e.Name, AssetType: asset.Futures, Pair: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, asset.ErrNotSupported, "CancelAllOrders must reject an asset Bybit does not trade")
	// Bybit cancels coin margined futures by symbol, base coin or settle coin, and inverse settle coins are many
	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{Exchange: e.Name, AssetType: asset.CoinMarginedFutures})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelAllOrders must require a pair for coin margined futures")
	_, err = noRequestFormatTestInstance(t, asset.Spot).CancelAllOrders(t.Context(), &order.Cancel{Exchange: e.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "CancelAllOrders must not send a pair whose symbol it cannot write")
	refused, err := restReplyTestInstance(t, nil).CancelAllOrders(t.Context(), &order.Cancel{Exchange: e.Name, AssetType: asset.USDTMarginedFutures})
	require.ErrorIs(t, err, errAPIResponse, "CancelAllOrders must return Bybit's refusal")
	assert.Empty(t, refused.Status, "CancelAllOrders should report no order cancelled when Bybit refuses")
	// Bybit's Cancel All Orders takes no side, no limit or market type, no time in force and no margin type, so a
	// cancellation naming one is refused before anything is sent. AnySide and AnyType name none
	refusing := newTransportTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
		assert.Failf(t, "nothing should be sent", "%s %s was sent for a cancellation CancelAllOrders refuses", r.Method, r.URL.Path)
	})
	for name, c := range map[string]order.Cancel{"order ID": {OrderID: "1"}, "client order ID": {ClientOrderID: "1"}} {
		t.Run(name+" refused", func(t *testing.T) {
			t.Parallel()
			c.AssetType, c.Pair = asset.USDTMarginedFutures, currency.NewBTCUSDT()
			_, err := refusing.CancelAllOrders(t.Context(), &c)
			assert.ErrorIs(t, err, order.ErrCancelAllByOrderID, "CancelAllOrders should refuse to cancel by order ID")
		})
	}
	sides := []order.Side{order.Buy | order.Bid, order.Sell | order.Ask, order.Buy | order.Sell, order.Long | order.Short, order.AnySide | order.Buy, order.AnySide | order.Sell}
	for side := order.Side(1); side != 0; side <<= 1 {
		if side != order.AnySide {
			sides = append(sides, side)
		}
	}
	orderTypes := []order.Type{order.Limit | order.Market, order.AnyType | order.Limit, order.AnyType | order.Market, order.StopLimit, order.StopMarket, order.TakeProfitMarket, order.TrailingStopLimit, order.Bracket}
	for orderType := order.Type(1); orderType != 0; orderType <<= 1 {
		if orderType != order.AnyType {
			orderTypes = append(orderTypes, orderType)
		}
	}
	for _, a := range []struct {
		name  string
		asset asset.Item
		pair  currency.Pair
	}{
		{"spot", asset.Spot, currency.NewBTCUSDT()},
		{"spot without a pair", asset.Spot, currency.EMPTYPAIR},
		{"USDT margined", asset.USDTMarginedFutures, currency.NewBTCUSDT()},
		{"USDT margined without a pair", asset.USDTMarginedFutures, currency.EMPTYPAIR},
		{"USDC margined", asset.USDCMarginedFutures, currency.NewPair(currency.BTC, currency.PERP)},
		{"USDC margined without a pair", asset.USDCMarginedFutures, currency.EMPTYPAIR},
		{"coin margined", asset.CoinMarginedFutures, currency.NewBTCUSD()},
		{"options", asset.Options, currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-")},
		{"options without a pair", asset.Options, currency.EMPTYPAIR},
	} {
		for _, side := range sides {
			t.Run(fmt.Sprintf("%s orders of side %s (%d)", a.name, side, side), func(t *testing.T) {
				t.Parallel()
				_, err := refusing.CancelAllOrders(t.Context(), &order.Cancel{Exchange: refusing.Name, AssetType: a.asset, Pair: a.pair, Side: side})
				assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders should refuse a side Bybit cannot narrow by")
			})
		}
		for _, orderType := range orderTypes {
			t.Run(fmt.Sprintf("%s orders of type %s (%d)", a.name, orderType, orderType), func(t *testing.T) {
				t.Parallel()
				_, err := refusing.CancelAllOrders(t.Context(), &order.Cancel{Exchange: refusing.Name, AssetType: a.asset, Pair: a.pair, Type: orderType})
				assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders should refuse a type Bybit cannot narrow by")
			})
		}
		for timeInForce := order.TimeInForce(1); timeInForce != 0; timeInForce <<= 1 {
			t.Run(fmt.Sprintf("%s orders of time in force %s (%d)", a.name, timeInForce, timeInForce), func(t *testing.T) {
				t.Parallel()
				_, err := refusing.CancelAllOrders(t.Context(), &order.Cancel{Exchange: refusing.Name, AssetType: a.asset, Pair: a.pair, TimeInForce: timeInForce})
				assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders should refuse a time in force Bybit cannot narrow by")
			})
		}
		for marginType := margin.Type(1); marginType != 0; marginType <<= 1 {
			t.Run(fmt.Sprintf("%s orders of margin type %s (%d)", a.name, marginType, marginType), func(t *testing.T) {
				t.Parallel()
				_, err := refusing.CancelAllOrders(t.Context(), &order.Cancel{Exchange: refusing.Name, AssetType: a.asset, Pair: a.pair, MarginType: marginType})
				assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders should refuse a margin type Bybit cannot narrow by")
			})
		}
		for _, cancel := range []*order.Cancel{
			{Side: order.AnySide, TimeInForce: order.PostOnly},
			{Type: order.AnyType, TimeInForce: order.PostOnly},
			{Side: order.AnySide, Type: order.AnyType, TimeInForce: order.PostOnly},
			{Side: order.AnySide, MarginType: margin.Isolated},
			{Type: order.AnyType, MarginType: margin.Isolated},
			{Side: order.AnySide, Type: order.AnyType, MarginType: margin.Isolated},
		} {
			cancel.Exchange, cancel.AssetType, cancel.Pair = refusing.Name, a.asset, a.pair
			t.Run(fmt.Sprintf("%s orders of side %s, type %s, time in force %q and margin type %q", a.name, cancel.Side, cancel.Type, cancel.TimeInForce, cancel.MarginType), func(t *testing.T) {
				t.Parallel()
				_, err := refusing.CancelAllOrders(t.Context(), cancel)
				assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders should refuse a filter Bybit cannot narrow by whatever the side and type")
			})
		}
		for _, filter := range []struct {
			side      order.Side
			orderType order.Type
		}{
			{order.Buy, order.Limit},
			{order.Sell, order.Market},
			{order.AnySide, order.Limit},
			{order.Buy, order.AnyType},
		} {
			t.Run(fmt.Sprintf("%s orders of side %s and type %s", a.name, filter.side, filter.orderType), func(t *testing.T) {
				t.Parallel()
				_, err := refusing.CancelAllOrders(t.Context(), &order.Cancel{Exchange: refusing.Name, AssetType: a.asset, Pair: a.pair, Side: filter.side, Type: filter.orderType})
				assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders should refuse a side and type Bybit cannot narrow by")
			})
		}
		for _, filter := range []struct {
			side      order.Side
			orderType order.Type
		}{
			{order.AnySide, order.UnknownType},
			{order.UnknownSide, order.AnyType},
			{order.AnySide, order.AnyType},
		} {
			t.Run(fmt.Sprintf("%s orders of side %s and type %s", a.name, filter.side, filter.orderType), func(t *testing.T) {
				t.Parallel()
				var sent atomic.Int32
				ex := newTransportTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					sent.Add(1)
					_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{"list":[{"orderId":"1","orderLinkId":""}],"success":"1"},"retExtInfo":{},"time":1760000000000}`)
					assert.NoError(t, err, "writing the reply should not error")
				})
				require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
				resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: a.asset, Pair: a.pair, Side: filter.side, Type: filter.orderType})
				require.NoError(t, err, "CancelAllOrders must not error for any side and type")
				assert.Equal(t, map[string]string{"1": "success"}, resp.Status, "CancelAllOrders should report the order Bybit cancelled")
				requests := 1
				if a.asset == asset.Spot {
					requests = len(spotOrderFilters)
				}
				assert.Equal(t, requests, int(sent.Load()), "CancelAllOrders should send one cancellation, or for spot orders one for each filter")
			})
		}
	}
	// Bybit cancels at most 500 futures orders a request, so a full futures reply is followed by another request while
	// each brings new orders, up to a bound of 20 requests. The replies hold Bybit's 500 rather than cancelAllLimit, so
	// that a wrong limit fails here
	cancelled := func(request, size int) string {
		orders := make([]string, size)
		for i := range orders {
			orders[i] = fmt.Sprintf(`{"orderId":"o%d-%d","orderLinkId":""}`, request, i)
		}
		return `{"retCode":0,"retMsg":"OK","result":{"list":[` + strings.Join(orders, ",") + `],"success":"1"},"retExtInfo":{},"time":1760000000000}`
	}
	page := func(request int) string { return cancelled(request, 500) }
	rest := `{"retCode":0,"retMsg":"OK","result":{"list":[{"orderId":"r1","orderLinkId":""}],"success":"1"},"retExtInfo":{},"time":1760000000000}`
	for _, tc := range []struct {
		name     string
		asset    asset.Item
		pair     currency.Pair
		reply    func(request int) string
		requests int
		statuses int
		err      error
	}{
		{name: "full reply then the rest", asset: asset.USDTMarginedFutures, reply: func(request int) string {
			if request == 0 {
				return page(request)
			}
			return rest
		}, requests: 2, statuses: 501},
		{name: "USDC margined full reply then the rest", asset: asset.USDCMarginedFutures, reply: func(request int) string {
			if request == 0 {
				return page(request)
			}
			return rest
		}, requests: 2, statuses: 501},
		{name: "a reply one order short of full", asset: asset.USDTMarginedFutures, reply: func(request int) string { return cancelled(request, 499) }, requests: 1, statuses: 499},
		// The second full reply repeats 499 of the first one's orders and adds one in their midst
		{name: "a full reply with one new order", asset: asset.USDTMarginedFutures, reply: func(request int) string {
			switch request {
			case 0:
				return page(0)
			case 1:
				return strings.Replace(page(0), `"o0-250"`, `"o1-250"`, 1)
			}
			return rest
		}, requests: 3, statuses: 502},
		{name: "full replies without new orders", asset: asset.USDTMarginedFutures, reply: func(int) string { return page(0) }, requests: 2, statuses: 500, err: errCancelAllOrdersFailed},
		{name: "full replies up to the bound", asset: asset.USDTMarginedFutures, reply: page, requests: 20, statuses: 500 * 20, err: errCancelAllOrdersFailed},
		{name: "inverse full reply then the rest", asset: asset.CoinMarginedFutures, pair: currency.NewPair(currency.ADA, currency.USD), reply: func(request int) string {
			if request == 0 {
				return page(request)
			}
			return rest
		}, requests: 2, statuses: 501},
		// Option and spot replies are never capped, so a reply of 500 orders is all there were of its kind
		{name: "options", asset: asset.Options, reply: page, requests: 1, statuses: 500},
		{name: "spot replies of 500 orders to each request", asset: asset.Spot, reply: page, requests: 6, statuses: 3000},
		{name: "a refusal of the last spot request", asset: asset.Spot, reply: func(request int) string {
			if request == 5 {
				return `{"retCode":10016,"retMsg":"Server error.","result":{},"retExtInfo":{},"time":1760000000000}`
			}
			return page(request)
		}, requests: 6, statuses: 2500, err: errAPIResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var requests int
			ex := newTransportTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				body := tc.reply(requests)
				requests++
				mu.Unlock()
				_, err := fmt.Fprint(w, body)
				assert.NoError(t, err, "writing the reply should not error")
			})
			require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
			resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: tc.asset, Pair: tc.pair})
			assert.ErrorIs(t, err, tc.err, "CancelAllOrders should return the expected error")
			assert.Len(t, resp.Status, tc.statuses, "CancelAllOrders should report every order it cancelled")
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, tc.requests, requests, "CancelAllOrders should repeat a full futures reply's request only while it brings new orders")
		})
	}
	t.Run("a dated USDC margined contract", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestCapture(t, rest)
		_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.USDCMarginedFutures, Pair: currency.NewPair(currency.BTC, currency.NewCode("26DEC25"))})
		require.NoError(t, err, "CancelAllOrders must not error for a dated contract")
		assert.JSONEq(t, `{"category":"linear","symbol":"BTC-26DEC25"}`, sent(), "CancelAllOrders should name the contract by its dashed symbol")
	})
	// Bybit cancels spot orders one kind at a time, so each kind is asked for and its orders reported. Ordinary orders are
	// asked for again at the end, since a stop order that triggers during the call becomes one
	var kindsMu sync.Mutex
	var kinds []string
	spot := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			OrderFilter string `json:"orderFilter"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "decoding the cancellation should not error")
		kindsMu.Lock()
		kinds = append(kinds, body.OrderFilter)
		kindsMu.Unlock()
		var id string
		switch body.OrderFilter {
		case "Order":
			id = "1321003749386327552"
		case "tpslOrder":
			id = "1321003749386327560"
		case "StopOrder":
			id = "1321003749386327570"
		case "OcoOrder":
			id = "1321003749386327591"
		case "BidirectionalTpslOrder":
			id = "1321003749386327595"
		}
		_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{"list":[{"orderId":"`+id+`","orderLinkId":""}],"success":"1"},"retExtInfo":{},"time":1760000000000}`)
		assert.NoError(t, err, "writing the reply should not error")
	})
	require.NoError(t, spot.DisableRateLimiter(), "DisableRateLimiter must not error")
	everyKind, err := spot.CancelAllOrders(t.Context(), &order.Cancel{Exchange: spot.Name, AssetType: asset.Spot})
	require.NoError(t, err, "CancelAllOrders must not error for spot orders")
	assert.Equal(t, order.CancelAllResponse{Status: map[string]string{
		"1321003749386327552": "success",
		"1321003749386327560": "success",
		"1321003749386327570": "success",
		"1321003749386327591": "success",
		"1321003749386327595": "success",
	}}, everyKind, "CancelAllOrders should report the cancelled orders of every kind")
	kindsMu.Lock()
	assert.Equal(t, []string{"Order", "tpslOrder", "StopOrder", "OcoOrder", "BidirectionalTpslOrder", "Order"}, kinds, "CancelAllOrders should cancel each kind of spot order, and ordinary orders again last")
	kindsMu.Unlock()
	t.Run("cancellation Bybit failed", func(t *testing.T) {
		t.Parallel()
		// Bybit reports a cancellation it could not carry out with success "0"
		failed := newTransportTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{"list":[],"success":"0"},"retExtInfo":{},"time":1760000000000}`)
			assert.NoError(t, err, "writing the reply should not error")
		})
		_, err := failed.CancelAllOrders(t.Context(), &order.Cancel{Exchange: failed.Name, AssetType: asset.USDTMarginedFutures, Pair: currency.NewBTCUSDT()})
		assert.ErrorIs(t, err, errCancelAllOrdersFailed, "CancelAllOrders should report a cancellation Bybit failed")
	})

	ctx := t.Context()
	if !mockTests || e.HTTPRecording {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		ensureWriteTestPairs(t)
		// The cases share e and its account's orders, so they run in order
		for a, p := range map[asset.Item]currency.Pair{asset.Spot: spotTradablePair, asset.USDTMarginedFutures: usdtMarginedTradablePair, asset.CoinMarginedFutures: inverseTradablePair, asset.Options: optionsTradablePair} {
			t.Run("live "+a.String(), func(t *testing.T) {
				_, err := e.CancelAllOrders(ctx, &order.Cancel{Exchange: e.Name, AssetType: a, Pair: p})
				assert.NoErrorf(t, err, "CancelAllOrders should not error for %s", a)
			})
		}
		return
	}

	for _, tc := range []struct {
		name   string
		cancel *order.Cancel
		exp    order.CancelAllResponse
	}{
		{
			// Spot orders are cancelled one kind at a time: orders, TP/SL, conditional, OCO and bidirectional TP/SL orders
			name:   "spot",
			cancel: &order.Cancel{Exchange: e.Name, AssetType: asset.Spot, Pair: spotTradablePair},
			exp: order.CancelAllResponse{Status: map[string]string{
				"1321003749386327552": "success",
				"1321003749386327590": "success",
				"1321003749386327560": "success",
				"1321003749386327591": "success",
			}},
		},
		{
			name:   "USDT margined futures pair",
			cancel: &order.Cancel{Exchange: e.Name, AssetType: asset.USDTMarginedFutures, Pair: usdtMarginedTradablePair},
			exp:    order.CancelAllResponse{Status: map[string]string{"fd4300ae-7847-404e-b947-b46980a4d140": "success"}},
		},
		{
			// Without a pair, USDT and USDC margined orders are cancelled by settle coin
			name:   "USDT margined futures",
			cancel: &order.Cancel{Exchange: e.Name, AssetType: asset.USDTMarginedFutures},
			exp:    order.CancelAllResponse{Status: map[string]string{"fd4300ae-7847-404e-b947-b46980a4d140": "success", "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f30": "success"}},
		},
		{
			name:   "USDC margined futures",
			cancel: &order.Cancel{Exchange: e.Name, AssetType: asset.USDCMarginedFutures},
			exp:    order.CancelAllResponse{Status: map[string]string{"9a3c6f8e-5d21-4b7a-8c3e-1f2d4a6b8c90": "success"}},
		},
		{
			name:   "coin margined futures pair",
			cancel: &order.Cancel{Exchange: e.Name, AssetType: asset.CoinMarginedFutures, Pair: inverseTradablePair},
			exp:    order.CancelAllResponse{Status: map[string]string{"8e1a2b3c-4d5e-4f60-8172-93a4b5c6d7e8": "success"}},
		},
		{
			name:   "options pair",
			cancel: &order.Cancel{Exchange: e.Name, AssetType: asset.Options, Pair: optionsTradablePair},
			exp:    order.CancelAllResponse{Status: map[string]string{"8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a": "success"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, err := e.CancelAllOrders(t.Context(), tc.cancel)
			require.NoError(t, err, "CancelAllOrders must not error")
			assert.Equal(t, tc.exp, resp, "CancelAllOrders should report the cancelled orders")
		})
	}
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderInfo(t.Context(), "", currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetOrderInfo must require an order ID")
	_, err = e.GetOrderInfo(t.Context(), "1321003749386327552", currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetOrderInfo must require a pair")
	_, err = e.GetOrderInfo(t.Context(), "1321003749386327552", currency.NewBTCUSDT(), asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderInfo must reject an asset Bybit does not trade")
	ex := testInstance(t)
	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
	_, err = ex.GetOrderInfo(t.Context(), "1321003749386327552", currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, asset.ErrNotEnabled, "GetOrderInfo must reject a disabled asset")
	_, err = noRequestFormatTestInstance(t, asset.Spot).GetOrderInfo(t.Context(), "1321003749386327552", currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "GetOrderInfo must not request a pair whose symbol it cannot write")
	_, err = restReplyTestInstance(t, nil).GetOrderInfo(t.Context(), "1321003749386327552", currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, errAPIResponse, "GetOrderInfo must return Bybit's refusal to list open orders")
	// An order that is not open is looked up in the order history
	notOpen := restReplyTestInstance(t, map[string]string{"/v5/order/realtime": `{"retCode":0,"retMsg":"OK","result":{"category":"spot","nextPageCursor":"","list":[]},"retExtInfo":{},"time":1760000000000}`})
	_, err = notOpen.GetOrderInfo(t.Context(), "1321003749386327552", currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, errAPIResponse, "GetOrderInfo must return Bybit's refusal to list the order history")
	// Order history lists an unfilled cancelled, rejected or deactivated order only when its status is asked for. listed
	// and listedByState name the status of the order each lookup lists
	created := time.Now().Add(-2 * time.Hour).UnixMilli()
	historyOrder := func(symbol, status, timeInForce string) string {
		executed := `"avgPrice":"","cumExecQty":"0","cumExecValue":"0"`
		if status == "Filled" {
			executed = `"avgPrice":"100","cumExecQty":"0.1","cumExecValue":"10"`
		}
		if timeInForce == "" {
			timeInForce = "GTC"
		}
		return `{"orderId":"1321003749386327552","orderLinkId":"","symbol":"` + symbol + `","side":"Buy","orderType":"Limit","timeInForce":"` + timeInForce + `","orderStatus":"` + status + `","qty":"0.1","price":"100",` + executed + `,"leavesQty":"0","createdTime":"` + strconv.FormatInt(created, 10) + `","updatedTime":"` + strconv.FormatInt(created+1000, 10) + `","cumFeeDetail":{}}`
	}
	for _, tc := range []struct {
		name             string
		asset            asset.Item
		pair             currency.Pair
		symbol           string
		listed           string
		listedByState    string
		timeInForce      string
		refusedByState   bool
		cancelledByState bool
		status           order.Status
		executed         float64
		remaining        float64
		err              error
		requests         int
	}{
		{name: "filled order", listed: "Filled", status: order.Filled, executed: 0.1, requests: 1},
		{name: "cancelled order", listedByState: "Cancelled", status: order.Cancelled, remaining: 0.1, requests: 2},
		{name: "cancelled USDT margined order", asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), symbol: "BTCUSDT", listedByState: "Cancelled", status: order.Cancelled, remaining: 0.1, requests: 2},
		{name: "cancelled USDC margined order", asset: asset.USDCMarginedFutures, pair: currency.NewPair(currency.BTC, currency.PERP), symbol: "BTCPERP", listedByState: "Cancelled", status: order.Cancelled, remaining: 0.1, requests: 2},
		{name: "cancelled coin margined order", asset: asset.CoinMarginedFutures, pair: currency.NewBTCUSD(), symbol: "BTCUSD", listedByState: "Cancelled", status: order.Cancelled, remaining: 0.1, requests: 2},
		{name: "cancelled option", asset: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "16OCT26-70000-C", currency.DashDelimiter), symbol: "BTC-16OCT26-70000-C", listedByState: "Cancelled", status: order.Cancelled, remaining: 0.1, requests: 2},
		{name: "rejected order", listedByState: "Rejected", status: order.Rejected, remaining: 0.1, requests: 2},
		{name: "deactivated order", listedByState: "Deactivated", status: order.Cancelled, remaining: 0.1, requests: 2},
		{name: "missing order", err: order.ErrOrderNotFound, requests: 2},
		{name: "unreadable cancelled order", listedByState: "Cancelled", timeInForce: "Forever", err: order.ErrInvalidTimeInForce, requests: 2},
		{name: "lookup by status refused", refusedByState: true, err: errAPIResponse, requests: 2},
		{name: "lookup by status cancelled by the caller", listedByState: "Cancelled", cancelledByState: true, err: context.Canceled, requests: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// A caller may name a pair with a delimiter, which Bybit's symbol does not carry
			a, pair, symbol := asset.Spot, currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter), "BTCUSDT"
			if tc.asset != asset.Empty {
				a, pair, symbol = tc.asset, tc.pair, tc.symbol
			}
			category := getCategoryName(a)
			ctx, cancel := context.WithCancel(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "caller-key", Secret: "caller-secret"}))
			defer cancel()
			var mu sync.Mutex
			var realtime, queries []url.Values
			var realtimeKeys, keys []string
			ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				var listed string
				var cancelling bool
				mu.Lock()
				// A lookup past the expected ones is refused, so one that keeps asking fails rather than waits
				refused := true
				switch r.URL.Path {
				case "/v5/order/realtime":
					realtime = append(realtime, query)
					realtimeKeys = append(realtimeKeys, r.Header.Get("X-BAPI-API-KEY"))
					refused = len(realtime) > 1
				case "/v5/order/history":
					queries = append(queries, query)
					keys = append(keys, r.Header.Get("X-BAPI-API-KEY"))
					status := query.Get("orderStatus")
					refused = len(queries) > tc.requests || (status != "" && tc.refusedByState)
					cancelling = status != "" && tc.cancelledByState
					switch status {
					case "":
						listed = tc.listed
					case "Cancelled,Rejected,Deactivated":
						listed = tc.listedByState
					}
				}
				mu.Unlock()
				if cancelling {
					cancel()
					// The lookup is answered only if it outlives the caller's cancellation
					select {
					case <-r.Context().Done():
						return
					case <-time.After(time.Second):
					}
				}
				reply := `{"retCode":10001,"retMsg":"params error","result":{},"retExtInfo":{},"time":` + strconv.FormatInt(time.Now().UnixMilli(), 10) + `}`
				if !refused {
					list := ""
					if listed != "" {
						list = historyOrder(symbol, listed, tc.timeInForce)
					}
					reply = `{"retCode":0,"retMsg":"OK","result":{"category":"` + category + `","nextPageCursor":"","list":[` + list + `]},"retExtInfo":{},"time":` + strconv.FormatInt(time.Now().UnixMilli(), 10) + `}`
				}
				_, err := fmt.Fprint(w, reply)
				assert.NoError(t, err, "writing the reply should not error")
			})
			require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
			got, err := ex.GetOrderInfo(ctx, "1321003749386327552", pair, a)
			require.ErrorIsf(t, err, tc.err, "GetOrderInfo must return the expected error for a %s", tc.name)
			mu.Lock()
			lookup := url.Values{"category": {category}, "symbol": {symbol}, "orderId": {"1321003749386327552"}}
			assert.Equalf(t, []url.Values{lookup}, realtime, "GetOrderInfo should look for the order among the open orders once for a %s", tc.name)
			assert.Equalf(t, []string{"caller-key"}, realtimeKeys, "GetOrderInfo should look among the open orders with the caller's credentials for a %s", tc.name)
			require.Lenf(t, queries, tc.requests, "GetOrderInfo must ask the order history the expected number of times for a %s", tc.name)
			assert.Equalf(t, slices.Repeat([]string{"caller-key"}, tc.requests), keys, "GetOrderInfo should sign each history lookup with the caller's credentials for a %s", tc.name)
			assert.Equalf(t, lookup, queries[0], "GetOrderInfo should first ask the order history for the order without a status for a %s", tc.name)
			if len(queries) == 2 {
				byStatus := queries[1]
				assert.Equalf(t, "Cancelled,Rejected,Deactivated", byStatus.Get("orderStatus"), "GetOrderInfo should ask for the statuses the order history leaves out for a %s", tc.name)
				byStatus.Del("orderStatus")
				assert.Equalf(t, lookup, byStatus, "GetOrderInfo should otherwise repeat its first lookup for a %s", tc.name)
			}
			mu.Unlock()
			if tc.err != nil {
				return
			}
			assert.Equalf(t, tc.status, got.Status, "GetOrderInfo should return the status of a %s", tc.name)
			assert.Equalf(t, tc.executed, got.ExecutedAmount, "GetOrderInfo should return the executed amount of a %s", tc.name)
			assert.Equalf(t, tc.remaining, got.RemainingAmount, "GetOrderInfo should return the remaining amount of a %s", tc.name)
			assert.Equalf(t, "1321003749386327552", got.OrderID, "GetOrderInfo should return the order ID of a %s", tc.name)
			assert.Equalf(t, a, got.AssetType, "GetOrderInfo should return the asset of a %s", tc.name)
		})
	}

	// An order whose contract has expired or been delisted since keeps the pair it was requested by, though its symbol is
	// no longer an available pair; one of another symbol does not
	emptyList := `{"retCode":0,"retMsg":"OK","result":{"category":%q,"nextPageCursor":"","list":[]},"retExtInfo":{},"time":1792700000000}`
	closedOrder := `{"retCode":0,"retMsg":"OK","result":{"category":%q,"nextPageCursor":"","list":[{"orderId":"d1c2b8f4-5a6e-4f3b-9c7d-2e1f0a9b8c7d","orderLinkId":"","symbol":%q,"side":"Buy","orderType":"Limit","timeInForce":"GTC","orderStatus":"Filled","qty":"0.1","price":"100","avgPrice":"100","cumExecQty":"0.1","cumExecValue":"10","leavesQty":"0","cumExecFee":"0.05","createdTime":"1792108800000","updatedTime":"1792108801000"}]},"retExtInfo":{},"time":1792700000000}`
	expiredOption := currency.NewPairWithDelimiter("BTC", "16OCT26-70000-C", "-")
	ctx := t.Context()
	for _, tc := range []struct {
		name    string
		asset   asset.Item
		pair    currency.Pair
		replies map[string]string
		err     error
	}{
		{
			name: "expired option", asset: asset.Options, pair: expiredOption,
			replies: map[string]string{"/v5/order/realtime": fmt.Sprintf(closedOrder, "option", "BTC-16OCT26-70000-C")},
		},
		{
			name: "delisted spot pair from the order history", asset: asset.Spot, pair: currency.NewPairWithDelimiter("XYZ", "USDT", ""),
			replies: map[string]string{"/v5/order/realtime": fmt.Sprintf(emptyList, "spot"), "/v5/order/history": fmt.Sprintf(closedOrder, "spot", "XYZUSDT")},
		},
		{
			name: "expired option requested by another option's pair", asset: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "30OCT26-70000-C", "-"),
			replies: map[string]string{"/v5/order/realtime": fmt.Sprintf(closedOrder, "option", "BTC-16OCT26-70000-C")},
			err:     currency.ErrPairNotFound,
		},
		{
			name: "expired option requested by another option's pair from the order history", asset: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "30OCT26-70000-C", "-"),
			replies: map[string]string{"/v5/order/realtime": fmt.Sprintf(emptyList, "option"), "/v5/order/history": fmt.Sprintf(closedOrder, "option", "BTC-16OCT26-70000-C")},
			err:     currency.ErrPairNotFound,
		},
		{
			name: "expired USDT margined future", asset: asset.USDTMarginedFutures, pair: currency.NewPair(currency.BTC, currency.NewCode("USDT-16OCT26")),
			replies: map[string]string{"/v5/order/realtime": fmt.Sprintf(closedOrder, "linear", "BTCUSDT-16OCT26")},
		},
		{
			name: "expired USDC margined future", asset: asset.USDCMarginedFutures, pair: currency.NewPair(currency.BTC, currency.NewCode("16OCT26")),
			replies: map[string]string{"/v5/order/realtime": fmt.Sprintf(closedOrder, "linear", "BTC-16OCT26")},
		},
		{
			// The linear category returns USDT and USDC margined orders alike, so a pair of one asset is not taken for the
			// other's order
			name: "USDC perpetual requested as USDT margined", asset: asset.USDTMarginedFutures, pair: currency.NewPair(currency.BTC, currency.PERP),
			replies: map[string]string{"/v5/order/realtime": fmt.Sprintf(closedOrder, "linear", "BTCPERP")},
			err:     currency.ErrPairNotFound,
		},
		{
			name: "USDT margined future requested as USDC margined", asset: asset.USDCMarginedFutures, pair: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("16OCT26")),
			replies: map[string]string{"/v5/order/realtime": fmt.Sprintf(closedOrder, "linear", "BTCUSDT-16OCT26")},
			err:     currency.ErrPairNotFound,
		},
	} {
		// The test builds each case's exchange, as the loop did, so the exchange keeps the test's name and server
		expired := restReplyTestInstance(t, tc.replies)
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, expired.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{currency.NewPairWithDelimiter("BTC", "30OCT26-70000-C", "-")}, false), "StorePairs must not error")
			got, err := expired.GetOrderInfo(ctx, "d1c2b8f4-5a6e-4f3b-9c7d-2e1f0a9b8c7d", tc.pair, tc.asset)
			require.ErrorIsf(t, err, tc.err, "GetOrderInfo must return the expected error for an %s order", tc.name)
			if tc.err != nil {
				return
			}
			assert.Equalf(t, tc.pair, got.Pair, "GetOrderInfo should return the %s order with the pair it was requested by", tc.name)
			assert.Equalf(t, order.Filled, got.Status, "GetOrderInfo should return the %s order's status", tc.name)
			assert.Equalf(t, 0.1, got.ExecutedAmount, "GetOrderInfo should return the %s order's executed amount", tc.name)
		})
	}

	// Get Open & Closed Orders lists an order that has recently ended, and Get Order History an older one, and Bybit can
	// report its leavesQty as zero in either
	partFilled := `{"orderId":"5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f30","orderLinkId":"test-000004","symbol":"ETHUSDT","price":"1600.00","qty":"0.20","side":"Buy","positionIdx":1,"orderStatus":"Cancelled","cancelType":"CancelByUser","rejectReason":"EC_NoError","avgPrice":"1600.00","leavesQty":"0","leavesValue":"0","cumExecQty":"0.10","cumExecValue":"160","cumExecFee":"0.0352","timeInForce":"GTC","orderType":"Limit","stopOrderType":"UNKNOWN","createdTime":"1684738540559","updatedTime":"1684738600000","cumFeeDetail":{"USDT":"0.0352"}}`
	for _, tc := range []struct {
		name      string
		pair      currency.Pair
		orderID   string
		order     string
		history   bool
		executed  float64
		remaining float64
	}{
		{
			name:      "cancelled order listed with open orders",
			pair:      currency.NewBTCUSDT(),
			orderID:   "14bad3a1-6454-43d8-bcf2-5345896cf74d",
			order:     `{"orderId":"14bad3a1-6454-43d8-bcf2-5345896cf74d","orderLinkId":"YLxaWKMiHU","symbol":"BTCUSDT","price":"26864.40","qty":"0.003","side":"Buy","positionIdx":1,"orderStatus":"Cancelled","cancelType":"UNKNOWN","rejectReason":"EC_PostOnlyWillTakeLiquidity","avgPrice":"0","leavesQty":"0.000","leavesValue":"0","cumExecQty":"0.000","cumExecValue":"0","cumExecFee":"0","timeInForce":"PostOnly","orderType":"Limit","stopOrderType":"UNKNOWN","createdTime":"1684476068369","updatedTime":"1684476068372","cumFeeDetail":{"MNT":"0.00242968"}}`,
			remaining: 0.003,
		},
		{
			name:      "partially filled order cancelled, listed with open orders",
			pair:      currency.NewPair(currency.ETH, currency.USDT),
			orderID:   "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f30",
			order:     partFilled,
			executed:  0.1,
			remaining: 0.1,
		},
		{
			name:      "cancelled take profit order listed with open orders",
			pair:      currency.NewPair(currency.ETH, currency.USDT),
			orderID:   "fd4300ae-7847-404e-b947-b46980a4d140",
			order:     `{"orderId":"fd4300ae-7847-404e-b947-b46980a4d140","orderLinkId":"test-000005","symbol":"ETHUSDT","price":"2450.00","qty":"0.10","side":"Sell","positionIdx":1,"orderStatus":"Cancelled","cancelType":"CancelByTpSlTsClear","rejectReason":"EC_NoError","avgPrice":"0","leavesQty":"0","leavesValue":"0","cumExecQty":"0.00","cumExecValue":"0","cumExecFee":"0","timeInForce":"GTC","orderType":"Limit","stopOrderType":"PartialTakeProfit","triggerPrice":"2500.00","reduceOnly":true,"closeOnTrigger":true,"createdTime":"1684738540600","updatedTime":"1684738600001","cumFeeDetail":{}}`,
			remaining: 0.1,
		},
		{
			name:      "take profit order cancelled part filled, listed with open orders",
			pair:      currency.NewPair(currency.ETH, currency.USDT),
			orderID:   "fd4300ae-7847-404e-b947-b46980a4d141",
			order:     `{"orderId":"fd4300ae-7847-404e-b947-b46980a4d141","orderLinkId":"test-000006","symbol":"ETHUSDT","price":"2450.00","qty":"0.10","side":"Sell","positionIdx":1,"orderStatus":"Cancelled","cancelType":"CancelByUser","rejectReason":"EC_NoError","avgPrice":"2450.00","leavesQty":"0","leavesValue":"0","cumExecQty":"0.05","cumExecValue":"122.5","cumExecFee":"0.067375","timeInForce":"GTC","orderType":"Limit","stopOrderType":"PartialTakeProfit","triggerPrice":"2500.00","reduceOnly":true,"closeOnTrigger":true,"createdTime":"1684738540600","updatedTime":"1684738660000","cumFeeDetail":{"USDT":"0.067375"}}`,
			executed:  0.05,
			remaining: 0.05,
		},
		{
			name:      "partially filled order cancelled, listed in the order history",
			pair:      currency.NewPair(currency.ETH, currency.USDT),
			orderID:   "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f30",
			order:     partFilled,
			history:   true,
			executed:  0.1,
			remaining: 0.1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			list := func(orders string) string {
				return `{"retCode":0,"retMsg":"OK","result":{"category":"linear","nextPageCursor":"","list":[` + orders + `]},"retExtInfo":{},"time":1684766282976}`
			}
			replies := map[string]string{"/v5/order/realtime": list(tc.order)}
			if tc.history {
				replies = map[string]string{"/v5/order/realtime": list(""), "/v5/order/history": list(tc.order)}
			}
			ex := restReplyTestInstance(t, replies)
			got, err := ex.GetOrderInfo(t.Context(), tc.orderID, tc.pair, asset.USDTMarginedFutures)
			require.NoErrorf(t, err, "GetOrderInfo must not error for the %s", tc.name)
			assert.Equalf(t, order.Cancelled, got.Status, "GetOrderInfo should return the status of the %s", tc.name)
			assert.Equalf(t, tc.executed, got.ExecutedAmount, "GetOrderInfo should return the executed amount of the %s", tc.name)
			assert.Equalf(t, tc.remaining, got.RemainingAmount, "GetOrderInfo should return the remaining amount of the %s", tc.name)
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if !mockTests {
		ensureTradablePairs(t)
		_, err = e.GetOrderInfo(t.Context(), "12234", spotTradablePair, asset.Spot)
		require.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo must report an unknown order as not found")
		return
	}

	// The option order is neither open nor in the order history
	_, err = e.GetOrderInfo(t.Context(), "b551f227-7059-4fb5-a6a6-699c04dbd2f2", optionsTradablePair, asset.Options)
	if !e.HTTPRecording {
		require.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo must report an order Bybit does not find")
	}
	orders := newOrderFixtures(t)
	for _, tc := range []struct {
		name string
		pair currency.Pair
		exp  *order.Detail
	}{
		{name: "spot", pair: spotTradablePair, exp: &orders.spotPartial},
		// The filled order is no longer open, so it comes from the order history
		{name: "USDT margined futures", pair: usdtMarginedTradablePair, exp: &orders.linearInfoFilled},
		{name: "USDC margined futures", pair: usdcMarginedTradablePair, exp: &orders.usdcNew},
		{name: "coin margined futures", pair: inverseTradablePair, exp: &orders.inversePartial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.GetOrderInfo(t.Context(), tc.exp.OrderID, tc.pair, tc.exp.AssetType)
			require.NoError(t, err, "GetOrderInfo must not error")
			if e.HTTPRecording {
				return
			}
			assert.Equal(t, tc.exp, got, "GetOrderInfo should return the order")
		})
	}
}

func TestRequestedPair(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("BTC", "16OCT26-70000-C", "-")
	assert.Equal(t, pair, requestedPair(&OpenOrder{Symbol: "BTC-16OCT26-70000-C"}, "BTC-16OCT26-70000-C", pair), "requestedPair should return the pair for an order of its symbol")
	assert.Equal(t, currency.EMPTYPAIR, requestedPair(&OpenOrder{Symbol: "BTC-30OCT26-70000-C"}, "BTC-16OCT26-70000-C", pair), "requestedPair should return no pair for an order of another symbol")
}

func TestOrderSymbol(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		asset asset.Item
		pair  currency.Pair
		exp   string
	}{
		{asset: asset.Spot, pair: currency.NewPairWithDelimiter("btc", "usdt", "_"), exp: "BTCUSDT"},
		{asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), exp: "BTCUSDT"},
		// A dated USDT margined contract keeps its expiry in the quote of its pair
		{asset: asset.USDTMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "USDT-25DEC26", "_"), exp: "BTCUSDT-25DEC26"},
		{asset: asset.USDCMarginedFutures, pair: currency.NewPairWithDelimiter("ETH", "PERP", "-"), exp: "ETHPERP"},
		// Bybit names a dated USDC margined contract with a dash between its base coin and expiry
		{asset: asset.USDCMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "25DEC26", "-"), exp: "BTC-25DEC26"},
		{asset: asset.CoinMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "USDH26", "_"), exp: "BTCUSDH26"},
		{asset: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "13MAR26-48000-C-USDT", "-"), exp: "BTC-13MAR26-48000-C-USDT"},
	} {
		t.Run(tc.asset.String()+" "+tc.pair.String(), func(t *testing.T) {
			t.Parallel()
			symbol, err := e.orderSymbol(tc.pair, tc.asset)
			require.NoErrorf(t, err, "orderSymbol must not error for %s %s", tc.asset, tc.pair)
			assert.Equalf(t, tc.exp, symbol, "orderSymbol should return Bybit's symbol for %s %s", tc.asset, tc.pair)
		})
	}
	_, err := e.orderSymbol(currency.EMPTYPAIR, asset.Spot)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "orderSymbol should require a pair")
}

func TestOrderSettleCoin(t *testing.T) {
	t.Parallel()
	for a, exp := range map[asset.Item]currency.Code{
		// USDT and USDC margined futures share the linear category, whose orders need a symbol, base coin or settle coin
		asset.USDTMarginedFutures: currency.USDT,
		asset.USDCMarginedFutures: currency.USDC,
		// Spot orders take no settle coin, and inverse and option orders are listed without one
		asset.Spot:                currency.EMPTYCODE,
		asset.CoinMarginedFutures: currency.EMPTYCODE,
		asset.Options:             currency.EMPTYCODE,
	} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, orderSettleCoin(a), "orderSettleCoin should return the settle coin that selects %s orders", a)
		})
	}
}

func TestMatchSymbol(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	usdcDated := currency.NewPairWithDelimiter("BTC", "25DEC26", "-")
	usdc, err := ex.GetAvailablePairs(asset.USDCMarginedFutures)
	require.NoError(t, err, "GetAvailablePairs must not error")
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, append(usdc, usdcDated), false), "StorePairs must not error")
	for _, tc := range []struct {
		asset  asset.Item
		symbol string
		exp    currency.Pair
	}{
		{asset: asset.Spot, symbol: "BTCUSDT", exp: currency.NewPairWithDelimiter("BTC", "USDT", "_")},
		// Dated USDT margined contracts keep the dash between quote and expiry, which their pairs hold too
		{asset: asset.USDTMarginedFutures, symbol: "BTCUSDT-25DEC26", exp: currency.NewPairWithDelimiter("BTC", "USDT-25DEC26", "_")},
		{asset: asset.USDCMarginedFutures, symbol: "BTCPERP", exp: currency.NewPairWithDelimiter("BTC", "PERP", "-")},
		// Dated USDC margined contract and option symbols carry a dash between base and quote that the stored pairs'
		// format lacks
		{asset: asset.USDCMarginedFutures, symbol: "BTC-25DEC26", exp: usdcDated},
		{asset: asset.Options, symbol: "BTC-13MAR26-48000-C-USDT", exp: currency.NewPairWithDelimiter("BTC", "13MAR26-48000-C-USDT", "-")},
		{asset: asset.CoinMarginedFutures, symbol: "BTCUSDH26", exp: currency.NewPairWithDelimiter("BTC", "USDH26", "_")},
	} {
		t.Run(tc.asset.String()+" "+tc.symbol, func(t *testing.T) {
			t.Parallel()
			pair, err := ex.matchSymbol(tc.symbol, tc.asset)
			require.NoErrorf(t, err, "matchSymbol must not error for %s %s", tc.asset, tc.symbol)
			assert.Equalf(t, tc.exp, pair, "matchSymbol should return the available %s pair that %s names", tc.asset, tc.symbol)
		})
	}
	_, err = ex.matchSymbol("ZZZQUSDT", asset.Spot)
	assert.ErrorIs(t, err, currency.ErrPairNotFound, "matchSymbol should reject a symbol that names no available pair")
}

func TestOrderDetail(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	spotPairs, err := ex.GetAvailablePairs(asset.Spot)
	require.NoError(t, err, "GetAvailablePairs must not error")
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, append(spotPairs, currency.NewPairWithDelimiter("XRP", "USDT", "_")), false), "StorePairs must not error")
	for _, tc := range []struct {
		name  string
		asset asset.Item
		order OpenOrder
		exp   order.Detail
		fees  order.Fees
	}{
		{
			// Spot orders cost the quote currency, and report their fees per coin in cumFeeDetail
			name:  "spot limit order",
			asset: asset.Spot,
			order: OpenOrder{
				OrderID: "1321003749386327552", OrderLinkID: "spot-test-01", Symbol: "BTCUSDT", Price: 15600, Quantity: 0.1, Side: "Buy", OrderStatus: "PartiallyFilled",
				AveragePrice: 15600, LeavesQuantity: 0.06, CumulativeExecutedQuantity: 0.04, CumulativeExecutedValue: 624, CumulativeExecutedFee: 0.00004, TimeInForce: "GTC",
				OrderType: "Limit", CreatedTime: types.Time(time.UnixMilli(1684738540559)), UpdatedTime: types.Time(time.UnixMilli(1684738540561)),
				CumulativeFeeDetail: map[currency.Code]types.Number{currency.BTC: 0.00004, currency.MNT: 0.00242968},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "1321003749386327552", ClientOrderID: "spot-test-01", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
				Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel, Price: 15600, Amount: 0.1, AverageExecutedPrice: 15600,
				ExecutedAmount: 0.04, RemainingAmount: 0.06, Cost: 624, CostAsset: currency.USDT, Date: time.UnixMilli(1684738540559), LastUpdated: time.UnixMilli(1684738540561),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.00004}, order.FeeAmount{Currency: currency.MNT, Amount: 0.00242968}),
		},
		{
			// Bybit sizes a spot market buy by value unless told otherwise, and reports some such buys, like this leg of a
			// bidirectional TP/SL order, with an empty market unit
			name:  "spot market buy without a market unit",
			asset: asset.Spot,
			order: OpenOrder{
				OrderID: "2132879318752520961", OrderLinkID: "2132879318752520962", Symbol: "XRPUSDT", Quantity: 6.972626, Side: "Buy", OrderStatus: "Filled",
				AveragePrice: 1.9408, CumulativeExecutedQuantity: 3.59, CumulativeExecutedValue: 6.967472, CumulativeExecutedFee: 0.00359, TimeInForce: "IOC",
				OrderType: "Market", StopOrderType: "BidirectionalTpslOrder", TriggerPrice: 1.9407, CreatedTime: types.Time(time.UnixMilli(1768995028286)),
				UpdatedTime: types.Time(time.UnixMilli(1769005101477)), CumulativeFeeDetail: map[currency.Code]types.Number{currency.XRP: 0.00359},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "2132879318752520961", ClientOrderID: "2132879318752520962", Pair: currency.NewPairWithDelimiter("XRP", "USDT", "_"),
				AssetType: asset.Spot, Type: order.OCO, Side: order.Buy, Status: order.Filled, TimeInForce: order.ImmediateOrCancel, Amount: 3.59, QuoteAmount: 6.972626,
				TriggerPrice: 1.9407, AverageExecutedPrice: 1.9408, ExecutedAmount: 3.59, Cost: 6.967472, CostAsset: currency.USDT, Fee: 0.00359, FeeAsset: currency.XRP,
				Date: time.UnixMilli(1768995028286), LastUpdated: time.UnixMilli(1769005101477),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.XRP, Amount: 0.00359}),
		},
		{
			// Bybit documents UNKNOWN as an order type it only returns; such an order keeps no type rather than failing
			name:  "unknown order type",
			asset: asset.Spot,
			order: OpenOrder{
				OrderID: "1321003749386327571", OrderLinkID: "spot-test-06", Symbol: "BTCUSDT", Quantity: 0.1, Side: "Sell", OrderStatus: "Filled", TimeInForce: "GTC",
				OrderType: "UNKNOWN", CreatedTime: types.Time(time.UnixMilli(1693087635000)), UpdatedTime: types.Time(time.UnixMilli(1693087635012)),
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "1321003749386327571", ClientOrderID: "spot-test-06", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
				Type: order.UnknownType, Side: order.Sell, Status: order.Filled, TimeInForce: order.GoodTillCancel, Amount: 0.1, CostAsset: currency.USDT,
				Date: time.UnixMilli(1693087635000), LastUpdated: time.UnixMilli(1693087635012),
			},
		},
		{
			// A spot market buy sized by value holds its quote amount in qty, and the base amount it bought in cumExecQty
			name:  "spot market buy by value",
			asset: asset.Spot,
			order: OpenOrder{
				OrderID: "1321003749386327570", OrderLinkID: "spot-test-05", Symbol: "BTCUSDT", Quantity: 25, Side: "Buy", OrderStatus: "Filled", AveragePrice: 26040.57,
				CumulativeExecutedQuantity: 0.00096, CumulativeExecutedValue: 24.9989472, TimeInForce: "IOC", OrderType: "Market", MarketUnit: "quoteCoin",
				CreatedTime: types.Time(time.UnixMilli(1693087635000)), UpdatedTime: types.Time(time.UnixMilli(1693087635012)),
				CumulativeFeeDetail: map[currency.Code]types.Number{currency.BTC: 0.00000096},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "1321003749386327570", ClientOrderID: "spot-test-05", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
				Type: order.Market, Side: order.Buy, Status: order.Filled, TimeInForce: order.ImmediateOrCancel, Amount: 0.00096, QuoteAmount: 25, AverageExecutedPrice: 26040.57,
				ExecutedAmount: 0.00096, Cost: 24.9989472, CostAsset: currency.USDT, Fee: 0.00000096, FeeAsset: currency.BTC, Date: time.UnixMilli(1693087635000), LastUpdated: time.UnixMilli(1693087635012),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.00000096}),
		},
		{
			name:  "spot limit order cancelled part filled",
			asset: asset.Spot,
			order: OpenOrder{
				OrderID: "1321003749386327573", OrderLinkID: "spot-test-08", Symbol: "BTCUSDT", Price: 15600, Quantity: 0.1, Side: "Buy", OrderStatus: "PartiallyFilledCanceled",
				AveragePrice: 15600, CumulativeExecutedQuantity: 0.05, CumulativeExecutedValue: 780, CumulativeExecutedFee: 0.00005, TimeInForce: "IOC", OrderType: "Limit",
				CreatedTime: types.Time(time.UnixMilli(1684738540559)), UpdatedTime: types.Time(time.UnixMilli(1684738540561)),
				CumulativeFeeDetail: map[currency.Code]types.Number{currency.BTC: 0.00005},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "1321003749386327573", ClientOrderID: "spot-test-08", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
				Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilledCancelled, TimeInForce: order.ImmediateOrCancel, Price: 15600, Amount: 0.1, AverageExecutedPrice: 15600,
				ExecutedAmount: 0.05, RemainingAmount: 0.05, Cost: 780, CostAsset: currency.USDT, Fee: 0.00005, FeeAsset: currency.BTC, Date: time.UnixMilli(1684738540559), LastUpdated: time.UnixMilli(1684738540561),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.00005}),
		},
		{
			// A spot market buy sized by value knows its base amount only from what it bought, so ending part filled leaves
			// none of it
			name:  "spot market buy by value cancelled part filled",
			asset: asset.Spot,
			order: OpenOrder{
				OrderID: "1321003749386327572", OrderLinkID: "spot-test-07", Symbol: "BTCUSDT", Quantity: 25, Side: "Buy", OrderStatus: "PartiallyFilledCanceled", AveragePrice: 26040.57,
				CumulativeExecutedQuantity: 0.0005, CumulativeExecutedValue: 13.020285, TimeInForce: "IOC", OrderType: "Market", MarketUnit: "quoteCoin",
				CreatedTime: types.Time(time.UnixMilli(1693087635000)), UpdatedTime: types.Time(time.UnixMilli(1693087635012)),
				CumulativeFeeDetail: map[currency.Code]types.Number{currency.BTC: 0.0000005},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "1321003749386327572", ClientOrderID: "spot-test-07", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
				Type: order.Market, Side: order.Buy, Status: order.PartiallyFilledCancelled, TimeInForce: order.ImmediateOrCancel, Amount: 0.0005, QuoteAmount: 25,
				AverageExecutedPrice: 26040.57, ExecutedAmount: 0.0005, Cost: 13.020285, CostAsset: currency.USDT, Fee: 0.0000005, FeeAsset: currency.BTC, Date: time.UnixMilli(1693087635000),
				LastUpdated: time.UnixMilli(1693087635012),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.0000005}),
		},
		{
			// A spot market sell is sized by value too when its marketUnit is quoteCoin
			name:  "spot market sell by value cancelled part filled",
			asset: asset.Spot,
			order: OpenOrder{
				OrderID: "1321003749386327574", OrderLinkID: "spot-test-09", Symbol: "BTCUSDT", Quantity: 50, Side: "Sell", OrderStatus: "PartiallyFilledCanceled", AveragePrice: 26040.57,
				CumulativeExecutedQuantity: 0.00096, CumulativeExecutedValue: 24.9989472, TimeInForce: "IOC", OrderType: "Market", MarketUnit: "quoteCoin",
				CreatedTime: types.Time(time.UnixMilli(1693087635000)), UpdatedTime: types.Time(time.UnixMilli(1693087635012)),
				CumulativeFeeDetail: map[currency.Code]types.Number{currency.USDT: 0.0249989472},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "1321003749386327574", ClientOrderID: "spot-test-09", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
				Type: order.Market, Side: order.Sell, Status: order.PartiallyFilledCancelled, TimeInForce: order.ImmediateOrCancel, Amount: 0.00096, QuoteAmount: 50,
				AverageExecutedPrice: 26040.57, ExecutedAmount: 0.00096, Cost: 24.9989472, CostAsset: currency.USDT, Fee: 0.0249989472, FeeAsset: currency.USDT, Date: time.UnixMilli(1693087635000),
				LastUpdated: time.UnixMilli(1693087635012),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.USDT, Amount: 0.0249989472}),
		},
		{
			// A spot market sell is sized in the base coin unless its marketUnit says otherwise
			name:  "spot market sell cancelled part filled",
			asset: asset.Spot,
			order: OpenOrder{
				OrderID: "1321003749386327576", OrderLinkID: "spot-test-14", Symbol: "BTCUSDT", Quantity: 0.004, Side: "Sell", OrderStatus: "PartiallyFilledCanceled", AveragePrice: 26040.57,
				CumulativeExecutedQuantity: 0.001, CumulativeExecutedValue: 26.04057, TimeInForce: "IOC", OrderType: "Market",
				CreatedTime: types.Time(time.UnixMilli(1693087635000)), UpdatedTime: types.Time(time.UnixMilli(1693087635012)),
				CumulativeFeeDetail: map[currency.Code]types.Number{currency.USDT: 0.02604057},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "1321003749386327576", ClientOrderID: "spot-test-14", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
				Type: order.Market, Side: order.Sell, Status: order.PartiallyFilledCancelled, TimeInForce: order.ImmediateOrCancel, Amount: 0.004, AverageExecutedPrice: 26040.57,
				ExecutedAmount: 0.001, RemainingAmount: 0.003, Cost: 26.04057, CostAsset: currency.USDT, Fee: 0.02604057, FeeAsset: currency.USDT, Date: time.UnixMilli(1693087635000), LastUpdated: time.UnixMilli(1693087635012),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.USDT, Amount: 0.02604057}),
		},
		{
			name:  "spot market buy by quantity cancelled part filled",
			asset: asset.Spot,
			order: OpenOrder{
				OrderID: "1321003749386327583", OrderLinkID: "spot-test-15", Symbol: "BTCUSDT", Quantity: 0.007, Side: "Buy", OrderStatus: "PartiallyFilledCanceled", AveragePrice: 26040.57,
				CumulativeExecutedQuantity: 0.002, CumulativeExecutedValue: 52.08114, TimeInForce: "IOC", OrderType: "Market", MarketUnit: "baseCoin",
				CreatedTime: types.Time(time.UnixMilli(1693087635000)), UpdatedTime: types.Time(time.UnixMilli(1693087635012)),
				CumulativeFeeDetail: map[currency.Code]types.Number{currency.BTC: 0.000002},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "1321003749386327583", ClientOrderID: "spot-test-15", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
				Type: order.Market, Side: order.Buy, Status: order.PartiallyFilledCancelled, TimeInForce: order.ImmediateOrCancel, Amount: 0.007, AverageExecutedPrice: 26040.57,
				ExecutedAmount: 0.002, RemainingAmount: 0.005, Cost: 52.08114, CostAsset: currency.USDT, Fee: 0.000002, FeeAsset: currency.BTC, Date: time.UnixMilli(1693087635000), LastUpdated: time.UnixMilli(1693087635012),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.000002}),
		},
		{
			// An untriggered take profit has charged nothing, which an empty cumFeeDetail reports
			name:  "USDT margined dated contract take profit",
			asset: asset.USDTMarginedFutures,
			order: OpenOrder{
				OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f30", OrderLinkID: "linear-tp-002", Symbol: "BTCUSDT-25DEC26", Price: 90000, Quantity: 0.01, Side: "Sell",
				OrderStatus: "Untriggered", LeavesQuantity: 0.01, TimeInForce: "GTC", OrderType: "Limit", StopOrderType: "TakeProfit", TriggerPrice: 89900, ReduceOnly: true,
				CreatedTime: types.Time(time.UnixMilli(1791884000000)), UpdatedTime: types.Time(time.UnixMilli(1791884000000)), CumulativeFeeDetail: map[currency.Code]types.Number{},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f30", ClientOrderID: "linear-tp-002", Pair: currency.NewPairWithDelimiter("BTC", "USDT-25DEC26", "_"),
				AssetType: asset.USDTMarginedFutures, Type: order.TakeProfitLimit, Side: order.Sell, Status: order.Pending, TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 90000,
				Amount: 0.01, TriggerPrice: 89900, RemainingAmount: 0.01, CostAsset: currency.USDT, SettlementCurrency: currency.USDT,
				Date: time.UnixMilli(1791884000000), LastUpdated: time.UnixMilli(1791884000000),
			},
			fees: mustFees(t).WithFeeAsset(currency.USDT),
		},
		{
			// A conditional market order is reported as the market order it becomes, with its condition in stopOrderType
			name:  "USDT margined conditional market order",
			asset: asset.USDTMarginedFutures,
			order: OpenOrder{
				OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f31", OrderLinkID: "linear-stop-001", Symbol: "BTCUSDT", Quantity: 0.01, Side: "Buy",
				OrderStatus: "Untriggered", LeavesQuantity: 0.01, TimeInForce: "IOC", OrderType: "Market", StopOrderType: "Stop", TriggerPrice: 95000,
				CreatedTime: types.Time(time.UnixMilli(1791884000000)), UpdatedTime: types.Time(time.UnixMilli(1791884000000)), CumulativeFeeDetail: map[currency.Code]types.Number{},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f31", ClientOrderID: "linear-stop-001", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"),
				AssetType: asset.USDTMarginedFutures, Type: order.StopMarket, Side: order.Buy, Status: order.Pending, TimeInForce: order.ImmediateOrCancel,
				Amount: 0.01, TriggerPrice: 95000, RemainingAmount: 0.01, CostAsset: currency.USDT, SettlementCurrency: currency.USDT,
				Date: time.UnixMilli(1791884000000), LastUpdated: time.UnixMilli(1791884000000),
			},
			fees: mustFees(t).WithFeeAsset(currency.USDT),
		},
		{
			// An order placed with a quantity of zero, reduceOnly and closeOnTrigger closes the whole position
			name:  "USDT margined order closing a whole position cancelled part filled",
			asset: asset.USDTMarginedFutures,
			order: OpenOrder{
				OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f40", OrderLinkID: "linear-close-all-001", Symbol: "BTCUSDT", Side: "Sell", OrderStatus: "Cancelled", AveragePrice: 82600,
				CumulativeExecutedQuantity: 0.1, CumulativeExecutedValue: 8260, TimeInForce: "IOC", OrderType: "Market", ReduceOnly: true, CloseOnTrigger: true,
				CreatedTime: types.Time(time.UnixMilli(1791884000000)), UpdatedTime: types.Time(time.UnixMilli(1791884000005)),
				CumulativeFeeDetail: map[currency.Code]types.Number{currency.USDT: 4.543},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f40", ClientOrderID: "linear-close-all-001", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"),
				AssetType: asset.USDTMarginedFutures, Type: order.Market, Side: order.Sell, Status: order.Cancelled, TimeInForce: order.ImmediateOrCancel, ReduceOnly: true,
				AverageExecutedPrice: 82600, ExecutedAmount: 0.1, Cost: 8260, CostAsset: currency.USDT, Fee: 4.543, FeeAsset: currency.USDT, SettlementCurrency: currency.USDT,
				Date: time.UnixMilli(1791884000000), LastUpdated: time.UnixMilli(1791884000005),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.USDT, Amount: 4.543}).WithFeeAsset(currency.USDT),
		},
		{
			name:  "USDT margined reduce-only market order cancelled part filled",
			asset: asset.USDTMarginedFutures,
			order: OpenOrder{
				OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f42", OrderLinkID: "linear-reduce-001", Symbol: "BTCUSDT", Quantity: 0.5, Side: "Sell", OrderStatus: "Cancelled", CancelType: "CancelByReduceOnly",
				AveragePrice: 82600, CumulativeExecutedQuantity: 0.124991, CumulativeExecutedValue: 10324.2566, TimeInForce: "IOC", OrderType: "Market", ReduceOnly: true,
				CreatedTime: types.Time(time.UnixMilli(1791884000000)), UpdatedTime: types.Time(time.UnixMilli(1791884000005)),
				CumulativeFeeDetail: map[currency.Code]types.Number{currency.USDT: 5.67834113},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f42", ClientOrderID: "linear-reduce-001", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"),
				AssetType: asset.USDTMarginedFutures, Type: order.Market, Side: order.Sell, Status: order.Cancelled, TimeInForce: order.ImmediateOrCancel, ReduceOnly: true,
				Amount: 0.5, AverageExecutedPrice: 82600, ExecutedAmount: 0.124991, RemainingAmount: 0.375009, Cost: 10324.2566, CostAsset: currency.USDT, Fee: 5.67834113, FeeAsset: currency.USDT,
				SettlementCurrency: currency.USDT, Date: time.UnixMilli(1791884000000), LastUpdated: time.UnixMilli(1791884000005),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.USDT, Amount: 5.67834113}).WithFeeAsset(currency.USDT),
		},
		{
			// A derivative's single fee is the one charged in its settle coin, and its fees keep those charged in MNT
			name:  "USDT margined order charged in USDT and MNT",
			asset: asset.USDTMarginedFutures,
			order: OpenOrder{
				OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f44", OrderLinkID: "linear-mnt-001", Symbol: "BTCUSDT", Price: 81000, Quantity: 0.02, Side: "Buy", OrderStatus: "Filled",
				AveragePrice: 81000, CumulativeExecutedQuantity: 0.02, CumulativeExecutedValue: 1620, CumulativeExecutedFee: 0.324, TimeInForce: "GTC", OrderType: "Limit",
				CreatedTime: types.Time(time.UnixMilli(1791884000000)), UpdatedTime: types.Time(time.UnixMilli(1791884000005)),
				CumulativeFeeDetail: map[currency.Code]types.Number{currency.USDT: 0.324, currency.MNT: 0.00242968},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f44", ClientOrderID: "linear-mnt-001", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"),
				AssetType: asset.USDTMarginedFutures, Type: order.Limit, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel, Price: 81000, Amount: 0.02,
				AverageExecutedPrice: 81000, ExecutedAmount: 0.02, Cost: 1620, CostAsset: currency.USDT, Fee: 0.324, FeeAsset: currency.USDT, SettlementCurrency: currency.USDT,
				Date: time.UnixMilli(1791884000000), LastUpdated: time.UnixMilli(1791884000005),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.MNT, Amount: 0.00242968}, order.FeeAmount{Currency: currency.USDT, Amount: 0.324}).WithFeeAsset(currency.USDT),
		},
		{
			// A fee charged in MNT alone leaves no single fee in the settle coin
			name:  "USDT margined order charged in MNT alone",
			asset: asset.USDTMarginedFutures,
			order: OpenOrder{
				OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f45", OrderLinkID: "linear-mnt-002", Symbol: "BTCUSDT", Price: 81000, Quantity: 0.02, Side: "Buy", OrderStatus: "Filled",
				AveragePrice: 81000, CumulativeExecutedQuantity: 0.02, CumulativeExecutedValue: 1620, TimeInForce: "GTC", OrderType: "Limit",
				CreatedTime: types.Time(time.UnixMilli(1791884000000)), UpdatedTime: types.Time(time.UnixMilli(1791884000005)),
				CumulativeFeeDetail: map[currency.Code]types.Number{currency.MNT: 0.00242968},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f45", ClientOrderID: "linear-mnt-002", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"),
				AssetType: asset.USDTMarginedFutures, Type: order.Limit, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel, Price: 81000, Amount: 0.02,
				AverageExecutedPrice: 81000, ExecutedAmount: 0.02, Cost: 1620, CostAsset: currency.USDT, SettlementCurrency: currency.USDT,
				Date: time.UnixMilli(1791884000000), LastUpdated: time.UnixMilli(1791884000005),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.MNT, Amount: 0.00242968}).WithFeeAsset(currency.USDT),
		},
		{
			// An order from before cumFeeDetail lacks it, and reports its fees in cumExecFee, in the settle coin
			name:  "USDT margined order without cumFeeDetail",
			asset: asset.USDTMarginedFutures,
			order: OpenOrder{
				OrderID: "c1956690-b731-4191-97c0-94b00422231b", OrderLinkID: "linear-002", Symbol: "BTCUSDT", Price: 26000, Quantity: 0.02, Side: "Buy", OrderStatus: "Filled",
				AveragePrice: 26000, CumulativeExecutedQuantity: 0.02, CumulativeExecutedValue: 520, CumulativeExecutedFee: 0.286, TimeInForce: "GTC", OrderType: "Limit",
				CreatedTime: types.Time(time.UnixMilli(1693086704010)), UpdatedTime: types.Time(time.UnixMilli(1693086704012)),
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "c1956690-b731-4191-97c0-94b00422231b", ClientOrderID: "linear-002", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"),
				AssetType: asset.USDTMarginedFutures, Type: order.Limit, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel, Price: 26000, Amount: 0.02,
				AverageExecutedPrice: 26000, ExecutedAmount: 0.02, Cost: 520, CostAsset: currency.USDT, Fee: 0.286, FeeAsset: currency.USDT, SettlementCurrency: currency.USDT,
				Date: time.UnixMilli(1693086704010), LastUpdated: time.UnixMilli(1693086704012),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.USDT, Amount: 0.286}),
		},
		{
			// Bybit documents Block trade-Limit as an order type only unified account block trades return; they trade as limit
			// orders
			name:  "block trade limit order",
			asset: asset.USDTMarginedFutures,
			order: OpenOrder{
				OrderID: "f2a1b3c4-5d6e-4f70-8192-a3b4c5d6e7f8", OrderLinkID: "linear-block-001", Symbol: "BTCUSDT", Price: 26000, Quantity: 0.02, Side: "Buy",
				OrderStatus: "Filled", TimeInForce: "GTC", OrderType: "Block trade-Limit", CreatedTime: types.Time(time.UnixMilli(1693086704010)),
				UpdatedTime: types.Time(time.UnixMilli(1693086704012)),
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "f2a1b3c4-5d6e-4f70-8192-a3b4c5d6e7f8", ClientOrderID: "linear-block-001", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"),
				AssetType: asset.USDTMarginedFutures, Type: order.Limit, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel, Price: 26000,
				Amount: 0.02, CostAsset: currency.USDT, SettlementCurrency: currency.USDT, Date: time.UnixMilli(1693086704010), LastUpdated: time.UnixMilli(1693086704012),
			},
		},
		{
			// A block trade's roll back has no GoCryptoTrader counterpart, so it keeps no type rather than failing
			name:  "block trade roll back",
			asset: asset.USDTMarginedFutures,
			order: OpenOrder{
				OrderID: "f2a1b3c4-5d6e-4f70-8192-a3b4c5d6e7f9", OrderLinkID: "linear-block-002", Symbol: "BTCUSDT", Price: 26000, Quantity: 0.02, Side: "Sell",
				OrderStatus: "Filled", TimeInForce: "GTC", OrderType: "Block trade Roll Back", CreatedTime: types.Time(time.UnixMilli(1693086705010)),
				UpdatedTime: types.Time(time.UnixMilli(1693086705012)),
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "f2a1b3c4-5d6e-4f70-8192-a3b4c5d6e7f9", ClientOrderID: "linear-block-002", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"),
				AssetType: asset.USDTMarginedFutures, Type: order.UnknownType, Side: order.Sell, Status: order.Filled, TimeInForce: order.GoodTillCancel, Price: 26000,
				Amount: 0.02, CostAsset: currency.USDT, SettlementCurrency: currency.USDT, Date: time.UnixMilli(1693086705010), LastUpdated: time.UnixMilli(1693086705012),
			},
		},
		{
			// An RPI order rests on the book as a post only order
			name:  "USDC margined RPI order",
			asset: asset.USDCMarginedFutures,
			order: OpenOrder{
				OrderID: "9a3c6f8e-5d21-4b7a-8c3e-1f2d4a6b8c90", OrderLinkID: "usdc-001", Symbol: "ETHPERP", Price: 2600, Quantity: 0.5, Side: "Buy", OrderStatus: "New",
				LeavesQuantity: 0.5, TimeInForce: "RPI", OrderType: "Limit", CreatedTime: types.Time(time.UnixMilli(1705017413000)),
				UpdatedTime: types.Time(time.UnixMilli(1705017413000)), CumulativeFeeDetail: map[currency.Code]types.Number{},
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "9a3c6f8e-5d21-4b7a-8c3e-1f2d4a6b8c90", ClientOrderID: "usdc-001", Pair: currency.NewPairWithDelimiter("ETH", "PERP", "-"),
				AssetType: asset.USDCMarginedFutures, Type: order.Limit, Side: order.Buy, Status: order.New, TimeInForce: order.PostOnly, Price: 2600, Amount: 0.5,
				RemainingAmount: 0.5, CostAsset: currency.USDC, SettlementCurrency: currency.USDC, Date: time.UnixMilli(1705017413000), LastUpdated: time.UnixMilli(1705017413000),
			},
			fees: mustFees(t).WithFeeAsset(currency.USDC),
		},
		{
			// Inverse orders settle in their base coin and report their fees in cumExecFee
			name:  "coin margined futures order",
			asset: asset.CoinMarginedFutures,
			order: OpenOrder{
				OrderID: "8e1a2b3c-4d5e-4f60-8172-93a4b5c6d7e8", OrderLinkID: "inverse-001", Symbol: "ADAUSD", Price: 0.5, Quantity: 100, Side: "Buy",
				OrderStatus: "PartiallyFilled", AveragePrice: 0.5, LeavesQuantity: 50, CumulativeExecutedQuantity: 50, CumulativeExecutedValue: 100,
				CumulativeExecutedFee: 0.055, TimeInForce: "GTC", OrderType: "Limit", CreatedTime: types.Time(time.UnixMilli(1704941124000)),
				UpdatedTime: types.Time(time.UnixMilli(1704941125000)),
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "8e1a2b3c-4d5e-4f60-8172-93a4b5c6d7e8", ClientOrderID: "inverse-001", Pair: currency.NewPairWithDelimiter("ADA", "USD", "_"),
				AssetType: asset.CoinMarginedFutures, Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel, Price: 0.5,
				Amount: 100, AverageExecutedPrice: 0.5, ExecutedAmount: 50, RemainingAmount: 50, Cost: 100, CostAsset: currency.ADA, Fee: 0.055, FeeAsset: currency.ADA, SettlementCurrency: currency.ADA,
				Date: time.UnixMilli(1704941124000), LastUpdated: time.UnixMilli(1704941125000),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.ADA, Amount: 0.055}),
		},
		{
			// An option named with a USDT suffix settles in USDT, and reports its fees in cumExecFee
			name:  "USDT settled option order",
			asset: asset.Options,
			order: OpenOrder{
				OrderID: "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a", OrderLinkID: "option-test-001", Symbol: "BTC-13MAR26-48000-C-USDT", Price: 3500, Quantity: 0.5,
				Side: "Sell", OrderStatus: "Cancelled", AveragePrice: 3500, CumulativeExecutedQuantity: 0.3, CumulativeExecutedValue: 1050, CumulativeExecutedFee: 0.6,
				TimeInForce: "GTC", OrderType: "Limit", CreatedTime: types.Time(time.UnixMilli(1772000000000)), UpdatedTime: types.Time(time.UnixMilli(1772000005000)),
			},
			exp: order.Detail{
				Exchange: ex.Name, OrderID: "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a", ClientOrderID: "option-test-001", Pair: currency.NewPairWithDelimiter("BTC", "13MAR26-48000-C-USDT", "-"),
				AssetType: asset.Options, Type: order.Limit, Side: order.Sell, Status: order.Cancelled, TimeInForce: order.GoodTillCancel, Price: 3500, Amount: 0.5,
				AverageExecutedPrice: 3500, ExecutedAmount: 0.3, RemainingAmount: 0.2, Cost: 1050, CostAsset: currency.USDT, Fee: 0.6, FeeAsset: currency.USDT, SettlementCurrency: currency.USDT,
				Date: time.UnixMilli(1772000000000), LastUpdated: time.UnixMilli(1772000005000),
			},
			fees: mustFees(t, order.FeeAmount{Currency: currency.USDT, Amount: 0.6}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ex.orderDetail(&tc.order, tc.asset, currency.EMPTYPAIR)
			require.NoErrorf(t, err, "orderDetail must not error for a %s", tc.name)
			exp := tc.exp
			exp.Fees = tc.fees
			assert.Equalf(t, &exp, got, "orderDetail should convert a %s", tc.name)
		})
	}

	// A spot market buy sized by value has bought nothing of its base amount until it fills, yet stays an open order
	untriggered, err := ex.orderDetail(&OpenOrder{
		OrderID: "2132879318752520963", Symbol: "BTCUSDT", Quantity: 100, Side: "Buy", OrderStatus: "Untriggered", TimeInForce: "IOC",
		OrderType: "Market", StopOrderType: "tpslOrder", TriggerPrice: 90000, MarketUnit: "quoteCoin",
	}, asset.Spot, currency.EMPTYPAIR)
	require.NoError(t, err, "orderDetail must not error for an untriggered spot market buy sized by value")
	assert.True(t, untriggered.IsActive(), "orderDetail should leave an untriggered spot market buy sized by value active")

	// The known pair of one linear asset is not taken for an order of the other's
	_, err = ex.orderDetail(&OpenOrder{Symbol: "BTCPERP", Side: "Buy", OrderType: "Limit", TimeInForce: "GTC"}, asset.USDTMarginedFutures, currency.NewPair(currency.BTC, currency.PERP))
	require.ErrorIs(t, err, currency.ErrPairNotFound, "orderDetail must not take a known pair for a USDC margined order asked for as USDT margined")
	_, err = ex.orderDetail(&OpenOrder{Symbol: "BTCUSDT-16OCT26", Side: "Buy", OrderType: "Limit", TimeInForce: "GTC"}, asset.USDCMarginedFutures, currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("16OCT26")))
	require.ErrorIs(t, err, currency.ErrPairNotFound, "orderDetail must not take a known pair for a USDT margined order asked for as USDC margined")
	expired, err := ex.orderDetail(&OpenOrder{Symbol: "BTCUSDT-16OCT26", Side: "Buy", OrderType: "Limit", TimeInForce: "GTC"}, asset.USDTMarginedFutures, currency.NewPair(currency.BTC, currency.NewCode("USDT-16OCT26")))
	require.NoError(t, err, "orderDetail must not error for an expired USDT margined future its caller knows")
	assert.Equal(t, currency.USDT, expired.SettlementCurrency, "orderDetail should settle an expired USDT margined future in USDT")

	// An order whose symbol is no longer an available pair takes the pair its caller knows, and keeps a listed one's own
	delisted := currency.NewPairWithDelimiter("XYZ", "USDT", "")
	got, err := ex.orderDetail(&OpenOrder{Symbol: "XYZUSDT", Side: "Buy", OrderType: "Limit", TimeInForce: "GTC"}, asset.Spot, delisted)
	require.NoError(t, err, "orderDetail must not error for an order of a pair its caller knows")
	assert.Equal(t, delisted, got.Pair, "orderDetail should take the known pair of an order whose symbol is no longer available")
	got, err = ex.orderDetail(&OpenOrder{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", TimeInForce: "GTC"}, asset.Spot, delisted)
	require.NoError(t, err, "orderDetail must not error for an order of an available pair")
	assert.True(t, currency.NewBTCUSDT().Equal(got.Pair), "orderDetail should take an available pair's own match over the known pair")

	// An asset Bybit does not trade has no cost currency, even when its pairs are stored
	require.NoError(t, ex.CurrencyPairs.Store(asset.Margin, &currency.PairStore{AssetEnabled: true, Available: currency.Pairs{currency.NewBTCUSDT()}}), "Store must not error")
	// Their names say they are rejected, as the cases above include an unknown order type that orderDetail accepts
	for _, tc := range []struct {
		name  string
		asset asset.Item
		order OpenOrder
		err   error
	}{
		{name: "symbol that names no available pair", asset: asset.Spot, order: OpenOrder{Symbol: "ZZZQUSDT", Side: "Buy", OrderType: "Limit", TimeInForce: "GTC"}, err: currency.ErrPairNotFound},
		{name: "unknown order type", asset: asset.Spot, order: OpenOrder{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Iceberg", TimeInForce: "GTC"}, err: order.ErrUnrecognisedOrderType},
		{name: "unknown side", asset: asset.Spot, order: OpenOrder{Symbol: "BTCUSDT", Side: "Hold", OrderType: "Limit", TimeInForce: "GTC"}, err: order.ErrSideIsInvalid},
		{name: "unknown time in force", asset: asset.Spot, order: OpenOrder{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", TimeInForce: "Forever"}, err: order.ErrInvalidTimeInForce},
		{name: "asset Bybit does not trade", asset: asset.Margin, order: OpenOrder{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", TimeInForce: "GTC"}, err: asset.ErrNotSupported},
		{name: "fee without a coin", asset: asset.Spot, order: OpenOrder{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", TimeInForce: "GTC", CumulativeFeeDetail: map[currency.Code]types.Number{currency.EMPTYCODE: 0.1}}, err: currency.ErrCurrencyCodeEmpty},
	} {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ex.orderDetail(&tc.order, tc.asset, currency.EMPTYPAIR)
			assert.ErrorIsf(t, err, tc.err, "orderDetail should reject an order with a %s", tc.name)
		})
	}
}

func TestOrderCostCurrency(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		asset  asset.Item
		pair   currency.Pair
		symbol string
		exp    currency.Code
	}{
		// Spot orders cost their quote currency, and derivatives their settle coin
		{asset: asset.Spot, pair: currency.NewBTCUSDT(), symbol: "BTCUSDT", exp: currency.USDT},
		{asset: asset.Spot, pair: currency.NewPair(currency.ETH, currency.BTC), symbol: "ETHBTC", exp: currency.BTC},
		{asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), symbol: "BTCUSDT", exp: currency.USDT},
		{asset: asset.USDCMarginedFutures, pair: currency.NewPair(currency.ETH, currency.PERP), symbol: "ETHPERP", exp: currency.USDC},
		// Inverse contracts settle in their base coin
		{asset: asset.CoinMarginedFutures, pair: currency.NewPair(currency.ADA, currency.USD), symbol: "ADAUSD", exp: currency.ADA},
		{asset: asset.CoinMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "USDH26", "_"), symbol: "BTCUSDH26", exp: currency.BTC},
		// currency.NewPairFromString splits a symbol without a delimiter after three characters
		{asset: asset.CoinMarginedFutures, pair: currency.NewPair(currency.NewCode("DOG"), currency.NewCode("EUSD")), symbol: "DOGEUSD", exp: currency.DOGE},
		{asset: asset.CoinMarginedFutures, pair: currency.NewPair(currency.NewCode("SUS"), currency.NewCode("DEUSDH27")), symbol: "SUSDEUSDH27", exp: currency.NewCode("SUSDE")},
		// An inverse symbol without USD leaves the pair's base
		{asset: asset.CoinMarginedFutures, pair: currency.NewPair(currency.BTC, currency.EUR), symbol: "BTCEUR", exp: currency.BTC},
		// Options settle in USDC, unless named with a USDT suffix
		{asset: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"), symbol: "BTC-26NOV24-92000-C", exp: currency.USDC},
		{asset: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "13MAR26-48000-C-USDT", "-"), symbol: "BTC-13MAR26-48000-C-USDT", exp: currency.USDT},
	} {
		t.Run(tc.asset.String()+" "+tc.symbol, func(t *testing.T) {
			t.Parallel()
			got, err := orderCostCurrency(tc.asset, tc.pair, tc.symbol)
			require.NoErrorf(t, err, "orderCostCurrency must not error for %s %s", tc.asset, tc.symbol)
			assert.Equalf(t, tc.exp, got, "orderCostCurrency should return the currency %s %s orders cost", tc.asset, tc.symbol)
		})
	}
	_, err := orderCostCurrency(asset.Margin, currency.NewBTCUSDT(), "BTCUSDT")
	assert.ErrorIs(t, err, asset.ErrNotSupported, "orderCostCurrency should reject an asset Bybit does not trade")
}

func TestOrderFees(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		asset      asset.Item
		settle     currency.Code
		detail     map[currency.Code]types.Number
		cumExecFee types.Number
		exp        order.Fees
	}{
		// Inverse and option orders report their fees in cumExecFee, in the settle coin
		{name: "coin margined futures", asset: asset.CoinMarginedFutures, settle: currency.ADA, cumExecFee: 0.055, exp: mustFees(t, order.FeeAmount{Currency: currency.ADA, Amount: 0.055})},
		{name: "options", asset: asset.Options, settle: currency.USDC, cumExecFee: 0.6, exp: mustFees(t, order.FeeAmount{Currency: currency.USDC, Amount: 0.6})},
		// Spot and linear orders report their fees per coin in cumFeeDetail, and cumExecFee is deprecated for them
		{
			name: "spot", asset: asset.Spot, settle: currency.USDT, cumExecFee: 0.00004,
			detail: map[currency.Code]types.Number{currency.BTC: 0.00004, currency.MNT: 0.00242968},
			exp:    mustFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.00004}, order.FeeAmount{Currency: currency.MNT, Amount: 0.00242968}),
		},
		// A derivative's single fee is the one charged in its settle coin
		{name: "USDC margined futures", asset: asset.USDCMarginedFutures, settle: currency.USDC, detail: map[currency.Code]types.Number{currency.USDC: 0.61022}, exp: mustFees(t, order.FeeAmount{Currency: currency.USDC, Amount: 0.61022}).WithFeeAsset(currency.USDC)},
		// An empty cumFeeDetail reports that nothing was charged
		{name: "USDT margined futures without fees", asset: asset.USDTMarginedFutures, settle: currency.USDT, detail: map[currency.Code]types.Number{}, exp: mustFees(t).WithFeeAsset(currency.USDT)},
		// A spot order without cumFeeDetail leaves its fees unreported, as cumExecFee does not name their coin
		{name: "spot before cumFeeDetail", asset: asset.Spot, settle: currency.USDT, cumExecFee: 0.00004},
		{name: "USDC margined futures before cumFeeDetail", asset: asset.USDCMarginedFutures, settle: currency.USDC, cumExecFee: 0.61022, exp: mustFees(t, order.FeeAmount{Currency: currency.USDC, Amount: 0.61022})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := orderFees(tc.asset, tc.settle, tc.detail, tc.cumExecFee)
			require.NoErrorf(t, err, "orderFees must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "orderFees should return the fees of %s", tc.name)
		})
	}
	// A linear order's cumFeeDetail decides its fees whatever its cumExecFee holds, and an order from before
	// cumFeeDetail reports a non-zero cumExecFee, a rebate included, in the settle coin
	for _, linear := range []struct {
		asset  asset.Item
		settle currency.Code
	}{
		{asset: asset.USDTMarginedFutures, settle: currency.USDT},
		{asset: asset.USDCMarginedFutures, settle: currency.USDC},
	} {
		for _, tc := range []struct {
			name       string
			detail     map[currency.Code]types.Number
			cumExecFee types.Number
			exp        order.Fees
		}{
			{name: "charged in MNT", detail: map[currency.Code]types.Number{currency.MNT: 0.00242968}, cumExecFee: 0.286, exp: mustFees(t, order.FeeAmount{Currency: currency.MNT, Amount: 0.00242968}).WithFeeAsset(linear.settle)},
			{name: "charged in MNT beside a rebate", detail: map[currency.Code]types.Number{currency.MNT: 0.00242968}, cumExecFee: -0.052, exp: mustFees(t, order.FeeAmount{Currency: currency.MNT, Amount: 0.00242968}).WithFeeAsset(linear.settle)},
			{name: "charged in the settle coin and MNT", detail: map[currency.Code]types.Number{linear.settle: 0.324, currency.MNT: 0.00242968}, cumExecFee: 0.324, exp: mustFees(t, order.FeeAmount{Currency: linear.settle, Amount: 0.324}, order.FeeAmount{Currency: currency.MNT, Amount: 0.00242968}).WithFeeAsset(linear.settle)},
			{name: "without fees beside a cumExecFee", detail: map[currency.Code]types.Number{}, cumExecFee: 0.286, exp: mustFees(t).WithFeeAsset(linear.settle)},
			{name: "without fees beside a rebate", detail: map[currency.Code]types.Number{}, cumExecFee: -0.052, exp: mustFees(t).WithFeeAsset(linear.settle)},
			{name: "before cumFeeDetail", cumExecFee: 0.286, exp: mustFees(t, order.FeeAmount{Currency: linear.settle, Amount: 0.286})},
			{name: "fee of nine significant digits before cumFeeDetail", cumExecFee: 3.43585512, exp: mustFees(t, order.FeeAmount{Currency: linear.settle, Amount: 3.43585512})},
			{name: "fee under a cent before cumFeeDetail", cumExecFee: 0.00000052, exp: mustFees(t, order.FeeAmount{Currency: linear.settle, Amount: 0.00000052})},
			{name: "fee under 1e-8 before cumFeeDetail", cumExecFee: 0.000000004, exp: mustFees(t, order.FeeAmount{Currency: linear.settle, Amount: 0.000000004})},
			{name: "rebate before cumFeeDetail", cumExecFee: -0.052, exp: mustFees(t, order.FeeAmount{Currency: linear.settle, Amount: -0.052})},
			{name: "zero cumExecFee before cumFeeDetail"},
		} {
			t.Run(linear.asset.String()+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := orderFees(linear.asset, linear.settle, tc.detail, tc.cumExecFee)
				require.NoErrorf(t, err, "orderFees must not error for %s %s", linear.asset, tc.name)
				assert.Equalf(t, tc.exp, got, "orderFees should return the fees of %s %s", linear.asset, tc.name)
			})
		}
	}
	_, err := orderFees(asset.Spot, currency.USDT, map[currency.Code]types.Number{currency.EMPTYCODE: 0.1}, 0)
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "orderFees should reject a fee without a coin")
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	_, err := e.GetDepositAddress(t.Context(), currency.EMPTYCODE, "", "ETH")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetDepositAddress must require a currency")

	t.Run("several chains listed", func(t *testing.T) {
		t.Parallel()
		ex := restReplyTestInstance(t, map[string]string{"/v5/asset/deposit/query-address": `{"retCode":0,"retMsg":"success","result":{"coin":"USDT","chains":[{"chainType":"Ethereum (ERC20)","addressDeposit":"eth-address","tagDeposit":"","chain":"ETH"},{"chainType":"TRON (TRC20)","addressDeposit":"trx-address","tagDeposit":"","chain":"TRX"}]},"retExtInfo":{},"time":1760000000000}`})
		addr, err := ex.GetDepositAddress(t.Context(), currency.USDT, "", "TRX")
		require.NoError(t, err, "GetDepositAddress must not error for a chain Bybit lists second")
		assert.Equal(t, &deposit.Address{Address: "trx-address", Chain: "TRX"}, addr, "GetDepositAddress should return the address of the chain asked for")

		t.Run("no chain asked for", func(t *testing.T) {
			t.Parallel()
			addr, err := ex.GetDepositAddress(t.Context(), currency.USDT, "", "")
			require.NoError(t, err, "GetDepositAddress must not error without a chain")
			assert.Equal(t, &deposit.Address{Address: "eth-address", Chain: "ETH"}, addr, "GetDepositAddress should return the first address listed")
		})
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if !mockTests {
		addr, err := e.GetDepositAddress(t.Context(), currency.USDT, "", currency.ETH.String())
		require.NoError(t, err, "GetDepositAddress must not error")
		assert.NotEmpty(t, addr.Address, "GetDepositAddress should return an address")
		return
	}

	// A chain the account has no address on
	_, err = e.GetDepositAddress(t.Context(), currency.USDT, "", "SOL")
	if !e.HTTPRecording {
		require.ErrorIs(t, err, deposit.ErrAddressNotFound, "GetDepositAddress must report a chain without an address")
	}
	ctx := t.Context()
	for _, tc := range []struct {
		coin  currency.Code
		chain string
		exp   *deposit.Address
	}{
		{coin: currency.USDT, chain: "ETH", exp: &deposit.Address{Address: "XXXXXX", Chain: "ETH"}},
		{coin: currency.XRP, chain: "XRP", exp: &deposit.Address{Address: "XXXXXX", Tag: "100000123", Chain: "XRP"}},
	} {
		t.Run(tc.coin.String()+" on "+tc.chain, func(t *testing.T) {
			t.Parallel()
			addr, err := e.GetDepositAddress(ctx, tc.coin, "", tc.chain)
			require.NoErrorf(t, err, "GetDepositAddress must not error for %s on %s", tc.coin, tc.chain)
			if e.HTTPRecording {
				return
			}
			assert.Equalf(t, tc.exp, addr, "GetDepositAddress should return the %s address on %s", tc.coin, tc.chain)
		})
	}
}

func TestGetAvailableTransferChains(t *testing.T) {
	t.Parallel()
	refused, err := restReplyTestInstance(t, nil).GetAvailableTransferChains(t.Context(), currency.USDT)
	require.ErrorIs(t, err, errAPIResponse, "GetAvailableTransferChains must return Bybit's refusal")
	assert.Nil(t, refused, "GetAvailableTransferChains should return no chains when Bybit refuses to list them")
	withdrawable, err := restReplyTestInstance(t, map[string]string{"/v5/asset/coin/query-info": `{"retCode":0,"retMsg":"success","result":{"rows":[{"coin":"USDT","chains":[{"chain":"TRX","chainDeposit":"0","chainWithdraw":"1"}]}]},"retExtInfo":{},"time":1736395486989}`}).GetAvailableTransferChains(t.Context(), currency.USDT)
	require.NoError(t, err, "GetAvailableTransferChains must not error")
	assert.Equal(t, []string{"TRX"}, withdrawable, "GetAvailableTransferChains should return a chain open to withdrawals alone")
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	chains, err := e.GetAvailableTransferChains(t.Context(), currency.USDT)
	require.NoError(t, err, "GetAvailableTransferChains must not error")
	if !mockTests || e.HTTPRecording {
		assert.NotEmpty(t, chains, "GetAvailableTransferChains should return USDT's chains")
		return
	}
	// The TRON chain takes deposits but not withdrawals, and the closed Solana chain is left out
	assert.Equal(t, []string{"ETH", "TRX"}, chains, "GetAvailableTransferChains should return the chains open to deposits or withdrawals")
}

func TestWithdrawCryptocurrencyFunds(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawCryptocurrencyFunds(t.Context(), nil)
	require.ErrorIs(t, err, withdraw.ErrRequestCannotBeNil, "WithdrawCryptocurrencyFunds must reject a nil request")
	req := &withdraw.Request{Exchange: e.Name, Amount: -0.1, Currency: currency.LTC, Crypto: withdraw.CryptoRequest{Chain: currency.LTC.String(), Address: "XXXXXX"}}
	_, err = e.WithdrawCryptocurrencyFunds(t.Context(), req)
	require.ErrorContains(t, err, withdraw.ErrStrAmountMustBeGreaterThanZero, "WithdrawCryptocurrencyFunds must reject a negative amount")
	req.Amount, req.Crypto.Chain = 0.1, ""
	_, err = e.WithdrawCryptocurrencyFunds(t.Context(), req)
	require.ErrorIs(t, err, errMissingChainInformation, "WithdrawCryptocurrencyFunds must require a chain")
	req.Crypto.Chain = currency.LTC.String()

	for _, tc := range []struct {
		name, tag, token string
		exp              map[string]any
	}{
		{
			// Bybit needs the tag to match the address book entry of an address with a memo
			name: "address tag", tag: "100000123",
			exp: map[string]any{"coin": "XRP", "chain": "XRP", "address": "XXXXXX", "tag": "100000123", "amount": "25", "accountType": "FUND"},
		},
		{
			name: "idempotency token", token: "Withdrawal1",
			exp: map[string]any{"coin": "XRP", "chain": "XRP", "address": "XXXXXX", "amount": "25", "accountType": "FUND", "requestId": "Withdrawal1"},
		},
		{
			name: "address tag and idempotency token", tag: "100000123", token: "Withdrawal1",
			exp: map[string]any{"coin": "XRP", "chain": "XRP", "address": "XXXXXX", "tag": "100000123", "amount": "25", "accountType": "FUND", "requestId": "Withdrawal1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			withdrawal := &withdraw.Request{Exchange: e.Name, Amount: 25, Currency: currency.XRP, IdempotencyToken: tc.token, Crypto: withdraw.CryptoRequest{Chain: currency.XRP.String(), Address: "XXXXXX", AddressTag: tc.tag}}
			// Sent twice, as a retry has to repeat the token for Bybit to see that it is the same withdrawal
			for range 2 {
				ex, sent := newRequestCapture(t, `{"retCode":0,"retMsg":"success","result":{"id":"10196"},"retExtInfo":{},"time":1672196571239}`)
				before := time.Now().Truncate(time.Millisecond)
				_, err := ex.WithdrawCryptocurrencyFunds(t.Context(), withdrawal)
				require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
				var body map[string]any
				require.NoError(t, json.Unmarshal([]byte(sent()), &body), "WithdrawCryptocurrencyFunds must send one request")
				// The current time in milliseconds, which Bybit uses against withdrawal replays
				sentAt, ok := body["timestamp"].(float64)
				require.True(t, ok, "WithdrawCryptocurrencyFunds must send a numeric timestamp")
				assert.WithinRange(t, time.UnixMilli(int64(sentAt)), before, time.Now(), "WithdrawCryptocurrencyFunds should send the current time")
				delete(body, "timestamp")
				assert.Equal(t, tc.exp, body, "WithdrawCryptocurrencyFunds should send only the optional fields it is given")
			}
		})
	}

	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.WithdrawCryptocurrencyFunds(t.Context(), req)
		return err
	})

	if !mockTests || e.HTTPRecording {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		_, err = e.WithdrawCryptocurrencyFunds(t.Context(), req)
		require.ErrorIs(t, err, errAPIResponse, "WithdrawCryptocurrencyFunds must be refused for an address outside the address book")
		return
	}
	// Withdrawals are drawn from the funding wallet
	resp, err := e.WithdrawCryptocurrencyFunds(t.Context(), req)
	require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
	assert.Equal(t, &withdraw.ExchangeResponse{ID: "10195"}, resp, "WithdrawCryptocurrencyFunds should return the withdrawal ID")
}

func TestWithdrawFiatFunds(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawFiatFunds(t.Context(), &withdraw.Request{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFunds should not be supported")
}

func TestWithdrawFiatFundsToInternationalBank(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawFiatFundsToInternationalBank(t.Context(), &withdraw.Request{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFundsToInternationalBank should not be supported")
}

// spotOrderPage returns a page of one open spot order with orderID, and the cursor of the next page
func spotOrderPage(orderID, nextPageCursor string) string {
	return `{"category":"spot","nextPageCursor":"` + nextPageCursor + `","list":[{"orderId":"` + orderID + `","orderLinkId":"","symbol":"BTCUSDT","price":"15600","qty":"0.1","side":"Buy","orderStatus":"New","leavesQty":"0.1","timeInForce":"GTC","orderType":"Limit","createdTime":"1684738540559","updatedTime":"1684738540559","cumFeeDetail":{}}]}`
}

// orderListingEnds holds listings that end at a page repeating the cursor it was asked with, or a page without orders,
// whatever cursor the latter holds, and the IDs of the orders listed up to there
var orderListingEnds = []struct {
	name  string
	pages map[string]string
	exp   []string
}{
	{name: "a page repeating its cursor", pages: map[string]string{"": spotOrderPage("1", "c1"), "c1": spotOrderPage("2", "c1")}, exp: []string{"1", "2"}},
	{name: "a page without orders", pages: map[string]string{"": spotOrderPage("1", "c1"), "c1": `{"category":"spot","nextPageCursor":"c2","list":[]}`}, exp: []string{"1"}},
}

// unlistedSpotReply is a listing of Bybit's spot pairs holding two that are not available pairs, ZZNEWUSDT and ZZNEWBTC
const unlistedSpotReply = `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[{"symbol":"BTCUSDT","baseCoin":"BTC","quoteCoin":"USDT","status":"Trading"},{"symbol":"ZZNEWUSDT","baseCoin":"ZZNEW","quoteCoin":"USDT","status":"Trading"},{"symbol":"ZZNEWBTC","baseCoin":"ZZNEW","quoteCoin":"BTC","status":"Trading"}]},"retExtInfo":{},"time":1760000000000}`

// unlistedSymbols holds, for each asset, the symbol of an available pair, one that is not, and the latter's pair. Of the
// two for spot, unlistedSpotReply lists the first, and no pair with the second's quote coin
var unlistedSymbols = []struct {
	asset               asset.Item
	available, unlisted string
	pair                currency.Pair
}{
	{asset: asset.Spot, available: "BTCUSDT", unlisted: "ZZNEWUSDT", pair: currency.NewPairWithDelimiter("ZZNEW", "USDT", "_")},
	{asset: asset.Spot, available: "BTCUSDT", unlisted: "ZZOLDBRL", pair: currency.NewPairWithDelimiter("ZZOLD", "BRL", "_")},
	{asset: asset.USDTMarginedFutures, available: "BTCUSDT", unlisted: "BTCUSDT-16OCT26", pair: currency.NewPairWithDelimiter("BTC", "USDT-16OCT26", "_")},
	{asset: asset.USDCMarginedFutures, available: "BTCPERP", unlisted: "BTC-16OCT26", pair: currency.NewPairWithDelimiter("BTC", "16OCT26", "-")},
	{asset: asset.CoinMarginedFutures, available: "BTCUSD", unlisted: "BTCUSDU26", pair: currency.NewPairWithDelimiter("BTC", "USDU26", "_")},
	{asset: asset.Options, available: "BTC-13MAR26-48000-C-USDT", unlisted: "BTC-16OCT26-70000-C", pair: currency.NewPairWithDelimiter("BTC", "16OCT26-70000-C", "-")},
}

// unlistedOrderTestInstance returns an exchange that lists orders under path: on a first page, order 1 on an available
// pair and order 2 on a symbol that is not one; on a second page, order 3 on that symbol; and, when asked by status,
// order 4 on it. It lists Bybit's spot pairs when lookUp is set. It refuses a request it has answered, so a listing that
// asks for a page or the pairs again fails rather than asking forever
func unlistedOrderTestInstance(t *testing.T, path, available, unlisted string, lookUp bool) *Exchange {
	t.Helper()
	status := map[string]string{"/v5/order/realtime": "New", "/v5/order/history": "Filled"}[path]
	row := func(id, symbol, status string) string {
		return `{"orderId":"` + id + `","symbol":"` + symbol + `","price":"100","qty":"0.1","side":"Buy","orderStatus":"` + status + `","timeInForce":"GTC","orderType":"Limit"}`
	}
	page := func(cursor string, rows ...string) string {
		return `{"retCode":0,"retMsg":"OK","result":{"nextPageCursor":"` + cursor + `","list":[` + strings.Join(rows, ",") + `]},"retExtInfo":{},"time":1760000000000}`
	}
	var answered sync.Map
	ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		q, reply := r.URL.Query(), `{"retCode":10001,"retMsg":"params error","result":{},"retExtInfo":{},"time":1760000000000}`
		_, again := answered.LoadOrStore(r.URL.RequestURI(), true)
		switch {
		case again:
		case r.URL.Path == "/v5/market/instruments-info" && lookUp:
			reply = unlistedSpotReply
		case r.URL.Path != path:
		case q.Get("orderStatus") != "":
			reply = page("", row("4", unlisted, "Cancelled"))
		case q.Get("cursor") == "":
			reply = page("c1", row("1", available, status), row("2", unlisted, status))
		case q.Get("cursor") == "c1":
			reply = page("", row("3", unlisted, status))
		}
		_, err := fmt.Fprint(w, reply)
		assert.NoError(t, err, "writing the reply should not error")
	})
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	return ex
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetActiveOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetActiveOrders must reject a nil request")
	_, err = e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Type: order.AnyType})
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "GetActiveOrders must require a side")
	_, err = e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide})
	require.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "GetActiveOrders must require an order type")
	_, err = e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Margin, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetActiveOrders must reject an asset Bybit does not trade")
	_, err = restReplyTestInstance(t, nil).GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, errAPIResponse, "GetActiveOrders must return Bybit's refusal")
	// An order it cannot interpret fails the request rather than being reported wrongly
	unknownSide := restReplyTestInstance(t, map[string]string{"/v5/order/realtime": `{"retCode":0,"retMsg":"OK","result":{"category":"spot","nextPageCursor":"","list":[{"orderId":"1321003749386327599","orderLinkId":"spot-test-11","symbol":"BTCUSDT","price":"15600","qty":"0.1","side":"Hold","orderStatus":"New","leavesQty":"0.1","timeInForce":"GTC","orderType":"Limit","createdTime":"1684738540559","updatedTime":"1684738540559","cumFeeDetail":{}}]},"retExtInfo":{},"time":1760000000000}`})
	_, err = unknownSide.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "GetActiveOrders must reject an order of a side it does not know")
	for _, tc := range orderListingEnds {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := newPagingTestExchange(t, tc.pages).GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
			require.NoError(t, err, "GetActiveOrders must stop at the last page")
			ids := make([]string, len(got))
			for i := range got {
				ids[i] = got[i].OrderID
			}
			assert.Equal(t, tc.exp, ids, "GetActiveOrders should return the orders of each page up to the last")
		})
	}
	t.Run("one order, by its ID", func(t *testing.T) {
		t.Parallel()
		ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "201", r.URL.Query().Get("orderId"), "GetActiveOrders should ask for the order that req.FromOrderID names")
			_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":`+spotOrderPage("201", "")+`,"retExtInfo":{},"time":1760000000000}`)
			assert.NoError(t, err, "writing the reply should not error")
		})
		got, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, FromOrderID: "201", Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, got, 1, "GetActiveOrders must return the order")
		assert.Equal(t, "201", got[0].OrderID, "GetActiveOrders should return the order asked for")
	})
	t.Run("orders on a spot symbol that names no pair, for every pair", func(t *testing.T) {
		t.Parallel()
		got, err := unlistedOrderTestInstance(t, "/v5/order/realtime", "BTCUSDT", "ZZOLDZZZ", true).GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		require.ErrorIs(t, err, currency.ErrPairNotFound, "GetActiveOrders must return an error rather than leave orders out")
		assert.ErrorContains(t, err, "order 2:", "GetActiveOrders should name the first order whose pair cannot be found")
		assert.Empty(t, got, "GetActiveOrders should return no orders beside an error")
	})
	for _, tc := range unlistedSymbols {
		for _, req := range []struct {
			name   string
			pairs  currency.Pairs
			lookUp bool
			exp    []string
		}{
			{name: "every pair", lookUp: true, exp: []string{"1", "2", "3"}},
			{name: "an empty list of pairs", pairs: currency.Pairs{}, lookUp: true, exp: []string{"1", "2", "3"}},
			{name: "the empty pair", pairs: currency.Pairs{currency.EMPTYPAIR}, lookUp: true, exp: []string{"1", "2", "3"}},
			{name: "its pair", pairs: currency.Pairs{tc.pair}, exp: []string{"2", "3"}},
			{name: "its pair and another", pairs: currency.Pairs{currency.NewPair(currency.NewCode("ZZOTHER"), currency.USDT), tc.pair}, exp: []string{"2", "3"}},
			{name: "its pair the other way round", pairs: currency.Pairs{tc.pair.Swap()}, exp: []string{"2", "3"}},
		} {
			t.Run("orders on "+tc.asset.String()+" symbol "+tc.unlisted+", which is not an available pair, for "+req.name, func(t *testing.T) {
				t.Parallel()
				got, err := unlistedOrderTestInstance(t, "/v5/order/realtime", tc.available, tc.unlisted, req.lookUp).GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: tc.asset, Pairs: req.pairs, Side: order.AnySide, Type: order.AnyType})
				require.NoError(t, err, "GetActiveOrders must not error")
				ids := make([]string, len(got))
				for i := range got {
					ids[i] = got[i].OrderID
				}
				require.Equal(t, req.exp, ids, "GetActiveOrders must return the orders of the pairs asked for")
				for _, d := range got[len(got)-2:] {
					assert.Equalf(t, tc.pair, d.Pair, "GetActiveOrders should name the pair of order %s's symbol", d.OrderID)
				}
			})
		}
	}

	ctx := t.Context()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if !mockTests {
		for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
			t.Run("live "+a.String(), func(t *testing.T) {
				t.Parallel()
				_, err := e.GetActiveOrders(ctx, &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
				assert.NoErrorf(t, err, "GetActiveOrders should not error for %s", a)
			})
		}
		return
	}

	orders := newOrderFixtures(t)
	pairs, err := currency.NewPairsFromStrings([]string{"BTC_USDT", "BTC_ETH", "BTC_USDC"})
	require.NoError(t, err, "NewPairsFromStrings must not error")
	for _, tc := range []struct {
		name string
		req  *order.MultiOrderRequest
		exp  order.FilteredOrders
	}{
		{
			// Two pages, the first with an order on a pair Bybit no longer lists
			name: "spot",
			req:  &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.spotPartial, orders.spotNew, orders.spotDelistedNew, orders.spotTakeProfitStopLoss},
		},
		{
			name: "spot limit orders",
			req:  &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.Limit},
			exp:  order.FilteredOrders{orders.spotPartial, orders.spotNew, orders.spotDelistedNew},
		},
		{
			name: "spot pairs",
			req:  &order.MultiOrderRequest{Pairs: pairs, AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.spotPartial, orders.spotTakeProfitStopLoss},
		},
		{
			// USDT and USDC margined orders are requested by settle coin
			name: "USDT margined futures",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{usdtMarginedTradablePair, currency.NewPairWithDelimiter("BTC", "USDT-25DEC26", "_")}, AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.linearTakeProfit, orders.linearDatedPartial},
		},
		{
			name: "USDC margined futures",
			req:  &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.usdcNew},
		},
		{
			name: "coin margined futures",
			req:  &order.MultiOrderRequest{AssetType: asset.CoinMarginedFutures, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.inversePartial},
		},
		{
			name: "options",
			req:  &order.MultiOrderRequest{AssetType: asset.Options, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.optionPartial},
		},
		{
			name: "spot with an empty pair",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{currency.EMPTYPAIR}, AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.spotPartial, orders.spotNew, orders.spotDelistedNew, orders.spotTakeProfitStopLoss},
		},
		{
			name: "USDT margined futures with an empty pair",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{currency.EMPTYPAIR}, AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.linearTakeProfit, orders.linearDatedPartial},
		},
		{
			name: "USDC margined futures with an empty pair",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{currency.EMPTYPAIR}, AssetType: asset.USDCMarginedFutures, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.usdcNew},
		},
		{
			name: "coin margined futures with an empty pair",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{currency.EMPTYPAIR}, AssetType: asset.CoinMarginedFutures, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.inversePartial},
		},
		{
			name: "options with an empty pair",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{currency.EMPTYPAIR}, AssetType: asset.Options, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.optionPartial},
		},
		{
			name: "spot sell orders of a pair given the other way round",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{currency.NewPair(currency.USDT, currency.BTC)}, AssetType: asset.Spot, Side: order.Sell, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.spotTakeProfitStopLoss},
		},
		{
			name: "spot pairs, one of them given the other way round",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.USDT, currency.ETH)}, AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.spotPartial, orders.spotNew, orders.spotTakeProfitStopLoss},
		},
		{
			name: "spot pairs, one without orders and one given the other way round",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{currency.NewPair(currency.BTC, currency.USDC), currency.NewPair(currency.USDT, currency.ETH)}, AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.spotNew},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.GetActiveOrders(t.Context(), tc.req)
			require.NoError(t, err, "GetActiveOrders must not error")
			if e.HTTPRecording {
				return
			}
			assert.Equal(t, tc.exp, got, "GetActiveOrders should return the open orders")
		})
	}
}

func TestConstructOrderDetails(t *testing.T) {
	t.Parallel()
	ex := testInstance(t)
	btcOrder := OpenOrder{
		OrderID: "1321003749386327552", OrderLinkID: "spot-test-01", Symbol: "BTCUSDT", Price: 15600, Quantity: 0.1, Side: "Buy", OrderStatus: "PartiallyFilled",
		AveragePrice: 15600, LeavesQuantity: 0.06, CumulativeExecutedQuantity: 0.04, CumulativeExecutedValue: 624, TimeInForce: "GTC", OrderType: "Limit",
		CreatedTime: types.Time(time.UnixMilli(1684738540559)), UpdatedTime: types.Time(time.UnixMilli(1684738540561)),
		CumulativeFeeDetail: map[currency.Code]types.Number{currency.BTC: 0.00004},
	}
	ethOrder := OpenOrder{
		OrderID: "1321003749386327553", OrderLinkID: "spot-test-02", Symbol: "ETHUSDT", Price: 1900, Quantity: 0.5, Side: "Sell", OrderStatus: "New",
		LeavesQuantity: 0.5, TimeInForce: "PostOnly", OrderType: "Limit", CreatedTime: types.Time(time.UnixMilli(1684738600000)),
		UpdatedTime: types.Time(time.UnixMilli(1684738600000)), CumulativeFeeDetail: map[currency.Code]types.Number{},
	}
	// Bybit lists none of these symbols, and the last two end in none of the quote coins its spot pairs have had
	delistedOrder := OpenOrder{OrderID: "1321003749386327554", Symbol: "ZZZQUSDT", Side: "Buy", OrderStatus: "Cancelled", OrderType: "Limit", TimeInForce: "GTC"}
	unknownOrder := OpenOrder{OrderID: "1321003749386327555", Symbol: "ZZZQZZZ", Side: "Buy", OrderStatus: "Cancelled", OrderType: "Limit", TimeInForce: "GTC"}
	laterUnknownOrder := OpenOrder{OrderID: "1321003749386327556", Symbol: "ZZZQYYY", Side: "Buy", OrderStatus: "Cancelled", OrderType: "Limit", TimeInForce: "GTC"}
	btc := order.Detail{
		Exchange: ex.Name, OrderID: "1321003749386327552", ClientOrderID: "spot-test-01", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
		Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel, Price: 15600, Amount: 0.1, AverageExecutedPrice: 15600,
		ExecutedAmount: 0.04, RemainingAmount: 0.06, Cost: 624, CostAsset: currency.USDT, Date: time.UnixMilli(1684738540559), LastUpdated: time.UnixMilli(1684738540561),
	}
	btc.SetFees(mustFees(t, order.FeeAmount{Currency: currency.BTC, Amount: 0.00004}))
	eth := order.Detail{
		Exchange: ex.Name, OrderID: "1321003749386327553", ClientOrderID: "spot-test-02", Pair: currency.NewPairWithDelimiter("ETH", "USDT", "_"), AssetType: asset.Spot,
		Type: order.Limit, Side: order.Sell, Status: order.New, TimeInForce: order.PostOnly, Price: 1900, Amount: 0.5, RemainingAmount: 0.5, CostAsset: currency.USDT,
		Date: time.UnixMilli(1684738600000), LastUpdated: time.UnixMilli(1684738600000),
	}
	eth.SetFees(mustFees(t))
	delisted := order.Detail{
		Exchange: ex.Name, OrderID: "1321003749386327554", Pair: currency.NewPairWithDelimiter("ZZZQ", "USDT", "_"), AssetType: asset.Spot,
		Type: order.Limit, Side: order.Buy, Status: order.Cancelled, TimeInForce: order.GoodTillCancel, CostAsset: currency.USDT,
	}
	for _, tc := range []struct {
		name  string
		pairs currency.Pairs
		exp   order.FilteredOrders
	}{
		{name: "pair", pairs: currency.Pairs{currency.NewBTCUSDT()}, exp: order.FilteredOrders{btc}},
		{name: "pair in another format", pairs: currency.Pairs{currency.NewPairWithDelimiter("ETH", "USDT", "_")}, exp: order.FilteredOrders{eth}},
		{name: "several pairs", pairs: currency.Pairs{currency.NewPair(currency.BTC, currency.USDC), currency.NewPairWithDelimiter("ETH", "USDT", "_")}, exp: order.FilteredOrders{eth}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ex.ConstructOrderDetails(t.Context(), []OpenOrder{btcOrder, unknownOrder, ethOrder, delistedOrder}, asset.Spot, tc.pairs)
			require.NoErrorf(t, err, "ConstructOrderDetails must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "ConstructOrderDetails should keep the orders of the %s", tc.name)
		})
	}
	t.Run("every pair", func(t *testing.T) {
		t.Parallel()
		got, err := ex.ConstructOrderDetails(t.Context(), []OpenOrder{btcOrder, ethOrder, delistedOrder}, asset.Spot, nil)
		require.NoError(t, err, "ConstructOrderDetails must not error")
		assert.Equal(t, order.FilteredOrders{btc, eth, delisted}, got, "ConstructOrderDetails should keep the orders of every pair")
	})
	for _, tc := range []struct {
		name   string
		orders []OpenOrder
		pairs  currency.Pairs
	}{
		{name: "every pair, with an order on an unknown symbol", orders: []OpenOrder{btcOrder, unknownOrder, ethOrder, delistedOrder}},
		{name: "an empty list of pairs, with an order on an unknown symbol", orders: []OpenOrder{btcOrder, unknownOrder, ethOrder, delistedOrder}, pairs: currency.Pairs{}},
		{name: "the empty pair, with an order on an unknown symbol", orders: []OpenOrder{btcOrder, unknownOrder, ethOrder, delistedOrder}, pairs: currency.Pairs{currency.EMPTYPAIR}},
		{name: "every pair, with two orders on unknown symbols", orders: []OpenOrder{btcOrder, unknownOrder, laterUnknownOrder}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ex.ConstructOrderDetails(t.Context(), tc.orders, asset.Spot, tc.pairs)
			require.ErrorIs(t, err, currency.ErrPairNotFound, "ConstructOrderDetails must report an order whose pair it cannot find rather than leave it out")
			assert.ErrorContains(t, err, unknownOrder.OrderID, "ConstructOrderDetails should name the first order whose pair it cannot find")
			assert.Empty(t, got, "ConstructOrderDetails should return no orders beside an error")
		})
	}
	for _, tc := range []struct {
		field string
		asset asset.Item
		pairs currency.Pairs
		order OpenOrder
		err   error
	}{
		{field: "side", asset: asset.Spot, order: OpenOrder{Symbol: "BTCUSDT", Side: "Hold", OrderType: "Limit", TimeInForce: "GTC"}, err: order.ErrSideIsInvalid},
		{field: "order type", asset: asset.Spot, order: OpenOrder{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Iceberg", TimeInForce: "GTC"}, err: order.ErrUnrecognisedOrderType},
		{field: "time in force", asset: asset.Spot, order: OpenOrder{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", TimeInForce: "Forever"}, err: order.ErrInvalidTimeInForce},
		{field: "spot symbol", asset: asset.Spot, order: OpenOrder{Symbol: "ZZOLDZZZ", Side: "Buy", OrderType: "Limit", TimeInForce: "GTC"}, err: currency.ErrPairNotFound},
		{field: "side, on an expired option", asset: asset.Options, order: OpenOrder{Symbol: "BTC-16OCT26-70000-C", Side: "Hold", OrderType: "Limit", TimeInForce: "GTC"}, err: order.ErrSideIsInvalid},
		{field: "side, on an expired option asked for by pair", asset: asset.Options, pairs: currency.Pairs{currency.NewPairWithDelimiter("BTC", "16OCT26-70000-C", "-")}, order: OpenOrder{Symbol: "BTC-16OCT26-70000-C", Side: "Hold", OrderType: "Limit", TimeInForce: "GTC"}, err: order.ErrSideIsInvalid},
	} {
		t.Run("unknown "+tc.field, func(t *testing.T) {
			t.Parallel()
			o := tc.order
			o.OrderID, o.OrderLinkID = "1321003749386327600", "client-order"
			_, err := ex.ConstructOrderDetails(t.Context(), []OpenOrder{o}, tc.asset, tc.pairs)
			assert.ErrorIsf(t, err, tc.err, "ConstructOrderDetails should reject an order with an unknown %s", tc.field)
			assert.ErrorContains(t, err, o.OrderID, "ConstructOrderDetails should name the order it cannot convert")
		})
	}

	bitcoin, bitcoinExpired := currency.NewPairWithDelimiter("BTC", "USDT", "_"), currency.NewPairWithDelimiter("BTC", "USDT-16OCT26", "_")
	unlisted, unlistedBitcoin := currency.NewPairWithDelimiter("ZZNEW", "USDT", "_"), currency.NewPairWithDelimiter("ZZNEW", "BTC", "_")
	for _, tc := range []struct {
		name    string
		asset   asset.Item
		pairs   currency.Pairs
		symbols []string
		exp     currency.Pairs // Each symbol's pair, empty for an order left out
		lookUps int32
	}{
		{name: "USDT margined contracts", asset: asset.USDTMarginedFutures, symbols: []string{"BTCUSDT", "ZZNEWUSDT", "BTCUSDT-16OCT26"}, exp: currency.Pairs{bitcoin, unlisted, bitcoinExpired}},
		{name: "USDC margined contracts", asset: asset.USDCMarginedFutures, symbols: []string{"BTCPERP", "ZZNEWPERP", "BTC-16OCT26"}, exp: currency.Pairs{currency.NewPairWithDelimiter("BTC", "PERP", "-"), currency.NewPairWithDelimiter("ZZNEW", "PERP", "-"), currency.NewPairWithDelimiter("BTC", "16OCT26", "-")}},
		{name: "coin margined contracts", asset: asset.CoinMarginedFutures, symbols: []string{"BTCUSD", "ZZNEWUSD", "BTCUSDU26"}, exp: currency.Pairs{currency.NewPairWithDelimiter("BTC", "USD", "_"), currency.NewPairWithDelimiter("ZZNEW", "USD", "_"), currency.NewPairWithDelimiter("BTC", "USDU26", "_")}},
		{name: "options settled in USDC and in USDT", asset: asset.Options, symbols: []string{"BTC-16OCT26-70000-C", "BTC-16OCT26-70000-P-USDT"}, exp: currency.Pairs{currency.NewPairWithDelimiter("BTC", "16OCT26-70000-C", "-"), currency.NewPairWithDelimiter("BTC", "16OCT26-70000-P-USDT", "-")}},
		{name: "contracts asked for by pair, one the other way round", asset: asset.USDTMarginedFutures, pairs: currency.Pairs{unlisted.Swap(), bitcoinExpired}, symbols: []string{"BTCUSDT", "ZZNEWUSDT", "BTCUSDT-16OCT26"}, exp: currency.Pairs{currency.EMPTYPAIR, unlisted, bitcoinExpired}},
		{name: "a contract asked for as currency.NewPairFromString splits its symbol", asset: asset.USDTMarginedFutures, pairs: currency.Pairs{currency.NewPair(currency.NewCode("ZZN"), currency.NewCode("EWUSDT"))}, symbols: []string{"ZZNEWUSDT", "BTCUSDT-16OCT26"}, exp: currency.Pairs{currency.NewPairWithDelimiter("ZZN", "EWUSDT", "_"), currency.EMPTYPAIR}},
		{name: "a contract asked for by its pair and by another split of its symbol", asset: asset.USDTMarginedFutures, pairs: currency.Pairs{unlisted, currency.NewPair(currency.NewCode("ZZN"), currency.NewCode("EWUSDT"))}, symbols: []string{"ZZNEWUSDT"}, exp: currency.Pairs{unlisted}},
		{name: "a contract asked for the other way round, in lower case, and by another split of its symbol", asset: asset.USDTMarginedFutures, pairs: currency.Pairs{currency.NewPairWithDelimiter("usdt", "zznew", "/"), currency.NewPair(currency.NewCode("ZZN"), currency.NewCode("EWUSDT"))}, symbols: []string{"ZZNEWUSDT"}, exp: currency.Pairs{unlisted}},
		{name: "USDT margined contracts, left out of USDC margined ones", asset: asset.USDCMarginedFutures, symbols: []string{"BTCUSDT-16OCT26", "ZZNEWUSDT"}, exp: currency.Pairs{currency.EMPTYPAIR, currency.EMPTYPAIR}},
		{name: "available spot pairs, not looked up", asset: asset.Spot, symbols: []string{"BTCUSDT", "BTCUSDT"}, exp: currency.Pairs{bitcoin, bitcoin}},
		{name: "spot pairs, looked up once", asset: asset.Spot, symbols: []string{"ZZOLDBRL", "ZZNEWUSDT", "ZZOLDUSDT", "BTCUSDT", "ZZNEWBTC", "ZZNEWBTC"}, exp: currency.Pairs{currency.NewPairWithDelimiter("ZZOLD", "BRL", "_"), unlisted, currency.NewPairWithDelimiter("ZZOLD", "USDT", "_"), bitcoin, unlistedBitcoin, unlistedBitcoin}, lookUps: 1},
		{name: "spot pairs for an empty list of pairs, which asks for every pair", asset: asset.Spot, pairs: currency.Pairs{}, symbols: []string{"ZZNEWUSDT"}, exp: currency.Pairs{unlisted}, lookUps: 1},
		{name: "spot pairs for the empty pair, which asks for every pair", asset: asset.Spot, pairs: currency.Pairs{currency.EMPTYPAIR}, symbols: []string{"ZZNEWUSDT"}, exp: currency.Pairs{unlisted}, lookUps: 1},
		{name: "spot pairs asked for by pair, not looked up", asset: asset.Spot, pairs: currency.Pairs{bitcoin, unlisted}, symbols: []string{"ZZNEWUSDT", "ZZNEWBTC", "BTCUSDT"}, exp: currency.Pairs{unlisted, currency.EMPTYPAIR, bitcoin}},
		{name: "spot pairs asked for by pair, neither available", asset: asset.Spot, pairs: currency.Pairs{unlisted, unlistedBitcoin}, symbols: []string{"ZZNEWUSDT", "ZZNEWBTC"}, exp: currency.Pairs{unlisted, unlistedBitcoin}},
		{name: "spot pairs asked for the other way round, neither available", asset: asset.Spot, pairs: currency.Pairs{unlisted.Swap(), unlistedBitcoin.Swap()}, symbols: []string{"ZZNEWUSDT", "ZZNEWBTC"}, exp: currency.Pairs{unlisted, unlistedBitcoin}},
		{name: "a spot pair beside the empty pair, not looked up", asset: asset.Spot, pairs: currency.Pairs{currency.EMPTYPAIR, unlisted}, symbols: []string{"ZZNEWBTC", "ZZNEWUSDT"}, exp: currency.Pairs{currency.EMPTYPAIR, unlisted}},
		{name: "a spot pair asked for the other way round, in lower case", asset: asset.Spot, pairs: currency.Pairs{bitcoin, currency.NewPairWithDelimiter("usdt", "zznew", "/")}, symbols: []string{"ZZNEWUSDT"}, exp: currency.Pairs{unlisted}},
		{name: "a spot pair asked for as currency.NewPairFromString splits its symbol", asset: asset.Spot, pairs: currency.Pairs{currency.NewPair(currency.NewCode("ZZN"), currency.NewCode("EWUSDT"))}, symbols: []string{"ZZNEWUSDT"}, exp: currency.Pairs{currency.NewPairWithDelimiter("ZZN", "EWUSDT", "_")}},
		{name: "a spot pair after another split of its symbol", asset: asset.Spot, pairs: currency.Pairs{currency.NewPair(currency.NewCode("ZZN"), currency.NewCode("EWUSDT")), unlisted}, symbols: []string{"ZZNEWUSDT"}, exp: currency.Pairs{unlisted}},
		{name: "a spot pair beside another that spells its symbol the other way round", asset: asset.Spot, pairs: currency.Pairs{currency.NewPair(currency.NewCode("NEWUSDT"), currency.NewCode("ZZ")), unlisted}, symbols: []string{"ZZNEWUSDT"}, exp: currency.Pairs{unlisted}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var lookUps atomic.Int32
			lister := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				lookUps.Add(1)
				assert.Equal(t, "/v5/market/instruments-info spot", r.URL.Path+" "+r.URL.Query().Get("category"), "ConstructOrderDetails should request nothing but Bybit's spot pairs")
				_, err := fmt.Fprint(w, unlistedSpotReply)
				assert.NoError(t, err, "writing the reply should not error")
			})
			var orders []OpenOrder
			exp := order.FilteredOrders{}
			for i, symbol := range tc.symbols {
				o := OpenOrder{OrderID: strconv.Itoa(i), OrderLinkID: "gct-" + strconv.Itoa(i), Symbol: symbol, Price: 100, Quantity: 0.1, Side: "Sell", OrderStatus: "PartiallyFilled", AveragePrice: 100, LeavesQuantity: 0.06, CumulativeExecutedQuantity: 0.04, CumulativeExecutedValue: 4, CumulativeExecutedFee: 0.002, TimeInForce: "GTC", OrderType: "Limit"}
				orders = append(orders, o)
				if !tc.exp[i].IsEmpty() {
					d, err := lister.orderDetail(&o, tc.asset, tc.exp[i])
					require.NoErrorf(t, err, "orderDetail must not error for %s", symbol)
					require.Equalf(t, tc.exp[i], d.Pair, "orderDetail must keep the pair of %s", symbol)
					exp = append(exp, *d)
				}
			}
			got, err := lister.ConstructOrderDetails(t.Context(), orders, tc.asset, tc.pairs)
			require.NoError(t, err, "ConstructOrderDetails must not error")
			assert.Equal(t, exp, got, "ConstructOrderDetails should return each order asked for, with its pair")
			assert.Equal(t, tc.lookUps, lookUps.Load(), "ConstructOrderDetails should look the spot pairs up once at most, and only when it has to")
		})
	}
	for _, tc := range []struct {
		name, reply string
		err         error
	}{
		{name: "refused for permission", reply: `{"retCode":10005,"retMsg":"Permission denied","result":{},"retExtInfo":{},"time":1760000000000}`, err: errAPIResponse},
		// This code maps to currency.ErrPairNotFound, which skips an order of no requested pair but must not hide a refusal
		{name: "refused for an invalid symbol", reply: `{"retCode":170121,"retMsg":"Invalid symbol.","result":{},"retExtInfo":{},"time":1760000000000}`, err: errAPIResponse},
		{name: "empty", reply: `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[]},"retExtInfo":{},"time":1760000000000}`, err: currency.ErrCurrencyPairsEmpty},
	} {
		t.Run("spot listing "+tc.name, func(t *testing.T) {
			t.Parallel()
			failing := restReplyTestInstance(t, map[string]string{"/v5/market/instruments-info": tc.reply})
			_, err := failing.ConstructOrderDetails(t.Context(), []OpenOrder{{OrderID: "1321003749386327554", Symbol: "ZZNEWUSDT", Side: "Buy", OrderType: "Limit", TimeInForce: "GTC"}}, asset.Spot, nil)
			require.ErrorIs(t, err, tc.err, "ConstructOrderDetails must report the listing's failure rather than leave the order out")
			assert.ErrorContains(t, err, "1321003749386327554", "ConstructOrderDetails should name the order whose pair it was looking for")
		})
	}
	t.Run("cancelled context", func(t *testing.T) {
		t.Parallel()
		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := ex.ConstructOrderDetails(cancelled, []OpenOrder{{OrderID: "1", Symbol: "ZZNEWUSDT", Side: "Buy", OrderType: "Limit", TimeInForce: "GTC"}}, asset.Spot, nil)
		assert.ErrorIs(t, err, context.Canceled, "ConstructOrderDetails should look spot pairs up with the caller's context")
	})
	t.Run("configured pair format", func(t *testing.T) {
		t.Parallel()
		lower := restReplyTestInstance(t, map[string]string{"/v5/market/instruments-info": unlistedSpotReply})
		require.NoError(t, lower.CurrencyPairs.StoreFormat(asset.Spot, &currency.PairFormat{Delimiter: currency.ForwardSlashDelimiter}, true), "StoreFormat must not error")
		got, err := lower.ConstructOrderDetails(t.Context(), []OpenOrder{{OrderID: "1", Symbol: "ZZNEWUSDT", Side: "Buy", OrderType: "Limit", TimeInForce: "GTC"}}, asset.Spot, nil)
		require.NoError(t, err, "ConstructOrderDetails must not error")
		require.Len(t, got, 1, "ConstructOrderDetails must return the order")
		assert.Equal(t, "zznew/usdt", got[0].Pair.String(), "ConstructOrderDetails should write a pair in the asset's configured format")
	})
	t.Run("asset without a pair format", func(t *testing.T) {
		t.Parallel()
		_, err := ex.ConstructOrderDetails(t.Context(), nil, asset.Futures, nil)
		assert.ErrorIs(t, err, currency.ErrAssetNotFound, "ConstructOrderDetails should reject an asset Bybit does not trade")
	})
}

func TestSpotPair(t *testing.T) {
	t.Parallel()
	bitcoin := currency.NewPairWithDelimiter("BTC", "USDT", "_")
	dollars := currency.Pairs{currency.NewPairWithDelimiter("ETH", "XUSD", "_"), currency.NewPairWithDelimiter("BTCX", "USD", "_")}
	for _, tc := range []struct {
		name   string
		symbol string
		listed currency.Pairs
		exp    currency.Pair
		err    error
	}{
		{name: "a listed pair", symbol: "BTCUSDT", listed: currency.Pairs{bitcoin}, exp: bitcoin},
		{name: "a listed pair whose symbol ends in a longer quote coin than its own", symbol: "BTCXUSD", listed: dollars, exp: dollars[1]},
		{name: "a delisted pair", symbol: "ZZOLDUSDT", listed: currency.Pairs{bitcoin}, exp: currency.NewPair(currency.NewCode("ZZOLD"), currency.USDT)},
		{name: "a delisted pair with a listing in lower case", symbol: "ZZOLDUSDT", listed: currency.Pairs{currency.NewPairWithDelimiter("btc", "usdt", "-")}, exp: currency.NewPair(currency.NewCode("ZZOLD"), currency.USDT)},
		{name: "a delisted pair with a quote coin only the listing has, in lower case", symbol: "ZZOLDZZQ", listed: currency.Pairs{currency.NewPairWithDelimiter("btc", "zzq", "-")}, exp: currency.NewPair(currency.NewCode("ZZOLD"), currency.NewCode("ZZQ"))},
		{name: "a delisted pair with a quote coin of one letter only the listing has, in lower case", symbol: "ZZOLDQ", listed: currency.Pairs{currency.NewPairWithDelimiter("btc", "q", "-")}, exp: currency.NewPair(currency.NewCode("ZZOLD"), currency.NewCode("Q"))},
		{name: "a delisted pair with a quote coin only the listing has, which ends in another", symbol: "ZZOLDZUSD", listed: currency.Pairs{bitcoin, currency.NewPairWithDelimiter("btc", "zusd", "-"), dollars[0]}, exp: currency.NewPair(currency.NewCode("ZZOLD"), currency.ZUSD)},
		{name: "a delisted pair whose quote coin is no longer listed and ends in one that is", symbol: "ZZOLDXUSD", listed: currency.Pairs{dollars[1]}, exp: currency.NewPair(currency.NewCode("ZZOLD"), currency.XUSD)},
		{name: "a delisted pair whose quote coin ends in another, the longer listed first", symbol: "ZZOLDXUSD", listed: dollars, exp: currency.NewPair(currency.NewCode("ZZOLD"), currency.NewCode("XUSD"))},
		{name: "a delisted pair whose quote coin ends in another, the shorter listed first", symbol: "ZZOLDXUSD", listed: currency.Pairs{dollars[1], dollars[0]}, exp: currency.NewPair(currency.NewCode("ZZOLD"), currency.NewCode("XUSD"))},
		{name: "a delisted pair whose base coin is a longer quote coin", symbol: "USDTEUR", listed: currency.Pairs{bitcoin, currency.NewPairWithDelimiter("BTC", "EUR", "_")}, exp: currency.NewPair(currency.USDT, currency.EUR)},
		{name: "a delisted pair whose base coin ends in its quote coin", symbol: "WBTCBTC", listed: currency.Pairs{currency.NewPairWithDelimiter("ETH", "BTC", "_")}, exp: currency.NewPair(currency.NewCode("WBTC"), currency.BTC)},
		{name: "a delisted pair with a quote coin of five letters", symbol: "BTCRLUSD", listed: currency.Pairs{currency.NewPairWithDelimiter("ETH", "RLUSD", "_"), dollars[1]}, exp: currency.NewPair(currency.BTC, currency.NewCode("RLUSD"))},
		{name: "a symbol that ends in no quote coin", symbol: "ZZOLDZZZ", listed: currency.Pairs{bitcoin}, err: currency.ErrPairNotFound},
		{name: "a symbol that ends in a listed base coin", symbol: "ZZOLDBTCX", listed: dollars, err: currency.ErrPairNotFound},
		{name: "a quote coin alone", symbol: "USDT", listed: currency.Pairs{bitcoin}, err: currency.ErrPairNotFound},
		{name: "no listing", symbol: "BTCUSDT", err: currency.ErrCurrencyPairsEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pair, err := spotPair(tc.symbol, tc.listed)
			require.ErrorIs(t, err, tc.err, "spotPair must return the expected error")
			assert.Equal(t, tc.exp, pair, "spotPair should return the pair the symbol names")
		})
	}
	// A pair Bybit has traded for each coin of spotQuotes. In December 2026 it no longer listed a spot pair quoted in BRL,
	// BRZ, DAI, GBP, MNT, TRY, USDQ or USDR
	traded := []string{
		"BTC-AED", "USDT-BRL", "BTC-BRZ", "WBTC-BTC", "ETH-DAI", "METH-ETH", "USDT-EUR", "USDC-GBP", "H-MNT", "BTC-PLN", "XRP-RLUSD",
		"BBSOL-SOL", "BTC-TRY", "BTC-USD", "USDC-USD1", "SOL-USDC", "SOL-USDE", "HYPE-USDG", "BTC-USDQ", "BTC-USDR", "BTC-USDT", "BTC-XUSD",
	}
	assert.Len(t, spotQuotes, len(traded), "spotQuotes should hold no coin but the quote coins of these pairs")
	for _, s := range traded {
		t.Run(s+", delisted with the last pair in its quote coin", func(t *testing.T) {
			t.Parallel()
			base, quote, _ := strings.Cut(s, "-")
			pair, err := spotPair(base+quote, currency.Pairs{currency.NewPair(currency.BTC, currency.NewCode("ZZQ"))})
			require.NoError(t, err, "spotPair must not error")
			assert.Equal(t, currency.NewPair(currency.NewCode(base), currency.NewCode(quote)), pair, "spotPair should split a symbol before its quote coin when no listed pair has that coin")
		})
	}
	t.Run("every pair FetchTradablePairs returns, as if delisted", func(t *testing.T) {
		t.Parallel()
		listed, err := e.FetchTradablePairs(t.Context(), asset.Spot)
		require.NoError(t, err, "FetchTradablePairs must not error")
		require.NotEmpty(t, listed, "FetchTradablePairs must return pairs")
		for i, p := range listed {
			symbol, err := e.orderSymbol(p, asset.Spot)
			require.NoErrorf(t, err, "orderSymbol must not error for %s", p)
			// Another pair takes its place, so that its quote coin stays listed
			others := slices.Clone(listed)
			others[i].Base = currency.NewCode("ZZOTHER")
			pair, err := spotPair(symbol, others)
			require.NoErrorf(t, err, "spotPair must not error for %s", symbol)
			assert.Truef(t, p.Equal(pair), "spotPair should name %s as FetchTradablePairs does, not %s", symbol, pair)
		}
	})
}

func TestContractPair(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		asset  asset.Item
		symbol string
		exp    currency.Pair
	}{
		{asset: asset.USDTMarginedFutures, symbol: "AUSDT", exp: currency.NewPair(currency.NewCode("A"), currency.USDT)},
		{asset: asset.USDTMarginedFutures, symbol: "1000PEPEUSDT", exp: currency.NewPair(currency.NewCode("1000PEPE"), currency.USDT)},
		{asset: asset.USDTMarginedFutures, symbol: "BTCUSDT-16OCT26", exp: currency.NewPair(currency.BTC, currency.NewCode("USDT-16OCT26"))},
		{asset: asset.USDTMarginedFutures, symbol: "DOGEUSDT-16OCT26", exp: currency.NewPair(currency.DOGE, currency.NewCode("USDT-16OCT26"))},
		{asset: asset.USDCMarginedFutures, symbol: "BTCPERP", exp: currency.NewPair(currency.BTC, currency.PERP)},
		{asset: asset.USDCMarginedFutures, symbol: "BTC-16OCT26", exp: currency.NewPair(currency.BTC, currency.NewCode("16OCT26"))},
		// A base coin could be named PERP, or end in it
		{asset: asset.USDCMarginedFutures, symbol: "PERPPERP", exp: currency.NewPair(currency.PERP, currency.PERP)},
		{asset: asset.USDCMarginedFutures, symbol: "PERP-16OCT26", exp: currency.NewPair(currency.PERP, currency.NewCode("16OCT26"))},
		{asset: asset.USDCMarginedFutures, symbol: "ZZPERP-16OCT26", exp: currency.NewPair(currency.NewCode("ZZPERP"), currency.NewCode("16OCT26"))},
		{asset: asset.CoinMarginedFutures, symbol: "BTCUSD", exp: currency.NewBTCUSD()},
		{asset: asset.CoinMarginedFutures, symbol: "BTCUSDU26", exp: currency.NewPair(currency.BTC, currency.NewCode("USDU26"))},
		// A base coin's name can hold the quote coin's
		{asset: asset.CoinMarginedFutures, symbol: "USDEUSDH27", exp: currency.NewPair(currency.NewCode("USDE"), currency.NewCode("USDH27"))},
		{asset: asset.USDTMarginedFutures, symbol: "USDTZZUSDT", exp: currency.NewPair(currency.NewCode("USDTZZ"), currency.USDT)},
		{asset: asset.Options, symbol: "BTC-16OCT26-70000-C", exp: currency.NewPair(currency.BTC, currency.NewCode("16OCT26-70000-C"))},
		{asset: asset.Options, symbol: "BTC-16OCT26-70000-P-USDT", exp: currency.NewPair(currency.BTC, currency.NewCode("16OCT26-70000-P-USDT"))},
		{asset: asset.Options, symbol: "NVDA-20NOV26-160-P-USDT", exp: currency.NewPair(currency.NewCode("NVDA"), currency.NewCode("20NOV26-160-P-USDT"))},
		{asset: asset.USDTMarginedFutures, symbol: "BTCPERP"},
		{asset: asset.USDTMarginedFutures, symbol: "USDT"},
		{asset: asset.USDCMarginedFutures, symbol: "BTCUSDT"},
		{asset: asset.CoinMarginedFutures, symbol: "BTCPERP"},
		{asset: asset.Options, symbol: "BTCUSDT"},
		{asset: asset.Spot, symbol: "BTCUSDT"},
		{asset: asset.Spot, symbol: "BTC-USDT"},
	} {
		t.Run(tc.asset.String()+" "+tc.symbol, func(t *testing.T) {
			t.Parallel()
			pair, err := contractPair(tc.symbol, tc.asset)
			if tc.exp.IsEmpty() {
				require.ErrorIs(t, err, currency.ErrPairNotFound, "contractPair must reject a symbol it cannot split as one of the asset's")
				return
			}
			require.NoError(t, err, "contractPair must not error")
			assert.Equal(t, tc.exp, pair, "contractPair should return the pair the symbol names")
		})
	}
	for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
		t.Run("every "+a.String()+" contract FetchTradablePairs returns", func(t *testing.T) {
			t.Parallel()
			listed, err := e.FetchTradablePairs(t.Context(), a)
			require.NoError(t, err, "FetchTradablePairs must not error")
			require.NotEmpty(t, listed, "FetchTradablePairs must return contracts")
			for _, p := range listed {
				symbol, err := e.orderSymbol(p, a)
				require.NoErrorf(t, err, "orderSymbol must not error for %s", p)
				pair, err := contractPair(symbol, a)
				require.NoErrorf(t, err, "contractPair must not error for %s", symbol)
				assert.Truef(t, p.Equal(pair), "contractPair should name %s as FetchTradablePairs does, not %s", symbol, pair)
			}
		})
	}
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderHistory(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetOrderHistory must reject a nil request")
	_, err = e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Type: order.AnyType})
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "GetOrderHistory must require a side")
	_, err = e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide})
	require.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "GetOrderHistory must require an order type")
	_, err = e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Margin, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderHistory must reject an asset Bybit does not trade")
	rangeStart, now := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC), time.Now()
	future := now.Add(time.Hour).Truncate(time.Second)
	// Sydney's clocks go back an hour at 03:00 on 5 April 2026, so its 02:30 comes twice, an hour apart
	sydney, err := time.LoadLocation("Australia/Sydney")
	require.NoError(t, err, "LoadLocation must not error")
	for _, tc := range []struct {
		name    string
		asset   asset.Item
		orderID string
		start   time.Time
		end     time.Time
		err     error
	}{
		{name: "range that ends before it starts", asset: asset.Spot, start: rangeStart, end: rangeStart.Add(-time.Hour), err: common.ErrStartAfterEnd},
		{name: "range that ends half a second before it starts", asset: asset.Spot, start: rangeStart.Add(700 * time.Millisecond), end: rangeStart.Add(200 * time.Millisecond), err: common.ErrStartAfterEnd},
		{name: "range that ends a nanosecond before it starts", asset: asset.Spot, start: rangeStart.Add(time.Nanosecond), end: rangeStart, err: common.ErrStartAfterEnd},
		{name: "range that ends before it starts, given in another time zone", asset: asset.Spot, start: rangeStart, end: rangeStart.Add(-time.Hour).In(time.FixedZone("UTC+11", 11*60*60)), err: common.ErrStartAfterEnd},
		{name: "range that ends before it starts at the same Sydney clock time", asset: asset.Spot, start: time.Date(2026, time.April, 4, 16, 30, 0, 0, time.UTC).In(sydney), end: time.Date(2026, time.April, 4, 15, 30, 0, 0, time.UTC).In(sydney), err: common.ErrStartAfterEnd},
		{name: "USDC margined range that ends before it starts", asset: asset.USDCMarginedFutures, start: rangeStart, end: rangeStart.Add(-time.Hour), err: common.ErrStartAfterEnd},
		{name: "coin margined range that ends before it starts", asset: asset.CoinMarginedFutures, start: rangeStart, end: rangeStart.Add(-time.Hour), err: common.ErrStartAfterEnd},
		{name: "options range that ends before it starts", asset: asset.Options, start: rangeStart, end: rangeStart.Add(-time.Hour), err: common.ErrStartAfterEnd},
		{name: "range that ends as it starts", asset: asset.Spot, start: rangeStart, end: rangeStart, err: common.ErrStartEqualsEnd},
		{name: "range that ends as it starts, given in another time zone", asset: asset.Spot, start: rangeStart, end: rangeStart.In(time.FixedZone("UTC+11", 11*60*60)), err: common.ErrStartEqualsEnd},
		{name: "USDT margined range in the past day that ends before it starts", asset: asset.USDTMarginedFutures, start: now.Add(-time.Hour), end: now.Add(-2 * time.Hour), err: common.ErrStartAfterEnd},
		{name: "range for one order that ends as it starts", asset: asset.Spot, orderID: "1321003749386327552", start: rangeStart, end: rangeStart, err: common.ErrStartEqualsEnd},
		// Bybit takes times in milliseconds, so a range shorter than a second is still a range
		{name: "range yet to start, shorter than a second", asset: asset.Spot, start: future, end: future.Add(500 * time.Millisecond)},
		{name: "start yet to come without an end", asset: asset.Spot, start: future},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.err == nil {
				// A range yet to start sends nothing, but needs an account like any other
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
			}
			req := &order.MultiOrderRequest{AssetType: tc.asset, FromOrderID: tc.orderID, Side: order.AnySide, Type: order.AnyType, StartTime: tc.start, EndTime: tc.end}
			got, err := e.GetOrderHistory(t.Context(), req)
			require.ErrorIsf(t, err, tc.err, "GetOrderHistory must return the expected error for a %s", tc.name)
			for _, other := range []error{common.ErrStartAfterEnd, common.ErrStartEqualsEnd} {
				if other != tc.err {
					assert.NotErrorIsf(t, err, other, "GetOrderHistory should not return %v for a %s", other, tc.name)
				}
			}
			assert.Emptyf(t, got, "GetOrderHistory should return no orders for a %s", tc.name)
			assert.Equalf(t, tc.start, req.StartTime, "GetOrderHistory should leave the start time of a %s as given", tc.name)
			assert.Equalf(t, tc.end, req.EndTime, "GetOrderHistory should leave the end time of a %s as given", tc.name)
		})
	}
	t.Run("range yet to start, without an account", func(t *testing.T) {
		t.Parallel()
		ex := newTransportTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "no request should be sent without an account")
		})
		ex.SetCredentials(&accounts.Credentials{})
		_, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, StartTime: future})
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "GetOrderHistory should require an account for a range yet to start")
	})
	_, err = restReplyTestInstance(t, nil).GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, errAPIResponse, "GetOrderHistory must return Bybit's refusal")
	// A range that ended over 24 hours ago is not requested by status too, so its refusal is the only one
	_, err = restReplyTestInstance(t, nil).GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, StartTime: rangeStart, EndTime: rangeStart.Add(time.Hour)})
	require.ErrorIs(t, err, errAPIResponse, "GetOrderHistory must return Bybit's refusal of a past range")
	// An order it cannot interpret fails the request rather than being reported wrongly
	unknownTimeInForce := restReplyTestInstance(t, map[string]string{"/v5/order/history": `{"retCode":0,"retMsg":"OK","result":{"category":"spot","nextPageCursor":"","list":[{"orderId":"1321003749386327598","orderLinkId":"spot-test-12","symbol":"BTCUSDT","price":"27000","qty":"0.01","side":"Sell","orderStatus":"Cancelled","timeInForce":"Forever","orderType":"Limit","createdTime":"1693087700000","updatedTime":"1693091300000","cumFeeDetail":{}}]},"retExtInfo":{},"time":1760000000000}`})
	_, err = unknownTimeInForce.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, order.ErrInvalidTimeInForce, "GetOrderHistory must reject an order whose time in force it does not know")
	for _, tc := range orderListingEnds {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := newPagingTestExchange(t, tc.pages).GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
			require.NoError(t, err, "GetOrderHistory must stop at the last page")
			ids := make([]string, len(got))
			for i := range got {
				ids[i] = got[i].OrderID
			}
			assert.Equal(t, tc.exp, ids, "GetOrderHistory should return the orders of each page up to the last")
		})
	}
	// Bybit returns only the week after a start time given alone, so the weeks up to now are requested one by one
	var mu sync.Mutex
	var queries []url.Values
	expected := 4
	startOnly := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.Query())
		refused := len(queries) > expected
		mu.Unlock()
		reply := `{"retCode":0,"retMsg":"OK","result":{"category":"linear","nextPageCursor":"","list":[]},"retExtInfo":{},"time":1760000000000}`
		// A request past the ones the case expects is refused, so a listing that keeps asking fails rather than waits
		if refused {
			reply = `{"retCode":10001,"retMsg":"params error","result":{},"retExtInfo":{},"time":1760000000000}`
		}
		_, err := fmt.Fprint(w, reply)
		assert.NoError(t, err, "writing the reply should not error")
	})
	require.NoError(t, startOnly.DisableRateLimiter(), "DisableRateLimiter must not error")
	requested := time.Now()
	start := requested.Add(-20 * 24 * time.Hour)
	_, err = startOnly.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, StartTime: start})
	answered := time.Now()
	require.NoError(t, err, "GetOrderHistory must not error for a start time alone")
	mu.Lock()
	require.Len(t, queries, 4, "GetOrderHistory must request each week from the start time to now, then the past 24 hours by status")
	assert.Equal(t, strconv.FormatInt(start.UnixMilli(), 10), queries[0].Get("startTime"), "GetOrderHistory should start at the start time")
	lastEnd, err := strconv.ParseInt(queries[2].Get("endTime"), 10, 64)
	require.NoError(t, err, "ParseInt must not error for the last week's end time")
	assert.GreaterOrEqual(t, lastEnd, requested.UnixMilli(), "GetOrderHistory should fetch up to the time it was asked")
	for i, q := range queries[:3] {
		assert.NotEmptyf(t, q.Get("endTime"), "GetOrderHistory should bound week %d with an end time", i)
		assert.Emptyf(t, q.Get("orderStatus"), "GetOrderHistory should request week %d without a status", i)
		if i > 0 {
			assert.Equalf(t, queries[i-1].Get("endTime"), q.Get("startTime"), "GetOrderHistory should start week %d where the one before it ended", i)
		}
	}
	assert.Equal(t, "Cancelled,Rejected,Deactivated", queries[3].Get("orderStatus"), "GetOrderHistory should request the statuses Bybit otherwise leaves out")
	for _, key := range []string{"category", "settleCoin", "orderId", "limit"} {
		assert.Equalf(t, queries[2].Get(key), queries[3].Get(key), "GetOrderHistory should request by status with the listing's %s", key)
	}
	excludedStart, err := strconv.ParseInt(queries[3].Get("startTime"), 10, 64)
	require.NoError(t, err, "ParseInt must not error for the start time of the request by status")
	assert.GreaterOrEqual(t, excludedStart, requested.Add(-24*time.Hour).UnixMilli(), "GetOrderHistory should request by status no further back than 24 hours")
	assert.LessOrEqual(t, excludedStart, answered.Add(-24*time.Hour).UnixMilli(), "GetOrderHistory should request by status from 24 hours before it was asked")
	excludedEnd, err := strconv.ParseInt(queries[3].Get("endTime"), 10, 64)
	require.NoError(t, err, "ParseInt must not error for the end time of the request by status")
	assert.GreaterOrEqual(t, excludedEnd, requested.UnixMilli(), "GetOrderHistory should request by status up to the time it was asked")
	assert.LessOrEqual(t, excludedEnd, answered.UnixMilli(), "GetOrderHistory should request by status no later than it answered")
	// A range of exactly two weeks is two requests, the second ending at the range's end
	queries, expected = nil, 2
	mu.Unlock()
	end := start.Add(2 * orderHistoryWindow)
	_, err = startOnly.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: end})
	require.NoError(t, err, "GetOrderHistory must not error for a two week range")
	mu.Lock()
	// The range ended more than 24 hours ago, so no request asks by status
	require.Len(t, queries, 2, "GetOrderHistory must request a two week range a week at a time")
	assert.Equal(t, strconv.FormatInt(end.UnixMilli(), 10), queries[1].Get("endTime"), "GetOrderHistory should end the last week at the range's end")
	// A range that ends in the future is fetched up to now, so no week starts after now
	queries, expected = nil, 2
	mu.Unlock()
	requested = time.Now()
	start = requested.Add(time.Hour - orderHistoryWindow)
	_, err = startOnly.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: requested.Add(2 * time.Hour)})
	answered = time.Now()
	require.NoError(t, err, "GetOrderHistory must not error for a range ending in the future")
	mu.Lock()
	require.Len(t, queries, 2, "GetOrderHistory must request the week up to now, then the past 24 hours by status")
	assert.Equal(t, "Cancelled,Rejected,Deactivated", queries[1].Get("orderStatus"), "GetOrderHistory should request the past 24 hours by status")
	lastEnd, err = strconv.ParseInt(queries[0].Get("endTime"), 10, 64)
	require.NoError(t, err, "ParseInt must not error for the week's end time")
	assert.GreaterOrEqual(t, lastEnd, requested.UnixMilli(), "GetOrderHistory should fetch the week up to the time it was asked")
	assert.Less(t, lastEnd, requested.Add(time.Hour).UnixMilli(), "GetOrderHistory should end the week at the time it was asked")
	excludedEnd, err = strconv.ParseInt(queries[1].Get("endTime"), 10, 64)
	require.NoError(t, err, "ParseInt must not error for the end time of the request by status")
	assert.GreaterOrEqual(t, excludedEnd, requested.UnixMilli(), "GetOrderHistory should request by status up to the time it was asked")
	assert.LessOrEqual(t, excludedEnd, answered.UnixMilli(), "GetOrderHistory should request by status no later than it answered")
	excludedStart, err = strconv.ParseInt(queries[1].Get("startTime"), 10, 64)
	require.NoError(t, err, "ParseInt must not error for the start time of the request by status")
	assert.GreaterOrEqual(t, excludedStart, requested.Add(-24*time.Hour).UnixMilli(), "GetOrderHistory should request by status no further back than 24 hours")
	assert.LessOrEqual(t, excludedStart, answered.Add(-24*time.Hour).UnixMilli(), "GetOrderHistory should request by status from 24 hours before it was asked")
	// An end time alone leaves Bybit the week before it, of which the past 24 hours are requested by status
	queries, expected = nil, 2
	mu.Unlock()
	requested = time.Now()
	end = requested.Add(-2 * time.Hour)
	_, err = startOnly.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, EndTime: end})
	answered = time.Now()
	require.NoError(t, err, "GetOrderHistory must not error for an end time alone")
	mu.Lock()
	require.Len(t, queries, 2, "GetOrderHistory must request the week before the end time, then its past 24 hours by status")
	assert.Equal(t, "Cancelled,Rejected,Deactivated", queries[1].Get("orderStatus"), "GetOrderHistory should request the past 24 hours by status")
	assert.Empty(t, queries[0].Get("startTime"), "GetOrderHistory should leave the week before an end time given alone to Bybit")
	assert.Equal(t, strconv.FormatInt(end.UnixMilli(), 10), queries[1].Get("endTime"), "GetOrderHistory should request by status up to the end time")
	excludedStart, err = strconv.ParseInt(queries[1].Get("startTime"), 10, 64)
	require.NoError(t, err, "ParseInt must not error for the start time of the request by status")
	assert.GreaterOrEqual(t, excludedStart, requested.Add(-24*time.Hour).UnixMilli(), "GetOrderHistory should request by status no further back than 24 hours")
	assert.LessOrEqual(t, excludedStart, answered.Add(-24*time.Hour).UnixMilli(), "GetOrderHistory should request by status from 24 hours before it was asked")
	mu.Unlock()
	// recorded returns the queries a USDT margined listing of the range, and of the pairs given, sends, each answered with
	// no orders. A request past limit is refused, so a listing that keeps asking fails rather than waits
	recorded := func(t *testing.T, start, end time.Time, limit int, pairs ...currency.Pair) []url.Values {
		t.Helper()
		var mu sync.Mutex
		var queries []url.Values
		ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			queries = append(queries, r.URL.Query())
			refused := len(queries) > limit
			mu.Unlock()
			reply := `{"retCode":0,"retMsg":"OK","result":{"category":"linear","nextPageCursor":"","list":[]},"retExtInfo":{},"time":1760000000000}`
			if refused {
				reply = `{"retCode":10001,"retMsg":"params error","result":{},"retExtInfo":{},"time":1760000000000}`
			}
			_, err := fmt.Fprint(w, reply)
			assert.NoError(t, err, "writing the reply should not error")
		})
		require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
		req := &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: end, Pairs: pairs}
		got, err := ex.GetOrderHistory(t.Context(), req)
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.Empty(t, got, "GetOrderHistory should return no orders from empty pages")
		assert.Equal(t, start, req.StartTime, "GetOrderHistory should leave the request's start time as given")
		assert.Equal(t, end, req.EndTime, "GetOrderHistory should leave the request's end time as given")
		mu.Lock()
		defer mu.Unlock()
		return queries
	}
	t.Run("past range shorter than a second", func(t *testing.T) {
		t.Parallel()
		// Bybit takes times in milliseconds, so a range shorter than a second still gets a request
		start := time.Now().Add(-48 * time.Hour).Truncate(time.Second).Add(200 * time.Millisecond)
		end := start.Add(500 * time.Millisecond)
		queries := recorded(t, start, end, 1)
		require.Len(t, queries, 1, "GetOrderHistory must request a past range shorter than a second once")
		assert.Equal(t, strconv.FormatInt(start.UnixMilli(), 10), queries[0].Get("startTime"), "GetOrderHistory should start the request at the range's start")
		assert.Equal(t, strconv.FormatInt(end.UnixMilli(), 10), queries[0].Get("endTime"), "GetOrderHistory should end the request at the range's end")
	})
	t.Run("end time alone more than a week ago", func(t *testing.T) {
		t.Parallel()
		end := time.Now().Add(-10 * 24 * time.Hour)
		queries := recorded(t, time.Time{}, end, 1)
		require.Len(t, queries, 1, "GetOrderHistory must request the week before an end time more than a week ago once")
		assert.Empty(t, queries[0].Get("startTime"), "GetOrderHistory should leave the week before an end time given alone to Bybit")
		assert.Equal(t, strconv.FormatInt(end.UnixMilli(), 10), queries[0].Get("endTime"), "GetOrderHistory should request up to the end time")
	})
	t.Run("range ending in the year 9999", func(t *testing.T) {
		t.Parallel()
		start := time.Now().Add(-2 * time.Hour)
		queries := recorded(t, start, time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC), 2)
		require.Len(t, queries, 2, "GetOrderHistory must request a range ending in the year 9999 up to now, then the past 24 hours by status")
		assert.Equal(t, strconv.FormatInt(start.UnixMilli(), 10), queries[0].Get("startTime"), "GetOrderHistory should start at the range's start")
		assert.Equal(t, "Cancelled,Rejected,Deactivated", queries[1].Get("orderStatus"), "GetOrderHistory should request the past 24 hours by status")
		assert.Equal(t, strconv.FormatInt(start.UnixMilli(), 10), queries[1].Get("startTime"), "GetOrderHistory should request by status from the range's start, within the past 24 hours")
	})
	// cmd/exchange_wrapper_issues gives pairs a lower case quote and a delimiter of its own, which no symbol carries
	disrupted := currency.NewPairWithDelimiter("BTC", "usdt", "-TEST-DELIM-")
	for _, tc := range []struct {
		name     string
		start    time.Time
		end      time.Time
		requests int
	}{
		{name: "one pair from a start time alone", start: time.Now().Add(-3 * time.Hour), requests: 2},
		{name: "one pair up to an end time alone", end: time.Now().Add(-time.Hour), requests: 2},
		{name: "one pair across two weekly windows", start: time.Now().Add(-orderHistoryWindow - 3*time.Hour), end: time.Now().Add(-time.Hour), requests: 3},
		{name: "one pair before the past day", start: time.Now().Add(-74 * time.Hour), end: time.Now().Add(-50 * time.Hour), requests: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			queries := recorded(t, tc.start, tc.end, tc.requests, disrupted)
			require.Lenf(t, queries, tc.requests, "GetOrderHistory must make %d requests", tc.requests)
			for i, q := range queries {
				assert.Equalf(t, "BTCUSDT", q.Get("symbol"), "GetOrderHistory should name the pair's symbol on request %d", i)
				assert.Emptyf(t, q.Get("settleCoin"), "GetOrderHistory should name no settle coin beside the symbol on request %d", i)
			}
		})
	}

	// listing returns an order of 0.1 of the symbol at 100 as Bybit lists it in the order history, created two hours ago,
	// with the quantities executed and left open, and last updated at the given time
	created := time.Now().Add(-2 * time.Hour).Truncate(time.Millisecond)
	executedValues := map[string]string{"0": "0", "0.04": "4", "0.07": "7", "0.1": "10"}
	listing := func(symbol, id, status, executed, remaining string, updated time.Time) string {
		averagePrice := "100"
		if executed == "0" {
			averagePrice = ""
		}
		return `{"orderId":"` + id + `","orderLinkId":"","symbol":"` + symbol + `","side":"Buy","orderType":"Limit","timeInForce":"GTC","orderStatus":"` + status + `","qty":"0.1","price":"100","avgPrice":"` + averagePrice + `","cumExecQty":"` + executed + `","cumExecValue":"` + executedValues[executed] + `","leavesQty":"` + remaining + `","createdTime":"` + strconv.FormatInt(created.UnixMilli(), 10) + `","updatedTime":"` + strconv.FormatInt(updated.UnixMilli(), 10) + `","cumFeeDetail":{}}`
	}
	listingReply := func(category, cursor string, orders ...string) string {
		return `{"retCode":0,"retMsg":"OK","result":{"category":"` + category + `","nextPageCursor":"` + cursor + `","list":[` + strings.Join(orders, ",") + `]},"retExtInfo":{},"time":` + strconv.FormatInt(time.Now().UnixMilli(), 10) + `}`
	}
	refusal := func() string {
		return `{"retCode":10001,"retMsg":"params error","result":{},"retExtInfo":{},"time":` + strconv.FormatInt(time.Now().UnixMilli(), 10) + `}`
	}
	// Bybit's cursors are opaque and hold characters a query escapes
	second, third := "1792108800000%3A0%2C1792108800000%3A1", "1792108800000%3A2%2C1792108800000%3A3"
	t.Run("orders listed by status", func(t *testing.T) {
		t.Parallel()
		// Bybit lists unfilled cancelled, rejected and deactivated orders only when asked for by status. The moving order
		// is cancelled between the two listings, so both list it
		statuses := map[string]order.Status{"filled": order.Filled, "moving": order.Cancelled, "cancelled": order.Cancelled, "rejected": order.Rejected, "deactivated": order.Cancelled}
		every := []string{"moving", "filled", "cancelled", "rejected", "deactivated"}
		listingQuery := url.Values{"category": {"linear"}, "settleCoin": {"USDT"}, "limit": {"50"}}
		from, to := created.Add(-time.Hour), created.Add(time.Hour)
		for _, tc := range []struct {
			name     string
			req      *order.MultiOrderRequest
			query    url.Values
			ids      []string
			byStatus int
		}{
			{name: "no time range", req: &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType}, query: listingQuery, ids: every, byStatus: 3},
			// A request for one pair names its symbol, which keeps other symbols' orders out of Bybit's 10,000 if it filters by symbol first
			{name: "one pair", req: &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.NewBTCUSDT()}}, query: url.Values{"category": {"linear"}, "symbol": {"BTCUSDT"}, "limit": {"50"}}, ids: every, byStatus: 3},
			// A pair given the other way round names its own symbol, as it may be a market Bybit no longer lists
			{name: "one pair given the other way round", req: &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.NewPair(currency.USDT, currency.BTC)}}, query: url.Values{"category": {"linear"}, "symbol": {"USDTBTC"}, "limit": {"50"}}, ids: every, byStatus: 3},
			{name: "one pair in lower case with a delimiter", req: &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.NewBTCUSDT().Format(currency.PairFormat{Delimiter: currency.UnderscoreDelimiter})}}, query: url.Values{"category": {"linear"}, "symbol": {"BTCUSDT"}, "limit": {"50"}}, ids: every, byStatus: 3},
			{name: "two pairs", req: &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}}, query: listingQuery, ids: every, byStatus: 3},
			{name: "the empty pair, which asks for every pair", req: &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.EMPTYPAIR}}, query: listingQuery, ids: every, byStatus: 3},
			// The filter keeps the orders of a pair given the other way round, which its own symbol would leave unlisted, so
			// a pair beside the empty pair names no symbol
			{name: "one pair and the empty pair", req: &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.NewBTCUSDT(), currency.EMPTYPAIR}}, query: listingQuery, ids: every, byStatus: 3},
			{name: "the empty pair and one pair", req: &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.EMPTYPAIR, currency.NewBTCUSDT()}}, query: listingQuery, ids: every, byStatus: 3},
			{name: "one pair given the other way round and the empty pair", req: &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.NewPair(currency.USDT, currency.BTC), currency.EMPTYPAIR}}, query: listingQuery, ids: every, byStatus: 3},
			{name: "the empty pair and one pair given the other way round", req: &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.EMPTYPAIR, currency.NewPair(currency.USDT, currency.BTC)}}, query: listingQuery, ids: every, byStatus: 3},
			{
				name:     "range within the past day for one order ID",
				req:      &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, StartTime: from, EndTime: to, FromOrderID: "moving"},
				query:    url.Values{"category": {"linear"}, "settleCoin": {"USDT"}, "orderId": {"moving"}, "startTime": {strconv.FormatInt(from.UnixMilli(), 10)}, "endTime": {strconv.FormatInt(to.UnixMilli(), 10)}, "limit": {"50"}},
				ids:      []string{"moving"},
				byStatus: 2,
			},
			{
				name:     "one pair with a lower case quote and a long delimiter within a range in the past day",
				req:      &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{disrupted}, StartTime: from, EndTime: to},
				query:    url.Values{"category": {"linear"}, "symbol": {"BTCUSDT"}, "startTime": {strconv.FormatInt(from.UnixMilli(), 10)}, "endTime": {strconv.FormatInt(to.UnixMilli(), 10)}, "limit": {"50"}},
				ids:      every,
				byStatus: 3,
			},
			{
				name:     "one pair with a lower case quote and a long delimiter for one order ID",
				req:      &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{disrupted}, FromOrderID: "moving"},
				query:    url.Values{"category": {"linear"}, "symbol": {"BTCUSDT"}, "orderId": {"moving"}, "limit": {"50"}},
				ids:      []string{"moving"},
				byStatus: 2,
			},
			{
				name:     "one pair with a lower case quote and a long delimiter within a range in the past day for one order ID",
				req:      &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{disrupted}, StartTime: from, EndTime: to, FromOrderID: "moving"},
				query:    url.Values{"category": {"linear"}, "symbol": {"BTCUSDT"}, "orderId": {"moving"}, "startTime": {strconv.FormatInt(from.UnixMilli(), 10)}, "endTime": {strconv.FormatInt(to.UnixMilli(), 10)}, "limit": {"50"}},
				ids:      []string{"moving"},
				byStatus: 2,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var plain, byStatus []url.Values
				var keys []string
				var cancelled time.Time
				// Each listing's first page is offered without a cursor, and each later page by the cursor of the page before
				offered := map[[2]string]bool{{"", ""}: true, {"Cancelled,Rejected,Deactivated", ""}: true}
				asked := make(map[[2]string]bool)
				statusListing := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					query := r.URL.Query()
					key := [2]string{query.Get("orderStatus"), query.Get("cursor")}
					var orders []string
					var next string
					mu.Lock()
					// A request off the listing's path, for a page never offered or for one asked for already is refused, so a
					// listing that keeps asking fails rather than waits
					refused := r.URL.Path != "/v5/order/history" || !offered[key] || asked[key]
					asked[key] = true
					keys = append(keys, r.Header.Get("X-BAPI-API-KEY"))
					switch key {
					case [2]string{"", ""}:
						plain = append(plain, query)
						orders = []string{listing("BTCUSDT", "moving", "New", "0", "0.1", created.Add(time.Second)), listing("BTCUSDT", "filled", "Filled", "0.1", "0", created.Add(time.Second))}
					case [2]string{"Cancelled,Rejected,Deactivated", ""}:
						byStatus = append(byStatus, query)
						cancelled = time.Now().Truncate(time.Millisecond)
						orders, next = []string{listing("BTCUSDT", "moving", "Cancelled", "0", "0", cancelled)}, second
					case [2]string{"Cancelled,Rejected,Deactivated", second}:
						byStatus = append(byStatus, query)
						orders, next = []string{listing("BTCUSDT", "cancelled", "Cancelled", "0", "0", created.Add(time.Second))}, third
					case [2]string{"Cancelled,Rejected,Deactivated", third}:
						// The last page repeats the cursor it was asked with
						byStatus = append(byStatus, query)
						orders, next = []string{listing("BTCUSDT", "rejected", "Rejected", "0", "0", created.Add(time.Second)), listing("BTCUSDT", "deactivated", "Deactivated", "0", "0", created.Add(time.Second))}, third
					}
					if !refused && next != "" {
						offered[[2]string{key[0], next}] = true
					}
					mu.Unlock()
					if id := query.Get("orderId"); id != "" {
						orders = slices.DeleteFunc(orders, func(o string) bool { return !strings.Contains(o, `"orderId":"`+id+`"`) })
					}
					reply := listingReply("linear", next, orders...)
					if refused {
						reply = refusal()
					}
					_, err := fmt.Fprint(w, reply)
					assert.NoError(t, err, "writing the reply should not error")
				})
				require.NoError(t, statusListing.DisableRateLimiter(), "DisableRateLimiter must not error")
				ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "caller-key", Secret: "caller-secret"})
				listed, err := statusListing.GetOrderHistory(ctx, tc.req)
				require.NoError(t, err, "GetOrderHistory must not error for orders listed by status")
				ids := make([]string, len(listed))
				for i := range listed {
					ids[i] = listed[i].OrderID
					assert.Equalf(t, statuses[listed[i].OrderID], listed[i].Status, "GetOrderHistory should return the status of order %s", listed[i].OrderID)
				}
				require.Equal(t, tc.ids, ids, "GetOrderHistory must list each order once, where it was first listed")
				moving := listed[slices.Index(ids, "moving")]
				assert.Equal(t, 0.1, moving.RemainingAmount, "GetOrderHistory should keep what the cancelled order never executed as its remaining amount")
				mu.Lock()
				defer mu.Unlock()
				assert.Equal(t, cancelled.UnixMilli(), moving.LastUpdated.UnixMilli(), "GetOrderHistory should keep the update time of the later listing")
				assert.Equal(t, slices.Repeat([]string{"caller-key"}, len(keys)), keys, "GetOrderHistory should list the orders with the caller's credentials")
				require.Len(t, plain, 1, "GetOrderHistory must list the orders without a status once")
				assert.Equal(t, tc.query, plain[0], "GetOrderHistory should list the orders with the request's parameters")
				require.Len(t, byStatus, tc.byStatus, "GetOrderHistory must ask by status for each page")
				for i, q := range byStatus {
					assert.Equalf(t, []string{"", second, third}[i], q.Get("cursor"), "GetOrderHistory should ask by status for page %d with the cursor offered for it", i)
					q.Del("orderStatus")
					q.Del("cursor")
					assert.Equalf(t, tc.query, q, "GetOrderHistory should ask by status for page %d with the listing's other parameters", i)
				}
			})
		}
	})
	t.Run("orders listed again by status", func(t *testing.T) {
		t.Parallel()
		// Orders 2 and 4 are cancelled between the two listings, so both list them, each time beside an order listed once
		filled, cancelled := created.Add(time.Second), created.Add(time.Hour)
		pages := map[[2]string]string{
			{"", ""}:                               listingReply("linear", second, listing("BTCUSDT", "1", "Filled", "0.1", "0", filled), listing("BTCUSDT", "2", "New", "0", "0.1", created)),
			{"", second}:                           listingReply("linear", "", listing("BTCUSDT", "3", "Filled", "0.1", "0", filled), listing("BTCUSDT", "4", "New", "0", "0.1", created)),
			{"Cancelled,Rejected,Deactivated", ""}: listingReply("linear", second, listing("BTCUSDT", "4", "Cancelled", "0", "0", cancelled), listing("BTCUSDT", "5", "Rejected", "0", "0", created)),
			{"Cancelled,Rejected,Deactivated", second}: listingReply("linear", "", listing("BTCUSDT", "6", "Deactivated", "0", "0", created), listing("BTCUSDT", "2", "Cancelled", "0", "0", cancelled)),
		}
		var asked sync.Map
		repeated := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			key := [2]string{r.URL.Query().Get("orderStatus"), r.URL.Query().Get("cursor")}
			reply, ok := pages[key]
			// A page is given once, so a listing that keeps asking fails rather than waits
			if _, again := asked.LoadOrStore(key, true); again || !ok || r.URL.Path != "/v5/order/history" {
				reply = refusal()
			}
			_, err := fmt.Fprint(w, reply)
			assert.NoError(t, err, "writing the reply should not error")
		})
		require.NoError(t, repeated.DisableRateLimiter(), "DisableRateLimiter must not error")
		listed, err := repeated.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetOrderHistory must not error for orders listed again")
		got := make([]string, len(listed))
		for i := range listed {
			got[i] = fmt.Sprintf("%s %s %s", listed[i].OrderID, listed[i].Status, listed[i].LastUpdated.Sub(created))
		}
		exp := []string{"1 FILLED 1s", "2 CANCELLED 1h0m0s", "3 FILLED 1s", "4 CANCELLED 1h0m0s", "5 REJECTED 0s", "6 CANCELLED 0s"}
		assert.Equal(t, exp, got, "GetOrderHistory should list each order once, where it was first listed and as it was last")
	})
	t.Run("order listed by two weeks", func(t *testing.T) {
		t.Parallel()
		// Adjacent weeks share the millisecond one ends and the next starts, so both list an order created then, the later
		// with more of it filled
		var mu sync.Mutex
		var weeks []url.Values
		var listings, byStatus int
		boundary := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			var orders []string
			mu.Lock()
			defer mu.Unlock()
			if query.Get("orderStatus") != "" {
				byStatus++
			} else {
				weeks = append(weeks, query)
				start, errStart := strconv.ParseInt(query.Get("startTime"), 10, 64)
				end, errEnd := strconv.ParseInt(query.Get("endTime"), 10, 64)
				if errStart == nil && errEnd == nil && start <= created.UnixMilli() && created.UnixMilli() <= end {
					listings++
					orders = []string{listing("BTCUSDT", "boundary", "PartiallyFilled", "0.04", "0.06", created.Add(time.Second))}
					if listings == 2 {
						orders = []string{listing("BTCUSDT", "boundary", "PartiallyFilled", "0.07", "0.03", created.Add(2*time.Second))}
					}
				}
			}
			reply := listingReply("linear", "", orders...)
			// A request off the listing's path, or one past its last page, is refused rather than answered forever
			if r.URL.Path != "/v5/order/history" || len(weeks) > 2 || byStatus > 1 {
				reply = refusal()
			}
			_, err := fmt.Fprint(w, reply)
			assert.NoError(t, err, "writing the reply should not error")
		})
		require.NoError(t, boundary.DisableRateLimiter(), "DisableRateLimiter must not error")
		listed, err := boundary.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, StartTime: created.Add(-orderHistoryWindow)})
		require.NoError(t, err, "GetOrderHistory must not error for an order listed by two weeks")
		require.Len(t, listed, 1, "GetOrderHistory must list an order listed by two weeks once")
		assert.Equal(t, order.PartiallyFilled, listed[0].Status, "GetOrderHistory should keep the later week's status")
		assert.Equal(t, 0.07, listed[0].ExecutedAmount, "GetOrderHistory should keep the later week's executed amount")
		assert.Equal(t, 0.03, listed[0].RemainingAmount, "GetOrderHistory should keep the later week's remaining amount")
		assert.Equal(t, created.Add(2*time.Second).UnixMilli(), listed[0].LastUpdated.UnixMilli(), "GetOrderHistory should keep the later week's update time")
		mu.Lock()
		defer mu.Unlock()
		require.Len(t, weeks, 2, "GetOrderHistory must list each of the two weeks once")
		assert.Equal(t, strconv.FormatInt(created.UnixMilli(), 10), weeks[0].Get("endTime"), "GetOrderHistory should end the first week a week after the start time")
		assert.Equal(t, weeks[0].Get("endTime"), weeks[1].Get("startTime"), "GetOrderHistory should start the second week where the first ended")
		assert.Equal(t, 2, listings, "GetOrderHistory should list the order in both weeks")
		assert.Equal(t, 1, byStatus, "GetOrderHistory should ask by status once")
	})
	t.Run("listing by status refused", func(t *testing.T) {
		t.Parallel()
		// A refusal fails the listing, though the orders listed without a status have been fetched. The orders are of the
		// pair the request names, so each asset's would otherwise be returned
		for _, p := range []struct {
			asset   asset.Item
			pair    currency.Pair
			symbol  string
			variant string
		}{
			{asset: asset.Spot, pair: currency.NewBTCUSDT(), symbol: "BTCUSDT"},
			{asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), symbol: "BTCUSDT"},
			{asset: asset.USDCMarginedFutures, pair: currency.NewPair(currency.BTC, currency.PERP), symbol: "BTCPERP"},
			{asset: asset.CoinMarginedFutures, pair: currency.NewBTCUSD(), symbol: "BTCUSD"},
			{asset: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "16OCT26-70000-C", currency.DashDelimiter), symbol: "BTC-16OCT26-70000-C"},
			{asset: asset.USDCMarginedFutures, pair: currency.NewPair(currency.BTC, currency.NewCode("16OCT26")), symbol: "BTC-16OCT26", variant: " dated"},
			{asset: asset.Options, pair: currency.NewPairWithDelimiter("btc", "16oct26-70000-c", currency.UnderscoreDelimiter), symbol: "BTC-16OCT26-70000-C", variant: " lower case with an underscore"},
			{asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT().Format(currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}), symbol: "BTCUSDT", variant: " with a dash"},
			{asset: asset.Spot, pair: currency.NewBTCUSDT().Format(currency.PairFormat{Delimiter: currency.UnderscoreDelimiter}), symbol: "BTCUSDT", variant: " lower case with an underscore"},
			{asset: asset.USDTMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "USDT-16OCT26", currency.UnderscoreDelimiter), symbol: "BTCUSDT-16OCT26", variant: " dated with an underscore"},
			{asset: asset.USDCMarginedFutures, pair: currency.NewPair(currency.BTC, currency.PERP).Lower(), symbol: "BTCPERP", variant: " lower case"},
			{asset: asset.CoinMarginedFutures, pair: currency.NewBTCUSD().Lower(), symbol: "BTCUSD", variant: " lower case"},
			{asset: asset.USDCMarginedFutures, pair: currency.NewPair(currency.BTC, currency.PERP).Format(currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}), symbol: "BTCPERP", variant: " with a dash"},
			{asset: asset.CoinMarginedFutures, pair: currency.NewBTCUSD().Format(currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter}), symbol: "BTCUSD", variant: " with an underscore"},
			{asset: asset.Spot, pair: currency.NewPairWithDelimiter("BTC", "usdt", "-TEST-DELIM-"), symbol: "BTCUSDT", variant: " with a lower case quote and a long delimiter"},
			{asset: asset.USDTMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "USDT-16OCT26", currency.DashDelimiter), symbol: "BTCUSDT-16OCT26", variant: " dated with a dash"},
			{asset: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "16OCT26-70000-C-USDT", currency.DashDelimiter), symbol: "BTC-16OCT26-70000-C-USDT", variant: " settled in USDT"},
			{asset: asset.Options, pair: currency.NewPair(currency.BTC, currency.NewCode("16OCT26-70000-C")), symbol: "BTC-16OCT26-70000-C", variant: " without a delimiter"},
			{asset: asset.USDTMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "usdt-16oct26", "-TEST-DELIM-"), symbol: "BTCUSDT-16OCT26", variant: " dated with a lower case quote and a long delimiter"},
			{asset: asset.USDCMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "perp", "-TEST-DELIM-"), symbol: "BTCPERP", variant: " with a lower case quote and a long delimiter"},
			{asset: asset.USDCMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "16oct26", "-TEST-DELIM-"), symbol: "BTC-16OCT26", variant: " dated with a lower case quote and a long delimiter"},
			{asset: asset.CoinMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "usdu26", "-TEST-DELIM-"), symbol: "BTCUSDU26", variant: " dated with a lower case quote and a long delimiter"},
			{asset: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "16oct26-70000-c", "-TEST-DELIM-"), symbol: "BTC-16OCT26-70000-C", variant: " with a lower case quote and a long delimiter"},
			{asset: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "16oct26-70000-c-usdt", "-TEST-DELIM-"), symbol: "BTC-16OCT26-70000-C-USDT", variant: " settled in USDT with a lower case quote and a long delimiter"},
			{asset: asset.USDTMarginedFutures, pair: disrupted, symbol: "BTCUSDT", variant: " with a lower case quote and a long delimiter"},
			{asset: asset.CoinMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "usd", "-TEST-DELIM-"), symbol: "BTCUSD", variant: " with a lower case quote and a long delimiter"},
			{asset: asset.USDCMarginedFutures, pair: currency.NewPairWithDelimiter("btc", "16oct26", currency.DashDelimiter), symbol: "BTC-16OCT26", variant: " dated in lower case with a dash"},
			{asset: asset.USDTMarginedFutures, pair: currency.NewPairWithDelimiter("10000LADYS", "USDT", currency.UnderscoreDelimiter), symbol: "10000LADYSUSDT", variant: " with a number in its base"},
			{asset: asset.USDTMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "USDT-6NOV26", currency.UnderscoreDelimiter), symbol: "BTCUSDT-6NOV26", variant: " dated on a single-digit day with an underscore"},
			{asset: asset.Options, pair: currency.NewPairWithDelimiter("btc", "9oct26-80500-p-usdt", currency.UnderscoreDelimiter), symbol: "BTC-9OCT26-80500-P-USDT", variant: " expiring on a single-digit day in lower case with an underscore"},
		} {
			for _, tc := range []struct {
				name     string
				later    bool
				byStatus int
			}{
				{name: "first page", byStatus: 1},
				{name: "later page", later: true, byStatus: 2},
			} {
				t.Run(p.asset.String()+p.variant+" "+tc.name, func(t *testing.T) {
					t.Parallel()
					var mu sync.Mutex
					var plain, byStatus, unexpected int
					var offered bool
					category := getCategoryName(p.asset)
					refused := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
						query := r.URL.Query()
						assert.Equal(t, p.symbol, query.Get("symbol"), "GetOrderHistory should request the pair's exchange symbol")
						status, page := query.Get("orderStatus"), query.Get("cursor")
						reply := refusal()
						mu.Lock()
						// The page under test is refused, and so is any request the listing does not expect, which is
						// counted, so a listing that keeps asking fails rather than waits
						switch {
						case r.URL.Path != "/v5/order/history":
							unexpected++
						case status == "" && page == "" && plain == 0:
							plain++
							reply = listingReply(category, "", listing(p.symbol, "filled", "Filled", "0.1", "0", created.Add(time.Second)))
						case status == "Cancelled,Rejected,Deactivated" && page == "" && byStatus == 0:
							byStatus++
							if tc.later {
								offered = true
								reply = listingReply(category, second, listing(p.symbol, "cancelled", "Cancelled", "0", "0", created.Add(time.Second)))
							}
						case status == "Cancelled,Rejected,Deactivated" && page == second && offered && byStatus == 1:
							byStatus++
						default:
							unexpected++
						}
						mu.Unlock()
						_, err := fmt.Fprint(w, reply)
						assert.NoError(t, err, "writing the reply should not error")
					})
					require.NoError(t, refused.DisableRateLimiter(), "DisableRateLimiter must not error")
					listed, err := refused.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: p.asset, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{p.pair}})
					require.ErrorIs(t, err, errAPIResponse, "GetOrderHistory must return Bybit's refusal to list orders by status")
					assert.Empty(t, listed, "GetOrderHistory should return no orders with the refusal")
					mu.Lock()
					defer mu.Unlock()
					assert.Zero(t, unexpected, "GetOrderHistory should make only the requests the listing expects")
					assert.Equal(t, 1, plain, "GetOrderHistory should list the orders without a status once")
					assert.Equal(t, tc.byStatus, byStatus, "GetOrderHistory should ask by status up to the refused page")
				})
			}
		}
	})
	t.Run("unreadable order listed by status", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var asked int
		unreadable := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			mu.Lock()
			asked++
			// No listing asks more than twice, so one that keeps asking is refused rather than answered forever
			reply := refusal()
			if r.URL.Path == "/v5/order/history" && asked <= 2 && query.Get("cursor") == "" {
				switch query.Get("orderStatus") {
				case "":
					reply = listingReply("spot", "", listing("BTCUSDT", "filled", "Filled", "0.1", "0", created.Add(time.Second)))
				case "Cancelled,Rejected,Deactivated":
					reply = listingReply("spot", "", strings.Replace(listing("BTCUSDT", "cancelled", "Cancelled", "0", "0", created.Add(time.Second)), `"timeInForce":"GTC"`, `"timeInForce":"Forever"`, 1))
				}
			}
			mu.Unlock()
			_, err := fmt.Fprint(w, reply)
			assert.NoError(t, err, "writing the reply should not error")
		})
		require.NoError(t, unreadable.DisableRateLimiter(), "DisableRateLimiter must not error")
		listed, err := unreadable.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		require.ErrorIs(t, err, order.ErrInvalidTimeInForce, "GetOrderHistory must reject an order listed by status whose time in force it does not know")
		assert.Empty(t, listed, "GetOrderHistory should return no orders with the error")
	})

	// An order of a requested pair whose contract has expired or been delisted since keeps that pair, as GetOrderInfo's
	// does, though its symbol is no longer an available pair, and an order of a listed pair keeps its own match
	historyOrder := `{"orderId":%q,"orderLinkId":"","symbol":%q,"side":"Buy","orderType":"Limit","timeInForce":"GTC","orderStatus":"Filled","qty":"0.1","price":"100","avgPrice":"100","cumExecQty":"0.1","cumExecValue":"10","leavesQty":"0","cumExecFee":"0.05","createdTime":"1792108800000","updatedTime":"1792108801000"}`
	historyOrders := make([]string, 0, 11)
	for _, o := range [][2]string{
		{"expired-order", "BTCUSDT-16OCT26"},
		{"listed-order", "BTCUSDT"},
		{"usdc-perpetual-order", "BTCPERP"},
		{"expired-usdc-order", "BTC-16OCT26"},
		{"expired-inverse-order", "BTCUSDU26"},
		{"expired-option-order", "BTC-16OCT26-70000-C"},
		{"expired-usdt-option-order", "BTC-16OCT26-70000-C-USDT"},
		{"delisted-spot-order", "XYZUSDT"},
		{"delisted-usdt-perpetual-order", "ETHUSDT"},
		{"delisted-usdc-perpetual-order", "ETHPERP"},
		{"delisted-inverse-perpetual-order", "ETHUSD"},
	} {
		historyOrders = append(historyOrders, fmt.Sprintf(historyOrder, o[0], o[1]))
	}
	expiredReply := `{"retCode":0,"retMsg":"OK","result":{"category":"linear","nextPageCursor":"","list":[` + strings.Join(historyOrders, ",") + `]},"retExtInfo":{},"time":1792700000000}`
	var expiredMu sync.Mutex
	var expiredAsked int
	expiredContract := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		reply := expiredReply
		if r.URL.Query().Get("orderStatus") != "" {
			reply = listingReply("linear", "")
		}
		expiredMu.Lock()
		expiredAsked++
		// Each case lists once without a status and once by status, so a listing that keeps asking is refused rather than
		// answered forever
		if expiredAsked > 2 || r.URL.Path != "/v5/order/history" {
			reply = refusal()
		}
		expiredMu.Unlock()
		_, err := fmt.Fprint(w, reply)
		assert.NoError(t, err, "writing the reply should not error")
	})
	require.NoError(t, expiredContract.DisableRateLimiter(), "DisableRateLimiter must not error")
	// Only perpetuals and an option of another expiry remain available, so no dated symbol above is an available pair
	for a, available := range map[asset.Item]currency.Pairs{
		asset.USDTMarginedFutures: {currency.NewBTCUSDT()},
		asset.USDCMarginedFutures: {currency.NewPair(currency.BTC, currency.PERP)},
		asset.CoinMarginedFutures: {currency.NewBTCUSD()},
		asset.Options:             {currency.NewPairWithDelimiter("BTC", "30OCT26-70000-C", currency.DashDelimiter)},
	} {
		require.NoErrorf(t, expiredContract.CurrencyPairs.StorePairs(a, available, false), "StorePairs must not error for %s", a)
	}
	// A caller may name a pair with a delimiter, which Bybit's symbol does not carry
	expired := currency.NewPairWithDelimiter("BTC", "USDT-16OCT26", currency.DashDelimiter)
	expiredUSDC := currency.NewPair(currency.BTC, currency.NewCode("16OCT26"))
	expiredInverse := currency.NewPair(currency.BTC, currency.NewCode("USDU26"))
	expiredOption := currency.NewPairWithDelimiter("BTC", "16OCT26-70000-C", currency.DashDelimiter)
	expiredUSDTOption := currency.NewPairWithDelimiter("BTC", "16OCT26-70000-C-USDT", currency.DashDelimiter)
	delistedSpot := currency.NewPairWithDelimiter("XYZ", "USDT", "")
	delistedUSDT, delistedUSDC, delistedInverse := currency.NewPair(currency.ETH, currency.USDT), currency.NewPair(currency.ETH, currency.PERP), currency.NewPair(currency.ETH, currency.USD)
	type returned struct {
		id   string
		pair currency.Pair
	}
	ctx := t.Context()
	// The cases share expiredContract, so they run in order
	for _, tc := range []struct {
		name  string
		asset asset.Item
		pairs currency.Pairs
		exp   []returned
	}{
		{name: "the expired contract requested", asset: asset.USDTMarginedFutures, pairs: currency.Pairs{expired, currency.NewBTCUSDT()}, exp: []returned{{"expired-order", expired}, {"listed-order", currency.NewBTCUSDT()}}},
		// Equal pairs, with and without a delimiter, name one symbol without making it ambiguous
		{name: "the expired contract requested twice", asset: asset.USDTMarginedFutures, pairs: currency.Pairs{expired, currency.NewPair(currency.BTC, currency.NewCode("USDT-16OCT26"))}, exp: []returned{{"expired-order", expired}}},
		// The contract's own pair is taken before another that spells its symbol
		{name: "two unequal pairs of the expired contract's symbol", asset: asset.USDTMarginedFutures, pairs: currency.Pairs{expired, currency.NewPair(currency.NewCode("BTCUSDT-16"), currency.NewCode("OCT26")), expired}, exp: []returned{{"expired-order", expired}}},
		{name: "an expired USDC margined future", asset: asset.USDCMarginedFutures, pairs: currency.Pairs{expiredUSDC}, exp: []returned{{"expired-usdc-order", expiredUSDC}}},
		{name: "an expired coin margined future", asset: asset.CoinMarginedFutures, pairs: currency.Pairs{expiredInverse}, exp: []returned{{"expired-inverse-order", expiredInverse}}},
		// A USDC settled option's symbol is a prefix of the USDT settled one's, and neither is taken for the other
		{name: "an expired option", asset: asset.Options, pairs: currency.Pairs{expiredOption}, exp: []returned{{"expired-option-order", expiredOption}}},
		{name: "an expired USDT settled option", asset: asset.Options, pairs: currency.Pairs{expiredUSDTOption}, exp: []returned{{"expired-usdt-option-order", expiredUSDTOption}}},
		{name: "a delisted spot pair", asset: asset.Spot, pairs: currency.Pairs{delistedSpot}, exp: []returned{{"delisted-spot-order", delistedSpot}}},
		{name: "a delisted USDT perpetual", asset: asset.USDTMarginedFutures, pairs: currency.Pairs{delistedUSDT}, exp: []returned{{"delisted-usdt-perpetual-order", delistedUSDT}}},
		{name: "a delisted USDC perpetual", asset: asset.USDCMarginedFutures, pairs: currency.Pairs{delistedUSDC}, exp: []returned{{"delisted-usdc-perpetual-order", delistedUSDC}}},
		{name: "a delisted inverse perpetual", asset: asset.CoinMarginedFutures, pairs: currency.Pairs{delistedInverse}, exp: []returned{{"delisted-inverse-perpetual-order", delistedInverse}}},
		// The linear category returns USDT and USDC margined orders alike, so a pair of one margin is not taken for an
		// order of the other's symbol
		{name: "a USDC margined pair of the USDT margined symbol", asset: asset.USDCMarginedFutures, pairs: currency.Pairs{currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("16OCT26"))}},
		{name: "a USDT margined pair of the USDC perpetual's symbol", asset: asset.USDTMarginedFutures, pairs: currency.Pairs{currency.NewPair(currency.BTC, currency.PERP)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expiredMu.Lock()
			expiredAsked = 0
			expiredMu.Unlock()
			got, err := expiredContract.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: tc.asset, Side: order.AnySide, Type: order.AnyType, Pairs: tc.pairs})
			require.NoErrorf(t, err, "GetOrderHistory must not error for %s", tc.name)
			require.Lenf(t, got, len(tc.exp), "GetOrderHistory must return the expected orders for %s", tc.name)
			for _, o := range tc.exp {
				i := slices.IndexFunc(got, func(d order.Detail) bool { return d.OrderID == o.id })
				require.GreaterOrEqualf(t, i, 0, "GetOrderHistory must return %s for %s", o.id, tc.name)
				assert.Truef(t, o.pair.Equal(got[i].Pair), "GetOrderHistory should return %s with pair %s for %s", o.id, o.pair, tc.name)
			}
		})
	}
	t.Run("orders on a spot symbol that names no pair, for every pair", func(t *testing.T) {
		t.Parallel()
		got, err := unlistedOrderTestInstance(t, "/v5/order/history", "BTCUSDT", "ZZOLDZZZ", true).GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		require.ErrorIs(t, err, currency.ErrPairNotFound, "GetOrderHistory must return an error rather than leave orders out")
		assert.ErrorContains(t, err, "order 2:", "GetOrderHistory should name the first order whose pair cannot be found")
		assert.Empty(t, got, "GetOrderHistory should return no orders beside an error")
	})
	for _, tc := range unlistedSymbols {
		for _, req := range []struct {
			name   string
			pairs  currency.Pairs
			lookUp bool
			exp    []string
		}{
			{name: "every pair", lookUp: true, exp: []string{"1", "2", "3", "4"}},
			{name: "an empty list of pairs", pairs: currency.Pairs{}, lookUp: true, exp: []string{"1", "2", "3", "4"}},
			{name: "the empty pair", pairs: currency.Pairs{currency.EMPTYPAIR}, lookUp: true, exp: []string{"1", "2", "3", "4"}},
			{name: "its pair", pairs: currency.Pairs{tc.pair}, exp: []string{"2", "3", "4"}},
			{name: "its pair and another", pairs: currency.Pairs{currency.NewPair(currency.NewCode("ZZOTHER"), currency.USDT), tc.pair}, exp: []string{"2", "3", "4"}},
		} {
			t.Run("orders on "+tc.asset.String()+" symbol "+tc.unlisted+", which is not an available pair, for "+req.name, func(t *testing.T) {
				t.Parallel()
				got, err := unlistedOrderTestInstance(t, "/v5/order/history", tc.available, tc.unlisted, req.lookUp).GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: tc.asset, Pairs: req.pairs, Side: order.AnySide, Type: order.AnyType})
				require.NoError(t, err, "GetOrderHistory must not error")
				ids := make([]string, len(got))
				for i := range got {
					ids[i] = got[i].OrderID
				}
				require.Equal(t, req.exp, ids, "GetOrderHistory must return the orders of the pairs asked for")
				for _, d := range got[len(got)-3:] {
					assert.Equalf(t, tc.pair, d.Pair, "GetOrderHistory should name the pair of order %s's symbol", d.OrderID)
				}
			})
		}
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if !mockTests {
		for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
			t.Run("live "+a.String(), func(t *testing.T) {
				t.Parallel()
				_, err := e.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
				assert.NoErrorf(t, err, "GetOrderHistory should not error for %s", a)
			})
		}
		return
	}

	orders := newOrderFixtures(t)
	for _, tc := range []struct {
		name string
		req  *order.MultiOrderRequest
		exp  order.FilteredOrders
	}{
		{
			// Two pages
			name: "spot",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{spotTradablePair}, AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.spotFilledByValue, orders.spotCancelled},
		},
		{
			// One of the orders is on a pair Bybit no longer lists
			name: "spot without a pair",
			req:  &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.spotFilledByValue, orders.spotCancelled, orders.spotDelistedCancelled},
		},
		{
			name: "spot sell orders without a pair",
			req:  &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.Sell, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.spotCancelled},
		},
		{
			name: "spot limit orders without a pair",
			req:  &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.Limit},
			exp:  order.FilteredOrders{orders.spotCancelled, orders.spotDelistedCancelled},
		},
		{
			// Ten days are fetched a week at a time
			name: "USDT margined futures",
			req:  &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType, StartTime: time.UnixMilli(1788220800000), EndTime: time.UnixMilli(1789084800000)},
			exp:  order.FilteredOrders{orders.linearFilled, orders.linearCancelled},
		},
		{
			name: "USDC margined futures",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{usdcMarginedTradablePair}, AssetType: asset.USDCMarginedFutures, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.usdcFilled},
		},
		{
			name: "coin margined futures",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{inverseTradablePair}, AssetType: asset.CoinMarginedFutures, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.inverseFilled},
		},
		{
			name: "options",
			req:  &order.MultiOrderRequest{Pairs: currency.Pairs{optionsTradablePair}, AssetType: asset.Options, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{orders.optionFilled},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.GetOrderHistory(t.Context(), tc.req)
			require.NoError(t, err, "GetOrderHistory must not error")
			if e.HTTPRecording {
				return
			}
			assert.Equal(t, tc.exp, got, "GetOrderHistory should return the closed orders")
		})
	}
}

func TestExcludedOrdersRange(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	day := now.Add(-24 * time.Hour)
	// Sydney's clocks go forward an hour on 4 October 2026, so a calendar day or week spanning that is an hour short
	sydney, err := time.LoadLocation("Australia/Sydney")
	require.NoError(t, err, "LoadLocation must not error")
	forward := time.Date(2026, 10, 4, 12, 0, 0, 0, sydney)
	beforeForward := time.Date(2026, 9, 29, 12, 0, 0, 0, sydney)
	midnight := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		now        time.Time
		start, end time.Time
		from, to   time.Time
		ok         bool
	}{
		{name: "no time range", ok: true},
		{name: "start time alone, weeks ago", start: now.Add(-20 * 24 * time.Hour), from: day, to: now, ok: true},
		{name: "start time alone, within the day", start: now.Add(-time.Hour), from: now.Add(-time.Hour), to: now, ok: true},
		{name: "start time alone, in the future", start: now.Add(time.Hour)},
		{name: "end time alone, now", end: now, from: day, to: now, ok: true},
		{name: "end time alone, within the day", end: now.Add(-time.Hour), from: day, to: now.Add(-time.Hour), ok: true},
		{name: "end time alone, a day ago", end: day},
		{name: "end time alone, in the future", end: now.Add(time.Hour), from: day, to: now, ok: true},
		{name: "end time alone, six and a half days ahead", end: now.Add(156 * time.Hour), from: now.Add(-12 * time.Hour), to: now, ok: true},
		{name: "end time alone, over a week ahead", end: now.Add(8 * 24 * time.Hour)},
		{name: "range within the day", start: now.Add(-3 * time.Hour), end: now.Add(-time.Hour), from: now.Add(-3 * time.Hour), to: now.Add(-time.Hour), ok: true},
		{name: "range starting before the day", start: now.Add(-48 * time.Hour), end: now.Add(-time.Hour), from: day, to: now.Add(-time.Hour), ok: true},
		{name: "range ending in the future", start: now.Add(-time.Hour), end: now.Add(time.Hour), from: now.Add(-time.Hour), to: now, ok: true},
		{name: "range ending a day ago", start: now.Add(-48 * time.Hour), end: day},
		{name: "range ending before the day", start: now.Add(-48 * time.Hour), end: now.Add(-30 * time.Hour)},
		{name: "range ending before it starts", start: now.Add(-time.Hour), end: now.Add(-3 * time.Hour)},
		{name: "range within the day, before midnight UTC", now: midnight.Add(time.Hour), start: midnight.Add(-2 * time.Hour), end: midnight.Add(-time.Hour), from: midnight.Add(-2 * time.Hour), to: midnight.Add(-time.Hour), ok: true},
		{name: "start time alone, weeks ago, on the day clocks go forward", now: forward, start: forward.Add(-20 * 24 * time.Hour), from: forward.Add(-24 * time.Hour), to: forward, ok: true},
		{name: "end time alone, six and a half days ahead, across clocks going forward", now: beforeForward, end: beforeForward.Add(156 * time.Hour), from: beforeForward.Add(-12 * time.Hour), to: beforeForward, ok: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			at := now
			if !tc.now.IsZero() {
				at = tc.now
			}
			from, to, ok := excludedOrdersRange(tc.start, tc.end, at)
			require.Equalf(t, tc.ok, ok, "excludedOrdersRange must report whether the range reaches the past 24 hours for %q", tc.name)
			if !ok {
				return
			}
			assert.Truef(t, tc.from.Equal(from), "excludedOrdersRange should start at %s for %q, not %s", tc.from, tc.name, from)
			assert.Truef(t, tc.to.Equal(to), "excludedOrdersRange should end at %s for %q, not %s", tc.to, tc.name, to)
		})
	}
}

func TestGetFeeByType(t *testing.T) {
	t.Parallel()
	_, err := e.GetFeeByType(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFeeByType must reject a nil fee builder")
	_, err = e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Amount: 1, PurchasePrice: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetFeeByType must require a pair")
	_, err = e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.NewBTCUSDT(), Amount: 1})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetFeeByType must reject fee types other than trading fees")

	// Without credentials, or when told to skip them, the fee is a worst case estimate of 1%
	offline := testInstance(t)
	offline.SkipAuthCheck = true
	noAccount := testInstance(t)
	noAccount.SkipAuthCheck = false
	noAccount.SetCredentials(&accounts.Credentials{})
	ctx := t.Context()
	for _, tc := range []struct {
		name    string
		ex      *Exchange
		feeType exchange.FeeType
	}{
		{name: "offline trade fee", ex: offline, feeType: exchange.OfflineTradeFee},
		{name: "cryptocurrency trade fee", ex: offline, feeType: exchange.CryptocurrencyTradeFee},
		{name: "cryptocurrency trade fee without credentials", ex: noAccount, feeType: exchange.CryptocurrencyTradeFee},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fee, err := tc.ex.GetFeeByType(ctx, &exchange.FeeBuilder{FeeType: tc.feeType, Pair: currency.NewBTCUSDT(), Amount: 2, PurchasePrice: 30000})
			require.NoErrorf(t, err, "GetFeeByType must not error for fee type %v", tc.feeType)
			assert.Equalf(t, 600.0, fee, "GetFeeByType should estimate the offline fee for fee type %v", tc.feeType)
		})
	}

	ex := testInstance(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	ex.SkipAuthCheck = false
	_, err = ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: currency.NewPair(currency.XRP, currency.JPY), Amount: 1, PurchasePrice: 1})
	require.ErrorIs(t, err, currency.ErrPairNotFound, "GetFeeByType must reject a pair Bybit does not list")
	t.Run("spot pair without a request format", func(t *testing.T) {
		t.Parallel()
		noFormat := noRequestFormatTestInstance(t, asset.Spot)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, noFormat, mockTests)
		noFormat.SkipAuthCheck = false
		_, err := noFormat.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: currency.NewBTCUSDT(), Amount: 1, PurchasePrice: 1})
		require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "GetFeeByType must not request the fee rate of a pair whose symbol it cannot write")
	})
	_, err = restReplyTestInstance(t, nil).GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: currency.NewBTCUSDT(), Amount: 1, PurchasePrice: 1})
	require.ErrorIs(t, err, errAPIResponse, "GetFeeByType must return Bybit's refusal to report the fee rate")
	if !mockTests {
		ensureTradablePairs(t)
		fee, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: spotTradablePair, Amount: 1, PurchasePrice: 30000})
		require.NoError(t, err, "GetFeeByType must not error")
		assert.Positive(t, fee, "GetFeeByType should return the account's trading fee")
		return
	}
	// Without credentials, an inverse trade's value is its number of contracts, each worth one unit of the quote currency
	offlineInverse := testInstance(t)
	offlineInverse.SkipAuthCheck = true
	fee, err := offlineInverse.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: inverseTradablePair, Amount: 2, PurchasePrice: 30000})
	require.NoError(t, err, "GetFeeByType must not error for an offline coin margined fee")
	assert.Equal(t, 0.02, fee, "GetFeeByType should estimate an offline coin margined fee from the number of contracts")
	// The account has no fee rate for SOL options
	solOption := currency.NewPairWithDelimiter("SOL", "4MAR26-85-C-USDT", "-")
	if ex.HTTPRecording {
		// A recording refreshes the fee rate replay reads for the SOL option
		_, err = ex.GetFeeRate(t.Context(), &FeeRateRequest{Category: cOption, BaseCoin: solOption.Base})
		assert.NoError(t, err, "GetFeeRate should not error for SOL options")
	} else {
		_, err = ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: solOption, Amount: 1, PurchasePrice: 1})
		require.ErrorIs(t, err, errFeeRateNotFound, "GetFeeByType must report a pair without a fee rate")
	}
	for _, tc := range []struct {
		name  string
		pair  currency.Pair
		maker bool
		exp   float64
	}{
		// Spot lists BTC_USDT first, so its spot fee rate applies
		{name: "spot taker", pair: currency.NewBTCUSDT(), exp: 0.001 * 2 * 30000},
		{name: "spot maker", pair: currency.NewBTCUSDT(), maker: true, exp: 0.0008 * 2 * 30000},
		{name: "USDT margined futures", pair: usdtMarginedTradablePair, exp: 0.00055 * 2 * 30000},
		{name: "USDC margined futures", pair: usdcMarginedTradablePair, exp: 0.00055 * 2 * 30000},
		// An inverse contract is worth one US dollar, so its fee is the rate times the contracts
		{name: "coin margined futures maker", pair: inverseTradablePair, maker: true, exp: 0.0002 * 2},
		{name: "coin margined futures", pair: inverseTradablePair, exp: 0.00055 * 2},
		// Option fee rates are per base coin, and Bybit charges them on the underlying's index price
		{name: "options", pair: optionsTradablePair, exp: 0.0003 * 82551.02154501 * 2},
		{name: "options maker", pair: optionsTradablePair, maker: true, exp: 0.0002 * 82551.02154501 * 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if ex.HTTPRecording && tc.pair.Equal(optionsTradablePair) {
				t.Skip("the fixture's replies are checked on replay")
			}
			fee, err := ex.GetFeeByType(ctx, &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: tc.pair, IsMaker: tc.maker, Amount: 2, PurchasePrice: 30000})
			require.NoErrorf(t, err, "GetFeeByType must not error for %s", tc.name)
			if ex.HTTPRecording {
				return
			}
			assert.InDeltaf(t, tc.exp, fee, 1e-9, "GetFeeByType should apply the account's %s fee rate", tc.name)
		})
	}
	if !ex.HTTPRecording {
		// Bybit charges an option trade at most 7% of the option's price
		capped, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: optionsTradablePair, Amount: 2, PurchasePrice: 30})
		require.NoError(t, err, "GetFeeByType must not error for a cheap option")
		assert.InDelta(t, 0.07*30*2, capped, 1e-9, "GetFeeByType should cap an option's fee at 7 percent of its price")
	}
	offlineOption, err := offlineInverse.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: optionsTradablePair, Amount: 2, PurchasePrice: 30})
	require.NoError(t, err, "GetFeeByType must not error for an offline option fee")
	assert.InDelta(t, 0.07*30*2, offlineOption, 1e-9, "GetFeeByType should estimate an offline option fee at Bybit's cap of 7 percent of its price")
	// An option's fee needs its underlying's index price, from the option's ticker
	optionFeeRate := `{"retCode":0,"retMsg":"OK","result":{"category":"option","list":[{"baseCoin":"BTC","takerFeeRate":"0.0003","makerFeeRate":"0.0002"}]},"retExtInfo":{},"time":1760000000000}`
	for _, tc := range []struct {
		name    string
		tickers string
		err     error
	}{
		{name: "a ticker Bybit refuses", tickers: `{"retCode":10001,"retMsg":"params error","result":{},"retExtInfo":{},"time":1760000000000}`, err: errAPIResponse},
		{name: "no ticker", tickers: `{"retCode":0,"retMsg":"OK","result":{"category":"option","list":[]},"retExtInfo":{},"time":1760000000000}`, err: ticker.ErrTickerNotFound},
	} {
		// The test builds each case's exchange, as the loop did, so the exchange keeps the test's name and server
		noTicker := restReplyTestInstance(t, map[string]string{"/v5/account/fee-rate": optionFeeRate, "/v5/market/tickers": tc.tickers})
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			noTicker.SkipAuthCheck = false
			require.NoErrorf(t, noTicker.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{optionsTradablePair}, false), "StorePairs must not error for %s", tc.name)
			_, err := noTicker.GetFeeByType(ctx, &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: optionsTradablePair, Amount: 1, PurchasePrice: 30})
			assert.ErrorIsf(t, err, tc.err, "GetFeeByType should report %s", tc.name)
		})
	}
	// Pro 2 to 6 accounts' option fees are capped at a smaller share of the option's price, so the account's tier is
	// read. Pro 5 is tried at two prices, so each case is named by its price as well
	optionTicker := `{"retCode":0,"retMsg":"OK","result":{"category":"option","list":[{"symbol":"BTC-26NOV24-92000-C","indexPrice":"82551.02154501"}]},"retExtInfo":{},"time":1760000000000}`
	for _, tc := range []struct {
		name, vipLevel string
		price, exp     float64
	}{
		{name: "Pro 1", vipLevel: "PRO-1", price: 30, exp: 0.07 * 30 * 2},
		{name: "Pro 4", vipLevel: "PRO-4", price: 30, exp: 0.06 * 30 * 2},
		{name: "Pro 5", vipLevel: "PRO-5", price: 30, exp: 0.04 * 30 * 2},
		// The fee rate on the index price is 4.13% of this price: over Pro 5's cap but under 7%
		{name: "Pro 5", vipLevel: "PRO-5", price: 600, exp: 0.04 * 600 * 2},
	} {
		// The test builds each case's exchange, as the loop did, so the exchange keeps the test's name and server
		tiered := restReplyTestInstance(t, map[string]string{
			"/v5/account/fee-rate": optionFeeRate,
			"/v5/market/tickers":   optionTicker,
			"/v5/user/query-api":   `{"retCode":0,"retMsg":"","result":{"vipLevel":"` + tc.vipLevel + `"},"retExtInfo":{},"time":1760000000000}`,
		})
		t.Run(fmt.Sprintf("%s at %v", tc.name, tc.price), func(t *testing.T) {
			t.Parallel()
			tiered.SkipAuthCheck = false
			require.NoErrorf(t, tiered.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{optionsTradablePair}, false), "StorePairs must not error for %s", tc.name)
			fee, err := tiered.GetFeeByType(ctx, &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: optionsTradablePair, Amount: 2, PurchasePrice: tc.price})
			require.NoErrorf(t, err, "GetFeeByType must not error for a %s account at a price of %v", tc.name, tc.price)
			assert.InDeltaf(t, tc.exp, fee, 1e-9, "GetFeeByType should cap a %s account's option fee at its tier's share of the price %v", tc.name, tc.price)
		})
	}
	noTier := restReplyTestInstance(t, map[string]string{
		"/v5/account/fee-rate": optionFeeRate,
		"/v5/market/tickers":   optionTicker,
		"/v5/user/query-api":   `{"retCode":10003,"retMsg":"API key is invalid.","result":{},"retExtInfo":{},"time":1760000000000}`,
	})
	noTier.SkipAuthCheck = false
	require.NoError(t, noTier.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{optionsTradablePair}, false), "StorePairs must not error")
	_, err = noTier.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: optionsTradablePair, Amount: 1, PurchasePrice: 30})
	assert.ErrorIs(t, err, errAPIResponse, "GetFeeByType should report an account tier Bybit refuses")
	// A fee below every tier's cap does not depend on the tier, so a tier Bybit refuses does not stop its estimate
	uncapped, err := noTier.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: optionsTradablePair, Amount: 2, PurchasePrice: 30000})
	require.NoError(t, err, "GetFeeByType must not need the account's tier for a fee below every tier's cap")
	assert.InDelta(t, 0.0003*82551.02154501*2, uncapped, 1e-9, "GetFeeByType should charge the fee rate on the index price below every tier's cap")
	t.Run("a dated USDC margined contract", func(t *testing.T) {
		t.Parallel()
		dated := marketReplyInstance(t, map[string]string{"/v5/account/fee-rate?category=linear&symbol=BTC-26DEC25": `{"retCode":0,"retMsg":"OK","result":{"list":[{"symbol":"BTC-26DEC25","takerFeeRate":"0.00055","makerFeeRate":"0.0002"}]},"retExtInfo":{},"time":1760000000000}`})
		dated.SkipAuthCheck = false
		contract := currency.NewPair(currency.BTC, currency.NewCode("26DEC25"))
		require.NoError(t, dated.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, currency.Pairs{contract}, false), "StorePairs must not error")
		fee, err := dated.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: contract, Amount: 2, PurchasePrice: 30000})
		require.NoError(t, err, "GetFeeByType must not error for a dated contract")
		assert.InDelta(t, 0.00055*2*30000, fee, 1e-9, "GetFeeByType should apply the contract's fee rate")
	})
	t.Run("option without a request format", func(t *testing.T) {
		t.Parallel()
		noOptionFormat := noRequestFormatTestInstance(t, asset.Options)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, noOptionFormat, mockTests)
		noOptionFormat.SkipAuthCheck = false
		_, err := noOptionFormat.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: optionsTradablePair, Amount: 1, PurchasePrice: 30})
		if !noOptionFormat.HTTPRecording {
			assert.ErrorIs(t, err, currency.ErrPairFormatIsNil, "GetFeeByType should not request the ticker of an option whose symbol it cannot write")
		}
	})
}

func TestOptionFeeCap(t *testing.T) {
	t.Parallel()
	for vipLevel, exp := range map[string]float64{
		"No VIP": 0.07, "VIP-1": 0.07, "VIP-5": 0.07, "VIP-Supreme": 0.07, "PRO-1": 0.07, "": 0.07,
		"PRO-2": 0.06, "PRO-3": 0.06, "PRO-4": 0.06,
		"PRO-5": 0.04, "PRO-6": 0.04,
	} {
		// The level is quoted, as one is empty
		t.Run(fmt.Sprintf("%q", vipLevel), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, optionFeeCap(vipLevel), "optionFeeCap should return Bybit's option fee cap for %q", vipLevel)
		})
	}
}

func TestGetOfflineTradeFee(t *testing.T) {
	t.Parallel()
	// The worst case is a fee of 1% of the trade's value
	assert.Equal(t, 125.0, getOfflineTradeFee(25000, 0.5), "getOfflineTradeFee should charge a hundredth of the trade's value")
	assert.Zero(t, getOfflineTradeFee(25000, 0), "getOfflineTradeFee should charge nothing for a trade of nothing")
}

func TestFeeAsset(t *testing.T) { //nolint:tparallel // The cases share ex, whose pairs change after them, so they run in order
	t.Parallel()
	ex := testInstance(t)
	// The cases share ex, whose pairs are changed after them, and feeAsset is called again after them, so they run in
	// order
	for _, tc := range []struct {
		pair     currency.Pair
		disabled []asset.Item
		exp      asset.Item
	}{
		// Spot lists BTC_USDT before USDT margined futures do
		{pair: currency.NewBTCUSDT(), exp: asset.Spot},
		{pair: currency.NewPairWithDelimiter("BTC", "USDT-25DEC26", "_"), exp: asset.USDTMarginedFutures},
		{pair: currency.NewPair(currency.BTC, currency.PERP), exp: asset.USDCMarginedFutures},
		{pair: currency.NewPair(currency.ADA, currency.USD), exp: asset.CoinMarginedFutures},
		{pair: currency.NewPairWithDelimiter("BTC", "13MAR26-48000-C-USDT", "-"), exp: asset.Options},
		{pair: currency.NewBTCUSDT(), disabled: []asset.Item{asset.Spot}, exp: asset.USDTMarginedFutures},
		{pair: currency.NewBTCUSDT(), disabled: []asset.Item{asset.Spot, asset.USDTMarginedFutures}, exp: asset.Spot},
	} {
		name := tc.pair.String()
		if len(tc.disabled) > 0 {
			name += fmt.Sprintf(" with %s disabled", tc.disabled)
		}
		t.Run(name, func(t *testing.T) {
			for _, item := range tc.disabled {
				require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(item, false), "SetAssetEnabled must not error for %s", item)
				t.Cleanup(func() {
					assert.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(item, true), "SetAssetEnabled should not error for %s", item)
				})
			}
			a, err := ex.feeAsset(tc.pair)
			require.NoErrorf(t, err, "feeAsset must not error for %s", tc.pair)
			assert.Equalf(t, tc.exp, a, "feeAsset should return the first enabled asset that lists %s, or the first that lists it when none is enabled", tc.pair)
		})
	}
	for _, pair := range []currency.Pair{currency.NewPair(currency.XRP, currency.JPY), currency.NewPair(currency.USDT, currency.BTC)} {
		_, err := ex.feeAsset(pair)
		assert.ErrorIsf(t, err, currency.ErrPairNotFound, "feeAsset should reject %s, which no asset lists", pair)
	}

	// An asset without pairs is passed over
	ex.CurrencyPairs.Delete(asset.Spot)
	a, err := ex.feeAsset(currency.NewBTCUSDT())
	require.NoError(t, err, "feeAsset must not error without spot pairs")
	assert.Equal(t, asset.USDTMarginedFutures, a, "feeAsset should return the next asset that lists the pair")
}

func TestValidateAPICredentials(t *testing.T) {
	t.Parallel()
	err := e.ValidateAPICredentials(t.Context(), asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "ValidateAPICredentials must reject an asset Bybit does not trade")
	ex := testInstance(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	// Credentials are valid when they can read the unified account's balances
	assert.NoError(t, ex.ValidateAPICredentials(t.Context(), asset.Spot), "ValidateAPICredentials should not error for valid credentials")
}

// candlePageTestCases holds a pair of each asset with candles and its first two hourly candles of 1 October 2026, which
// candlePageTestInstance requests one to a page
var candlePageTestCases = []struct {
	asset   asset.Item
	pair    currency.Pair
	candles []kline.Candle
}{
	{
		asset: asset.Spot,
		pair:  currency.NewBTCUSDT(),
		candles: []kline.Candle{
			{Time: time.UnixMilli(1790812800000), Open: 83616.2, High: 83656.8, Low: 83415.9, Close: 83509.1, Volume: 245.654482, QuoteVolume: 20513410.67309914},
			{Time: time.UnixMilli(1790816400000), Open: 83509.1, High: 83691, Low: 83471.8, Close: 83514.3, Volume: 268.805241, QuoteVolume: 22464396.7397634},
		},
	},
	{
		asset: asset.USDTMarginedFutures,
		pair:  currency.NewBTCUSDT(),
		candles: []kline.Candle{
			{Time: time.UnixMilli(1790812800000), Open: 83573.8, High: 83617.4, Low: 83374, Close: 83468.7, Volume: 976.028, QuoteVolume: 81466096.8998},
			{Time: time.UnixMilli(1790816400000), Open: 83468.7, High: 83656.1, Low: 83438.7, Close: 83469.7, Volume: 786.118, QuoteVolume: 65671255.4582},
		},
	},
	{
		asset: asset.USDCMarginedFutures,
		pair:  currency.NewPair(currency.BTC, currency.PERP),
		candles: []kline.Candle{
			{Time: time.UnixMilli(1790812800000), Open: 83527.5, High: 83568, Low: 83331.4, Close: 83419.2, Volume: 5.128, QuoteVolume: 427795.4665},
			{Time: time.UnixMilli(1790816400000), Open: 83419.2, High: 83604, Low: 83376.9, Close: 83425.1, Volume: 11.281, QuoteVolume: 941566.5783},
		},
	},
	{
		// An inverse candle's volume counts USD contracts and its turnover the base currency
		asset: asset.CoinMarginedFutures,
		pair:  currency.NewBTCUSD(),
		candles: []kline.Candle{
			{Time: time.UnixMilli(1790812800000), Open: 83523, High: 83568.2, Low: 83324.4, Close: 83425.2, Volume: 25.57477885, QuoteVolume: 2133426},
			{Time: time.UnixMilli(1790816400000), Open: 83425.2, High: 83600, Low: 83385.9, Close: 83413.8, Volume: 26.895959, QuoteVolume: 2245520},
		},
	},
}

// candlePageTestInstance returns an exchange of its own that requests one hourly candle at a time
func candlePageTestInstance(t *testing.T) *Exchange {
	t.Helper()
	ex := testInstance(t)
	ex.Features.Enabled.Kline.Intervals = kline.DeployExchangeIntervals(kline.IntervalCapacity{Interval: kline.OneHour, Capacity: 1})
	return ex
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	ensureTradablePairs(t)
	_, err := e.GetHistoricCandles(t.Context(), optionsTradablePair, asset.Options, kline.OneHour, time.Now().Add(-time.Hour*3), time.Now())
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricCandles must reject options, which have no candles")

	start, end := time.UnixMilli(1692748800000), time.UnixMilli(1693094400000)
	for _, tc := range []struct {
		asset    asset.Item
		pair     currency.Pair
		interval kline.Interval
		end      time.Time
		exp      *kline.Item
	}{
		{
			asset:    asset.Spot,
			pair:     spotTradablePair,
			interval: kline.OneDay,
			end:      end,
			exp: &kline.Item{
				Exchange: e.Name, Pair: currency.NewBTCUSDT(), Asset: asset.Spot, Interval: kline.OneDay,
				Candles: []kline.Candle{
					{Time: time.UnixMilli(1692748800000), Open: 26055.96, High: 26828.97, Low: 25815.02, Close: 26434.1, Volume: 9231.841678, QuoteVolume: 242606836.35109652},
					{Time: time.UnixMilli(1692835200000), Open: 26434.1, High: 26581.96, Low: 25861.66, Close: 26179.04, Volume: 5670.414738, QuoteVolume: 148770066.12487193},
					{Time: time.UnixMilli(1692921600000), Open: 26179.04, High: 26308, Low: 25780.01, Close: 26057.97, Volume: 7330.623157, QuoteVolume: 190802348.69902463},
					{Time: time.UnixMilli(1693008000000), Open: 26057.97, High: 26125, Low: 25986.86, Close: 26022.55, Volume: 1510.386762, QuoteVolume: 39329818.11324434},
				},
			},
		},
		{
			asset:    asset.USDTMarginedFutures,
			pair:     usdtMarginedTradablePair,
			interval: kline.OneDay,
			end:      end,
			exp: &kline.Item{
				Exchange: e.Name, Pair: currency.NewPairWithDelimiter("10000LADYS", "USDT", ""), Asset: asset.USDTMarginedFutures, Interval: kline.OneDay,
				Candles: []kline.Candle{
					{Time: time.UnixMilli(1692748800000), Open: 0.000252, High: 0.000274, Low: 0.0002485, Close: 0.0002675, Volume: 36510318200, QuoteVolume: 9621294.59825},
					{Time: time.UnixMilli(1692835200000), Open: 0.0002675, High: 0.000293, Low: 0.00026, Close: 0.0002875, Volume: 26041256900, QuoteVolume: 7131049.82345},
					{Time: time.UnixMilli(1692921600000), Open: 0.0002875, High: 0.000296, Low: 0.000272, Close: 0.0002805, Volume: 53354780600, QuoteVolume: 15188058.6729},
					{Time: time.UnixMilli(1693008000000), Open: 0.0002805, High: 0.00048, Low: 0.0002765, Close: 0.0003745, Volume: 302432632700, QuoteVolume: 114487750.11205},
				},
			},
		},
		{
			asset:    asset.USDCMarginedFutures,
			pair:     usdcMarginedTradablePair,
			interval: kline.OneDay,
			end:      end,
			exp: &kline.Item{
				Exchange: e.Name, Pair: currency.NewPairWithDelimiter("ETH", "PERP", ""), Asset: asset.USDCMarginedFutures, Interval: kline.OneDay,
				Candles: []kline.Candle{
					{Time: time.UnixMilli(1692748800000), Open: 1631.73, High: 1699.01, Low: 1627.54, Close: 1677.14, Volume: 8257.9, QuoteVolume: 13750594.9205},
					{Time: time.UnixMilli(1692835200000), Open: 1677.14, High: 1680.85, Low: 1633.17, Close: 1659.07, Volume: 4584.65, QuoteVolume: 7591676.2446},
					{Time: time.UnixMilli(1692921600000), Open: 1659.07, High: 1674.61, Low: 1632.87, Close: 1651.39, Volume: 4797.14, QuoteVolume: 7921436.5451},
					{Time: time.UnixMilli(1693008000000), Open: 1651.39, High: 1653.21, Low: 1641.98, Close: 1644.77, Volume: 720.1, QuoteVolume: 1186107.9245},
				},
			},
		},
		{
			// An inverse candle's volume counts USD contracts and its turnover the base currency
			asset:    asset.CoinMarginedFutures,
			pair:     inverseTradablePair,
			interval: kline.OneHour,
			end:      time.UnixMilli(1692759600000),
			exp: &kline.Item{
				Exchange: e.Name, Pair: currency.NewPairWithDelimiter("ADA", "USD", ""), Asset: asset.CoinMarginedFutures, Interval: kline.OneHour,
				Candles: []kline.Candle{
					{Time: time.UnixMilli(1692748800000), Open: 0.2578, High: 0.2593, Low: 0.2578, Close: 0.2583, Volume: 180681.48601755, QuoteVolume: 46763},
					{Time: time.UnixMilli(1692752400000), Open: 0.2583, High: 0.26, Low: 0.2581, Close: 0.2594, Volume: 245056.69708332, QuoteVolume: 63462},
					{Time: time.UnixMilli(1692756000000), Open: 0.2594, High: 0.26, Low: 0.2586, Close: 0.2586, Volume: 70399.64984162, QuoteVolume: 18254},
				},
			},
		},
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				liveEnd := time.Now().Truncate(tc.interval.Duration())
				candles, err := e.GetHistoricCandles(t.Context(), tc.pair, tc.asset, tc.interval, liveEnd.Add(-tc.interval.Duration()*3), liveEnd)
				require.NoError(t, err, "GetHistoricCandles must not error")
				assert.Len(t, candles.Candles, 3, "GetHistoricCandles should return a candle per interval")
				return
			}
			candles, err := e.GetHistoricCandles(t.Context(), tc.pair, tc.asset, tc.interval, start, tc.end)
			require.NoError(t, err, "GetHistoricCandles must not error")
			if e.HTTPRecording {
				return
			}
			assert.Equal(t, tc.exp, candles, "GetHistoricCandles should return the candles within the time range, oldest first")
		})
	}

	for _, tc := range candlePageTestCases {
		t.Run(tc.asset.String()+" full page", func(t *testing.T) {
			t.Parallel()
			ex := candlePageTestInstance(t)
			candles, err := ex.GetHistoricCandles(t.Context(), tc.pair, tc.asset, kline.OneHour, tc.candles[0].Time, tc.candles[1].Time)
			require.NoError(t, err, "GetHistoricCandles must not error")
			if ex.HTTPRecording {
				return
			}
			exp := &kline.Item{Exchange: ex.Name, Pair: tc.pair, Asset: tc.asset, Interval: kline.OneHour, Candles: tc.candles[:1]}
			assert.Equal(t, exp, candles, "GetHistoricCandles should return the first candle of a full page")
		})
	}

	// A USDC margined futures contract is asked for by its dashed symbol; Bybit lists none now, but still serves the
	// candles of the delivered BTC-26DEC25, which do not change
	t.Run("USDC margined futures contract", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		usdcFutures := currency.NewPair(currency.BTC, currency.NewCode("26DEC25"))
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, currency.Pairs{usdcFutures}, false), "StorePairs must not error for available pairs")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, currency.Pairs{usdcFutures}, true), "StorePairs must not error for enabled pairs")
		candles, err := ex.GetHistoricCandles(t.Context(), usdcFutures, asset.USDCMarginedFutures, kline.OneDay, time.UnixMilli(1766448000000), time.UnixMilli(1766707200000))
		require.NoError(t, err, "GetHistoricCandles must not error")
		if ex.HTTPRecording {
			return
		}
		exp := &kline.Item{
			Exchange: ex.Name, Pair: usdcFutures, Asset: asset.USDCMarginedFutures, Interval: kline.OneDay,
			Candles: []kline.Candle{
				{Time: time.UnixMilli(1766448000000), Open: 88500, High: 88898, Low: 86750, Close: 87416.5, Volume: 1.243, QuoteVolume: 109112.4735},
				{Time: time.UnixMilli(1766534400000), Open: 87416.5, High: 88000, Low: 86456, Close: 87750, Volume: 5.835, QuoteVolume: 509714.9335},
				{Time: time.UnixMilli(1766620800000), Open: 87750, High: 88571, Low: 86920, Close: 87245.5, Volume: 36.598, QuoteVolume: 3214955.859},
			},
		}
		assert.Equal(t, exp, candles, "GetHistoricCandles should return the contract's candles within the time range, oldest first")
	})

	// More candles than one request serves are refused before a request is made; GetHistoricCandlesExtended fetches them
	_, err = e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.OneMin, start, start.Add(24*time.Hour))
	require.ErrorIs(t, err, kline.ErrRequestExceedsExchangeLimits, "GetHistoricCandles must refuse more candles than one request serves")

	ex := marketReplyInstance(t, map[string]string{"/v5/market/kline?category=spot&end=1693094399999&interval=D&limit=1000&start=1692748800000&symbol=BTCUSDT": marketErrorReply})
	_, err = ex.GetHistoricCandles(t.Context(), currency.NewBTCUSDT(), asset.Spot, kline.OneDay, start, end)
	require.ErrorIs(t, err, errAPIResponse, "GetHistoricCandles must return the error of a refused request")

	t.Run("a period without candles", func(t *testing.T) {
		t.Parallel()
		ex := marketReplyInstance(t, map[string]string{"/v5/market/kline?category=spot&end=1693094399999&interval=D&limit=1000&start=1692748800000&symbol=BTCUSDT": noCandlesReply})
		_, err := ex.GetHistoricCandles(t.Context(), currency.NewBTCUSDT(), asset.Spot, kline.OneDay, start, end)
		assert.ErrorIs(t, err, kline.ErrNoTimeSeriesDataToConvert, "GetHistoricCandles should return an error when Bybit has no candles")
	})
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	ensureTradablePairs(t)
	_, err := e.GetHistoricCandlesExtended(t.Context(), optionsTradablePair, asset.Options, kline.FiveMin, time.Now().Add(-time.Hour), time.Now())
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricCandlesExtended must reject options, which have no candles")

	start, end := time.UnixMilli(1692889428738), time.UnixMilli(1693145028738)
	for _, tc := range []struct {
		asset    asset.Item
		pair     currency.Pair
		interval kline.Interval
		count    int
		exp      *kline.Item
	}{
		{
			// 4261 minutes take five requests; the fixtures hold the newest and oldest candle of each, the rest being padding
			asset:    asset.Spot,
			pair:     spotTradablePair,
			interval: kline.OneMin,
			count:    4261,
			exp: &kline.Item{
				Exchange: e.Name, Pair: currency.NewBTCUSDT(), Asset: asset.Spot, Interval: kline.OneMin,
				Candles: []kline.Candle{
					{Time: time.UnixMilli(1692889380000), Open: 26117.96, High: 26139.97, Low: 26117.96, Close: 26139.97, Volume: 9.783565, QuoteVolume: 255650.35615606},
					{Time: time.UnixMilli(1692949320000), Open: 26024.01, High: 26024.01, Low: 26017.44, Close: 26017.44, Volume: 0.569562, QuoteVolume: 14820.28897415},
					{Time: time.UnixMilli(1692949380000), Open: 26017.44, High: 26017.99, Low: 26010.19, Close: 26010.19, Volume: 2.176552, QuoteVolume: 56622.34355863},
					{Time: time.UnixMilli(1693009320000), Open: 26057.65, High: 26057.66, Low: 26057.65, Close: 26057.66, Volume: 0.002532, QuoteVolume: 65.97798786},
					{Time: time.UnixMilli(1693009380000), Open: 26057.66, High: 26062.64, Low: 26057.66, Close: 26062.64, Volume: 3.958518, QuoteVolume: 103156.08937572},
					{Time: time.UnixMilli(1693069320000), Open: 26037.85, High: 26037.85, Low: 26034.25, Close: 26034.25, Volume: 0.676922, QuoteVolume: 17624.51093096},
					{Time: time.UnixMilli(1693069380000), Open: 26034.25, High: 26034.25, Low: 26034, Close: 26034.01, Volume: 1.007656, QuoteVolume: 26233.37843275},
					{Time: time.UnixMilli(1693129320000), Open: 26056.09, High: 26056.1, Low: 26056.09, Close: 26056.09, Volume: 0.014182, QuoteVolume: 369.52756245},
					{Time: time.UnixMilli(1693129380000), Open: 26056.09, High: 26056.1, Low: 26056.09, Close: 26056.1, Volume: 0.044087, QuoteVolume: 1148.73522573},
					{Time: time.UnixMilli(1693144980000), Open: 26081.97, High: 26083.97, Low: 26081.96, Close: 26083.96, Volume: 0.87951, QuoteVolume: 22940.8606566},
				},
			},
		},
		{
			// An inverse candle's volume counts USD contracts and its turnover the base currency
			asset:    asset.CoinMarginedFutures,
			pair:     inverseTradablePair,
			interval: kline.OneHour,
			count:    72,
			exp: &kline.Item{
				Exchange: e.Name, Pair: currency.NewPairWithDelimiter("ADA", "USD", ""), Asset: asset.CoinMarginedFutures, Interval: kline.OneHour,
				Candles: []kline.Candle{
					{Time: time.UnixMilli(1692889200000), Open: 0.2628, High: 0.2635, Low: 0.2614, Close: 0.2617, Volume: 483242.19194522, QuoteVolume: 126770},
					{Time: time.UnixMilli(1693144800000), Open: 0.2625, High: 0.2651, Low: 0.2625, Close: 0.2646, Volume: 453092.36315104, QuoteVolume: 119853},
				},
			},
		},
		{
			asset:    asset.USDTMarginedFutures,
			pair:     usdtMarginedTradablePair,
			interval: kline.OneDay,
			count:    4,
			exp: &kline.Item{
				Exchange: e.Name, Pair: currency.NewPairWithDelimiter("10000LADYS", "USDT", ""), Asset: asset.USDTMarginedFutures, Interval: kline.OneDay,
				Candles: []kline.Candle{
					{Time: time.UnixMilli(1692835200000), Open: 0.0002675, High: 0.000293, Low: 0.00026, Close: 0.0002875, Volume: 26041256900, QuoteVolume: 7131049.82345},
					{Time: time.UnixMilli(1692921600000), Open: 0.0002875, High: 0.000296, Low: 0.000272, Close: 0.0002805, Volume: 53354780600, QuoteVolume: 15188058.6729},
					{Time: time.UnixMilli(1693008000000), Open: 0.0002805, High: 0.00048, Low: 0.0002765, Close: 0.0003745, Volume: 302432632700, QuoteVolume: 114487750.11205},
					{Time: time.UnixMilli(1693094400000), Open: 0.0003745, High: 0.0003885, Low: 0.0003015, Close: 0.0003155, Volume: 179703986200, QuoteVolume: 60495658.01195},
				},
			},
		},
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				liveEnd := time.Now().Truncate(tc.interval.Duration())
				candles, err := e.GetHistoricCandlesExtended(t.Context(), tc.pair, tc.asset, tc.interval, liveEnd.Add(-tc.interval.Duration()*3), liveEnd)
				require.NoError(t, err, "GetHistoricCandlesExtended must not error")
				assert.Len(t, candles.Candles, 3, "GetHistoricCandlesExtended should return a candle per interval")
				return
			}
			candles, err := e.GetHistoricCandlesExtended(t.Context(), tc.pair, tc.asset, tc.interval, start, end)
			require.NoError(t, err, "GetHistoricCandlesExtended must not error")
			if e.HTTPRecording {
				return
			}
			require.Len(t, candles.Candles, tc.count, "GetHistoricCandlesExtended must return a candle per interval")
			candles.Candles = slices.DeleteFunc(candles.Candles, func(c kline.Candle) bool { return c.Volume == 0 })
			assert.Equal(t, tc.exp, candles, "GetHistoricCandlesExtended should return the fetched candles within the time range, oldest first")
		})
	}

	// Each of the two requests fills its page
	for _, tc := range candlePageTestCases {
		t.Run(tc.asset.String()+" full pages", func(t *testing.T) {
			t.Parallel()
			ex := candlePageTestInstance(t)
			candles, err := ex.GetHistoricCandlesExtended(t.Context(), tc.pair, tc.asset, kline.OneHour, tc.candles[0].Time, tc.candles[1].Time.Add(time.Hour))
			require.NoError(t, err, "GetHistoricCandlesExtended must not error")
			if ex.HTTPRecording {
				return
			}
			exp := &kline.Item{Exchange: ex.Name, Pair: tc.pair, Asset: tc.asset, Interval: kline.OneHour, Candles: tc.candles}
			assert.Equal(t, exp, candles, "GetHistoricCandlesExtended should return the first candle of each full page")
		})
	}

	// A USDC margined futures contract is asked for by its dashed symbol; Bybit lists none now, but still serves the
	// candles of the delivered BTC-26DEC25, which do not change
	t.Run("USDC margined futures contract", func(t *testing.T) {
		t.Parallel()
		ex := testInstance(t)
		usdcFutures := currency.NewPair(currency.BTC, currency.NewCode("26DEC25"))
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, currency.Pairs{usdcFutures}, false), "StorePairs must not error for available pairs")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDCMarginedFutures, currency.Pairs{usdcFutures}, true), "StorePairs must not error for enabled pairs")
		candles, err := ex.GetHistoricCandlesExtended(t.Context(), usdcFutures, asset.USDCMarginedFutures, kline.OneDay, time.UnixMilli(1766448000000), time.UnixMilli(1766707200000))
		require.NoError(t, err, "GetHistoricCandlesExtended must not error")
		if ex.HTTPRecording {
			return
		}
		exp := &kline.Item{
			Exchange: ex.Name, Pair: usdcFutures, Asset: asset.USDCMarginedFutures, Interval: kline.OneDay,
			Candles: []kline.Candle{
				{Time: time.UnixMilli(1766448000000), Open: 88500, High: 88898, Low: 86750, Close: 87416.5, Volume: 1.243, QuoteVolume: 109112.4735},
				{Time: time.UnixMilli(1766534400000), Open: 87416.5, High: 88000, Low: 86456, Close: 87750, Volume: 5.835, QuoteVolume: 509714.9335},
				{Time: time.UnixMilli(1766620800000), Open: 87750, High: 88571, Low: 86920, Close: 87245.5, Volume: 36.598, QuoteVolume: 3214955.859},
			},
		}
		assert.Equal(t, exp, candles, "GetHistoricCandlesExtended should return the contract's candles within the time range, oldest first")
	})

	_, err = e.GetHistoricCandlesExtended(t.Context(), currency.NewPair(currency.NewCode("ZZZQ"), currency.USDT), asset.Spot, kline.OneDay, start, end)
	require.ErrorIs(t, err, currency.ErrPairNotEnabled, "GetHistoricCandlesExtended must refuse a pair that is not enabled")

	ex := marketReplyInstance(t, map[string]string{"/v5/market/kline?category=spot&end=1693094399999&interval=D&limit=1000&start=1692748800000&symbol=BTCUSDT": marketErrorReply})
	_, err = ex.GetHistoricCandlesExtended(t.Context(), currency.NewBTCUSDT(), asset.Spot, kline.OneDay, time.UnixMilli(1692748800000), time.UnixMilli(1693094400000))
	require.ErrorIs(t, err, errAPIResponse, "GetHistoricCandlesExtended must return the error of a refused request")

	t.Run("a period without candles", func(t *testing.T) {
		t.Parallel()
		ex := marketReplyInstance(t, map[string]string{"/v5/market/kline?category=spot&end=1693094399999&interval=D&limit=1000&start=1692748800000&symbol=BTCUSDT": noCandlesReply})
		_, err := ex.GetHistoricCandlesExtended(t.Context(), currency.NewBTCUSDT(), asset.Spot, kline.OneDay, time.UnixMilli(1692748800000), time.UnixMilli(1693094400000))
		assert.ErrorIs(t, err, kline.ErrNoTimeSeriesDataToConvert, "GetHistoricCandlesExtended should return an error when Bybit has no candles")
	})
}

func TestKlineCandles(t *testing.T) {
	t.Parallel()
	assert.Empty(t, klineCandles(nil, asset.Spot), "klineCandles should return no candles for none")
	// Bybit's BTCUSDT spot and BTCUSD inverse candles of the first hour of 1 October 2026
	for _, tc := range []struct {
		asset asset.Item
		item  KlineItem
		exp   kline.Candle
	}{
		{
			asset: asset.Spot,
			item:  KlineItem{StartTime: types.Time(time.UnixMilli(1790812800000)), OpenPrice: 83616.2, HighPrice: 83656.8, LowPrice: 83415.9, ClosePrice: 83509.1, Volume: 245.654482, Turnover: 20513410.67309914},
			exp:   kline.Candle{Time: time.UnixMilli(1790812800000), Open: 83616.2, High: 83656.8, Low: 83415.9, Close: 83509.1, Volume: 245.654482, QuoteVolume: 20513410.67309914},
		},
		{
			// An inverse candle's volume counts USD contracts and its turnover the base currency
			asset: asset.CoinMarginedFutures,
			item:  KlineItem{StartTime: types.Time(time.UnixMilli(1790812800000)), OpenPrice: 83523, HighPrice: 83568.2, LowPrice: 83324.4, ClosePrice: 83425.2, Volume: 2133426, Turnover: 25.57477885},
			exp:   kline.Candle{Time: time.UnixMilli(1790812800000), Open: 83523, High: 83568.2, Low: 83324.4, Close: 83425.2, Volume: 25.57477885, QuoteVolume: 2133426},
		},
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, []kline.Candle{tc.exp}, klineCandles([]KlineItem{tc.item}, tc.asset), "klineCandles should convert a %s candle", tc.asset)
		})
	}
	items := []KlineItem{
		{StartTime: types.Time(time.UnixMilli(1790812800000)), OpenPrice: 83616.2, HighPrice: 83656.8, LowPrice: 83415.9, ClosePrice: 83509.1, Volume: 245.654482, Turnover: 20513410.67309914},
		{StartTime: types.Time(time.UnixMilli(1790816400000)), OpenPrice: 83509.1, HighPrice: 83620, LowPrice: 83480.5, ClosePrice: 83601.7, Volume: 198.36, Turnover: 16571326.5},
	}
	exp := []kline.Candle{
		{Time: time.UnixMilli(1790812800000), Open: 83616.2, High: 83656.8, Low: 83415.9, Close: 83509.1, Volume: 245.654482, QuoteVolume: 20513410.67309914},
		{Time: time.UnixMilli(1790816400000), Open: 83509.1, High: 83620, Low: 83480.5, Close: 83601.7, Volume: 198.36, QuoteVolume: 16571326.5},
	}
	assert.Equal(t, exp, klineCandles(items, asset.Spot), "klineCandles should convert every candle, in turn")
}

func TestGetServerTime(t *testing.T) {
	t.Parallel()
	_, err := marketReplyInstance(t, map[string]string{"/v5/market/time?": marketErrorReply}).GetServerTime(t.Context(), asset.Empty)
	require.ErrorIs(t, err, errAPIResponse, "GetServerTime must return the error of a refused request")

	serverTime, err := e.GetServerTime(t.Context(), asset.Empty)
	require.NoError(t, err, "GetServerTime must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, time.Unix(0, 1796948954132900692), serverTime, "GetServerTime should return the server time to the nanosecond")
		return
	}
	assert.WithinDuration(t, time.Now(), serverTime, time.Minute, "GetServerTime should return the current time")
}

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	err := e.UpdateOrderExecutionLimits(t.Context(), asset.Futures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateOrderExecutionLimits must reject an asset Bybit does not trade")

	for _, tc := range []struct {
		name    string
		asset   asset.Item
		replies map[string]string
		errText string
	}{
		{name: "instruments refused", asset: asset.Spot, replies: map[string]string{"/v5/market/instruments-info?category=spot&limit=1000": marketErrorReply}},
		{name: "option base coins refused", asset: asset.Options, replies: map[string]string{"/v5/market/option-base-coins?underlyingType=0": marketErrorReply}},
		{
			name: "option instruments refused", asset: asset.Options, errText: " - BTC",
			replies: map[string]string{"/v5/market/option-base-coins?underlyingType=0": btcOptionBaseCoinsReply, "/v5/market/instruments-info?baseCoin=BTC&category=option&limit=1000&status=Trading": marketErrorReply},
		},
		{
			name: "option instruments of a later base coin refused", asset: asset.Options, errText: " - ETH",
			replies: map[string]string{
				"/v5/market/option-base-coins?underlyingType=0":                                      btcETHOptionBaseCoinsReply,
				"/v5/market/instruments-info?baseCoin=BTC&category=option&limit=1000&status=Trading": instrumentsPage("option", "", tradingInstrument("BTC-14MAR26-95000-C", "BTC", "USDC", "5")),
				"/v5/market/instruments-info?baseCoin=ETH&category=option&limit=1000&status=Trading": marketErrorReply,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := marketReplyInstance(t, tc.replies).UpdateOrderExecutionLimits(t.Context(), tc.asset)
			assert.ErrorIs(t, err, errAPIResponse, "UpdateOrderExecutionLimits should return the error of a refused request")
			if tc.errText != "" {
				assert.ErrorContains(t, err, tc.errText, "UpdateOrderExecutionLimits should name the base coin whose instruments were refused")
			}
		})
	}

	// Bybit checks a spot order against maxLimitOrderQty or maxMarketOrderQty and minOrderAmt, not the deprecated
	// minOrderQty, maxOrderQty and maxOrderAmt, which its instruments set to the same values; each field of this BTCUSDT
	// instrument differs, so a limit read from the wrong field shows
	t.Run("spot order size fields", func(t *testing.T) {
		t.Parallel()
		ex := marketReplyInstance(t, map[string]string{"/v5/market/instruments-info?category=spot&limit=1000": `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[{"symbolId":9,"symbol":"BTCUSDT","baseCoin":"BTC","quoteCoin":"USDT","innovation":"0","status":"Trading","marginTrading":"utaOnly","stTag":"0","lotSizeFilter":{"basePrecision":"0.000001","quotePrecision":"0.0000001","minOrderQty":"0.00002","maxOrderQty":"250","minOrderAmt":"5","maxOrderAmt":"8000000","maxLimitOrderQty":"230","maxMarketOrderQty":"120","postOnlyMaxLimitOrderSize":"1150"},"priceFilter":{"tickSize":"0.1"},"riskParameters":{"priceLimitRatioX":"0.005","priceLimitRatioY":"0.01"},"symbolType":"","xstockMultiplier":"1"}]},"retExtInfo":{},"time":1791897732915}`})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, false), "StorePairs must not error")
		require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error")
		l, err := ex.GetOrderExecutionLimits(asset.Spot, currency.NewBTCUSDT())
		require.NoError(t, err, "GetOrderExecutionLimits must not error")
		l.UpdatedAt = time.Time{}
		exp := limits.MinMaxLevel{Key: key.NewExchangeAssetPair(ex.Name, asset.Spot, currency.NewBTCUSDT()), PriceStepIncrementSize: 0.1, PriceDivisor: 1, MultiplierDecimal: 1, MaximumBaseAmount: 230, MarketMaxQty: 120, MinimumQuoteAmount: 5, AmountStepIncrementSize: 0.000001, QuoteStepIncrementSize: 0.0000001}
		assert.Equal(t, exp, l, "UpdateOrderExecutionLimits should load the limits Bybit checks spot orders against")
		// The limits hold a market order to maxMarketOrderQty and a limit order to maxLimitOrderQty
		assert.ErrorIs(t, l.Validate(80000, 150, order.Market), limits.ErrMarketAmountExceedsMax, "Validate should refuse a market order above maxMarketOrderQty")
		assert.NoError(t, l.Validate(80000, 150, order.Limit), "Validate should accept a limit order within maxLimitOrderQty")
		assert.ErrorIs(t, l.Validate(80000, 240, order.Limit), limits.ErrAmountExceedsMax, "Validate should refuse a limit order above maxLimitOrderQty")
	})

	// Of Bybit's BTCUSDT and ETHUSDT spot instruments, only the pair the exchange lists gets limits; a delivery time,
	// which spot instruments do not have, is ignored
	for _, tc := range []struct {
		name  string
		reply string
	}{
		{name: "instrument of an unlisted pair", reply: `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[{"symbolId":9,"symbol":"BTCUSDT","baseCoin":"BTC","quoteCoin":"USDT","innovation":"0","status":"Trading","marginTrading":"utaOnly","stTag":"0","lotSizeFilter":{"basePrecision":"0.000001","quotePrecision":"0.0000001","minOrderQty":"0.000001","maxOrderQty":"230","minOrderAmt":"5","maxOrderAmt":"8000000","maxLimitOrderQty":"230","maxMarketOrderQty":"120","postOnlyMaxLimitOrderSize":"1150"},"priceFilter":{"tickSize":"0.1"},"riskParameters":{"priceLimitRatioX":"0.005","priceLimitRatioY":"0.01"},"symbolType":"","xstockMultiplier":"1"},{"symbolId":10,"symbol":"ETHUSDT","baseCoin":"ETH","quoteCoin":"USDT","innovation":"0","status":"Trading","marginTrading":"utaOnly","stTag":"0","lotSizeFilter":{"basePrecision":"0.00001","quotePrecision":"0.0000001","minOrderQty":"0.00001","maxOrderQty":"8118","minOrderAmt":"5","maxOrderAmt":"7000000","maxLimitOrderQty":"8118","maxMarketOrderQty":"2706","postOnlyMaxLimitOrderSize":"40590"},"priceFilter":{"tickSize":"0.01"},"riskParameters":{"priceLimitRatioX":"0.005","priceLimitRatioY":"0.01"},"symbolType":"","xstockMultiplier":"1"}]},"retExtInfo":{},"time":1791897732915}`},
		{name: "spot instrument with a delivery time", reply: `{"retCode":0,"retMsg":"OK","result":{"category":"spot","list":[{"symbolId":9,"symbol":"BTCUSDT","baseCoin":"BTC","quoteCoin":"USDT","innovation":"0","status":"Trading","marginTrading":"utaOnly","stTag":"0","deliveryTime":"1798185600000","lotSizeFilter":{"basePrecision":"0.000001","quotePrecision":"0.0000001","minOrderQty":"0.000001","maxOrderQty":"230","minOrderAmt":"5","maxOrderAmt":"8000000","maxLimitOrderQty":"230","maxMarketOrderQty":"120","postOnlyMaxLimitOrderSize":"1150"},"priceFilter":{"tickSize":"0.1"},"riskParameters":{"priceLimitRatioX":"0.005","priceLimitRatioY":"0.01"},"symbolType":"","xstockMultiplier":"1"},{"symbolId":10,"symbol":"ETHUSDT","baseCoin":"ETH","quoteCoin":"USDT","innovation":"0","status":"Trading","marginTrading":"utaOnly","stTag":"0","lotSizeFilter":{"basePrecision":"0.00001","quotePrecision":"0.0000001","minOrderQty":"0.00001","maxOrderQty":"8118","minOrderAmt":"5","maxOrderAmt":"7000000","maxLimitOrderQty":"8118","maxMarketOrderQty":"2706","postOnlyMaxLimitOrderSize":"40590"},"priceFilter":{"tickSize":"0.01"},"riskParameters":{"priceLimitRatioX":"0.005","priceLimitRatioY":"0.01"},"symbolType":"","xstockMultiplier":"1"}]},"retExtInfo":{},"time":1791897732915}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := marketReplyInstance(t, map[string]string{"/v5/market/instruments-info?category=spot&limit=1000": tc.reply})
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, false), "StorePairs must not error")
			require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error")
			l, err := ex.GetOrderExecutionLimits(asset.Spot, currency.NewBTCUSDT())
			require.NoError(t, err, "GetOrderExecutionLimits must not error")
			l.UpdatedAt = time.Time{}
			exp := limits.MinMaxLevel{Key: key.NewExchangeAssetPair(ex.Name, asset.Spot, currency.NewBTCUSDT()), PriceStepIncrementSize: 0.1, PriceDivisor: 1, MultiplierDecimal: 1, MaximumBaseAmount: 230, MarketMaxQty: 120, MinimumQuoteAmount: 5, AmountStepIncrementSize: 0.000001, QuoteStepIncrementSize: 0.0000001}
			assert.Equal(t, exp, l, "UpdateOrderExecutionLimits should load the listed pair's limits")
			_, err = ex.GetOrderExecutionLimits(asset.Spot, currency.NewPair(currency.ETH, currency.USDT))
			assert.ErrorIs(t, err, limits.ErrOrderLimitNotFound, "UpdateOrderExecutionLimits should load no limits for a pair the exchange does not list")
		})
	}

	for _, tc := range instrumentListingEnds {
		t.Run(tc.asset.String()+" "+tc.name, func(t *testing.T) {
			t.Parallel()
			query := "category=" + tc.category + "&limit=1000"
			if tc.asset == asset.Options {
				query += "&status=Trading"
			}
			ex := newInstrumentPagingTestExchange(t, query, tc.pages)
			available := tc.pairs
			if !tc.otherQuotePair.IsEmpty() {
				available = slices.Concat(tc.pairs, currency.Pairs{tc.otherQuotePair})
			}
			require.NoError(t, ex.CurrencyPairs.StorePairs(tc.asset, available, false), "StorePairs must not error")
			stale := make([]limits.MinMaxLevel, len(tc.pairs))
			for i, p := range tc.pairs {
				stale[i] = limits.MinMaxLevel{Key: key.NewExchangeAssetPair(ex.Name, tc.asset, p), PriceStepIncrementSize: 1000}
			}
			require.NoError(t, limits.Load(stale), "Load must not error")
			require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), tc.asset), "UpdateOrderExecutionLimits must stop at the last page")
			for i, p := range tc.pairs {
				l, err := ex.GetOrderExecutionLimits(tc.asset, p)
				require.NoErrorf(t, err, "GetOrderExecutionLimits must not error for %s", p)
				l.UpdatedAt = time.Time{}
				exp := limits.MinMaxLevel{Key: key.NewExchangeAssetPair(ex.Name, tc.asset, p), PriceStepIncrementSize: tc.tickSizes[i], PriceDivisor: 1, MultiplierDecimal: 1}
				assert.Equalf(t, exp, l, "UpdateOrderExecutionLimits should replace the limits of %s", p)
			}
			if !tc.otherQuotePair.IsEmpty() {
				_, err := ex.GetOrderExecutionLimits(tc.asset, tc.otherQuotePair)
				assert.ErrorIs(t, err, limits.ErrOrderLimitNotFound, "UpdateOrderExecutionLimits should load no limits from an instrument of the other quote")
			}
		})
	}

	ctx := t.Context()
	if !mockTests {
		ex := tradablePairsTestInstance(t)
		for _, a := range ex.GetAssetTypes(false) {
			t.Run("live "+a.String(), func(t *testing.T) {
				t.Parallel()
				require.NoErrorf(t, ex.UpdateOrderExecutionLimits(ctx, a), "UpdateOrderExecutionLimits must not error for %s", a)
				pairs, err := ex.GetEnabledPairs(a)
				require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
				for _, p := range pairs {
					l, err := ex.GetOrderExecutionLimits(a, p)
					require.NoErrorf(t, err, "GetOrderExecutionLimits must not error for %s %s", a, p)
					minimum := l.MinimumBaseAmount
					if a == asset.Spot {
						// Bybit limits a spot order's value rather than its quantity
						minimum = l.MinimumQuoteAmount
					}
					assert.Positivef(t, minimum, "the minimum order size should be positive for %s %s", a, p)
					assert.Positivef(t, l.PriceDivisor, "PriceDivisor should be positive for %s %s", a, p)
					if a == asset.USDTMarginedFutures && !p.Quote.Equal(currency.USDT) {
						assert.NotZerof(t, l.Expiry, "Expiry should be set for the dated contract %s", p)
					}
				}
			})
		}
		return
	}

	for _, tc := range []struct {
		asset asset.Item
		pair  currency.Pair
		exp   limits.MinMaxLevel
	}{
		{
			// Spot amounts step by the base precision, and spot instruments have no price bounds
			asset: asset.Spot,
			pair:  currency.NewBTCUSDT(),
			exp:   limits.MinMaxLevel{PriceStepIncrementSize: 0.1, PriceDivisor: 1, MultiplierDecimal: 1, MaximumBaseAmount: 230, MarketMaxQty: 120, MinimumQuoteAmount: 5, AmountStepIncrementSize: 0.000001, QuoteStepIncrementSize: 0.0000001},
		},
		{
			// A symbol that prices 10000 coins as one has its prices divided by 10000. The perpetual contract is being
			// delisted, which Bybit settles at the index price averaged over the 30 minutes before its delivery time
			asset: asset.USDTMarginedFutures,
			pair:  currency.NewPair(currency.NewCode("10000LADYS"), currency.USDT),
			exp:   limits.MinMaxLevel{MinPrice: 0.0000001, MaxPrice: 0.1999998, PriceStepIncrementSize: 0.0000001, PriceDivisor: 10000, MultiplierDecimal: 1, MinimumBaseAmount: 100, MaximumBaseAmount: 67110000, MinimumQuoteAmount: 5, AmountStepIncrementSize: 100, MarketMaxQty: 6720000, Listed: time.UnixMilli(1683802102000), Delisting: time.UnixMilli(1735630200000), Delisted: time.UnixMilli(1735632000000)},
		},
		{
			asset: asset.USDTMarginedFutures,
			pair:  currency.NewPairWithDelimiter("BTC", "USDT-25DEC26", "_"),
			exp:   limits.MinMaxLevel{MinPrice: 0.1, MaxPrice: 1999999.8, PriceStepIncrementSize: 0.1, PriceDivisor: 1, MultiplierDecimal: 1, MinimumBaseAmount: 0.001, MaximumBaseAmount: 10, MinimumQuoteAmount: 5, AmountStepIncrementSize: 0.001, MarketMaxQty: 10, Listed: time.UnixMilli(1767945600000), Expiry: time.UnixMilli(1798185600000)},
		},
		{
			asset: asset.USDCMarginedFutures,
			pair:  currency.NewPair(currency.ETH, currency.PERP),
			exp:   limits.MinMaxLevel{MinPrice: 0.01, MaxPrice: 199999.98, PriceStepIncrementSize: 0.01, PriceDivisor: 1, MultiplierDecimal: 1, MinimumBaseAmount: 0.01, MaximumBaseAmount: 2500, MinimumQuoteAmount: 5, AmountStepIncrementSize: 0.01, MarketMaxQty: 500, Listed: time.UnixMilli(1659657600000)},
		},
		{
			asset: asset.CoinMarginedFutures,
			pair:  currency.NewPairWithDelimiter("BTC", "USDH26", "_"),
			exp:   limits.MinMaxLevel{MinPrice: 0.5, MaxPrice: 999999, PriceStepIncrementSize: 0.5, PriceDivisor: 1, MultiplierDecimal: 1, MinimumBaseAmount: 1, MaximumBaseAmount: 5000000, AmountStepIncrementSize: 1, MarketMaxQty: 1000000, Listed: time.UnixMilli(1757664000000), Expiry: time.UnixMilli(1774598400000)},
		},
		{
			asset: asset.Options,
			pair:  currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-"),
			exp:   limits.MinMaxLevel{MinPrice: 5, MaxPrice: 10000000, PriceStepIncrementSize: 5, PriceDivisor: 1, MultiplierDecimal: 1, MinimumBaseAmount: 0.01, MaximumBaseAmount: 500, AmountStepIncrementSize: 0.01, Listed: time.UnixMilli(1732348800000), Expiry: time.UnixMilli(1732608000000)},
		},
		{
			// From the second page of BTC options
			asset: asset.Options,
			pair:  currency.NewPairWithDelimiter("BTC", "26NOV24-90000-P", "-"),
			exp:   limits.MinMaxLevel{MinPrice: 5, MaxPrice: 10000000, PriceStepIncrementSize: 5, PriceDivisor: 1, MultiplierDecimal: 1, MinimumBaseAmount: 0.01, MaximumBaseAmount: 500, AmountStepIncrementSize: 0.01, Listed: time.UnixMilli(1732348800000), Expiry: time.UnixMilli(1732608000000)},
		},
	} {
		t.Run(tc.asset.String()+" "+tc.pair.String(), func(t *testing.T) {
			t.Parallel()
			ex := tradablePairsTestInstance(t)
			require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), tc.asset), "UpdateOrderExecutionLimits must not error")
			if ex.HTTPRecording {
				return
			}
			l, err := ex.GetOrderExecutionLimits(tc.asset, tc.pair)
			require.NoError(t, err, "GetOrderExecutionLimits must not error")
			tc.exp.Key = key.NewExchangeAssetPair(ex.Name, tc.asset, tc.pair)
			l.UpdatedAt = time.Time{}
			assert.Equal(t, tc.exp, l, "UpdateOrderExecutionLimits should load the instrument's limits")
		})
	}
}

func TestUpdateOrderExecutionLimitsFiltersNonTradingOptions(t *testing.T) {
	t.Parallel()

	tradingPair := currency.NewPairWithDelimiter("BTC", "14MAR26-95000-C", "-")
	settlingPair := currency.NewPairWithDelimiter("BTC", "14MAR26-90000-C", "-")
	closedPair := currency.NewPairWithDelimiter("BTC", "14MAR26-85000-C", "-")
	tradingInstrument := newOptionInstrumentInfo("BTC14MAR26-95000-C", tradingStatus)
	settlingInstrument := newOptionInstrumentInfo("BTC14MAR26-90000-C", "Settling")
	closedInstrument := newOptionInstrumentInfo("BTC14MAR26-85000-C", "Closed")

	var queries []url.Values
	ex := newInstrumentInfoTestExchange(t, "BybitOptionsUpdateLimitsTest", cOption, map[string][]InstrumentInfo{
		"BTC": {tradingInstrument, settlingInstrument, closedInstrument},
	}, &queries)

	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{tradingPair}, false), "StorePairs must not error for available option pairs")
	require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Options), "UpdateOrderExecutionLimits must not error")

	loadedLimit, err := ex.GetOrderExecutionLimits(asset.Options, tradingPair)
	require.NoError(t, err, "GetOrderExecutionLimits must not error for a trading option pair")
	require.True(t, loadedLimit.Key.Pair().Equal(tradingPair), "Loaded limit pair must match the trading option pair")
	assert.Equal(t, tradingInstrument.LotSizeFilter.MinOrderQuantity.Float64(), loadedLimit.MinimumBaseAmount, "MinimumBaseAmount should match the trading option instrument")

	_, err = ex.GetOrderExecutionLimits(asset.Options, settlingPair)
	require.ErrorIs(t, err, limits.ErrOrderLimitNotFound, "GetOrderExecutionLimits must error for a settling option pair")

	_, err = ex.GetOrderExecutionLimits(asset.Options, closedPair)
	require.ErrorIs(t, err, limits.ErrOrderLimitNotFound, "GetOrderExecutionLimits must error for a closed option pair")

	assertOptionsInstrumentQueries(t, queries, "UpdateOrderExecutionLimits", "BTC")
}

func TestUpdateOrderExecutionLimitsLeavesNonOptionsStatusHandlingUnchanged(t *testing.T) {
	t.Parallel()

	spotPair := currency.NewPairWithDelimiter("BTC", "USDT", "_")
	closedInstrument := newOptionInstrumentInfo("BTCUSDT", "Closed")

	var queries []url.Values
	ex := newInstrumentInfoTestExchange(t, "BybitSpotUpdateLimitsTest", cSpot, map[string][]InstrumentInfo{
		"": {closedInstrument},
	}, &queries)

	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{spotPair}, false), "StorePairs must not error for available spot pairs")
	require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error for spot pairs")

	loadedLimit, err := ex.GetOrderExecutionLimits(asset.Spot, spotPair)
	require.NoError(t, err, "GetOrderExecutionLimits must not error for a closed spot pair")
	assert.Equal(t, closedInstrument.LotSizeFilter.BasePrecision.Float64(), loadedLimit.AmountStepIncrementSize, "AmountStepIncrementSize should match the closed spot instrument")

	require.Len(t, queries, 1, "UpdateOrderExecutionLimits must query spot instruments once")
	assert.Equal(t, cSpot, queries[0].Get("category"), "UpdateOrderExecutionLimits should request the spot category")
	assert.Empty(t, queries[0].Get("status"), "UpdateOrderExecutionLimits should not filter non-options instrument status")
	assert.Equal(t, "1000", queries[0].Get("limit"), "UpdateOrderExecutionLimits should request the expected page size")
}

func TestCheckOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	p := currency.NewBTCUSDT()
	for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
		ex := new(Exchange)
		ex.Name = t.Name() + " " + a.String()
		require.NoError(t, limits.Load([]limits.MinMaxLevel{{Key: key.NewExchangeAssetPair(ex.Name, a, p), MinPrice: 0.1, MaximumBaseAmount: 1500, MarketMaxQty: 150}}), "Load must not error")
		for _, tc := range []struct {
			orderType order.Type
			maximum   float64
			amountErr error
			priceErr  error
		}{
			{orderType: order.Limit, maximum: 1500, amountErr: limits.ErrAmountExceedsMax, priceErr: limits.ErrPriceBelowMin},
			{orderType: order.StopLimit, maximum: 1500, amountErr: limits.ErrAmountExceedsMax, priceErr: limits.ErrPriceBelowMin},
			{orderType: order.TakeProfit, maximum: 1500, amountErr: limits.ErrAmountExceedsMax, priceErr: limits.ErrPriceBelowMin}, // Not a type Bybit takes
			{orderType: order.Market, maximum: 150, amountErr: limits.ErrMarketAmountExceedsMax},
			{orderType: order.Stop, maximum: 150, amountErr: limits.ErrMarketAmountExceedsMax},
			{orderType: order.StopMarket, maximum: 150, amountErr: limits.ErrMarketAmountExceedsMax},
		} {
			t.Run(a.String()+" "+tc.orderType.String(), func(t *testing.T) {
				t.Parallel()
				assert.NoError(t, ex.CheckOrderExecutionLimits(a, p, 80000, tc.maximum, tc.orderType), "CheckOrderExecutionLimits should accept an order of its type's maximum")
				assert.ErrorIs(t, ex.CheckOrderExecutionLimits(a, p, 80000, tc.maximum+0.1, tc.orderType), tc.amountErr, "CheckOrderExecutionLimits should refuse an order above its type's maximum")
				for _, price := range []float64{0, 0.01} {
					assert.ErrorIs(t, ex.CheckOrderExecutionLimits(a, p, price, tc.maximum, tc.orderType), tc.priceErr, "CheckOrderExecutionLimits should check the price unless the order is sent as a market order")
				}
			})
		}
	}
}

func TestSetLeverage(t *testing.T) {
	t.Parallel()
	err := e.SetLeverage(t.Context(), asset.Spot, currency.NewBTCUSDT(), margin.Multi, 5, order.UnknownSide)
	require.ErrorIs(t, err, asset.ErrNotSupported, "SetLeverage must reject spot, which has no leverage to set")
	err = e.SetLeverage(t.Context(), asset.USDTMarginedFutures, currency.NewBTCUSDT(), margin.Isolated, 5, order.CouldNotBuy)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "SetLeverage must reject a side that is not a position side")
	err = e.SetLeverage(t.Context(), asset.USDTMarginedFutures, currency.NewBTCUSDT(), margin.Isolated, 0, order.Buy)
	require.ErrorIs(t, err, errInvalidLeverage, "SetLeverage must reject leverage that is not positive")
	err = e.SetLeverage(t.Context(), asset.USDTMarginedFutures, currency.EMPTYPAIR, margin.Isolated, 5, order.Buy)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "SetLeverage must require a pair")
	t.Run("negative leverage", func(t *testing.T) {
		t.Parallel()
		refusing := newTransportTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "nothing should be sent", "%s %s was sent for a negative leverage", r.Method, r.URL.Path)
		})
		err := refusing.SetLeverage(t.Context(), asset.USDTMarginedFutures, currency.NewBTCUSDT(), margin.Isolated, -5, order.Buy)
		assert.ErrorIs(t, err, errInvalidLeverage, "SetLeverage should reject a negative leverage")
	})

	// Get Futures Leverage lists a hedge mode symbol's buy side under position index 1 and its sell side under 2, and
	// its side field carries no meaning, as in Bybit's example
	hedge := `{"category":"linear","list":[{"symbol":"MNTUSDT","leverage":"10","side":"Buy","positionIdx":2},{"symbol":"MNTUSDT","leverage":"12.5","side":"Sell","positionIdx":1},{"symbol":"BTCUSDT","leverage":"3","side":"Sell","positionIdx":2},{"symbol":"BTCUSDT","leverage":"4","side":"Buy","positionIdx":1}]}`
	oneWay := `{"category":"linear","list":[{"symbol":"MNTUSDT","leverage":"10","side":"","positionIdx":0}]}`
	// Bybit offers hedge mode on inverse futures as well as USDT perpetuals
	inverseHedge := `{"category":"inverse","list":[{"symbol":"BTCUSDH26","leverage":"7","side":"Sell","positionIdx":1},{"symbol":"BTCUSDH26","leverage":"9","side":"Buy","positionIdx":2}]}`
	mnt := currency.NewPair(currency.MNT, currency.USDT)
	for _, tc := range []struct {
		name         string
		asset        asset.Item
		pair         currency.Pair
		marginType   margin.Type
		side         order.Side
		leverage     string
		lookupStatus int
		setStatus    int
		exp          []string
	}{
		{name: "isolated long on a hedge mode symbol", asset: asset.USDTMarginedFutures, pair: mnt, marginType: margin.Isolated, side: order.Long, leverage: hedge, exp: []string{"GET /v5/position/symbol-info?category=linear&symbol=MNTUSDT", `POST /v5/position/set-leverage {"buyLeverage":"5","category":"linear","sellLeverage":"10","symbol":"MNTUSDT"}`}},
		{name: "isolated short on a hedge mode symbol", asset: asset.USDTMarginedFutures, pair: mnt, marginType: margin.Isolated, side: order.Short, leverage: hedge, exp: []string{"GET /v5/position/symbol-info?category=linear&symbol=MNTUSDT", `POST /v5/position/set-leverage {"buyLeverage":"12.5","category":"linear","sellLeverage":"5","symbol":"MNTUSDT"}`}},
		{name: "isolated buy on a hedge mode symbol", asset: asset.USDTMarginedFutures, pair: mnt, marginType: margin.Isolated, side: order.Buy, leverage: hedge, exp: []string{"GET /v5/position/symbol-info?category=linear&symbol=MNTUSDT", `POST /v5/position/set-leverage {"buyLeverage":"5","category":"linear","sellLeverage":"10","symbol":"MNTUSDT"}`}},
		{name: "isolated sell on a hedge mode symbol", asset: asset.USDTMarginedFutures, pair: mnt, marginType: margin.Isolated, side: order.Sell, leverage: hedge, exp: []string{"GET /v5/position/symbol-info?category=linear&symbol=MNTUSDT", `POST /v5/position/set-leverage {"buyLeverage":"12.5","category":"linear","sellLeverage":"5","symbol":"MNTUSDT"}`}},
		{name: "isolated sell on a hedge mode inverse futures symbol", asset: asset.CoinMarginedFutures, pair: currency.NewPair(currency.BTC, currency.NewCode("USDH26")), marginType: margin.Isolated, side: order.Sell, leverage: inverseHedge, exp: []string{"GET /v5/position/symbol-info?category=inverse&symbol=BTCUSDH26", `POST /v5/position/set-leverage {"buyLeverage":"7","category":"inverse","sellLeverage":"5","symbol":"BTCUSDH26"}`}},
		{name: "isolated long on a one-way mode symbol", asset: asset.USDTMarginedFutures, pair: mnt, marginType: margin.Isolated, side: order.Long, leverage: oneWay, exp: []string{"GET /v5/position/symbol-info?category=linear&symbol=MNTUSDT", `POST /v5/position/set-leverage {"buyLeverage":"5","category":"linear","sellLeverage":"5","symbol":"MNTUSDT"}`}},
		{name: "isolated without a side", asset: asset.USDTMarginedFutures, pair: mnt, marginType: margin.Isolated, side: order.UnknownSide, leverage: hedge, exp: []string{`POST /v5/position/set-leverage {"buyLeverage":"5","category":"linear","sellLeverage":"5","symbol":"MNTUSDT"}`}},
		{name: "cross margin long", asset: asset.USDTMarginedFutures, pair: mnt, marginType: margin.Multi, side: order.Long, leverage: hedge, exp: []string{`POST /v5/position/set-leverage {"buyLeverage":"5","category":"linear","sellLeverage":"5","symbol":"MNTUSDT"}`}},
		{name: "cross margin long when Bybit refuses the leverage", asset: asset.USDTMarginedFutures, pair: mnt, marginType: margin.Multi, side: order.Long, setStatus: 110013, exp: []string{`POST /v5/position/set-leverage {"buyLeverage":"5","category":"linear","sellLeverage":"5","symbol":"MNTUSDT"}`}},
		{name: "isolated long when Bybit refuses the leverage lookup", asset: asset.USDTMarginedFutures, pair: mnt, marginType: margin.Isolated, side: order.Long, lookupStatus: 10001, exp: []string{"GET /v5/position/symbol-info?category=linear&symbol=MNTUSDT"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sent []string
			ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err, "ReadAll should read the request body")
				request := r.Method + " " + r.URL.Path
				if r.URL.RawQuery != "" {
					request += "?" + r.URL.RawQuery
				}
				if len(body) > 0 {
					request += " " + string(body)
				}
				mu.Lock()
				sent = append(sent, request)
				mu.Unlock()
				switch {
				case r.URL.Path == "/v5/position/symbol-info" && tc.lookupStatus != 0:
					_, _ = fmt.Fprintf(w, `{"retCode":%d,"retMsg":"params error","result":{},"retExtInfo":{},"time":1791898186927}`, tc.lookupStatus)
				case r.URL.Path == "/v5/position/symbol-info":
					_, _ = fmt.Fprintf(w, `{"retCode":0,"retMsg":"OK","result":%s,"retExtInfo":{},"time":1791898186927}`, tc.leverage)
				case tc.setStatus != 0:
					_, _ = fmt.Fprintf(w, `{"retCode":%d,"retMsg":"cannot set leverage [500] gt maxLeverage [400] by risk limit","result":{},"retExtInfo":{},"time":1791898186927}`, tc.setStatus)
				default:
					_, _ = w.Write([]byte(`{"retCode":0,"retMsg":"OK","result":{},"retExtInfo":{},"time":1791898186927}`))
				}
			})
			require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
			err := ex.SetLeverage(t.Context(), tc.asset, tc.pair, tc.marginType, 5, tc.side)
			if tc.lookupStatus != 0 || tc.setStatus != 0 {
				assert.ErrorIs(t, err, errAPIResponse, "SetLeverage should return Bybit's refusal")
			} else {
				assert.NoError(t, err, "SetLeverage should not error")
			}
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, tc.exp, sent, "SetLeverage should send the expected requests")
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureWriteTestPairs(t)
	ctx := t.Context()
	// The cases share e and the leverage each leaves set, and SetLeverage is called again after them, so they run in order
	for _, tc := range []struct {
		asset      asset.Item
		pair       currency.Pair
		marginType margin.Type
		side       order.Side
	}{
		{asset: asset.USDTMarginedFutures, pair: usdtMarginedTradablePair, marginType: margin.Multi, side: order.Buy},
		{asset: asset.USDCMarginedFutures, pair: usdcMarginedTradablePair, marginType: margin.Multi, side: order.Buy},
		{asset: asset.USDTMarginedFutures, pair: usdtMarginedTradablePair, marginType: margin.Isolated, side: order.Short},
		{asset: asset.CoinMarginedFutures, pair: inverseTradablePair, marginType: margin.Isolated, side: order.Sell},
		{asset: asset.CoinMarginedFutures, pair: inverseTradablePair, marginType: margin.Isolated, side: order.UnknownSide},
	} {
		t.Run(fmt.Sprintf("%s %s %s", tc.asset, tc.marginType, tc.side), func(t *testing.T) {
			err := e.SetLeverage(ctx, tc.asset, tc.pair, tc.marginType, 5, tc.side)
			if (!mockTests || e.HTTPRecording) && err != nil {
				// Bybit refuses to set the leverage a symbol already has
				assert.ErrorContainsf(t, err, "code 110043", "SetLeverage should only be refused when %s %s already has the leverage", tc.asset, tc.pair)
				return
			}
			assert.NoErrorf(t, err, "SetLeverage should not error for %s %s %s", tc.asset, tc.marginType, tc.side)
		})
	}
	if mockTests && !e.HTTPRecording {
		// Bybit answers 110043 when the symbol already has the leverage
		err = e.SetLeverage(t.Context(), asset.USDTMarginedFutures, usdtMarginedTradablePair, margin.Multi, 10, order.Buy)
		assert.NoError(t, err, "SetLeverage should treat leverage the symbol already has as set")
		// Bybit names a dated USDC margined contract BTC-25DEC26, which the recorded request requires
		err = e.SetLeverage(t.Context(), asset.USDCMarginedFutures, currency.NewPairWithDelimiter("BTC", "25DEC26", "-"), margin.Multi, 5, order.Buy)
		assert.NoError(t, err, "SetLeverage should set a dated USDC margined contract's leverage by its Bybit symbol")
	}
}

func TestIsPerpetualFutureCurrency(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		asset asset.Item
		pair  currency.Pair
		exp   bool
	}{
		{asset: asset.Spot, pair: currency.NewBTCUSDT()},
		{asset: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-")},
		{asset: asset.CoinMarginedFutures, pair: currency.NewPair(currency.ADA, currency.USD), exp: true},
		{asset: asset.CoinMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "USDH26", "_")},
		{asset: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), exp: true},
		{asset: asset.USDTMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "USDT-25DEC26", "_")},
		{asset: asset.USDCMarginedFutures, pair: currency.NewPair(currency.ETH, currency.PERP), exp: true},
	} {
		t.Run(tc.asset.String()+" "+tc.pair.String(), func(t *testing.T) {
			t.Parallel()
			is, err := e.IsPerpetualFutureCurrency(tc.asset, tc.pair)
			require.NoErrorf(t, err, "IsPerpetualFutureCurrency must not error for %s %s", tc.asset, tc.pair)
			assert.Equalf(t, tc.exp, is, "IsPerpetualFutureCurrency should report whether %s %s is perpetual", tc.asset, tc.pair)
		})
	}
}

func TestGetFuturesContractDetails(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesContractDetails(t.Context(), asset.Spot)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesContractDetails must reject a spot asset")
	_, err = e.GetFuturesContractDetails(t.Context(), asset.Futures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetFuturesContractDetails must reject a futures asset Bybit does not trade")

	for _, tc := range []struct {
		asset asset.Item
		exp   []futures.Contract
	}{
		{
			// USDT and USDC margined futures share the linear instruments, which come in two pages
			asset: asset.USDTMarginedFutures,
			exp: []futures.Contract{
				{Exchange: e.Name, Name: currency.NewPairWithDelimiter("BTC", "USDT", "_"), Underlying: currency.NewBTCUSDT(), Asset: asset.USDTMarginedFutures, StartDate: time.UnixMilli(1584230400000), IsActive: true, Status: tradingStatus, Type: futures.Perpetual, SettlementType: futures.Linear, SettlementCurrency: currency.USDT, MarginCurrency: currency.USDT, Multiplier: 1, MaxLeverage: 150, FundingRateFloor: decimal.MustFromFloat(-0.00333), FundingRateCeiling: decimal.MustFromFloat(0.00333)},
				// A perpetual contract ends when Bybit delists it
				{Exchange: e.Name, Name: currency.NewPairWithDelimiter("10000LADYS", "USDT", "_"), Underlying: currency.NewPair(currency.NewCode("10000LADYS"), currency.USDT), Asset: asset.USDTMarginedFutures, StartDate: time.UnixMilli(1683802102000), EndDate: time.UnixMilli(1735632000000), IsActive: true, Status: tradingStatus, Type: futures.Perpetual, SettlementType: futures.Linear, SettlementCurrency: currency.USDT, MarginCurrency: currency.USDT, Multiplier: 1, MaxLeverage: 25, FundingRateFloor: decimal.MustFromFloat(-0.015), FundingRateCeiling: decimal.MustFromFloat(0.015)},
				// A dated contract pays no funding
				{Exchange: e.Name, Name: currency.NewPairWithDelimiter("BTC", "USDT-25DEC26", "_"), Underlying: currency.NewBTCUSDT(), Asset: asset.USDTMarginedFutures, StartDate: time.UnixMilli(1767945600000), EndDate: time.UnixMilli(1798185600000), IsActive: true, Status: tradingStatus, Type: futures.Yearly, SettlementType: futures.Linear, SettlementCurrency: currency.USDT, MarginCurrency: currency.USDT, Multiplier: 1, MaxLeverage: 50, FundingRateFloor: decimal.MustFromFloat(0), FundingRateCeiling: decimal.MustFromFloat(0)},
			},
		},
		{
			asset: asset.USDCMarginedFutures,
			exp: []futures.Contract{
				{Exchange: e.Name, Name: currency.NewPairWithDelimiter("BTC", "PERP", "-"), Underlying: currency.NewPair(currency.BTC, currency.USDC), Asset: asset.USDCMarginedFutures, StartDate: time.UnixMilli(1610604231000), IsActive: true, Status: tradingStatus, Type: futures.Perpetual, SettlementType: futures.Linear, SettlementCurrency: currency.USDC, MarginCurrency: currency.USDC, Multiplier: 1, MaxLeverage: 125, FundingRateFloor: decimal.MustFromFloat(-0.005), FundingRateCeiling: decimal.MustFromFloat(0.005)},
				{Exchange: e.Name, Name: currency.NewPairWithDelimiter("ETH", "PERP", "-"), Underlying: currency.NewPair(currency.ETH, currency.USDC), Asset: asset.USDCMarginedFutures, StartDate: time.UnixMilli(1659657600000), IsActive: true, Status: tradingStatus, Type: futures.Perpetual, SettlementType: futures.Linear, SettlementCurrency: currency.USDC, MarginCurrency: currency.USDC, Multiplier: 1, MaxLeverage: 66.67, FundingRateFloor: decimal.MustFromFloat(-0.005), FundingRateCeiling: decimal.MustFromFloat(0.005)},
			},
		},
		{
			// Inverse contracts settle in their base coin
			asset: asset.CoinMarginedFutures,
			exp: []futures.Contract{
				{Exchange: e.Name, Name: currency.NewPairWithDelimiter("ADA", "USD", "_"), Underlying: currency.NewPair(currency.ADA, currency.USD), Asset: asset.CoinMarginedFutures, StartDate: time.UnixMilli(1648080000000), IsActive: true, Status: tradingStatus, Type: futures.Perpetual, SettlementType: futures.Inverse, SettlementCurrency: currency.ADA, MarginCurrency: currency.ADA, Multiplier: 1, MaxLeverage: 50, FundingRateFloor: decimal.MustFromFloat(-0.01), FundingRateCeiling: decimal.MustFromFloat(0.01)},
				{Exchange: e.Name, Name: currency.NewPairWithDelimiter("BTC", "USD", "_"), Underlying: currency.NewBTCUSD(), Asset: asset.CoinMarginedFutures, StartDate: time.UnixMilli(1542211200000), IsActive: true, Status: tradingStatus, Type: futures.Perpetual, SettlementType: futures.Inverse, SettlementCurrency: currency.BTC, MarginCurrency: currency.BTC, Multiplier: 1, MaxLeverage: 100, FundingRateFloor: decimal.MustFromFloat(-0.005), FundingRateCeiling: decimal.MustFromFloat(0.005)},
				{Exchange: e.Name, Name: currency.NewPairWithDelimiter("BTC", "USDH26", "_"), Underlying: currency.NewBTCUSD(), Asset: asset.CoinMarginedFutures, StartDate: time.UnixMilli(1757664000000), EndDate: time.UnixMilli(1774598400000), IsActive: true, Status: tradingStatus, Type: futures.HalfYearly, SettlementType: futures.Inverse, SettlementCurrency: currency.BTC, MarginCurrency: currency.BTC, Multiplier: 1, MaxLeverage: 100, FundingRateFloor: decimal.MustFromFloat(0), FundingRateCeiling: decimal.MustFromFloat(0)},
			},
		},
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			contracts, err := e.GetFuturesContractDetails(t.Context(), tc.asset)
			require.NoError(t, err, "GetFuturesContractDetails must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, contracts, "GetFuturesContractDetails should return the asset's contracts")
				return
			}
			require.NotEmpty(t, contracts, "GetFuturesContractDetails must return contracts")
			for i := range contracts {
				assert.Equalf(t, tc.asset, contracts[i].Asset, "GetFuturesContractDetails should return %s contracts", tc.asset)
				assert.Equalf(t, 1.0, contracts[i].Multiplier, "GetFuturesContractDetails should report a multiplier of 1 for %s", contracts[i].Name)
			}
		})
	}

	ex := marketReplyInstance(t, nil)
	ps, err := ex.CurrencyPairs.Get(asset.USDTMarginedFutures)
	require.NoError(t, err, "Get must not error")
	ps.ConfigFormat = nil
	require.NoError(t, ex.CurrencyPairs.Store(asset.USDTMarginedFutures, ps), "Store must not error")
	_, err = ex.GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
	require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "GetFuturesContractDetails must report an asset without a pair format")

	const linearInstruments = "/v5/market/instruments-info?category=linear&limit=1000"
	for _, tc := range []struct {
		name  string
		reply string
		err   error
	}{
		{name: "instruments refused", reply: marketErrorReply, err: errAPIResponse},
		{name: "instrument without a symbol", reply: `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[{"symbol":"","contractType":"LinearPerpetual","status":"Trading","baseCoin":"","quoteCoin":"USDT","settleCoin":"USDT"}],"nextPageCursor":""},"retExtInfo":{},"time":1791897742730}`, err: currency.ErrCreatingPair},
		{
			// Bybit's dated contract with its delivery time left out
			name: "dated contract without a delivery time", err: errInvalidContractLength,
			reply: `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[{"symbol":"BTCUSDT-25DEC26","contractType":"LinearFutures","status":"Trading","baseCoin":"BTC","quoteCoin":"USDT","launchTime":"1767945600000","deliveryTime":"0","deliveryFeeRate":"0","priceScale":"2","leverageFilter":{"minLeverage":"1","maxLeverage":"50.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.10","maxPrice":"1999999.80","tickSize":"0.10"},"lotSizeFilter":{"maxOrderQty":"10.000","minOrderQty":"0.001","qtyStep":"0.001","postOnlyMaxOrderQty":"10.000","maxMktOrderQty":"10.000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":0,"settleCoin":"USDT","copyTrading":"none","upperFundingRate":"0","lowerFundingRate":"0","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.05","priceLimitRatioY":"0.1"},"displayName":"BTCUSDT-25DEC26","symbolType":"","forbidUplWithdrawal":false,"symbolId":1133,"fullName":"Bitcoin","marketRegion":"","underlyingTicker":"","tags":[]}],"nextPageCursor":""},"retExtInfo":{},"time":1791897742730}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := marketReplyInstance(t, map[string]string{linearInstruments: tc.reply}).GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
			assert.ErrorIs(t, err, tc.err, "GetFuturesContractDetails should return the error")
		})
	}

	// Bybit's BTCUSDT instrument with its contract type left out is returned as a contract of unknown type, and logged
	// when verbose
	ex = marketReplyInstance(t, map[string]string{linearInstruments: `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[{"symbol":"BTCUSDT","contractType":"","status":"Trading","baseCoin":"BTC","quoteCoin":"USDT","launchTime":"1584230400000","deliveryTime":"0","deliveryFeeRate":"","priceScale":"2","leverageFilter":{"minLeverage":"1","maxLeverage":"150.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.10","maxPrice":"1999999.80","tickSize":"0.10"},"lotSizeFilter":{"maxOrderQty":"1500.000","minOrderQty":"0.001","qtyStep":"0.001","postOnlyMaxOrderQty":"1500.000","maxMktOrderQty":"150.000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":480,"settleCoin":"USDT","copyTrading":"both","upperFundingRate":"0.00333","lowerFundingRate":"-0.00333","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.01","priceLimitRatioY":"0.02"},"displayName":"BTCUSDT","symbolType":"","forbidUplWithdrawal":false,"symbolId":5,"fullName":"Bitcoin","marketRegion":"","underlyingTicker":"","tags":[]}],"nextPageCursor":""},"retExtInfo":{},"time":1791897742730}`})
	ex.Verbose = true
	contracts, err := ex.GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
	require.NoError(t, err, "GetFuturesContractDetails must not error")
	exp := []futures.Contract{{Exchange: ex.Name, Name: currency.NewPairWithDelimiter("BTC", "USDT", "_"), Underlying: currency.NewBTCUSDT(), Asset: asset.USDTMarginedFutures, StartDate: time.UnixMilli(1584230400000), IsActive: true, Status: tradingStatus, Type: futures.Unknown, SettlementType: futures.Linear, SettlementCurrency: currency.USDT, MarginCurrency: currency.USDT, Multiplier: 1, MaxLeverage: 150, FundingRateFloor: decimal.MustFromFloat(-0.00333), FundingRateCeiling: decimal.MustFromFloat(0.00333)}}
	assert.Equal(t, exp, contracts, "GetFuturesContractDetails should return a contract of unknown type")
}

func TestInstruments(t *testing.T) {
	t.Parallel()
	_, err := marketReplyInstance(t, map[string]string{"/v5/market/instruments-info?category=linear&limit=1000": marketErrorReply}).instruments(t.Context(), &InstrumentInfoRequest{Category: cLinear})
	require.ErrorIs(t, err, errAPIResponse, "instruments must return the error of a refused request")

	symbols := func(infos []InstrumentInfo) []string {
		s := make([]string, len(infos))
		for i := range infos {
			s[i] = infos[i].Symbol
		}
		return s
	}

	// Every page is asked for with the largest page size, whatever the request's limit, until Bybit sends no cursor
	req := &InstrumentInfoRequest{Category: cLinear, Limit: 5}
	infos, err := e.instruments(t.Context(), req)
	require.NoError(t, err, "instruments must not error")
	assert.Equal(t, &InstrumentInfoRequest{Category: cLinear, Limit: 5}, req, "instruments should leave the request unchanged")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, []string{"BTCPERP", "BTCUSDT", "10000LADYSUSDT", "BTCUSDT-25DEC26", "ETHPERP"}, symbols(infos), "instruments should return the instruments of every page")
	} else {
		assert.NotEmpty(t, infos, "instruments should return the linear instruments")
	}

	// Paging also stops at a page without instruments, and at a cursor Bybit sends back unchanged
	const firstPage = `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[{"symbol":"BTCPERP","contractType":"LinearPerpetual","status":"Trading"}],"nextPageCursor":"first%3DBTCPERP%26last%3DBTCPERP"},"retExtInfo":{},"time":1791897742730}`
	for _, tc := range []struct {
		name       string
		secondPage string
		exp        []string
		err        error
	}{
		{name: "empty page", secondPage: `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[],"nextPageCursor":"first%3DETHPERP%26last%3DETHPERP"},"retExtInfo":{},"time":1791897742730}`, exp: []string{"BTCPERP"}},
		{name: "repeated cursor", secondPage: `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[{"symbol":"ETHPERP","contractType":"LinearPerpetual","status":"Trading"}],"nextPageCursor":"first%3DBTCPERP%26last%3DBTCPERP"},"retExtInfo":{},"time":1791897742730}`, exp: []string{"BTCPERP", "ETHPERP"}},
		{name: "refused page", secondPage: marketErrorReply, exp: []string{}, err: errAPIResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newInstrumentPagingTestExchange(t, "category=linear&limit=1000", map[string]map[string]string{"": {"": firstPage, "first%3DBTCPERP%26last%3DBTCPERP": tc.secondPage}})
			infos, err := ex.instruments(t.Context(), &InstrumentInfoRequest{Category: cLinear})
			require.ErrorIs(t, err, tc.err, "instruments must return the expected error")
			assert.Equal(t, tc.exp, symbols(infos), "instruments should stop paging")
		})
	}
}

func TestGetContractLength(t *testing.T) {
	t.Parallel()
	_, err := getContractLength(0)
	require.ErrorIs(t, err, errInvalidContractLength, "getContractLength must reject a contract without a length")
	_, err = getContractLength(-time.Hour)
	require.ErrorIs(t, err, errInvalidContractLength, "getContractLength must reject a contract that ends before it starts")
	for _, tc := range []struct {
		length time.Duration
		exp    futures.ContractType
	}{
		{length: kline.OneWeek.Duration(), exp: futures.Weekly},
		{length: kline.TwoWeek.Duration(), exp: futures.Fortnightly},
		{length: kline.ThreeWeek.Duration(), exp: futures.ThreeWeekly},
		{length: kline.ThreeMonth.Duration(), exp: futures.Quarterly},
		{length: 196 * kline.OneDay.Duration(), exp: futures.HalfYearly},
		{length: kline.NineMonth.Duration(), exp: futures.NineMonthly},
		{length: 350 * kline.OneDay.Duration(), exp: futures.Yearly},
		{length: 2 * kline.OneYear.Duration(), exp: futures.LongDated},
	} {
		t.Run(tc.exp.String(), func(t *testing.T) {
			t.Parallel()
			ct, err := getContractLength(tc.length)
			require.NoErrorf(t, err, "getContractLength must not error for %s", tc.length)
			assert.Equalf(t, tc.exp, ct, "getContractLength should classify a %s contract", tc.length)
		})
	}
}

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	_, err := e.GetLatestFundingRates(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLatestFundingRates must reject a nil request")
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, IncludePredictedRate: true})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetLatestFundingRates must reject a predicted rate request")
	ctx := t.Context()
	for _, a := range []asset.Item{asset.Futures, asset.Spot, asset.Options} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			_, err := e.GetLatestFundingRates(ctx, &fundingrate.LatestRateRequest{Asset: a})
			require.ErrorIsf(t, err, asset.ErrNotSupported, "GetLatestFundingRates must reject %s, which has no funding rates", a)
		})
	}
	// A delisted contract has neither a ticker nor an instrument
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.CoinMarginedFutures, Pair: currency.NewPair(currency.EOS, currency.USD)})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetLatestFundingRates must report a contract without a funding rate")

	ensureTradablePairs(t)
	for _, tc := range []struct {
		name string
		req  *fundingrate.LatestRateRequest
		exp  []fundingrate.LatestRateResponse
	}{
		{
			// Without a pair, every enabled pair of the asset; the funding interval dates the latest rate
			name: "USDT margined futures",
			req:  &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures},
			exp: []fundingrate.LatestRateResponse{
				{Exchange: e.Name, Asset: asset.USDTMarginedFutures, Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), LatestRate: fundingrate.Rate{Time: time.UnixMilli(1791878400000), Rate: decimal.MustFromFloat(0.00008524)}, TimeOfNextRate: time.UnixMilli(1791907200000)},
				{Exchange: e.Name, Asset: asset.USDTMarginedFutures, Pair: currency.NewPair(currency.NewCode("10000LADYS"), currency.USDT), LatestRate: fundingrate.Rate{Time: time.UnixMilli(1704988800000), Rate: decimal.MustFromFloat(0.0001)}, TimeOfNextRate: time.UnixMilli(1705017600000)},
			},
		},
		{
			name: "USDC margined futures pair",
			req:  &fundingrate.LatestRateRequest{Asset: asset.USDCMarginedFutures, Pair: usdcMarginedTradablePair},
			exp: []fundingrate.LatestRateResponse{
				{Exchange: e.Name, Asset: asset.USDCMarginedFutures, Pair: currency.NewPairWithDelimiter("ETH", "PERP", "-"), LatestRate: fundingrate.Rate{Time: time.UnixMilli(1791878400000), Rate: decimal.MustFromFloat(0.00003911)}, TimeOfNextRate: time.UnixMilli(1791907200000)},
			},
		},
		{
			name: "coin margined futures pair",
			req:  &fundingrate.LatestRateRequest{Asset: asset.CoinMarginedFutures, Pair: inverseTradablePair},
			exp: []fundingrate.LatestRateResponse{
				{Exchange: e.Name, Asset: asset.CoinMarginedFutures, Pair: currency.NewPairWithDelimiter("ADA", "USD", "_"), LatestRate: fundingrate.Rate{Time: time.UnixMilli(1791878400000), Rate: decimal.MustFromFloat(0.00008907)}, TimeOfNextRate: time.UnixMilli(1791907200000)},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rates, err := e.GetLatestFundingRates(t.Context(), tc.req)
			require.NoError(t, err, "GetLatestFundingRates must not error")
			if !mockTests || e.HTTPRecording {
				require.NotEmpty(t, rates, "GetLatestFundingRates must return rates")
				for i := range rates {
					assert.NotZerof(t, rates[i].TimeOfNextRate, "GetLatestFundingRates should time the next rate of %s", rates[i].Pair)
				}
				return
			}
			for i := range rates {
				assert.WithinDuration(t, time.Now(), rates[i].TimeChecked, time.Minute, "GetLatestFundingRates should stamp when it checked the rate")
				rates[i].TimeChecked = time.Time{}
			}
			assert.Equal(t, tc.exp, rates, "GetLatestFundingRates should return the latest funding rates")
		})
	}

	ex := marketReplyInstance(t, nil)
	ps, err := ex.CurrencyPairs.Get(asset.USDTMarginedFutures)
	require.NoError(t, err, "Get must not error")
	ps.RequestFormat = nil
	require.NoError(t, ex.CurrencyPairs.Store(asset.USDTMarginedFutures, ps), "Store must not error")
	_, err = ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, Pair: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "GetLatestFundingRates must report an asset without a request format")

	const linearTickers, linearInstruments = "/v5/market/tickers?category=linear", "/v5/market/instruments-info?category=linear&limit=1000"
	for _, tc := range []struct {
		name    string
		replies map[string]string
		err     error
	}{
		{name: "tickers refused", replies: map[string]string{linearTickers: marketErrorReply}, err: errAPIResponse},
		{
			name: "instruments refused", err: errAPIResponse,
			replies: map[string]string{
				linearTickers:     `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[{"symbol":"BTCUSDT","lastPrice":"83451.40","indexPrice":"83486.85","markPrice":"83452.91","prevPrice24h":"82518.70","price24hPcnt":"0.011302","highPrice24h":"84138.60","lowPrice24h":"81000.00","prevPrice1h":"83368.10","openInterest":"56666.914","openInterestValue":"4729018874.02","singleOpenInterest":"28333.457","singleOpenInterestValue":"2364509437.01","turnover24h":"5945717007.8390","volume24h":"71815.9990","fundingRate":"0.00008524","nextFundingTime":"1791907200000","predictedDeliveryPrice":"","basisRate":"","deliveryFeeRate":"","deliveryTime":"0","ask1Size":"0.732","bid1Price":"83451.30","ask1Price":"83451.40","bid1Size":"3.856","basis":"","preOpenPrice":"","preQty":"","curPreListingPhase":"","fundingIntervalHour":"8","basisRateYear":"","fundingCap":"0.00333"}]},"retExtInfo":{},"time":1791898223522}`,
				linearInstruments: marketErrorReply,
			},
		},
		{
			// Bybit's BTCUSDT ticker with its symbol left out
			name: "ticker without a symbol", err: currency.ErrSymbolStringEmpty,
			replies: map[string]string{
				linearTickers:     `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[{"symbol":"","lastPrice":"83451.40","indexPrice":"83486.85","markPrice":"83452.91","prevPrice24h":"82518.70","price24hPcnt":"0.011302","highPrice24h":"84138.60","lowPrice24h":"81000.00","prevPrice1h":"83368.10","openInterest":"56666.914","openInterestValue":"4729018874.02","singleOpenInterest":"28333.457","singleOpenInterestValue":"2364509437.01","turnover24h":"5945717007.8390","volume24h":"71815.9990","fundingRate":"0.00008524","nextFundingTime":"1791907200000","predictedDeliveryPrice":"","basisRate":"","deliveryFeeRate":"","deliveryTime":"0","ask1Size":"0.732","bid1Price":"83451.30","ask1Price":"83451.40","bid1Size":"3.856","basis":"","preOpenPrice":"","preQty":"","curPreListingPhase":"","fundingIntervalHour":"8","basisRateYear":"","fundingCap":"0.00333"}]},"retExtInfo":{},"time":1791898223522}`,
				linearInstruments: `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[{"symbol":"BTCUSDT","contractType":"LinearPerpetual","status":"Trading","baseCoin":"BTC","quoteCoin":"USDT","launchTime":"1584230400000","deliveryTime":"0","deliveryFeeRate":"","priceScale":"2","leverageFilter":{"minLeverage":"1","maxLeverage":"150.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.10","maxPrice":"1999999.80","tickSize":"0.10"},"lotSizeFilter":{"maxOrderQty":"1500.000","minOrderQty":"0.001","qtyStep":"0.001","postOnlyMaxOrderQty":"1500.000","maxMktOrderQty":"150.000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":480,"settleCoin":"USDT","copyTrading":"both","upperFundingRate":"0.00333","lowerFundingRate":"-0.00333","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.01","priceLimitRatioY":"0.02"},"displayName":"BTCUSDT","symbolType":"","forbidUplWithdrawal":false,"symbolId":5,"fullName":"Bitcoin","marketRegion":"","underlyingTicker":"","tags":[]}],"nextPageCursor":""},"retExtInfo":{},"time":1791897742730}`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := marketReplyInstance(t, tc.replies).GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures})
			assert.ErrorIs(t, err, tc.err, "GetLatestFundingRates should return the error")
		})
	}

	// Bybit's BTCUSDT perpetual and BTCUSDT-24SEP27 dated future. A dated future has no funding rate, so Bybit sends its
	// rate empty and its next funding time as 0
	const (
		perpetualTicker     = `{"symbol":"BTCUSDT","lastPrice":"83451.40","indexPrice":"83486.85","markPrice":"83452.91","prevPrice24h":"82518.70","price24hPcnt":"0.011302","highPrice24h":"84138.60","lowPrice24h":"81000.00","prevPrice1h":"83368.10","openInterest":"56666.914","openInterestValue":"4729018874.02","singleOpenInterest":"28333.457","singleOpenInterestValue":"2364509437.01","turnover24h":"5945717007.8390","volume24h":"71815.9990","fundingRate":"0.00008524","nextFundingTime":"1791907200000","predictedDeliveryPrice":"","basisRate":"","deliveryFeeRate":"","deliveryTime":"0","ask1Size":"0.732","bid1Price":"83451.30","ask1Price":"83451.40","bid1Size":"3.856","basis":"","preOpenPrice":"","preQty":"","curPreListingPhase":"","fundingIntervalHour":"8","basisRateYear":"","fundingCap":"0.00333"}`
		perpetualInstrument = `{"symbol":"BTCUSDT","contractType":"LinearPerpetual","status":"Trading","baseCoin":"BTC","quoteCoin":"USDT","launchTime":"1584230400000","deliveryTime":"0","deliveryFeeRate":"","priceScale":"2","leverageFilter":{"minLeverage":"1","maxLeverage":"150.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.10","maxPrice":"1999999.80","tickSize":"0.10"},"lotSizeFilter":{"maxOrderQty":"1500.000","minOrderQty":"0.001","qtyStep":"0.001","postOnlyMaxOrderQty":"1500.000","maxMktOrderQty":"150.000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":480,"settleCoin":"USDT","copyTrading":"both","upperFundingRate":"0.00333","lowerFundingRate":"-0.00333","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.01","priceLimitRatioY":"0.02"},"displayName":"BTCUSDT","symbolType":"","forbidUplWithdrawal":false,"symbolId":5,"fullName":"Bitcoin","marketRegion":"","underlyingTicker":"","tags":[]}`
		datedTicker         = `{"symbol":"BTCUSDT-24SEP27","lastPrice":"86294.3","indexPrice":"82550.0","markPrice":"86938.8","prevPrice24h":"86294.3","price24hPcnt":"0","highPrice24h":"86294.3","lowPrice24h":"86294.3","prevPrice1h":"86294.3","openInterest":"0","openInterestValue":"0.00","singleOpenInterest":"0","singleOpenInterestValue":"0.00","turnover24h":"0.0000","volume24h":"0.0000","fundingRate":"","nextFundingTime":"0","predictedDeliveryPrice":"82560.1","basisRate":"0.05320615","deliveryFeeRate":"0.0005","deliveryTime":"1821772800000","ask1Size":"5.964","bid1Price":"86681.0","ask1Price":"87203.4","bid1Size":"6.000","basis":"-82550.03","preOpenPrice":"","preQty":"","curPreListingPhase":"","fundingIntervalHour":"","basisRateYear":"0.05546862","fundingCap":""}`
		datedInstrument     = `{"symbol":"BTCUSDT-24SEP27","contractType":"LinearFutures","status":"Trading","baseCoin":"BTC","quoteCoin":"USDT","launchTime":"1791532800000","deliveryTime":"1821772800000","deliveryFeeRate":"0","priceScale":"1","leverageFilter":{"minLeverage":"1","maxLeverage":"50.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.1","maxPrice":"1999999.8","tickSize":"0.1"},"lotSizeFilter":{"maxOrderQty":"10.000","minOrderQty":"0.001","qtyStep":"0.001","postOnlyMaxOrderQty":"10.000","maxMktOrderQty":"10.000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":0,"settleCoin":"USDT","copyTrading":"none","upperFundingRate":"0","lowerFundingRate":"0","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.05","priceLimitRatioY":"0.1"},"displayName":"BTCUSDT-24SEP27","symbolType":"","forbidUplWithdrawal":false,"symbolId":1515,"fullName":"Bitcoin","marketRegion":"","underlyingTicker":"","tags":[]}`
	)
	linearReply := func(list ...string) string {
		return `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[` + strings.Join(list, ",") + `],"nextPageCursor":""},"retExtInfo":{},"time":1791898223522}`
	}
	dated := currency.NewPairWithDelimiter("BTC", "USDT-24SEP27", "_")
	datedInstance := func(t *testing.T, replies map[string]string) *Exchange {
		t.Helper()
		instance := marketReplyInstance(t, replies)
		available, err := instance.GetAvailablePairs(asset.USDTMarginedFutures)
		require.NoError(t, err, "GetAvailablePairs must not error")
		require.NoError(t, instance.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, append(available, dated), false), "StorePairs must not error")
		require.NoError(t, instance.CurrencyPairs.EnablePair(asset.USDTMarginedFutures, dated), "EnablePair must not error")
		return instance
	}
	t.Run("dated future pair", func(t *testing.T) {
		t.Parallel()
		instance := datedInstance(t, map[string]string{
			"/v5/market/tickers?category=linear&symbol=BTCUSDT-24SEP27":                     linearReply(datedTicker),
			"/v5/market/instruments-info?category=linear&limit=1000&symbol=BTCUSDT-24SEP27": linearReply(datedInstrument),
		})
		_, err := instance.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, Pair: dated})
		assert.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetLatestFundingRates should report a dated future, which has no funding rate")
	})
	t.Run("dated future left out of rates without a pair", func(t *testing.T) {
		t.Parallel()
		instance := datedInstance(t, map[string]string{linearTickers: linearReply(perpetualTicker, datedTicker), linearInstruments: linearReply(perpetualInstrument, datedInstrument)})
		rates, err := instance.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures})
		require.NoError(t, err, "GetLatestFundingRates must not error")
		require.Len(t, rates, 1, "GetLatestFundingRates must leave out the dated future")
		assert.Equal(t, currency.NewPairWithDelimiter("BTC", "USDT", "_"), rates[0].Pair, "GetLatestFundingRates should return the perpetual's rate")
	})
	t.Run("perpetual without an instrument", func(t *testing.T) {
		t.Parallel()
		instance := marketReplyInstance(t, map[string]string{linearTickers: linearReply(perpetualTicker), linearInstruments: linearReply(datedInstrument)})
		rates, err := instance.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures})
		require.NoError(t, err, "GetLatestFundingRates must not error")
		require.Len(t, rates, 1, "GetLatestFundingRates must return the perpetual's rate")
		assert.Zero(t, rates[0].LatestRate.Time, "GetLatestFundingRates should not date a rate whose funding interval is unknown")
	})
	t.Run("expired dated USDC margined future pair", func(t *testing.T) {
		t.Parallel()
		// Bybit's replies for BTC-26DEC25, which it knows by its dashed symbol only and refuses as BTC26DEC25
		instance := marketReplyInstance(t, map[string]string{
			"/v5/market/tickers?category=linear&symbol=BTC-26DEC25":                     `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[]},"retExtInfo":{},"time":1796910633836}`,
			"/v5/market/instruments-info?category=linear&limit=1000&symbol=BTC-26DEC25": `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[{"symbol":"BTC-26DEC25","contractType":"LinearFutures","status":"Closed","baseCoin":"BTC","quoteCoin":"USDC","launchTime":"1736496000000","deliveryTime":"1766736000000","deliveryFeeRate":"0","priceScale":"2","leverageFilter":{"minLeverage":"1","maxLeverage":"50.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.50","maxPrice":"9999999.00","tickSize":"0.50"},"lotSizeFilter":{"maxOrderQty":"10.000","minOrderQty":"0.001","qtyStep":"0.001","postOnlyMaxOrderQty":"10.000","maxMktOrderQty":"10.000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":0,"settleCoin":"USDC","copyTrading":"none","upperFundingRate":"0","lowerFundingRate":"0","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.05","priceLimitRatioY":"0.1"},"displayName":"BTCUSDC-26DEC25","symbolType":"","forbidUplWithdrawal":false,"symbolId":926,"fullName":"Bitcoin","marketRegion":"","underlyingTicker":"","tags":[]}],"nextPageCursor":""},"retExtInfo":{},"time":1796910651681}`,
		})
		_, err := instance.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDCMarginedFutures, Pair: currency.NewPair(currency.BTC, currency.NewCode("26DEC25"))})
		assert.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetLatestFundingRates should report a dated future, which has no funding rate")
	})
	t.Run("perpetuals at a zero funding rate", func(t *testing.T) {
		t.Parallel()
		// Bybit's linear tickers and instruments of 2026-12-10 for nine contracts, in the order Bybit lists them: two
		// adjacent dated futures, the first trading below its index, another between perpetuals and one at the end, all
		// enabled, and TAOUSDT left disabled. The instrument listing leaves out the pre-market OURAUSDT, so the two listings
		// do not line up, and the funding rate of "0" of SHEINUSDT, whose pre-market phase has finished, and of XAUUSDT
		// decodes as a dated future's empty rate does
		const (
			discountedFutureTicker     = `{"symbol":"BTCUSDT-11DEC26","lastPrice":"47442.4","indexPrice":"47524.9","markPrice":"47469.3","prevPrice24h":"50740.1","price24hPcnt":"-0.064991","highPrice24h":"50842.6","lowPrice24h":"47442.4","prevPrice1h":"47442.4","openInterest":"145.834","openInterestValue":"6922637.90","singleOpenInterest":"72.917","singleOpenInterestValue":"3461318.95","turnover24h":"55181.7201","volume24h":"1.1180","fundingRate":"","nextFundingTime":"0","predictedDeliveryPrice":"0.0","basisRate":"-0.00180158","deliveryFeeRate":"0","deliveryTime":"1796976000000","ask1Size":"0.002","bid1Price":"47310.3","ask1Price":"47568.3","bid1Size":"0.102","basis":"-82.52","preOpenPrice":"","preQty":"","curPreListingPhase":"","fundingIntervalHour":"","basisRateYear":"-0.68322329","fundingCap":""}`
			discountedFutureInstrument = `{"symbol":"BTCUSDT-11DEC26","contractType":"LinearFutures","status":"Trading","baseCoin":"BTC","quoteCoin":"USDT","launchTime":"1795161600000","deliveryTime":"1796976000000","deliveryFeeRate":"0","priceScale":"1","leverageFilter":{"minLeverage":"1","maxLeverage":"50.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.1","maxPrice":"1999999.8","tickSize":"0.1"},"lotSizeFilter":{"maxOrderQty":"10.000","minOrderQty":"0.001","qtyStep":"0.001","postOnlyMaxOrderQty":"10.000","maxMktOrderQty":"10.000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":0,"settleCoin":"USDT","copyTrading":"none","upperFundingRate":"0","lowerFundingRate":"0","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.05","priceLimitRatioY":"0.1"},"displayName":"BTCUSDT-11DEC26","symbolType":"","forbidUplWithdrawal":false,"symbolId":1563,"fullName":"Bitcoin","marketRegion":"","underlyingTicker":"","tags":[]}`
			datedFutureTicker          = `{"symbol":"BTCUSDT-24SEP27","lastPrice":"49000.0","indexPrice":"47524.9","markPrice":"48953.5","prevPrice24h":"52284.0","price24hPcnt":"-0.06281","highPrice24h":"52703.5","lowPrice24h":"48800.0","prevPrice1h":"48800.0","openInterest":"54.336","openInterestValue":"2659937.38","singleOpenInterest":"27.168","singleOpenInterestValue":"1329968.69","turnover24h":"126383.4790","volume24h":"2.5260","fundingRate":"","nextFundingTime":"0","predictedDeliveryPrice":"0.0","basisRate":"0.02974397","deliveryFeeRate":"0","deliveryTime":"1821772800000","ask1Size":"0.408","bid1Price":"48825.8","ask1Price":"49051.2","bid1Size":"0.102","basis":"1475.08","preOpenPrice":"","preQty":"","curPreListingPhase":"","fundingIntervalHour":"","basisRateYear":"0.03823754","fundingCap":""}`
			datedFutureInstrument      = `{"symbol":"BTCUSDT-24SEP27","contractType":"LinearFutures","status":"Trading","baseCoin":"BTC","quoteCoin":"USDT","launchTime":"1791532800000","deliveryTime":"1821772800000","deliveryFeeRate":"0","priceScale":"1","leverageFilter":{"minLeverage":"1","maxLeverage":"50.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.1","maxPrice":"1999999.8","tickSize":"0.1"},"lotSizeFilter":{"maxOrderQty":"10.000","minOrderQty":"0.001","qtyStep":"0.001","postOnlyMaxOrderQty":"10.000","maxMktOrderQty":"10.000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":0,"settleCoin":"USDT","copyTrading":"none","upperFundingRate":"0","lowerFundingRate":"0","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.05","priceLimitRatioY":"0.1"},"displayName":"BTCUSDT-24SEP27","symbolType":"","forbidUplWithdrawal":false,"symbolId":1515,"fullName":"Bitcoin","marketRegion":"","underlyingTicker":"","tags":[]}`
			ethTicker                  = `{"symbol":"ETHUSDT","lastPrice":"1464.13","indexPrice":"1464.82","markPrice":"1464.13","prevPrice24h":"1510.49","price24hPcnt":"-0.030692","highPrice24h":"1518.11","lowPrice24h":"1445.36","prevPrice1h":"1475.39","openInterest":"752301.87","openInterestValue":"1101467736.92","singleOpenInterest":"376150.94","singleOpenInterestValue":"550733875.78","turnover24h":"2065222653.7643","volume24h":"1395983.8800","fundingRate":"-0.00002186","nextFundingTime":"1796947200000","predictedDeliveryPrice":"","basisRate":"","deliveryFeeRate":"","deliveryTime":"0","ask1Size":"0.78","bid1Price":"1464.08","ask1Price":"1464.09","bid1Size":"77.65","basis":"","preOpenPrice":"","preQty":"","curPreListingPhase":"","fundingIntervalHour":"8","basisRateYear":"","fundingCap":"0.00333"}`
			ethInstrument              = `{"symbol":"ETHUSDT","contractType":"LinearPerpetual","status":"Trading","baseCoin":"ETH","quoteCoin":"USDT","launchTime":"1615766400000","deliveryTime":"0","deliveryFeeRate":"","priceScale":"2","leverageFilter":{"minLeverage":"1","maxLeverage":"150.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.01","maxPrice":"199999.98","tickSize":"0.01"},"lotSizeFilter":{"maxOrderQty":"10000.00","minOrderQty":"0.01","qtyStep":"0.01","postOnlyMaxOrderQty":"10000.00","maxMktOrderQty":"2000.00","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":480,"settleCoin":"USDT","copyTrading":"both","upperFundingRate":"0.00333","lowerFundingRate":"-0.00333","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.02","priceLimitRatioY":"0.04"},"displayName":"ETHUSDT","symbolType":"","forbidUplWithdrawal":false,"symbolId":6,"fullName":"Ethereum","marketRegion":"","underlyingTicker":"","tags":[]}`
			preMarketTicker            = `{"symbol":"OURAUSDT","lastPrice":"49.94","indexPrice":"50.14","markPrice":"50.07","prevPrice24h":"49.91","price24hPcnt":"0.000601","highPrice24h":"50.50","lowPrice24h":"49.37","prevPrice1h":"50.01","openInterest":"12148.22","openInterestValue":"608261.38","singleOpenInterest":"6074.11","singleOpenInterestValue":"304130.69","turnover24h":"168337.4744","volume24h":"3359.2300","fundingRate":"0","nextFundingTime":"1796947200000","predictedDeliveryPrice":"","basisRate":"","deliveryFeeRate":"","deliveryTime":"0","ask1Size":"0.29","bid1Price":"49.91","ask1Price":"50.23","bid1Size":"400.00","basis":"","preOpenPrice":"150.00","preQty":"43.63","curPreListingPhase":"ContinuousTrading","fundingIntervalHour":"8","basisRateYear":"","fundingCap":"0.025"}`
			sheinTicker                = `{"symbol":"SHEINUSDT","lastPrice":"4.313","indexPrice":"4.302","markPrice":"4.302","prevPrice24h":"4.084","price24hPcnt":"0.056072","highPrice24h":"4.351","lowPrice24h":"4.073","prevPrice1h":"4.291","openInterest":"18767.4","openInterestValue":"80737.35","singleOpenInterest":"9383.7","singleOpenInterestValue":"40368.68","turnover24h":"9595.0448","volume24h":"2260.1000","fundingRate":"0","nextFundingTime":"1796947200000","predictedDeliveryPrice":"","basisRate":"","deliveryFeeRate":"","deliveryTime":"0","ask1Size":"5.2","bid1Price":"4.288","ask1Price":"4.307","bid1Size":"3.2","basis":"","preOpenPrice":"","preQty":"","curPreListingPhase":"Finished","fundingIntervalHour":"8","basisRateYear":"","fundingCap":"0.02"}`
			sheinInstrument            = `{"symbol":"SHEINUSDT","contractType":"LinearPerpetual","status":"Trading","baseCoin":"SHEIN","quoteCoin":"USDT","launchTime":"1787808289000","deliveryTime":"0","deliveryFeeRate":"","priceScale":"3","leverageFilter":{"minLeverage":"1","maxLeverage":"25.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.001","maxPrice":"19999.998","tickSize":"0.001"},"lotSizeFilter":{"maxOrderQty":"4400.0","minOrderQty":"0.1","qtyStep":"0.1","postOnlyMaxOrderQty":"4400.0","maxMktOrderQty":"1100.0","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":480,"settleCoin":"USDT","copyTrading":"both","upperFundingRate":"0.02","lowerFundingRate":"-0.02","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.03","priceLimitRatioY":"0.05"},"displayName":"SHEINUSDT","symbolType":"stock","forbidUplWithdrawal":false,"symbolId":2888,"fullName":"Shein","marketRegion":"HK","underlyingTicker":"00625","tags":[]}`
			solFutureTicker            = `{"symbol":"SOLUSDT-25DEC26","lastPrice":"59.50","indexPrice":"59.13","markPrice":"59.16","prevPrice24h":"62.16","price24hPcnt":"-0.042792","highPrice24h":"62.50","lowPrice24h":"59.19","prevPrice1h":"59.24","openInterest":"12661.42","openInterestValue":"749049.61","singleOpenInterest":"6330.71","singleOpenInterestValue":"374524.80","turnover24h":"78858.5415","volume24h":"1282.4400","fundingRate":"","nextFundingTime":"0","predictedDeliveryPrice":"0.00","basisRate":"0.00049047","deliveryFeeRate":"0","deliveryTime":"1798185600000","ask1Size":"0.42","bid1Price":"59.10","ask1Price":"59.21","bid1Size":"0.28","basis":"0.374","preOpenPrice":"","preQty":"","curPreListingPhase":"","fundingIntervalHour":"","basisRateYear":"0.01442166","fundingCap":""}`
			solFutureInstrument        = `{"symbol":"SOLUSDT-25DEC26","contractType":"LinearFutures","status":"Trading","baseCoin":"SOL","quoteCoin":"USDT","launchTime":"1793952000000","deliveryTime":"1798185600000","deliveryFeeRate":"0","priceScale":"2","leverageFilter":{"minLeverage":"1","maxLeverage":"50.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.01","maxPrice":"199999.98","tickSize":"0.01"},"lotSizeFilter":{"maxOrderQty":"1000.00","minOrderQty":"0.01","qtyStep":"0.01","postOnlyMaxOrderQty":"1000.00","maxMktOrderQty":"200.00","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":0,"settleCoin":"USDT","copyTrading":"none","upperFundingRate":"0","lowerFundingRate":"0","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.05","priceLimitRatioY":"0.1"},"displayName":"SOLUSDT-25DEC26","symbolType":"","forbidUplWithdrawal":false,"symbolId":1549,"fullName":"Solana","marketRegion":"","underlyingTicker":"","tags":[]}`
			taoTicker                  = `{"symbol":"TAOUSDT","lastPrice":"146.91","indexPrice":"146.79","markPrice":"146.79","prevPrice24h":"151.14","price24hPcnt":"-0.027987","highPrice24h":"153.90","lowPrice24h":"145.95","prevPrice1h":"147.67","openInterest":"136574.108","openInterestValue":"20047713.31","singleOpenInterest":"68287.054","singleOpenInterestValue":"10023856.66","turnover24h":"17559244.7023","volume24h":"117389.5480","fundingRate":"0.00005","nextFundingTime":"1796932800000","predictedDeliveryPrice":"","basisRate":"","deliveryFeeRate":"","deliveryTime":"0","ask1Size":"1.008","bid1Price":"146.90","ask1Price":"146.91","bid1Size":"0.444","basis":"","preOpenPrice":"","preQty":"","curPreListingPhase":"","fundingIntervalHour":"4","basisRateYear":"","fundingCap":"0.0043"}`
			taoInstrument              = `{"symbol":"TAOUSDT","contractType":"LinearPerpetual","status":"Trading","baseCoin":"TAO","quoteCoin":"USDT","launchTime":"1706601081000","deliveryTime":"0","deliveryFeeRate":"","priceScale":"2","leverageFilter":{"minLeverage":"1","maxLeverage":"75.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.01","maxPrice":"199999.98","tickSize":"0.01"},"lotSizeFilter":{"maxOrderQty":"4900.000","minOrderQty":"0.001","qtyStep":"0.001","postOnlyMaxOrderQty":"4900.000","maxMktOrderQty":"980.000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":240,"settleCoin":"USDT","copyTrading":"both","upperFundingRate":"0.0043","lowerFundingRate":"-0.0043","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.15","priceLimitRatioY":"0.3"},"displayName":"TAOUSDT","symbolType":"","forbidUplWithdrawal":false,"symbolId":426,"fullName":"bittensor","marketRegion":"","underlyingTicker":"","tags":[]}`
			xauTicker                  = `{"symbol":"XAUUSDT","lastPrice":"3725.49","indexPrice":"3724.24","markPrice":"3725.49","prevPrice24h":"3784.01","price24hPcnt":"-0.015465","highPrice24h":"3856.84","lowPrice24h":"3719.69","prevPrice1h":"3721.66","openInterest":"23982.083","openInterestValue":"89345010.40","singleOpenInterest":"11991.042","singleOpenInterestValue":"44672507.06","turnover24h":"451097302.9666","volume24h":"119324.4800","fundingRate":"0","nextFundingTime":"1796932800000","predictedDeliveryPrice":"","basisRate":"","deliveryFeeRate":"","deliveryTime":"0","ask1Size":"0.537","bid1Price":"3725.64","ask1Price":"3725.65","bid1Size":"0.126","basis":"","preOpenPrice":"","preQty":"","curPreListingPhase":"","fundingIntervalHour":"4","basisRateYear":"","fundingCap":"0.00267"}`
			xauInstrument              = `{"symbol":"XAUUSDT","contractType":"LinearPerpetual","status":"Trading","baseCoin":"XAU","quoteCoin":"USDT","launchTime":"1773022440000","deliveryTime":"0","deliveryFeeRate":"","priceScale":"2","leverageFilter":{"minLeverage":"1","maxLeverage":"150.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.01","maxPrice":"199999.98","tickSize":"0.01"},"lotSizeFilter":{"maxOrderQty":"1500.000","minOrderQty":"0.001","qtyStep":"0.001","postOnlyMaxOrderQty":"1500.000","maxMktOrderQty":"375.000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":240,"settleCoin":"USDT","copyTrading":"both","upperFundingRate":"0.00267","lowerFundingRate":"-0.00267","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.02","priceLimitRatioY":"0.05"},"displayName":"XAUUSDT","symbolType":"commodity","forbidUplWithdrawal":false,"symbolId":2589,"fullName":"XAU","marketRegion":"","underlyingTicker":"","tags":[]}`
			xrpFutureTicker            = `{"symbol":"XRPUSDT-29JAN27","lastPrice":"0.8027","indexPrice":"0.7962","markPrice":"0.8000","prevPrice24h":"0.8190","price24hPcnt":"-0.019902","highPrice24h":"0.8223","lowPrice24h":"0.7965","prevPrice1h":"0.8005","openInterest":"281882.8","openInterestValue":"225506.24","singleOpenInterest":"140941.4","singleOpenInterestValue":"112753.12","turnover24h":"179364.0708","volume24h":"221472.4000","fundingRate":"","nextFundingTime":"0","predictedDeliveryPrice":"0.0000","basisRate":"0.00483546","deliveryFeeRate":"0","deliveryTime":"1801209600000","ask1Size":"1562.4","bid1Price":"0.7995","ask1Price":"0.8006","bid1Size":"137.6","basis":"0.0065","preOpenPrice":"","preQty":"","curPreListingPhase":"","fundingIntervalHour":"","basisRateYear":"0.03562261","fundingCap":""}`
			xrpFutureInstrument        = `{"symbol":"XRPUSDT-29JAN27","contractType":"LinearFutures","status":"Trading","baseCoin":"XRP","quoteCoin":"USDT","launchTime":"1796371200000","deliveryTime":"1801209600000","deliveryFeeRate":"0","priceScale":"4","leverageFilter":{"minLeverage":"1","maxLeverage":"50.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.0001","maxPrice":"1999.9998","tickSize":"0.0001"},"lotSizeFilter":{"maxOrderQty":"83000.0","minOrderQty":"0.1","qtyStep":"0.1","postOnlyMaxOrderQty":"83000.0","maxMktOrderQty":"16600.0","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":0,"settleCoin":"USDT","copyTrading":"none","upperFundingRate":"0","lowerFundingRate":"0","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.05","priceLimitRatioY":"0.1"},"displayName":"XRPUSDT-29JAN27","symbolType":"","forbidUplWithdrawal":false,"symbolId":1582,"fullName":"XRP","marketRegion":"","underlyingTicker":"","tags":[]}`
		)
		instance := datedInstance(t, map[string]string{
			linearTickers:     linearReply(discountedFutureTicker, datedFutureTicker, ethTicker, preMarketTicker, sheinTicker, solFutureTicker, taoTicker, xauTicker, xrpFutureTicker),
			linearInstruments: linearReply(discountedFutureInstrument, datedFutureInstrument, ethInstrument, sheinInstrument, solFutureInstrument, taoInstrument, xauInstrument, xrpFutureInstrument),
			"/v5/market/tickers?category=linear&symbol=XAUUSDT":                     linearReply(xauTicker),
			"/v5/market/instruments-info?category=linear&limit=1000&symbol=XAUUSDT": linearReply(xauInstrument),
		})
		discountedFuture := currency.NewPairWithDelimiter("BTC", "USDT-11DEC26", "_")
		ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", "_")
		sheinUSDT := currency.NewPairWithDelimiter("SHEIN", "USDT", "_")
		solFuture := currency.NewPairWithDelimiter("SOL", "USDT-25DEC26", "_")
		xauUSDT := currency.NewPairWithDelimiter("XAU", "USDT", "_")
		xrpFuture := currency.NewPairWithDelimiter("XRP", "USDT-29JAN27", "_")
		available, err := instance.GetAvailablePairs(asset.USDTMarginedFutures)
		require.NoError(t, err, "GetAvailablePairs must not error")
		require.NoError(t, instance.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, append(available, discountedFuture, sheinUSDT, solFuture, xauUSDT, xrpFuture), false), "StorePairs must not error")
		for _, p := range []currency.Pair{discountedFuture, ethUSDT, sheinUSDT, solFuture, xauUSDT, xrpFuture} {
			require.NoErrorf(t, instance.CurrencyPairs.EnablePair(asset.USDTMarginedFutures, p), "EnablePair must not error for %s", p)
		}
		latest := time.UnixMilli(1796918400000)
		exp := []fundingrate.LatestRateResponse{
			{Exchange: instance.Name, Asset: asset.USDTMarginedFutures, Pair: ethUSDT, LatestRate: fundingrate.Rate{Time: latest, Rate: decimal.MustFromFloat(-0.00002186)}, TimeOfNextRate: time.UnixMilli(1796947200000)},
			{Exchange: instance.Name, Asset: asset.USDTMarginedFutures, Pair: sheinUSDT, LatestRate: fundingrate.Rate{Time: latest, Rate: decimal.MustFromFloat(0)}, TimeOfNextRate: time.UnixMilli(1796947200000)},
			{Exchange: instance.Name, Asset: asset.USDTMarginedFutures, Pair: xauUSDT, LatestRate: fundingrate.Rate{Time: latest, Rate: decimal.MustFromFloat(0)}, TimeOfNextRate: time.UnixMilli(1796932800000)},
		}
		for _, tc := range []struct {
			name string
			pair currency.Pair
			exp  []fundingrate.LatestRateResponse
		}{
			{name: "pair", pair: xauUSDT, exp: exp[2:]},
			{name: "every enabled pair", pair: currency.EMPTYPAIR, exp: exp},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				rates, err := instance.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, Pair: tc.pair})
				require.NoError(t, err, "GetLatestFundingRates must not error")
				for i := range rates {
					assert.WithinDuration(t, time.Now(), rates[i].TimeChecked, time.Minute, "GetLatestFundingRates should stamp when it checked the rate")
					rates[i].TimeChecked = time.Time{}
				}
				assert.ElementsMatch(t, tc.exp, rates, "GetLatestFundingRates should return the requested perpetuals' rates, zero rates included")
			})
		}
	})
}

func TestGetOpenInterest(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenInterest(t.Context(), key.PairAsset{Base: currency.ETH.Item, Quote: currency.USDT.Item, Asset: asset.Spot})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOpenInterest must reject spot, which has no open interest")
	// A delisted contract has no ticker
	_, err = e.GetOpenInterest(t.Context(), key.PairAsset{Base: currency.EOS.Item, Quote: currency.USD.Item, Asset: asset.CoinMarginedFutures})
	require.ErrorIs(t, err, currency.ErrPairNotFound, "GetOpenInterest must report a contract without a ticker")
	_, err = e.GetOpenInterest(t.Context(), key.PairAsset{Asset: asset.USDTMarginedFutures})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetOpenInterest must reject a key without a pair")
	for _, tc := range []struct {
		name    string
		keys    []key.PairAsset
		replies map[string]string
	}{
		{name: "ticker refused", keys: []key.PairAsset{{Base: currency.BTC.Item, Quote: currency.USDT.Item, Asset: asset.USDTMarginedFutures}}, replies: map[string]string{"/v5/market/tickers?category=linear&symbol=BTCUSDT": marketErrorReply}},
		{name: "tickers of the pairs' one category refused", keys: []key.PairAsset{{Base: currency.BTC.Item, Quote: currency.USD.Item, Asset: asset.CoinMarginedFutures}, {Base: currency.ADA.Item, Quote: currency.USD.Item, Asset: asset.CoinMarginedFutures}}, replies: map[string]string{"/v5/market/tickers?category=inverse": marketErrorReply}},
		// Without pairs, USDC margined futures' tickers are asked for first, and USDT margined futures share them
		{name: "linear tickers refused", replies: map[string]string{"/v5/market/tickers?category=linear": marketErrorReply}},
		{name: "inverse tickers refused", replies: map[string]string{"/v5/market/tickers?category=linear": emptyReply, "/v5/market/tickers?category=inverse": marketErrorReply}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := marketReplyInstance(t, tc.replies).GetOpenInterest(t.Context(), tc.keys...)
			assert.ErrorIs(t, err, errAPIResponse, "GetOpenInterest should return the error of a refused request")
		})
	}

	t.Run("a pair available but not enabled", func(t *testing.T) {
		t.Parallel()
		ex := marketReplyInstance(t, map[string]string{
			"/v5/market/tickers?category=linear":  `{"retCode":0,"retMsg":"OK","result":{"category":"linear","list":[{"symbol":"BTCUSDT","singleOpenInterest":"28333.457"},{"symbol":"ETHUSDT","singleOpenInterest":"1"}]},"retExtInfo":{},"time":1760000000000}`,
			"/v5/market/tickers?category=inverse": `{"retCode":0,"retMsg":"OK","result":{"category":"inverse","list":[]},"retExtInfo":{},"time":1760000000000}`,
		})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)}, false), "StorePairs must not error for available pairs")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, currency.Pairs{currency.NewBTCUSDT()}, true), "StorePairs must not error for enabled pairs")
		oi, err := ex.GetOpenInterest(t.Context())
		require.NoError(t, err, "GetOpenInterest must not error")
		exp := []futures.OpenInterest{{Key: key.NewExchangeAssetPair(ex.Name, asset.USDTMarginedFutures, currency.NewBTCUSDT()), OpenInterest: 28333.457}}
		assert.Equal(t, exp, oi, "GetOpenInterest should leave out a pair that isn't enabled")
	})

	ensureTradablePairs(t)
	usdc := key.PairAsset{Base: usdcMarginedTradablePair.Base.Item, Quote: usdcMarginedTradablePair.Quote.Item, Asset: asset.USDCMarginedFutures}
	usdt := key.PairAsset{Base: currency.BTC.Item, Quote: currency.USDT.Item, Asset: asset.USDTMarginedFutures}
	inverse := key.PairAsset{Base: inverseTradablePair.Base.Item, Quote: inverseTradablePair.Quote.Item, Asset: asset.CoinMarginedFutures}
	// Bybit's tickers count open interest on both sides of each contract and on one side, which is what GCT reports
	for _, tc := range []struct {
		name string
		keys []key.PairAsset
		exp  []futures.OpenInterest
	}{
		{name: "USDC margined futures pair", keys: []key.PairAsset{usdc}, exp: []futures.OpenInterest{{Key: key.NewExchangeAssetPair(e.Name, asset.USDCMarginedFutures, currency.NewPair(currency.ETH, currency.PERP)), OpenInterest: 6910.6}}},
		{name: "USDT margined futures pair", keys: []key.PairAsset{usdt}, exp: []futures.OpenInterest{{Key: key.NewExchangeAssetPair(e.Name, asset.USDTMarginedFutures, currency.NewBTCUSDT()), OpenInterest: 28999.236}}},
		{name: "coin margined futures pair", keys: []key.PairAsset{inverse}, exp: []futures.OpenInterest{{Key: key.NewExchangeAssetPair(e.Name, asset.CoinMarginedFutures, currency.NewPair(currency.ADA, currency.USD)), OpenInterest: 1742253}}},
		{
			// Several pairs are read from their categories' tickers
			name: "pairs of two assets",
			keys: []key.PairAsset{usdt, inverse},
			exp: []futures.OpenInterest{
				{Key: key.NewExchangeAssetPair(e.Name, asset.USDTMarginedFutures, currency.NewBTCUSDT()), OpenInterest: 28333.457},
				{Key: key.NewExchangeAssetPair(e.Name, asset.CoinMarginedFutures, currency.NewPair(currency.ADA, currency.USD)), OpenInterest: 1742253},
			},
		},
		{
			name: "pairs of one asset",
			keys: []key.PairAsset{inverse, {Base: currency.BTC.Item, Quote: currency.USD.Item, Asset: asset.CoinMarginedFutures}},
			exp: []futures.OpenInterest{
				{Key: key.NewExchangeAssetPair(e.Name, asset.CoinMarginedFutures, currency.NewPair(currency.ADA, currency.USD)), OpenInterest: 1742253},
				{Key: key.NewExchangeAssetPair(e.Name, asset.CoinMarginedFutures, currency.NewBTCUSD()), OpenInterest: 263402427},
			},
		},
		{
			// Without pairs, every enabled futures pair; USDT and USDC margined futures share the linear tickers. The ticker
			// of the delisted 10000LADYSUSDT has no single side open interest
			name: "every enabled pair",
			exp: []futures.OpenInterest{
				{Key: key.NewExchangeAssetPair(e.Name, asset.USDCMarginedFutures, currency.NewPair(currency.BTC, currency.PERP)), OpenInterest: 668.26},
				{Key: key.NewExchangeAssetPair(e.Name, asset.USDCMarginedFutures, currency.NewPair(currency.ETH, currency.PERP)), OpenInterest: 6910.6},
				{Key: key.NewExchangeAssetPair(e.Name, asset.USDTMarginedFutures, currency.NewBTCUSDT()), OpenInterest: 28333.457},
				{Key: key.NewExchangeAssetPair(e.Name, asset.USDTMarginedFutures, currency.NewPair(currency.NewCode("10000LADYS"), currency.USDT))},
				{Key: key.NewExchangeAssetPair(e.Name, asset.CoinMarginedFutures, currency.NewPair(currency.ADA, currency.USD)), OpenInterest: 1742253},
				{Key: key.NewExchangeAssetPair(e.Name, asset.CoinMarginedFutures, currency.NewBTCUSD()), OpenInterest: 263402427},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			oi, err := e.GetOpenInterest(t.Context(), tc.keys...)
			require.NoError(t, err, "GetOpenInterest must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, oi, "GetOpenInterest should return the open interest of the pairs")
				return
			}
			require.NotEmpty(t, oi, "GetOpenInterest must return open interest")
			for i := range oi {
				assert.Positivef(t, oi[i].OpenInterest, "GetOpenInterest should return the open interest of %s", oi[i].Key)
			}
		})
	}
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	_, err := e.GetCurrencyTradeURL(t.Context(), asset.Spot, currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCurrencyTradeURL must reject an empty pair")
	_, err = e.GetCurrencyTradeURL(t.Context(), asset.Futures, currency.NewBTCUSDT())
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetCurrencyTradeURL must reject an asset Bybit does not trade")

	dated := currency.NewPairWithDelimiter("BTC", "USDZ26", "_")
	ex := marketReplyInstance(t, nil)
	require.NoError(t, ex.CurrencyPairs.Store(asset.Margin, &currency.PairStore{AssetEnabled: true, RequestFormat: &currency.PairFormat{Uppercase: true}, ConfigFormat: &currency.PairFormat{Uppercase: true, Delimiter: "_"}}), "Store must not error")
	_, err = ex.GetCurrencyTradeURL(t.Context(), asset.Margin, currency.NewBTCUSDT())
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetCurrencyTradeURL must reject an asset Bybit has no trade page for")
	ps, err := ex.CurrencyPairs.Get(asset.CoinMarginedFutures)
	require.NoError(t, err, "Get must not error")
	ps.RequestFormat = nil
	require.NoError(t, ex.CurrencyPairs.Store(asset.CoinMarginedFutures, ps), "Store must not error")
	_, err = ex.GetCurrencyTradeURL(t.Context(), asset.CoinMarginedFutures, dated)
	require.ErrorIs(t, err, currency.ErrPairFormatIsNil, "GetCurrencyTradeURL must report an asset without a request format")

	// A dated inverse contract's page is named for its length, which Bybit's instrument gives
	const datedInstrument = "/v5/market/instruments-info?category=inverse&limit=1000&symbol=BTCUSDZ26"
	for _, tc := range []struct {
		name  string
		reply string
		exp   string
		err   error
	}{
		{name: "instrument refused", reply: marketErrorReply, err: errAPIResponse},
		{
			// Bybit's instrument with its delivery time left out
			name: "contract without a delivery time", err: errInvalidContractLength,
			reply: `{"retCode":0,"retMsg":"OK","result":{"category":"inverse","list":[{"symbol":"BTCUSDZ26","contractType":"InverseFutures","status":"Trading","baseCoin":"BTC","quoteCoin":"USD","launchTime":"1781251200000","deliveryTime":"0","deliveryFeeRate":"0.0005","priceScale":"2","leverageFilter":{"minLeverage":"1","maxLeverage":"100.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.50","maxPrice":"9999999.00","tickSize":"0.50"},"lotSizeFilter":{"maxOrderQty":"5000000","minOrderQty":"1","qtyStep":"1","postOnlyMaxOrderQty":"5000000","maxMktOrderQty":"1000000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":0,"settleCoin":"BTC","copyTrading":"none","upperFundingRate":"0","lowerFundingRate":"0","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.05","priceLimitRatioY":"0.1"},"displayName":"BTCUSD1225","symbolType":"","forbidUplWithdrawal":false,"symbolId":2708,"fullName":"Bitcoin","marketRegion":"","underlyingTicker":"","tags":[]}],"nextPageCursor":""},"retExtInfo":{},"time":1791898186927}`,
		},
		{
			// Bybit's instrument with its launch moved to 91 days before its delivery; Bybit lists only 196 day contracts now
			name: "quarterly contract", exp: "https://www.bybit.com/trade/inverse/futures/BTCUSD_Q",
			reply: `{"retCode":0,"retMsg":"OK","result":{"category":"inverse","list":[{"symbol":"BTCUSDZ26","contractType":"InverseFutures","status":"Trading","baseCoin":"BTC","quoteCoin":"USD","launchTime":"1790323200000","deliveryTime":"1798185600000","deliveryFeeRate":"0.0005","priceScale":"2","leverageFilter":{"minLeverage":"1","maxLeverage":"100.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.50","maxPrice":"9999999.00","tickSize":"0.50"},"lotSizeFilter":{"maxOrderQty":"5000000","minOrderQty":"1","qtyStep":"1","postOnlyMaxOrderQty":"5000000","maxMktOrderQty":"1000000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":0,"settleCoin":"BTC","copyTrading":"none","upperFundingRate":"0","lowerFundingRate":"0","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.05","priceLimitRatioY":"0.1"},"displayName":"BTCUSD1225","symbolType":"","forbidUplWithdrawal":false,"symbolId":2708,"fullName":"Bitcoin","marketRegion":"","underlyingTicker":"","tags":[]}],"nextPageCursor":""},"retExtInfo":{},"time":1791898186927}`,
		},
		{
			name: "bi-quarterly contract", exp: "https://www.bybit.com/trade/inverse/futures/BTCUSD_BIQ",
			reply: `{"retCode":0,"retMsg":"OK","result":{"category":"inverse","list":[{"symbol":"BTCUSDZ26","contractType":"InverseFutures","status":"Trading","baseCoin":"BTC","quoteCoin":"USD","launchTime":"1781251200000","deliveryTime":"1798185600000","deliveryFeeRate":"0.0005","priceScale":"2","leverageFilter":{"minLeverage":"1","maxLeverage":"100.00","leverageStep":"0.01"},"priceFilter":{"minPrice":"0.50","maxPrice":"9999999.00","tickSize":"0.50"},"lotSizeFilter":{"maxOrderQty":"5000000","minOrderQty":"1","qtyStep":"1","postOnlyMaxOrderQty":"5000000","maxMktOrderQty":"1000000","minNotionalValue":"5"},"unifiedMarginTrade":true,"fundingInterval":0,"settleCoin":"BTC","copyTrading":"none","upperFundingRate":"0","lowerFundingRate":"0","isPreListing":false,"preListingInfo":null,"riskParameters":{"priceLimitRatioX":"0.05","priceLimitRatioY":"0.1"},"displayName":"BTCUSD1225","symbolType":"","forbidUplWithdrawal":false,"symbolId":2708,"fullName":"Bitcoin","marketRegion":"","underlyingTicker":"","tags":[]}],"nextPageCursor":""},"retExtInfo":{},"time":1791898186927}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := marketReplyInstance(t, map[string]string{datedInstrument: tc.reply}).GetCurrencyTradeURL(t.Context(), asset.CoinMarginedFutures, dated)
			require.ErrorIs(t, err, tc.err, "GetCurrencyTradeURL must return the expected error")
			assert.Equal(t, tc.exp, u, "GetCurrencyTradeURL should return the contract's trade page")
		})
	}

	ctx := t.Context()
	if !mockTests {
		ex := tradablePairsTestInstance(t)
		for _, a := range ex.GetAssetTypes(false) {
			t.Run("live "+a.String(), func(t *testing.T) {
				t.Parallel()
				pairs, err := ex.GetEnabledPairs(a)
				require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
				require.NotEmptyf(t, pairs, "GetEnabledPairs must return pairs for %s", a)
				u, err := ex.GetCurrencyTradeURL(ctx, a, pairs[0])
				require.NoErrorf(t, err, "GetCurrencyTradeURL must not error for %s", a)
				assert.Truef(t, strings.HasPrefix(u, tradeBaseURL), "GetCurrencyTradeURL should return a Bybit URL for %s, not %q", a, u)
			})
		}
		available, err := ex.GetAvailablePairs(asset.CoinMarginedFutures)
		require.NoError(t, err, "GetAvailablePairs must not error")
		i := slices.IndexFunc(available, func(p currency.Pair) bool { return !p.Quote.Equal(currency.USD) })
		require.NotEqual(t, -1, i, "Bybit must list a dated inverse contract")
		u, err := ex.GetCurrencyTradeURL(t.Context(), asset.CoinMarginedFutures, available[i])
		require.NoError(t, err, "GetCurrencyTradeURL must not error for a dated inverse contract")
		assert.Truef(t, strings.HasPrefix(u, tradeBaseURL+"trade/inverse/futures/"), "GetCurrencyTradeURL should return the dated inverse contract's page, not %q", u)
		return
	}

	// An inverse contract that has been delivered is no longer listed
	_, err = e.GetCurrencyTradeURL(t.Context(), asset.CoinMarginedFutures, currency.NewPairWithDelimiter("BTC", "USDM26", "_"))
	if !e.HTTPRecording {
		require.ErrorIs(t, err, currency.ErrCurrencyNotFound, "GetCurrencyTradeURL must report a dated inverse contract Bybit does not list")
	}
	for _, tc := range []struct {
		asset asset.Item
		pair  currency.Pair
		exp   string
	}{
		{asset: asset.Spot, pair: spotTradablePair, exp: "https://www.bybit.com/en/trade/spot/BTC/USDT"},
		{asset: asset.CoinMarginedFutures, pair: inverseTradablePair, exp: "https://www.bybit.com/trade/inverse/ADAUSD"},
		{asset: asset.CoinMarginedFutures, pair: currency.NewPairWithDelimiter("ADA", "USD", "_"), exp: "https://www.bybit.com/trade/inverse/ADAUSD"},
		{asset: asset.USDTMarginedFutures, pair: currency.NewPairWithDelimiter("10000LADYS", "USDT", "_"), exp: "https://www.bybit.com/trade/usdt/10000LADYSUSDT"},
		// A dated inverse contract's page is named for its length: Q for a quarter, BIQ for longer
		{asset: asset.CoinMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "USDH26", "_"), exp: "https://www.bybit.com/trade/inverse/futures/BTCUSD_BIQ"},
		{asset: asset.USDTMarginedFutures, pair: usdtMarginedTradablePair, exp: "https://www.bybit.com/trade/usdt/10000LADYSUSDT"},
		{asset: asset.USDCMarginedFutures, pair: usdcMarginedTradablePair, exp: "https://www.bybit.com/trade/futures/usdc/ETH-PERP"},
		{asset: asset.Options, pair: optionsTradablePair, exp: "https://www.bybit.com/trade/option/usdc/BTC"},
	} {
		for _, pair := range []currency.Pair{tc.pair, tc.pair.Lower()} {
			t.Run(tc.asset.String()+" "+pair.String(), func(t *testing.T) {
				t.Parallel()
				u, err := e.GetCurrencyTradeURL(ctx, tc.asset, pair)
				require.NoErrorf(t, err, "GetCurrencyTradeURL must not error for %s %s", tc.asset, pair)
				if !e.HTTPRecording {
					assert.Equalf(t, tc.exp, u, "GetCurrencyTradeURL should return the trade page of %s %s", tc.asset, pair)
				}
			})
		}
	}
}

// TestGenerateSubscriptions exercises generateSubscriptions
func TestGenerateSubscriptions(t *testing.T) {
	t.Parallel()

	t.Run("configured spot subscriptions", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.NewBTCUSDT()}, true), "StorePairs must not error")
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 200},
			{Enabled: true, Asset: asset.All, Channel: subscription.CandlesChannel, Interval: kline.FiveMin},
			{Enabled: true, Asset: asset.Spot, Channel: chanRetailPriceImprovementOrderbook},
			{Enabled: true, Asset: asset.USDTMarginedFutures, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.Spot, Channel: chanInsurancePool},
			// Channels with connections of their own are left to those, whatever asset they are configured for
			{Enabled: true, Asset: asset.All, Channel: ChannelEventOrderbook, Params: map[string]any{"symbol": "BTCUSDT-PRED"}},
			{Enabled: true, Asset: asset.Spot, Channel: ChannelRFQPublicTrades},
			{Enabled: true, Asset: asset.All, Channel: AdvancedEarnDualAssetsOffersChannel},
		}
		subs, err := ex.generateSubscriptions(t.Context())
		require.NoError(t, err, "generateSubscriptions must not error")
		for _, s := range subs {
			assert.Equal(t, asset.Spot, s.Asset, "the spot connection should only generate spot subscriptions")
		}
		assert.ElementsMatch(t, []string{"orderbook.200.BTCUSDT", "kline.5.BTCUSDT", "orderbook.rpi.BTCUSDT"}, subs.QualifiedChannels(), "generateSubscriptions should expand the spot topics")

		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel}}
		_, err = ex.generateSubscriptions(t.Context())
		require.ErrorIs(t, err, kline.ErrUnsupportedInterval, "generateSubscriptions must reject a subscription without a topic")
	})

	intervalLabel := func(t *testing.T, i kline.Interval) string {
		t.Helper()

		switch i {
		case kline.OneHour:
			return "60"
		default:
			require.Failf(t, "unsupported interval", "Interval must be explicitly handled in this test, got %s", i)
			return ""
		}
	}

	expectedChannel := func(t *testing.T, channel string) string {
		t.Helper()

		switch channel {
		case subscription.TickerChannel:
			return chanPublicTicker
		case subscription.OrderbookChannel:
			return chanOrderbook
		case subscription.AllTradesChannel:
			return chanPublicTrade
		case subscription.CandlesChannel:
			return chanKline
		default:
			require.Failf(t, "unsupported channel", "Channel must be explicitly handled in this test, got %s", channel)
			return ""
		}
	}

	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")

	e.Websocket.SetCanUseAuthenticatedEndpoints(true)
	subs, err := e.generateSubscriptions(t.Context())
	require.NoError(t, err, "generateSubscriptions must not error")
	require.NotEmpty(t, subs, "generateSubscriptions must return subscriptions")

	seenQualifiedChannels := make(common.Seen[string], len(subs))
	for _, sub := range subs {
		assert.NotEmpty(t, sub.QualifiedChannel, "QualifiedChannel should not be empty")
		assert.Len(t, sub.Pairs, 1, "Pairs should contain a single symbol per generated subscription")
		assert.Falsef(t, seenQualifiedChannels.CheckAndRecord(sub.QualifiedChannel), "QualifiedChannel should be unique, got duplicate %q", sub.QualifiedChannel)
	}

	expectedBaseSubscriptions := subscription.List{
		{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel},
		{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 50},
		{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel},
		{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.OneHour},
	}

	exp := subscription.List{}
	for _, baseSub := range expectedBaseSubscriptions {
		for _, a := range e.GetAssetTypes(true) {
			if !e.IsAssetWebsocketSupported(a) {
				continue
			}
			if baseSub.Asset != asset.All && baseSub.Asset != a {
				continue
			}

			pairs, err := e.GetEnabledPairs(a)
			require.NoErrorf(t, err, "GetEnabledPairs must not error for asset %s", a)
			pairFmt, err := e.GetPairFormat(a, true)
			require.NoErrorf(t, err, "GetPairFormat must not error for asset %s", a)
			pairs = common.SortStrings(pairs.Format(pairFmt))

			s := baseSub.Clone()
			s.Asset = a

			for i, p := range pairs {
				sub := s.Clone()
				switch sub.Channel {
				case subscription.CandlesChannel:
					sub.QualifiedChannel = fmt.Sprintf("%s.%s.%s", expectedChannel(t, sub.Channel), intervalLabel(t, sub.Interval), p)
				case subscription.OrderbookChannel:
					sub.QualifiedChannel = fmt.Sprintf("%s.%d.%s", expectedChannel(t, sub.Channel), sub.Levels, p)
				default:
					sub.QualifiedChannel = expectedChannel(t, sub.Channel) + "." + p.String()
				}
				sub.Pairs = pairs[i : i+1]
				exp = append(exp, sub)
			}
		}
	}

	testsubs.EqualLists(t, exp, subs)
}

func TestAuthSubscribe(t *testing.T) {
	t.Parallel()

	t.Run("disconnection protect topics", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			livePrivateSubscription(t, "dcp.future")
			return
		}
		ex := websocketTestInstance(t)
		conn := &FixtureConnection{}
		require.NoError(t, ex.authSubscribe(t.Context(), conn, subscription.List{{Channel: "dcp.future", Asset: asset.All}, {Channel: "dcp.spot", Asset: asset.All}}), "authSubscribe must not error")
		require.Len(t, conn.sent, 1, "authSubscribe must send one request")
		req, ok := conn.sent[0].(*SubscriptionRequest)
		require.True(t, ok, "authSubscribe must send a SubscriptionRequest")
		assert.Equal(t, []string{"dcp.future", "dcp.spot"}, req.Arguments, "the dcp topics should be sent as named")
	})

	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")
	require.NoError(t, e.authSubscribe(t.Context(), &FixtureConnection{}, subscription.List{}), "authSubscribe must not error without subscriptions")

	authsubs, err := e.generateAuthSubscriptions(t.Context())
	require.NoError(t, err, "generateAuthSubscriptions must not error")
	require.Empty(t, authsubs, "generateAuthSubscriptions must not return subs")

	e.Websocket.SetCanUseAuthenticatedEndpoints(true)
	authsubs, err = e.generateAuthSubscriptions(t.Context())
	require.NoError(t, err, "generateAuthSubscriptions must not error")
	require.NotEmpty(t, authsubs, "generateAuthSubscriptions must return subs")
	var positionSubscriptions subscription.List
	for _, sub := range authsubs {
		if sub.Channel == chanPositions {
			positionSubscriptions = append(positionSubscriptions, sub)
		}
	}
	require.Len(t, positionSubscriptions, 1, "position must have one all-in-one subscription")
	require.Empty(t, positionSubscriptions[0].Pairs, "all-in-one position subscription must not specify symbols")

	require.ErrorIs(t, e.authSubscribe(t.Context(), &FixtureConnection{reply: replySequence("")}, authsubs), errFixtureSend, "authSubscribe must return the error of a request that fails")
	require.NoError(t, e.authSubscribe(t.Context(), &FixtureConnection{}, authsubs), "authSubscribe must not error")
	require.ErrorIs(t, e.authUnsubscribe(t.Context(), &FixtureConnection{reply: replySequence("")}, authsubs), errFixtureSend, "authUnsubscribe must return the error of a request that fails")
	require.NoError(t, e.authUnsubscribe(t.Context(), &FixtureConnection{}, authsubs), "authUnsubscribe must not error")
}

// orderFixtures holds the details of the orders testdata/http.json records, as the shared exchange reports them
type orderFixtures struct {
	spotPartial, spotNew, spotTakeProfitStopLoss, spotFilledByValue, spotCancelled        order.Detail
	spotDelistedNew, spotDelistedCancelled                                                order.Detail
	linearTakeProfit, linearDatedPartial, linearFilled, linearCancelled, linearInfoFilled order.Detail
	usdcNew, usdcFilled, inversePartial, inverseFilled, optionPartial, optionFilled       order.Detail
}

// newOrderFixtures returns the details of the orders testdata/http.json records. Linear and spot orders report their
// fees per coin in cumFeeDetail, which orders from before it lack; inverse and option orders report theirs in
// cumExecFee, in the coin they settle in
func newOrderFixtures(tb testing.TB) *orderFixtures {
	tb.Helper()
	ladys := currency.NewPair(currency.NewCode("10000LADYS"), currency.USDT)
	option := currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-")
	o := &orderFixtures{
		spotPartial: order.Detail{
			Exchange: e.Name, OrderID: "1321003749386327552", ClientOrderID: "spot-test-01", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
			Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel, Price: 15600, Amount: 0.1,
			AverageExecutedPrice: 15600, ExecutedAmount: 0.04, RemainingAmount: 0.06, Cost: 624, CostAsset: currency.USDT,
			Date: time.UnixMilli(1684738540559), LastUpdated: time.UnixMilli(1684738540561),
		},
		spotNew: order.Detail{
			Exchange: e.Name, OrderID: "1321003749386327553", ClientOrderID: "spot-test-02", Pair: currency.NewPairWithDelimiter("ETH", "USDT", "_"), AssetType: asset.Spot,
			Type: order.Limit, Side: order.Sell, Status: order.New, TimeInForce: order.GoodTillCancel, Price: 1900, Amount: 0.5, RemainingAmount: 0.5,
			CostAsset: currency.USDT, Date: time.UnixMilli(1684738600000), LastUpdated: time.UnixMilli(1684738600000),
		},
		spotTakeProfitStopLoss: order.Detail{
			Exchange: e.Name, OrderID: "1321003749386327560", ClientOrderID: "spot-test-04", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
			Type: order.StopLimit, Side: order.Sell, Status: order.Pending, TimeInForce: order.GoodTillCancel, Price: 16500, Amount: 0.05, TriggerPrice: 16400,
			RemainingAmount: 0.05, CostAsset: currency.USDT, Date: time.UnixMilli(1684738700000), LastUpdated: time.UnixMilli(1684738700000),
		},
		// A spot market buy sized by value holds its quote amount in qty, and the base amount it bought in cumExecQty
		spotFilledByValue: order.Detail{
			Exchange: e.Name, OrderID: "1321003749386327570", ClientOrderID: "spot-test-05", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
			Type: order.Market, Side: order.Buy, Status: order.Filled, TimeInForce: order.ImmediateOrCancel, Amount: 0.00096, QuoteAmount: 25,
			AverageExecutedPrice: 26040.57, ExecutedAmount: 0.00096, Cost: 24.9989472, CostAsset: currency.USDT,
			Date: time.UnixMilli(1693087635000), LastUpdated: time.UnixMilli(1693087635012),
		},
		spotCancelled: order.Detail{
			Exchange: e.Name, OrderID: "1321003749386327571", ClientOrderID: "spot-test-06", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"), AssetType: asset.Spot,
			Type: order.Limit, Side: order.Sell, Status: order.Cancelled, TimeInForce: order.GoodTillCancel, Price: 27000, Amount: 0.01, RemainingAmount: 0.01, CostAsset: currency.USDT,
			Date: time.UnixMilli(1693087700000), LastUpdated: time.UnixMilli(1693091300000),
		},
		// One order on MKRUSDT, which Bybit no longer lists, open and then cancelled
		spotDelistedNew: order.Detail{
			Exchange: e.Name, OrderID: "1321003749386327554", ClientOrderID: "spot-test-03", Pair: currency.NewPairWithDelimiter("MKR", "USDT", "_"), AssetType: asset.Spot,
			Type: order.Limit, Side: order.Buy, Status: order.New, TimeInForce: order.GoodTillCancel, Price: 1300, Amount: 0.1, RemainingAmount: 0.1,
			CostAsset: currency.USDT, Date: time.UnixMilli(1684738650000), LastUpdated: time.UnixMilli(1684738650000),
		},
		spotDelistedCancelled: order.Detail{
			Exchange: e.Name, OrderID: "1321003749386327554", ClientOrderID: "spot-test-03", Pair: currency.NewPairWithDelimiter("MKR", "USDT", "_"), AssetType: asset.Spot,
			Type: order.Limit, Side: order.Buy, Status: order.Cancelled, TimeInForce: order.GoodTillCancel, Price: 1300, Amount: 0.1, RemainingAmount: 0.1,
			CostAsset: currency.USDT, Date: time.UnixMilli(1684738650000), LastUpdated: time.UnixMilli(1684738650000),
		},
		linearTakeProfit: order.Detail{
			Exchange: e.Name, OrderID: "fd4300ae-7847-404e-b947-b46980a4d140", ClientOrderID: "test-000005", Pair: ladys, AssetType: asset.USDTMarginedFutures,
			Type: order.TakeProfitLimit, Side: order.Sell, Status: order.Pending, TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 0.0005, Amount: 100000,
			TriggerPrice: 0.00049, RemainingAmount: 100000, CostAsset: currency.USDT, SettlementCurrency: currency.USDT,
			Date: time.UnixMilli(1693086704500), LastUpdated: time.UnixMilli(1693086704500),
		},
		// A dated USDT margined contract keeps its expiry in the quote of its pair
		linearDatedPartial: order.Detail{
			Exchange: e.Name, OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f30", ClientOrderID: "test-000006", Pair: currency.NewPairWithDelimiter("BTC", "USDT-25DEC26", "_"),
			AssetType: asset.USDTMarginedFutures, Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel, Price: 84000,
			Amount: 0.01, AverageExecutedPrice: 84000, ExecutedAmount: 0.005, RemainingAmount: 0.005, Cost: 420, CostAsset: currency.USDT,
			SettlementCurrency: currency.USDT, Date: time.UnixMilli(1791884000000), LastUpdated: time.UnixMilli(1791884060000),
		},
		linearFilled: order.Detail{
			Exchange: e.Name, OrderID: "c1956690-b731-4191-97c0-94b00422231b", ClientOrderID: "linear-002", Pair: currency.NewPairWithDelimiter("BTC", "USDT", "_"),
			AssetType: asset.USDTMarginedFutures, Type: order.Limit, Side: order.Buy, Status: order.Filled, TimeInForce: order.GoodTillCancel, Price: 81000,
			Amount: 0.02, AverageExecutedPrice: 81000, ExecutedAmount: 0.02, Cost: 1620, CostAsset: currency.USDT, SettlementCurrency: currency.USDT,
			Date: time.UnixMilli(1788429600000), LastUpdated: time.UnixMilli(1788429601200),
		},
		linearCancelled: order.Detail{
			Exchange: e.Name, OrderID: "0b9f2a6e-34d1-4e8a-9f0c-6d2e1a7b5c43", ClientOrderID: "linear-003", Pair: ladys, AssetType: asset.USDTMarginedFutures,
			Type: order.Limit, Side: order.Buy, Status: order.Cancelled, TimeInForce: order.GoodTillCancel, Price: 0.0004, Amount: 200000, RemainingAmount: 200000,
			CostAsset: currency.USDT, SettlementCurrency: currency.USDT, Date: time.UnixMilli(1788912000000), LastUpdated: time.UnixMilli(1788915600000),
		},
		linearInfoFilled: order.Detail{
			Exchange: e.Name, OrderID: "e5bcd3f2-8a41-4c7d-b5e9-2f3a6c8d1b07", ClientOrderID: "linear-004", Pair: ladys, AssetType: asset.USDTMarginedFutures,
			Type: order.Market, Side: order.Buy, Status: order.Filled, TimeInForce: order.ImmediateOrCancel, Price: 0.000415, Amount: 237600,
			AverageExecutedPrice: 0.000415, ExecutedAmount: 237600, Cost: 98.604, CostAsset: currency.USDT, SettlementCurrency: currency.USDT,
			Date: time.UnixMilli(1693086704010), LastUpdated: time.UnixMilli(1693086704012),
		},
		usdcNew: order.Detail{
			Exchange: e.Name, OrderID: "9a3c6f8e-5d21-4b7a-8c3e-1f2d4a6b8c90", ClientOrderID: "usdc-001", Pair: currency.NewPairWithDelimiter("ETH", "PERP", "-"),
			AssetType: asset.USDCMarginedFutures, Type: order.Limit, Side: order.Buy, Status: order.New, TimeInForce: order.GoodTillCancel, Price: 2600,
			Amount: 0.5, RemainingAmount: 0.5, CostAsset: currency.USDC, SettlementCurrency: currency.USDC,
			Date: time.UnixMilli(1705017413000), LastUpdated: time.UnixMilli(1705017413000),
		},
		usdcFilled: order.Detail{
			Exchange: e.Name, OrderID: "3e7d9b1a-6c4f-4e2b-a8d5-7f9c1e3b5a24", ClientOrderID: "usdc-002", Pair: currency.NewPairWithDelimiter("ETH", "PERP", "-"),
			AssetType: asset.USDCMarginedFutures, Type: order.Limit, Side: order.Sell, Status: order.Filled, TimeInForce: order.GoodTillCancel, Price: 1585,
			Amount: 0.7, AverageExecutedPrice: 1585, ExecutedAmount: 0.7, Cost: 1109.5, CostAsset: currency.USDC, SettlementCurrency: currency.USDC,
			Date: time.UnixMilli(1697489879000), LastUpdated: time.UnixMilli(1697489879598),
		},
		inversePartial: order.Detail{
			Exchange: e.Name, OrderID: "8e1a2b3c-4d5e-4f60-8172-93a4b5c6d7e8", ClientOrderID: "inverse-001", Pair: currency.NewPairWithDelimiter("ADA", "USD", "_"),
			AssetType: asset.CoinMarginedFutures, Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel,
			Price: 0.5, Amount: 100, AverageExecutedPrice: 0.5, ExecutedAmount: 50, RemainingAmount: 50, Cost: 100, CostAsset: currency.ADA,
			SettlementCurrency: currency.ADA, Date: time.UnixMilli(1704941124000), LastUpdated: time.UnixMilli(1704941125000),
		},
		inverseFilled: order.Detail{
			Exchange: e.Name, OrderID: "2c4e6a8b-1d3f-4a5c-9e7b-0f1a2b3c4d5e", ClientOrderID: "inverse-002", Pair: currency.NewPairWithDelimiter("ADA", "USD", "_"),
			AssetType: asset.CoinMarginedFutures, Type: order.Market, Side: order.Buy, Status: order.Filled, TimeInForce: order.ImmediateOrCancel,
			Price: 0.2617, Amount: 234, AverageExecutedPrice: 0.2617, ExecutedAmount: 234, Cost: 894.1536, CostAsset: currency.ADA,
			SettlementCurrency: currency.ADA, Date: time.UnixMilli(1693086264000), LastUpdated: time.UnixMilli(1693086264683),
		},
		optionPartial: order.Detail{
			Exchange: e.Name, OrderID: "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a", ClientOrderID: "option-test-001", Pair: option, AssetType: asset.Options,
			Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel, Price: 3500, Amount: 0.5,
			AverageExecutedPrice: 3500, ExecutedAmount: 0.3, RemainingAmount: 0.2, Cost: 1050, CostAsset: currency.USDC, SettlementCurrency: currency.USDC,
			Date: time.UnixMilli(1731900000000), LastUpdated: time.UnixMilli(1731900005000),
		},
		optionFilled: order.Detail{
			Exchange: e.Name, OrderID: "7cb8afae-d5cc-5833-ad14-6d6dc08c3d32", ClientOrderID: "option-test-002", Pair: option, AssetType: asset.Options,
			Type: order.Limit, Side: order.Buy, Status: order.Filled, TimeInForce: order.ImmediateOrCancel, Price: 35, Amount: 0.02,
			AverageExecutedPrice: 35, ExecutedAmount: 0.02, Cost: 0.7, CostAsset: currency.USDC, SettlementCurrency: currency.USDC,
			Date: time.UnixMilli(1692943393000), LastUpdated: time.UnixMilli(1692943393092),
		},
	}
	o.spotPartial.SetFees(mustFees(tb, order.FeeAmount{Currency: currency.BTC, Amount: 0.00004}, order.FeeAmount{Currency: currency.MNT, Amount: 0.00242968}))
	o.spotNew.SetFees(mustFees(tb))
	o.spotFilledByValue.SetFees(mustFees(tb, order.FeeAmount{Currency: currency.BTC, Amount: 0.00000096}))
	o.spotCancelled.SetFees(mustFees(tb))
	o.spotDelistedNew.SetFees(mustFees(tb))
	o.spotDelistedCancelled.SetFees(mustFees(tb))
	o.linearTakeProfit.SetFees(mustFees(tb).WithFeeAsset(currency.USDT))
	o.linearDatedPartial.SetFees(mustFees(tb, order.FeeAmount{Currency: currency.USDT, Amount: 0.231}).WithFeeAsset(currency.USDT))
	o.linearFilled.SetFees(mustFees(tb, order.FeeAmount{Currency: currency.USDT, Amount: 0.324}).WithFeeAsset(currency.USDT))
	o.linearCancelled.SetFees(mustFees(tb).WithFeeAsset(currency.USDT))
	o.linearInfoFilled.SetFees(mustFees(tb, order.FeeAmount{Currency: currency.USDT, Amount: 0.0542322}).WithFeeAsset(currency.USDT))
	o.usdcNew.SetFees(mustFees(tb).WithFeeAsset(currency.USDC))
	o.usdcFilled.SetFees(mustFees(tb, order.FeeAmount{Currency: currency.USDC, Amount: 0.61022}).WithFeeAsset(currency.USDC))
	o.inversePartial.SetFees(mustFees(tb, order.FeeAmount{Currency: currency.ADA, Amount: 0.055}))
	o.inverseFilled.SetFees(mustFees(tb, order.FeeAmount{Currency: currency.ADA, Amount: 0.49177448}))
	o.optionPartial.SetFees(mustFees(tb, order.FeeAmount{Currency: currency.USDC, Amount: 0.6}))
	o.optionFilled.SetFees(mustFees(tb, order.FeeAmount{Currency: currency.USDC, Amount: 0.0003}))
	return o
}

// restReplyTestInstance returns an exchange of its own whose REST requests a local server answers, mock and live alike:
// a request to a path in replies gets that path's reply, and any other request Bybit's refusal for want of permission
func restReplyTestInstance(t *testing.T, replies map[string]string) *Exchange {
	t.Helper()
	ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		reply, ok := replies[r.URL.Path]
		if !ok {
			reply = `{"retCode":10005,"retMsg":"Permission denied, please check your API key permissions.","result":{},"retExtInfo":{},"time":1760000000000}`
		}
		_, err := fmt.Fprint(w, reply)
		assert.NoError(t, err, "writing the reply should not error")
	})
	// The replies are local, so throttling protects nothing
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	return ex
}

// noRequestFormatTestInstance returns an exchange of its own that holds asset a's pairs without the request format that
// Bybit symbols are written in
func noRequestFormatTestInstance(t *testing.T, a asset.Item) *Exchange {
	t.Helper()
	ex := testInstance(t)
	ps, err := ex.CurrencyPairs.Get(a)
	require.NoErrorf(t, err, "Get must not error for %s", a)
	ps.RequestFormat = nil
	require.NoErrorf(t, ex.CurrencyPairs.Store(a, ps), "Store must not error for %s", a)
	return ex
}

// storeTestInstance returns an exchange of its own, named for the test, for tests that read or write the global ticker,
// orderbook or order limit stores. Live, it holds the tradable pairs ensureTradablePairs loads
func storeTestInstance(t *testing.T) *Exchange {
	t.Helper()
	ensureTradablePairs(t)
	ex := testInstance(t)
	if !mockTests {
		testexch.UpdatePairsOnce(t, ex)
	}
	ex.Name = t.Name()
	return ex
}

// tradablePairsTestInstance returns an exchange of its own, named for the test, holding the tradable pairs Bybit lists:
// those the fixtures record, or the live ones
func tradablePairsTestInstance(t *testing.T) *Exchange {
	t.Helper()
	ex := testInstance(t)
	testexch.UpdatePairsOnce(t, ex)
	ex.Name = t.Name()
	return ex
}

func newInstrumentInfoTestExchange(t *testing.T, name, category string, responses map[string][]InstrumentInfo, queries *[]url.Values) *Exchange {
	t.Helper()

	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = name

	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method, "Request method should be GET")
		if r.URL.Path == "/v5/market/option-base-coins" {
			assert.Equal(t, "0", r.URL.Query().Get("underlyingType"), "Option base coins should be requested for crypto underlyings")
			var coins []string
			for baseCoin := range responses {
				if baseCoin != "" {
					coins = append(coins, `{"baseCoin":"`+baseCoin+`","quoteCoin":"USDT","settleCoin":"USDT","hasSymbol":1,"underlyingType":0}`)
				}
			}
			_, err := w.Write([]byte(`{"retCode":0,"retMsg":"OK","result":{"list":[` + strings.Join(coins, ",") + `]},"retExtInfo":{},"time":1760000000000}`))
			assert.NoError(t, err, "Writing the option base coins response should not error")
			return
		}
		assert.Equal(t, "/v5/market/instruments-info", r.URL.Path, "Request path should be the instruments info endpoint")

		query := r.URL.Query()
		*queries = append(*queries, query)

		payload := map[string]any{
			"retCode": 0,
			"retMsg":  "OK",
			"result": map[string]any{
				"category":       category,
				"list":           instrumentInfoResponseList(responses[query.Get("baseCoin")]),
				"nextPageCursor": "",
			},
			"retExtInfo": map[string]any{},
			"time":       time.Now().UnixMilli(),
		}

		w.WriteHeader(http.StatusOK)
		err := json.NewEncoder(w).Encode(payload)
		assert.NoError(t, err, "Encoding the instruments info response should not error")
	}))

	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")

	return ex
}

func newOptionInstrumentInfo(symbol, status string) InstrumentInfo {
	info := InstrumentInfo{
		Symbol:      symbol,
		BaseCoin:    currency.BTC,
		Status:      status,
		OptionsType: "Call",
	}
	info.PriceFilter.MinPrice = 1
	info.PriceFilter.MaxPrice = 1_000_000
	info.PriceFilter.TickSize = 0.1
	info.LotSizeFilter.MinOrderQuantity = 0.1
	info.LotSizeFilter.MaxOrderQuantity = 10
	info.LotSizeFilter.QuantityStep = 0.1
	info.LotSizeFilter.BasePrecision = 0.1
	info.LotSizeFilter.QuotePrecision = 0.1
	info.LotSizeFilter.MinOrderAmount = 1
	info.LotSizeFilter.MaxOrderAmount = 1_000_000
	info.LotSizeFilter.MinNotionalValue = 1
	return info
}

func instrumentInfoResponseList(infos []InstrumentInfo) []map[string]any {
	response := make([]map[string]any, 0, len(infos))
	for i := range infos {
		response = append(response, map[string]any{
			"symbol":      infos[i].Symbol,
			"optionsType": infos[i].OptionsType,
			"status":      infos[i].Status,
			"baseCoin":    infos[i].BaseCoin,
			"priceFilter": map[string]any{
				"minPrice": infos[i].PriceFilter.MinPrice.Float64(),
				"maxPrice": infos[i].PriceFilter.MaxPrice.Float64(),
				"tickSize": infos[i].PriceFilter.TickSize.Float64(),
			},
			"lotSizeFilter": map[string]any{
				"minOrderQty":      infos[i].LotSizeFilter.MinOrderQuantity.Float64(),
				"maxOrderQty":      infos[i].LotSizeFilter.MaxOrderQuantity.Float64(),
				"qtyStep":          infos[i].LotSizeFilter.QuantityStep.Float64(),
				"basePrecision":    infos[i].LotSizeFilter.BasePrecision.Float64(),
				"quotePrecision":   infos[i].LotSizeFilter.QuotePrecision.Float64(),
				"minOrderAmt":      infos[i].LotSizeFilter.MinOrderAmount.Float64(),
				"maxOrderAmt":      infos[i].LotSizeFilter.MaxOrderAmount.Float64(),
				"minNotionalValue": infos[i].LotSizeFilter.MinNotionalValue.Float64(),
			},
		})
	}
	return response
}

func assertOptionsInstrumentQueries(t *testing.T, queries []url.Values, caller string, baseCoins ...string) {
	t.Helper()

	require.Len(t, queries, len(baseCoins), caller+" must query every option base coin")

	requestedBaseCoins := make([]string, 0, len(queries))
	for _, query := range queries {
		requestedBaseCoins = append(requestedBaseCoins, query.Get("baseCoin"))
		assert.Equal(t, cOption, query.Get("category"), caller+" should request the option category")
		assert.Equal(t, tradingStatus, query.Get("status"), caller+" should request trading option instruments")
		assert.Equal(t, "1000", query.Get("limit"), caller+" should request the expected page size")
	}

	assert.ElementsMatch(t, baseCoins, requestedBaseCoins, caller+" should query every option base coin exactly once")
}

func TestOrderTypeFromString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderType string
		exp       order.Type
		err       error
	}{
		{orderType: "Market", exp: order.Market},
		{orderType: "Limit", exp: order.Limit},
		{orderType: "UNKNOWN", exp: order.UnknownType},
		{orderType: "Block trade Roll Back", exp: order.UnknownType},
		{orderType: "Block trade-Limit", exp: order.Limit},
		{orderType: "", exp: order.UnknownType, err: order.ErrUnrecognisedOrderType},
		{orderType: "Block trade", exp: order.UnknownType, err: order.ErrUnrecognisedOrderType},
	} {
		t.Run(strconv.Quote(tc.orderType), func(t *testing.T) {
			t.Parallel()
			got, err := orderTypeFromString(tc.orderType)
			assert.ErrorIsf(t, err, tc.err, "orderTypeFromString should return the expected error for order type %q", tc.orderType)
			assert.Equalf(t, tc.exp, got, "orderTypeFromString should return the order type of %q", tc.orderType)
		})
	}
}

func TestQuoteSized(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		asset      asset.Item
		orderType  string
		side       string
		marketUnit string
		exp        bool
	}{
		// A spot market buy is sized by value unless its unit is the base coin, and a sell by quantity unless it is the
		// quote coin
		{asset: asset.Spot, orderType: "Market", side: sideBuy, exp: true},
		{asset: asset.Spot, orderType: "Market", side: sideBuy, marketUnit: "quoteCoin", exp: true},
		{asset: asset.Spot, orderType: "Market", side: sideBuy, marketUnit: "baseCoin"},
		{asset: asset.Spot, orderType: "Market", side: sideSell},
		{asset: asset.Spot, orderType: "Market", side: sideSell, marketUnit: "quoteCoin", exp: true},
		{asset: asset.Spot, orderType: "Market", side: sideSell, marketUnit: "baseCoin"},
		// Limit orders and derivatives are sized by quantity, whatever market unit they report
		{asset: asset.Spot, orderType: "Limit", side: sideBuy},
		{asset: asset.Spot, orderType: "Limit", side: sideSell},
		{asset: asset.Spot, orderType: "Limit", side: sideBuy, marketUnit: "quoteCoin"},
		{asset: asset.USDTMarginedFutures, orderType: "Market", side: sideSell, marketUnit: "quoteCoin"},
		{asset: asset.USDTMarginedFutures, orderType: "Market", side: sideBuy},
		{asset: asset.USDCMarginedFutures, orderType: "Market", side: sideBuy},
		{asset: asset.CoinMarginedFutures, orderType: "Market", side: sideBuy},
		{asset: asset.Options, orderType: "Market", side: sideBuy},
	} {
		t.Run(fmt.Sprintf("%s %s %s with market unit %q", tc.asset, tc.orderType, tc.side, tc.marketUnit), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, quoteSized(tc.asset, tc.orderType, tc.side, tc.marketUnit), "quoteSized should report whether a %s %s %s order with market unit %q is sized by value", tc.asset, tc.orderType, tc.side, tc.marketUnit)
		})
	}
}

func TestOrderRemaining(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		detail order.Detail
		exp    float64
	}{
		{name: "open order", detail: order.Detail{Status: order.PartiallyFilled, Amount: 0.1, ExecutedAmount: 0.04, RemainingAmount: 0.06}, exp: 0.06},
		{name: "filled order", detail: order.Detail{Status: order.Filled, Amount: 0.5, ExecutedAmount: 0.5}},
		{name: "filled order without its executed amount", detail: order.Detail{Status: order.Filled, Amount: 0.5}},
		{name: "cancelled order", detail: order.Detail{Status: order.Cancelled, Amount: 0.5}, exp: 0.5},
		{name: "order cancelled part filled", detail: order.Detail{Status: order.Cancelled, Amount: 0.5, ExecutedAmount: 0.3}, exp: 0.2},
		{name: "order cancelled part filled reporting what it never executed", detail: order.Detail{Status: order.Cancelled, Amount: 0.1, ExecutedAmount: 0.04, RemainingAmount: 0.06}, exp: 0.06},
		{name: "rejected order", detail: order.Detail{Status: order.Rejected, Amount: 0.5}, exp: 0.5},
		{name: "order closing a whole position cancelled part filled", detail: order.Detail{Status: order.Cancelled, ReduceOnly: true, ExecutedAmount: 0.1}},
		{name: "fill or kill order cancelled", detail: order.Detail{Status: order.Cancelled, TimeInForce: order.FillOrKill, Amount: 0.25}, exp: 0.25},
		{name: "post-only order cancelled part filled", detail: order.Detail{Status: order.Cancelled, TimeInForce: order.PostOnly, Amount: 0.5, ExecutedAmount: 0.125}, exp: 0.375},
		{name: "OCO order deactivated before it triggered", detail: order.Detail{Type: order.OCO, Status: order.Cancelled, Amount: 0.02}, exp: 0.02},
		{name: "order reporting more executed than its amount", detail: order.Detail{Status: order.Cancelled, Amount: 0.09, ExecutedAmount: 0.1}},
		{name: "spot order cancelled part filled", detail: order.Detail{Status: order.PartiallyFilledCancelled, Amount: 0.1, ExecutedAmount: 0.05}, exp: 0.05},
		{name: "spot market buy by value cancelled part filled", detail: order.Detail{Status: order.PartiallyFilledCancelled, Amount: 0.0005, QuoteAmount: 25, ExecutedAmount: 0.0005}},
		{name: "spot market sell by value cancelled part filled", detail: order.Detail{Side: order.Sell, Status: order.PartiallyFilledCancelled, Amount: 0.00096, QuoteAmount: 50, ExecutedAmount: 0.00096, Cost: 24.9989472}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, orderRemaining(&tc.detail), "orderRemaining should return what is left of the %s", tc.name)
		})
	}
}

func TestConditionalOrderType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderType     order.Type
		stopOrderType string
		exp           order.Type
	}{
		{orderType: order.Limit, exp: order.Limit},
		{orderType: order.Market, stopOrderType: "UNKNOWN", exp: order.Market},
		{orderType: order.Market, stopOrderType: "Stop", exp: order.StopMarket},
		{orderType: order.Limit, stopOrderType: "Stop", exp: order.StopLimit},
		{orderType: order.Limit, stopOrderType: "tpslOrder", exp: order.StopLimit},
		{orderType: order.Market, stopOrderType: "tpslOrder", exp: order.StopMarket},
		{orderType: order.UnknownType, stopOrderType: "Stop", exp: order.Stop},
		{orderType: order.Market, stopOrderType: "StopLoss", exp: order.StopMarket},
		{orderType: order.Limit, stopOrderType: "PartialStopLoss", exp: order.StopLimit},
		{orderType: order.Market, stopOrderType: "TakeProfit", exp: order.TakeProfitMarket},
		{orderType: order.Limit, stopOrderType: "TakeProfit", exp: order.TakeProfitLimit},
		{orderType: order.Limit, stopOrderType: "PartialTakeProfit", exp: order.TakeProfitLimit},
		{orderType: order.Market, stopOrderType: "PartialTakeProfit", exp: order.TakeProfitMarket},
		{orderType: order.UnknownType, stopOrderType: "TakeProfit", exp: order.TakeProfit},
		{orderType: order.Market, stopOrderType: "TrailingStop", exp: order.TrailingStop},
		{orderType: order.Limit, stopOrderType: "OcoOrder", exp: order.OCO},
		{orderType: order.Market, stopOrderType: "OcoOrder", exp: order.OCO},
		{orderType: order.Market, stopOrderType: "BidirectionalTpslOrder", exp: order.OCO},
		{orderType: order.Limit, stopOrderType: "BidirectionalTpslOrder", exp: order.OCO},
		{orderType: order.Market, stopOrderType: "MmRateClose", exp: order.StopMarket},
	} {
		t.Run(fmt.Sprintf("%s %q", tc.orderType, tc.stopOrderType), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, conditionalOrderType(tc.orderType, tc.stopOrderType), "conditionalOrderType should map a %s %q order", tc.orderType, tc.stopOrderType)
		})
	}
}

func TestSubmittedOrderType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderType    order.Type
		triggerPrice float64
		exp          order.Type
	}{
		{orderType: order.Limit, exp: order.Limit},
		{orderType: order.Market, exp: order.Market},
		// A limit or market order with a trigger price is placed as a conditional order
		{orderType: order.Limit, triggerPrice: 90000, exp: order.StopLimit},
		{orderType: order.Market, triggerPrice: 90000, exp: order.StopMarket},
		{orderType: order.StopLimit, triggerPrice: 90000, exp: order.StopLimit},
		{orderType: order.StopMarket, triggerPrice: 90000, exp: order.StopMarket},
		{orderType: order.Stop, triggerPrice: 90000, exp: order.StopMarket},
	} {
		t.Run(fmt.Sprintf("%s with trigger price %v", tc.orderType, tc.triggerPrice), func(t *testing.T) {
			t.Parallel()
			got := submittedOrderType(&order.Submit{Type: tc.orderType, TriggerPrice: tc.triggerPrice})
			assert.Equalf(t, tc.exp, got, "submittedOrderType should return the type a %s order with trigger price %v reads back as", tc.orderType, tc.triggerPrice)
		})
	}
}
