package binance

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestCoinMarginedFuturesOrderResponseUnmarshal(t *testing.T) {
	t.Parallel()
	const inp = `
{
  "orderId": 18662274680,
  "symbol": "ETHUSD_PERP",
  "pair": "ETHUSD",
  "status": "NEW",
  "clientOrderId": "customID",
  "price": "4096.5",
  "origQty": "8.25",
  "executedQty": "4.125",
  "cumQty": "32.75",
  "timeInForce": "GTC",
  "type": "LIMIT",
  "reduceOnly": true,
  "closePosition": true,
  "side": "BUY",
  "positionSide": "BOTH",
  "stopPrice": "2048.5",
  "workingType": "CONTRACT_PRICE",
  "priceProtect": true,
  "origType": "MARKET",
  "updateTime": 1635931801320,
  "activatePrice": "64.25",
  "priceRate": "32.5",
  "priceMatch": "OPPONENT",
  "selfTradePreventionMode": "EXPIRE_MAKER"
}
`

	var x CoinMarginedFuturesOrderResponse
	require.NoError(t, json.Unmarshal([]byte(inp), &x), "Unmarshal must not error")
	exp := CoinMarginedFuturesOrderResponse{
		OrderID:                 18662274680,
		Symbol:                  "ETHUSD_PERP",
		Pair:                    "ETHUSD",
		Status:                  "NEW",
		ClientOrderID:           "customID",
		Price:                   4096.5,
		OriginalQuantity:        8.25,
		ExecutedQuantity:        4.125,
		CumulativeQuantity:      32.75,
		TimeInForce:             "GTC",
		OrderType:               "LIMIT",
		ReduceOnly:              true,
		ClosePosition:           true,
		StopPrice:               2048.5,
		Side:                    "BUY",
		PositionSide:            "BOTH",
		WorkingType:             "CONTRACT_PRICE",
		PriceProtect:            true,
		OriginalType:            "MARKET",
		UpdateTime:              types.Time(time.UnixMilli(1635931801320)),
		ActivatePrice:           64.25,
		PriceRate:               32.5,
		PriceMatch:              "OPPONENT",
		SelfTradePreventionMode: "EXPIRE_MAKER",
	}
	assert.Equal(t, exp, x, "CoinMarginedFuturesOrderResponse should unmarshal correctly")

	var rejected CoinMarginedFuturesBatchOrderResponse
	require.NoError(t, json.Unmarshal([]byte(`{"code":-2022,"msg":"ReduceOnly Order is rejected."}`), &rejected), "Unmarshal must not error for a rejected batch entry")
	assert.Equal(t, CoinMarginedFuturesBatchOrderResponse{Code: -2022, Message: "ReduceOnly Order is rejected."}, rejected, "a rejected batch entry should be distinguishable from a zero-valued success")
}

func TestNotionalBracketResponseUnmarshal(t *testing.T) {
	t.Parallel()
	const inp = `
{
  "pair": "BTCUSD",
  "brackets": [
    {
      "bracket": 1,
      "initialLeverage": 125,
      "qtyCap": 50.5,
      "qtylFloor": 2.25,
      "maintMarginRatio": 0.004,
      "cum": 8.75
    }
  ]
}
`

	var x NotionalBracketResponse
	require.NoError(t, json.Unmarshal([]byte(inp), &x), "Unmarshal must not error")
	exp := NotionalBracketResponse{
		Pair: "BTCUSD",
		Brackets: []NotionalBracket{{
			Bracket:                1,
			InitialLeverage:        125,
			QuantityCap:            50.5,
			QuantityFloor:          2.25,
			MaintenanceMarginRatio: 0.004,
			Cumulative:             8.75,
		}},
	}
	assert.Equal(t, exp, x, "NotionalBracketResponse should unmarshal correctly")
}

func TestBatchCancelOrderDataUnmarshal(t *testing.T) {
	t.Parallel()
	const inp = `
[
  {
    "clientOrderId": "myOrder1",
    "cumQty": "3.5",
    "executedQty": "4.25",
    "orderId": 283194212,
    "origQty": "11.75",
    "price": "9100.5",
    "reduceOnly": true,
    "side": "BUY",
    "positionSide": "BOTH",
    "status": "CANCELED",
    "stopPrice": "9300.25",
    "closePosition": true,
    "symbol": "BTCUSD_200925",
    "pair": "BTCUSD",
    "timeInForce": "GTC",
    "type": "TRAILING_STOP_MARKET",
    "origType": "TRAILING_STOP_MARKET",
    "activatePrice": "9020.125",
    "priceRate": "0.3",
    "updateTime": 1571110484038,
    "workingType": "CONTRACT_PRICE",
    "priceProtect": true,
    "priceMatch": "NONE",
    "selfTradePreventionMode": "EXPIRE_MAKER"
  },
  {
    "code": -2011,
    "msg": "Unknown order sent."
  }
]
`

	var x []CoinMarginedFuturesBatchOrderResponse
	require.NoError(t, json.Unmarshal([]byte(inp), &x), "Unmarshal must not error")
	exp := []CoinMarginedFuturesBatchOrderResponse{
		{
			ClientOrderID:           "myOrder1",
			CumulativeQuantity:      3.5,
			ExecutedQuantity:        4.25,
			OrderID:                 283194212,
			OriginalQuantity:        11.75,
			Price:                   9100.5,
			ReduceOnly:              true,
			Side:                    "BUY",
			PositionSide:            "BOTH",
			Status:                  "CANCELED",
			StopPrice:               9300.25,
			ClosePosition:           true,
			Symbol:                  "BTCUSD_200925",
			Pair:                    "BTCUSD",
			TimeInForce:             "GTC",
			OrderType:               "TRAILING_STOP_MARKET",
			OriginalType:            "TRAILING_STOP_MARKET",
			ActivatePrice:           9020.125,
			PriceRate:               0.3,
			UpdateTime:              types.Time(time.UnixMilli(1571110484038)),
			WorkingType:             "CONTRACT_PRICE",
			PriceProtect:            true,
			PriceMatch:              "NONE",
			SelfTradePreventionMode: "EXPIRE_MAKER",
		},
		{
			Code:    -2011,
			Message: "Unknown order sent.",
		},
	}
	assert.Equal(t, exp, x, "CoinMarginedFuturesBatchOrderResponse should unmarshal correctly")
}

func TestCoinMarginedFuturesAccountTradeListResponseUnmarshal(t *testing.T) {
	t.Parallel()
	const inp = `
{
  "symbol": "BTCUSD_200626",
  "id": 6,
  "orderId": 28,
  "pair": "BTCUSD",
  "side": "SELL",
  "price": "8800",
  "qty": "1",
  "realizedPnl": "-0.04274782",
  "marginAsset": "BTC",
  "baseQty": "0.01136364",
  "quoteQty": "100",
  "commission": "0.00000454",
  "commissionAsset": "BTC",
  "time": 1590743483586,
  "positionSide": "BOTH",
  "buyer": true,
  "maker": true
}
`

	var x CoinMarginedFuturesAccountTradeListResponse
	require.NoError(t, json.Unmarshal([]byte(inp), &x), "Unmarshal must not error")
	exp := CoinMarginedFuturesAccountTradeListResponse{
		Symbol:          "BTCUSD_200626",
		ID:              6,
		OrderID:         28,
		Pair:            "BTCUSD",
		Side:            "SELL",
		Price:           8800,
		Quantity:        1,
		RealisedPNL:     -0.04274782,
		MarginAsset:     currency.BTC,
		BaseQuantity:    0.01136364,
		QuoteQuantity:   100,
		Commission:      0.00000454,
		CommissionAsset: currency.BTC,
		Time:            types.Time(time.UnixMilli(1590743483586)),
		PositionSide:    "BOTH",
		Buyer:           true,
		Maker:           true,
	}
	assert.Equal(t, exp, x, "CoinMarginedFuturesAccountTradeListResponse should unmarshal correctly")
}

func TestForcedOrdersResponseUnmarshal(t *testing.T) {
	t.Parallel()
	const inp = `
{
  "orderId": 6071832819,
  "symbol": "BTCUSD_200925",
  "pair": "BTCUSD",
  "status": "FILLED",
  "clientOrderId": "autoclose-1596107620040000020",
  "price": "10871.09",
  "avgPrice": "10913.21000",
  "origQty": "2",
  "executedQty": "1",
  "cumBase": "0.00009159",
  "cumQuote": "99.75",
  "timeInForce": "IOC",
  "type": "LIMIT",
  "reduceOnly": true,
  "closePosition": true,
  "side": "SELL",
  "positionSide": "BOTH",
  "stopPrice": "10800",
  "workingType": "CONTRACT_PRICE",
  "priceProtect": true,
  "origType": "LIMIT",
  "time": 1596107620044,
  "updateTime": 1596107620087,
  "goodTillDate": 1596107620099
}
`

	var x ForcedOrdersResponse
	require.NoError(t, json.Unmarshal([]byte(inp), &x), "Unmarshal must not error")
	exp := ForcedOrdersResponse{
		OrderID:          6071832819,
		Symbol:           "BTCUSD_200925",
		Pair:             "BTCUSD",
		Status:           "FILLED",
		ClientOrderID:    "autoclose-1596107620040000020",
		Price:            10871.09,
		AveragePrice:     10913.21,
		OriginalQuantity: 2,
		ExecutedQuantity: 1,
		CumulativeBase:   0.00009159,
		CumulativeQuote:  99.75,
		TimeInForce:      "IOC",
		OrderType:        "LIMIT",
		ReduceOnly:       true,
		ClosePosition:    true,
		Side:             "SELL",
		PositionSide:     "BOTH",
		StopPrice:        10800,
		WorkingType:      "CONTRACT_PRICE",
		PriceProtect:     true,
		OriginalType:     "LIMIT",
		Time:             types.Time(time.UnixMilli(1596107620044)),
		UpdateTime:       types.Time(time.UnixMilli(1596107620087)),
		GoodTillDate:     types.Time(time.UnixMilli(1596107620099)),
	}
	assert.Equal(t, exp, x, "ForcedOrdersResponse should unmarshal correctly")
}

func TestGetPositionMarginChangeHistoryResponseUnmarshal(t *testing.T) {
	t.Parallel()
	const inp = `
{
  "amount": "23.36332311",
  "asset": "BTC",
  "symbol": "BTCUSD_200925",
  "time": 1578047897183,
  "type": 1,
  "positionSide": "BOTH"
}
`

	var x GetPositionMarginChangeHistoryResponse
	require.NoError(t, json.Unmarshal([]byte(inp), &x), "Unmarshal must not error")
	exp := GetPositionMarginChangeHistoryResponse{
		Amount:       23.36332311,
		Asset:        currency.BTC,
		Symbol:       "BTCUSD_200925",
		Time:         types.Time(time.UnixMilli(1578047897183)),
		Type:         1,
		PositionSide: "BOTH",
	}
	assert.Equal(t, exp, x, "GetPositionMarginChangeHistoryResponse should unmarshal correctly")
}

func TestCoinMarginedFuturesOrderDetailResponseUnmarshal(t *testing.T) {
	t.Parallel()
	const inp = `
{
  "avgPrice": "4096.5",
  "clientOrderId": "customID",
  "cumBase": "8.25",
  "executedQty": "4.125",
  "orderId": 1573346959,
  "origQty": "32.75",
  "origType": "MARKET",
  "price": "2048.25",
  "reduceOnly": true,
  "side": "BUY",
  "positionSide": "SHORT",
  "status": "NEW",
  "stopPrice": "1024.75",
  "closePosition": true,
  "symbol": "BTCUSD_200925",
  "pair": "BTCUSD",
  "time": 1579276756075,
  "timeInForce": "GTC",
  "type": "LIMIT",
  "activatePrice": "512.5",
  "priceRate": "0.35",
  "updateTime": 1635931801320,
  "workingType": "CONTRACT_PRICE",
  "priceProtect": true,
  "priceMatch": "OPPONENT",
  "selfTradePreventionMode": "EXPIRE_MAKER"
}
`

	var x CoinMarginedFuturesOrderDetailResponse
	require.NoError(t, json.Unmarshal([]byte(inp), &x), "Unmarshal must not error")
	exp := CoinMarginedFuturesOrderDetailResponse{
		AveragePrice:            4096.5,
		ClientOrderID:           "customID",
		CumulativeBase:          8.25,
		ExecutedQuantity:        4.125,
		OrderID:                 1573346959,
		OriginalQuantity:        32.75,
		OriginalType:            "MARKET",
		Price:                   2048.25,
		ReduceOnly:              true,
		Side:                    "BUY",
		PositionSide:            "SHORT",
		Status:                  "NEW",
		StopPrice:               1024.75,
		ClosePosition:           true,
		Symbol:                  "BTCUSD_200925",
		Pair:                    "BTCUSD",
		Time:                    types.Time(time.UnixMilli(1579276756075)),
		TimeInForce:             "GTC",
		OrderType:               "LIMIT",
		ActivatePrice:           512.5,
		PriceRate:               0.35,
		UpdateTime:              types.Time(time.UnixMilli(1635931801320)),
		WorkingType:             "CONTRACT_PRICE",
		PriceProtect:            true,
		PriceMatch:              "OPPONENT",
		SelfTradePreventionMode: "EXPIRE_MAKER",
	}
	assert.Equal(t, exp, x, "CoinMarginedFuturesOrderDetailResponse should unmarshal correctly")
}

func TestCoinMarginedFuturesAllOrdersResponseUnmarshal(t *testing.T) {
	t.Parallel()
	const inp = `
{
  "avgPrice": "4096.5",
  "clientOrderId": "customID",
  "cumBase": "8.25",
  "cumQuote": "16.5",
  "executedQty": "4.125",
  "orderId": 1573346959,
  "origQty": "32.75",
  "origType": "MARKET",
  "price": "2048.25",
  "reduceOnly": true,
  "side": "BUY",
  "positionSide": "SHORT",
  "status": "NEW",
  "stopPrice": "1024.75",
  "closePosition": true,
  "symbol": "BTCUSD_200925",
  "pair": "BTCUSD",
  "time": 1579276756075,
  "timeInForce": "GTC",
  "type": "LIMIT",
  "activatePrice": "512.5",
  "priceRate": "0.35",
  "updateTime": 1635931801320,
  "workingType": "CONTRACT_PRICE",
  "priceProtect": true,
  "priceMatch": "OPPONENT",
  "selfTradePreventionMode": "EXPIRE_MAKER",
  "goodTillDate": 1693207680000
}
`

	var x CoinMarginedFuturesAllOrdersResponse
	require.NoError(t, json.Unmarshal([]byte(inp), &x), "Unmarshal must not error")
	exp := CoinMarginedFuturesAllOrdersResponse{
		AveragePrice:            4096.5,
		ClientOrderID:           "customID",
		CumulativeBase:          8.25,
		ExecutedQuantity:        4.125,
		OrderID:                 1573346959,
		OriginalQuantity:        32.75,
		OriginalType:            "MARKET",
		Price:                   2048.25,
		ReduceOnly:              true,
		Side:                    "BUY",
		PositionSide:            "SHORT",
		Status:                  "NEW",
		StopPrice:               1024.75,
		ClosePosition:           true,
		Symbol:                  "BTCUSD_200925",
		Pair:                    "BTCUSD",
		Time:                    types.Time(time.UnixMilli(1579276756075)),
		TimeInForce:             "GTC",
		OrderType:               "LIMIT",
		ActivatePrice:           512.5,
		PriceRate:               0.35,
		UpdateTime:              types.Time(time.UnixMilli(1635931801320)),
		WorkingType:             "CONTRACT_PRICE",
		PriceProtect:            true,
		PriceMatch:              "OPPONENT",
		SelfTradePreventionMode: "EXPIRE_MAKER",
		CumulativeQuote:         16.5,
		GoodTillDate:            types.Time(time.UnixMilli(1693207680000)),
	}
	assert.Equal(t, exp, x, "CoinMarginedFuturesAllOrdersResponse should unmarshal correctly")
}

func TestCoinMarginedFuturesPublicTradesResponseUnmarshal(t *testing.T) {
	t.Parallel()
	const inp = `{"id":1150414473,"price":"79822.4","qty":"2","baseQty":"0.00250556","time":1787898309227,"isBuyerMaker":true}`
	var x CoinMarginedFuturesPublicTradesResponse
	require.NoError(t, json.Unmarshal([]byte(inp), &x), "Unmarshal must not error")
	exp := CoinMarginedFuturesPublicTradesResponse{
		ID:                  1150414473,
		Price:               79822.4,
		QuantityInContracts: 2,
		BaseQuantity:        0.00250556,
		Time:                types.Time(time.UnixMilli(1787898309227)),
		IsBuyerMaker:        true,
	}
	assert.Equal(t, exp, x, "CoinMarginedFuturesPublicTradesResponse should unmarshal correctly")
}

func TestCoinMarginedFuturesAccountBalanceResponseUnmarshal(t *testing.T) {
	t.Parallel()
	want := CoinMarginedFuturesAccountBalanceResponse{
		AccountAlias:       "test-account",
		Asset:              currency.BTC,
		Balance:            0.0025,
		WithdrawAvailable:  0.0024,
		CrossWalletBalance: 0.00241969,
		CrossUnPNL:         -0.00001,
		AvailableBalance:   0.00240969,
		UpdateTime:         types.Time(time.UnixMilli(1592468353979)),
	}
	for _, tc := range []struct {
		name, input string
		want        CoinMarginedFuturesAccountBalanceResponse
	}{
		{
			name:  "quoted numbers",
			input: `[{"accountAlias":"test-account","asset":"BTC","balance":"0.00250000","withdrawAvailable":"0.00240000","crossWalletBalance":"0.00241969","crossUnPnl":"-0.00001000","availableBalance":"0.00240969","updateTime":1592468353979}]`,
			want:  want,
		},
		{
			name:  "bare numbers",
			input: `[{"accountAlias":"test-account","asset":"BTC","balance":0.0025,"withdrawAvailable":0.0024,"crossWalletBalance":0.00241969,"crossUnPnl":-0.00001,"availableBalance":0.00240969,"updateTime":1592468353979}]`,
			want:  want,
		},
		{
			name:  "empty numbers",
			input: `[{"accountAlias":"test-account","asset":"BTC","balance":"","withdrawAvailable":"","crossWalletBalance":"","crossUnPnl":"","availableBalance":"","updateTime":1592468353979}]`,
			want: CoinMarginedFuturesAccountBalanceResponse{
				AccountAlias: "test-account",
				Asset:        currency.BTC,
				UpdateTime:   types.Time(time.UnixMilli(1592468353979)),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []CoinMarginedFuturesAccountBalanceResponse
			require.NoError(t, json.Unmarshal([]byte(tc.input), &got), "Unmarshal must not error")
			assert.Equal(t, []CoinMarginedFuturesAccountBalanceResponse{tc.want}, got, "CoinMarginedFuturesAccountBalanceResponse should decode every field")
		})
	}
}

func TestCoinMarginedFuturesCandleStickResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	t.Run("every element", func(t *testing.T) {
		t.Parallel()
		var c CoinMarginedFuturesCandleStickResponse
		require.NoError(t, json.Unmarshal([]byte(`[1791158400000,"86473.8","86950.4","84911.4","85712.2","9107384",1791244799999,"10598.59035224",192291,"4347561","5055.74120577","0"]`), &c), "Unmarshal must not error")
		exp := CoinMarginedFuturesCandleStickResponse{
			OpenTime:                  types.Time(time.UnixMilli(1791158400000)),
			Open:                      86473.8,
			High:                      86950.4,
			Low:                       84911.4,
			Close:                     85712.2,
			VolumeInContracts:         9107384,
			CloseTime:                 types.Time(time.UnixMilli(1791244799999)),
			BaseAssetVolume:           10598.59035224,
			NumberOfTrades:            192291,
			TakerBuyVolumeInContracts: 4347561,
			TakerBuyBaseAssetVolume:   5055.74120577,
		}
		assert.Equal(t, exp, c, "CoinMarginedFuturesCandleStickResponse should decode every element")
	})
	for _, tc := range []struct {
		name, input string
		err         error // nil where no sentinel names the error
	}{
		{name: "an object", input: `{"openTime":1791158400000}`},
		{name: "a malformed trade count", input: `[1791158400000,"86473.8","86950.4","84911.4","85712.2","9107384",1791244799999,"10598.59035224","many"]`},
		{name: "a malformed open time", input: `[123]`, err: types.ErrInvalidTimestampFormat},
		{name: "a non-finite open price", input: `[1791158400000,"NaN"]`, err: types.ErrNonFiniteNumber},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var c CoinMarginedFuturesCandleStickResponse
			err := json.Unmarshal([]byte(tc.input), &c)
			if tc.err == nil {
				assert.Errorf(t, err, "Unmarshal should error on %s", tc.name)
				return
			}
			assert.ErrorIsf(t, err, tc.err, "Unmarshal should return the error of %s", tc.name)
		})
	}
}

func TestCoinMarginedFuturesPriceCandleStickResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	t.Run("every element", func(t *testing.T) {
		t.Parallel()
		var c CoinMarginedFuturesPriceCandleStickResponse
		require.NoError(t, json.Unmarshal([]byte(`[1791158400000,"86506.81356609","86981.89291707","84971.36471527","85749.09994179","0",1791244799999,"0",86400,"0","0","0"]`), &c), "Unmarshal must not error")
		exp := CoinMarginedFuturesPriceCandleStickResponse{
			OpenTime:          types.Time(time.UnixMilli(1791158400000)),
			Open:              86506.81356609,
			High:              86981.89291707,
			Low:               84971.36471527,
			Close:             85749.09994179,
			CloseTime:         types.Time(time.UnixMilli(1791244799999)),
			NumberOfBasicData: 86400,
		}
		assert.Equal(t, exp, c, "CoinMarginedFuturesPriceCandleStickResponse should decode every element")
	})
	for _, tc := range []struct {
		name, input string
		err         error // nil where no sentinel names the error
	}{
		{name: "an object", input: `{"openTime":1791158400000}`},
		{name: "a negative sample count", input: `[1791158400000,"86506.81356609","86981.89291707","84971.36471527","85749.09994179","0",1791244799999,"0",-1]`},
		{name: "a malformed open time", input: `[123]`, err: types.ErrInvalidTimestampFormat},
		{name: "a non-finite open price", input: `[1791158400000,"NaN"]`, err: types.ErrNonFiniteNumber},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var c CoinMarginedFuturesPriceCandleStickResponse
			err := json.Unmarshal([]byte(tc.input), &c)
			if tc.err == nil {
				assert.Errorf(t, err, "Unmarshal should error on %s", tc.name)
				return
			}
			assert.ErrorIsf(t, err, tc.err, "Unmarshal should return the error of %s", tc.name)
		})
	}
}

func TestCoinMarginedFuturesPremiumIndexCandleStickResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	t.Run("every element", func(t *testing.T) {
		t.Parallel()
		var c CoinMarginedFuturesPremiumIndexCandleStickResponse
		require.NoError(t, json.Unmarshal([]byte(`[1791158400000,"-0.00051341","0.00033899","-0.00122261","-0.00043352","0",1791244799999,"0",17280,"0","0","0"]`), &c), "Unmarshal must not error")
		exp := CoinMarginedFuturesPremiumIndexCandleStickResponse{
			OpenTime:  types.Time(time.UnixMilli(1791158400000)),
			Open:      -0.00051341,
			High:      0.00033899,
			Low:       -0.00122261,
			Close:     -0.00043352,
			CloseTime: types.Time(time.UnixMilli(1791244799999)),
		}
		assert.Equal(t, exp, c, "CoinMarginedFuturesPremiumIndexCandleStickResponse should decode every element")
	})
	for _, tc := range []struct {
		name, input string
		err         error // nil where no sentinel names the error
	}{
		{name: "an object", input: `{"openTime":1791158400000}`},
		{name: "a malformed price", input: `[1791158400000,"low"]`},
		{name: "a malformed open time", input: `[123]`, err: types.ErrInvalidTimestampFormat},
		{name: "a non-finite open price", input: `[1791158400000,"NaN"]`, err: types.ErrNonFiniteNumber},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var c CoinMarginedFuturesPremiumIndexCandleStickResponse
			err := json.Unmarshal([]byte(tc.input), &c)
			if tc.err == nil {
				assert.Errorf(t, err, "Unmarshal should error on %s", tc.name)
				return
			}
			assert.ErrorIsf(t, err, tc.err, "Unmarshal should return the error of %s", tc.name)
		})
	}
}
