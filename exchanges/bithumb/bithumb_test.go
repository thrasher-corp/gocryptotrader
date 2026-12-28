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
	"strconv"
	"strings"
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
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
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

// refusedMarkets holds the markets of requests that refuseETHOrders refuses at different points, as a refusal must reach
// the caller whatever was listed before it
var refusedMarkets = map[string]currency.Pairs{
	"refused request":                     {currency.NewPair(currency.ETH, currency.KRW), testPair},
	"refused request after an empty list": {currency.NewPair(currency.XRP, currency.KRW), currency.NewPair(currency.ETH, currency.KRW)},
	"refused last request":                {currency.NewPair(currency.XRP, currency.KRW), testPair, currency.NewPair(currency.ETH, currency.KRW)},
}

func refuseETHOrders(params url.Values) string {
	switch params.Get("order_currency") {
	case "ETH":
		return `{"status":"5600","message":"mock refusal"}`
	case "BTC":
		return `{"status":"0000","data":[` + mockOrder("BTC", "C1", "bid") + `]}`
	default:
		return `{"status":"0000","data":[]}`
	}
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
		assert.ErrorContains(t, err, "거래 진행중인 내역이 존재하지 않습니다.", "SendAuthenticatedHTTPRequest should keep Bithumb's own message")
	})

	t.Run("another message with the same code", func(t *testing.T) {
		t.Parallel()
		ex, _ := newMockExchange(t, func(url.Values) string {
			return `{"status":"5600","message":"주문이 취소되었습니다."}`
		})
		err := ex.SendAuthenticatedHTTPRequest(t.Context(), exchange.RestSpot, privateOrders, nil, new(Orders))
		require.EqualError(t, err, "sendAuthenticatedAPIRequest error code: 5600 message:주문이 취소되었습니다.", "SendAuthenticatedHTTPRequest must return Bithumb's own message")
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

	for name, pair := range map[string]currency.Pair{
		"pair quoted in BTC":               currency.NewPair(currency.ETH, currency.BTC),
		"pair quoted in BTC in lower case": currency.NewPair(currency.ETH, currency.BTC).Lower(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newMockExchange(t, func(url.Values) string { return `{"status":"0000","order_id":"C0101000007408440032"}` })
			resp, err := ex.PlaceTrade(t.Context(), pair, order.Ask.Lower(), 0.5, 0.032475)
			require.NoError(t, err, "PlaceTrade must not error")
			assert.Equal(t, &PlaceTradeResponse{Status: "0000", OrderID: "C0101000007408440032"}, resp, "the reply should be decoded")
			assert.Equal(t, []url.Values{{"endpoint": {"/trade/place"}, "order_currency": {"ETH"}, "payment_currency": {"BTC"}, "type": {"ask"}, "units": {"0.5"}, "price": {"0.032475"}}}, sent(), "the pair's own currencies should be sent")
		})
	}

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
		ex, sent := newMockExchange(t, func(url.Values) string {
			return `{"status":"0000","data":[` + mockOrder("BTC", "C1", "bid") + `,` + strings.NewReplacer("501000", "502000", "5.0", "7.0", "3.0", "4.0", "360570", "360571").Replace(mockOrder("BTC", "C2", "ask")) + `]}`
		})
		req := &order.MultiOrderRequest{Type: order.AnyType, Side: order.AnySide, AssetType: asset.Spot, Pairs: currency.Pairs{testPair}}
		orders, err := ex.GetActiveOrders(t.Context(), req)
		require.NoError(t, err, "GetActiveOrders must not error")
		assert.Equal(t, []url.Values{{"endpoint": {"/info/orders"}, "order_currency": {"BTC"}, "payment_currency": {"KRW"}, "count": {"1000"}}}, sent(), "as many orders as Bithumb lists should be requested")
		pair := currency.NewPairWithDelimiter("BTC", "KRW", "-")
		exp := order.FilteredOrders{
			{Exchange: ex.Name, OrderID: "C1", AssetType: asset.Spot, Pair: pair, Side: order.Buy, Status: order.Active, Price: 501000, Amount: 5, ExecutedAmount: 2, RemainingAmount: 3, Date: time.UnixMicro(1571728739360570)},
			{Exchange: ex.Name, OrderID: "C2", AssetType: asset.Spot, Pair: pair, Side: order.Sell, Status: order.Active, Price: 502000, Amount: 7, ExecutedAmount: 3, RemainingAmount: 4, Date: time.UnixMicro(1571728739360571)},
		}
		assert.Equal(t, exp, orders, "every open order should be returned with its own details")

		req.Side = order.Sell
		orders, err = ex.GetActiveOrders(t.Context(), req)
		require.NoError(t, err, "GetActiveOrders must not error")
		assert.Equal(t, exp[1:], orders, "only the side asked for should be returned")
	})

	t.Run("three markets", func(t *testing.T) {
		t.Parallel()
		ex, _ := newMockExchange(t, func(params url.Values) string {
			base, quote := params.Get("order_currency"), params.Get("payment_currency")
			return `{"status":"0000","data":[` + strings.Replace(mockOrder(base, base+quote, "bid"), `"KRW"`, `"`+quote+`"`, 1) + `]}`
		})
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{Type: order.AnyType, Side: order.AnySide, AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewPair(currency.ETH, currency.KRW), currency.NewPair(currency.ETH, currency.BTC), testPair}})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 3, "each market's order must be returned once")
		for i, id := range []string{"ETHKRW", "ETHBTC", "BTCKRW"} {
			assert.Equal(t, id, orders[i].OrderID, "each market should be asked for by its own base and quote")
		}
	})

	for name, pairs := range refusedMarkets {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newMockExchange(t, refuseETHOrders)
			_, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{Type: order.AnyType, Side: order.AnySide, AssetType: asset.Spot, Pairs: pairs})
			assert.ErrorContains(t, err, "mock refusal", "GetActiveOrders should return Bithumb's error")
		})
	}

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
		ex, sent := newMockExchange(t, func(url.Values) string {
			return `{"status":"0000","data":[` + mockOrder("BTC", "C1", "bid") + `]}`
		})
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{Type: order.AnyType, Side: order.AnySide, AssetType: asset.Spot, Pairs: currency.Pairs{testPair, currency.NewPair(currency.ETH, currency.BTC)}})
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.Equal(t, []url.Values{
			{"endpoint": {"/info/orders"}, "order_currency": {"BTC"}, "payment_currency": {"KRW"}, "count": {"1000"}},
			{"endpoint": {"/info/orders"}, "order_currency": {"ETH"}, "payment_currency": {"BTC"}, "count": {"1000"}},
		}, sent(), "as many orders as Bithumb lists should be requested from each market")
		assert.Empty(t, orders, "an open order should not be returned")
	})

	for name, pairs := range refusedMarkets {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newMockExchange(t, refuseETHOrders)
			_, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{Type: order.AnyType, Side: order.AnySide, AssetType: asset.Spot, Pairs: pairs})
			assert.ErrorContains(t, err, "mock refusal", "GetOrderHistory should return Bithumb's error")
		})
	}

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

func TestSubmitOrder(t *testing.T) {
	t.Parallel()

	type submission struct {
		name   string
		submit order.Submit
		params url.Values
		err    error
	}
	tests := []submission{
		{
			name:   "limit buy",
			submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 150000000},
			params: url.Values{"endpoint": {"/trade/place"}, "order_currency": {"BTC"}, "payment_currency": {"KRW"}, "type": {"bid"}, "units": {"0.5"}, "price": {"150000000"}},
		},
		{
			name:   "limit sell",
			submit: order.Submit{Type: order.Limit, Side: order.Sell, Price: 1000},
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
	}
	for _, alias := range []struct {
		side                order.Side
		transaction, market string
	}{
		{side: order.Bid, transaction: "bid", market: "/trade/market_buy"},
		{side: order.Long, transaction: "bid", market: "/trade/market_buy"},
		{side: order.Ask, transaction: "ask", market: "/trade/market_sell"},
		{side: order.Short, transaction: "ask", market: "/trade/market_sell"},
	} {
		submit := order.Submit{Pair: currency.NewPair(currency.ETH, currency.BTC), Type: order.Limit, Side: alias.side, Price: 0.032456789123456786, Amount: 0.000012345678912345678}
		params := url.Values{"endpoint": {"/trade/place"}, "order_currency": {"ETH"}, "payment_currency": {"BTC"}, "type": {alias.transaction}, "units": {"0.000012345678912345678"}, "price": {"0.032456789123456786"}}
		tests = append(tests, submission{name: "small limit " + alias.side.Lower() + " on a pair quoted in BTC", submit: submit, params: params})
		submit.Type = order.Market
		params = url.Values{"endpoint": {alias.market}, "order_currency": {"ETH"}, "payment_currency": {"BTC"}, "units": {"0.000012345678912345678"}}
		tests = append(tests, submission{name: "small market " + alias.side.Lower() + " on a pair quoted in BTC", submit: submit, params: params})
	}
	for _, accepted := range tests {
		accepted.name += " with the settings Bithumb's orders have"
		accepted.submit.TimeInForce, accepted.submit.MarginType, accepted.submit.Leverage = order.GoodTillCancel, margin.NoMargin, 1
		if accepted.submit.Type == order.Market {
			accepted.submit.TimeInForce = order.ImmediateOrCancel
		}
		tests = append(tests, accepted)
	}
	tests = append(tests,
		submission{name: "immediate or cancel", submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 1000, TimeInForce: order.ImmediateOrCancel}, err: order.ErrUnsupportedTimeInForce},
		submission{name: "post only", submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 1000, TimeInForce: order.GoodTillCancel | order.PostOnly}, err: order.ErrUnsupportedTimeInForce},
		submission{name: "stop", submit: order.Submit{Type: order.Stop, Side: order.Buy, Price: 1000}, err: order.ErrUnsupportedOrderType},
		submission{name: "limit without a price", submit: order.Submit{Type: order.Limit, Side: order.Buy}, err: order.ErrPriceMustBeSetIfLimitOrder},
		submission{name: "market with a negative amount", submit: order.Submit{Type: order.Market, Side: order.Sell, Amount: -1}, err: order.ErrAmountIsInvalid},
		submission{name: "limit on both sides", submit: order.Submit{Type: order.Limit, Side: order.Buy | order.Sell, Price: 1000}, err: order.ErrSideIsInvalid},
		submission{name: "stop limit", submit: order.Submit{Type: order.StopLimit, Side: order.Sell, Price: 1000}, err: order.ErrUnsupportedOrderType},
		submission{name: "stop market", submit: order.Submit{Type: order.StopMarket, Side: order.Buy}, err: order.ErrUnsupportedOrderType},
		submission{name: "market sell good till cancelled", submit: order.Submit{Type: order.Market, Side: order.Sell, TimeInForce: order.GoodTillCancel}, err: order.ErrUnsupportedTimeInForce},
		submission{name: "market on margin", submit: order.Submit{Type: order.Market, Side: order.Buy, MarginType: margin.Isolated}, err: margin.ErrMarginTypeUnsupported},
	)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newMockExchange(t, func(url.Values) string { return `{"status":"0000","order_id":"C0101000007408440032"}` })
			tc.submit.Exchange = ex.Name
			if tc.submit.AssetType == asset.Empty {
				tc.submit.AssetType = asset.Spot
			}
			if tc.submit.Pair.IsEmpty() {
				tc.submit.Pair = testPair
			}
			if tc.submit.Amount == 0 {
				tc.submit.Amount = 0.5
			}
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

			var unanswered atomic.Uint64
			require.NoError(t, ex.SetHTTPClient(standin.Client(func(*http.Request) (standin.Reply, error) {
				if unanswered.Add(1) > 1 {
					assert.Fail(t, "an order that times out should not be sent again")
					return standin.Reply{}, standin.ErrNoReply
				}
				return standin.Reply{}, context.DeadlineExceeded
			})), "SetHTTPClient must not error")
			_, err = ex.SubmitOrder(t.Context(), &tc.submit)
			require.ErrorIs(t, err, context.DeadlineExceeded, "SubmitOrder must return the timeout")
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

	t.Run("pair quoted in BTC in lower case", func(t *testing.T) {
		t.Parallel()
		ex, sent := newMockExchange(t, func(url.Values) string { return `{"status":"0000"}` })
		require.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "C0101000007408440032", Pair: currency.NewPair(currency.ETH, currency.BTC).Lower(), Side: order.Buy}), "CancelOrder must not error")
		assert.Equal(t, []url.Values{{"endpoint": {"/trade/cancel"}, "order_id": {"C0101000007408440032"}, "order_currency": {"ETH"}, "payment_currency": {"BTC"}, "type": {"bid"}}}, sent(), "the pair's own currencies should be sent in upper case")
	})

	t.Run("refused cancellation", func(t *testing.T) {
		t.Parallel()
		ex, _ := newMockExchange(t, func(url.Values) string { return `{"status":"5600","message":"주문이 취소되었습니다."}` })
		err := ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "C0101000007408440032", Pair: testPair, Side: order.Buy})
		require.EqualError(t, err, "sendAuthenticatedAPIRequest error code: 5600 message:주문이 취소되었습니다.", "CancelOrder must return Bithumb's error")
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

	t.Run("settings", func(t *testing.T) {
		t.Parallel()
		reply := func(params url.Values) string {
			if params.Get("endpoint") == "/trade/cancel" {
				return `{"status":"0000"}`
			}
			return `{"status":"0000","data":[` + mockOrder("BTC", "B1", "bid") + `,` + mockOrder("BTC", "B2", "ask") + `]}`
		}
		accepted := order.Cancel{Pair: testPair, AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, TimeInForce: order.GoodTillCancel, MarginType: margin.NoMargin}

		refuse := func(name string, exp error, set func(*order.Cancel)) {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newMockExchange(t, reply)
				for _, cancel := range []order.Cancel{{}, accepted} {
					set(&cancel)
					_, err := ex.CancelAllOrders(t.Context(), &cancel)
					require.ErrorIs(t, err, exp, "CancelAllOrders must refuse a setting its orders cannot be matched to")
				}
				assert.Empty(t, sent(), "a refused request should send nothing")
			})
		}
		for _, a := range append(asset.Supported(), asset.All) {
			if a != asset.Spot {
				refuse("asset "+a.String(), asset.ErrNotSupported, func(c *order.Cancel) { c.AssetType = a })
			}
		}
		for tif := order.TimeInForce(1); tif != 0; tif <<= 1 {
			if tif != order.GoodTillCancel {
				refuse(fmt.Sprintf("time in force %s %d", tif, tif), order.ErrUnsupportedTimeInForce, func(c *order.Cancel) { c.TimeInForce = tif })
			}
		}
		refuse("post only good till cancel", order.ErrUnsupportedTimeInForce, func(c *order.Cancel) { c.TimeInForce = order.GoodTillCancel | order.PostOnly })
		for marginType := margin.Type(1); marginType != 0; marginType <<= 1 {
			if marginType != margin.NoMargin {
				refuse(fmt.Sprintf("margin type %s %d", marginType, marginType), margin.ErrMarginTypeUnsupported, func(c *order.Cancel) { c.MarginType = marginType })
			}
		}
		for side := order.Side(1); side != 0; side <<= 1 {
			if side&(order.Buy|order.Bid|order.Long|order.Sell|order.Ask|order.Short|order.AnySide) == 0 {
				refuse(fmt.Sprintf("side %s %d", side, side), order.ErrSideIsInvalid, func(c *order.Cancel) { c.Side = side })
			}
		}
		refuse("both sides", order.ErrSideIsInvalid, func(c *order.Cancel) { c.Side = order.Buy | order.Sell })
		for orderType := order.Type(1); orderType != 0; orderType <<= 1 {
			if orderType != order.AnyType {
				refuse(fmt.Sprintf("type %s %d", orderType, orderType), order.ErrUnsupportedOrderType, func(c *order.Cancel) { c.Type = orderType })
			}
		}
		refuse("stop limit type", order.ErrUnsupportedOrderType, func(c *order.Cancel) { c.Type = order.StopLimit })

		for side, exp := range map[order.Side][]string{order.AnySide: {"B1", "B2"}, order.Buy: {"B1"}, order.Bid: {"B1"}, order.Long: {"B1"}, order.Sell: {"B2"}, order.Ask: {"B2"}, order.Short: {"B2"}} {
			t.Run("accepted for "+side.String(), func(t *testing.T) {
				t.Parallel()
				ex, sent := newMockExchange(t, reply)
				cancel := accepted
				cancel.Side = side
				_, err := ex.CancelAllOrders(t.Context(), &cancel)
				require.NoError(t, err, "CancelAllOrders must not error")
				requests := sent()
				require.Len(t, requests, len(exp)+1, "the pair must be listed once and only its orders on the side given cancelled")
				for i := range exp {
					assert.Equal(t, exp[i], requests[i+1].Get("order_id"), "each of those orders should be cancelled")
				}
			})
		}
	})

	for _, tc := range []struct {
		name          string
		cancel        order.Cancel
		refuse        []string
		refuseList    string
		cancellations []string
	}{
		{name: "every enabled pair", cancellations: []string{"bid BTC-KRW B1", "ask BTC-KRW B2", "ask ETH-KRW E1", "ask ETH-BTC E2"}},
		{name: "one pair", cancel: order.Cancel{Pair: testPair}, cancellations: []string{"bid BTC-KRW B1", "ask BTC-KRW B2"}},
		{name: "one side", cancel: order.Cancel{Side: order.Sell}, cancellations: []string{"ask BTC-KRW B2", "ask ETH-KRW E1", "ask ETH-BTC E2"}},
		{name: "buy orders", cancel: order.Cancel{Side: order.Buy}, cancellations: []string{"bid BTC-KRW B1"}},
		{name: "one pair's buy orders", cancel: order.Cancel{Pair: testPair, Side: order.Buy}, cancellations: []string{"bid BTC-KRW B1"}},
		{name: "pair quoted in BTC in lower case", cancel: order.Cancel{Pair: currency.NewPair(currency.ETH, currency.BTC).Lower()}, cancellations: []string{"ask ETH-BTC E2"}},
		{name: "refused cancellation", refuse: []string{"B2"}, cancellations: []string{"bid BTC-KRW B1", "ask BTC-KRW B2", "ask ETH-KRW E1", "ask ETH-BTC E2"}},
		{name: "refused cancellations before others", refuse: []string{"B1", "B2"}, cancellations: []string{"bid BTC-KRW B1", "ask BTC-KRW B2", "ask ETH-KRW E1", "ask ETH-BTC E2"}},
		{name: "refused list", cancel: order.Cancel{Pair: testPair}, refuseList: "BTC-KRW"},
		{name: "refused list after a refused cancellation", refuse: []string{"B1"}, refuseList: "ETH-KRW", cancellations: []string{"bid BTC-KRW B1", "ask BTC-KRW B2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newMockExchange(t, func(params url.Values) string {
				if params.Get("endpoint") == "/trade/cancel" {
					if slices.Contains(tc.refuse, params.Get("order_id")) {
						return `{"status":"5600","message":"주문이 취소되었습니다."}`
					}
					return `{"status":"0000"}`
				}
				switch params.Get("order_currency") + "-" + params.Get("payment_currency") {
				case tc.refuseList:
					return `{"status":"5300","message":"Invalid Apikey"}`
				case "BTC-KRW":
					return `{"status":"0000","data":[` + mockOrder("BTC", "B1", "bid") + `,` + mockOrder("BTC", "B2", "ask") + `]}`
				case "ETH-KRW":
					return `{"status":"0000","data":[` + mockOrder("ETH", "E1", "ask") + `]}`
				case "ETH-BTC":
					return `{"status":"0000","data":[{"order_currency":"ETH","payment_currency":"BTC","order_id":"E2","order_date":"1571728739360570","type":"ask","units":"5.0","units_remaining":"3.0","price":"0.032475","stp_type":"cancel_taker"}]}`
				default:
					return `{"status":"5600","message":"거래 진행중인 내역이 존재하지 않습니다."}`
				}
			})
			pairs := currency.Pairs{currency.NewPair(currency.XRP, currency.KRW), testPair, currency.NewPair(currency.ETH, currency.KRW), currency.NewPair(currency.ETH, currency.BTC)}
			sharedtestvalues.SetupCurrencyPairsForExchangeAsset(t, ex, asset.Spot, pairs...)
			require.NoError(t, ex.SetPairs(pairs, asset.Spot, true), "SetPairs must not error")
			if !tc.cancel.Pair.IsEmpty() {
				pairs = currency.Pairs{tc.cancel.Pair}
			}

			resp, err := ex.CancelAllOrders(t.Context(), &tc.cancel)
			if tc.refuseList != "" {
				assert.EqualError(t, err, "sendAuthenticatedAPIRequest error code: 5300 message:Invalid Apikey", "CancelAllOrders should return the refused list's error")
			} else {
				require.NoError(t, err, "CancelAllOrders must not error")
			}
			var lists, expLists []url.Values
			var cancellations []string
			for _, params := range sent() {
				if params.Get("endpoint") == "/trade/cancel" {
					cancellations = append(cancellations, params.Get("type")+" "+params.Get("order_currency")+"-"+params.Get("payment_currency")+" "+params.Get("order_id"))
					continue
				}
				lists = append(lists, params)
			}
			for _, pair := range pairs {
				base, quote := pair.Base.Upper().String(), pair.Quote.Upper().String()
				expLists = append(expLists, url.Values{"endpoint": {"/info/orders"}, "order_currency": {base}, "payment_currency": {quote}, "count": {"1000"}})
				if base+"-"+quote == tc.refuseList {
					break
				}
			}
			assert.Equal(t, expLists, lists, "each pair should be listed once, whole and for as many orders as Bithumb lists")
			assert.ElementsMatch(t, tc.cancellations, cancellations, "every matching order should be cancelled once with its own details")
			expStatus := make(map[string]string)
			for _, id := range tc.refuse {
				expStatus[id] = "sendAuthenticatedAPIRequest error code: 5600 message:주문이 취소되었습니다."
			}
			assert.Equal(t, expStatus, resp.Status, "only the refused cancellations should be reported, each with its reason")
		})
	}

	t.Run("spot disabled", func(t *testing.T) {
		t.Parallel()
		ex, _ := newMockExchange(t, func(url.Values) string { return `{"status":"0000"}` })
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
		_, err := ex.CancelAllOrders(t.Context(), new(order.Cancel))
		require.ErrorIs(t, err, asset.ErrNotEnabled, "CancelAllOrders must return the error of reading the enabled pairs")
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

		resp, err := e.CancelAllOrders(t.Context(), orderCancellation)
		require.NoError(t, err, "CancelAllOrders must not error")

		assert.Emptyf(t, resp.Status, "%v orders failed to cancel", len(resp.Status))
	})

	full := make([]string, 1000)
	for i := range full {
		full[i] = "BTC" + strconv.Itoa(i)
	}
	for _, tc := range []struct {
		name          string
		cancel        order.Cancel
		btc, eth      int
		cancellations []string
		err           string
	}{
		{name: "list with room for another order", cancel: order.Cancel{Side: order.Buy}, btc: 999, eth: 1, cancellations: []string{"ETH buy"}},
		{name: "full list", btc: 1000, eth: 1, cancellations: append(slices.Clone(full), "ETH buy"), err: errMoreOpenOrders.Error() + ": BTC-KRW"},
		{name: "full list of the pair given, with no order on that side", cancel: order.Cancel{Pair: testPair, Side: order.Buy}, btc: 1000, err: errMoreOpenOrders.Error() + ": BTC_KRW"},
		{name: "lists of 1,000 and 1,001 orders", cancel: order.Cancel{Side: order.Buy}, btc: 1000, eth: 1001, cancellations: []string{"ETH buy"}, err: errMoreOpenOrders.Error() + ": BTC-KRW, " + errMoreOpenOrders.Error() + ": ETH-KRW"},
		{name: "full list before a refused one", cancel: order.Cancel{Side: order.Sell}, btc: 1000, eth: -1, cancellations: full, err: errMoreOpenOrders.Error() + ": BTC-KRW, sendAuthenticatedAPIRequest error code: 5300 message:Invalid Apikey"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listed := map[string]int{"BTC": tc.btc, "ETH": tc.eth}
			ex, sent := newMockExchange(t, func(params url.Values) string {
				coin := params.Get("order_currency")
				switch {
				case params.Get("endpoint") == "/trade/cancel":
					return `{"status":"5600","message":"주문이 취소되었습니다."}`
				case listed[coin] < 0:
					return `{"status":"5300","message":"Invalid Apikey"}`
				}
				orders := make([]string, listed[coin])
				for i := range orders {
					orders[i] = mockOrder(coin, coin+strconv.Itoa(i), "ask")
				}
				if coin == "ETH" {
					orders[len(orders)-1] = mockOrder(coin, "ETH buy", "bid")
				}
				return `{"status":"0000","data":[` + strings.Join(orders, ",") + `]}`
			})
			require.NoError(t, ex.SetPairs(currency.Pairs{testPair, currency.NewPair(currency.ETH, currency.KRW)}, asset.Spot, true), "SetPairs must not error")
			resp, err := ex.CancelAllOrders(t.Context(), &tc.cancel)
			var cancellations []string
			for _, params := range sent() {
				if params.Get("endpoint") == "/trade/cancel" {
					cancellations = append(cancellations, params.Get("order_id"))
				}
			}
			assert.Equal(t, tc.cancellations, cancellations, "one cancellation request should be sent for each matching order, in the order listed")
			assert.Len(t, resp.Status, len(tc.cancellations), "each refused cancellation should still be reported")
			if tc.err == "" {
				require.NoError(t, err, "CancelAllOrders must not error")
				return
			}
			require.ErrorIs(t, err, errMoreOpenOrders, "CancelAllOrders must say that more orders may be open")
			assert.EqualError(t, err, tc.err, "the error should name each pair with a full list and keep a refused list's error")
		})
	}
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
