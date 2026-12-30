package poloniex

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// Please supply your own APIKEYS here for due diligence testing
const (
	canManipulateRealOrders = false

	websocketMockTestsSkipped = "skipped websocket test while mock testing is enabled"
)

var apiCredentials = &accounts.Credentials{
	Key:    "",
	Secret: "",
}

var (
	e                                     *Exchange
	spotTradablePair, futuresTradablePair currency.Pair
)

func (e *Exchange) setAPICredential(creds *accounts.Credentials) {
	if creds.Key != "" && creds.Secret != "" {
		e.API.AuthenticatedSupport = true
		e.API.AuthenticatedWebsocketSupport = true
		e.SetCredentials(creds)
		e.Websocket.SetCanUseAuthenticatedEndpoints(true)
	}
}

func setFeeBuilder() *exchange.FeeBuilder {
	return &exchange.FeeBuilder{
		Amount:  1,
		FeeType: exchange.CryptocurrencyTradeFee,
		Pair: currency.NewPairWithDelimiter(currency.LTC.String(),
			currency.BTC.String(),
			"-"),
		PurchasePrice:       1,
		FiatCurrency:        currency.USD,
		BankTransactionType: exchange.WireTransfer,
	}
}

func TestGetFeeByTypeOfflineTradeFee(t *testing.T) {
	t.Parallel()
	feeBuilder := setFeeBuilder()
	result, err := e.GetFeeByType(t.Context(), feeBuilder)
	require.NoError(t, err)

	if !sharedtestvalues.AreAPICredentialsSet(e) || e.SkipAuthCheck {
		assert.Equal(t, exchange.OfflineTradeFee, feeBuilder.FeeType)
	} else {
		assert.Equal(t, exchange.CryptocurrencyTradeFee, feeBuilder.FeeType)
		assert.NotNil(t, result)
	}
}

func TestGetFee(t *testing.T) {
	t.Parallel()
	feeBuilder := setFeeBuilder()

	if sharedtestvalues.AreAPICredentialsSet(e) || mockTests {
		// CryptocurrencyTradeFee Basic
		_, err := e.GetFee(generateContext(t), feeBuilder)
		assert.NoError(t, err)

		// CryptocurrencyTradeFee High quantity
		feeBuilder = setFeeBuilder()
		feeBuilder.Amount = 1000
		feeBuilder.PurchasePrice = 1000
		_, err = e.GetFee(generateContext(t), feeBuilder)
		assert.NoError(t, err)

		// CryptocurrencyTradeFee Negative purchase price
		feeBuilder = setFeeBuilder()
		feeBuilder.PurchasePrice = -1000
		if _, err := e.GetFee(generateContext(t), feeBuilder); err != nil {
			t.Error(err)
		}
	}
	// CryptocurrencyWithdrawalFee Basic
	feeBuilder.FeeType = exchange.CryptocurrencyWithdrawalFee
	result, err := e.GetFee(t.Context(), feeBuilder)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// CryptocurrencyWithdrawalFee Invalid currency
	feeBuilder = setFeeBuilder()
	feeBuilder.Pair.Base = currency.NewCode("hello")
	feeBuilder.FeeType = exchange.CryptocurrencyWithdrawalFee
	result, err = e.GetFee(t.Context(), feeBuilder)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// CryptocurrencyDepositFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.CryptocurrencyDepositFee
	result, err = e.GetFee(t.Context(), feeBuilder)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// InternationalBankDepositFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankDepositFee
	result, err = e.GetFee(t.Context(), feeBuilder)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// InternationalBankWithdrawalFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankWithdrawalFee
	feeBuilder.FiatCurrency = currency.USD
	result, err = e.GetFee(t.Context(), feeBuilder)
	require.NoError(t, err)
	assert.NotNil(t, result)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	// CryptocurrencyTradeFee Basic
	feeBuilder = setFeeBuilder()
	result, err = e.GetFee(t.Context(), feeBuilder)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// CryptocurrencyTradeFee High quantity
	feeBuilder = setFeeBuilder()
	feeBuilder.Amount = 1000
	feeBuilder.PurchasePrice = 1000
	result, err = e.GetFee(t.Context(), feeBuilder)
	require.NoError(t, err)
	assert.NotNil(t, result)

	// CryptocurrencyTradeFee Negative purchase price
	feeBuilder = setFeeBuilder()
	feeBuilder.PurchasePrice = -1000
	result, err = e.GetFee(t.Context(), feeBuilder)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetActiveOrders(t.Context(), nil)
	assert.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetActiveOrders should error for a nil request")

	_, err = e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Options, Side: order.AnySide})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetActiveOrders(generateContext(t), &order.MultiOrderRequest{
		AssetType: asset.Spot,
	})
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetActiveOrders(generateContext(t), &order.MultiOrderRequest{
		AssetType: asset.Futures,
		Side:      order.Buy,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
		Type:      order.Liquidation,
		AssetType: asset.Spot,
		Side:      order.Buy,
	})
	require.ErrorIs(t, err, order.ErrUnsupportedOrderType)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetOrderHistory(generateContext(t), &order.MultiOrderRequest{
		Type:      order.Limit,
		AssetType: asset.Spot,
		Side:      order.Buy,
	})
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetOrderHistory(generateContext(t), &order.MultiOrderRequest{
		Type:      order.StopLimit,
		AssetType: asset.Spot,
		Side:      order.Sell,
	})
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetOrderHistory(generateContext(t), &order.MultiOrderRequest{
		Type:      order.Limit,
		AssetType: asset.Futures,
		Side:      order.Buy,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)

	if !mockTests {
		t.Skip("skipped: fill amount assertions rely on mock fixture data")
	}
	// Spot fills are reported in both base (filledQuantity) and quote (filledAmount) units; Detail amounts must all be base
	result, err = e.GetOrderHistory(generateContext(t), &order.MultiOrderRequest{
		Type:      order.Market,
		AssetType: asset.Spot,
		Side:      order.Sell,
	})
	require.NoError(t, err)
	require.Len(t, result, 1, "Must see exactly one spot order")
	assert.Equal(t, 0.5, result[0].Amount, "Amount should be the base quantity")
	assert.Equal(t, 0.2, result[0].ExecutedAmount, "ExecutedAmount should be the filled base quantity")
	assert.Equal(t, 0.3, result[0].RemainingAmount, "RemainingAmount should be the unfilled base quantity")
	assert.Equal(t, 12000.0, result[0].Cost, "Cost should be the filled quote amount")

	// Futures report execQty in contracts alongside execAmt as quote value
	result, err = e.GetOrderHistory(generateContext(t), &order.MultiOrderRequest{
		Type:      order.Limit,
		AssetType: asset.Futures,
		Side:      order.Sell,
	})
	require.NoError(t, err)
	require.Len(t, result, 1, "Must see exactly one futures order")
	assert.Equal(t, 5.0, result[0].Amount, "Amount should be the order size")
	assert.Equal(t, 3.0, result[0].ExecutedAmount, "ExecutedAmount should be the executed contract quantity")
	assert.Equal(t, 2.0, result[0].RemainingAmount, "RemainingAmount should be the unfilled contract quantity")
	assert.Equal(t, 59900.0, result[0].AverageExecutedPrice, "AverageExecutedPrice should be the exchange avgPx")
	assert.Equal(t, 179.7, result[0].Cost, "Cost should be the exchange execAmt, not avgPx times contracts")
	assert.Equal(t, currency.USDT, result[0].CostAsset, "CostAsset should be the quote currency")
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	_, err := e.SubmitOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrSubmissionIsNil)

	_, err = e.SubmitOrder(t.Context(), &order.Submit{})
	require.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	arg := &order.Submit{Exchange: e.Name}
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrPairIsEmpty)

	arg.Pair = spotTradablePair
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrAssetNotSet)

	arg.AssetType = asset.Spot
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.Side = order.Bid
	arg.Type = order.Type(65537)
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid)

	arg.Type = order.Limit
	arg.TimeInForce = order.GoodTillCancel
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrAmountIsInvalid)

	arg.Amount = 1
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder)

	arg = &order.Submit{Exchange: e.Name, AssetType: asset.Options, Side: order.Long, Type: order.Market, Amount: 1, TimeInForce: order.GoodTillCrossing, Pair: futuresTradablePair}
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	// unit tests specific to spot
	arg.AssetType = asset.Spot
	arg.Type = order.Liquidation
	arg.Pair = spotTradablePair
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrUnsupportedOrderType)

	// spot smart orders validation
	arg.Type = order.TrailingStopLimit
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.Side = order.Sell
	arg.Amount = 0
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrAmountIsInvalid)

	// Futures place order
	arg = &order.Submit{Exchange: e.Name, AssetType: asset.Futures, Type: order.Market, Amount: 1, TimeInForce: order.GoodTillCrossing, Pair: futuresTradablePair, MarginType: margin.Isolated}
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.Side = order.Sell
	arg.Type = order.TrailingStopLimit
	_, err = e.SubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrUnsupportedOrderType)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.SubmitOrder(generateContext(t), &order.Submit{
		Exchange:    e.Name,
		Pair:        spotTradablePair,
		Side:        order.Buy,
		Type:        order.Market,
		Price:       10,
		QuoteAmount: 10000000,
		AssetType:   asset.Spot,
	})
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.SubmitOrder(generateContext(t), &order.Submit{
		Exchange:     e.Name,
		Pair:         spotTradablePair,
		Side:         order.Buy,
		Type:         order.StopLimit,
		TriggerPrice: 11,
		Price:        10,
		Amount:       10000000,
		ClientID:     "hi",
		AssetType:    asset.Spot,
	})
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.SubmitOrder(generateContext(t), &order.Submit{
		Exchange:      e.Name,
		Pair:          spotTradablePair,
		Side:          order.Buy,
		Type:          order.TrailingStop,
		TrackingMode:  order.Percentage,
		TrackingValue: 5,
		TriggerPrice:  11,
		Price:         10,
		Amount:        10000000,
		ClientOrderID: "999999910",
		AssetType:     asset.Spot,
	})
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.SubmitOrder(generateContext(t), &order.Submit{
		Exchange:           e.Name,
		Pair:               spotTradablePair,
		Side:               order.Buy,
		Type:               order.TrailingStopLimit,
		TrackingMode:       order.Percentage,
		TrackingValue:      5,
		LimitTrackingMode:  order.Percentage,
		LimitTrackingValue: 1,
		TriggerPrice:       11,
		Price:              10,
		Amount:             10000000,
		ClientOrderID:      "999999910",
		AssetType:          asset.Spot,
		StopDirection:      order.StopUp,
	})
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.SubmitOrder(generateContext(t), &order.Submit{
		Exchange:     e.Name,
		Pair:         spotTradablePair,
		Side:         order.Buy,
		Type:         order.Market,
		TriggerPrice: 11,
		Price:        10,
		Amount:       10000000,
		ClientID:     "hi",
		AssetType:    asset.Futures,
	})
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.SubmitOrder(generateContext(t), &order.Submit{
		Exchange:  e.Name,
		Pair:      futuresTradablePair,
		Side:      order.Sell,
		Type:      order.Market,
		Price:     10,
		Amount:    10000000,
		AssetType: asset.Futures,
	})
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.SubmitOrder(generateContext(t), &order.Submit{
		Exchange:   e.Name,
		Pair:       futuresTradablePair,
		Side:       order.Buy,
		MarginType: margin.Multi,
		Type:       order.Limit,
		Price:      10,
		Amount:     10000000,
		AssetType:  asset.Futures,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestWebsocketSubmitOrder(t *testing.T) {
	t.Parallel()

	_, err := e.WebsocketSubmitOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrSubmissionIsNil)

	_, err = e.WebsocketSubmitOrder(t.Context(), &order.Submit{})
	require.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	arg := &order.Submit{Exchange: e.Name}
	_, err = e.WebsocketSubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrPairIsEmpty)

	arg.Pair = spotTradablePair
	_, err = e.WebsocketSubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrAssetNotSet)

	arg.AssetType = asset.Spot
	_, err = e.WebsocketSubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.Side = order.Sell
	_, err = e.WebsocketSubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid)

	arg.Type = order.TrailingStop
	_, err = e.WebsocketSubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrAmountIsInvalid)

	arg.Amount = 1
	_, err = e.WebsocketSubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrUnsupportedOrderType)

	arg.Type = order.Limit
	_, err = e.WebsocketSubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder)

	arg.AssetType = asset.Futures
	arg.Price = 10
	_, err = e.WebsocketSubmitOrder(t.Context(), arg)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")

	if mockTests {
		t.Skip(websocketMockTestsSkipped)
	}
	e.setAPICredential(apiCredentials)
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	require.True(t, e.Websocket.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints must return true")

	t.Cleanup(func() { assert.NoError(t, e.Shutdown(), "Shutdown should not error") })
	testexch.SetupWebsocket(t, e)
	result, err := e.WebsocketSubmitOrder(generateContext(t), &order.Submit{
		Exchange:    e.Name,
		Pair:        spotTradablePair,
		Side:        order.Buy,
		Type:        order.Market,
		Price:       10,
		QuoteAmount: 1000000,
		AssetType:   asset.Spot,
	})
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.WebsocketSubmitOrder(generateContext(t), &order.Submit{
		Exchange:     e.Name,
		Pair:         spotTradablePair,
		Side:         order.Sell,
		Type:         order.Limit,
		TriggerPrice: 11,
		Price:        10,
		Amount:       1,
		ClientID:     "hi",
		AssetType:    asset.Spot,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestWebsocketCancelOrder(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")

	assert.ErrorIs(t, e.WebsocketCancelOrder(t.Context(), nil), order.ErrCancelOrderIsNil, "WebsocketCancelOrder should error for a nil cancellation")

	err := e.WebsocketCancelOrder(t.Context(), &order.Cancel{})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	if mockTests {
		t.Skip(websocketMockTestsSkipped)
	}
	e.setAPICredential(apiCredentials)
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	require.True(t, e.Websocket.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints must return true")

	t.Cleanup(func() { assert.NoError(t, e.Shutdown(), "Shutdown should not error") })
	testexch.SetupWebsocket(t, e)
	err = e.WebsocketCancelOrder(t.Context(), &order.Cancel{OrderID: "2312", ClientOrderID: "23123121231"})
	assert.NoError(t, err)
}

func TestCancelExchangeOrder(t *testing.T) {
	t.Parallel()
	arg := &order.Cancel{
		AccountID: "1",
	}
	err := e.CancelOrder(t.Context(), nil)
	assert.ErrorIs(t, err, order.ErrCancelOrderIsNil)

	err = e.CancelOrder(t.Context(), arg)
	assert.ErrorIs(t, err, order.ErrOrderIDNotSet)

	arg.OrderID = "123"
	err = e.CancelOrder(t.Context(), arg)
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	arg.AssetType = asset.Spot
	err = e.CancelOrder(generateContext(t), arg)
	assert.NoError(t, err)

	arg.Type = order.StopLimit
	err = e.CancelOrder(generateContext(t), arg)
	assert.NoError(t, err)

	err = e.CancelOrder(generateContext(t), &order.Cancel{
		OrderID:   "1",
		AssetType: asset.Futures,
	})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	err = e.CancelOrder(generateContext(t), &order.Cancel{
		OrderID:   "1",
		AssetType: asset.Futures,
		Pair:      futuresTradablePair,
	})
	assert.NoError(t, err)
}

func TestCancelAllOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)

	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Options})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		testexch.SetupWebsocket(t, e)
	}
	arg := &order.Cancel{
		OrderID:   "1",
		AccountID: "1",
		Pair:      spotTradablePair,
		AssetType: asset.Spot,
	}
	arg.Type = order.Stop
	result, err := e.CancelAllOrders(generateContext(t), arg)
	require.NoError(t, err)
	assert.NotNil(t, result)

	arg.Type = order.Limit
	result, err = e.CancelAllOrders(generateContext(t), arg)
	require.NoError(t, err)
	assert.NotNil(t, result)

	arg.AssetType = asset.Futures
	arg.Pair = futuresTradablePair
	result, err = e.CancelAllOrders(generateContext(t), arg)
	require.NoError(t, err)
	assert.NotNil(t, result)

	arg.Type = order.StopLimit
	result, err = e.CancelAllOrders(generateContext(t), arg)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	arg := &order.Modify{
		OrderID: "1337",
		Price:   1337,
	}
	_, err := e.ModifyOrder(t.Context(), arg)
	assert.ErrorIs(t, err, order.ErrPairIsEmpty)

	arg.Pair = spotTradablePair
	_, err = e.ModifyOrder(t.Context(), arg)
	assert.ErrorIs(t, err, order.ErrAssetNotSet)

	arg.AssetType = asset.Futures
	_, err = e.ModifyOrder(t.Context(), arg)
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	arg.AssetType = asset.Spot
	_, err = e.ModifyOrder(t.Context(), arg)
	assert.ErrorIs(t, err, order.ErrUnsupportedOrderType)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	// TimeInForce is defined in the type declaration, and its value conversion
	// and validation occur during input payload marshalling. For authenticated
	// endpoints, this happens after the credentials check.
	arg.Type = order.Limit
	arg.TimeInForce = order.GoodTillTime
	_, err = e.ModifyOrder(t.Context(), arg)
	assert.ErrorIs(t, err, order.ErrInvalidTimeInForce)

	arg.TimeInForce = order.GoodTillCancel
	result, err := e.ModifyOrder(t.Context(), arg)
	require.NoError(t, err)
	assert.NotNil(t, result)

	arg.Type = order.StopLimit
	result, err = e.ModifyOrder(t.Context(), arg)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	arg.TimeInForce = order.GoodTillTime
	arg.Type = order.StopLimit
	_, err = e.ModifyOrder(t.Context(), arg)
	assert.ErrorIs(t, err, order.ErrInvalidTimeInForce)
}

func TestWithdraw(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawCryptocurrencyFunds(t.Context(), nil)
	require.ErrorIs(t, err, withdraw.ErrRequestCannotBeNil)

	_, err = e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{})
	require.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	_, err = e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
		Exchange: e.Name,
	})
	require.ErrorContains(t, err, withdraw.ErrStrAmountMustBeGreaterThanZero)

	_, err = e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
		Exchange: e.Name,
		Amount:   1,
	})
	require.ErrorContains(t, err, withdraw.ErrStrNoCurrencySet)

	_, err = e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
		Exchange: e.Name,
		Amount:   1,
		Type:     withdraw.Crypto,
		Currency: currency.USD,
	})
	require.ErrorContains(t, err, withdraw.ErrStrCurrencyNotCrypto)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
		Exchange: e.Name,
		Crypto: withdraw.CryptoRequest{
			Address: "bc1qk0jareu4jytc0cfrhr5wgshsq8",
			Chain:   "ETH",
		},
		Amount:   0.0000001,
		Currency: currency.BTC,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	_, err := e.UpdateAccountBalances(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.UpdateAccountBalances(generateContext(t), asset.Spot)
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.UpdateAccountBalances(generateContext(t), asset.Futures)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestMapSubAccountBalances(t *testing.T) {
	t.Parallel()

	result := mapSubAccountBalances([]*SubAccountBalances{
		{
			AccountID:   "spot-account",
			AccountType: "SPOT",
			Balances: []*SubAccountBalance{{
				Currency:     currency.BTC,
				Available:    types.Number(3),
				Hold:         types.Number(2),
				MaxAvailable: types.Number(999),
			}},
		},
		{
			AccountID:   "futures-account",
			AccountType: "FUTURES",
			Balances: []*SubAccountBalance{{
				Currency:         currency.USDT,
				AccountEquity:    types.Number(10),
				FrozenFunds:      types.Number(4),
				AvailableBalance: types.Number(6),
			}},
		},
	})

	require.Len(t, result, 2)

	var spotSub, futuresSub *accounts.SubAccount
	for i := range result {
		switch {
		case result[i].AssetType == asset.Spot && result[i].ID == "spot-account":
			spotSub = result[i]
		case result[i].AssetType == asset.Futures && result[i].ID == "futures-account":
			futuresSub = result[i]
		}
	}

	require.NotNil(t, spotSub)
	require.NotNil(t, futuresSub)

	spotBal, ok := spotSub.Balances[currency.BTC]
	require.True(t, ok)
	assert.Equal(t, 5.0, spotBal.Total)
	assert.Equal(t, 2.0, spotBal.Hold)
	assert.Equal(t, 3.0, spotBal.Free)

	futuresBal, ok := futuresSub.Balances[currency.USDT]
	require.True(t, ok)
	assert.Equal(t, 10.0, futuresBal.Total)
	assert.Equal(t, 4.0, futuresBal.Hold)
	assert.Equal(t, 6.0, futuresBal.Free)
}

func TestWithdrawFiat(t *testing.T) {
	t.Parallel()
	var withdrawFiatRequest withdraw.Request
	_, err := e.WithdrawFiatFunds(t.Context(), &withdrawFiatRequest)
	require.ErrorIs(t, err, common.ErrFunctionNotSupported)
}

func TestWithdrawInternationalBank(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawFiatFundsToInternationalBank(t.Context(), &withdraw.Request{})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported)
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744183959258), time.UnixMilli(1744191159258)
	if !mockTests {
		startTime, endTime = time.Now().Add(-time.Hour*2), time.Now()
	}
	result, err := e.GetHistoricCandles(t.Context(), spotTradablePair, asset.Spot, kline.FiveMin, startTime.UTC(), endTime.UTC())
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetHistoricCandles(t.Context(), futuresTradablePair, asset.Futures, kline.FiveMin, startTime.UTC(), endTime.UTC())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	if !mockTests {
		startTime, endTime = time.Now().Add(-time.Hour*24), time.Now()
	}
	result, err := e.GetHistoricCandlesExtended(t.Context(), spotTradablePair, asset.Spot, kline.OneHour, startTime, endTime)
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetHistoricCandlesExtended(t.Context(), futuresTradablePair, asset.Futures, kline.FiveMin, startTime, endTime)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetRecentTrades(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	result, err := e.GetRecentTrades(t.Context(), spotTradablePair, asset.Spot)
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetRecentTrades(t.Context(), futuresTradablePair, asset.Futures)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetHistoricTrades(t.Context(),
		spotTradablePair, asset.Spot, time.Time{}, time.Time{})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported)
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()
	err := e.UpdateTickers(t.Context(), asset.Options)
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	err = e.UpdateTickers(t.Context(), asset.Spot)
	assert.NoError(t, err)

	err = e.UpdateTickers(t.Context(), asset.Futures)
	assert.NoError(t, err)
}

func TestUpdateTicker(t *testing.T) {
	t.Parallel()
	_, err := e.UpdateTicker(t.Context(), spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = e.UpdateTicker(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	result, err := e.UpdateTicker(t.Context(), spotTradablePair, asset.Spot)
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.UpdateTicker(t.Context(), futuresTradablePair, asset.Futures)
	require.NoError(t, err)
	assert.NotNil(t, result)

	if !mockTests {
		t.Skip("skipped: downstream test data is intentionally malformed and only valid for mock tests")
	}
	_, err = e.UpdateTicker(t.Context(), currency.NewPairWithDelimiter("ABC", "DEF", currency.DashDelimiter), asset.Futures)
	assert.ErrorIs(t, err, common.ErrInvalidResponse)
}

func TestGetAvailableTransferChains(t *testing.T) {
	t.Parallel()
	_, err := e.GetAvailableTransferChains(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	result, err := e.GetAvailableTransferChains(t.Context(), currency.BTC)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAccountFundingHistory(t *testing.T) {
	t.Parallel()
	if mockTests {
		t.Skip("skipped mock test because GetAccountFundingHistory uses dynamic timestamp data")
	}
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAccountFundingHistory(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	if mockTests {
		t.Skip("skipped mock test because GetWithdrawalsHistory uses dynamic timestamp data")
	}
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Spot)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelBatchOrders(t.Context(), []order.Cancel{})
	require.ErrorIs(t, err, common.ErrEmptyParams)

	_, err = e.CancelBatchOrders(t.Context(), []order.Cancel{{AssetType: asset.Options}})
	require.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = e.CancelBatchOrders(t.Context(), []order.Cancel{{AssetType: asset.Futures, OrderID: "1234"}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	_, err = e.CancelBatchOrders(t.Context(), []order.Cancel{{AssetType: asset.Futures, Pair: futuresTradablePair}})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	_, err = e.CancelBatchOrders(t.Context(), []order.Cancel{{AssetType: asset.Futures, OrderID: "1233"}, {AssetType: asset.Futures}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	_, err = e.CancelBatchOrders(generateContext(t), []order.Cancel{
		{
			Pair:      futuresTradablePair,
			AssetType: asset.Futures,
			OrderID:   "1233",
		},
		{
			Pair:      futuresTradablePair,
			AssetType: asset.Spot,
			OrderID:   "123444",
		},
	})
	require.ErrorIs(t, err, errAllMustBeEqual)

	_, err = e.CancelBatchOrders(generateContext(t), []order.Cancel{
		{
			Pair:      futuresTradablePair,
			AssetType: asset.Futures,
			OrderID:   "1233",
		},
		{
			Pair:      spotTradablePair,
			AssetType: asset.Futures,
			OrderID:   "123444",
		},
	})
	require.ErrorIs(t, err, errAllMustBeEqual)

	_, err = e.CancelBatchOrders(generateContext(t), []order.Cancel{
		{
			Pair:      spotTradablePair,
			AssetType: asset.Spot,
			OrderID:   "1233",
			Type:      order.StopLimit,
		},
		{
			Pair:      spotTradablePair,
			AssetType: asset.Spot,
			OrderID:   "123444",
			Type:      order.Limit,
		},
	})
	require.ErrorIs(t, err, errAllMustBeEqual)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)

	resp, err := e.CancelBatchOrders(generateContext(t), []order.Cancel{
		{
			Pair:      futuresTradablePair,
			AssetType: asset.Futures,
			OrderID:   "1233",
		},
		{
			Pair:      futuresTradablePair,
			AssetType: asset.Futures,
			OrderID:   "123444",
		},
	})
	assert.NoError(t, err)
	assert.NotNil(t, resp)
	resp, err = e.CancelBatchOrders(generateContext(t), []order.Cancel{
		{
			OrderID:   "1234",
			AssetType: asset.Spot,
			Pair:      spotTradablePair,
		},
		{
			OrderID:   "134",
			AssetType: asset.Spot,
			Pair:      currency.NewBTCUSD(),
		},
		{
			ClientOrderID: "234",
			AssetType:     asset.Spot,
		},
	})
	assert.NoError(t, err)
	assert.NotNil(t, resp)
	resp, err = e.CancelBatchOrders(generateContext(t), []order.Cancel{
		{
			OrderID:   "134",
			AssetType: asset.Spot,
			Type:      order.StopLimit,
		},
		{
			OrderID:   "234",
			AssetType: asset.Spot,
			Type:      order.TrailingStop,
		},
	})
	assert.NoError(t, err)
	assert.NotNil(t, resp)
}

func TestGetServerTime(t *testing.T) {
	t.Parallel()
	st, err := e.GetServerTime(t.Context(), asset.Spot)
	assert.NoError(t, err)
	assert.NotZero(t, st)

	st, err = e.GetServerTime(t.Context(), asset.Futures)
	assert.NoError(t, err)
	assert.NotZero(t, st)
}

func TestGetFuturesContractDetails(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesContractDetails(t.Context(), asset.Spot)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	_, err = e.GetFuturesContractDetails(t.Context(), asset.FutureCombo)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	result, err := e.GetFuturesContractDetails(t.Context(), asset.Futures)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	_, err := e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{})
	require.ErrorIs(t, err, common.ErrEmptyParams)

	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Pair: currency.NewPair(currency.BTC, currency.LTC)})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture)

	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{
		Asset:                asset.Spot,
		Pair:                 spotTradablePair,
		IncludePredictedRate: false,
	})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture)

	result, err := e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{
		Asset:                asset.Futures,
		Pair:                 futuresTradablePair,
		IncludePredictedRate: false,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestIsPerpetualFutureCurrency(t *testing.T) {
	t.Parallel()
	is, err := e.IsPerpetualFutureCurrency(asset.Spot, spotTradablePair)
	assert.NoError(t, err)
	require.False(t, is)

	is, err = e.IsPerpetualFutureCurrency(asset.Futures, futuresTradablePair)
	assert.NoError(t, err)
	assert.True(t, is)
}

func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()
	_, err := e.FetchTradablePairs(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	result, err := e.FetchTradablePairs(t.Context(), asset.Spot)
	assert.NoError(t, err)
	require.NotNil(t, result)

	result, err = e.FetchTradablePairs(t.Context(), asset.Futures)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSymbol(t *testing.T) {
	t.Parallel()
	_, err := e.GetSymbol(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetSymbol(t.Context(), spotTradablePair)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Len(t, result, 1)
}

func TestGetSymbols(t *testing.T) {
	t.Parallel()
	result, err := e.GetSymbols(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCurrencies(t *testing.T) {
	t.Parallel()
	result, err := e.GetCurrencies(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCurrency(t *testing.T) {
	t.Parallel()
	_, err := e.GetCurrency(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	result, err := e.GetCurrency(t.Context(), currency.BTC)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSystemTimestamp(t *testing.T) {
	t.Parallel()
	result, err := e.GetSystemTimestamp(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMarketPrices(t *testing.T) {
	t.Parallel()
	result, err := e.GetMarketPrices(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMarketPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarketPrice(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	result, err := e.GetMarketPrice(t.Context(), spotTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMarkPrices(t *testing.T) {
	t.Parallel()
	result, err := e.GetMarkPrices(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMarkPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarkPrice(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	result, err := e.GetMarkPrice(t.Context(), spotTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestMarkPriceComponents(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarkPriceComponents(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	result, err := e.GetMarkPriceComponents(t.Context(), spotTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderbook(t.Context(), currency.EMPTYPAIR, 0, 0)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	spotPair, err := e.FormatExchangeCurrency(currency.NewPairWithDelimiter("BTC", "USDT", "_"), asset.Spot)
	require.NoError(t, err)

	result, err := e.GetOrderbook(t.Context(), spotPair, 0, 0)
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetOrderbook(t.Context(), spotPair, .01, 100)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestUpdateOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.UpdateOrderbook(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	_, err = e.UpdateOrderbook(t.Context(), spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	result, err := e.UpdateOrderbook(t.Context(), spotTradablePair, asset.Spot)
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.UpdateOrderbook(t.Context(), futuresTradablePair, asset.Futures)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCandlesticks(t *testing.T) {
	t.Parallel()
	_, err := e.GetCandlesticks(t.Context(), currency.EMPTYPAIR, kline.FiveMin, time.Time{}, time.Time{}, 0)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	startTime, endTime := time.UnixMilli(1743615790295), time.UnixMilli(1743702190295)
	_, err = e.GetCandlesticks(t.Context(), spotTradablePair, kline.HundredMilliseconds, startTime, time.Time{}, 0)
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval)

	_, err = e.GetCandlesticks(t.Context(), spotTradablePair, kline.FiveMin, endTime, startTime, 0)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		startTime, endTime = endTime.Add(-time.Hour*24), time.Now()
	}
	result, err := e.GetCandlesticks(t.Context(), spotTradablePair, kline.FiveMin, startTime, endTime, 0)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetTrades(t.Context(), currency.EMPTYPAIR, 10)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	result, err := e.GetTrades(t.Context(), spotTradablePair, 10)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetTickers(t *testing.T) {
	t.Parallel()
	result, err := e.GetTickers(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetTicker(t *testing.T) {
	t.Parallel()
	_, err := e.GetTicker(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	result, err := e.GetTicker(t.Context(), spotTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCollateral(t *testing.T) {
	t.Parallel()
	_, err := e.GetCollateral(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	result, err := e.GetCollateral(t.Context(), currency.BTC)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCollaterals(t *testing.T) {
	t.Parallel()
	result, err := e.GetCollaterals(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetBorrowRate(t *testing.T) {
	t.Parallel()
	result, err := e.GetBorrowRate(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAccount(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAccount(generateContext(t))
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetBalances(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetBalances(generateContext(t), "")
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetBalances(generateContext(t), "SPOT")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetBalancesByID(t *testing.T) {
	t.Parallel()
	_, err := e.GetAccountBalances(t.Context(), "", "")
	require.ErrorIs(t, err, errAccountIDRequired)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAccountBalances(generateContext(t), "329455537441832960", "")
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetAccountBalances(generateContext(t), "329455537441832960", "SPOT")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAccountActivities(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1764664401864), time.UnixMilli(1764668001864)
	_, err := e.GetAccountActivities(generateContext(t), endTime, startTime, 0, 0, 0, "", currency.EMPTYCODE)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		startTime, endTime = time.Now().Add(-time.Hour), time.Now()
	}
	_, err = e.GetAccountActivities(generateContext(t), startTime, endTime, 0, 0, 0, "", currency.EMPTYCODE)
	require.NoError(t, err)

	_, err = e.GetAccountActivities(generateContext(t), time.Time{}, time.Time{}, 200, 0, 0, "", currency.EMPTYCODE)
	require.NoError(t, err)

	_, err = e.GetAccountActivities(generateContext(t), time.Time{}, time.Time{}, 0, 10, 100, "PRE", currency.EMPTYCODE)
	require.NoError(t, err)

	_, err = e.GetAccountActivities(generateContext(t), time.Time{}, time.Time{}, 0, 0, 0, "NEXT", currency.BTC)
	require.NoError(t, err)
}

func TestAccountsTransfer(t *testing.T) {
	t.Parallel()
	_, err := e.AccountsTransfer(t.Context(), &AccountTransferRequest{Amount: 1232.221})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.AccountsTransfer(t.Context(), &AccountTransferRequest{
		Currency: currency.BTC,
	})
	require.ErrorIs(t, err, order.ErrAmountIsInvalid)
	_, err = e.AccountsTransfer(t.Context(), &AccountTransferRequest{
		Amount:      1,
		Currency:    currency.BTC,
		FromAccount: "219961623421431808",
	})
	require.ErrorIs(t, err, errAddressRequired)

	_, err = e.AccountsTransfer(t.Context(), &AccountTransferRequest{
		Amount:    1,
		Currency:  currency.BTC,
		ToAccount: "219961623421431808",
	})
	require.ErrorIs(t, err, errAddressRequired)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.AccountsTransfer(generateContext(t), &AccountTransferRequest{
		Amount:      1,
		Currency:    currency.BTC,
		FromAccount: "329455537441832960",
		ToAccount:   "329455537441832960",
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAccountsTransferRecords(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1764664401864), time.UnixMilli(1764668001864)
	_, err := e.GetAccountsTransferRecords(generateContext(t), endTime, startTime, "", currency.BTC, 0, 0)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		startTime, endTime = time.Now().Add(-time.Hour), time.Now()
	}
	_, err = e.GetAccountsTransferRecords(generateContext(t), startTime, endTime, "", currency.BTC, 0, 0)
	require.NoError(t, err)

	_, err = e.GetAccountsTransferRecords(generateContext(t), time.Time{}, time.Time{}, "NEXT", currency.BTC, 1, 100)
	require.NoError(t, err)

	_, err = e.GetAccountsTransferRecords(generateContext(t), startTime, endTime, "", currency.EMPTYCODE, 0, 0)
	require.NoError(t, err)
}

func TestGetAccountTransferRecord(t *testing.T) {
	t.Parallel()
	_, err := e.GetAccountsTransferRecordByTransferID(generateContext(t), "")
	require.ErrorIs(t, err, errAccountIDRequired)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	_, err = e.GetAccountsTransferRecordByTransferID(generateContext(t), "329455537441832960")
	require.NoError(t, err)
}

func TestGetFeeInfo(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFeeInfo(generateContext(t))
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetInterestHistory(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1764664401864), time.UnixMilli(1764668001864)
	_, err := e.GetInterestHistory(generateContext(t), endTime, startTime, "", 0, 0)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		startTime, endTime = time.Now().Add(-time.Hour), time.Now()
	}
	_, err = e.GetInterestHistory(generateContext(t), startTime, endTime, "", 0, 0)
	require.NoError(t, err)

	_, err = e.GetInterestHistory(generateContext(t), time.Time{}, time.Time{}, "NEXT", 0, 0)
	require.NoError(t, err)

	_, err = e.GetInterestHistory(generateContext(t), time.Time{}, time.Time{}, "NEXT", 1, 100)
	require.NoError(t, err)

	_, err = e.GetInterestHistory(generateContext(t), time.Time{}, time.Time{}, "", 0, 0)
	require.NoError(t, err)
}

func TestGetSubAccount(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSubAccount(generateContext(t))
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSubAccountBalances(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSubAccountBalances(generateContext(t))
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSubAccountBalance(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubAccountBalance(t.Context(), "")
	require.ErrorIs(t, err, errAccountIDRequired)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	_, err = e.GetSubAccountBalance(generateContext(t), "2d45301d-5f08-4a2b-a763-f9199778d854")
	require.NoError(t, err)
}

func TestSubAccountTransfer(t *testing.T) {
	t.Parallel()
	_, err := e.SubAccountTransfer(t.Context(), &SubAccountTransferRequest{Amount: 12.34})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.SubAccountTransfer(t.Context(), &SubAccountTransferRequest{
		Currency: currency.BTC,
	})
	require.ErrorIs(t, err, order.ErrAmountIsInvalid)
	_, err = e.SubAccountTransfer(t.Context(), &SubAccountTransferRequest{
		Currency: currency.BTC,
		Amount:   1,
	})
	require.ErrorIs(t, err, errAccountIDRequired)

	_, err = e.SubAccountTransfer(t.Context(), &SubAccountTransferRequest{
		Currency:      currency.BTC,
		Amount:        1,
		FromAccountID: "1234568",
	})
	require.ErrorIs(t, err, errAccountIDRequired)
	_, err = e.SubAccountTransfer(t.Context(), &SubAccountTransferRequest{
		Currency:      currency.BTC,
		Amount:        1,
		FromAccountID: "1234568",
		ToAccountID:   "1234567",
	})
	require.ErrorIs(t, err, errAccountTypeRequired)

	_, err = e.SubAccountTransfer(t.Context(), &SubAccountTransferRequest{
		Currency:        currency.BTC,
		Amount:          1,
		FromAccountID:   "1234568",
		ToAccountID:     "1234567",
		FromAccountType: "SPOT",
	})
	require.ErrorIs(t, err, errAccountTypeRequired)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.SubAccountTransfer(generateContext(t), &SubAccountTransferRequest{
		Currency:        currency.BTC,
		Amount:          1,
		FromAccountID:   "329455537441832960",
		ToAccountID:     "329455537441832961",
		FromAccountType: "SPOT",
		ToAccountType:   "SPOT",
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSubAccountTransferRecords(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1764664401864), time.UnixMilli(1764668001864)
	_, err := e.GetSubAccountTransferRecords(generateContext(t), &SubAccountTransferRecordRequest{Currency: currency.BTC, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		startTime, endTime = time.Now().Add(-time.Hour), time.Now()
	}
	_, err = e.GetSubAccountTransferRecords(generateContext(t), &SubAccountTransferRecordRequest{
		Currency:        currency.BTC,
		FromAccountType: "SPOT",
		ToAccountType:   "FUTURES",
		ToAccountID:     "32b323201-e832-2270-78t4-e25ak408946",
		FromAccountID:   "32b323201-e832-2270-78t4-e25ak408941",
	})
	require.NoError(t, err)

	_, err = e.GetSubAccountTransferRecords(generateContext(t), &SubAccountTransferRecordRequest{Currency: currency.BTC, StartTime: startTime, EndTime: endTime})
	require.NoError(t, err)

	_, err = e.GetSubAccountTransferRecords(generateContext(t), &SubAccountTransferRecordRequest{Currency: currency.BTC, StartTime: startTime, From: 1, Limit: 100})
	require.NoError(t, err)

	_, err = e.GetSubAccountTransferRecords(generateContext(t), &SubAccountTransferRecordRequest{Currency: currency.BTC, Direction: "NEXT"})
	require.NoError(t, err)
}

func TestGetSubAccountTransferRecord(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubAccountTransferRecord(t.Context(), "")
	require.ErrorIs(t, err, errAccountIDRequired)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	_, err = e.GetSubAccountTransferRecord(generateContext(t), "329455537441832960")
	require.NoError(t, err)
}

func TestGetDepositAddresses(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	_, err := e.GetDepositAddresses(generateContext(t), currency.LTC)
	require.NoError(t, err)
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderInfo(generateContext(t), "1234", spotTradablePair, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetOrderInfo(generateContext(t), "1234", spotTradablePair, asset.Spot)
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetOrderInfo(generateContext(t), "12345", futuresTradablePair, asset.Futures)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	if !mockTests {
		t.Skip("skipped: fill amount assertions rely on mock fixture data")
	}
	result, err = e.GetOrderInfo(generateContext(t), "31234567890123456", spotTradablePair, asset.Spot)
	require.NoError(t, err)
	assert.Equal(t, 0.5, result.Amount, "Amount should be the base quantity")
	assert.Equal(t, 0.2, result.ExecutedAmount, "ExecutedAmount should be the filled base quantity")
	assert.Equal(t, 0.3, result.RemainingAmount, "RemainingAmount should be the unfilled base quantity")
	assert.Equal(t, 12000.0, result.Cost, "Cost should be the filled quote amount")
	require.Len(t, result.Trades, 1, "result must have one trade")
	assert.True(t, result.Trades[0].IsMaker, "a MAKER role should be reported as maker")

	result, err = e.GetOrderInfo(generateContext(t), "331380922769473536", futuresTradablePair, asset.Futures)
	require.NoError(t, err)
	assert.Equal(t, 5.0, result.Amount, "Amount should be the order size")
	assert.Equal(t, 3.0, result.ExecutedAmount, "ExecutedAmount should be the executed contract quantity")
	assert.Equal(t, 2.0, result.RemainingAmount, "RemainingAmount should be the unfilled contract quantity")
	assert.Equal(t, 59900.0, result.AverageExecutedPrice, "AverageExecutedPrice should be the exchange avgPx")
	assert.Equal(t, 179.7, result.Cost, "Cost should be the exchange execAmt, not avgPx times contracts")
	assert.Equal(t, currency.USDT, result.CostAsset, "CostAsset should be the quote currency")
	assert.Zero(t, result.QuoteAmount, "QuoteAmount should stay unset for a futures order")
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetDepositAddress(generateContext(t), currency.BTC, "", "TON")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestWalletActivity(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1743575750138), time.UnixMilli(1743582950138)
	_, err := e.WalletActivity(generateContext(t), endTime, startTime, "")
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		startTime, endTime = time.Now().Add(-time.Hour*2), time.Now()
	}
	_, err = e.WalletActivity(generateContext(t), startTime, endTime, "deposits")
	require.NoError(t, err)

	result, err := e.WalletActivity(generateContext(t), startTime, endTime, "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestNewCurrencyDepositAddress(t *testing.T) {
	t.Parallel()
	_, err := e.NewCurrencyDepositAddress(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.NewCurrencyDepositAddress(generateContext(t), currency.BTC)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestWithdrawCurrency(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawCurrency(t.Context(), &WithdrawCurrencyRequest{Amount: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	_, err = e.WithdrawCurrency(t.Context(), &WithdrawCurrencyRequest{Coin: currency.BTC})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	_, err = e.WithdrawCurrency(t.Context(), &WithdrawCurrencyRequest{Coin: currency.BTC, Amount: 1})
	require.ErrorIs(t, err, errInvalidWithdrawalChain)

	_, err = e.WithdrawCurrency(t.Context(), &WithdrawCurrencyRequest{Coin: currency.BTC, Amount: 1, Network: "BTC"})
	require.ErrorIs(t, err, errAddressRequired)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.WithdrawCurrency(t.Context(), &WithdrawCurrencyRequest{Network: "ERP", Coin: currency.BTC, Amount: 1, Address: "bc1qk0jareu4jytc0cfrhr5wgshsq8"})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAccountMargin(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	_, err := e.GetAccountMargin(generateContext(t), "")
	require.ErrorIs(t, err, errAccountTypeRequired)

	result, err := e.GetAccountMargin(generateContext(t), "SPOT")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetBorrowStatus(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	_, err := e.GetBorrowStatus(generateContext(t), currency.USDT)
	require.NoError(t, err)
}

func TestMaximumBuySellAmount(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginBuySellAmounts(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMarginBuySellAmounts(generateContext(t), spotTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPlaceOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PlaceOrder(t.Context(), &PlaceOrderRequest{QuoteAmount: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)
	_, err = e.PlaceOrder(t.Context(), &PlaceOrderRequest{Symbol: spotTradablePair})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	_, err = e.PlaceOrder(t.Context(), &PlaceOrderRequest{Symbol: spotTradablePair, Side: order.Sell, Type: OrderType(order.Limit)})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	_, err = e.PlaceOrder(t.Context(), &PlaceOrderRequest{Symbol: spotTradablePair, Side: order.Sell})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.PlaceOrder(t.Context(), &PlaceOrderRequest{
		Symbol:        spotTradablePair,
		Side:          order.Buy,
		Type:          OrderType(order.Market),
		BaseAmount:    1,
		Price:         40000.50000,
		TimeInForce:   TimeInForce(order.GoodTillCancel),
		ClientOrderID: "1234Abc",
	})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	_, err = e.PlaceOrder(t.Context(), &PlaceOrderRequest{
		Symbol:        spotTradablePair,
		Side:          order.Sell,
		Type:          OrderType(order.Market),
		QuoteAmount:   1,
		Price:         40000.50000,
		TimeInForce:   TimeInForce(order.GoodTillCancel),
		ClientOrderID: "1234Abc",
	})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.PlaceOrder(t.Context(), &PlaceOrderRequest{
		Symbol:        spotTradablePair,
		Side:          order.Buy,
		Type:          OrderType(order.Market),
		QuoteAmount:   100,
		Price:         100000.50000,
		TimeInForce:   TimeInForce(order.GoodTillCancel),
		ClientOrderID: "1234Abc",
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPlaceBatchOrders(t *testing.T) {
	t.Parallel()
	_, err := e.PlaceBatchOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.PlaceBatchOrders(t.Context(), []PlaceOrderRequest{{}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)
	_, err = e.PlaceBatchOrders(t.Context(), []PlaceOrderRequest{
		{
			Symbol: spotTradablePair,
		},
	})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	_, err = e.PlaceBatchOrders(t.Context(), []PlaceOrderRequest{{
		Symbol:        spotTradablePair,
		Side:          order.Buy,
		Type:          OrderType(order.Market),
		BaseAmount:    1,
		Price:         40000.50000,
		TimeInForce:   TimeInForce(order.GoodTillCancel),
		ClientOrderID: "1234Abc",
	}})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	_, err = e.PlaceBatchOrders(t.Context(), []PlaceOrderRequest{{
		Symbol:        spotTradablePair,
		Side:          order.Sell,
		Type:          OrderType(order.Market),
		QuoteAmount:   1,
		Price:         40000.50000,
		TimeInForce:   TimeInForce(order.GoodTillCancel),
		ClientOrderID: "1234Abc",
	}})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	var pair currency.Pair
	getPairFromString := func(pairString string) currency.Pair {
		pair, err = currency.NewPairFromString(pairString)
		if err != nil {
			return currency.EMPTYPAIR
		}
		return pair
	}

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.PlaceBatchOrders(t.Context(), []PlaceOrderRequest{
		{
			Symbol:        pair,
			Side:          order.Buy,
			Type:          OrderType(order.Market),
			QuoteAmount:   1,
			Price:         40000.50000,
			TimeInForce:   TimeInForce(order.GoodTillCancel),
			ClientOrderID: "1234Abc",
		},
		{
			Symbol:      getPairFromString("BTC_USDT"),
			QuoteAmount: 100,
			Side:        order.Buy,
		},
		{
			Symbol:        getPairFromString("BTC_USDT"),
			Type:          OrderType(order.Limit),
			BaseAmount:    100,
			Side:          order.Buy,
			Price:         40000.50000,
			TimeInForce:   TimeInForce(order.ImmediateOrCancel),
			ClientOrderID: "1234Abc",
		},
		{
			Symbol:      getPairFromString("ETH_USDT"),
			QuoteAmount: 1000,
			Side:        order.Buy,
		},
		{
			Symbol:        getPairFromString("TRX_USDT"),
			Type:          OrderType(order.Limit),
			BaseAmount:    15000,
			Side:          order.Sell,
			Price:         0.0623423423,
			TimeInForce:   TimeInForce(order.ImmediateOrCancel),
			ClientOrderID: "456Xyz",
		},
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelReplaceOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelReplaceOrder(t.Context(), &CancelReplaceOrderRequest{TimeInForce: TimeInForce(order.GoodTillCancel)})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelReplaceOrder(t.Context(), &CancelReplaceOrderRequest{
		OrderID:       "29772698821328896",
		ClientOrderID: "1234Abc",
		Price:         18000,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	_, err := e.GetOpenOrders(generateContext(t), spotTradablePair, "", "NEXT", "", 10)
	require.NoError(t, err)

	_, err = e.GetOpenOrders(generateContext(t), spotTradablePair, "SELL", "NEXT", "24993088082542592", 10)
	require.NoError(t, err)
}

func TestGetOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrder(t.Context(), "", "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	_, err = e.GetOrder(generateContext(t), "12345536545645", "")
	require.ErrorIs(t, err, order.ErrGetFailed)

	_, err = e.GetOrder(generateContext(t), "", "12345")
	require.ErrorIs(t, err, order.ErrGetFailed)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetOrder(generateContext(t), "12345", "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelOrderByID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelOrderByID(t.Context(), "", "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	_, err = e.CancelOrderByID(t.Context(), "", "12345536545645")
	require.ErrorIs(t, err, order.ErrCancelFailed)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelOrderByID(t.Context(), "12345536545645", "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelMultipleOrdersByIDs(t *testing.T) {
	t.Parallel()
	_, err := e.CancelOrdersByIDs(t.Context(), nil, nil)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelOrdersByIDs(t.Context(), []string{"1234"}, []string{"5678"})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelTradeOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	_, err := e.CancelTradeOrders(t.Context(), []string{"BTC_USDT", "ETH_USDT"}, []AccountType{AccountType(asset.Spot)})
	require.NoError(t, err)
}

func TestKillSwitch(t *testing.T) {
	t.Parallel()
	_, err := e.KillSwitch(t.Context(), 0)
	require.ErrorIs(t, err, errInvalidTimeout)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.KillSwitch(generateContext(t), time.Second*30)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestDisableKillSwitch(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.DisableKillSwitch(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetKillSwitchStatus(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetKillSwitchStatus(generateContext(t))
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCreateSmartOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CreateSmartOrder(t.Context(), &SmartOrderRequest{Side: order.Buy})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	_, err = e.CreateSmartOrder(t.Context(), &SmartOrderRequest{Symbol: spotTradablePair})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	_, err = e.CreateSmartOrder(t.Context(), &SmartOrderRequest{Symbol: spotTradablePair, Side: order.Buy})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	_, err = e.CreateSmartOrder(t.Context(), &SmartOrderRequest{Symbol: spotTradablePair, Side: order.Buy, BaseAmount: 10, Type: OrderType(order.StopLimit)})
	require.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder)

	_, err = e.CreateSmartOrder(t.Context(), &SmartOrderRequest{Symbol: spotTradablePair, Side: order.Buy, BaseAmount: 10, Type: OrderType(order.TrailingStopLimit), Price: 1234, TrailingOffset: "1%"})
	require.ErrorIs(t, err, errInvalidOffsetLimit)

	_, err = e.CreateSmartOrder(t.Context(), &SmartOrderRequest{Symbol: spotTradablePair, Side: order.Buy, BaseAmount: 10, Type: OrderType(order.TrailingStopLimit), Price: 1234})
	require.ErrorIs(t, err, errInvalidTrailingOffset)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CreateSmartOrder(generateContext(t), &SmartOrderRequest{
		Symbol:        spotTradablePair,
		Type:          OrderType(order.StopLimit),
		Price:         100000.5,
		ClientOrderID: "1234Abc",
		Side:          order.Buy,
		TimeInForce:   TimeInForce(order.GoodTillCancel),
		BaseAmount:    100,
	})
	require.NoError(t, err)
	require.NotNil(t, result)

	result, err = e.CreateSmartOrder(generateContext(t), &SmartOrderRequest{
		Symbol:         spotTradablePair,
		Type:           OrderType(order.TrailingStopLimit),
		Price:          100000.5,
		ClientOrderID:  "55667798abcd",
		Side:           order.Buy,
		TimeInForce:    TimeInForce(order.GoodTillCancel),
		BaseAmount:     100,
		TrailingOffset: "2%",
		LimitOffset:    "1%",
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equalf(t, int64(0), result.Code, "CreateSmartOrder error with code: %d message: %s", result.Code, result.Message)
}

func TestCancelReplaceSmartOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelReplaceSmartOrder(t.Context(), &CancelReplaceSmartOrderRequest{Price: 18000})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	_, err = e.CancelReplaceSmartOrder(t.Context(), &CancelReplaceSmartOrderRequest{NewClientOrderID: "1234Abc", Price: 18000})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelReplaceSmartOrder(t.Context(), &CancelReplaceSmartOrderRequest{
		OrderID:          "29772698821328896",
		NewClientOrderID: "1234Abc",
		Price:            18000,
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSmartOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	_, err := e.GetSmartOpenOrders(generateContext(t), 10, []string{"TRAILING_STOP", "TRAILING_STOP_LIMIT", "STOP", "STOP_LIMIT"})
	require.NoError(t, err)
}

func TestGetSmartOrderDetails(t *testing.T) {
	t.Parallel()
	_, err := e.GetSmartOrderDetails(generateContext(t), "", "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSmartOrderDetails(generateContext(t), "123313413", "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelSmartOrderByID(t *testing.T) {
	t.Parallel()
	_, err := e.CancelSmartOrderByID(t.Context(), "", "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelSmartOrderByID(t.Context(), "123313413", "")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelMultipleSmartOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelMultipleSmartOrders(t.Context(), &CancelOrdersRequest{})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelMultipleSmartOrders(t.Context(), &CancelOrdersRequest{OrderIDs: []string{"1234"}, ClientOrderIDs: []string{"5678"}})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelSmartOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelSmartOrders(t.Context(), []currency.Pair{{Base: currency.BTC, Delimiter: "_", Quote: currency.USDT}, {Base: currency.ETH, Delimiter: "_", Quote: currency.USDT}}, []AccountType{AccountType(asset.Spot)}, []OrderType{})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrdersHistory(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1764930174763), time.UnixMilli(1765290174763)
	_, err := e.GetOrdersHistory(generateContext(t), &OrdersHistoryRequest{Symbol: spotTradablePair, AccountType: "SPOT", Limit: 10, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		startTime, endTime = time.Now().Add(-time.Hour*100), time.Now()
	}
	_, err = e.GetOrdersHistory(generateContext(t), &OrdersHistoryRequest{Symbol: spotTradablePair, AccountType: "SPOT", Limit: 10, OrderTypes: []string{"LIMIT", "LIMIT_MAKER"}})
	require.NoError(t, err)

	_, err = e.GetOrdersHistory(generateContext(t), &OrdersHistoryRequest{
		Symbol:      spotTradablePair,
		AccountType: "SPOT",
		From:        228530000,
		Limit:       10,
		Direction:   "NEXT",
		Side:        order.Sell,
		HideCancel:  true,
		StartTime:   startTime,
		EndTime:     endTime,
		OrderType:   "LIMIT_MAKER",
		States:      "FAILED",
	})
	require.NoError(t, err)
}

func TestGetSmartOrderHistory(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1764930174763), time.UnixMilli(1765290174763)
	_, err := e.GetSmartOrderHistory(generateContext(t), &OrdersHistoryRequest{Limit: 10, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		startTime, endTime = time.Now().Add(-time.Hour*100), time.Now()
	}
	_, err = e.GetSmartOrderHistory(generateContext(t), &OrdersHistoryRequest{
		Symbol:      spotTradablePair,
		AccountType: "SPOT",
		OrderType:   "LIMIT",
		Side:        order.Sell,
		Direction:   "PRE",
		From:        12323123,
		Limit:       100,
		StartTime:   startTime,
		EndTime:     endTime,
		HideCancel:  true,
	})
	require.NoError(t, err)
}

func TestGetTradeHistory(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1764664401864), time.UnixMilli(1764668001864)
	_, err := e.GetTradeHistory(generateContext(t), currency.Pairs{spotTradablePair}, "", 0, 0, endTime, startTime)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		startTime, endTime = time.Now().Add(-time.Hour), time.Now()
	}
	_, err = e.GetTradeHistory(generateContext(t), currency.Pairs{spotTradablePair}, "", 0, 0, startTime, endTime)
	require.NoError(t, err)

	_, err = e.GetTradeHistory(generateContext(t), currency.Pairs{spotTradablePair}, "", 1, 100, startTime, endTime)
	require.NoError(t, err)

	_, err = e.GetTradeHistory(generateContext(t), currency.Pairs{spotTradablePair}, "NEXT", 10, 100, startTime, endTime)
	require.NoError(t, err)

	_, err = e.GetTradeHistory(generateContext(t), currency.Pairs{spotTradablePair}, "", 0, 0, time.Time{}, time.Time{})
	require.NoError(t, err)
}

func TestGetTradeOrderID(t *testing.T) {
	t.Parallel()
	_, err := e.GetTradesByOrderID(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	_, err = e.GetTradesByOrderID(generateContext(t), "13123242323")
	require.NoError(t, err)
}

func TestGenerateSubscriptions(t *testing.T) {
	t.Parallel()
	var privateQualifiedChannels []string
	if e.ValidateAPICredentials(t.Context(), asset.Spot) == nil {
		privateQualifiedChannels = append(privateQualifiedChannels, "orders", "balances")
	}

	for _, input := range []struct {
		gen func(context.Context) (subscription.List, error)
		exp []string
	}{
		{
			gen: e.generateSubscriptions,
			exp: []string{"candles_minute_5", "trades", "ticker", "book_lv2"},
		},
		{
			gen: e.generatePrivateSubscriptions,
			exp: privateQualifiedChannels,
		},
	} {
		got, err := input.gen(t.Context())
		require.NoError(t, err)

		var gotQualifiedChannels []string
		for _, inp := range got {
			gotQualifiedChannels = append(gotQualifiedChannels, inp.QualifiedChannel)
		}
		assert.Equal(t, input.exp, gotQualifiedChannels)
	}
}

func TestHandleSubscription(t *testing.T) {
	t.Parallel()
	subs, err := e.generateSubscriptions(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, subs)

	for _, s := range subs {
		if s.Authenticated {
			continue // Skip authenticated channels
		}
		t.Run(s.QualifiedChannel, func(t *testing.T) {
			t.Parallel()
			payload, err := e.handleSubscription("subscribe", s)
			require.NoError(t, err, "handleSubscription must not error")
			assert.NotEmpty(t, payload.Channel, "Channel should not be empty")
		})
	}
}

var pushMessages = []*struct {
	label          string
	payload        string
	auth           bool
	err            error
	errExplanation string
}{
	{label: "Symbols", payload: `{"channel":"symbols","data":[{"symbol":"BTC_USDC","baseCurrencyName":"BTC","quoteCurrencyName":"USDT","displayName":"BTC/USDT","state":"NORMAL","visibleStartTime":1659018819512,"tradableStartTime":1659018819512,"crossMargin":{"supportCrossMargin":true,"maxLeverage":"3"},"symbolTradeLimit":{"symbol":"BTC_USDT","priceScale":2,"quantityScale":6,"amountScale":2,"minQuantity":"0.000001","minAmount":"1","highestBid":"0","lowestAsk":"0"}}],"action":"snapshot"}`},
	{label: "Currencies", payload: `{"channel":"currencies","data":[{"currency":"BTC","id":28,"name":"Bitcoin","description":"BTC Clone","type":"address","withdrawalFee":"0.0008","minConf":2,"depositAddress":null,"blockchain":"BTC","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["BTCTRON"]},{"currency":"XRP","id":243,"name":"XRP","description":"Payment ID","type":"address-payment-id","withdrawalFee":"0.2","minConf":2,"depositAddress":"rwU8rAiE2eyEPz3sikfbHuqCuiAtdXqa2v","blockchain":"XRP","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":false,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":[]},{"currency":"ETH","id":267,"name":"Ethereum","description":"Sweep to Main Account","type":"address","withdrawalFee":"0.00197556","minConf":64,"depositAddress":null,"blockchain":"ETH","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["ETHTRON"]},{"currency":"USDT","id":214,"name":"Tether USD","description":"Sweep to Main Account","type":"address","withdrawalFee":"0","minConf":2,"depositAddress":null,"blockchain":"OMNI","delisted":false,"tradingState":"NORMAL","walletState":"DISABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["USDTETH","USDTTRON"]},{"currency":"DOGE","id":59,"name":"Dogecoin","description":"BTC Clone","type":"address","withdrawalFee":"20","minConf":6,"depositAddress":null,"blockchain":"DOGE","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["DOGETRON"]},{"currency":"LTC","id":125,"name":"Litecoin","description":"BTC Clone","type":"address","withdrawalFee":"0.001","minConf":4,"depositAddress":null,"blockchain":"LTC","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["LTCTRON"]},{"currency":"DASH","id":60,"name":"Dash","description":"BTC Clone","type":"address","withdrawalFee":"0.01","minConf":20,"depositAddress":null,"blockchain":"DASH","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":false,"isChildChain":false,"supportCollateral":false,"supportBorrow":false,"childChains":[]}],"action":"snapshot"}`},
	{label: "Currencies Malformed JSON", payload: `{"channel":"currencies","data":[{"currency":"BTC","id":28,"name":1235,"description":"BTC Clone","type":"address","withdrawalFee":"0.0008","minConf":2,"depositAddress":null,"blockchain":"BTC","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["BTCTRON"]},{"currency":"XRP","id":243,"name":"XRP","description":"Payment ID","type":"address-payment-id","withdrawalFee":"0.2","minConf":2,"depositAddress":"rwU8rAiE2eyEPz3sikfbHuqCuiAtdXqa2v","blockchain":"XRP","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":false,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":[]},{"currency":"ETH","id":267,"name":"Ethereum","description":"Sweep to Main Account","type":"address","withdrawalFee":"0.00197556","minConf":64,"depositAddress":null,"blockchain":"ETH","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["ETHTRON"]},{"currency":"USDT","id":214,"name":"Tether USD","description":"Sweep to Main Account","type":"address","withdrawalFee":"0","minConf":2,"depositAddress":null,"blockchain":"OMNI","delisted":false,"tradingState":"NORMAL","walletState":"DISABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["USDTETH","USDTTRON"]},{"currency":"DOGE","id":59,"name":"Dogecoin","description":"BTC Clone","type":"address","withdrawalFee":"20","minConf":6,"depositAddress":null,"blockchain":"DOGE","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["DOGETRON"]},{"currency":"LTC","id":125,"name":"Litecoin","description":"BTC Clone","type":"address","withdrawalFee":"0.001","minConf":4,"depositAddress":null,"blockchain":"LTC","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["LTCTRON"]},{"currency":"DASH","id":60,"name":"Dash","description":"BTC Clone","type":"address","withdrawalFee":"0.01","minConf":20,"depositAddress":null,"blockchain":"DASH","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":false,"isChildChain":false,"supportCollateral":false,"supportBorrow":false,"childChains":[]}],"action":"snapshot"}`, errExplanation: "Unhandled JSON Unmarshaling Error"},
	{label: "Candles", payload: `{"channel":"candles_minute_5","data":[{"symbol":"BTC_USDT","open":"25143.19","high":"25148.58","low":"25138.76","close":"25144.55","quantity":"0.860454","amount":"21635.20983974","tradeCount":20,"startTime":1694469000000,"closeTime":1694469299999,"ts":1694469049867}]}`},
	{label: "Candles Malformed JSON", payload: `{"channel":"candles_minute_5","data":[{"symbol":"BTC_USDT","open":"25143.19","high":"25148.58","low":"25138.76","close":"25144.55","quantity":"0.860454","amount":"21635.20983974","tradeCount":"abc","startTime":1694469000000,"closeTime":1694469299999,"ts":1694469049867}]}`, errExplanation: "Unhandled JSON Unmarshaling Error"},
	{label: "Error Candles", payload: `{"channel":"candles_minute5","data":[{"symbol":"BTC_USDT","open":"25143.19","high":"25148.58","low":"25138.76","close":"25144.55","quantity":"0.860454","amount":"21635.20983974","tradeCount":20,"startTime":1694469000000,"closeTime":1694469299999,"ts":1694469049867}]}`, err: kline.ErrInvalidInterval},
	{label: "Trades", payload: `{"channel":"trades","data":[{"symbol":"BTC_USDC","amount":"52.821342","quantity":"0.0021","takerSide":"sell","createTime":1694469183664,"price":"25153.02","id":"71076055","ts":1694469183673}]}`},
	{label: "Trades Malformed JSON", payload: `{"channel":"trades","data":[{"symbol":"BTC_USDC","amount":"52.821342","quantity":"0.0021","takerSide":123,"createTime":1694469183664,"price":"25153.02","id":"71076055","ts":1694469183673}]}`, errExplanation: "Unhandled JSON Unmarshaling Error"},
	{label: "Tickers", payload: `{"channel":"ticker","data":[{"symbol":"BTC_USDC","startTime":1694382780000,"open":"25866.3","high":"26008.47","low":"24923.65","close":"25153.02","quantity":"1626.444884","amount":"41496808.63699303","tradeCount":37124,"dailyChange":"-0.0276","markPrice":"25154.9","closeTime":1694469183664,"ts":1694469187081}]}`},
	{label: "Tickers Malformed JSON", payload: `{"channel":"ticker","data":[{"symbol":1234,"startTime":1694382780000,"open":"25866.3","high":"26008.47","low":"24923.65","close":"25153.02","quantity":"1626.444884","amount":"41496808.63699303","tradeCount":37124,"dailyChange":"-0.0276","markPrice":"25154.9","closeTime":1694469183664,"ts":1694469187081}]}`, errExplanation: "Unhandled JSON Unmarshaling Error"},
	{label: "Books", payload: `{"channel":"book","data":[{"symbol":"BTC_USDC","createTime":1694469187686,"asks":[["25157.24","0.444294"],["25157.25","0.024357"],["25157.26","0.003204"],["25163.39","0.039476"],["25163.4","0.110047"]],"bids":[["25148.8","0.00692"],["25148.61","0.021581"],["25148.6","0.034504"],["25148.59","0.065405"],["25145.52","0.79537"]],"id":598273384,"ts":1694469187733}]}`},
	{label: "Books Malformed JSON", payload: `{"channel":"book","data":[{"symbol": 12345,"createTime":1694469187686,"asks":[["25157.24","0.444294"],["25157.25","0.024357"],["25157.26","0.003204"],["25163.39","0.039476"],["25163.4","0.110047"]],"bids":[["25148.8","0.00692"],["25148.61","0.021581"],["25148.6","0.034504"],["25148.59","0.065405"],["25145.52","0.79537"]],"id":598273384,"ts":1694469187733}]}`, errExplanation: "Unhandled JSON Unmarshaling Error"},
	{label: "Orders", payload: `{"channel": "orders", "data": [{"symbol": "BTC_USDC", "type": "LIMIT", "quantity": "1", "orderId": "32471407854219264", "tradeFee": "0", "clientOrderId": "", "accountType": "SPOT", "feeCurrency": "", "eventType": "place", "source": "API", "side": "BUY", "filledQuantity": "0", "filledAmount": "0", "matchRole": "MAKER", "state": "NEW", "tradeTime": 0, "tradeAmount": "0", "orderAmount": "0", "createTime": 1648708186922, "price": "47112.1", "tradeQty": "0", "tradePrice": "0", "tradeId": "0", "ts": 1648708187469}]}`, auth: true},
	{label: "Orders Malformed JSON", payload: `{"channel": "orders", "data": [{"symbol": "BTC_USDC", "type": 1234, "quantity": "1", "orderId": "32471407854219264", "tradeFee": "0", "clientOrderId": "", "accountType": "SPOT", "feeCurrency": "", "eventType": "place", "source": "API", "side": "BUY", "filledQuantity": "0", "filledAmount": "0", "matchRole": "MAKER", "state": "NEW", "tradeTime": 0, "tradeAmount": "0", "orderAmount": "0", "createTime": 1648708186922, "price": "47112.1", "tradeQty": "0", "tradePrice": "0", "tradeId": "0", "ts": 1648708187469}]}`, auth: true, errExplanation: "Unhandled JSON Unmarshaling Error"},
	{label: "Account Balance", payload: `{ "channel": "balances", "data": [{ "changeTime": 1657312008411, "accountId": "1234", "accountType": "SPOT", "eventType": "place_order", "available": "9999999983.668", "currency": "BTC", "id": 60018450912695040, "userId": 12345, "hold": "16.332", "ts": 1657312008443 }] }`, auth: true},
	{label: "Account Balance Malformed JSON", payload: `{ "channel": "balances", "data": [{ "changeTime": 1657312008411, "accountId": 1234, "accountType": "SPOT", "eventType": "place_order", "available": "9999999983.668", "currency": "BTC", "id": 60018450912695040, "userId": 12345, "hold": "16.332", "ts": 1657312008443 }] }`, auth: true, errExplanation: "Unhandled JSON Unmarshaling Error"},
	{label: "Orderbook Level Error", payload: `{"channel":"book_lv2","data":[{"symbol":"BTC_USDC","createTime":1694469187745,"asks":[],"bids":[["25148.81","0.02158"],["25088.11","0"]],"lastId":598273385,"id":598273386,"ts":1694469187760}, {}],"action":"snapshot"}`, errExplanation: "expected 1 orderbook snapshot payload"},
	{label: "Exchange Channel", payload: `{"channel": "exchange", "action" : "snapshot", "data": [ { "MM"   :  "ON", "POM"  :  "OFF" } ] }`},
	{label: "Currencies Malformed JSON", payload: `{"channel":"currencies","data":[{"currency":124,"id":28,"name":"Bitcoin","description":"BTC Clone","type":"address","withdrawalFee":"0.0008","minConf":2,"depositAddress":null,"blockchain":"BTC","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["BTCTRON"]},{"currency":"XRP","id":243,"name":"XRP","description":"Payment ID","type":"address-payment-id","withdrawalFee":"0.2","minConf":2,"depositAddress":"rwU8rAiE2eyEPz3sikfbHuqCuiAtdXqa2v","blockchain":"XRP","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":false,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":[]},{"currency":"ETH","id":267,"name":"Ethereum","description":"Sweep to Main Account","type":"address","withdrawalFee":"0.00197556","minConf":64,"depositAddress":null,"blockchain":"ETH","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["ETHTRON"]},{"currency":"USDT","id":214,"name":"Tether USD","description":"Sweep to Main Account","type":"address","withdrawalFee":"0","minConf":2,"depositAddress":null,"blockchain":"OMNI","delisted":false,"tradingState":"NORMAL","walletState":"DISABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["USDTETH","USDTTRON"]},{"currency":"DOGE","id":59,"name":"Dogecoin","description":"BTC Clone","type":"address","withdrawalFee":"20","minConf":6,"depositAddress":null,"blockchain":"DOGE","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["DOGETRON"]},{"currency":"LTC","id":125,"name":"Litecoin","description":"BTC Clone","type":"address","withdrawalFee":"0.001","minConf":4,"depositAddress":null,"blockchain":"LTC","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":true,"isChildChain":false,"supportCollateral":true,"supportBorrow":true,"childChains":["LTCTRON"]},{"currency":"DASH","id":60,"name":"Dash","description":"BTC Clone","type":"address","withdrawalFee":"0.01","minConf":20,"depositAddress":null,"blockchain":"DASH","delisted":false,"tradingState":"NORMAL","walletState":"ENABLED","parentChain":null,"isMultiChain":false,"isChildChain":false,"supportCollateral":false,"supportBorrow":false,"childChains":[]}],"action":"snapshot"}`, errExplanation: "Unhandled JSON unmarshal error"},
	{label: "Unmarshal Error", payload: `{"channel":"abc","data":[]`, errExplanation: "Unexpected JSON input error"},
	{label: "Unhandled Channel", payload: `{"channel":"abc","data":[]}`, errExplanation: "Unhandled channel message"},
	{label: "Unhandled Event", payload: `{"event": "abc"}`, errExplanation: "Unhandled event message"},
	{label: "Pong Event", payload: `{"event": "pong"}`},
}

// testSubscriptions checks that Poloniex accepts a public connection's default subscriptions, and their removal when
// unsubscribe is set. A mock venue accepts them unless tests run live.
func testSubscriptions(t *testing.T, messageFilter string, generate func(*Exchange, context.Context) (subscription.List, error), subscribe, unsubscribe func(*Exchange, context.Context, websocket.Connection, subscription.List) error) {
	t.Helper()
	check := func(t *testing.T) {
		t.Helper()
		ex := newTestExchange(t)
		subs, err := generate(ex, t.Context())
		require.NoError(t, err, "generating subscriptions must not error")
		require.NotEmpty(t, subs, "generated subscriptions must not be empty")
		var conn websocket.Connection
		if mockTests {
			conn, _ = connectMockVenue(t, ex, messageFilter, func(request *mockRequest) []string {
				return []string{acceptance(request.Event, request.Channel[0], request.Symbols...)}
			})
		} else {
			t.Cleanup(func() { assert.NoError(t, ex.Shutdown(), "Shutdown should not error") })
			testexch.SetupWebsocket(t, ex)
			conn, err = ex.Websocket.GetConnection(messageFilter)
			require.NoError(t, err, "GetConnection must not error")
		}
		require.NoError(t, subscribe(ex, t.Context(), conn, subs), "subscribing must not error")
		assert.ElementsMatch(t, subs, ex.Websocket.GetSubscriptions(), "every subscription should be recorded")
		if mockTests { // Live, the check can start before this
			assert.True(t, ex.requestsOn(conn).refreshing.Load(), "the default level 2 subscription should have its books checked")
		}
		if unsubscribe != nil {
			require.NoError(t, unsubscribe(ex, t.Context(), conn, subs), "unsubscribing must not error")
			assert.Empty(t, ex.Websocket.GetSubscriptions(), "every subscription should be removed")
		}
	}
	if mockTests {
		synctest.Test(t, check)
	} else {
		check(t)
	}
}

func TestSubscribe(t *testing.T) {
	t.Parallel()
	testSubscriptions(t, connSpotPublic, (*Exchange).generateSubscriptions, (*Exchange).Subscribe, nil)
}

func TestUnsubscribe(t *testing.T) {
	t.Parallel()
	testSubscriptions(t, connSpotPublic, (*Exchange).generateSubscriptions, (*Exchange).Subscribe, (*Exchange).Unsubscribe)
}

func TestSubscribeFutures(t *testing.T) {
	t.Parallel()
	testSubscriptions(t, connFuturesPublic, (*Exchange).generateFuturesSubscriptions, (*Exchange).SubscribeFutures, nil)
}

func TestUnsubscribeFutures(t *testing.T) {
	t.Parallel()
	testSubscriptions(t, connFuturesPublic, (*Exchange).generateFuturesSubscriptions, (*Exchange).SubscribeFutures, (*Exchange).UnsubscribeFutures)
}

func TestWsHandleData(t *testing.T) {
	t.Parallel()
	for _, p := range pushMessages {
		t.Run(p.label, func(t *testing.T) {
			t.Parallel()
			if p.auth {
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
			}

			err := e.wsHandleData(generateContext(t), e.Websocket.Conn, []byte(p.payload))
			if p.errExplanation == "" {
				assert.ErrorIs(t, err, p.err)
			} else {
				assert.Error(t, err, p.errExplanation)
			}
		})
	}
	// Since running test in parallel shuffles the order of execution
	// We run book_lv2 data handling, ensuring the snapshot is processed before the update as follows
	err := e.wsHandleData(generateContext(t), e.Websocket.Conn, []byte(`{"channel":"book_lv2","data":[{"symbol":"BTC_USDC","createTime":1694469187745,"asks":[],"bids":[["25148.81","0.02158"],["25088.11","0.01"]],"lastId":598273385,"id":598273386,"ts":1694469187760}],"action":"snapshot"}`))
	require.NoError(t, err, "book_lv2 snapshot must not error")
	err = e.wsHandleData(generateContext(t), e.Websocket.Conn, []byte(`{"channel":"book_lv2","data":[{"symbol":"BTC_USDC","createTime":1694469187745,"asks":[],"bids":[["25148.81","0.02158"],["25088.11","0"]],"lastId":598273386,"id":598273387,"ts":1694469187760}],"action":"update"}`))
	assert.NoError(t, err, "book_lv2 update should not error")

	t.Run("orderbook validation", func(t *testing.T) {
		t.Parallel()
		testOrderbookValidation(t, (*Exchange).wsHandleData, asset.Spot, currency.NewPairWithDelimiter("BTC", "USDC", "_"), map[string][]string{
			"book": {
				`{"channel":"book","data":[{"symbol":"BTC_USDC","createTime":1694469187686,"asks":[["0","1"],["103","1"]],"bids":[["102","4"]],"id":2,"ts":1694469187733}]}`,
			},
			"book_lv2": {
				`{"channel":"book_lv2","data":[{"symbol":"BTC_USDC","createTime":1694469187745,"asks":[["103","1"]],"bids":[["102","4"]],"lastId":1,"id":2,"ts":1694469187760}],"action":"snapshot"}`,
				`{"channel":"book_lv2","data":[{"symbol":"BTC_USDC","createTime":1694469187745,"asks":[["0","1"]],"bids":[],"lastId":2,"id":3,"ts":1694469187760}],"action":"update"}`,
			},
		})
	})

	t.Run("book_lv2 sequence", func(t *testing.T) {
		t.Parallel()
		testOrderbookSequence(t, (*Exchange).wsHandleData, asset.Spot, currency.NewPairWithDelimiter("BTC", "USDC", "_"),
			`{"channel":"book_lv2","data":[{"symbol":"BTC_USDC","createTime":1694469187745,"asks":[["103","1"]],"bids":[["102","4"]],"lastId":%d,"id":%d,"ts":1694469187760}],"action":%q}`)
	})
}

// testOrderbookSequence checks that book_lv2 updates only apply to the book they follow. push is formatted with the IDs of
// the previous push and its own, and its action.
func testOrderbookSequence(t *testing.T, handle func(*Exchange, context.Context, websocket.Connection, []byte) error, a asset.Item, pair currency.Pair, push string) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		defer synctest.Sleep(orderbookRefreshDelay) // A refresh still waiting when the fake clock stops would abort the package
		ex := newTestExchange(t)
		conn := &statusConnection{connected: true}
		for _, step := range []struct {
			action     string
			previousID int64
			id         int64
			err        error
			usable     bool
		}{
			{action: "snapshot", previousID: 99, id: 100, usable: true},
			{action: "update", previousID: 100, id: 102, usable: true},
			{action: "update", previousID: 103, id: 104, err: errOrderbookOutOfSequence},
			{action: "update", previousID: 104, id: 105},
			{action: "snapshot", previousID: 105, id: 106, usable: true},
			{action: "update", previousID: 106, id: 107, usable: true},
		} {
			require.ErrorIsf(t, handle(ex, t.Context(), conn, fmt.Appendf(nil, push, step.previousID, step.id, step.action)), step.err, "%s %d must return the expected error", step.action, step.id)
			lastID, err := ex.Websocket.Orderbook.LastUpdateID(pair, a)
			if !step.usable {
				require.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "%s %d must leave the book unusable", step.action, step.id)
				require.Truef(t, ex.requestsOn(conn).refreshing.Load(), "%s %d must refresh the book over its own connection", step.action, step.id)
				continue
			}
			require.NoErrorf(t, err, "%s %d must leave the book usable", step.action, step.id)
			require.Equalf(t, step.id, lastID, "%s %d must set the book's update ID", step.action, step.id)
		}
	})
}

// testOrderbookValidation checks that each channel's last push, which has an ask priced at zero, is refused only while
// the exchange validates orderbooks
func testOrderbookValidation(t *testing.T, handle func(*Exchange, context.Context, websocket.Connection, []byte) error, a asset.Item, pair currency.Pair, channels map[string][]string) {
	t.Helper()
	for channel, pushes := range channels {
		for _, validate := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s validated %t", channel, validate), func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				ex.ValidateOrderbook = validate
				last := len(pushes) - 1
				for _, push := range pushes[:last] {
					require.NoError(t, handle(ex, t.Context(), ex.Websocket.Conn, []byte(push)), "a valid push must not error")
				}
				err := handle(ex, t.Context(), ex.Websocket.Conn, []byte(pushes[last]))
				_, bookErr := ex.Websocket.Orderbook.GetOrderbook(pair, a)
				if !validate {
					require.NoError(t, err, "an invalid push must not error while validation is bypassed")
					assert.NoError(t, bookErr, "GetOrderbook should not error while validation is bypassed")
					return
				}
				require.ErrorIs(t, err, orderbook.ErrPriceZero, "an ask priced at zero must be refused")
				assert.Error(t, bookErr, "GetOrderbook should not return a refused orderbook")
			})
		}
	}
}

func TestProcessOrders(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex))

	resp := &SubscriptionResponse{
		Channel: "orders",
		Data:    json.RawMessage(`[{"symbol":"BTC_USDT","type":"LIMIT","quantity":"0.5","orderId":"32471407854219265","tradeFee":"0.0001","clientOrderId":"","accountType":"SPOT","feeCurrency":"BTC","eventType":"trade","source":"API","side":"BUY","filledQuantity":"0.3","filledAmount":"18000","matchRole":"MAKER","state":"PARTIALLY_FILLED","tradeTime":1757800060000,"tradeAmount":"12000","orderAmount":"0","createTime":1757800000000,"price":"60000","tradeQty":"0.2","tradePrice":"60000","tradeId":"68561300","ts":1757800060010}]`),
	}
	require.NoError(t, ex.processOrders(t.Context(), resp), "processOrders must not error")
	require.Len(t, ex.Websocket.DataHandler.C, 1, "Must see exactly one order update")
	exp := []order.Detail{{
		Price:           60000,
		Amount:          0.5,
		ExecutedAmount:  0.3,
		RemainingAmount: 0.2,
		Fee:             0.0001,
		FeeAsset:        currency.BTC,
		Exchange:        ex.Name,
		OrderID:         "32471407854219265",
		Type:            order.Limit,
		Side:            order.Buy,
		Status:          order.PartiallyFilled,
		AssetType:       asset.Spot,
		Date:            time.UnixMilli(1757800000000),
		LastUpdated:     time.UnixMilli(1757800060000),
		Pair:            currency.NewPairWithDelimiter("BTC", "USDT", "_"),
		Trades: []order.TradeHistory{{
			Price:     60000,
			Amount:    0.2,
			Fee:       0.0001,
			Exchange:  ex.Name,
			TID:       "68561300",
			Type:      order.Limit,
			Side:      order.Buy,
			Timestamp: time.UnixMilli(1757800060000),
			IsMaker:   true,
			FeeAsset:  "BTC",
			Total:     12000,
		}},
	}}
	assert.Equal(t, exp, (<-ex.Websocket.DataHandler.C).Data, "processOrders should map the order update")
}

// TestProcessOrdersPlaceEventNoTrade asserts a place event does not fabricate a
// zero-value trade and does not leave LastUpdated zero.
func TestProcessOrdersPlaceEventNoTrade(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex))

	resp := &SubscriptionResponse{
		Channel: "orders",
		Data:    json.RawMessage(`[{"symbol":"BTC_USDC","type":"LIMIT","quantity":"1","orderId":"32471407854219264","tradeFee":"0","clientOrderId":"","accountType":"SPOT","feeCurrency":"","eventType":"place","source":"API","side":"BUY","filledQuantity":"0","filledAmount":"0","matchRole":"MAKER","state":"NEW","tradeTime":0,"tradeAmount":"0","orderAmount":"0","createTime":1648708186922,"price":"47112.1","tradeQty":"0","tradePrice":"0","tradeId":"0","ts":1648708187469}]`),
	}
	require.NoError(t, ex.processOrders(t.Context(), resp), "processOrders must not error for a place event")
	require.Len(t, ex.Websocket.DataHandler.C, 1, "Must see exactly one order update")
	exp := []order.Detail{{
		Price:           47112.1,
		Amount:          1,
		RemainingAmount: 1,
		Exchange:        ex.Name,
		OrderID:         "32471407854219264",
		Type:            order.Limit,
		Side:            order.Buy,
		Status:          order.New,
		AssetType:       asset.Spot,
		Date:            time.UnixMilli(1648708186922),
		LastUpdated:     time.UnixMilli(1648708187469),
		Pair:            currency.NewPairWithDelimiter("BTC", "USDC", "_"),
	}}
	assert.Equal(t, exp, (<-ex.Websocket.DataHandler.C).Data, "processOrders should map a place event without a trade")
}

// TestProcessOrdersPartiallyCanceledBatch asserts that a PARTIALLY_CANCELED
// state, as documented by Poloniex, no longer discards the whole websocket batch.
func TestProcessOrdersPartiallyCanceledBatch(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex))

	resp := &SubscriptionResponse{
		Channel: "orders",
		Data:    json.RawMessage(`[{"symbol":"BTC_USDT","type":"LIMIT","quantity":"0.5","orderId":"1","tradeFee":"0.0001","accountType":"SPOT","feeCurrency":"BTC","eventType":"trade","side":"BUY","filledQuantity":"0.3","matchRole":"TAKER","state":"PARTIALLY_FILLED","tradeTime":1757800060000,"tradeAmount":"18000","createTime":1757800000000,"price":"60000","tradeQty":"0.3","tradePrice":"60000","tradeId":"68561300","ts":1757800060010},{"symbol":"BTC_USDT","type":"LIMIT","quantity":"0.5","orderId":"2","tradeFee":"0","accountType":"SPOT","feeCurrency":"","eventType":"canceled","side":"SELL","filledQuantity":"0.25","state":"PARTIALLY_CANCELED","tradeTime":0,"createTime":1757800000000,"price":"61000","tradeId":"0","ts":1757800090000}]`),
	}
	require.NoError(t, ex.processOrders(t.Context(), resp), "processOrders must not error for a PARTIALLY_CANCELED state")
	require.Len(t, ex.Websocket.DataHandler.C, 1, "Must see exactly one order update")
	exp := []order.Detail{
		{
			Price:           60000,
			Amount:          0.5,
			ExecutedAmount:  0.3,
			RemainingAmount: 0.2,
			Fee:             0.0001,
			FeeAsset:        currency.BTC,
			Exchange:        ex.Name,
			OrderID:         "1",
			Type:            order.Limit,
			Side:            order.Buy,
			Status:          order.PartiallyFilled,
			AssetType:       asset.Spot,
			Date:            time.UnixMilli(1757800000000),
			LastUpdated:     time.UnixMilli(1757800060000),
			Pair:            currency.NewPairWithDelimiter("BTC", "USDT", "_"),
			Trades: []order.TradeHistory{{
				Price:     60000,
				Amount:    0.3,
				Fee:       0.0001,
				Exchange:  ex.Name,
				TID:       "68561300",
				Type:      order.Limit,
				Side:      order.Buy,
				Timestamp: time.UnixMilli(1757800060000),
				FeeAsset:  "BTC",
				Total:     18000,
			}},
		},
		{
			Price:           61000,
			Amount:          0.5,
			ExecutedAmount:  0.25,
			RemainingAmount: 0.25,
			Exchange:        ex.Name,
			OrderID:         "2",
			Type:            order.Limit,
			Side:            order.Sell,
			Status:          order.PartiallyCancelled,
			AssetType:       asset.Spot,
			Date:            time.UnixMilli(1757800000000),
			LastUpdated:     time.UnixMilli(1757800090000),
			Pair:            currency.NewPairWithDelimiter("BTC", "USDT", "_"),
		},
	}
	assert.Equal(t, exp, (<-ex.Websocket.DataHandler.C).Data, "processOrders should deliver both orders, with a trade only on the fill")
}

func TestProcessCandlestickDataIntervalMapping(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex))

	resp := &SubscriptionResponse{
		Data: json.RawMessage(`[{"symbol":"BTC_USDT","open":"25143.19","high":"25148.58","low":"25138.76","close":"25144.55","quantity":"0.860454","amount":"21635.20983974","tradeCount":20,"startTime":1694469000000,"closeTime":1694469299999,"ts":1694469049867}]`),
	}
	err := ex.processCandlestickData(t.Context(), resp, "minute_5")
	require.NoError(t, err)

	select {
	case msg := <-ex.Websocket.DataHandler.C:
		got, ok := msg.Data.([]kline.Item)
		require.True(t, ok, "expected []kline.Item")
		assert.Equal(t, []kline.Item{{
			Pair:     currency.NewPairWithDelimiter("BTC", "USDT", "_"),
			Exchange: ex.Name,
			Asset:    asset.Spot,
			Interval: kline.FiveMin,
			Candles: []kline.Candle{{
				Time:   time.UnixMilli(1694469000000),
				Open:   25143.19,
				Close:  25144.55,
				High:   25148.58,
				Low:    25138.76,
				Volume: 0.860454,
			}},
		}}, got)
	default:
		require.Fail(t, "expected websocket candle payload")
	}
}

var spotPrivatePushDataMap = []struct {
	k         string
	v         string
	signature any
}{
	{k: "Error", v: `{ "event": "error", "message": "Error Message" }`, signature: &SubscriptionPayload{Event: "subscribe", Channel: []string{"exchange"}}},
	{k: "Subscribe", v: `{"event": "subscribe", "channel": "exchange"}`, signature: &SubscriptionPayload{Event: "subscribe", Channel: []string{"exchange"}}},
	{k: "Unsubscription Response", v: `{ "channel": "orders", "event": "unsubscribe", "symbols": ["all"] }`, signature: &SubscriptionPayload{Event: "unsubscribe", Channel: []string{"orders"}, Symbols: []string{"all"}}},
	{k: "Auth Successful", v: `{ "data":  { "success": true, "ts": 1645597033915 }, "channel": "auth" }`, signature: "auth"},
	{k: "Auth Failed", v: `{"data": { "success": false, "message": "Authentication failed!", "ts": 1646276295075 }, "channel": "auth"}`, signature: "auth"},
	{k: "Order Subscription", v: `{ "channel": "orders", "event": "subscribe" }`, signature: &SubscriptionPayload{Event: "subscribe", Channel: []string{"orders"}, Symbols: []string{"all"}}},
	{k: "Create Order Successful", v: `{ "id": "1234567", "data": [{ "orderId": 205343650954092544, "clientOrderId": "", "message": "", "code": 200 }] }`, signature: "1234567"},
	{k: "Create Order Failure", v: `{ "id": "123457", "data": [{ "orderId": 0, "clientOrderId": null, "message": "Currency trade disabled", "code": 21352 }] }`, signature: "123457"},
	{k: "Cancel Multiple Order Successful", v: `{ "id": "1234567", "data": [{ "orderId": 170903943331844096, "clientOrderId": "45662xyz", "message": "", "code": 200 }, { "orderId": 170904091512410112, "clientOrderId": "xasd2343", "message": "", "code": 200 }] }`, signature: "1234567"},
	{k: "Cancel All Order Successful", v: `{ "id": "1234567", "data": [{ "orderId": 170903943331844096, "clientOrderId": "45662xyz", "message": "", "code": 200 }, { "orderId": 170904091512410112, "clientOrderId": "xasd2343", "message": "", "code": 200 }] }`, signature: "1234567"},
}

func TestWsSpotPrivateHandleData(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")
	if mockTests {
		t.Skip(websocketMockTestsSkipped)
	}

	e.setAPICredential(apiCredentials)
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	require.True(t, e.Websocket.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints must return true")

	t.Cleanup(func() { assert.NoError(t, e.Shutdown(), "Shutdown should not error") })
	testexch.SetupWebsocket(t, e)
	conn, err := e.Websocket.GetConnection(connSpotPrivate)
	require.NoError(t, err)
	require.NotNil(t, conn)

	for _, data := range spotPrivatePushDataMap {
		if request, ok := data.signature.(*SubscriptionPayload); ok {
			e.requestsOn(conn).expect(request)
		}
		buf, err := conn.MatchReturnResponses(t.Context(), data.signature, 1)
		require.NoError(t, err)

		err = e.wsHandleData(t.Context(), conn, []byte(data.v))
		require.NoError(t, err)

		select {
		case <-buf:
			// success
		case <-time.After(10 * time.Millisecond):
			t.Fatalf("timeout waiting for websocket stream data with signature %s", data.signature)
		}
	}
}

func TestSendWebsocketRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ex := newTestExchange(t)
		// Without subscriptions the manager connects without dialling Poloniex
		ex.Features.Subscriptions = nil
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Futures, false), "SetAssetEnabled must not error")
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
		conn, _ := connectMockVenue(t, ex, connSpotPrivate, func(request *mockRequest) []string {
			return []string{fmt.Sprintf(`{"id":%q,"data":[{"orderId":205343650954092544,"clientOrderId":"","message":"","code":200}]}`, request.ID)}
		})
		t.Cleanup(func() { assert.NoError(t, ex.Websocket.Disable(), "Disable should not error") })
		resp, err := ex.SendWebsocketRequest[*WsOrderIDResponse](t.Context(), "createOrder", &PlaceOrderRequest{})
		require.NoError(t, err, "SendWebsocketRequest must not error")
		assert.Equal(t, []*WsOrderIDResponse{{OrderID: 205343650954092544, Code: 200}}, resp, "SendWebsocketRequest should return the reply to its own request")
		assert.True(t, ex.requestsOn(conn).sendMtx.TryLock(), "SendWebsocketRequest should release its connection's send lock")
	})
}

func TestWsCreateOrder(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")

	_, err := e.WsCreateOrder(t.Context(), &PlaceOrderRequest{QuoteAmount: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	_, err = e.WsCreateOrder(t.Context(), &PlaceOrderRequest{
		Symbol: spotTradablePair,
	})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	_, err = e.WsCreateOrder(t.Context(), &PlaceOrderRequest{
		Symbol: spotTradablePair,
		Side:   order.Sell,
	})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	if mockTests {
		t.Skip(websocketMockTestsSkipped)
	}

	e.setAPICredential(apiCredentials)
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	require.True(t, e.Websocket.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints must return true")

	t.Cleanup(func() { assert.NoError(t, e.Shutdown(), "Shutdown should not error") })
	testexch.SetupWebsocket(t, e)
	result, err := e.WsCreateOrder(generateContext(t), &PlaceOrderRequest{
		Symbol:        spotTradablePair,
		Side:          order.Buy,
		Type:          OrderType(order.Market),
		QuoteAmount:   400050.0,
		BaseAmount:    100,
		Price:         40000.50000,
		TimeInForce:   TimeInForce(order.GoodTillCancel),
		ClientOrderID: "1234Abcde",
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestWsCancelMultipleOrdersByIDs(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")

	_, err := e.WsCancelMultipleOrdersByIDs(t.Context(), []string{}, []string{})
	assert.ErrorIs(t, err, order.ErrOrderIDNotSet)

	if mockTests {
		t.Skip(websocketMockTestsSkipped)
	}

	e.setAPICredential(apiCredentials)
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	require.True(t, e.Websocket.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints must return true")

	t.Cleanup(func() { assert.NoError(t, e.Shutdown(), "Shutdown should not error") })
	testexch.SetupWebsocket(t, e)
	result, err := e.WsCancelMultipleOrdersByIDs(t.Context(), []string{"1234"}, []string{"5678"})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestWsCancelTradeOrders(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")

	if mockTests {
		t.Skip(websocketMockTestsSkipped)
	}
	e.setAPICredential(apiCredentials)
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	require.True(t, e.Websocket.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints must return true")

	t.Cleanup(func() { assert.NoError(t, e.Shutdown(), "Shutdown should not error") })
	testexch.SetupWebsocket(t, e)
	result, err := e.WsCancelTradeOrders(t.Context(), []string{"BTC_USDT", "ETH_USDT"}, []AccountType{AccountType(asset.Spot)})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	err := e.UpdateOrderExecutionLimits(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	err = e.UpdateOrderExecutionLimits(t.Context(), asset.Futures)
	require.NoError(t, err)

	instrument, err := e.GetFuturesProduct(t.Context(), futuresTradablePair)
	require.NoError(t, err)
	require.NotNil(t, instrument)

	lms, err := e.GetOrderExecutionLimits(asset.Futures, futuresTradablePair)
	require.NoError(t, err)
	require.NotNil(t, lms)
	assert.Equal(t, lms.PriceStepIncrementSize, instrument.TickSize.Float64())
	assert.Equal(t, lms.MinimumBaseAmount, instrument.MinQuantity.Float64())
	assert.Equal(t, lms.MinimumQuoteAmount, float64(instrument.MinSize))

	// sample test for spot instrument order execution limit

	err = e.UpdateOrderExecutionLimits(t.Context(), asset.Spot)
	require.NoError(t, err)

	spotInstruments, err := e.GetSymbol(t.Context(), spotTradablePair)
	require.NoError(t, err)
	require.NotNil(t, spotInstruments)

	lms, err = e.GetOrderExecutionLimits(asset.Spot, spotTradablePair)
	require.NoError(t, err)
	require.Len(t, spotInstruments, 1)
	require.Equal(t, lms.PriceStepIncrementSize, priceScaleMultipliers[spotInstruments[0].SymbolTradeLimit.PriceScale])
	require.Equal(t, lms.MinimumBaseAmount, spotInstruments[0].SymbolTradeLimit.MinQuantity.Float64())
	assert.Equal(t, lms.MinimumQuoteAmount, spotInstruments[0].SymbolTradeLimit.MinAmount.Float64())
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	testexch.UpdatePairsOnce(t, e)
	for _, a := range e.GetAssetTypes(false) {
		pairs, err := e.CurrencyPairs.GetPairs(a, false)
		assert.NoError(t, err)
		assert.NotEmpty(t, pairs)

		resp, err := e.GetCurrencyTradeURL(t.Context(), a, pairs[0])
		assert.NoError(t, err)
		assert.NotEmpty(t, resp)
	}
}

var futuresPushDataMap = []struct {
	label          string
	payload        string
	err            error
	errExplanation string
}{
	{label: "Symbols", payload: `{"channel": "symbol", "data": [ { "symbol": "BTC_USDT_PERP", "visibleStartTime": "1584721775000", "tradableStartTime": "1584721775000", "pxScale": "0.01,0.1,1,10,100", "lotSz": 1, "minSz": 1, "ctVal": "0.001", "status": "OPEN", "maxPx": "1000000", "minPx": "0.01", "marketMaxQty": 100000, "limitMaxQty": 100000, "maxQty": "1000000", "minQty": "1", "maxLever": "75", "lever": "20", "ctType": "LINEAR", "alias": "", "bAsset": ".PXBTUSDT", "bCcy": "BTC", "qCcy": "USDT", "sCcy": "USDT", "tSz": "0.01", "oDate": "1547435912000", "iM": "0.0133", "mR": "5000", "mM": "0.006" } ], "action": "snapshot" }`},
	{label: "Product Info", payload: `{"channel": "symbol", "data":[{"symbol": "BTC_USDT_PERP", "visibleStartTime": "1584721775000", "tradableStartTime": "1584721775000", "pxScale": "0.01,0.1,1,10,100", "lotSz": 1, "minSz": 1, "ctVal": "0.001", "status": "OPEN", "maxPx": "1000000", "minPx": "0.01", "marketMaxQty": 100000, "limitMaxQty": 100000, "maxQty": "1000000", "minQty": "1", "maxLever": "75", "lever": "20", "ctType": "LINEAR", "alias": "", "bAsset": ".PXBTUSDT", "bCcy": "BTC", "qCcy": "USDT", "sCcy": "USDT", "tSz": "0.01","oDate": "1547435912000", "iM": "0.0133", "mR": "5000", "mM": "0.006" } ], "action": "snapshot"}`},
	{label: "Orderbook", payload: `{"channel":"book","data":[{"asks":[["87854.92","9"],["87854.93","1"],["87861.31","1"],["87864.51","530"],["87866.84","21"]],"bids":[["87851.73","1"],["87851.72","1"],["87811.92","158"],["87810.84","9"],["87809.78","446"]],"id":3206990058,"ts":1765921966039,"s":"BTC_USDT_PERP","cT":1765921965951}]}`},
	{label: "K-Line Data", payload: `{"channel": "candles_minute_1", "data": [ ["BTC_USDT_PERP","91883.46","91958.73","91883.46","91958.73","367.68438","4",2,1741243200000,1741243259999,1741243218348]]}`},
	{label: "K-Line Five Min Data", payload: `{"channel": "candles_minute_5", "data": [ ["BTC_USDT_PERP","91883.46","91958.73","91883.46","91958.73","367.68438","4",2,1741243200000,1741243259999,1741243218348]]}`},
	{label: "Err K-Line Five Min Data", payload: `{"channel": "candles_minute5", "data": [ ["BTC_USDT_PERP","91883.46","91958.73","91883.46","91958.73","367.68438","4",2,1741243200000,1741243259999,1741243218348]]}`, err: kline.ErrInvalidInterval},
	{label: "Tickers", payload: `{"channel": "tickers", "data": [ { "s": "BTC_USDT_PERP", "o": "46000", "l": "26829.541", "h": "46100", "c": "46100", "qty": "18736", "amt": "8556118.81658", "tC": 44, "sT": 1718785800000, "cT": 1718872244268, "dC": "0.0022", "bPx": "46000", "bSz": "46000", "aPx": "46100", "aSz": "9279", "ts": 1718872247385}]}`},
	{label: "Trades", payload: `{"channel":"trades", "data": [ { "id": 291, "ts": 1718871802553, "s": "BTC_USDT_PERP", "px": "46100", "qty": "1", "amt": "461", "side": "buy", "cT": 1718871802534}]}`},
	{label: "Index Price", payload: `{"channel": "index_price", "data": [ { "ts": 1719226453000, "s": "BTC_USDT_PERP", "iPx": "34400"}]}`},
	{label: "Mark Price", payload: `{"channel":"mark_price", "data": [ { "ts": 1719226453000, "s": "BTC_USDT_PERP", "mPx": "34400"}]}`},
	{label: "Mark Price K-line Data", payload: `{"channel": "mark_price_candles_minute_1", "data": [["BTC_USDT_PERP","57800.17","57815.95","57809.65","57800.17",1725264900000,1725264959999,1725264919140]]}`},
	{label: "Index Price K-line Data", payload: `{"channel": "index_candles_minute_1", "data": [ ["BTC_USDT_PERP","57520.09","57614.9","57520.09","57609.89",1725248760000,1725248819999,1725248813187]]}`},
	{label: "Funding Rate", payload: `{"channel":"funding_rate", "data": [ { "ts": 1718874420000, "s": "BTC_USDT_PERP", "nFR": "0.000003", "fR": "0.000619", "fT": 1718874000000, "nFT": 1718874900000}]}`},
	{label: "Positions", payload: `{"channel":"positions", "data": [ { "symbol": "BTC_USDT_PERP", "posSide": "BOTH", "side": "buy", "mgnMode": "CROSS", "openAvgPx": "64999", "qty": "1", "oldQty": "0", "availQty": "1", "lever": 1, "fee": "-0.259996", "adl": "0", "liqPx": "-965678126.114070339063390145", "mgn": "604.99", "im": "604.99", "mm": "3.327445", "upl": "-45", "uplRatio": "-0.0743", "pnl": "0", "markPx": "60499", "mgnRatio": "0.000007195006959591", "state": "NORMAL", "ffee": "0", "fpnl": "0", "cTime": 1723459553457, "uTime": 1725330697439, "ts": 1725330697459}]}`},
	{label: "Orders", payload: `{"channel": "orders", "data": [ { "symbol": "BTC_USDT_PERP", "side": "BUY", "type": "LIMIT", "mgnMode": "CROSS", "timeInForce": "GTC", "clOrdId": "polo353849510130364416", "sz": "1", "px": "64999", "reduceOnly": false, "posSide": "BOTH", "ordId": "353849510130364416", "state": "NEW", "source": "WEB", "avgPx": "0", "execQty": "0", "execAmt": "0", "feeCcy": "", "feeAmt": "0", "deductCcy": "", "deductAmt": "0", "actType": "TRADING", "qCcy": "USDT", "cTime": 1725330697421, "uTime": 1725330697421, "ts": 1725330697451}]}`},
	{label: "Trade", payload: `{"channel": "trade", "data": [ { "symbol": "BTC_USDT_PERP", "side": "BUY", "ordId": "353849510130364416", "clOrdId": "polo353849510130364416", "role": "TAKER", "trdId": "48", "feeCcy": "USDT", "feeAmt": "0.259996", "deductCcy": "", "deductAmt": "0", "fpx": "64999", "fqty": "1", "uTime": 1725330697559, "ts": 1725330697579}]}`},
	{label: "Account Change", payload: `{"channel": "account", "data": [ { "state": "NORMAL", "eq": "9604385.495986629521985415", "isoEq": "0", "im": "281.27482", "mm": "65.7758462", "mmr": "0.000006848522086861", "upl": "702.005423182573616772", "availMgn": "9604104.221166629521985415", "details": [ { "ccy": "USDT", "eq": "9604385.495986629521985415", "isoEq": "0", "avail": "9603683.490563446948368643", "upl": "702.005423182573616772", "isoAvail": "0", "isoHold": "0", "isoUpl": "0", "im": "281.27482", "imr": "0.000029286081875569", "mm": "65.7758462", "mmr": "0.000006848522086861", "cTime": 1723431998599, "uTime": 1725329576649 } ], "cTime": 1689326308656, "uTime": 1725329576649, "ts": 1725329576659}]}`},
	{label: "Open Interest", payload: `{"channel": "open_interest", "data": [ { "s": "BTC_USDT_PERP", "oInterest": "19774.000000000000000000", "ts": 1747296831379 } ], "action": "snapshot"}`},
	{label: "Liquidation Price", payload: `{"channel": "liquidation_orders", "data": [ { "s": "BTC_USDT_PERP", "side": "BUY", "posSide": "BOTH", "sz": "1", "bkPx": "94120.8368032", "uTime": 1739367328421, "ts": 1739367328446}]}`},
	{label: "Limit Price", payload: `{"channel": "limit_price", "data": [ { "ts": 1739346571315, "s": "BTC_USDT_PERP", "buyLmt": "100790.67", "sellLmt": "91191.57" } ], "action": "update" }`},
	{label: "Unhandle Mark Price Unmarshal Error", payload: `{"channel":"mark_price", "data": [ { "ts": 1719226453000, "s": 123, "mPx": "34400"}]}`, errExplanation: "Unhandled event message"},
	{label: "Unhandled Symbols Unmarshal Error", payload: `{"channel": "symbol", "data": [{"symbol": "BTC_USDT_PERP", "visibleStartTime": "1584721775000", "tradableStartTime": "1584721775000", "pxScale": "0.01,0.1,1,10,100", "lotSz": "1", "minSz": 1, "ctVal": "0.001", "status": "OPEN", "maxPx": "1000000", "minPx": "0.01", "marketMaxQty": 100000, "limitMaxQty": 100000, "maxQty": "1000000", "minQty": "1", "maxLever": "75", "lever": "20", "ctType": "LINEAR", "alias": "", "bAsset": ".PXBTUSDT", "bCcy": "BTC", "qCcy": "USDT", "sCcy": "USDT", "tSz": "0.01", "oDate": "1547435912000", "iM": "0.0133", "mR": "5000", "mM": "0.006" } ], "action": "snapshot" }`, errExplanation: "Unhandled event message"},
	{label: "Unhandled Index Price Unmarshal Error", payload: `{"channel": "index_price", "data": [ { "ts": 1719226453000, "s": 123, "iPx": "34400"}]}`, errExplanation: "Unhandled event message"},
	{label: "Unhandled Mark Price Unmarshal Error", payload: `{"channel":"mark_price", "data": [ { "ts": 1719226453000, "s": 123456, "mPx": "34400"}]}`, errExplanation: "Unhandled event message"},
	{label: "Unhandled Positions Unmarshal Error", payload: `{"channel":"positions", "data": [ { "symbol": "BTC_USDT_PERP", "posSide": "BOTH", "side": 123, "mgnMode": "CROSS", "openAvgPx": "64999", "qty": "1", "oldQty": "0", "availQty": "1", "lever": 1, "fee": "-0.259996", "adl": "0", "liqPx": "-965678126.114070339063390145", "mgn": "604.99", "im": "604.99", "mm": "3.327445", "upl": "-45", "uplRatio": "-0.0743", "pnl": "0", "markPx": "60499", "mgnRatio": "0.000007195006959591", "state": 1, "ffee": "0", "fpnl": "0", "cTime": 1723459553457, "uTime": 1725330697439, "ts": 1725330697459}]}`, errExplanation: "Unhandled event message"},
	{label: "Unhandled Limit Price Unmarshal Error", payload: `{"channel": "limit_price", "data": [ { "ts": 1739346571315, "s": 124, "buyLmt": "100790.67", "sellLmt": "91191.57" } ], "action": "update" }`, errExplanation: "Unhandled event message"},
	{label: "Unhandled Open Interest Unmarshal Error", payload: `{"channel": "open_interest", "data": [ { "s": 123, "oInterest": "19774.000000000000000000", "ts": 1747296831379 } ], "action": "snapshot"}`, errExplanation: "Unhandled event message"},
	{label: "Unhandled Liquidation Price Unmarshal Error", payload: `{"channel": "liquidation_orders", "data": [ { "s": "BTC_USDT_PERP", "side": 123, "posSide": "BOTH", "sz": "1", "bkPx": "94120.8368032", "uTime": 1739367328421, "ts": 1739367328446}]}`, errExplanation: "Unhandled event message"},
	{label: "Unmarshal Error", payload: `{"channel":"abc","data":[]`, errExplanation: "Unexpected JSON input error"},
	{label: "Unhandled Channel", payload: `{"channel":"abc","data":[]}`, errExplanation: "Unhandled channel message"},
	{label: "Unhandled Event", payload: `{"event": "abc"}`, errExplanation: "Unhandled event message"},
	{label: "Pong", payload: `{"event": "pong"}`},
}

func TestWsFuturesHandleData(t *testing.T) {
	t.Parallel()
	for _, data := range futuresPushDataMap {
		t.Run(data.label, func(t *testing.T) {
			t.Parallel()
			err := e.wsFuturesHandleData(t.Context(), e.Websocket.Conn, []byte(data.payload))
			if data.errExplanation == "" {
				assert.ErrorIs(t, err, data.err)
			} else {
				assert.Error(t, err, data.errExplanation)
			}
		})
	}
	// Since running test in parallel shuffles the order of execution
	// We run book_lv2 data handling, ensuring the snapshot is processed before the update as follows
	err := e.wsFuturesHandleData(generateContext(t), e.Websocket.Conn, []byte(`{"channel":"book_lv2","data":[{"asks":[["87845.63","1"],["87850.4","1"],["87859.98","9"],["87866.84","21"],["87888.32","33"],["87891.40","106"],["87894.48","705"],["87897.56","238"],["87900.64","762"],["87905.16","8"],["87911.17","34"],["87913.95","4040"],["87915.13","470"],["87919.09","199"],["87922.74","2141"],["87923.05","758"],["87931.52","1568"],["87937.09","10"],["87940.31","1392"],["87940.61","64"]],"bids":[["87842.42","1"],["87842.41","1"],["87835.72","1138"],["87834.64","226"],["87833.61","446"],["87833.56","26"],["87832.48","13"],["87831.40","130"],["87807.27","69"],["87798.48","935"],["87794.18","1932"],["87791.10","296"],["87789.69","1596"],["87788.02","320"],["87784.94","131"],["87781.86","242"],["87780.90","768"],["87772.11","1737"],["87771.33","910"],["87767.37","261"]],"lid":3206980818,"id":3206980819,"ts":1765921828543,"s":"BTC_USDT_PERP","cT":1765921827839}],"action":"snapshot"}`))
	require.NoError(t, err, "Futures Orderbook Level-2 Snapshot must not error")
	err = e.wsFuturesHandleData(t.Context(), e.Websocket.Conn, []byte(`{"channel":"book_lv2","data":[{"asks":[],"bids":[["87807.27","4"]],"lid":3206980819,"id":3206980843,"ts":1765921828626,"s":"BTC_USDT_PERP","cT":1765921828619}],"action":"update"}`))
	assert.NoError(t, err, "Futures Orderbook Level-2 Update should not error")

	t.Run("book_lv2 updates match levels by price", func(t *testing.T) {
		t.Parallel()
		pair := currency.NewPairWithDelimiter("BTC", "USDT_PERP", "_")
		for _, tc := range []struct {
			name       string
			update     string
			asks, bids orderbook.Levels
		}{
			{
				name:   "changed amount",
				update: `"asks":[["104","9"]],"bids":[["101","9"]]`,
				asks:   orderbook.Levels{{Price: 103, Amount: 1}, {Price: 104, Amount: 9}, {Price: 105, Amount: 3}},
				bids:   orderbook.Levels{{Price: 102, Amount: 4}, {Price: 101, Amount: 9}, {Price: 100, Amount: 6}},
			},
			{
				name:   "removed level",
				update: `"asks":[["104","0"]],"bids":[["101","0"]]`,
				asks:   orderbook.Levels{{Price: 103, Amount: 1}, {Price: 105, Amount: 3}},
				bids:   orderbook.Levels{{Price: 102, Amount: 4}, {Price: 100, Amount: 6}},
			},
			{
				name:   "new level",
				update: `"asks":[["104.5","9"]],"bids":[["100.5","9"]]`,
				asks:   orderbook.Levels{{Price: 103, Amount: 1}, {Price: 104, Amount: 2}, {Price: 104.5, Amount: 9}, {Price: 105, Amount: 3}},
				bids:   orderbook.Levels{{Price: 102, Amount: 4}, {Price: 101, Amount: 5}, {Price: 100.5, Amount: 9}, {Price: 100, Amount: 6}},
			},
			{
				name:   "one bid replaces another",
				update: `"asks":[],"bids":[["102","0"],["99.5","9"]]`,
				asks:   orderbook.Levels{{Price: 103, Amount: 1}, {Price: 104, Amount: 2}, {Price: 105, Amount: 3}},
				bids:   orderbook.Levels{{Price: 101, Amount: 5}, {Price: 100, Amount: 6}, {Price: 99.5, Amount: 9}},
			},
			{
				name:   "one ask replaces another",
				update: `"asks":[["103.5","9"],["105","0"]],"bids":[]`,
				asks:   orderbook.Levels{{Price: 103, Amount: 1}, {Price: 103.5, Amount: 9}, {Price: 104, Amount: 2}},
				bids:   orderbook.Levels{{Price: 102, Amount: 4}, {Price: 101, Amount: 5}, {Price: 100, Amount: 6}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Test instance Setup must not error")
				ex.Name = t.Name() // The orderbook store is global, so each case needs its own exchange name
				err := ex.wsFuturesHandleData(t.Context(), ex.Websocket.Conn, []byte(`{"channel":"book_lv2","data":[{"asks":[["103","1"],["104","2"],["105","3"]],"bids":[["102","4"],["101","5"],["100","6"]],"lid":1,"id":2,"ts":1765921828543,"s":"BTC_USDT_PERP","cT":1765921827839}],"action":"snapshot"}`))
				require.NoError(t, err, "book_lv2 snapshot must not error")
				err = ex.wsFuturesHandleData(t.Context(), ex.Websocket.Conn, []byte(`{"channel":"book_lv2","data":[{`+tc.update+`,"lid":2,"id":3,"ts":1765921828626,"s":"BTC_USDT_PERP","cT":1765921828619}],"action":"update"}`))
				require.NoError(t, err, "book_lv2 update must not error")
				book, err := ex.Websocket.Orderbook.GetOrderbook(pair, asset.Futures)
				require.NoError(t, err, "GetOrderbook must not error")
				assert.Equal(t, tc.asks, book.Asks, "asks should match")
				assert.Equal(t, tc.bids, book.Bids, "bids should match")
				assert.Equal(t, int64(3), book.LastUpdateID, "LastUpdateID should match the update ID")
				assert.Equal(t, int64(1765921828619), book.LastUpdated.UnixMilli(), "LastUpdated should match the update creation time")
				assert.Equal(t, int64(1765921828626), book.LastPushed.UnixMilli(), "LastPushed should match the update push time")
			})
		}
	})

	t.Run("orderbook validation", func(t *testing.T) {
		t.Parallel()
		testOrderbookValidation(t, (*Exchange).wsFuturesHandleData, asset.Futures, currency.NewPairWithDelimiter("BTC", "USDT_PERP", "_"), map[string][]string{
			"book": {
				`{"channel":"book","data":[{"asks":[["0","1"],["103","1"]],"bids":[["102","4"]],"id":2,"ts":1765921828543,"s":"BTC_USDT_PERP","cT":1765921827839}]}`,
			},
			"book_lv2": {
				`{"channel":"book_lv2","data":[{"asks":[["103","1"]],"bids":[["102","4"]],"lid":1,"id":2,"ts":1765921828543,"s":"BTC_USDT_PERP","cT":1765921827839}],"action":"snapshot"}`,
				`{"channel":"book_lv2","data":[{"asks":[["0","1"]],"bids":[],"lid":2,"id":3,"ts":1765921828626,"s":"BTC_USDT_PERP","cT":1765921828619}],"action":"update"}`,
			},
		})
	})

	t.Run("book_lv2 sequence", func(t *testing.T) {
		t.Parallel()
		testOrderbookSequence(t, (*Exchange).wsFuturesHandleData, asset.Futures, currency.NewPairWithDelimiter("BTC", "USDT_PERP", "_"),
			`{"channel":"book_lv2","data":[{"asks":[["103","1"]],"bids":[["102","4"]],"lid":%d,"id":%d,"ts":1765921828626,"s":"BTC_USDT_PERP","cT":1765921828619}],"action":%q}`)
	})
}

var futuresPrivatePushDataMap = []struct {
	k         string
	v         string
	signature any
}{
	{k: "Error", v: `{ "event": "error", "message": "Error Message" }`, signature: &SubscriptionPayload{Event: "subscribe", Channel: []string{"orders"}}},
	{k: "Subscription Response", v: `{ "channel": "orders", "event": "subscribe", "symbols": ["all"] }`, signature: &SubscriptionPayload{Event: "subscribe", Channel: []string{"orders"}}},
	{k: "Unsubscription Response", v: `{ "channel": "orders", "event": "unsubscribe", "symbols": ["all"] }`, signature: &SubscriptionPayload{Event: "unsubscribe", Channel: []string{"orders"}}},
	{k: "Auth", v: `{"data": { "success": true, "ts": 1645597033915 }, "channel": "auth"}`, signature: "auth"},
}

func TestAuthenticateFuturesAuthConn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reply string
		err   string
	}{
		{name: "accepted", reply: `{"data":{"success":true,"ts":1645597033915},"channel":"auth"}`},
		{name: "refused", reply: `{"data":{"success":false,"message":"Authentication failed!","ts":1646276295075},"channel":"auth"}`, err: "Authentication failed!"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex := newTestExchange(t)
				conn, _ := connectMockVenue(t, ex, connFuturesPrivate, func(*mockRequest) []string { return []string{tc.reply} })
				err := ex.authenticateFuturesAuthConn(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "abcde", Secret: "fghij"}), conn)
				if tc.err == "" {
					assert.NoError(t, err, "authenticateFuturesAuthConn should not error")
				} else {
					assert.ErrorContains(t, err, tc.err, "authenticateFuturesAuthConn should return the refusal")
				}
				assert.True(t, ex.requestsOn(conn).sendMtx.TryLock(), "authenticateFuturesAuthConn should release its connection's send lock")
			})
		})
	}
}

func TestWsFuturesPrivateHandleData(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")
	if mockTests {
		t.Skip(websocketMockTestsSkipped)
	}

	e.setAPICredential(apiCredentials)
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	require.True(t, e.Websocket.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints must return true")

	t.Cleanup(func() { assert.NoError(t, e.Shutdown(), "Shutdown should not error") })
	testexch.SetupWebsocket(t, e)
	conn, err := e.Websocket.GetConnection(connFuturesPrivate)
	require.NoError(t, err)
	require.NotNil(t, conn)

	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
	}()

	for _, data := range futuresPrivatePushDataMap {
		if request, ok := data.signature.(*SubscriptionPayload); ok {
			e.requestsOn(conn).expect(request)
		}
		buf, err := conn.MatchReturnResponses(t.Context(), data.signature, 1)
		require.NoError(t, err)

		wg.Go(func() {
			dtimer := time.NewTimer(time.Millisecond * 10)
			select {
			case <-buf:
				break
			case <-dtimer.C:
				t.Error("timeout waiting for websocket stream data with signature ", data.signature)
			}
		})
		err = e.wsFuturesHandleData(t.Context(), conn, []byte(data.v))
		assert.NoError(t, err)
	}
}

func TestGetAccountBalance(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	_, err := e.GetAccountBalance(generateContext(t))
	require.NoError(t, err)
}

func TestGetAccountBills(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1764930174763), time.UnixMilli(1765290174763)
	_, err := e.GetAccountBills(generateContext(t), endTime, startTime, 0, 0, "NEXT", "PNL")
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		startTime, endTime = endTime.Add(-time.Hour*24), time.Now()
	}
	result, err := e.GetAccountBills(generateContext(t), startTime, endTime, 1, 100, "NEXT", "PNL")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestPlaceFuturesOrder(t *testing.T) {
	t.Parallel()
	arg := &FuturesOrderRequest{
		ReduceOnly: true,
	}
	_, err := e.PlaceFuturesOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	arg.Symbol = futuresTradablePair
	_, err = e.PlaceFuturesOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.Side = "buy"
	arg.MarginMode = MarginMode(margin.Multi)
	_, err = e.PlaceFuturesOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.PositionSide = order.Long
	_, err = e.PlaceFuturesOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid)

	arg.OrderType = OrderType(order.LimitMaker)
	_, err = e.PlaceFuturesOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	_, err = e.PlaceFuturesOrder(t.Context(), &FuturesOrderRequest{
		ClientOrderID:           "939a9d51-8f32-443a-9fb8-ff0852010487",
		Symbol:                  futuresTradablePair,
		Side:                    "buy",
		MarginMode:              MarginMode(margin.Multi),
		PositionSide:            order.Long,
		OrderType:               OrderType(order.LimitMaker),
		Price:                   46050,
		Size:                    10,
		TimeInForce:             TimeInForce(order.GoodTillCancel),
		SelfTradePreventionMode: "EXPIRE_TAKER",
		ReduceOnly:              false,
	})
	require.NoError(t, err)
}

func TestPlaceMultipleOrders(t *testing.T) {
	t.Parallel()
	arg := FuturesOrderRequest{
		ReduceOnly: true,
	}
	_, err := e.PlaceFuturesMultipleOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrEmptyParams)

	_, err = e.PlaceFuturesMultipleOrders(t.Context(), []FuturesOrderRequest{arg})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	arg.Symbol = futuresTradablePair
	_, err = e.PlaceFuturesMultipleOrders(t.Context(), []FuturesOrderRequest{arg})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.Side = "buy"
	arg.MarginMode = MarginMode(margin.Multi)
	_, err = e.PlaceFuturesMultipleOrders(t.Context(), []FuturesOrderRequest{arg})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.PositionSide = order.Long
	_, err = e.PlaceFuturesMultipleOrders(t.Context(), []FuturesOrderRequest{arg})
	require.ErrorIs(t, err, order.ErrTypeIsInvalid)

	arg.OrderType = OrderType(order.LimitMaker)
	_, err = e.PlaceFuturesMultipleOrders(t.Context(), []FuturesOrderRequest{arg})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.PlaceFuturesMultipleOrders(t.Context(), []FuturesOrderRequest{
		{
			ClientOrderID:           "939a9d51",
			Symbol:                  futuresTradablePair,
			Side:                    "buy",
			MarginMode:              MarginMode(margin.Multi),
			PositionSide:            order.Long,
			OrderType:               OrderType(order.LimitMaker),
			Price:                   46050,
			Size:                    10,
			TimeInForce:             TimeInForce(order.GoodTillCancel),
			SelfTradePreventionMode: "EXPIRE_TAKER",
			ReduceOnly:              false,
		},
	})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelFuturesOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelFuturesOrder(t.Context(), &CancelOrderRequest{OrderID: "1234"})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	_, err = e.CancelFuturesOrder(t.Context(), &CancelOrderRequest{Symbol: futuresTradablePair})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	_, err = e.CancelFuturesOrder(generateContext(t), &CancelOrderRequest{Symbol: futuresTradablePair, OrderID: "12345"})
	require.NoError(t, err)
}

func TestCancelMultipleFuturesOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelMultipleFuturesOrders(t.Context(), &CancelFuturesOrdersRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)
	_, err = e.CancelMultipleFuturesOrders(t.Context(), &CancelFuturesOrdersRequest{Symbol: futuresTradablePair})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelMultipleFuturesOrders(generateContext(t), &CancelFuturesOrdersRequest{Symbol: futuresTradablePair, OrderIDs: []string{"331378951169769472", "331378951182352384", "331378951199129601"}})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelFuturesOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelFuturesOrders(t.Context(), currency.EMPTYPAIR, "BUY")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelFuturesOrders(generateContext(t), futuresTradablePair, "BUY")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCloseAtMarketPrice(t *testing.T) {
	t.Parallel()
	_, err := e.CloseAtMarketPrice(t.Context(), currency.EMPTYPAIR, "", "", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.CloseAtMarketPrice(t.Context(), futuresTradablePair, "", "", "")
	require.ErrorIs(t, err, margin.ErrInvalidMarginType)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	_, err = e.CloseAtMarketPrice(generateContext(t), futuresTradablePair, "CROSS", "", "")
	require.NoError(t, err)
}

func TestCloseAllPositionsAtMarketPrice(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CloseAllPositionsAtMarketPrice(generateContext(t))
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCurrentFuturesOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCurrentFuturesOrders(generateContext(t), futuresTradablePair, "SELL", "1234123", "NEXT", 331382472929705985, 0, 0)
	assert.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetCurrentFuturesOrders(generateContext(t), futuresTradablePair, "SELL", "client-given-order-id", "NEXT", 0, 331382472929705985, 100)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrderExecutionDetails(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1743615790295), time.UnixMilli(1743702190295)
	_, err := e.GetOrderExecutionDetails(generateContext(t), order.Sell, currency.EMPTYPAIR, "", "", "NEXT", endTime, startTime, 0, 100)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		startTime, endTime = time.Now().Add(-time.Hour*24), time.Now()
	}
	result, err := e.GetOrderExecutionDetails(generateContext(t), order.Buy, futuresTradablePair, "331381604734197760", "polo331381602863284224", "NEXT", startTime, endTime, 1, 100)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesOrderHistory(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1743615790295), time.UnixMilli(1743702190295)
	_, err := e.GetFuturesOrderHistory(generateContext(t), currency.EMPTYPAIR, order.UnknownSide, "LIMIT", "PARTIALLY_CANCELED", "", "", "PREV", endTime, startTime, 0, 100)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		startTime, endTime = time.Now().Add(-time.Hour*24), time.Now()
	}
	result, err := e.GetFuturesOrderHistory(generateContext(t), futuresTradablePair, order.Sell, "LIMIT", "PARTIALLY_CANCELED", "331381604734197760", "polo331381602863284224", "PREV", startTime, endTime, 1, 100)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesCurrentPosition(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFuturesCurrentPosition(generateContext(t), currency.EMPTYPAIR)
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetFuturesCurrentPosition(generateContext(t), futuresTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesPositionHistory(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1743615790295), time.UnixMilli(1743702190295)
	_, err := e.GetFuturesPositionHistory(generateContext(t), currency.EMPTYPAIR, "ISOLATED", "LONG", "NEXT", endTime, startTime, 0, 100)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		startTime, endTime = time.Now().Add(-time.Hour*24), time.Now()
	}
	result, err := e.GetFuturesPositionHistory(generateContext(t), futuresTradablePair, "ISOLATED", "LONG", "NEXT", startTime, endTime, 1, 100)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestAdjustMarginForIsolatedMarginTradingPositions(t *testing.T) {
	t.Parallel()
	_, err := e.AdjustMarginForIsolatedMarginTradingPositions(t.Context(), currency.EMPTYPAIR, "", "ADD", 123)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.AdjustMarginForIsolatedMarginTradingPositions(t.Context(), futuresTradablePair, "", "ADD", 0)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.AdjustMarginForIsolatedMarginTradingPositions(t.Context(), futuresTradablePair, "", "", 123)
	require.ErrorIs(t, err, errInvalidMarginAdjustType)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	_, err = e.AdjustMarginForIsolatedMarginTradingPositions(generateContext(t), futuresTradablePair, "", "ADD", 123)
	require.NoError(t, err)
}

func TestGetFuturesLeverage(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesLeverage(t.Context(), currency.EMPTYPAIR, "ISOLATED")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFuturesLeverage(generateContext(t), futuresTradablePair, "ISOLATED")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestSetFuturesLeverage(t *testing.T) {
	t.Parallel()
	_, err := e.SetFuturesLeverage(t.Context(), currency.EMPTYPAIR, "CROSS", "LONG", 10)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.SetFuturesLeverage(t.Context(), futuresTradablePair, "", "LONG", 10)
	require.ErrorIs(t, err, margin.ErrInvalidMarginType)
	_, err = e.SetFuturesLeverage(t.Context(), futuresTradablePair, "CROSS", "", 10)
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	_, err = e.SetFuturesLeverage(t.Context(), futuresTradablePair, "CROSS", "LONG", 0)
	require.ErrorIs(t, err, order.ErrSubmitLeverageNotSupported)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	_, err = e.SetFuturesLeverage(generateContext(t), futuresTradablePair, "CROSS", "LONG", 10)
	require.NoError(t, err)
}

func TestSwitchPositionMode(t *testing.T) {
	t.Parallel()
	err := e.SwitchPositionMode(t.Context(), "")
	require.ErrorIs(t, err, errInvalidPositionMode)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	err = e.SwitchPositionMode(generateContext(t), "HEDGE")
	require.NoError(t, err)
}

func TestGetPositionMode(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPositionMode(generateContext(t))
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetUserPositionRiskLimit(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserPositionRiskLimit(t.Context(), currency.EMPTYPAIR, "CROSS", "LONG")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetUserPositionRiskLimit(t.Context(), futuresTradablePair, "CROSS", "LONG")
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesOrderBook(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesOrderBook(t.Context(), currency.EMPTYPAIR, 100, 100)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesOrderBook(t.Context(), futuresTradablePair, 100, 10)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesKlineData(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesKlineData(t.Context(), currency.EMPTYPAIR, kline.FiveMin, time.Time{}, time.Time{}, 100)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	startTime, endTime := time.UnixMilli(1743615790295), time.UnixMilli(1743702190295)
	_, err = e.GetFuturesKlineData(t.Context(), futuresTradablePair, kline.FiveMin, endTime, startTime, 100)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	_, err = e.GetFuturesKlineData(t.Context(), futuresTradablePair, kline.HundredMilliseconds, startTime, endTime, 100)
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval)

	_, err = e.GetFuturesKlineData(t.Context(), futuresTradablePair, kline.HundredMilliseconds, endTime, startTime, 100)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		startTime, endTime = endTime.Add(-time.Hour*24), time.Now()
	}
	result, err := e.GetFuturesKlineData(t.Context(), futuresTradablePair, kline.FiveMin, startTime, endTime, 100)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesExecution(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesExecution(t.Context(), currency.EMPTYPAIR, 0)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesExecution(t.Context(), futuresTradablePair, 5)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetLiquidationOrder(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1764664401864), time.UnixMilli(1764668001864)
	_, err := e.GetLiquidationOrder(t.Context(), futuresTradablePair, "NEXT", endTime, startTime, 0, 0)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		startTime, endTime = time.Now().Add(-time.Hour), time.Now()
	}
	result, err := e.GetLiquidationOrder(t.Context(), futuresTradablePair, "NEXT", startTime, endTime, 1, 100)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesMarket(t *testing.T) {
	t.Parallel()
	result, err := e.GetFuturesMarket(t.Context(), futuresTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesIndexPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesIndexPrice(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesIndexPrice(t.Context(), futuresTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesIndexPrices(t *testing.T) {
	t.Parallel()
	result, err := e.GetFuturesIndexPrices(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetIndexPriceComponents(t *testing.T) {
	t.Parallel()
	_, err := e.GetIndexPriceComponents(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetIndexPriceComponents(t.Context(), futuresTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetInstrumentsIndexPriceComponents(t *testing.T) {
	t.Parallel()
	result, err := e.GetAllIndexPriceComponents(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetIndexPriceKlineData(t *testing.T) {
	t.Parallel()
	_, err := e.GetIndexPriceKlineData(t.Context(), currency.EMPTYPAIR, kline.FiveMin, time.Time{}, time.Time{}, 10)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	_, err = e.GetIndexPriceKlineData(t.Context(), futuresTradablePair, kline.HundredMilliseconds, time.Time{}, time.Time{}, 10)
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval)

	startTime, endTime := time.UnixMilli(1764930174763), time.UnixMilli(1765290174763)
	_, err = e.GetIndexPriceKlineData(t.Context(), futuresTradablePair, kline.FourHour, endTime, startTime, 10)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		startTime, endTime = endTime.Add(-time.Hour*24), time.Now()
	}
	result, err := e.GetIndexPriceKlineData(t.Context(), futuresTradablePair, kline.FourHour, startTime, endTime, 10)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetPremiumIndexKlineData(t *testing.T) {
	t.Parallel()
	_, err := e.GetPremiumIndexKlineData(t.Context(), currency.EMPTYPAIR, kline.FiveMin, time.Time{}, time.Time{}, 10)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	_, err = e.GetPremiumIndexKlineData(t.Context(), futuresTradablePair, kline.HundredMilliseconds, time.Time{}, time.Time{}, 10)
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval)

	startTime, endTime := time.UnixMilli(1764930174763), time.UnixMilli(1765290174763)
	_, err = e.GetPremiumIndexKlineData(t.Context(), futuresTradablePair, kline.FourHour, endTime, startTime, 10)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		startTime, endTime = endTime.Add(-time.Hour*24), time.Now()
	}
	result, err := e.GetPremiumIndexKlineData(t.Context(), futuresTradablePair, kline.FourHour, startTime, endTime, 10)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesMarkPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesMarkPrice(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesMarkPrice(t.Context(), futuresTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesMarkPrices(t *testing.T) {
	t.Parallel()
	result, err := e.GetFuturesMarkPrices(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetMarkPriceKlineData(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarkPriceKlineData(t.Context(), currency.EMPTYPAIR, kline.FiveMin, time.Time{}, time.Time{}, 10)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	_, err = e.GetMarkPriceKlineData(t.Context(), futuresTradablePair, kline.HundredMilliseconds, time.Time{}, time.Time{}, 10)
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval)

	startTime, endTime := time.UnixMilli(1764930174763), time.UnixMilli(1765290174763)
	_, err = e.GetMarkPriceKlineData(t.Context(), futuresTradablePair, kline.FourHour, endTime, startTime, 10)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		startTime, endTime = endTime.Add(-time.Hour*24), time.Now()
	}
	result, err := e.GetMarkPriceKlineData(t.Context(), futuresTradablePair, kline.FourHour, startTime, endTime, 10)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesAllProducts(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesAllProducts(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err)

	result, err := e.GetFuturesAllProducts(t.Context(), futuresTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesProduct(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesProduct(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesProduct(t.Context(), futuresTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesCurrentFundingRate(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesCurrentFundingRate(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesCurrentFundingRate(t.Context(), futuresTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesHistoricalFundingRates(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesHistoricalFundingRates(t.Context(), currency.EMPTYPAIR, time.Time{}, time.Time{}, 100)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	startTime, endTime := time.UnixMilli(1743615790295), time.UnixMilli(1743702190295)
	_, err = e.GetFuturesHistoricalFundingRates(t.Context(), futuresTradablePair, endTime, startTime, 100)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	if !mockTests {
		startTime, endTime = endTime.Add(-time.Hour*24), time.Now()
	}
	result, err := e.GetFuturesHistoricalFundingRates(t.Context(), futuresTradablePair, startTime, endTime, 100)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetContractOpenInterest(t *testing.T) {
	t.Parallel()
	_, err := e.GetContractOpenInterest(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetContractOpenInterest(t.Context(), futuresTradablePair)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetInsuranceFund(t *testing.T) {
	t.Parallel()
	result, err := e.GetInsuranceFund(t.Context())
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetFuturesRiskLimit(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesRiskLimit(t.Context(), currency.EMPTYPAIR, "", 1)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetFuturesRiskLimit(t.Context(), futuresTradablePair, "", 0)
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetFuturesRiskLimit(t.Context(), futuresTradablePair, "CROSS", 1)
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetContractLimitPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetContractLimitPrice(t.Context(), []currency.Pair{currency.EMPTYPAIR})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetContractLimitPrice(t.Context(), []currency.Pair{currency.NewPairWithDelimiter("DOT", "USDT_PERP", "_"), currency.EMPTYPAIR, futuresTradablePair})
	assert.NoError(t, err)
	assert.NotNil(t, result)
}

func TestIntervalString(t *testing.T) {
	t.Parallel()
	params := map[kline.Interval]struct {
		IntervalString string
		Error          error
	}{
		kline.OneMin:     {IntervalString: "MINUTE_1"},
		kline.FiveMin:    {IntervalString: "MINUTE_5"},
		kline.TenMin:     {IntervalString: "MINUTE_10"},
		kline.FifteenMin: {IntervalString: "MINUTE_15"},
		kline.ThirtyMin:  {IntervalString: "MINUTE_30"},
		kline.OneHour:    {IntervalString: "HOUR_1"},
		kline.TwoHour:    {IntervalString: "HOUR_2"},
		kline.FourHour:   {IntervalString: "HOUR_4"},
		kline.SixHour:    {IntervalString: "HOUR_6"},
		kline.EightHour:  {IntervalString: "HOUR_8"},
		kline.TwelveHour: {IntervalString: "HOUR_12"},
		kline.OneDay:     {IntervalString: "DAY_1"},
		kline.ThreeDay:   {IntervalString: "DAY_3"},
		kline.OneWeek:    {IntervalString: "WEEK_1"},
		kline.OneMonth:   {IntervalString: "MONTH_1"},
		kline.TwoWeek:    {Error: kline.ErrUnsupportedInterval},
	}
	for key, val := range params {
		s, err := intervalToString(key)
		require.Equal(t, val.IntervalString, s)
		require.ErrorIs(t, err, val.Error, err)
	}
}

func TestOrderStateString(t *testing.T) {
	t.Parallel()
	orderStatusToStringMap := map[string]order.Status{
		"NEW":                order.New,
		"FAILED":             order.Rejected,
		"FILLED":             order.Filled,
		"CANCELED":           order.Cancelled,
		"PENDING_Cancel":     order.PendingCancel,
		"abcd":               order.UnknownStatus,
		"PARTIALLY_FILLED":   order.PartiallyFilled,
		"PARTIALLY_CANCELED": order.PartiallyCancelled,
	}
	for k, v := range orderStatusToStringMap {
		result := orderStateFromString(k)
		assert.Equal(t, v, result)
	}
}

func generateContext(tb testing.TB) context.Context {
	tb.Helper()
	if mockTests {
		return accounts.DeployCredentialsToContext(tb.Context(), &accounts.Credentials{
			Key:    "abcde",
			Secret: "fghij",
		})
	}
	return tb.Context()
}

func TestUnmarshalToFuturesCandle(t *testing.T) {
	t.Parallel()
	data := []byte(`[ [ "58651", "58651", "58651", "58651", "0", "0", "0", "1719975420000", "1719975479999" ], [ "58651", "58651", "58651", "58651", "0", "0", "0", "1719975480000", "1719975539999" ]]`)
	var resp []FuturesCandle
	err := json.Unmarshal(data, &resp)
	require.NoError(t, err)
	require.Len(t, resp, 2)
	assert.Equal(t, 58651.0, resp[0].LowestPrice.Float64())
	assert.Equal(t, 58651.0, resp[0].HighestPrice.Float64())
	assert.Equal(t, 58651.0, resp[0].OpeningPrice.Float64())
	assert.Equal(t, 58651.0, resp[0].ClosingPrice.Float64())
	assert.Equal(t, 0.0, resp[0].QuoteAmount.Float64())
	assert.Equal(t, 0.0, resp[0].BaseAmount.Float64())
	assert.Equal(t, 0.0, resp[0].Trades.Float64())
	assert.Equal(t, time.UnixMilli(1719975420000), resp[0].StartTime.Time())
	assert.Equal(t, time.UnixMilli(1719975479999), resp[0].EndTime.Time())
}

func TestHandleFuturesSubscriptions(t *testing.T) {
	t.Parallel()
	enabledPairs, err := e.GetEnabledPairs(asset.Futures)
	require.NoError(t, err)

	subscs, err := subscription.List{
		{
			Asset:   asset.Futures,
			Channel: subscription.TickerChannel,
			Pairs:   enabledPairs,
		},
		{
			Asset:   asset.Futures,
			Channel: subscription.OrderbookChannel,
			Pairs:   enabledPairs,
		},
	}.ExpandTemplates(e)
	require.NoError(t, err)

	payloads := []*SubscriptionPayload{
		{Event: "subscribe", Channel: []string{"tickers"}, Symbols: enabledPairs.Strings()},
		{Event: "subscribe", Channel: []string{"book_lv2"}, Symbols: enabledPairs.Strings()},
	}
	for i, s := range subscs {
		result, err := e.handleSubscription("subscribe", s)
		require.NoError(t, err)
		require.Equal(t, payloads[i], result)
	}
}

func TestWebsocketSubmitOrders(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketSubmitOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrFunctionNotSupported)
}

func TestWebsocketModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketModifyOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrFunctionNotSupported)
}

func TestOrderbookLevelFromSlice(t *testing.T) {
	t.Parallel()
	var obData []types.Number
	data := []byte(`["88350.22","0.019937","88376.19","0.000203","88376.58","0.000696"]`)
	err := json.Unmarshal(data, &obData)
	require.NoError(t, err)

	target := []orderbook.Level{{Price: 88350.22, Amount: 0.019937}, {Price: 88376.19, Amount: 0.000203}, {Price: 88376.58, Amount: 0.000696}}
	obLevels := orderbookLevelFromSlice(obData)
	require.Len(t, obLevels, len(target))
	for x := range obLevels {
		require.Equal(t, target[x].Price, obLevels[x].Price)
		require.Equal(t, target[x].Amount, obLevels[x].Amount)
	}
}

var channelIntervals = []*struct {
	input    string
	channel  string
	interval kline.Interval
	err      error
}{
	{input: "mark_candles", channel: "mark_candles", err: kline.ErrInvalidInterval},
	{input: "mark_candles_hour_1", channel: "mark_candles", interval: kline.OneHour},
	{input: "mark_price_candles_minute_1", channel: "mark_price_candles", interval: kline.OneMin},
	{input: "mark_candles_minute_30", channel: "mark_candles", interval: kline.ThirtyMin},
	{input: "index_candles_hour_4", channel: "index_candles", interval: kline.FourHour},
	{input: "candles_minute_30", channel: "candles", interval: kline.ThirtyMin},
	{input: "candles_minute_15", channel: "candles", interval: kline.FifteenMin},
	{input: "candles_minute_10", channel: "candles", interval: kline.TenMin},
	{input: "candles_minute_5", channel: "candles", interval: kline.FiveMin},
	{input: "mark_candles_day_3", channel: "mark_candles", interval: kline.ThreeDay},
	{input: "mark_candles_week_1", channel: "mark_candles", interval: kline.OneWeek},
	{input: "mark_candles_hour_abc", channel: "mark_candles", interval: kline.Interval(0), err: kline.ErrUnsupportedInterval},
}

func TestChannelToIntervalSplit(t *testing.T) {
	t.Parallel()
	for _, chd := range channelIntervals {
		t.Run(chd.input, func(t *testing.T) {
			t.Parallel()
			c, i, err := channelToIntervalSplit(chd.input)
			require.ErrorIs(t, err, chd.err)
			require.Equal(t, chd.channel, c)
			assert.Equal(t, chd.interval, i)
		})
	}
}

func TestStatusResponseError(t *testing.T) {
	t.Parallel()
	var p *OrderIDResponse
	require.NoError(t, json.Unmarshal([]byte(`{"id": "4"}`), &p))
	require.NoError(t, json.Unmarshal([]byte(`{"id": "4","code":200}`), &p))
	require.NoError(t, p.Error())
	require.NoError(t, json.Unmarshal([]byte(`{"id": "4","code":400,"message":"this works"}`), &p))
	err, ok := any(p).(interface{ Error() error })
	require.True(t, ok)
	require.ErrorContains(t, err.Error(), "this works")
}

func TestConnect(t *testing.T) {
	t.Parallel()
	if mockTests {
		t.Skip(websocketMockTestsSkipped)
	}
	require.NoError(t, e.Websocket.Connect(t.Context()))
	assert.True(t, e.Websocket.IsConnected(), "websocket should be connected")
}

func TestWebsocketSliceErrorCheck(t *testing.T) {
	t.Parallel()
	results := []struct {
		in       string
		hasError bool
		sliceLen int
	}{
		{in: `{"data":[{ "orderId": 205343650954092544, "clientOrderId": "", "message": "", "code": 200 }]}`, sliceLen: 1},
		{in: `{ "id": "123457", "data": [{ "orderId": 0, "clientOrderId": null, "message": "Currency trade disabled", "code": 21352 }] }`, hasError: true, sliceLen: 1},
		{in: `{ "id": "123457", "data": [{ "orderId": 205343650954092544, "clientOrderId": "", "message": "", "code": 200 }, { "orderId": 0, "clientOrderId": null, "message": "Currency trade disabled", "code": 21352 }] }`, hasError: true, sliceLen: 2},
	}

	response := []*WsCancelOrderResponse{}
	for _, elem := range results {
		require.NoError(t, json.Unmarshal([]byte(elem.in), &WebsocketResponse{Data: &response}))
		assert.NotNil(t, response)
		assert.Len(t, response, elem.sliceLen)
		if elem.hasError {
			assert.Error(t, checkForErrorInSliceResponse(response))
		} else {
			assert.NoError(t, checkForErrorInSliceResponse(response))
		}
	}
}

func TestSendBatchValidatedAuthenticatedHTTPRequest(t *testing.T) {
	t.Parallel()
	result, err := e.SendBatchValidatedAuthenticatedHTTPRequest[*OrderIDResponse](t.Context(), exchange.RestSpot, sBatchOrderEPL, http.MethodGet, "path", nil, nil)
	require.Error(t, err)
	assert.IsType(t, []*OrderIDResponse{}, result)
}

func TestV3ResponseWrapperUnmarshal(t *testing.T) {
	t.Parallel()
	validResponse := []byte(`{ "code": 200, "data": [ { "amt": "103.86838", "cT": 1734354688285, "id": 105091009, "px": "103868.38", "qty": "1", "side": "sell" }, { "amt": "103.88358", "cT": 1734354660249, "id": 105091008, "px": "103883.58", "qty": "1", "side": "buy" }], "msg": "Success" }`)
	var data []FuturesExecutionInfo
	in := &V3ResponseWrapper{
		Data: &data,
	}
	err := json.Unmarshal(validResponse, &in)
	require.NoError(t, err)
	assert.NoError(t, in.Error())
	assert.Len(t, data, 2)

	errorResponse := []byte(`{"code":24101,"msg":"Invalid symbol!","data":""}`)
	err = json.Unmarshal(errorResponse, &in)
	require.NoError(t, err)
	assert.Error(t, in.Error())

	in = &V3ResponseWrapper{}
	validWithNoPayloadResponse := []byte(`{ "code":200, "data":{ }, "msg":"Success" }`)
	err = json.Unmarshal(validWithNoPayloadResponse, &in)
	require.NoError(t, err)
	assert.NoError(t, in.Error())

	in = &V3ResponseWrapper{}
	validWithNoPayloadResponse = []byte(`{"code":200,"msg":"it's Ok"}`)
	err = json.Unmarshal(validWithNoPayloadResponse, &in)
	require.NoError(t, err)
	assert.ErrorIs(t, in.Error(), common.ErrNoResponse)
}

func TestMarshalMarginMode(t *testing.T) {
	t.Parallel()
	marginModes := []MarginMode{MarginMode(margin.Multi), MarginMode(margin.Isolated), MarginMode(margin.Unset)}
	data, err := json.Marshal(marginModes)
	require.NoError(t, err)
	assert.Equal(t, []byte(`["CROSS","ISOLATED",""]`), data)

	type sample struct {
		Mode MarginMode `json:"mgnMode,omitempty"`
	}
	inputs := []struct {
		in   sample
		data any
		err  error
	}{
		{in: sample{}, data: []byte(`{}`)},
		{in: sample{Mode: MarginMode(margin.Unset)}, data: []byte(`{}`)},
		{in: sample{Mode: MarginMode(margin.Multi)}, data: []byte(`{"mgnMode":"CROSS"}`)},
		{in: sample{Mode: MarginMode(8)}, data: []byte(nil), err: margin.ErrMarginTypeUnsupported},
	}
	for _, input := range inputs {
		data, err = json.Marshal(&input.in)
		require.ErrorIs(t, err, input.err)
		assert.Equal(t, input.data, data)
	}
}

func TestMarshalOrderType(t *testing.T) {
	t.Parallel()
	orderTypes := []OrderType{OrderType(order.Market), OrderType(order.Limit), OrderType(order.LimitMaker), OrderType(order.Stop), OrderType(order.StopLimit), OrderType(order.TrailingStop), OrderType(order.TrailingStopLimit), OrderType(order.AnyType), OrderType(order.UnknownType)}
	data, err := json.Marshal(orderTypes)
	require.NoError(t, err)
	assert.Equal(t, []byte(`["MARKET","LIMIT","LIMIT_MAKER","STOP","STOP_LIMIT","TRAILING_STOP","TRAILING_STOP_LIMIT","",""]`), data)

	type sample struct {
		Type OrderType `json:"type,omitempty"`
	}
	inputs := []struct {
		in   sample
		data any
		err  error
	}{
		{in: sample{}, data: []byte(`{}`)},
		{in: sample{Type: OrderType(order.LimitMaker)}, data: []byte(`{"type":"LIMIT_MAKER"}`)},
		{in: sample{Type: OrderType(order.UnknownType)}, data: []byte(`{}`)},
		{in: sample{Type: OrderType(12345)}, data: []byte(nil), err: order.ErrUnsupportedOrderType},
	}
	for _, input := range inputs {
		data, err = json.Marshal(&input.in)
		require.ErrorIs(t, err, input.err)
		assert.Equal(t, input.data, data)
	}
}

func TestMarshalTimeInForce(t *testing.T) {
	timeInForceValues := []TimeInForce{TimeInForce(order.GoodTillCancel), TimeInForce(order.FillOrKill), TimeInForce(order.ImmediateOrCancel), TimeInForce(order.UnknownTIF)}
	data, err := json.Marshal(timeInForceValues)
	require.NoError(t, err)
	assert.Equal(t, []byte(`["GTC","FOK","IOC",""]`), data)

	type sample struct {
		TIF TimeInForce `json:"tif,omitempty"`
	}
	inputs := []struct {
		in   sample
		data any
		err  error
	}{
		{in: sample{}, data: []byte(`{}`)},
		{in: sample{TIF: TimeInForce(order.FillOrKill)}, data: []byte(`{"tif":"FOK"}`)},
		{in: sample{TIF: TimeInForce(order.UnknownTIF)}, data: []byte(`{}`)},
		{in: sample{TIF: TimeInForce(1)}, data: []byte(nil), err: order.ErrInvalidTimeInForce},
	}
	for _, input := range inputs {
		data, err = json.Marshal(&input.in)
		require.ErrorIs(t, err, input.err)
		assert.Equal(t, input.data, data)
	}
}

func TestUnmarshalStatusResponse(t *testing.T) {
	t.Parallel()
	var resp statusResponse
	err := json.Unmarshal([]byte(`{"code":0 , "message": "congrats!"}`), &resp)
	require.NoError(t, err)
	assert.NoError(t, resp.Error())

	err = json.Unmarshal([]byte(`{"code":4000 , "message": "something gone wrong"}`), &resp)
	require.NoError(t, err)
	assert.ErrorContains(t, resp.Error(), `error code: 4000; message: something gone wrong`)

	var sample *struct {
		*statusResponse
		Name string `json:"name"`
	}
	err = json.Unmarshal([]byte(`{"name": "thrasher"}`), &sample)
	require.NoError(t, err)
	assert.NotNil(t, sample)
	assert.ErrorIs(t, sample.Error(), common.ErrNoResponse)
}

func TestUnmarshalFuturesOrderIDResponse(t *testing.T) {
	t.Parallel()
	var resp FuturesOrderIDResponse
	err := json.Unmarshal([]byte(`{"code":0 , "msg": "congrats!"}`), &resp)
	require.NoError(t, err)
	assert.NoError(t, resp.Error())

	err = json.Unmarshal([]byte(`{"code":4000 , "msg": "something gone wrong"}`), &resp)
	require.NoError(t, err)
	assert.ErrorContains(t, resp.Error(), `error code: 4000; message: something gone wrong`)

	var sample *FuturesOrderIDResponse
	assert.ErrorIs(t, sample.Error(), common.ErrNoResponse)

	err = json.Unmarshal([]byte(`{"ordId": "1234567890"}`), &sample)
	require.NoError(t, err)
	assert.NotNil(t, sample)
	assert.NoError(t, sample.Error())
}

// TestFuturesTicker pins what a futures response contributes. qty counts contracts, so recording it
// as a base volume overstates BTC_USDT_PERP a thousandfold against its 0.001 BTC contract, and the
// response carries no size to convert it with
func TestFuturesTicker(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	e.Name = "Poloniex"
	// figures from GET /v3/market/tickers
	got := e.futuresTicker(&FuturesTickerDetails{
		ContractAmount: 77706,
		QuoteAmount:    6100138.7169,
		ClosingPrice:   78850.77,
		MarkPrice:      78849.1,
	})
	assert.Zero(t, got.BaseVolume, "a contract count is not a base volume, so none should be recorded")
	assert.Equal(t, 6100138.7169, got.QuoteVolume, "amt should be recorded as the quote volume")
	assert.Equal(t, 78850.77, got.Last, "the closing price should be recorded as the last price")
	assert.Equal(t, asset.Futures, got.AssetType, "the asset type should be set")

	// the bulk response carries only cT, the single pair one only ts, so neither may be dropped
	byCloseTime := e.futuresTicker(&FuturesTickerDetails{EndTime: types.Time(time.UnixMilli(1788926189000))})
	assert.Equal(t, int64(1788926189000), byCloseTime.LastUpdated.UnixMilli(), "the close time should be used when no ts is served")
	byTimestamp := e.futuresTicker(&FuturesTickerDetails{Timestamp: types.Time(time.UnixMilli(1788926190000))})
	assert.Equal(t, int64(1788926190000), byTimestamp.LastUpdated.UnixMilli(), "ts should be preferred when it is served")
	// The websocket serves both, so which one wins has to be pinned with both set
	byBoth := e.futuresTicker(&FuturesTickerDetails{
		Timestamp: types.Time(time.UnixMilli(1788926190000)),
		EndTime:   types.Time(time.UnixMilli(1788926189000)),
	})
	assert.Equal(t, int64(1788926190000), byBoth.LastUpdated.UnixMilli(), "ts should win over the close time when both are served")
}

// TestWsProcessTickers covers both websocket ticker handlers, which no test reached: the spot one
// builds its own ticker.Price and the futures one delegates to futuresTicker, so a mapping wrong in
// either is invisible to the helper tests
func TestWsProcessTickers(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")

	// Trimmed from the spot ticker channel
	spot := &SubscriptionResponse{Data: []byte(`[{"symbol":"BTC_USDT","open":"78000","close":"78616.33","high":"79000","low":"78000","quantity":"6454.56","amount":"507434304","markPrice":"78616","ts":1788926190000}]`)}
	require.NoError(t, ex.processTicker(t.Context(), spot), "processTicker must not error")

	select {
	case msg := <-ex.Websocket.DataHandler.C:
		got, ok := msg.Data.([]ticker.Price)
		require.True(t, ok, "the spot handler must send ticker prices")
		require.Len(t, got, 1, "the spot handler must send the one ticker")
		assert.Equal(t, 78616.33, got[0].Last, "the close should be recorded as the last price")
		assert.Equal(t, 6454.56, got[0].BaseVolume, "quantity should be recorded as the base volume")
		assert.Equal(t, 507434304.0, got[0].QuoteVolume, "amount should be recorded as the quote volume")
	default:
		require.Fail(t, "no spot tickers sent", "processTicker must send ticker prices")
	}

	// Trimmed from the futures ticker channel, where qty counts contracts
	perp := []byte(`[{"s":"BTC_USDT_PERP","o":"78318.68","c":"78850.77","h":"79700","l":"77626.67","qty":"77706","amt":"6100138.7169","mPx":"78849.1","ts":1788926190000}]`)
	require.NoError(t, ex.processFuturesTickers(t.Context(), perp), "processFuturesTickers must not error")

	select {
	case msg := <-ex.Websocket.DataHandler.C:
		got, ok := msg.Data.([]ticker.Price)
		require.True(t, ok, "the futures handler must send ticker prices")
		require.Len(t, got, 1, "the futures handler must send the one ticker")
		assert.Equal(t, 78850.77, got[0].Last, "the closing price should be recorded as the last price")
		assert.Zero(t, got[0].BaseVolume, "a contract count is not a base volume, so none should be recorded")
		assert.Equal(t, 6100138.7169, got[0].QuoteVolume, "amt should be recorded as the quote volume")
	default:
		require.Fail(t, "no futures tickers sent", "processFuturesTickers must send ticker prices")
	}
	require.NoError(t, ex.processTicker(t.Context(), &SubscriptionResponse{Data: []byte(`[]`)}), "processTicker must not error for empty data")
	require.NoError(t, ex.processFuturesTickers(t.Context(), []byte(`[]`)), "processFuturesTickers must not error for empty data")
	assert.Empty(t, ex.Websocket.DataHandler.C, "ticker handlers should not relay an empty batch")
}

// TestUpdateTickersReachesTheStore covers the wiring into the store, which the spotTicker and
// futuresTicker tests do not reach
func TestUpdateTickersReachesTheStore(t *testing.T) {
	t.Parallel()

	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body string
		switch {
		case strings.HasSuffix(r.URL.Path, "/markets/ticker24h"):
			// Trimmed from GET /markets/ticker24h
			body = `[{"symbol":"BTC_USDT","close":"78616.33","high":"79000","low":"78000","bid":"78615","bidQuantity":"1.5","ask":"78617","askQuantity":"2.5","quantity":"6454.56","amount":"507434304","markPrice":"78616","ts":1788926190000}]`
		case strings.HasSuffix(r.URL.Path, "market/tickers"):
			// Trimmed from GET /v3/market/tickers
			body = `{"code":200,"data":[{"s":"BTC_USDT_PERP","c":"78850.77","qty":"77706","amt":"6100138.7169","mPx":"78849.1","ts":1788926190000}]}`
		default:
			assert.Failf(t, "unexpected request path", "no request should reach %s", r.URL.Path)
		}
		_, err := fmt.Fprint(w, body)
		assert.NoError(t, err, "writing the ticker response should not error")
	}))

	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")

	require.NoError(t, ex.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must not error for spot")
	spot, err := ticker.GetTicker(ex.Name, currency.NewPairWithDelimiter("BTC", "USDT", "_"), asset.Spot)
	require.NoError(t, err, "GetTicker must not error for spot")
	assert.Equal(t, 78616.33, spot.Last, "the close should reach the store as the last price")
	assert.Equal(t, 1.5, spot.BidSize, "the bid quantity should reach the store as the bid size")
	assert.Equal(t, 6454.56, spot.BaseVolume, "quantity should reach the store as the base volume")
	assert.Equal(t, 507434304.0, spot.QuoteVolume, "amount should reach the store as the quote volume")

	require.NoError(t, ex.UpdateTickers(t.Context(), asset.Futures), "UpdateTickers must not error for futures")
	perp, err := ticker.GetTicker(ex.Name, currency.NewPairWithDelimiter("BTC", "USDT_PERP", "_"), asset.Futures)
	require.NoError(t, err, "GetTicker must not error for futures")
	assert.Equal(t, 78850.77, perp.Last, "the closing price should reach the store as the last price")
	assert.Zero(t, perp.BaseVolume, "a contract count is not a base volume, so none should reach the store")
	assert.Equal(t, 6100138.7169, perp.QuoteVolume, "amt should reach the store as the quote volume")
}

// TestUpdateTickerStoresTheRequestedPair covers a pair split differently from the response's symbol.
// The store keys base and quote separately, so storing under the response's split made a
// successful fetch report no ticker found
func TestUpdateTickerStoresTheRequestedPair(t *testing.T) {
	t.Parallel()

	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Trimmed from GET /v3/market/tickers?symbol=BTC_USDT_PERP
		assert.Equal(t, "BTC_USDT_PERP", r.URL.Query().Get("symbol"), "the requested pair should reach the exchange formatted")
		_, err := fmt.Fprint(w, `{"code":200,"data":[{"s":"BTC_USDT_PERP","c":"78850.77","qty":"77706","amt":"6100138.7169","mPx":"78849.1","ts":1788926190000}]}`)
		assert.NoError(t, err, "writing the ticker response should not error")
	}))

	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")

	pair := currency.NewPairWithDelimiter("BTC_USDT", "PERP", "_")
	got, err := ex.UpdateTicker(t.Context(), pair, asset.Futures)
	require.NoError(t, err, "UpdateTicker must not error")
	assert.True(t, got.Pair.Equal(pair), "the ticker should be stored under the requested pair")
	assert.Equal(t, 78850.77, got.Last, "the closing price should be recorded as the last price")
}

// TestSpotTicker pins the single pair and bulk spot paths sharing one field set, the store
// overwriting a pair wholesale
func TestSpotTicker(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	e.Name = "Poloniex"
	got := e.spotTicker(&TickerData{
		Close:       78616.33,
		High:        79000,
		Low:         78000,
		Bid:         78615,
		BidQuantity: 1.5,
		Ask:         78617,
		AskQuantity: 2.5,
		BaseAmount:  6454.56,
		QuoteAmount: 507434304,
		MarkPrice:   78616,
	})
	assert.Equal(t, 78616.33, got.Last, "the close should be recorded as the last price")
	assert.Equal(t, 6454.56, got.BaseVolume, "quantity should be recorded as the base volume")
	assert.Equal(t, 507434304.0, got.QuoteVolume, "amount should be recorded as the quote volume")
	assert.Equal(t, 1.5, got.BidSize, "the bid size should be recorded")
}
