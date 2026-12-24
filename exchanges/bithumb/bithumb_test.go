package bithumb

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/portfolio/banking"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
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

// newMockExchange returns an exchange whose authenticated requests are answered by reply, and the parameters it has sent
func newMockExchange(t *testing.T, reply func(params url.Values) string) (ex *Exchange, sent func() []url.Values) {
	t.Helper()
	var mu sync.Mutex
	var requests []url.Values
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !assert.NoError(t, r.ParseForm(), "request parameters should parse") {
			return
		}
		assert.Equal(t, r.URL.Path, r.PostForm.Get("endpoint"), "signed endpoint should be the requested path")
		mu.Lock()
		requests = append(requests, r.PostForm)
		mu.Unlock()
		_, err := w.Write([]byte(reply(r.PostForm)))
		assert.NoError(t, err, "writing the reply should not error")
	}))
	ex = new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-key", Secret: "mock-secret"})
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")
	return ex, func() []url.Values {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(requests)
	}
}

// mockOrder returns an order as Bithumb documents it in its order list
func mockOrder(orderCurrency, orderID, transactionType string) string {
	return `{"order_currency":"` + orderCurrency + `","payment_currency":"KRW","order_id":"` + orderID + `","order_date":"1571728739360570","type":"` + transactionType + `","units":"5.0","units_remaining":"3.0","price":"501000","stp_type":"cancel_taker"}`
}

func TestOrderDataIsOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status string
		exp    bool
	}{
		{name: "no status", exp: true},
		{name: "placed", status: "placed", exp: true},
		{name: "any other status", status: "completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := OrderData{Status: tc.status}
			assert.Equal(t, tc.exp, o.isOpen(), "isOpen should report whether the order is waiting to trade")
		})
	}
}

func TestSendAuthenticatedHTTPRequest(t *testing.T) {
	t.Parallel()

	t.Run("no open orders", func(t *testing.T) {
		t.Parallel()
		ex, _ := newMockExchange(t, func(url.Values) string {
			return `{"status":"5600","message":"거래 진행중인 내역이 존재하지 않습니다."}`
		})
		err := ex.SendAuthenticatedHTTPRequest(t.Context(), exchange.RestSpot, privateOrders, nil, new(Orders))
		require.ErrorIs(t, err, errNoOpenOrders, "SendAuthenticatedHTTPRequest must recognise the message")
	})

	t.Run("another message with the same code", func(t *testing.T) {
		t.Parallel()
		ex, _ := newMockExchange(t, func(url.Values) string {
			return `{"status":"5600","message":"주문이 취소되었습니다."}`
		})
		err := ex.SendAuthenticatedHTTPRequest(t.Context(), exchange.RestSpot, privateOrders, nil, new(Orders))
		require.EqualError(t, err, "sendAuthenticatedAPIRequest error code: 5600 message:"+errCode["5600"], "SendAuthenticatedHTTPRequest must return Bithumb's error")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

		var resp Account
		err := e.SendAuthenticatedHTTPRequest(t.Context(), exchange.RestSpot, privateAccInfo, url.Values{"order_currency": {testPair.Base.String()}}, &resp)
		require.NoError(t, err, "SendAuthenticatedHTTPRequest must not error")
		assert.Equal(t, noError, resp.Status, "Status should be correct")
	})
}

func TestGetOrders(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		reply string
		ids   []string
		err   string
	}{
		{name: "open orders", reply: `{"status":"0000","data":[` + mockOrder("BTC", "C1", "bid") + `,` + mockOrder("BTC", "C2", "ask") + `]}`, ids: []string{"C1", "C2"}},
		{name: "no open orders", reply: `{"status":"5600","message":"거래 진행중인 내역이 존재하지 않습니다."}`},
		{name: "refused request", reply: `{"status":"5300","message":"Invalid Apikey"}`, err: "sendAuthenticatedAPIRequest error code: 5300 message:Invalid Apikey"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newMockExchange(t, func(url.Values) string { return tc.reply })
			resp, err := ex.GetOrders(t.Context(), "", "", 0, time.Time{}, testPair.Base, testPair.Quote)
			if tc.err != "" {
				require.EqualError(t, err, tc.err, "GetOrders must return Bithumb's error")
				return
			}
			require.NoError(t, err, "GetOrders must not error")
			require.Len(t, resp.Data, len(tc.ids), "every listed order must be returned")
			for i := range tc.ids {
				assert.Equal(t, tc.ids[i], resp.Data[i].OrderID, "order ID should be correct")
			}
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

		_, err := e.GetOrders(t.Context(), "1337", order.Bid.Lower(), 100, time.Time{}, testPair.Base, testPair.Quote)
		require.NoError(t, err, "GetOrders must not error")
	})
}

func TestGetUserTransactions(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetUserTransactions(t.Context(), 0, 0, 0, currency.EMPTYCODE, currency.EMPTYCODE)
	require.NoError(t, err, "GetUserTransactions must not error")
}

func TestPlaceTrade(t *testing.T) {
	t.Parallel()

	t.Run("pair quoted in BTC", func(t *testing.T) {
		t.Parallel()
		ex, sent := newMockExchange(t, func(url.Values) string { return `{"status":"0000","order_id":"C0101000007408440032"}` })
		resp, err := ex.PlaceTrade(t.Context(), currency.NewPair(currency.ETH, currency.BTC), order.Ask.Lower(), 0.5, 0.032475)
		require.NoError(t, err, "PlaceTrade must not error")
		assert.Equal(t, &PlaceTradeResponse{Status: "0000", OrderID: "C0101000007408440032"}, resp, "the reply should be decoded")
		assert.Equal(t, []url.Values{{"endpoint": {"/trade/place"}, "order_currency": {"ETH"}, "payment_currency": {"BTC"}, "type": {"ask"}, "units": {"0.5"}, "price": {"0.032475"}}}, sent(), "the pair's own currencies should be sent")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

		_, err := e.PlaceTrade(t.Context(), testPair, order.Bid.Lower(), 0, 0)
		require.NoError(t, err, "PlaceTrade must not error")
	})
}

func TestGetOrderDetails(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetOrderDetails(t.Context(), "1337", order.Bid.Lower(), testPair.Base.String())
	require.NoError(t, err, "GetOrderDetails must not error")
}

func TestCancelTrade(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	_, err := e.CancelTrade(t.Context(), testPair, "", "")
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

	t.Run("documented reply", func(t *testing.T) {
		t.Parallel()
		ex, _ := newMockExchange(t, func(url.Values) string {
			return `{"status":"0000","data":[` + mockOrder("BTC", "C1", "bid") + `,` + mockOrder("BTC", "C2", "ask") + `]}`
		})
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{Type: order.AnyType, Side: order.AnySide, AssetType: asset.Spot, Pairs: currency.Pairs{testPair}})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 2, "every open order must be returned")
		for i, exp := range []struct {
			id   string
			side order.Side
		}{{id: "C1", side: order.Buy}, {id: "C2", side: order.Sell}} {
			assert.Equal(t, exp.id, orders[i].OrderID, "OrderID should be correct")
			assert.Equal(t, exp.side, orders[i].Side, "Side should be correct")
			assert.Equal(t, order.Active, orders[i].Status, "Status should be active")
			assert.Equal(t, asset.Spot, orders[i].AssetType, "AssetType should be spot")
			assert.Equal(t, 501000.0, orders[i].Price, "Price should be correct")
			assert.Equal(t, 5.0, orders[i].Amount, "Amount should be correct")
			assert.Equal(t, 2.0, orders[i].ExecutedAmount, "ExecutedAmount should be correct")
			assert.Equal(t, 3.0, orders[i].RemainingAmount, "RemainingAmount should be correct")
		}
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

		getOrdersRequest := order.MultiOrderRequest{
			Type:      order.AnyType,
			Side:      order.Sell,
			AssetType: asset.Spot,
		}

		_, err := e.GetActiveOrders(t.Context(), &getOrdersRequest)
		require.NoError(t, err, "GetActiveOrders must not error")
	})
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()

	t.Run("open orders are not history", func(t *testing.T) {
		t.Parallel()
		ex, _ := newMockExchange(t, func(url.Values) string {
			return `{"status":"0000","data":[` + mockOrder("BTC", "C1", "bid") + `]}`
		})
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{Type: order.AnyType, Side: order.AnySide, AssetType: asset.Spot, Pairs: currency.Pairs{testPair}})
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.Empty(t, orders, "an open order should not be returned")
	})

	t.Run("live API", func(t *testing.T) {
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
	})
}

// Any tests below this line have the ability to impact your orders on the exchange. Enable canManipulateRealOrders to run them
// ----------------------------------------------------------------------------------------------------------------------------

// timeoutTransport counts the requests it is given and answers none of them
type timeoutTransport struct{ requests atomic.Uint64 }

func (r *timeoutTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.requests.Add(1)
	return nil, context.DeadlineExceeded
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		submit order.Submit
		params url.Values
		err    error
	}{
		{
			name:   "limit buy",
			submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 150000000},
			params: url.Values{"endpoint": {"/trade/place"}, "order_currency": {"BTC"}, "payment_currency": {"KRW"}, "type": {"bid"}, "units": {"0.5"}, "price": {"150000000"}},
		},
		{
			name:   "limit sell",
			submit: order.Submit{Type: order.Limit, Side: order.Sell, Price: 1000, TimeInForce: order.GoodTillCancel},
			params: url.Values{"endpoint": {"/trade/place"}, "order_currency": {"BTC"}, "payment_currency": {"KRW"}, "type": {"ask"}, "units": {"0.5"}, "price": {"1000"}},
		},
		{
			name:   "limit price below one won",
			submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 0.0134},
			params: url.Values{"endpoint": {"/trade/place"}, "order_currency": {"BTC"}, "payment_currency": {"KRW"}, "type": {"bid"}, "units": {"0.5"}, "price": {"0.0134"}},
		},
		{
			name:   "market buy",
			submit: order.Submit{Type: order.Market, Side: order.Buy},
			params: url.Values{"endpoint": {"/trade/market_buy"}, "order_currency": {"BTC"}, "payment_currency": {"KRW"}, "units": {"0.5"}},
		},
		{
			name:   "market sell",
			submit: order.Submit{Type: order.Market, Side: order.Sell},
			params: url.Values{"endpoint": {"/trade/market_sell"}, "order_currency": {"BTC"}, "payment_currency": {"KRW"}, "units": {"0.5"}},
		},
		{name: "immediate or cancel", submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 1000, TimeInForce: order.ImmediateOrCancel}, err: order.ErrUnsupportedTimeInForce},
		{name: "post only", submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 1000, TimeInForce: order.GoodTillCancel | order.PostOnly}, err: order.ErrUnsupportedTimeInForce},
		{name: "stop", submit: order.Submit{Type: order.Stop, Side: order.Buy, Price: 1000}, err: order.ErrUnsupportedOrderType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newMockExchange(t, func(url.Values) string { return `{"status":"0000","order_id":"C0101000007408440032"}` })
			tc.submit.Exchange, tc.submit.Pair, tc.submit.AssetType, tc.submit.Amount = ex.Name, testPair, asset.Spot, 0.5
			resp, err := ex.SubmitOrder(t.Context(), &tc.submit)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "SubmitOrder must return the expected error")
				assert.Empty(t, sent(), "a refused order should not be sent")
				return
			}
			require.NoError(t, err, "SubmitOrder must not error")
			assert.Equal(t, []url.Values{tc.params}, sent(), "the order should be sent once, as submitted")
			assert.Equal(t, "C0101000007408440032", resp.OrderID, "OrderID should be correct")
			assert.Equal(t, tc.submit.Type, resp.Type, "Type should be correct")

			unanswered := new(timeoutTransport)
			require.NoError(t, ex.SetHTTPClient(&http.Client{Transport: unanswered}), "SetHTTPClient must not error")
			_, err = ex.SubmitOrder(t.Context(), &tc.submit)
			require.ErrorIs(t, err, context.DeadlineExceeded, "SubmitOrder must return the timeout")
			assert.Equal(t, uint64(1), unanswered.requests.Load(), "an order that times out should not be sent again")
		})
	}

	t.Run("live API", func(t *testing.T) {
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
	})
}

func TestTransactionType(t *testing.T) {
	t.Parallel()
	for side, exp := range map[order.Side]string{
		order.Buy:         "bid",
		order.Bid:         "bid",
		order.Long:        "bid",
		order.Sell:        "ask",
		order.Ask:         "ask",
		order.Short:       "ask",
		order.AnySide:     "",
		order.UnknownSide: "",
	} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, transactionType(side), "transactionType should return Bithumb's name for the side")
		})
	}
}

func TestCancelExchangeOrder(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name            string
		side            order.Side
		transactionType []string
	}{
		{name: "buy order", side: order.Buy, transactionType: []string{"bid"}},
		{name: "sell order", side: order.Sell, transactionType: []string{"ask"}},
		{name: "order without a side"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newMockExchange(t, func(url.Values) string { return `{"status":"0000"}` })
			err := ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "C0101000007408440032", Pair: testPair, Side: tc.side})
			require.NoError(t, err, "CancelOrder must not error")
			exp := url.Values{"endpoint": {"/trade/cancel"}, "order_id": {"C0101000007408440032"}, "order_currency": {"BTC"}, "payment_currency": {"KRW"}}
			if tc.transactionType != nil {
				exp["type"] = tc.transactionType
			}
			assert.Equal(t, []url.Values{exp}, sent(), "the order's own details should be sent once")
		})
	}

	t.Run("listed order", func(t *testing.T) {
		t.Parallel()
		ex, sent := newMockExchange(t, func(params url.Values) string {
			if params.Get("endpoint") == "/info/orders" {
				return `{"status":"0000","data":[` + mockOrder("BTC", "C0101000007408440032", "ask") + `]}`
			}
			return `{"status":"0000"}`
		})
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{Type: order.AnyType, Side: order.AnySide, AssetType: asset.Spot, Pairs: currency.Pairs{testPair}})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 1, "the open order must be returned")
		cancel, err := orders[0].DeriveCancel()
		require.NoError(t, err, "DeriveCancel must not error")
		require.NoError(t, ex.CancelOrder(t.Context(), cancel), "CancelOrder must accept a listed order")
		requests := sent()
		require.Len(t, requests, 2, "the order must be listed and cancelled once")
		assert.Equal(t, url.Values{"endpoint": {"/trade/cancel"}, "order_id": {"C0101000007408440032"}, "order_currency": {"BTC"}, "payment_currency": {"KRW"}, "type": {"ask"}}, requests[1], "the listed order's own details should be sent")
	})

	t.Run("order without a pair", func(t *testing.T) {
		t.Parallel()
		err := e.CancelOrder(t.Context(), &order.Cancel{OrderID: "1", AssetType: asset.Spot})
		require.ErrorIs(t, err, order.ErrPairIsEmpty, "CancelOrder must require a pair")
	})

	t.Run("live API", func(t *testing.T) {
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
	})
}

func TestCancelAllExchangeOrders(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		cancel        order.Cancel
		refuse        string
		cancellations []string
	}{
		{name: "every enabled pair", cancellations: []string{"bid BTC-KRW B1", "ask BTC-KRW B2", "ask ETH-KRW E1"}},
		{name: "one pair", cancel: order.Cancel{Pair: testPair}, cancellations: []string{"bid BTC-KRW B1", "ask BTC-KRW B2"}},
		{name: "one side", cancel: order.Cancel{Side: order.Sell}, cancellations: []string{"ask BTC-KRW B2", "ask ETH-KRW E1"}},
		{name: "refused cancellation", refuse: "B2", cancellations: []string{"bid BTC-KRW B1", "ask BTC-KRW B2", "ask ETH-KRW E1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newMockExchange(t, func(params url.Values) string {
				if params.Get("endpoint") == "/trade/cancel" {
					if params.Get("order_id") == tc.refuse {
						return `{"status":"5600","message":"주문이 취소되었습니다."}`
					}
					return `{"status":"0000"}`
				}
				switch params.Get("order_currency") {
				case "BTC":
					return `{"status":"0000","data":[` + mockOrder("BTC", "B1", "bid") + `,` + mockOrder("BTC", "B2", "ask") + `]}`
				case "ETH":
					return `{"status":"0000","data":[` + mockOrder("ETH", "E1", "ask") + `]}`
				default:
					return `{"status":"5600","message":"거래 진행중인 내역이 존재하지 않습니다."}`
				}
			})
			sharedtestvalues.SetupCurrencyPairsForExchangeAsset(t, ex, asset.Spot,
				currency.NewPair(currency.XRP, currency.KRW), testPair, currency.NewPair(currency.ETH, currency.KRW))

			resp, err := ex.CancelAllOrders(t.Context(), &tc.cancel)
			require.NoError(t, err, "CancelAllOrders must not error")
			var cancellations []string
			for _, params := range sent() {
				if params.Get("endpoint") == "/trade/cancel" {
					cancellations = append(cancellations, params.Get("type")+" "+params.Get("order_currency")+"-"+params.Get("payment_currency")+" "+params.Get("order_id"))
					continue
				}
				assert.False(t, params.Has("type"), "a side should not be sent without an order ID")
			}
			assert.ElementsMatch(t, tc.cancellations, cancellations, "every matching order should be cancelled once with its own details")
			if tc.refuse == "" {
				assert.Empty(t, resp.Status, "no cancellation should fail")
				return
			}
			assert.Len(t, resp.Status, 1, "only the refused cancellation should be reported")
			assert.Contains(t, resp.Status, tc.refuse, "the refused order should be reported")
		})
	}

	t.Run("live API", func(t *testing.T) {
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
	})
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
