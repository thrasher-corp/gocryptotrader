package btcmarkets

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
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
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
)

var e *Exchange

// Please supply your own keys here to do better tests
const canManipulateRealOrders = false

var apiCredentials = &accounts.Credentials{
	Key:    "",
	Secret: "",
}

var spotTestPair = currency.NewPair(currency.BTC, currency.AUD).Format(currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter})

func TestMain(m *testing.M) {
	e = new(Exchange)
	if err := testexch.Setup(e); err != nil {
		log.Fatalf("BTCMarkets Setup error: %s", err)
	}

	if apiCredentials.Key != "" && apiCredentials.Secret != "" {
		e.API.AuthenticatedSupport = true
		e.API.AuthenticatedWebsocketSupport = true
		e.SetCredentials(apiCredentials)
	}

	os.Exit(m.Run())
}

func TestGetMarkets(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarkets(t.Context())
	if err != nil {
		t.Error("GetTicker() error", err)
	}
}

func TestGetTicker(t *testing.T) {
	t.Parallel()
	_, err := e.GetTicker(t.Context(), spotTestPair.String())
	assert.NoError(t, err, "GetTicker should not error")
}

func TestGetTrades(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		before      int64
		after       int64
		limit       int64
		expectedErr error
	}{
		{
			name:  "No pagination",
			limit: 5,
		},
		{
			name:   "Before cursor",
			before: 78234976,
		},
		{
			name:  "After cursor",
			after: 78234876,
		},
		{
			name:        "Both cursors",
			before:      78234976,
			after:       78234876,
			expectedErr: errConflictingPaginationCursors,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetTrades(t.Context(), spotTestPair.String(), tc.before, tc.after, tc.limit)
			if tc.expectedErr != nil {
				assert.ErrorIs(t, err, tc.expectedErr, "GetTrades should error correctly")
				return
			}
			assert.NoError(t, err, "GetTrades should not error")
		})
	}
}

func TestGetOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderbook(t.Context(), spotTestPair.String(), 2)
	assert.NoError(t, err, "GetOrderbook should not error")
}

func TestGetMarketCandles(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarketCandles(t.Context(), spotTestPair.String(), "1h", time.Now().UTC().Add(-time.Hour*24), time.Now().UTC(), -1, -1, -1)
	assert.NoError(t, err, "GetMarketCandles should not error")
}

func TestGetTickers(t *testing.T) {
	t.Parallel()
	pairs := currency.Pairs{spotTestPair, currency.NewPair(currency.LTC, currency.AUD)}
	_, err := e.GetTickers(t.Context(), pairs)
	assert.NoError(t, err, "GetTickers should not error")
}

func TestGetMultipleOrderbooks(t *testing.T) {
	t.Parallel()
	marketIDs := []string{spotTestPair.String(), "LTC-AUD", "ETH-AUD"}
	_, err := e.GetMultipleOrderbooks(t.Context(), marketIDs)
	assert.NoError(t, err, "GetMultipleOrderbooks should not error")
}

func TestGetCurrentServerTime(t *testing.T) {
	t.Parallel()
	_, err := e.GetCurrentServerTime(t.Context())
	assert.NoError(t, err, "GetCurrentServerTime should not error")
}

func TestWrapperGetServerTime(t *testing.T) {
	t.Parallel()
	st, err := e.GetServerTime(t.Context(), asset.Spot)
	require.NoError(t, err)

	if st.IsZero() {
		t.Fatal("expected a time")
	}
}

func TestGetAccountBalance(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetAccountBalance(t.Context())
	if err != nil {
		t.Error(err)
	}
}

func TestGetTradingFees(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetTradingFees(t.Context())
	if err != nil {
		t.Error(err)
	}
}

func TestGetTradeHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetTradeHistory(t.Context(), spotTestPair.String(), "", -1, -1, 1)
	assert.NoError(t, err, "GetTradeHistory should not error")
}

func TestGetTradeByID(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetTradeByID(t.Context(), "4712043732")
	if err != nil {
		t.Error(err)
	}
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	t.Run("client order identifier on the wire", func(t *testing.T) {
		t.Parallel()
		client := &http.Client{Transport: clientOrderIDTransport{t: t}}

		h := new(Exchange)
		require.NoError(t, testexch.Setup(h), "exchange must initialise")
		h.SkipAuthCheck = true
		h.SetCredentials(&accounts.Credentials{Key: "key", Secret: "c2VjcmV0", ClientID: "account"})
		require.NoError(t, h.SetHTTPClient(client), "mock HTTP client must install")
		require.NoError(t, h.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), "http://unused.invalid"), "mock endpoint must install")

		submission := &order.Submit{Exchange: h.Name, Pair: currency.NewPair(currency.BTC, currency.AUD), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 100, Amount: 1, ClientID: "account", ClientOrderID: "4242"}
		response, err := h.SubmitOrder(t.Context(), submission)
		require.NoError(t, err, "order must accept the dedicated client order ID")
		assert.Equal(t, "4242", response.ClientOrderID, "response should retain the client order ID")
		assert.Equal(t, "account", submission.ClientID, "submission should retain its account identifier")
	})

	_, err := e.SubmitOrder(t.Context(), &order.Submit{
		Exchange:    e.Name,
		Price:       100,
		Amount:      1,
		Type:        order.TrailingStop,
		AssetType:   asset.Spot,
		Side:        order.Bid,
		Pair:        currency.NewPair(currency.BTC, currency.AUD),
		TimeInForce: order.PostOnly,
	})
	require.ErrorIs(t, err, order.ErrTypeIsInvalid)

	_, err = e.SubmitOrder(t.Context(), &order.Submit{
		Exchange:    e.Name,
		Price:       100,
		Amount:      1,
		Type:        order.Limit,
		AssetType:   asset.Spot,
		Side:        order.AnySide,
		Pair:        currency.NewPair(currency.BTC, currency.AUD),
		TimeInForce: order.PostOnly,
	})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	_, err = e.SubmitOrder(t.Context(), &order.Submit{
		Exchange:    e.Name,
		Price:       100,
		Amount:      1,
		Type:        order.Limit,
		AssetType:   asset.Spot,
		Side:        order.Bid,
		Pair:        currency.NewPair(currency.BTC, currency.AUD),
		TimeInForce: order.PostOnly,
	})
	if err != nil {
		t.Error(err)
	}
}

func TestNewOrder(t *testing.T) {
	t.Parallel()
	t.Run("decoded response", func(t *testing.T) {
		t.Parallel()
		h := new(Exchange)
		require.NoError(t, testexch.Setup(h), "exchange must initialise")
		h.SkipAuthCheck = true
		h.SetCredentials(&accounts.Credentials{Key: "key", Secret: "secret"})
		require.NoError(t, h.SetHTTPClient(&http.Client{Transport: clientOrderIDTransport{t: t}}), "mock client must install")
		response, err := h.NewOrder(t.Context(), 100, 1, 0, 0, "BTC-AUD", limit, bidSide, "", "", "4242", false)
		require.NoError(t, err, "successful order must decode")
		assert.Equal(t, "server-order", response.OrderID, "decoded order ID should be returned after the request finishes")
	})

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	_, err := e.NewOrder(t.Context(), 100, 1, 0, 0, spotTestPair.String(), limit, bidSide, "", "", "", true)
	assert.NoError(t, err, "NewOrder should not error")
}

func TestGetOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetOrders(t.Context(), "", -1, -1, 2, false)
	assert.NoError(t, err, "GetOrders should not error")
	_, err = e.GetOrders(t.Context(), spotTestPair.String(), -1, -1, -1, true)
	assert.NoError(t, err, "GetOrders should not error")
}

func TestCancelOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	pairs := []string{spotTestPair.String(), spotTestPair.String()}
	_, err := e.CancelAllOpenOrdersByPairs(t.Context(), pairs)
	assert.NoError(t, err, "CancelAllOpenOrdersByPairs should not error")
}

func TestFetchOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.FetchOrder(t.Context(), "4477045999")
	if err != nil {
		t.Error(err)
	}
	_, err = e.FetchOrder(t.Context(), "696969")
	if err == nil {
		t.Error(err)
	}
}

func TestRemoveOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	_, err := e.RemoveOrder(t.Context(), "")
	if err != nil {
		t.Error(err)
	}
}

func TestListWithdrawals(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.ListWithdrawals(t.Context(), -1, -1, -1)
	if err != nil {
		t.Error(err)
	}
}

func TestGetWithdrawal(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetWithdrawal(t.Context(), "4477381751")
	if err != nil {
		t.Error(err)
	}
}

func TestListDeposits(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.ListDeposits(t.Context(), -1, -1, -1)
	if err != nil {
		t.Error(err)
	}
}

func TestGetDeposit(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetDeposit(t.Context(), "4476769607")
	if err != nil {
		t.Error(err)
	}
}

func TestListTransfers(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.ListTransfers(t.Context(), -1, -1, -1)
	if err != nil {
		t.Error(err)
	}
}

func TestGetTransfer(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetTransfer(t.Context(), "4476769607")
	if err != nil {
		t.Error(err)
	}
	_, err = e.GetTransfer(t.Context(), "6969696")
	if err == nil {
		t.Error("expected an error due to invalid transferID")
	}
}

func TestFetchDepositAddress(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.FetchDepositAddress(t.Context(), currency.XRP, -1, -1, -1)
	if err != nil {
		t.Error(err)
	}
	_, err = e.FetchDepositAddress(t.Context(), currency.NewCode("MOOCOW"), -1, -1, -1)
	if err != nil {
		t.Error("expected an error due to invalid assetID")
	}
}

func TestGetWithdrawalFees(t *testing.T) {
	t.Parallel()
	_, err := e.GetWithdrawalFees(t.Context())
	if err != nil {
		t.Error(err)
	}
}

func TestListAssets(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.ListAssets(t.Context())
	if err != nil {
		t.Error(err)
	}
}

func TestGetTransactions(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetTransactions(t.Context(), "", -1, -1, -1)
	if err != nil {
		t.Error(err)
	}
}

func TestCreateNewReport(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.CreateNewReport(t.Context(), "TransactionReport", "json")
	if err != nil {
		t.Error(err)
	}
}

func TestGetReport(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetReport(t.Context(), "1kv38epne5v7lek9f18m60idg6")
	if err != nil {
		t.Error(err)
	}
}

func TestRequestWithdraw(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	_, err := e.RequestWithdraw(t.Context(), "BTC", 1, "sdjflajdslfjld", "", "", "", "")
	assert.Error(t, err, "RequestWithdraw should error due to invalid toAddress")
}

func TestBatchPlaceCancelOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	var temp []PlaceBatch
	o := PlaceBatch{
		MarketID:  spotTestPair.String(),
		Amount:    11000,
		Price:     1,
		OrderType: order.Limit.String(),
		Side:      order.Bid.String(),
	}
	_, err := e.BatchPlaceCancelOrders(t.Context(), nil, append(temp, o))
	if err != nil {
		t.Error(err)
	}
}

func TestGetBatchTrades(t *testing.T) {
	t.Parallel()
	t.Run("returns the orders asked for with their client order IDs", func(t *testing.T) {
		t.Parallel()
		ex := orderExchange(t, orderReply("1", "Bid", "Limit", "100.12", "1.034", "Placed"), orderReply("2", "Ask", "Stop Limit", "90", "0.517", "Partially Matched"))
		got, err := ex.GetBatchTrades(t.Context(), []string{"2"})
		require.NoError(t, err, "GetBatchTrades must not error")
		assert.Equal(t, BatchTradeResponse{Orders: []BatchPlaceData{{
			OrderID: "2", ClientOrderID: "mine-2", MarketID: spotTestPair, Side: "Ask", Type: "Stop Limit", CreationTime: orderCreated(2), Price: 90, Amount: 1.034, OpenAmount: 0.517, Status: "Partially Matched",
		}}}, got, "GetBatchTrades should decode the order")
	})
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		_, err := e.GetBatchTrades(t.Context(), []string{"4477045999", "4477381751", "4476769607"})
		assert.NoError(t, err, "GetBatchTrades should not error")
	})
}

func TestCancelBatch(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	temp := []string{"4477045999", "4477381751", "4477381751"}
	_, err := e.CancelBatch(t.Context(), temp)
	if err != nil {
		t.Error(err)
	}
}

// orderReply returns an order for 1.034 BTC as BTC Markets sends it, created on the day of August 2019 its ID gives
func orderReply(id, side, orderType, price, open, status string) string {
	return fmt.Sprintf(`{"orderId":%q,"marketId":"BTC-AUD","side":%q,"type":%q,"creationTime":"2019-08-0%sT11:08:21.956000Z","price":%q,"amount":"1.034","openAmount":%q,"status":%q,"clientOrderId":"mine-%s"}`, id, side, orderType, id, price, open, status, id)
}

func orderCreated(id int) time.Time {
	return time.Date(2019, time.August, id, 11, 8, 21, 956000000, time.UTC)
}

// orderExchange returns an exchange whose account holds orders, each from orderReply. A lookup by either of its IDs sends an order as
// it is now, and a list sends a closed one as it was placed, as BTC Markets lists open orders only
func orderExchange(t *testing.T, orders ...string) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	ex.SkipAuthCheck = true
	ex.SetCredentials(&accounts.Credentials{Key: "key", Secret: "c2VjcmV0"})
	closed := regexp.MustCompile(`"openAmount":"[^"]+","status":"(Fully Matched|Cancelled|Partially Cancelled|Failed|Lost)"`)
	require.NoError(t, ex.SetHTTPClient(standin.Client(func(r *http.Request) (standin.Reply, error) {
		endpoint, ids := path.Split(r.URL.Path)
		if endpoint == btcMarketsAPIVersion+"/" {
			list := closed.ReplaceAllString(strings.Join(orders, ","), `"openAmount":"1.034","status":"Placed"`)
			return standin.Reply{Status: http.StatusOK, Body: "[" + list + "]"}, nil
		}
		found := strings.Join(slices.DeleteFunc(slices.Clone(orders), func(o string) bool {
			return !slices.ContainsFunc(strings.Split(ids, ","), func(id string) bool {
				return strings.Contains(o, `"orderId":`+strconv.Quote(id)) || strings.Contains(o, `"clientOrderId":`+strconv.Quote(id))
			})
		}), ",")
		if endpoint == btcMarketsAPIVersion+btcMarketsBatchOrders+"/" {
			found = `{"orders":[` + found + "]}"
		}
		return standin.Reply{Status: http.StatusOK, Body: found}, nil
	})), "SetHTTPClient must not error")
	return ex
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	t.Run("gives each closed order its own details", func(t *testing.T) {
		t.Parallel()
		ex := orderExchange(t,
			orderReply("1", "Bid", "Limit", "100.12", "0", "Fully Matched"),
			orderReply("2", "Ask", "Stop", "0", "0", "Fully Matched"),
			strings.Replace(orderReply("3", "Ask", "Stop Limit", "0.05", "1.034", "Cancelled"), "BTC-AUD", "ETH-BTC", 1),
		)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetOrderHistory must not error")
		price, amount := 100.12, 1.034
		assert.Equal(t, order.FilteredOrders{
			{
				Exchange: ex.Name, OrderID: "1", Pair: spotTestPair, AssetType: asset.Spot, Side: order.Bid, Type: order.Limit, Status: order.Filled,
				Price: price, Amount: amount, ExecutedAmount: amount, AverageExecutedPrice: price, Cost: price * amount, CostAsset: currency.AUD, Date: orderCreated(1), LastUpdated: orderCreated(1),
			},
			{
				Exchange: ex.Name, OrderID: "2", Pair: spotTestPair, AssetType: asset.Spot, Side: order.Ask, Type: order.Stop, Status: order.Filled,
				Amount: amount, ExecutedAmount: amount, CostAsset: currency.AUD, Date: orderCreated(2), LastUpdated: orderCreated(2),
			},
			{
				Exchange: ex.Name, OrderID: "3", Pair: currency.NewPairWithDelimiter("ETH", "BTC", currency.DashDelimiter), AssetType: asset.Spot, Side: order.Ask, Type: order.StopLimit, Status: order.Cancelled,
				Price: 0.05, Amount: amount, RemainingAmount: amount, CostAsset: currency.BTC, Date: orderCreated(3), LastUpdated: orderCreated(3),
			},
		}, orders, "GetOrderHistory should list no order with another's price, cost or time")
	})
	ex := orderExchange(t,
		orderReply("1", "Ask", "Limit", "100.12", "1.034", "Accepted"),
		orderReply("2", "Ask", "Limit", "100.12", "1.034", "Placed"),
		orderReply("3", "Ask", "Limit", "100.12", "0.517", "Partially Matched"),
		orderReply("4", "Ask", "Limit", "100.12", "0", "Fully Matched"),
		orderReply("5", "Ask", "Stop Limit", "90", "1.034", "Cancelled"),
		orderReply("6", "Ask", "Limit", "100.12", "0.517", "Partially Cancelled"),
		orderReply("7", "Bid", "Limit", "100.12", "1.034", "Failed"),
		orderReply("8", "Bid", "Limit", "100.12", "1.034", "Lost"),
	)
	for _, tc := range []struct {
		name      string
		side      order.Side
		orderType order.Type
		exp       []string
	}{
		{"every closed order", order.AnySide, order.AnyType, []string{"4", "5", "6", "7", "8"}},
		{"limit sells", order.Sell, order.Limit, []string{"4", "6"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: tc.side, Type: tc.orderType})
			require.NoError(t, err, "GetOrderHistory must not error")
			ids := make([]string, len(orders))
			for i := range orders {
				ids[i] = orders[i].OrderID
			}
			assert.Equal(t, tc.exp, ids, "GetOrderHistory should list the closed orders of the side and type asked for")
		})
	}
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		_, err := e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			Side:      order.Buy,
			AssetType: asset.Spot,
			Type:      order.AnyType,
		})
		assert.NoError(t, err, "GetOrderHistory should not error")
	})
}

func TestUpdateOrderbook(t *testing.T) {
	t.Parallel()
	cp := currency.NewPairWithDelimiter(currency.BTC.String(), currency.AUD.String(), "-")
	_, err := e.UpdateOrderbook(t.Context(), cp, asset.Spot)
	if err != nil {
		t.Error(err)
	}
}

func TestUpdateTicker(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")
	e.Name = t.Name()
	cp := currency.NewPairWithDelimiter(currency.BTC.String(), currency.AUD.String(), "-")
	_, err := e.UpdateTicker(t.Context(), cp, asset.Spot)
	if err != nil {
		t.Error(err)
	}
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()
	err := e.UpdateTickers(t.Context(), asset.Spot)
	if err != nil {
		t.Error(err)
	}
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	ex := orderExchange(t, orderReply("1", "Bid", "Limit", "100.12", "1.034", "Placed"), orderReply("2", "Ask", "Stop Limit", "90", "0.517", "Partially Matched"))
	buy := order.Detail{
		Exchange: ex.Name, OrderID: "1", Pair: spotTestPair, AssetType: asset.Spot, Side: order.Bid, Type: order.Limit, Status: order.Active,
		Price: 100.12, Amount: 1.034, RemainingAmount: 1.034, Date: orderCreated(1),
	}
	sell := order.Detail{
		Exchange: ex.Name, OrderID: "2", Pair: spotTestPair, AssetType: asset.Spot, Side: order.Ask, Type: order.StopLimit, Status: order.PartiallyFilled,
		Price: 90, Amount: 1.034, ExecutedAmount: 0.517, RemainingAmount: 0.517, Date: orderCreated(2),
	}
	for _, tc := range []struct {
		name, id  string
		pair      currency.Pair
		assetType asset.Item
		exp       order.Detail
	}{
		{"a buy by its order ID", "1", spotTestPair, asset.Spot, buy},
		{"a buy by its order ID, with another pair and asset", "1", currency.NewBTCUSD(), asset.Margin, buy},
		{"a sell by its order ID", "2", spotTestPair, asset.Spot, sell},
		{"a sell by its client order ID, with another pair and asset", "mine-2", currency.NewBTCUSD(), asset.Margin, sell},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			detail, err := ex.GetOrderInfo(t.Context(), tc.id, tc.pair, tc.assetType)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Equal(t, &tc.exp, detail, "GetOrderInfo should return the order as BTC Markets sends it, not as it was asked for")
		})
	}
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		_, err := e.GetOrderInfo(t.Context(), "4477045999", spotTestPair, asset.Spot)
		assert.NoError(t, err, "GetOrderInfo should not error")
	})
}

func TestOrderDetail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		side, orderType, status string
		exp                     order.Detail
	}{
		{"Bid", "Limit", "Accepted", order.Detail{Side: order.Bid, Type: order.Limit, Status: order.Active}},
		{"Ask", "Stop Limit", "Placed", order.Detail{Side: order.Ask, Type: order.StopLimit, Status: order.Active}},
		{"Bid", "Stop", "Partially Matched", order.Detail{Side: order.Bid, Type: order.Stop, Status: order.PartiallyFilled}},
		{"Ask", "Market", "Fully Matched", order.Detail{Side: order.Ask, Type: order.Market, Status: order.Filled}},
		{"Bid", "Take Profit", "Cancelled", order.Detail{Side: order.Bid, Type: order.TakeProfit, Status: order.Cancelled}},
		{"Ask", "Limit", "Partially Cancelled", order.Detail{Side: order.Ask, Type: order.Limit, Status: order.PartiallyCancelled}},
		{"Bid", "Market", "Failed", order.Detail{Side: order.Bid, Type: order.Market, Status: order.Rejected}},
		{"Middle", "Stop Limit", "Placed", order.Detail{Type: order.StopLimit, Status: order.Active}},
		{"Ask", "Iceberg", "Placed", order.Detail{Side: order.Ask, Status: order.Active}},
		{"Ask", "Limit", "Lost", order.Detail{Side: order.Ask, Type: order.Limit}},
		{"Middle", "Iceberg", "Lost", order.Detail{}},
	} {
		t.Run(tc.side+" "+tc.orderType+" "+tc.status, func(t *testing.T) {
			t.Parallel()
			exp := tc.exp
			exp.Exchange, exp.OrderID, exp.Pair, exp.AssetType, exp.Date = e.Name, "1", spotTestPair, asset.Spot, orderCreated(1)
			exp.Price, exp.Amount, exp.ExecutedAmount, exp.RemainingAmount = 100, 1.5, 1, 0.5
			got := e.orderDetail(&OrderData{
				OrderID: "1", MarketID: spotTestPair, Side: tc.side, Type: tc.orderType, CreationTime: orderCreated(1), Price: 100, Amount: 1.5, OpenAmount: 0.5, Status: tc.status,
			})
			assert.Equal(t, &exp, got, "orderDetail should name the order's side, type and status, or leave one it does not know unset")
		})
	}
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	ex := orderExchange(t,
		orderReply("1", "Bid", "Limit", "100.12", "1.034", "Placed"),
		orderReply("2", "Ask", "Limit", "100.12", "1.034", "Placed"),
		orderReply("3", "Ask", "Stop Limit", "90", "1.034", "Accepted"),
		orderReply("4", "Ask", "Stop", "0", "1.034", "Accepted"),
		orderReply("5", "Ask", "Take Profit", "0", "1.034", "Accepted"),
	)
	for _, tc := range []struct {
		name      string
		side      order.Side
		orderType order.Type
		exp       []string
	}{
		{"every order", order.AnySide, order.AnyType, []string{"1", "2", "3", "4", "5"}},
		{"buys", order.Buy, order.AnyType, []string{"1"}},
		{"limit sells", order.Sell, order.Limit, []string{"2"}},
		{"stop sells", order.Sell, order.Stop, []string{"3", "4"}},
		{"take profits", order.AnySide, order.TakeProfit, []string{"5"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{Pairs: currency.Pairs{spotTestPair}, AssetType: asset.Spot, Side: tc.side, Type: tc.orderType})
			require.NoError(t, err, "GetActiveOrders must not error")
			ids := make([]string, len(orders))
			for i := range orders {
				ids[i] = orders[i].OrderID
				assert.Equalf(t, asset.Spot, orders[i].AssetType, "order %s should be a spot order", ids[i])
			}
			assert.Equal(t, tc.exp, ids, "GetActiveOrders should list the orders of the side and type asked for")
		})
	}
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		_, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		assert.NoError(t, err, "GetActiveOrders should not error")
	})
}

func TestWsTicker(t *testing.T) {
	pressXToJSON := []byte(`{ "marketId": "BTC-AUD",
    "timestamp": "2019-04-08T18:56:17.405Z",
    "bestBid": "7309.12",
    "bestAsk": "7326.88",
    "lastPrice": "7316.81",
    "volume24h": "299.12936654",
    "messageType": "tick"
  }`)
	// Run in order so the invalid update is checked against the valid BTC-AUD ticker already in the shared store.
	for _, tc := range []struct {
		name    string
		payload []byte
		invalid bool
	}{
		{name: "stores ticker before relay", payload: pressXToJSON},
		{name: "rejects invalid ticker without relay", payload: []byte(strings.ReplaceAll(string(pressXToJSON), "7309.12", "7326.88")), invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "exchange must initialise")
			err := ex.wsHandleData(t.Context(), nil, tc.payload)
			if tc.invalid {
				require.ErrorIs(t, err, ticker.ErrBidEqualsAsk, "crossed ticker must fail processing")
				assert.Empty(t, ex.Websocket.DataHandler.C, "invalid ticker should not be relayed")
				return
			}
			require.NoError(t, err, "valid ticker must be processed")
			select {
			case data := <-ex.Websocket.DataHandler.C:
				relayed, ok := data.Data.(*ticker.Price)
				require.True(t, ok, "relay must receive a ticker")
				stored, err := ticker.GetTicker(ex.Name, spotTestPair, asset.Spot)
				require.NoError(t, err, "ticker must already exist in the shared store when relayed")
				assert.Equal(t, stored.Last, relayed.Last, "relay should match the processed ticker")
			default:
				t.Fatal("valid ticker must be relayed")
			}
		})
	}
}

func TestWSTrade(t *testing.T) {
	t.Parallel()

	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")
	fErrs := testexch.FixtureToDataHandlerWithErrors(t, "testdata/wsAllTrades.jsonl", func(ctx context.Context, raw []byte) error { return e.wsHandleData(ctx, nil, raw) })
	require.Equal(t, 2, len(fErrs), "Must get correct number of errors from wsHandleData")
	assert.ErrorIs(t, fErrs[0].Err, order.ErrSideIsInvalid, "Side.UnmarshalJSON errors should propagate correctly")
	assert.ErrorContains(t, fErrs[0].Err, "WRONG", "Side.UnmarshalJSON errors should propagate correctly")
	assert.ErrorIs(t, fErrs[1].Err, order.ErrSideIsInvalid, "wsHandleData errors should propagate correctly")
	assert.ErrorContains(t, fErrs[1].Err, "ANY", "wsHandleData errors should propagate correctly")
	e.Websocket.DataHandler.Close()

	exp := []trade.Data{
		{
			Exchange:     e.Name,
			CurrencyPair: currency.NewPairWithDelimiter("BTC", "AUD", currency.DashDelimiter),
			Timestamp:    time.Date(2025, 3, 13, 8, 27, 55, 691000000, time.UTC),
			Price:        131200.34,
			Amount:       0.00151228,
			Side:         order.Buy,
			TID:          "7006384466",
			AssetType:    asset.Spot,
		},
		{
			Exchange:     e.Name,
			CurrencyPair: currency.NewPairWithDelimiter("BTC", "AUD", currency.DashDelimiter),
			Timestamp:    time.Date(2025, 3, 13, 8, 28, 2, 273000000, time.UTC),
			Price:        131065.01,
			Amount:       0.05,
			Side:         order.Sell,
			TID:          "7006384467",
			AssetType:    asset.Spot,
		},
	}
	require.Len(t, e.Websocket.DataHandler.C, 2, "Must see correct number of trades")

	for resp := range e.Websocket.DataHandler.C {
		switch v := resp.Data.(type) {
		case trade.Data:
			i := 1 - len(e.Websocket.DataHandler.C)
			require.Equalf(t, exp[i], v, "Trade[%d] must be correct", i)
		case error:
			t.Error(v)
		default:
			t.Errorf("Unexpected type in DataHandler: %T(%s)", v, v)
		}
	}
}

func TestWsFundChange(t *testing.T) {
	pressXToJSON := []byte(`{
  "fundtransferId": 276811,
  "type": "Deposit",
  "status": "Complete",
  "timestamp": "2019-04-16T01:38:02.931Z",
  "amount": "0.001",
  "currency": "BTC",
  "fee": "0",
  "messageType": "fundChange"
}`)
	err := e.wsHandleData(t.Context(), nil, pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsOrderbookUpdate(t *testing.T) {
	pressXToJSON := []byte(`{ "marketId": "LTC-AUD",
    "snapshot": true,
    "timestamp": "2020-01-08T19:47:13.986Z",
    "snapshotId": 1578512833978000,
      "bids":
      [ [ "99.57", "0.55", 1 ],
        [ "97.62", "3.20", 2 ],
        [ "97.07", "0.9", 1 ],
        [ "96.7", "1.9", 1 ],
        [ "95.8", "7.0", 1 ] ],
      "asks":
        [ [ "100", "3.79", 3 ],
          [ "101", "6.32", 2 ] ],
      "messageType": "orderbookUpdate"
  }`)
	err := e.wsHandleData(t.Context(), nil, pressXToJSON)
	if err != nil {
		t.Error(err)
	}

	pressXToJSON = []byte(`  { "marketId": "LTC-AUD",
    "timestamp": "2020-01-08T19:47:24.054Z",
    "snapshotId": 1578512844045000,
    "bids":  [ ["99.81", "1.2", 1 ], ["95.8", "0", 0 ]],
    "asks": [ ["100", "3.2", 2 ] ],
    "messageType": "orderbookUpdate",
	"checksum": "2513007604"
  }`)
	err = e.wsHandleData(t.Context(), nil, pressXToJSON)
	if err != nil {
		t.Error(err)
	}

	// These cases share their serial parent with the package exchange.
	pair := currency.NewPairWithDelimiter("LTC", "AUD", currency.DashDelimiter)
	snapshot := []byte(`{"marketId":"LTC-AUD","snapshot":true,"timestamp":"2020-01-08T19:47:13.986Z","snapshotId":1578512833978000,"bids":[["99.57","0.55",1]],"asks":[["100","3.79",3]],"messageType":"orderbookUpdate"}`)
	update := []byte(`{"marketId":"LTC-AUD","timestamp":"2020-01-08T19:47:24.054Z","snapshotId":1578512844045000,"bids":[["99.81","1.2",1]],"asks":[],"messageType":"orderbookUpdate","checksum":"1"}`)
	restore := []byte(`{"marketId":"LTC-AUD","snapshot":true,"timestamp":"2020-01-08T19:47:25.000Z","snapshotId":1578512845000000,"bids":[["99.6","0.5",1]],"asks":[["100","3.79",3]],"messageType":"orderbookUpdate"}`)
	for _, tc := range []struct {
		side   string
		update []byte
	}{
		{side: "bid", update: update},
		{side: "ask", update: []byte(`{"marketId":"LTC-AUD","timestamp":"2020-01-08T19:47:24.054Z","snapshotId":1578512844045000,"bids":[],"asks":[["100.5","1.2",1]],"messageType":"orderbookUpdate","checksum":"1"}`)},
	} {
		t.Run("invalid "+tc.side+" update refreshes the pair on its connection", func(t *testing.T) {
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "exchange setup must succeed")
			ex.Name = t.Name()
			conn := newSubscriptionConnection(t, ex)
			require.NoError(t, conn.Subscriptions().Add(&subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsOrderbookUpdate, Asset: asset.Spot, Pairs: currency.Pairs{spotTestPair, pair}}), "connection must hold the grouped order book")
			require.NoError(t, conn.Subscriptions().Add(&subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: tick, Asset: asset.Spot, Pairs: currency.Pairs{pair}}), "connection must hold the pair's ticker")
			require.NoError(t, ex.wsHandleData(t.Context(), conn, snapshot), "snapshot must load")
			require.ErrorIs(t, ex.wsHandleData(t.Context(), conn, tc.update), orderbook.ErrOrderbookInvalid, "checksum mismatch must invalidate the book")
			require.Len(t, conn.messages, 2, "refresh must remove and re-add the pair")
			assert.Equal(t, removeSubscription, conn.messages[0].MessageType, "refresh should remove the pair first")
			assert.Equal(t, addSubscription, conn.messages[1].MessageType, "refresh should then re-add the pair")
			for _, msg := range conn.messages {
				assert.Equal(t, clientType, msg.ClientType, "refresh should send the API client type")
				assert.Equal(t, []string{wsOrderbookUpdate}, msg.Channels, "refresh should target the order book channel")
				assert.Equal(t, []string{pair.String()}, msg.MarketIDs, "refresh should target the invalid pair")
			}
			require.NoError(t, ex.wsHandleData(t.Context(), conn, restore), "later snapshot must load after the refresh")
			book, err := ex.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
			require.NoError(t, err, "later snapshot must restore the book")
			assert.Equal(t, int64(1578512845000000), book.LastUpdateID, "restored book should carry the later snapshot's ID")
			require.NotEmpty(t, book.Bids, "restored book must hold bids")
			assert.Equal(t, 99.6, book.Bids[0].Price, "restored book should hold the later snapshot's best bid")
		})
	}
	for _, tc := range []struct {
		name       string
		failOnSend int
	}{
		{name: "failed removal is reported", failOnSend: 1},
		{name: "failed re-add is reported", failOnSend: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "exchange setup must succeed")
			ex.Name = t.Name()
			conn := newSubscriptionConnection(t, ex)
			require.NoError(t, ex.wsHandleData(t.Context(), conn, snapshot), "snapshot must load")
			conn.sendErrors = map[int]error{tc.failOnSend: io.ErrClosedPipe}
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), conn, update), io.ErrClosedPipe, "failed refresh should be reported")
		})
	}
	t.Run("full relay does not refresh a loaded book", func(t *testing.T) {
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "exchange setup must succeed")
		ex.Name = t.Name()
		for range cap(ex.Websocket.DataHandler.C) {
			require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), nil), "prefilling the relay must not error")
		}
		conn := newSubscriptionConnection(t, ex)
		err := ex.wsHandleData(t.Context(), conn, snapshot)
		assert.Error(t, err, "full relay should be reported")
		assert.NotErrorIs(t, err, orderbook.ErrOrderbookInvalid, "full relay should leave the book valid")
		assert.Empty(t, conn.messages, "a loaded book should not be refreshed")
		_, err = ex.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
		assert.NoError(t, err, "loaded book should stay readable")
	})
}

func TestWsHeartbeats(t *testing.T) {
	pressXToJSON := []byte(`{
  "messageType": "error",
  "code": 3,
  "message": "invalid channel names"
}`)
	err := e.wsHandleData(t.Context(), nil, pressXToJSON)
	if err == nil {
		t.Error("expected error")
	}

	pressXToJSON = []byte(`{ 
"messageType": "error",
"code": 3,
"message": "invalid marketIds"
}`)
	err = e.wsHandleData(t.Context(), nil, pressXToJSON)
	if err == nil {
		t.Error("expected error")
	}

	pressXToJSON = []byte(`{ 
"messageType": "error",
"code": 1,
"message": "authentication failed. invalid key"
}`)
	err = e.wsHandleData(t.Context(), nil, pressXToJSON)
	if err == nil {
		t.Error("expected error")
	}
}

func TestWsOrders(t *testing.T) {
	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{
		Key:    "testkey",
		Secret: base64.StdEncoding.EncodeToString([]byte("testsecret")),
	})
	pressXToJSON := []byte(`{ 
	"orderId": 79003,
    "marketId": "BTC-AUD",
    "side": "Bid",
    "type": "Limit",
    "openVolume": "1",
    "status": "Placed",
    "triggerStatus": "",
    "trades": [],
    "timestamp": "2019-04-08T20:41:19.339Z",
    "messageType": "orderChange"
  }`)
	err := e.wsHandleData(ctx, nil, pressXToJSON)
	if err != nil {
		t.Error(err)
	}

	pressXToJSON = []byte(` { 
	"orderId": 79033,
    "marketId": "BTC-AUD",
    "side": "Bid",
    "type": "Limit",
    "openVolume": "0",
    "status": "Fully Matched",
    "triggerStatus": "",
    "trades": [{
               "tradeId":31727,
               "price":"0.1634",
               "volume":"10",
               "fee":"0.001",
               "liquidityType":"Taker"
             }],
    "timestamp": "2019-04-08T20:50:39.658Z",
    "messageType": "orderChange"
  }`)
	err = e.wsHandleData(ctx, nil, pressXToJSON)
	if err != nil {
		t.Error(err)
	}

	pressXToJSON = []byte(` { 
	"orderId": 79003,
    "marketId": "BTC-AUD",
    "side": "Bid",
    "type": "Limit",
    "openVolume": "1",
    "status": "Cancelled",
    "triggerStatus": "",
    "trades": [],
    "timestamp": "2019-04-08T20:41:41.857Z",
    "messageType": "orderChange"
  }`)
	err = e.wsHandleData(ctx, nil, pressXToJSON)
	if err != nil {
		t.Error(err)
	}

	pressXToJSON = []byte(`  { 
	"orderId": 79003,
    "marketId": "BTC-AUD",
    "side": "Bid",
    "type": "Limit",
    "openVolume": "1",
    "status": "Partially Matched",
    "triggerStatus": "",
    "trades": [{
               "tradeId":31927,
               "price":"0.1634",
               "volume":"5",
               "fee":"0.001",
               "liquidityType":"Taker"
             }],
	"timestamp": "2019-04-08T20:41:41.857Z",
    "messageType": "orderChange"
  }`)
	err = e.wsHandleData(ctx, nil, pressXToJSON)
	if err != nil {
		t.Error(err)
	}

	pressXToJSON = []byte(` { 
	"orderId": 7903,
    "marketId": "BTC-AUD",
    "side": "Bid",
    "type": "Limit",
    "openVolume": "1.2",
    "status": "Placed",
    "triggerStatus": "Triggered",
    "trades": [],
    "timestamp": "2019-04-08T20:41:41.857Z",
    "messageType": "orderChange"
  }`)
	err = e.wsHandleData(ctx, nil, pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	_, err := e.GetHistoricCandles(t.Context(), spotTestPair, asset.Spot, kline.OneHour, time.Now().Add(-time.Hour*24), time.Now())
	assert.NoError(t, err, "GetHistoricCandles should not error")
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	_, err := e.GetHistoricCandlesExtended(t.Context(), spotTestPair, asset.Spot, kline.OneHour, time.Now().AddDate(0, 0, -1), time.Now())
	assert.NoError(t, err, "GetHistoricCandlesExtended should not error")
}

func TestFormatExchangeKlineInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		interval kline.Interval
		output   string
	}{
		{
			kline.OneMin,
			"1m",
		},
		{
			kline.OneDay,
			"1d",
		},
	} {
		t.Run(tc.interval.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.output, e.FormatExchangeKlineInterval(tc.interval))
		})
	}
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetRecentTrades(t.Context(), spotTestPair, asset.Spot)
	assert.NoError(t, err, "GetRecentTrades should not error")
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetHistoricTrades(t.Context(), spotTestPair, asset.Spot, time.Now().Add(-time.Minute*15), time.Now())
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported)
}

func TestOrderbookChecksum(t *testing.T) {
	b := &orderbook.Book{
		Asks: orderbook.Levels{
			{Price: 0.3965, Amount: 44149.815},
			{Price: 0.3967, Amount: 16000.0},
		},
		Bids: orderbook.Levels{
			{Price: 0.396, Amount: 51.0},
			{Price: 0.396, Amount: 25.0},
			{Price: 0.3958, Amount: 18570.0},
		},
	}
	require.Equal(t, uint32(3802968298), orderbookChecksum(b))
}

func TestTrim(t *testing.T) {
	testCases := []struct {
		Value    float64
		Expected string
	}{
		{Value: 0.1234, Expected: "1234"},
		{Value: 0.00001234, Expected: "1234"},
		{Value: 32.00001234, Expected: "3200001234"},
		{Value: 0, Expected: ""},
		{Value: 0.0, Expected: ""},
		{Value: 1.0, Expected: "1"},
		{Value: 0.3965, Expected: "3965"},
		{Value: 16000.0, Expected: "16000"},
		{Value: 0.0019, Expected: "19"},
		{Value: 1.01, Expected: "101"},
	}

	for _, tt := range testCases {
		t.Run("", func(t *testing.T) {
			received := trim(tt.Value)
			if received != tt.Expected {
				t.Fatalf("received: %v but expected: %v", received, tt.Expected)
			}
		})
	}
}

func TestFormatOrderType(t *testing.T) {
	t.Parallel()
	_, err := e.formatOrderType(0)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid)

	r, err := e.formatOrderType(order.Limit)
	require.NoError(t, err)

	if r != limit {
		t.Fatal("unexpected value")
	}

	r, err = e.formatOrderType(order.Market)
	require.NoError(t, err)

	if r != market {
		t.Fatal("unexpected value")
	}

	r, err = e.formatOrderType(order.StopLimit)
	require.NoError(t, err)

	if r != stopLimit {
		t.Fatal("unexpected value")
	}

	r, err = e.formatOrderType(order.Stop)
	require.NoError(t, err)

	if r != stop {
		t.Fatal("unexpected value")
	}

	r, err = e.formatOrderType(order.TakeProfit)
	require.NoError(t, err)

	if r != takeProfit {
		t.Fatal("unexpected value")
	}
}

func TestFormatOrderSide(t *testing.T) {
	t.Parallel()
	_, err := e.formatOrderSide(255)
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	f, err := e.formatOrderSide(order.Bid)
	require.NoError(t, err)

	if f != bidSide {
		t.Fatal("unexpected value")
	}

	f, err = e.formatOrderSide(order.Ask)
	require.NoError(t, err)

	if f != askSide {
		t.Fatal("unexpected value")
	}
}

func TestGetTimeInForce(t *testing.T) {
	t.Parallel()
	f := e.getTimeInForce(&order.Submit{})
	require.Empty(t, f)

	f = e.getTimeInForce(&order.Submit{TimeInForce: order.ImmediateOrCancel})
	require.Equal(t, "IOC", f)

	f = e.getTimeInForce(&order.Submit{TimeInForce: order.FillOrKill})
	assert.Equal(t, "FOK", f)
}

func TestReplaceOrder(t *testing.T) {
	t.Parallel()
	_, err := e.ReplaceOrder(t.Context(), "", "bro", 0, 0)
	require.ErrorIs(t, err, errInvalidAmount)

	_, err = e.ReplaceOrder(t.Context(), "", "bro", 1, 0)
	require.ErrorIs(t, err, errInvalidAmount)

	_, err = e.ReplaceOrder(t.Context(), "", "bro", 1, 1)
	require.ErrorIs(t, err, errIDRequired)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	_, err = e.ReplaceOrder(t.Context(), "8207096301", "bruh", 100000, 0.001)
	require.NoError(t, err)
}

func TestWrapperModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.ModifyOrder(t.Context(), &order.Modify{})
	require.ErrorIs(t, err, order.ErrPairIsEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)

	mo, err := e.ModifyOrder(t.Context(), &order.Modify{
		Pair:          currency.NewPair(currency.BTC, currency.AUD),
		AssetType:     asset.Spot,
		Price:         100000,
		Amount:        0.001,
		OrderID:       "8207123461",
		ClientOrderID: "bruh3",
	})
	require.NoError(t, err)

	if mo == nil {
		t.Fatal("expected data return")
	}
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
				assert.Positive(t, l.MinimumBaseAmount, "MinimumBaseAmount should be positive")
			}
		})
	}
	t.Run("unsupported asset", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, e.UpdateOrderExecutionLimits(t.Context(), asset.Binary), asset.ErrNotSupported)
	})
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	_, err := e.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Spot)
	if err != nil {
		t.Error(err)
	}
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	_, err := e.CancelBatchOrders(t.Context(), []order.Cancel{
		{
			OrderID:   "1234",
			AssetType: asset.Spot,
			Pair:      currency.NewPair(currency.BTC, currency.AUD),
		},
	})
	if err != nil {
		t.Error(err)
	}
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

func TestGenerateSubscriptions(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")
	p := currency.Pairs{currency.NewPairWithDelimiter("BTC", "USD", "_"), currency.NewPairWithDelimiter("ETH", "BTC", "_")}
	require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, p, false))
	require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, p, true))
	e.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.True(t, e.Websocket.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints must return true")
	subs, err := e.generateSubscriptions(t.Context())
	require.NoError(t, err, "generateSubscriptions must not error")
	pairs, err := e.GetEnabledPairs(asset.Spot)
	require.NoError(t, err, "GetEnabledPairs must not error")
	exp := make(subscription.List, 0, len(e.Features.Subscriptions))
	for _, baseSub := range e.Features.Subscriptions {
		s := baseSub.Clone()
		if !s.Authenticated && s.Channel != subscription.HeartbeatChannel {
			s.Pairs = pairs
		}
		s.QualifiedChannel = channelName(s)
		exp = append(exp, s)
	}
	testsubs.EqualLists(t, exp, subs)
	assert.PanicsWithError(
		t,
		"subscription channel not supported: wibble",
		func() { channelName(&subscription.Subscription{Channel: "wibble"}) },
		"should panic on invalid channel",
	)
}

// clientOrderIDTransport captures requests in-process because the legacy sender hardcodes its URL.
type clientOrderIDTransport struct{ t *testing.T }

func (c clientOrderIDTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.t.Helper()
	var payload map[string]any
	require.NoError(c.t, json.NewDecoder(r.Body).Decode(&payload), "order payload must decode")
	assert.Equal(c.t, "4242", payload["clientOrderID"], "dedicated client order ID should reach BTC Markets")
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"orderId":"server-order"}`)), Request: r}, nil
}
