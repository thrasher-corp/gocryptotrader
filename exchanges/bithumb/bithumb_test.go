package bithumb

import (
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/portfolio/banking"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// Please supply your own keys here for due diligence testing
const canManipulateRealOrders = false

var apiCredentials = &accounts.Credentials{
	Key:    "",
	Secret: "",
}

var testPair = currency.NewPairWithDelimiter("BTC", "KRW", "_")

var e *Exchange

func TestMain(m *testing.M) {
	e = new(Exchange)
	if err := testexch.Setup(e); err != nil {
		log.Fatalf("Bithumb Setup error: %s", err)
	}

	if apiCredentials.Key != "" && apiCredentials.Secret != "" {
		e.API.AuthenticatedSupport = true
		e.API.AuthenticatedWebsocketSupport = true
		e.SetCredentials(apiCredentials)
	}

	os.Exit(m.Run())
}

func TestGetTradablePairs(t *testing.T) {
	t.Parallel()
	_, err := e.GetTradablePairs(t.Context())
	require.NoError(t, err, "GetTradablePairs must not error")
}

func TestGetTicker(t *testing.T) {
	t.Parallel()
	tick, err := e.GetTicker(t.Context(), testPair.Base.String())
	require.NoError(t, err, "GetTicker must not error")
	assert.Positive(t, tick.OpeningPrice, "OpeningPrice should be positive")
	assert.Positive(t, tick.ClosingPrice, "ClosingPrice should be positive")
	assert.Positive(t, tick.MinPrice, "MinPrice should be positive")
	assert.Positive(t, tick.MaxPrice, "MaxPrice should be positive")
	assert.Positive(t, tick.UnitsTraded, "UnitsTraded should be positive")
	assert.Positive(t, tick.AccumulatedTradeValue, "AccumulatedTradeValue should be positive")
	assert.Positive(t, tick.PreviousClosingPrice, "PreviousClosingPrice should be positive")
	assert.Positive(t, tick.UnitsTraded24Hour, "UnitsTraded24Hour should be positive")
	assert.Positive(t, tick.AccumulatedTradeValue24Hour, "AccumulatedTradeValue24Hour should be positive")
	assert.NotEmpty(t, tick.Fluctuate24Hour, "Fluctuate24Hour should not be empty")
	assert.NotEmpty(t, tick.FluctuateRate24Hour, "FluctuateRate24Hour should not be empty")
	assert.Positive(t, tick.Date, "Date should be positive")
}

func TestGetAllTickers(t *testing.T) {
	t.Parallel()
	tick, err := e.GetAllTickers(t.Context())
	require.NoError(t, err, "GetAllTickers must not error")
	assert.NotEmpty(t, tick, "tick should not be empty")
}

func TestGetOrderBook(t *testing.T) {
	t.Parallel()
	ob, err := e.GetOrderBook(t.Context(), testPair.Base.String())
	require.NoError(t, err, "GetOrderBook must not error")
	assert.NotEmpty(t, ob.Status, "Status should not be empty")
	assert.NotEmpty(t, ob.Data.Timestamp, "Timestamp should not be empty")
	assert.NotEmpty(t, ob.Data.OrderCurrency, "OrderCurrency should not be empty")
	assert.NotEmpty(t, ob.Data.PaymentCurrency, "PaymentCurrency should not be empty")
}

func TestOrderbookLevelsFilterZeroQuantities(t *testing.T) {
	t.Parallel()
	bids := OrderbookLevels{
		{Price: 99, Quantity: 0},
		{Price: 98, Quantity: 2},
	}
	asks := OrderbookLevels{
		{Price: 100, Quantity: 0},
		{Price: 101, Quantity: 1},
	}
	bids.FilterZeroQuantities()
	asks.FilterZeroQuantities()
	assert.Len(t, asks, 1, "Asks should have 1 item")
	assert.Len(t, bids, 1, "Bids should have 1 item")
}

func TestGetTransactionHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetTransactionHistory(t.Context(), testPair.Base.String())
	require.NoError(t, err, "GetTransactionHistory must not error")
}

func TestGetAccountInformation(t *testing.T) {
	t.Parallel()

	// Offline test
	_, err := e.GetAccountInformation(t.Context(), "", "")
	assert.Error(t, err, "expected error when no order currency is specified")

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err = e.GetAccountInformation(t.Context(), testPair.Base.String(), testPair.Quote.String())
	assert.NoError(t, err, "GetAccountInformation should not error")
}

func TestGetAccountBalance(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetAccountBalance(t.Context(), testPair.Base.String())
	require.NoError(t, err, "GetAccountBalance must not error")
}

func TestGetAccountBalanceTags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		data string
		exp  FullBalance
		err  error
	}{
		{
			name: "each balance kind",
			data: `{"available_btc":"1","in_use_btc":"0.5","total_btc":"1.5","total_krw":"1000","misu_btc":"0.25","xcoin_last_btc":"123"}`,
			exp: FullBalance{
				InUse:     map[string]float64{"btc": 0.5},
				Misu:      map[string]float64{"btc": 0.25},
				Total:     map[string]float64{"btc": 1.5, "krw": 1000},
				Xcoin:     map[string]float64{"btc": 123},
				Available: map[string]float64{"btc": 1},
			},
		},
		{name: "no currency", data: `{"total":"1"}`, err: errUnhandledBalanceTag},
		{name: "unknown kind", data: `{"frozen_btc":"1"}`, err: errUnhandledBalanceTag},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, privateAccBalance, r.URL.Path, "request path should be the balance endpoint")
				_, err := fmt.Fprintf(w, `{"status":"0000","data":%s}`, tc.data)
				assert.NoError(t, err, "writing the balance response should not error")
			}))
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.API.AuthenticatedSupport = true
			ex.SetCredentials(&accounts.Credentials{Key: "key", Secret: "secret"})
			require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
			require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")

			got, err := ex.GetAccountBalance(t.Context(), "")
			require.ErrorIs(t, err, tc.err, "GetAccountBalance must return the expected error")
			if tc.err == nil {
				assert.Equal(t, tc.exp, got, "GetAccountBalance should file each tag under its balance kind and currency")
			}
		})
	}
}

func TestGetWalletAddress(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	a, err := e.GetWalletAddress(t.Context(), testPair.Base)
	require.NoError(t, err, "GetWalletAddress must not error")
	assert.NotEmpty(t, a.Data.Currency, "Currency should not be empty")
	assert.NotEmpty(t, a.Data.Tag, "Tag should not be empty")
	assert.NotEmpty(t, a.Data.WalletAddress, "WalletAddress should not be empty")
}

func TestGetLastTransaction(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetLastTransaction(t.Context())
	require.NoError(t, err, "GetLastTransaction must not error")
}

func TestGetOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetOrders(t.Context(), "1337", order.Bid.Lower(), 100, time.Time{}, testPair.Base, testPair.Quote)
	require.NoError(t, err, "GetOrders must not error")
}

func TestGetUserTransactions(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetUserTransactions(t.Context(), 0, 0, 0, currency.EMPTYCODE, currency.EMPTYCODE)
	require.NoError(t, err, "GetUserTransactions must not error")
}

func TestPlaceTrade(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	_, err := e.PlaceTrade(t.Context(), testPair.Base.String(), order.Bid.Lower(), 0, 0)
	require.NoError(t, err, "PlaceTrade must not error")
}

func TestGetOrderDetails(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetOrderDetails(t.Context(), "1337", testPair.Base, testPair.Quote)
	require.NoError(t, err, "GetOrderDetails must not error")
}

func TestOrderDetailListUnmarshalJSON(t *testing.T) {
	t.Parallel()
	const (
		bid = `{"order_date":"1572497603668315","type":"bid","order_status":"Completed","order_qty":"0.007","contract":[{"units":"0.005","total":"43005"},{"units":"0.002","total":"17200"}]}`
		ask = `{"order_date":"1576661434072000","type":"ask","order_status":"Pending","order_qty":"2","contract":[]}`
	)
	var bidDetail, askDetail OrderDetail
	require.NoError(t, json.Unmarshal([]byte(bid), &bidDetail), "bid fixture must decode")
	require.NoError(t, json.Unmarshal([]byte(ask), &askDetail), "ask fixture must decode")
	for _, tc := range []struct {
		name, data string
		exp        OrderDetailList
	}{
		{"single order", bid, OrderDetailList{bidDetail}},
		{"single order after whitespace", " \n" + bid, OrderDetailList{bidDetail}},
		{"list", "[" + bid + "," + ask + "]", OrderDetailList{bidDetail, askDetail}},
		{"empty list", "[]", OrderDetailList{}},
		{"null", "null", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := OrderDetailList{askDetail, askDetail, askDetail}
			require.NoError(t, got.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.exp, got, "UnmarshalJSON should replace the list with the orders in the reply")
		})
	}
	for _, data := range []string{`{"contract":{}}`, `[{"contract":{}}]`, `"order"`} {
		t.Run("invalid "+data, func(t *testing.T) {
			t.Parallel()
			assert.Error(t, new(OrderDetailList).UnmarshalJSON([]byte(data)), "UnmarshalJSON should reject a reply of neither shape")
		})
	}
}

func TestCancelTrade(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	_, err := e.CancelTrade(t.Context(), "", "", "")
	require.NoError(t, err, "CancelTrade must not error")
}

func TestWithdrawCrypto(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	_, err := e.WithdrawCrypto(t.Context(), "LQxiDhKU7idKiWQhx4ALKYkBx8xKEQVxJR", "", "ltc", 0)
	require.NoError(t, err, "WithdrawCrypto must not error")
}

func TestRequestKRWDepositDetails(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.RequestKRWDepositDetails(t.Context())
	require.NoError(t, err, "RequestKRWDepositDetails must not error")
}

func TestRequestKRWWithdraw(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	_, err := e.RequestKRWWithdraw(t.Context(), "102_bank", "1337", 1000)
	require.NoError(t, err, "RequestKRWWithdraw must not error")
}

func TestMarketBuyOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	_, err := e.MarketBuyOrder(t.Context(), testPair, 0)
	require.NoError(t, err, "MarketBuyOrder must not error")
}

func TestMarketSellOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	_, err := e.MarketSellOrder(t.Context(), testPair, 0)
	require.NoError(t, err, "MarketSellOrder must not error")
}

func TestUpdateTicker(t *testing.T) {
	t.Parallel()

	testexch.UpdatePairsOnce(t, e)
	tick, err := e.UpdateTicker(t.Context(), testPair, asset.Spot)
	require.NoError(t, err, "UpdateTicker must not error")
	assert.Positive(t, tick.High, "High should be positive")
	assert.Positive(t, tick.Low, "Low should be positive")
	assert.Positive(t, tick.Open, "Open should be positive")
	assert.Positive(t, tick.Last, "Last should be positive")
	assert.Equal(t, tick.Close, tick.Last, "Last should carry the latest price, as Close does")
	assert.Positive(t, tick.BaseVolume, "BaseVolume should be positive")
	assert.NotEmpty(t, tick.Pair, "Pair should not be empty")
	assert.NotEmpty(t, tick.ExchangeName, "ExchangeName should not be empty")
	assert.NotEmpty(t, tick.LastUpdated, "LastUpdated should not be empty")
	assert.Equal(t, testPair, tick.Pair, "Pair should be correct")
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()

	testexch.UpdatePairsOnce(t, e)
	err := e.UpdateTickers(t.Context(), asset.Spot)
	require.NoError(t, err, "UpdateTickers must not error")
}

func setFeeBuilder() *exchange.FeeBuilder {
	return &exchange.FeeBuilder{
		Amount:        1,
		FeeType:       exchange.CryptocurrencyTradeFee,
		Pair:          testPair,
		PurchasePrice: 1,
	}
}

func TestGetFeeByTypeOfflineTradeFee(t *testing.T) {
	t.Parallel()
	feeBuilder := setFeeBuilder()
	_, err := e.GetFeeByType(t.Context(), feeBuilder)
	require.NoError(t, err, "GetFeeByType must not error")

	if !sharedtestvalues.AreAPICredentialsSet(e) {
		assert.Equal(t, exchange.OfflineTradeFee, feeBuilder.FeeType, "FeeType should be correct")
	} else {
		assert.Equal(t, exchange.CryptocurrencyTradeFee, feeBuilder.FeeType, "FeeType should be correct")
	}
}

func TestGetFee(t *testing.T) {
	t.Parallel()
	feeBuilder := setFeeBuilder()
	// CryptocurrencyTradeFee Basic
	_, err := e.GetFee(feeBuilder)
	require.NoError(t, err, "GetFee must not error")

	// CryptocurrencyTradeFee High quantity
	feeBuilder = setFeeBuilder()
	feeBuilder.Amount = 1000
	feeBuilder.PurchasePrice = 1000
	_, err = e.GetFee(feeBuilder)
	require.NoError(t, err, "GetFee must not error")

	// CryptocurrencyTradeFee IsMaker
	feeBuilder = setFeeBuilder()
	feeBuilder.IsMaker = true
	_, err = e.GetFee(feeBuilder)
	require.NoError(t, err, "GetFee must not error")

	// CryptocurrencyTradeFee Negative purchase price
	feeBuilder = setFeeBuilder()
	feeBuilder.PurchasePrice = -1000
	_, err = e.GetFee(feeBuilder)
	require.NoError(t, err, "GetFee must not error")

	// CryptocurrencyWithdrawalFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.CryptocurrencyWithdrawalFee
	_, err = e.GetFee(feeBuilder)
	require.NoError(t, err, "GetFee must not error")

	// CryptocurrencyDepositFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.CryptocurrencyDepositFee
	_, err = e.GetFee(feeBuilder)
	require.NoError(t, err, "GetFee must not error")

	// InternationalBankDepositFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankDepositFee
	feeBuilder.FiatCurrency = currency.HKD
	_, err = e.GetFee(feeBuilder)
	require.NoError(t, err, "GetFee must not error")

	// InternationalBankWithdrawalFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankWithdrawalFee
	feeBuilder.FiatCurrency = currency.HKD
	_, err = e.GetFee(feeBuilder)
	require.NoError(t, err, "GetFee must not error")
}

func TestFormatWithdrawPermissions(t *testing.T) {
	t.Parallel()
	expectedResult := exchange.AutoWithdrawCryptoText + " & " + exchange.AutoWithdrawFiatText
	withdrawPermissions := e.FormatWithdrawPermissions()
	assert.Equal(t, expectedResult, withdrawPermissions, "withdrawPermissions should be correct")
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	getOrdersRequest := order.MultiOrderRequest{
		Type:      order.AnyType,
		Side:      order.Sell,
		AssetType: asset.Spot,
	}

	_, err := e.GetActiveOrders(t.Context(), &getOrdersRequest)
	require.NoError(t, err, "GetActiveOrders must not error")
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	getOrdersRequest := order.MultiOrderRequest{
		Type:      order.AnyType,
		AssetType: asset.Spot,
		Side:      order.AnySide,
		Pairs:     currency.Pairs{testPair},
	}

	_, err := e.GetOrderHistory(t.Context(), &getOrdersRequest)
	require.NoError(t, err, "GetOrderHistory must not error")
}

func TestGetOrderHistoryExecutionMappings(t *testing.T) {
	t.Parallel()
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, privateOrders, r.URL.Path, "request path should be the orders endpoint")
		_, err := w.Write([]byte(`{"status":"0000","data":[{"order_id":"order-123","order_currency":"BTC","order_date":"1576661434072","payment_currency":"KRW","type":"bid","status":"completed","units":"7","units_remaining":"5","price":"60","fee":"0.1","total":"120"}]}`))
		assert.NoError(t, err, "writing the order history response should not error")
	}))
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.API.AuthenticatedSupport = true
	ex.SetCredentials(&accounts.Credentials{Key: "key", Secret: "secret"})
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")

	got, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
		Type:      order.AnyType,
		AssetType: asset.Spot,
		Side:      order.AnySide,
		Pairs:     currency.Pairs{testPair},
	})
	require.NoError(t, err, "GetOrderHistory must not error")
	require.Len(t, got, 1, "GetOrderHistory must return the fixture order")

	orderTime := time.UnixMilli(1576661434072)
	exp := order.Detail{
		AssetType:       asset.Spot,
		Price:           60,
		Amount:          7,
		ExecutedAmount:  2,
		RemainingAmount: 5,
		Exchange:        ex.Name,
		OrderID:         "order-123",
		Side:            order.Buy,
		Date:            orderTime,
		LastUpdated:     orderTime,
		Pair:            currency.NewPairWithDelimiter("BTC", "KRW", "-"),
	}
	assert.Equal(t, exp, got[0], "GetOrderHistory should map all order fields")
}

func TestOrderDataToDetail(t *testing.T) {
	t.Parallel()
	placed := time.UnixMilli(1576661434072)
	for _, tc := range []struct {
		name, orderType string
		side            order.Side
	}{
		{"bid", "bid", order.Buy},
		{"ask", "ask", order.Sell},
		{"no type", "", order.UnknownSide},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := orderDataToDetail(&OrderData{
				OrderID: "order-123", OrderCurrency: "BTC", PaymentCurrency: "KRW", OrderDate: types.Time(placed),
				Type: tc.orderType, Units: 7.5, UnitsRemaining: 5.25, Price: 60, Fee: 0.1, Total: 134.5,
			}, "_", "venue")
			assert.Equal(t, order.Detail{
				Exchange: "venue", AssetType: asset.Spot, OrderID: "order-123", Pair: currency.NewPairWithDelimiter("BTC", "KRW", "_"), Side: tc.side,
				Price: 60, Amount: 7.5, ExecutedAmount: 2.25, RemainingAmount: 5.25, Date: placed, LastUpdated: placed,
			}, got, "orderDataToDetail should split the order's units into filled and remaining")
		})
	}
}

// Any tests below this line have the ability to impact your orders on the exchange. Enable canManipulateRealOrders to run them
// ----------------------------------------------------------------------------------------------------------------------------

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	orderSubmission := &order.Submit{
		Exchange:  e.Name,
		Pair:      testPair,
		Side:      order.Buy,
		Type:      order.Limit,
		Price:     1,
		Amount:    1,
		ClientID:  "meowOrder",
		AssetType: asset.Spot,
	}
	_, err := e.SubmitOrder(t.Context(), orderSubmission)
	require.NoError(t, err, "SubmitOrder must not error")
}

func TestCancelExchangeOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	orderCancellation := &order.Cancel{
		OrderID:   "1",
		AccountID: "1",
		Pair:      testPair,
		AssetType: asset.Spot,
	}

	err := e.CancelOrder(t.Context(), orderCancellation)
	require.NoError(t, err, "CancelOrder must not error")
}

func TestCancelAllExchangeOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	orderCancellation := &order.Cancel{
		OrderID:   "1",
		AccountID: "1",
		Pair:      testPair,
		AssetType: asset.Spot,
	}

	resp, err := e.CancelAllOrders(t.Context(), orderCancellation)
	require.NoError(t, err, "CancelAllOrders must not error")

	assert.Emptyf(t, resp.Status, "%v orders failed to cancel", len(resp.Status))
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.UpdateAccountBalances(t.Context(), asset.Spot)
	require.NoError(t, err)
}

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	_, err := e.ModifyOrder(t.Context(), &order.Modify{
		OrderID:   "1337",
		Price:     100,
		Amount:    1000,
		Side:      order.Sell,
		Pair:      testPair,
		AssetType: asset.Spot,
	})
	require.NoError(t, err, "ModifyOrder must not error")
}

func TestWithdraw(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	t.Skip("TestWithdraw not allowed for live tests")
}

func TestWithdrawFiat(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	withdrawFiatRequest := withdraw.Request{
		Type:     withdraw.Fiat,
		Exchange: e.Name,
		Fiat: withdraw.FiatRequest{
			Bank: banking.Account{
				SupportedExchanges:  e.Name,
				Enabled:             true,
				AccountName:         "Satoshi Nakamoto",
				AccountNumber:       "12345",
				BankAddress:         "123 Fake St",
				BankPostalCity:      "Tarry Town",
				BankCountry:         "AU",
				BankName:            "Federal Reserve Bank",
				SWIFTCode:           "CTBAAU2S",
				BankPostalCode:      "2088",
				IBAN:                "IT60X0542811101000000123456",
				SupportedCurrencies: testPair.Quote.String(),
			},
			WireCurrency:             testPair.Quote.String(),
			RequiresIntermediaryBank: false,
			IsExpressWire:            false,
		},
		Amount:      -0.1,
		Currency:    testPair.Quote,
		Description: "WITHDRAW IT ALL",
	}

	_, err := e.WithdrawFiatFunds(t.Context(), &withdrawFiatRequest)
	require.NoError(t, err, "WithdrawFiatFunds must not error")
}

func TestWithdrawInternationalBank(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	withdrawFiatRequest := withdraw.Request{}
	_, err := e.WithdrawFiatFundsToInternationalBank(t.Context(), &withdrawFiatRequest)
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported)
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetDepositAddress(t.Context(), testPair.Base, "", "")
	require.NoError(t, err, "GetDepositAddress must not error")
}

func TestGetCandleStick(t *testing.T) {
	t.Parallel()
	c, err := e.GetCandleStick(t.Context(), testPair.String(), "1m")
	require.NoError(t, err, "GetCandleStick must not error")
	assert.NotEmpty(t, c.Status, "Status should not be empty")
	assert.NotEmpty(t, c.Data, "Data should not be empty")
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	startTime := time.Now().AddDate(0, -1, 0)
	c, err := e.GetHistoricCandles(t.Context(), testPair, asset.Spot, kline.OneDay, startTime, time.Now())
	require.NoError(t, err, "GetHistoricCandles must not error")
	assert.NotEmpty(t, c.Exchange, "Exchange should not be empty")
	assert.NotEmpty(t, c.Candles, "Candles should not be empty")
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	startTime := time.Now().Add(-time.Hour * 24)
	_, err := e.GetHistoricCandlesExtended(t.Context(), testPair, asset.Spot, kline.OneDay, startTime, time.Now())
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported)
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()

	tr, err := e.GetRecentTrades(t.Context(), testPair, asset.Spot)
	require.NoError(t, err, "GetRecentTrades must not error")
	assert.NotEmpty(t, tr, "Trades should not be empty")
	for _, req := range tr {
		assert.Positive(t, req.Amount, "Amount should be positive")
		assert.Equal(t, testPair, req.CurrencyPair, "Pair should be correct")
		assert.Equal(t, asset.Spot, req.AssetType, "AssetType should be set")
		assert.NotEmpty(t, req.Timestamp, "Timestamp should not be empty")
		assert.Positive(t, req.Price, "Price should be positive")
	}
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetHistoricTrades(t.Context(), testPair, asset.Spot, time.Now().Add(-time.Minute*15), time.Now())
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported)
}

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	testexch.UpdatePairsOnce(t, e)
	for _, a := range e.GetAssetTypes(false) {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			require.NoError(t, e.UpdateOrderExecutionLimits(t.Context(), a), "UpdateOrderExecutionLimits must not error")
			pairs, err := e.CurrencyPairs.GetPairs(a, false)
			require.NoError(t, err, "GetPairs must not error")
			for _, p := range pairs {
				l, err := e.GetOrderExecutionLimits(a, p)
				require.NoError(t, err, "GetOrderExecutionLimits must not error")
				assert.GreaterOrEqual(t, l.MinimumBaseAmount, 0.0, "MinimumBaseAmount should be non-negative")
			}
		})
	}
	t.Run("unsupported asset", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, e.UpdateOrderExecutionLimits(t.Context(), asset.Binary), asset.ErrNotSupported)
	})
}

func TestGetAmountMinimum(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name      string
		unitprice float64
		expected  float64
	}{
		{
			name:      "ETH-KRW",
			unitprice: 2638000.0,
			expected:  0.0002,
		},
		{
			name:      "DOGE-KRW",
			unitprice: 236.5,
			expected:  2.1142,
		},
		{
			name:      "XRP-KRW",
			unitprice: 818.8,
			expected:  0.6107,
		},
		{
			name:      "LTC-KRW",
			unitprice: 160100,
			expected:  0.0032,
		},
		{
			name:      "BTC-KRW",
			unitprice: 46079000,
			expected:  0.0001,
		},
		{
			name:      "nonsense",
			unitprice: 0,
			expected:  0,
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			minAmount := getAmountMinimum(tt.unitprice)
			assert.Equalf(t, tt.expected, minAmount, "minAmount should be correct for %s", tt.unitprice)
		})
	}
}

func TestGetAssetStatus(t *testing.T) {
	t.Parallel()
	_, err := e.GetAssetStatus(t.Context(), "")
	assert.ErrorIs(t, err, errSymbolIsEmpty)

	s, err := e.GetAssetStatus(t.Context(), "sol")
	require.NoError(t, err, "GetAssetStatus must not error")
	assert.NotEmpty(t, s.Status, "Status should not be empty")
	assert.NotEmpty(t, s.Data.DepositStatus, "DepositStatus should not be empty")
	assert.NotEmpty(t, s.Data.WithdrawalStatus, "WithdrawalStatus should not be empty")
}

func TestGetAssetStatusAll(t *testing.T) {
	t.Parallel()
	s, err := e.GetAssetStatusAll(t.Context())
	require.NoError(t, err, "GetAssetStatusAll must not error")
	require.NoError(t, err, "GetAssetStatus must not error")
	assert.NotEmpty(t, s.Status, "Status should not be empty")
}

func TestUpdateCurrencyStates(t *testing.T) {
	t.Parallel()
	err := e.UpdateCurrencyStates(t.Context(), asset.Spot)
	require.NoError(t, err, "UpdateCurrencyStates must not error")
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetWithdrawalsHistory(t.Context(), testPair.Base, asset.Spot)
	require.NoError(t, err, "GetWithdrawalsHistory must not error")
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetOrderInfo(t.Context(), "1234", testPair, asset.Spot)
	require.NoError(t, err, "GetOrderInfo must not error")
}

func TestGetOrderInfoFinalStatus(t *testing.T) {
	t.Parallel()
	const twoFills = `[{"units":"1.25","total":"73.71"},{"units":"0.75","total":"44.29"}]`
	for _, tc := range []struct {
		name, status, side, quantity, contract string
		want                                   order.Status
		wantSide                               order.Side
		amount, executed, remaining, quote     float64
		fee                                    float64
		feeAsset                               currency.Code
	}{
		{"Completed", "Completed", "bid", "2", twoFills, order.Filled, order.Buy, 2, 2, 0, 118, 0, currency.EMPTYCODE},
		{"Cancel", "Cancel", "bid", "3", twoFills, order.PartiallyCancelled, order.Buy, 3, 2, 1, 118, 0, currency.EMPTYCODE},
		{"Pending", "Pending", "bid", "3", twoFills, order.PartiallyFilled, order.Buy, 3, 2, 1, 118, 0, currency.EMPTYCODE},
		{"unfilled sell cancelled", "Cancel", "ask", "3", "[]", order.Cancelled, order.Sell, 3, 0, 3, 0, 0, currency.EMPTYCODE},
		{"unfilled sell pending", "Pending", "ask", "3", "[]", order.Open, order.Sell, 3, 0, 3, 0, 0, currency.EMPTYCODE},
		{"sell cancelled after one fill", "Cancel", "ask", "0.75", `[{"units":"0.25","total":"15"}]`, order.PartiallyCancelled, order.Sell, 0.75, 0.25, 0.5, 15, 0, currency.EMPTYCODE},
		{"buy filled in fills that sum past its quantity in binary", "Completed", "bid", "0.3", `[{"units":"0.1","total":"6"},{"units":"0.2","total":"12"}]`, order.Filled, order.Buy, 0.3, 0.3, 0, 18, 0, currency.EMPTYCODE},
		{"sell partly filled with exact totals", "Pending", "ask", "0.4", `[{"units":"0.1","total":"6.1","fee":"0.0061","fee_currency":"KRW"},{"units":"0.2","total":"12.2","fee":"0.0122","fee_currency":"KRW"}]`, order.PartiallyFilled, order.Sell, 0.4, 0.3, 0.1, 18.3, 0.0183, currency.KRW},
		{"sell partly filled with fees at different rates", "Pending", "ask", "0.4", `[{"units":"0.1","total":"6.1","fee":"0.0104","fee_currency":"KRW"},{"units":"0.2","total":"12.2","fee":"0.0122","fee_currency":"KRW"}]`, order.PartiallyFilled, order.Sell, 0.4, 0.3, 0.1, 18.3, 0.0226, currency.KRW},
		{"buy filled with fees in the base currency", "Completed", "bid", "0.3", `[{"units":"0.1","total":"6","fee":"0.000011","fee_currency":"BTC"},{"units":"0.2","total":"12","fee":"0.000027","fee_currency":"BTC"}]`, order.Filled, order.Buy, 0.3, 0.3, 0, 18, 0.000038, currency.BTC},
		{"buy cancelled after one fill with a fee in the quote currency", "Cancel", "bid", "0.3", `[{"units":"0.1","total":"5.99","fee":"0.015","fee_currency":"KRW"}]`, order.PartiallyCancelled, order.Buy, 0.3, 0.1, 0.2, 5.99, 0.015, currency.KRW},
		{"fees in different currencies", "Completed", "ask", "0.3", `[{"units":"0.1","total":"6.1","fee":"0.1","fee_currency":"BTC"},{"units":"0.2","total":"12.2","fee":"0.2","fee_currency":"KRW"}]`, order.Filled, order.Sell, 0.3, 0.3, 0, 18.3, 0, currency.EMPTYCODE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/info/order_detail", r.URL.Path, "lookup should use the detail endpoint")
				assert.NoError(t, r.ParseForm(), "lookup parameters should decode")
				assert.Equal(t, "order-123", r.Form.Get("order_id"), "lookup should send the order ID")
				assert.Equal(t, "BTC", r.Form.Get("order_currency"), "lookup should send the base currency")
				assert.Equal(t, "KRW", r.Form.Get("payment_currency"), "lookup should send the quote currency")
				data := fmt.Sprintf(`{"order_date":"1576661434072000","type":%q,"order_status":%q,"order_price":"60","order_qty":%q,"contract":%s}`, tc.side, tc.status, tc.quantity, tc.contract)
				if tc.name == "Completed" {
					data = "[" + strings.Replace(data, `"order_date"`, `"transaction_date"`, 1) + "]"
				}
				_, err := fmt.Fprintf(w, `{"status":"0000","data":%s}`, data)
				assert.NoError(t, err, "writing the order response should not error")
			}))
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.API.AuthenticatedSupport = true
			ex.SetCredentials(&accounts.Credentials{Key: "key", Secret: "secret"})
			require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
			require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")

			got, err := ex.GetOrderInfo(t.Context(), "order-123", testPair, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Equal(t, &order.Detail{
				OrderID: "order-123", Exchange: ex.Name, AssetType: asset.Spot, Pair: testPair,
				Status: tc.want, Side: tc.wantSide, Price: 60, Amount: tc.amount, Date: time.UnixMilli(1576661434072),
				ExecutedAmount: tc.executed, RemainingAmount: tc.remaining, ExecutedQuoteAmount: tc.quote,
				Fee: tc.fee, FeeAsset: tc.feeAsset,
			}, got, "GetOrderInfo should map the order status and cumulative fills")
		})
	}

	for _, tc := range []struct{ name, body string }{
		{"empty data reports the order not found", `{"status":"0000","data":[]}`},
		{"null reply reports the order not found", "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, err := w.Write([]byte(tc.body))
				assert.NoError(t, err, "writing the order response should not error")
			}))
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.API.AuthenticatedSupport = true
			ex.SetCredentials(&accounts.Credentials{Key: "key", Secret: "secret"})
			require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
			require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")
			_, err := ex.GetOrderInfo(t.Context(), "order-123", testPair, asset.Spot)
			assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should report an order Bithumb does not return")
		})
	}
}

func TestGetWithdrawalHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetWithdrawalsHistory(t.Context(), testPair.Base, asset.Spot)
	require.NoError(t, err, "GetWithdrawalsHistory must not error")
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	testexch.UpdatePairsOnce(t, e)
	for _, a := range e.GetAssetTypes(false) {
		pairs, err := e.CurrencyPairs.GetPairs(a, false)
		require.NoErrorf(t, err, "cannot get pairs for %s", a)
		require.NotEmptyf(t, pairs, "no pairs for %s", a)
		resp, err := e.GetCurrencyTradeURL(t.Context(), a, pairs[0])
		require.NoError(t, err)
		assert.NotEmpty(t, resp)
	}
}
