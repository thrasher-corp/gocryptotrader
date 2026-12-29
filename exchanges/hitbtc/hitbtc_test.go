package hitbtc

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
)

var (
	e          *Exchange
	wsSetupRan bool
)

// Please supply your own APIKEYS here for due diligence testing
const canManipulateRealOrders = false

var apiCredentials = &accounts.Credentials{
	Key:    "",
	Secret: "",
}

var spotPair = currency.NewBTCUSD().Format(currency.PairFormat{Uppercase: true})

func TestMain(m *testing.M) {
	e = new(Exchange)
	if err := testexch.Setup(e); err != nil {
		log.Fatalf("HitBTC Setup error: %s", err)
	}

	if apiCredentials.Key != "" && apiCredentials.Secret != "" {
		e.API.AuthenticatedSupport = true
		e.API.AuthenticatedWebsocketSupport = true
		e.SetCredentials(apiCredentials)
	}

	if err := e.UpdateTradablePairs(context.Background()); err != nil {
		log.Fatalf("HitBTC UpdateTradablePairs error: %s", err)
	}

	os.Exit(m.Run())
}

func TestGetOrderbook(t *testing.T) {
	_, err := e.GetOrderbook(t.Context(), spotPair.String(), 50)
	assert.NoError(t, err, "GetOrderbook should not error")
}

func TestGetTrades(t *testing.T) {
	_, err := e.GetTrades(t.Context(), spotPair.String(), "", "", 0, 0, 0, 0)
	assert.NoError(t, err, "GetTrades should not error")
}

func TestGetChartCandles(t *testing.T) {
	_, err := e.GetCandles(t.Context(), spotPair.String(), "", "D1", time.Now().Add(-24*time.Hour), time.Now())
	assert.NoError(t, err, "GetCandles should not error")
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()

	startTime := time.Now().Add(-time.Hour * 6)
	end := time.Now()
	_, err := e.GetHistoricCandles(t.Context(), spotPair, asset.Spot, kline.OneMin, startTime, end)
	assert.NoError(t, err, "GetHistoricCandles should not error")
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()

	startTime := time.Unix(1546300800, 0)
	end := time.Unix(1577836799, 0)
	_, err := e.GetHistoricCandlesExtended(t.Context(), spotPair, asset.Spot, kline.OneHour, startTime, end)
	assert.NoError(t, err, "GetHistoricCandlesExtended should not error")
}

func TestGetCurrencies(t *testing.T) {
	_, err := e.GetCurrencies(t.Context())
	if err != nil {
		t.Error("Test failed - HitBTC GetCurrencies() error", err)
	}
}

func setFeeBuilder() *exchange.FeeBuilder {
	return &exchange.FeeBuilder{
		Amount:              1,
		FeeType:             exchange.CryptocurrencyTradeFee,
		Pair:                currency.NewPair(currency.ETH, currency.BTC),
		PurchasePrice:       1,
		FiatCurrency:        currency.USD,
		BankTransactionType: exchange.WireTransfer,
	}
}

func TestGetFeeByTypeOfflineTradeFee(t *testing.T) {
	feeBuilder := setFeeBuilder()
	_, err := e.GetFeeByType(t.Context(), feeBuilder)
	if err != nil {
		t.Fatal(err)
	}
	if !sharedtestvalues.AreAPICredentialsSet(e) {
		if feeBuilder.FeeType != exchange.OfflineTradeFee {
			t.Errorf("Expected %v, received %v", exchange.OfflineTradeFee, feeBuilder.FeeType)
		}
	} else {
		if feeBuilder.FeeType != exchange.CryptocurrencyTradeFee {
			t.Errorf("Expected %v, received %v", exchange.CryptocurrencyTradeFee, feeBuilder.FeeType)
		}
	}
}

func TestUpdateTicker(t *testing.T) {
	pairs, err := currency.NewPairsFromStrings([]string{"BTC-USD", "XRP-USDT"})
	if err != nil {
		t.Fatal(err)
	}
	err = e.CurrencyPairs.StorePairs(asset.Spot, pairs, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.UpdateTicker(t.Context(), pairs[0], asset.Spot)
	if err != nil {
		t.Error(err)
	}
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()
	require.NoError(t, e.UpdateTickers(t.Context(), asset.Spot))

	enabled, err := e.GetEnabledPairs(asset.Spot)
	require.NoError(t, err)

	for j := range enabled {
		_, err = e.GetCachedTicker(enabled[j], asset.Spot)
		require.NoErrorf(t, err, "GetCached Ticker must not error for pair %q", enabled[j])
	}
}

func TestGetAllTickers(t *testing.T) {
	_, err := e.GetTickers(t.Context())
	if err != nil {
		t.Error(err)
	}
}

func TestGetSingularTicker(t *testing.T) {
	_, err := e.GetTicker(t.Context(), spotPair.String())
	assert.NoError(t, err, "GetTicker should not error")
}

func TestGetFee(t *testing.T) {
	feeBuilder := setFeeBuilder()
	if sharedtestvalues.AreAPICredentialsSet(e) {
		// CryptocurrencyTradeFee Basic
		if _, err := e.GetFee(t.Context(), feeBuilder); err != nil {
			t.Error(err)
		}

		// CryptocurrencyTradeFee High quantity
		feeBuilder = setFeeBuilder()
		feeBuilder.Amount = 1000
		feeBuilder.PurchasePrice = 1000
		if _, err := e.GetFee(t.Context(), feeBuilder); err != nil {
			t.Error(err)
		}
		// CryptocurrencyTradeFee IsMaker
		feeBuilder = setFeeBuilder()
		feeBuilder.IsMaker = true
		if _, err := e.GetFee(t.Context(), feeBuilder); err != nil {
			t.Error(err)
		}
		// CryptocurrencyTradeFee Negative purchase price
		feeBuilder = setFeeBuilder()
		feeBuilder.PurchasePrice = -1000
		if _, err := e.GetFee(t.Context(), feeBuilder); err != nil {
			t.Error(err)
		}
		// CryptocurrencyWithdrawalFee Basic
		feeBuilder = setFeeBuilder()
		feeBuilder.FeeType = exchange.CryptocurrencyWithdrawalFee
		if _, err := e.GetFee(t.Context(), feeBuilder); err != nil {
			t.Error(err)
		}
		// CryptocurrencyWithdrawalFee Invalid currency
		feeBuilder = setFeeBuilder()
		feeBuilder.Pair.Base = currency.NewCode("hello")
		feeBuilder.FeeType = exchange.CryptocurrencyWithdrawalFee
		if _, err := e.GetFee(t.Context(), feeBuilder); err != nil {
			t.Error(err)
		}
	}

	// CryptocurrencyDepositFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.CryptocurrencyDepositFee
	feeBuilder.Pair.Base = currency.BTC
	feeBuilder.Pair.Quote = currency.LTC
	if _, err := e.GetFee(t.Context(), feeBuilder); err != nil {
		t.Error(err)
	}

	// InternationalBankDepositFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankDepositFee
	if _, err := e.GetFee(t.Context(), feeBuilder); err != nil {
		t.Error(err)
	}

	// InternationalBankWithdrawalFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankWithdrawalFee
	feeBuilder.FiatCurrency = currency.USD
	if _, err := e.GetFee(t.Context(), feeBuilder); err != nil {
		t.Error(err)
	}
}

func TestFormatWithdrawPermissions(t *testing.T) {
	expectedResult := exchange.AutoWithdrawCryptoText + " & " + exchange.NoFiatWithdrawalsText
	withdrawPermissions := e.FormatWithdrawPermissions()
	if withdrawPermissions != expectedResult {
		t.Errorf("Expected: %s, Received: %s", expectedResult, withdrawPermissions)
	}
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	getOrdersRequest := order.MultiOrderRequest{
		Type:      order.AnyType,
		Pairs:     []currency.Pair{currency.NewPair(currency.ETH, currency.BTC)},
		AssetType: asset.Spot,
		Side:      order.AnySide,
	}

	_, err := e.GetActiveOrders(t.Context(), &getOrdersRequest)
	if sharedtestvalues.AreAPICredentialsSet(e) && err != nil {
		t.Errorf("Could not get open orders: %s", err)
	} else if !sharedtestvalues.AreAPICredentialsSet(e) && err == nil {
		t.Error("Expecting an error when no keys are set")
	}
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	getOrdersRequest := order.MultiOrderRequest{
		Type:      order.AnyType,
		AssetType: asset.Spot,
		Pairs:     []currency.Pair{currency.NewPair(currency.ETH, currency.BTC)},
		Side:      order.AnySide,
	}

	_, err := e.GetOrderHistory(t.Context(), &getOrdersRequest)
	if sharedtestvalues.AreAPICredentialsSet(e) && err != nil {
		t.Errorf("Could not get order history: %s", err)
	} else if !sharedtestvalues.AreAPICredentialsSet(e) && err == nil {
		t.Error("Expecting an error when no keys are set")
	}
}

func TestGetOrderHistoryExecutionMappings(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("ETH", "BTC", "-")
	ex := testexch.MockHTTPHandler[Exchange](t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/2/history/order", r.URL.Path, "request path should be the order history endpoint")
		_, err := w.Write([]byte(`[{"id":"order-123","clientOrderId":"client-123","symbol":"ETH-BTC","side":"sell","status":"filled","type":"limit","timeInForce":"GTC","price":"61","avgPrice":"60","quantity":"2","cumQuantity":"1.5","createdAt":"2023-11-14T22:13:20Z","updatedAt":"2023-11-14T22:14:20Z"}]`))
		assert.NoError(t, err, "writing the order history response should not error")
	}))
	sharedtestvalues.SetupCurrencyPairsForExchangeAsset(t, ex, asset.Spot, pair)

	got, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
		Type:      order.AnyType,
		AssetType: asset.Spot,
		Pairs:     currency.Pairs{currency.NewPair(currency.ETH, currency.BTC)},
		Side:      order.AnySide,
	})
	require.NoError(t, err, "GetOrderHistory must not error")
	require.Len(t, got, 1, "GetOrderHistory must return the fixture order")

	exp := order.Detail{
		Price:                61,
		Amount:               2,
		AverageExecutedPrice: 60,
		ExecutedAmount:       1.5,
		RemainingAmount:      0.5,
		Exchange:             ex.Name,
		OrderID:              "order-123",
		ClientOrderID:        "client-123",
		AssetType:            asset.Spot,
		Side:                 order.Sell,
		Status:               order.Filled,
		Date:                 time.Unix(1700000000, 0).UTC(),
		LastUpdated:          time.Unix(1700000060, 0).UTC(),
		Pair:                 pair,
	}
	assert.Equal(t, exp, got[0], "GetOrderHistory should map all order fields")
}

func TestListOrders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, averagePrice string
		want                     float64
	}{
		{"active", "/api/2/order", "", 0},
		{"history", "/api/2/history/order", `"avgPrice":"0.051",`, 0.051}, // HitBTC gives avgPrice for history orders only
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			symbols := []string{"ETHBTC", "XRPBTC"}
			ex := testexch.MockHTTPHandler[Exchange](t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := int(requests.Add(1))
				if n > len(symbols) {
					t.Errorf("unexpected order request %s", r.RequestURI)
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				assert.Equal(t, http.MethodGet, r.Method, "orders should be requested with GET")
				assert.Equal(t, tc.path+"?symbol="+symbols[n-1], r.RequestURI, "the query should use HitBTC's symbol")
				body := `[]`
				if n == 1 {
					body = `[{"id":124,"symbol":"LTCBTC","side":"sell","status":"new","quantity":"2","cumQuantity":"0"},{"id":123,"symbol":"ETHBTC","side":"sell","status":"partiallyFilled","quantity":"2","cumQuantity":"1"},
						{"id":125,"clientOrderId":"client-125","symbol":"ETHBTC","side":"buy","status":"partiallyFilled","price":"0.05",` + tc.averagePrice + `"quantity":"2","cumQuantity":"0.5","createdAt":"2023-11-14T22:13:20Z"},
						{"id":126,"symbol":"ETHBTC","side":"hold","status":"paused","quantity":"2","cumQuantity":"0"}]`
				}
				_, err := w.Write([]byte(body))
				assert.NoError(t, err, "writing the orders should succeed")
			}))
			pair := currency.NewPairWithDelimiter("ETH", "BTC", "-")
			xrpPair := currency.NewPairWithDelimiter("xrp", "btc", "_")
			sharedtestvalues.SetupCurrencyPairsForExchangeAsset(t, ex, asset.Spot, pair, xrpPair, currency.NewPairWithDelimiter("LTC", "BTC", "-"))
			getOrders := ex.GetActiveOrders
			if tc.name == "history" {
				getOrders = ex.GetOrderHistory
			}
			got, err := getOrders(t.Context(), &order.MultiOrderRequest{Type: order.AnyType, AssetType: asset.Spot, Pairs: currency.Pairs{pair, xrpPair}, Side: order.AnySide})
			require.NoError(t, err, "orders must decode")
			assert.Equal(t, len(symbols), int(requests.Load()), "each pair should be requested once")
			assert.Equal(t, order.FilteredOrders{
				{OrderID: "123", Exchange: ex.Name, Pair: pair, AssetType: asset.Spot, Side: order.Sell, Status: order.PartiallyFilled, Amount: 2, ExecutedAmount: 1, RemainingAmount: 1},
				{
					OrderID: "125", ClientOrderID: "client-125", Exchange: ex.Name, Pair: pair, AssetType: asset.Spot, Side: order.Buy, Status: order.PartiallyFilled,
					Price: 0.05, Amount: 2, ExecutedAmount: 0.5, RemainingAmount: 1.5, AverageExecutedPrice: tc.want,
					Date: time.Unix(1700000000, 0).UTC(), LastUpdated: time.Unix(1700000000, 0).UTC(),
				},
				{OrderID: "126", Exchange: ex.Name, Pair: pair, AssetType: asset.Spot, Status: order.UnknownStatus, Amount: 2, RemainingAmount: 2},
			}, got, "each order on a requested pair should keep its reported state")
		})
	}
}

func TestGetOrderHistoryByFilter(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		_, err := e.GetOrderHistoryByFilter(t.Context(), url.Values{"symbol": {"ETHBTC"}, "limit": {"10"}})
		require.NoError(t, err, "GetOrderHistoryByFilter must not error")
	})

	const twoOrders = `[{"id":2,"clientOrderId":"second"},{"id":1,"clientOrderId":"first"}]`
	history := []OrderHistoryResponse{{ID: "2", ClientOrderID: "second"}, {ID: "1", ClientOrderID: "first"}}
	for _, tc := range []struct {
		name, uri, response string
		filter              url.Values
		exp                 []OrderHistoryResponse
	}{
		{"no filter", "/api/2/history/order", twoOrders, nil, history},
		{
			"symbol, time bounds and page", "/api/2/history/order?from=2023-11-14T22%3A13%3A20Z&limit=1000&offset=2000&symbol=ETHBTC&till=2023-11-15T00%3A00%3A00Z", twoOrders,
			url.Values{"symbol": {"ETHBTC"}, "from": {"2023-11-14T22:13:20Z"}, "till": {"2023-11-15T00:00:00Z"}, "limit": {"1000"}, "offset": {"2000"}},
			history,
		},
		{"client order ID", "/api/2/history/order?clientOrderId=a%26b", `[{"id":1,"clientOrderId":"a&b"}]`, url.Values{"clientOrderId": {"a&b"}}, []OrderHistoryResponse{{ID: "1", ClientOrderID: "a&b"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testexch.MockHTTPHandler[Exchange](t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method, "order history should be read with GET")
				assert.Equal(t, tc.uri, r.RequestURI, "every filter should be sent in the order history endpoint's query")
				_, err := w.Write([]byte(tc.response))
				assert.NoError(t, err, "writing the order history response should not error")
			}))
			got, err := ex.GetOrderHistoryByFilter(t.Context(), tc.filter)
			require.NoError(t, err, "GetOrderHistoryByFilter must not error")
			assert.Equal(t, tc.exp, got, "GetOrderHistoryByFilter should return the venue's orders in the order sent")
		})
	}
}

func TestGetOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	orders, err := e.GetOpenOrders(t.Context(), "ETHBTC")
	require.NoError(t, err, "GetOpenOrders must not error")
	for i := range orders {
		assert.Equal(t, "ETHBTC", orders[i].Symbol, "GetOpenOrders should return only the symbol's orders")
	}
}

func TestOrderHistoryResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, id, exp string }{
		{"number float64 can't hold", `"id":9007199254740993,`, "9007199254740993"},
		{"string", `"id":"9007199254740993",`, "9007199254740993"},
		{"escaped string", `"id":"order\u002d123",`, "order-123"},
		{"null", `"id":null,`, ""},
		{"missing", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got OrderHistoryResponse
			require.NoError(t, got.UnmarshalJSON([]byte(`{`+tc.id+`"clientOrderId":"client-123","price":"61","cumQuantity":"1.5","createdAt":"2023-11-14T22:13:20Z"}`)), "UnmarshalJSON must not error")
			assert.Equal(t, OrderHistoryResponse{
				ID: tc.exp, ClientOrderID: "client-123", Price: 61, CumQuantity: 1.5, CreatedAt: time.Unix(1700000000, 0).UTC(),
			}, got, "UnmarshalJSON should keep the ID's digits and every other field")
		})
	}
	t.Run("invalid price", func(t *testing.T) {
		t.Parallel()
		assert.Error(t, new(OrderHistoryResponse).UnmarshalJSON([]byte(`{"id":1,"price":"sixty"}`)), "UnmarshalJSON should return a field's decoding error")
	})
}

// TestSubmitOrder and below can impact your orders on the exchange. Enable canManipulateRealOrders to run them
func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	t.Run("market acknowledgement", func(t *testing.T) {
		t.Parallel()
		ex := testexch.MockHTTPHandler[Exchange](t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodPost, r.Method, "order submission should use POST")
			assert.Equal(t, "/"+apiOrder, r.URL.Path, "request should use the placement endpoint")
			_, err := w.Write([]byte(`{"orderNumber":"123"}`))
			assert.NoError(t, err, "the acknowledgement should be written")
		}))
		got, err := ex.SubmitOrder(t.Context(), &order.Submit{
			Exchange: ex.Name, Pair: spotPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 1,
		})
		require.NoError(t, err, "the market order must be accepted")
		assert.Equal(t, "123", got.OrderID, "the response should retain the venue order ID")
		assert.Equal(t, order.New, got.Status, "an acknowledgement should keep the market order active")
		assert.Zero(t, got.ExecutedAmount, "an acknowledgement should leave execution unknown")
	})
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCannotManipulateOrders(t, e, canManipulateRealOrders)

		orderSubmission := &order.Submit{
			Exchange: e.Name,
			Pair: currency.Pair{
				Base:  currency.DGD,
				Quote: currency.BTC,
			},
			Side:      order.Buy,
			Type:      order.Limit,
			Price:     1,
			Amount:    1,
			ClientID:  "meowOrder",
			AssetType: asset.Spot,
		}
		response, err := e.SubmitOrder(t.Context(), orderSubmission)
		if sharedtestvalues.AreAPICredentialsSet(e) && (err != nil || response.Status != order.New) {
			t.Errorf("Order failed to be placed: %v", err)
		} else if !sharedtestvalues.AreAPICredentialsSet(e) && err == nil {
			t.Error("Expecting an error when no keys are set")
		}
	})

	for _, tc := range []struct {
		name          string
		clientOrderID string
	}{
		{name: "websocket with client order ID", clientOrderID: "57d5525562c945448e3cbd559bd068c4"},
		{name: "websocket without client order ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testexch.MockWebsocketInstance[Exchange](t, mockws.CurryWsMockUpgrader(t, func(tb testing.TB, msg []byte, c *gws.Conn) error {
				tb.Helper()
				var req WsSubmitOrderRequest
				if err := json.Unmarshal(msg, &req); err != nil || req.Method != "newOrder" {
					return err
				}
				assert.Equal(tb, 0.059837, req.Params.Price, "newOrder price should be the order price")
				assert.Equal(tb, 0.015, req.Params.Quantity, "newOrder quantity should be the order amount")
				assert.Equal(tb, "sell", req.Params.Side, "newOrder side should be the order side")
				assert.NotEmpty(tb, req.Params.ClientOrderID, "newOrder clientOrderId should be set as the venue requires it")
				if tc.clientOrderID != "" {
					assert.Equal(tb, tc.clientOrderID, req.Params.ClientOrderID, "newOrder clientOrderId should be the submitted client order ID")
				} else {
					assert.Equal(tb, strings.ReplaceAll(req.ID, "-", ""), req.Params.ClientOrderID, "newOrder clientOrderId should be the request ID without its dashes")
					assert.Len(tb, req.Params.ClientOrderID, 32, "newOrder clientOrderId should be within the venue's 32 character limit")
				}
				orderData := fmt.Appendf(nil, `{"id":"4345947689","clientOrderId":%q,"symbol":%q,"side":"sell","status":"new","type":"limit","timeInForce":"GTC","quantity":"0.015","price":"0.059837","cumQuantity":"0.000","postOnly":false,"createdAt":"2017-10-20T12:29:43.166Z","updatedAt":"2017-10-20T12:29:43.166Z","reportType":"new"}`, req.Params.ClientOrderID, req.Params.Symbol)
				// The venue sends the order's report before the newOrder result
				if err := c.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"jsonrpc":"2.0","method":"report","params":%s}`, orderData)); err != nil {
					return err
				}
				return c.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"jsonrpc":"2.0","result":%s,"id":%q}`, orderData, req.ID))
			}))
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)

			resp, err := ex.SubmitOrder(t.Context(), &order.Submit{
				Exchange:      ex.Name,
				Pair:          currency.NewPair(currency.ETH, currency.BTC),
				Side:          order.Sell,
				Type:          order.Limit,
				Price:         0.059837,
				Amount:        0.015,
				ClientOrderID: tc.clientOrderID,
				AssetType:     asset.Spot,
			})
			require.NoError(t, err, "SubmitOrder must not error")
			assert.Equal(t, "4345947689", resp.OrderID, "OrderID should be the venue's order ID")
			if tc.clientOrderID != "" {
				assert.Equal(t, tc.clientOrderID, resp.ClientOrderID, "ClientOrderID should be the submitted client order ID")
			} else {
				assert.NotEmpty(t, resp.ClientOrderID, "ClientOrderID should be the generated client order ID the venue echoes")
			}
			assert.Equal(t, 0.059837, resp.Price, "Price should be the order price")
			assert.Equal(t, 0.015, resp.Amount, "Amount should be the order amount")
			assert.Equal(t, order.New, resp.Status, "Status should be New with nothing executed")

			select {
			case p := <-ex.Websocket.DataHandler.C:
				report, ok := p.Data.(*order.Detail)
				require.Truef(t, ok, "order report must be an *order.Detail, not %T", p.Data)
				assert.Equal(t, resp.OrderID, report.OrderID, "order report OrderID should match SubmitOrder's")
				assert.Equal(t, resp.ClientOrderID, report.ClientOrderID, "order report ClientOrderID should match SubmitOrder's")
			default:
				require.Fail(t, "order report must reach the data handler before SubmitOrder returns")
			}
		})
	}
}

func TestCancelExchangeOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCannotManipulateOrders(t, e, canManipulateRealOrders)

	currencyPair := currency.NewPair(currency.LTC, currency.BTC)
	orderCancellation := &order.Cancel{
		OrderID:   "1",
		AccountID: "1",
		Pair:      currencyPair,
		AssetType: asset.Spot,
	}

	err := e.CancelOrder(t.Context(), orderCancellation)
	if !sharedtestvalues.AreAPICredentialsSet(e) && err == nil {
		t.Error("Expecting an error when no keys are set")
	}
	if sharedtestvalues.AreAPICredentialsSet(e) && err != nil {
		t.Errorf("Could not cancel orders: %v", err)
	}
}

func TestCancelAllExchangeOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCannotManipulateOrders(t, e, canManipulateRealOrders)

	currencyPair := currency.NewPair(currency.LTC, currency.BTC)
	orderCancellation := &order.Cancel{
		OrderID:   "1",
		AccountID: "1",
		Pair:      currencyPair,
		AssetType: asset.Spot,
	}

	resp, err := e.CancelAllOrders(t.Context(), orderCancellation)

	if !sharedtestvalues.AreAPICredentialsSet(e) && err == nil {
		t.Error("Expecting an error when no keys are set")
	}
	if sharedtestvalues.AreAPICredentialsSet(e) && err != nil {
		t.Errorf("Could not cancel orders: %v", err)
	}

	if len(resp.Status) > 0 {
		t.Errorf("%v orders failed to cancel", len(resp.Status))
	}
}

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCannotManipulateOrders(t, e, canManipulateRealOrders)

	_, err := e.ModifyOrder(t.Context(),
		&order.Modify{AssetType: asset.Spot})
	if err == nil {
		t.Error("ModifyOrder() Expected error")
	}
}

func TestWithdraw(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCannotManipulateOrders(t, e, canManipulateRealOrders)

	withdrawCryptoRequest := withdraw.Request{
		Exchange:    e.Name,
		Amount:      -1,
		Currency:    currency.BTC,
		Description: "WITHDRAW IT ALL",
		Crypto: withdraw.CryptoRequest{
			Address: core.BitcoinDonationAddress,
		},
	}

	_, err := e.WithdrawCryptocurrencyFunds(t.Context(),
		&withdrawCryptoRequest)
	if !sharedtestvalues.AreAPICredentialsSet(e) && err == nil {
		t.Error("Expecting an error when no keys are set")
	}
	if sharedtestvalues.AreAPICredentialsSet(e) && err != nil {
		t.Errorf("Withdraw failed to be placed: %v", err)
	}
}

func TestWithdrawFiat(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCannotManipulateOrders(t, e, canManipulateRealOrders)

	withdrawFiatRequest := withdraw.Request{}
	_, err := e.WithdrawFiatFunds(t.Context(), &withdrawFiatRequest)
	if err != common.ErrFunctionNotSupported {
		t.Errorf("Expected '%v', received: '%v'", common.ErrFunctionNotSupported, err)
	}
}

func TestWithdrawInternationalBank(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCannotManipulateOrders(t, e, canManipulateRealOrders)

	withdrawFiatRequest := withdraw.Request{}
	_, err := e.WithdrawFiatFundsToInternationalBank(t.Context(),
		&withdrawFiatRequest)
	if err != common.ErrFunctionNotSupported {
		t.Errorf("Expected '%v', received: '%v'", common.ErrFunctionNotSupported, err)
	}
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	if sharedtestvalues.AreAPICredentialsSet(e) {
		_, err := e.GetDepositAddress(t.Context(), currency.XRP, "", "")
		if err != nil {
			t.Error("GetDepositAddress() error", err)
		}
	} else {
		_, err := e.GetDepositAddress(t.Context(), currency.BTC, "", "")
		if err == nil {
			t.Error("GetDepositAddress() error cannot be nil")
		}
	}
}

func setupWsAuth(t *testing.T) {
	t.Helper()
	if wsSetupRan {
		return
	}
	testexch.SkipTestIfCannotUseAuthenticatedWebsocket(t, e)

	var dialer gws.Dialer
	err := e.Websocket.Conn.Dial(t.Context(), &dialer, http.Header{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	go e.wsReadData(t.Context())
	err = e.wsLogin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(time.Second)
	select {
	case loginError := <-e.Websocket.DataHandler.C:
		t.Fatal(loginError)
	case <-timer.C:
	}
	timer.Stop()
	wsSetupRan = true
}

func TestWsCancelOrder(t *testing.T) {
	setupWsAuth(t)
	if !canManipulateRealOrders {
		t.Skip("canManipulateRealOrders false, skipping test")
	}
	_, err := e.wsCancelOrder(t.Context(), "ImNotARealOrderID")
	if err != nil {
		t.Fatal(err)
	}
}

func TestWsPlaceOrder(t *testing.T) {
	// Serial, as the live API case connects the shared exchange through setupWsAuth
	t.Run("nil request", func(t *testing.T) {
		_, err := e.wsPlaceOrder(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "wsPlaceOrder should error on a nil request")
	})

	t.Run("mocked", func(t *testing.T) {
		ex := testexch.MockWebsocketInstance[Exchange](t, mockws.CurryWsMockUpgrader(t, func(tb testing.TB, msg []byte, c *gws.Conn) error {
			tb.Helper()
			var req WsSubmitOrderRequest
			if err := json.Unmarshal(msg, &req); err != nil || req.Method != "newOrder" {
				return err
			}
			assert.Equal(tb, "ETHBTC", req.Params.Symbol, "newOrder symbol should be in the venue's format")
			assert.Equal(tb, "buy", req.Params.Side, "newOrder side should be the lower-case order side")
			assert.Equal(tb, 0.059837, req.Params.Price, "newOrder price should be the request price")
			assert.Equal(tb, 0.015, req.Params.Quantity, "newOrder quantity should be the request quantity")
			assert.Equal(tb, "manual-order-0001", req.Params.ClientOrderID, "newOrder clientOrderId should be the request's client order ID")
			return c.WriteMessage(gws.TextMessage, fmt.Appendf(nil, `{"jsonrpc":"2.0","result":{"id":"4345947689","clientOrderId":%q,"symbol":"ETHBTC","side":"buy","status":"new","type":"limit","timeInForce":"GTC","quantity":"0.015","price":"0.059837","cumQuantity":"0.000","postOnly":false,"createdAt":"2017-10-20T12:29:43.166Z","updatedAt":"2017-10-20T12:29:43.166Z","reportType":"new"},"id":%q}`, req.Params.ClientOrderID, req.ID))
		}))
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		_, err := ex.wsPlaceOrder(t.Context(), &WebsocketPlaceOrderRequest{Pair: currency.NewPairWithDelimiter("eth", "btc", "-"), Side: order.Buy, ClientOrderID: "manual-order-0001", Price: 0.059837, Quantity: 0.015})
		require.NoError(t, err, "wsPlaceOrder must not error")
	})

	t.Run("live API", func(t *testing.T) {
		setupWsAuth(t)
		if !canManipulateRealOrders {
			t.Skip("canManipulateRealOrders false, skipping test")
		}
		_, err := e.wsPlaceOrder(t.Context(), &WebsocketPlaceOrderRequest{Pair: currency.NewPair(currency.LTC, currency.BTC), Side: order.Buy, Price: 1, Quantity: 1})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestWsReplaceOrder(t *testing.T) {
	setupWsAuth(t)
	if !canManipulateRealOrders {
		t.Skip("canManipulateRealOrders false, skipping test")
	}
	_, err := e.wsReplaceOrder(t.Context(), "ImNotARealOrderID", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
}

func TestWsGetActiveOrders(t *testing.T) {
	setupWsAuth(t)
	if _, err := e.wsGetActiveOrders(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestWsGetTradingBalance(t *testing.T) {
	setupWsAuth(t)
	if _, err := e.wsGetTradingBalance(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestWsGetTrades(t *testing.T) {
	setupWsAuth(t)
	_, err := e.wsGetTrades(t.Context(), currency.NewPair(currency.ETH, currency.BTC), 1000, "ASC", "id")
	if err != nil {
		t.Fatal(err)
	}
}

func TestWsGetSymbols(t *testing.T) {
	setupWsAuth(t)
	_, err := e.wsGetSymbols(t.Context(), currency.NewPair(currency.ETH, currency.BTC))
	if err != nil {
		t.Fatal(err)
	}
}

func TestWsGetCurrencies(t *testing.T) {
	setupWsAuth(t)
	_, err := e.wsGetCurrencies(t.Context(), currency.BTC)
	if err != nil {
		t.Fatal(err)
	}
}

func TestWsGetActiveOrdersJSON(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	pressXToJSON := []byte(`{
  "jsonrpc": "2.0",
  "method": "activeOrders",
  "params": [
    {
      "id": "4345613661",
      "clientOrderId": "57d5525562c945448e3cbd559bd068c3",
      "symbol": "BTCUSD",
      "side": "sell",
      "status": "new",
      "type": "limit",
      "timeInForce": "GTC",
      "quantity": "0.013",
      "price": "0.100000",
      "cumQuantity": "0.000",
      "postOnly": false,
      "createdAt": "2017-10-20T12:17:12.245Z",
      "updatedAt": "2017-10-20T12:17:12.245Z",
      "reportType": "status"
    }
  ]
}`)
	require.NoError(t, ex.wsHandleData(t.Context(), pressXToJSON), "wsHandleData must not error")
	require.Len(t, ex.Websocket.DataHandler.C, 1, "wsHandleData must relay the active order")
	p := <-ex.Websocket.DataHandler.C
	d, ok := p.Data.(*order.Detail)
	require.Truef(t, ok, "relayed data must be an *order.Detail, not %T", p.Data)
	assert.Equal(t, ex.Name, d.Exchange, "Exchange should be the exchange's name")
	assert.Equal(t, "4345613661", d.OrderID, "OrderID should be the active order's id")
	assert.Equal(t, "57d5525562c945448e3cbd559bd068c3", d.ClientOrderID, "ClientOrderID should be the active order's clientOrderId")
	assert.Empty(t, d.ClientID, "ClientID should not take the client order ID")
}

func TestWsGetCurrenciesJSON(t *testing.T) {
	pressXToJSON := []byte(`{
  "jsonrpc": "2.0",
  "result": {
    "id": "ETH",
    "fullName": "Ethereum",
    "crypto": true,
    "payinEnabled": true,
    "payinPaymentId": false,
    "payinConfirmations": 2,
    "payoutEnabled": true,
    "payoutIsPaymentId": false,
    "transferEnabled": true,
    "delisted": false,
    "payoutFee": "0.001"
  },
  "id": "c4ce77f5-1c50-435a-b623-4961191ca129"
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsGetSymbolsJSON(t *testing.T) {
	pressXToJSON := []byte(`{
  "jsonrpc": "2.0",
  "result": {
    "id": "ETHBTC",
    "baseCurrency": "ETH",
    "quoteCurrency": "BTC",
    "quantityIncrement": "0.001",
    "tickSize": "0.000001",
    "takeLiquidityRate": "0.001",
    "provideLiquidityRate": "-0.0001",
    "feeCurrency": "BTC"
  },
  "id": "1c847290-b366-412b-b8f5-dc630ed5b147"
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsTicker(t *testing.T) {
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")
	e.Name = t.Name()
	pressXToJSON := []byte(`{
  "jsonrpc": "2.0",
  "method": "ticker",
  "params": {
    "ask": "0.054464",
    "bid": "0.054463",
    "last": "0.054463",
    "open": "0.057133",
    "low": "0.053615",
    "high": "0.057559",
    "volume": "33068.346",
    "volumeQuote": "1832.687530809",
    "timestamp": "2017-10-19T15:45:44.941Z",
    "symbol": "BTCUSD"
  }
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsOrderbook(t *testing.T) {
	pressXToJSON := []byte(`{
  "jsonrpc": "2.0",
  "method": "snapshotOrderbook",
  "params": {
    "ask": [
      {
        "price": "0.054588",
        "size": "0.245"
      },
      {
        "price": "0.054590",
        "size": "1.000"
      },
      {
        "price": "0.054591",
        "size": "2.784"
      }
    ],
    "bid": [
      {
        "price": "0.054558",
        "size": "0.500"
      },
      {
        "price": "0.054557",
        "size": "0.076"
      },
      {
        "price": "0.054524",
        "size": "7.725"
      }
    ],
    "symbol": "BTCUSD",
    "sequence": 8073827,    
    "timestamp": "2018-11-19T05:00:28.193Z"
  }
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}

	pressXToJSON = []byte(`{
  "jsonrpc": "2.0",
  "method": "updateOrderbook",
  "params": {    
    "ask": [
      {
        "price": "0.054590",
        "size": "0.000"
      },
      {
        "price": "0.054591",
        "size": "0.000"
      }
    ],
    "bid": [
      {
        "price": "0.054504",
         "size": "0.000"
      }
    ],
    "symbol": "BTCUSD",
    "sequence": 8073830,
    "timestamp": "2018-11-19T05:00:28.700Z"
  }
}`)
	err = e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsOrderNotification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		message       string
		orderID       string
		clientOrderID string
	}{
		{
			name: "trade",
			message: `{
  "jsonrpc": "2.0",
  "method": "report",
  "params": {
    "id": "4345697765",
    "clientOrderId": "53b7cf917963464a811a4af426102c19",
    "symbol": "BTCUSD",
    "side": "sell",
    "status": "filled",
    "type": "limit",
    "timeInForce": "GTC",
    "quantity": "0.001",
    "price": "0.053868",
    "cumQuantity": "0.001",
    "postOnly": false,
    "createdAt": "2017-10-20T12:20:05.952Z",
    "updatedAt": "2017-10-20T12:20:38.708Z",
    "reportType": "trade",
    "tradeQuantity": "0.001",
    "tradePrice": "0.053868",
    "tradeId": 55051694,
    "tradeFee": "-0.000000005"
  }
}`,
			orderID:       "4345697765",
			clientOrderID: "53b7cf917963464a811a4af426102c19",
		},
		{
			name:          "new",
			message:       `{"jsonrpc":"2.0","method":"report","params":{"id":"4345947689","clientOrderId":"57d5525562c945448e3cbd559bd068c4","symbol":"BTCUSD","side":"sell","status":"new","type":"limit","timeInForce":"GTC","quantity":"0.001","price":"0.093837","cumQuantity":"0.000","postOnly":false,"createdAt":"2017-10-20T12:29:43.166Z","updatedAt":"2017-10-20T12:29:43.166Z","reportType":"new"}}`,
			orderID:       "4345947689",
			clientOrderID: "57d5525562c945448e3cbd559bd068c4",
		},
		{
			name:          "cancelled",
			message:       `{"jsonrpc":"2.0","method":"report","params":{"id":"4345947689","clientOrderId":"57d5525562c945448e3cbd559bd068c4","symbol":"BTCUSD","side":"sell","status":"canceled","type":"limit","timeInForce":"GTC","quantity":"0.001","price":"0.093837","cumQuantity":"0.000","postOnly":false,"createdAt":"2017-10-20T12:29:43.166Z","updatedAt":"2017-10-20T12:31:26.174Z","reportType":"canceled"}}`,
			orderID:       "4345947689",
			clientOrderID: "57d5525562c945448e3cbd559bd068c4",
		},
		{
			name:          "expired",
			message:       `{"jsonrpc":"2.0","method":"report","params":{"id":"4345947689","clientOrderId":"57d5525562c945448e3cbd559bd068c4","symbol":"BTCUSD","side":"sell","status":"expired","type":"limit","timeInForce":"IOC","quantity":"0.001","price":"0.093837","cumQuantity":"0.000","postOnly":false,"createdAt":"2017-10-20T12:29:43.166Z","updatedAt":"2017-10-20T12:29:43.166Z","reportType":"expired"}}`,
			orderID:       "4345947689",
			clientOrderID: "57d5525562c945448e3cbd559bd068c4",
		},
		{
			name:          "replaced",
			message:       `{"jsonrpc":"2.0","method":"report","params":{"id":"4346371528","clientOrderId":"9cbe79cb6f864b71a811402a48d4b5b2","symbol":"BTCUSD","side":"sell","status":"new","type":"limit","timeInForce":"GTC","quantity":"0.002","price":"0.083837","cumQuantity":"0.000","postOnly":false,"createdAt":"2017-10-20T12:47:07.942Z","updatedAt":"2017-10-20T12:50:34.488Z","reportType":"replaced","originalRequestClientOrderId":"9cbe79cb6f864b71a811402a48d4b5b1"}}`,
			orderID:       "4346371528",
			clientOrderID: "9cbe79cb6f864b71a811402a48d4b5b2",
		},
		{
			name:          "status",
			message:       `{"jsonrpc":"2.0","method":"report","params":{"id":"4345613661","clientOrderId":"manual-order-0001","symbol":"BTCUSD","side":"sell","status":"new","type":"limit","timeInForce":"GTC","quantity":"0.013","price":"0.100000","cumQuantity":"0.000","postOnly":false,"createdAt":"2017-10-20T12:17:12.245Z","updatedAt":"2017-10-20T12:17:12.245Z","reportType":"status"}}`,
			orderID:       "4345613661",
			clientOrderID: "manual-order-0001",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			require.NoError(t, ex.wsHandleData(t.Context(), []byte(tc.message)), "wsHandleData must not error")
			require.Len(t, ex.Websocket.DataHandler.C, 1, "wsHandleData must relay one update")
			p := <-ex.Websocket.DataHandler.C
			d, ok := p.Data.(*order.Detail)
			require.Truef(t, ok, "relayed data must be an *order.Detail, not %T", p.Data)
			assert.Equal(t, ex.Name, d.Exchange, "Exchange should be the exchange's name")
			assert.Equal(t, tc.orderID, d.OrderID, "OrderID should be the report's id")
			assert.Equal(t, tc.clientOrderID, d.ClientOrderID, "ClientOrderID should be the report's clientOrderId")
			assert.Empty(t, d.ClientID, "ClientID should not take the client order ID")
		})
	}
}

func TestWsSubmitOrderJSON(t *testing.T) {
	pressXToJSON := []byte(`{
  "jsonrpc": "2.0",
  "result": {
    "id": "4345947689",
    "clientOrderId": "57d5525562c945448e3cbd559bd068c4",
    "symbol": "BTCUSD",
    "side": "sell",
    "status": "new",
    "type": "limit",
    "timeInForce": "GTC",
    "quantity": "0.001",
    "price": "0.093837",
    "cumQuantity": "0.000",
    "postOnly": false,
    "createdAt": "2017-10-20T12:29:43.166Z",
    "updatedAt": "2017-10-20T12:29:43.166Z",
    "reportType": "new"
  },
  "id": "99f55c70-1166-49a7-87e9-3b54a00ad893"
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsCancelOrderJSON(t *testing.T) {
	pressXToJSON := []byte(`{
  "jsonrpc": "2.0",
  "result": {
    "id": "4345947689",
    "clientOrderId": "57d5525562c945448e3cbd559bd068c4",
    "symbol": "BTCUSD",
    "side": "sell",
    "status": "canceled",
    "type": "limit",
    "timeInForce": "GTC",
    "quantity": "0.001",
    "price": "0.093837",
    "cumQuantity": "0.000",
    "postOnly": false,
    "createdAt": "2017-10-20T12:29:43.166Z",
    "updatedAt": "2017-10-20T12:31:26.174Z",
    "reportType": "canceled"
  },
  "id": "2ce46937-2770-4453-ac99-ee87939bf5bb"
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsCancelReplaceJSON(t *testing.T) {
	pressXToJSON := []byte(`{
  "jsonrpc": "2.0",
  "result": {
    "id": "4346371528",
    "clientOrderId": "9cbe79cb6f864b71a811402a48d4b5b2",
    "symbol": "BTCUSD",
    "side": "sell",
    "status": "new",
    "type": "limit",
    "timeInForce": "GTC",
    "quantity": "0.002",
    "price": "0.083837",
    "cumQuantity": "0.000",
    "postOnly": false,
    "createdAt": "2017-10-20T12:47:07.942Z",
    "updatedAt": "2017-10-20T12:50:34.488Z",
    "reportType": "replaced",
    "originalRequestClientOrderId": "9cbe79cb6f864b71a811402a48d4b5b1"
  },
  "id": "91e925d3-3b95-4e29-8ae7-938fd5006709"
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsGetTradesRequestResponse(t *testing.T) {
	pressXToJSON := []byte(`{
  "jsonrpc": "2.0",
  "result": [
    {
      "currency": "BCN",
      "available": "100.000000000",
      "reserved": "0"
    },
    {
      "currency": "BTC",
      "available": "0.013634021",
      "reserved": "0"
    },
    {
      "currency": "ETH",
      "available": "0",
      "reserved": "0.00200000"
    }
  ],
  "id": "4b1f1391-215e-4d12-972c-5cea9d50edf4"
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsGetActiveOrdersRequestJSON(t *testing.T) {
	pressXToJSON := []byte(`{
  "jsonrpc": "2.0",
  "result": [
    {
      "id": "4346371528",
      "clientOrderId": "9cbe79cb6f864b71a811402a48d4b5b2",
      "symbol": "BTCUSD",
      "side": "sell",
      "status": "new",
      "type": "limit",
      "timeInForce": "GTC",
      "quantity": "0.002",
      "price": "0.083837",
      "cumQuantity": "0.000",
      "postOnly": false,
      "createdAt": "2017-10-20T12:47:07.942Z",
      "updatedAt": "2017-10-20T12:50:34.488Z",
      "reportType": "replaced",
      "originalRequestClientOrderId": "9cbe79cb6f864b71a811402a48d4b5b1"
    }
  ],
  "id": "9e67b440-2eec-445a-be3a-e81f962c8391"
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsTrades(t *testing.T) {
	pressXToJSON := []byte(`{
  "jsonrpc": "2.0",
  "method": "snapshotTrades",
  "params": {
    "data": [
      {
        "id": 54469456,
        "price": "0.054656",
        "quantity": "0.057",
        "side": "buy",
        "timestamp": "2017-10-19T16:33:42.821Z"
      },
      {
        "id": 54469497,
        "price": "0.054656",
        "quantity": "0.092",
        "side": "buy",
        "timestamp": "2017-10-19T16:33:48.754Z"
      },
      {
        "id": 54469697,
        "price": "0.054669",
        "quantity": "0.002",
        "side": "buy",
        "timestamp": "2017-10-19T16:34:13.288Z"
      }
    ],
    "symbol": "BTCUSD"
  }
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}

	pressXToJSON = []byte(`{
  "jsonrpc": "2.0",
  "method": "updateTrades",
  "params": {
    "data": [
      {
        "id": 54469813,
        "price": "0.054670",
        "quantity": "0.183",
        "side": "buy",
        "timestamp": "2017-10-19T16:34:25.041Z"
      }
    ],
    "symbol": "BTCUSD"
  }
}    `)
	err = e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsCandles(t *testing.T) {
	t.Parallel()

	h := new(Exchange)
	require.NoError(t, testexch.Setup(h), "Test instance Setup must not error")

	pressXToJSON := []byte(`{
  "jsonrpc": "2.0",
  "method": "snapshotCandles",
  "params": {
    "symbol": "BTCUSD",
    "period": "M30",
    "data": [
      {
        "timestamp": "2017-10-19T16:30:00.000Z",
        "open": "0.054614",
        "close": "0.054465",
        "min": "0.054339",
        "max": "0.054724",
        "volume": "141.268",
        "volumeQuote": "7.70935"
      }
    ]
  }
}`)
	err := h.wsHandleData(t.Context(), pressXToJSON)
	require.NoError(t, err)

	select {
	case msg := <-h.Websocket.DataHandler.C:
		klineData, ok := msg.Data.(kline.Item)
		require.True(t, ok, "Expected kline data payload")
		exp := kline.Item{
			Exchange: h.Name,
			Asset:    asset.Spot,
			Pair:     currency.NewPairWithDelimiter("BTC", "USD", "-"),
			Interval: kline.ThirtyMin,
			Candles: []kline.Candle{{
				Time:   time.Date(2017, time.October, 19, 16, 30, 0, 0, time.UTC),
				Open:   0.054614,
				Close:  0.054465,
				High:   0.054724,
				Low:    0.054339,
				Volume: 141.268,
			}},
		}
		assert.Equal(t, exp, klineData, "Kline payload should match expected struct")
	default:
		require.Fail(t, "Expected websocket kline payload to be emitted")
	}

	pressXToJSON = []byte(`{
  "jsonrpc": "2.0",
  "method": "updateCandles",
  "params": {
    "symbol": "BTCUSD",
    "period": "M30",
    "data": [
      {
        "timestamp": "2017-10-19T17:00:00.000Z",
        "open": "0.054465",
        "close": "0.054500",
        "min": "0.054400",
        "max": "0.054520",
        "volume": "42.100",
        "volumeQuote": "2.29345"
      }
    ]
  }
}`)
	err = h.wsHandleData(t.Context(), pressXToJSON)
	require.NoError(t, err)
}

func TestCandlePeriodToInterval(t *testing.T) {
	t.Parallel()
	tests := []struct {
		period   string
		expected kline.Interval
		hasErr   bool
	}{
		{period: "M1", expected: kline.OneMin},
		{period: "M30", expected: kline.ThirtyMin},
		{period: "H4", expected: kline.FourHour},
		{period: "D7", expected: kline.OneWeek},
		{period: "1M", expected: kline.OneMonth},
		{period: "bad", hasErr: true},
	}
	for _, tt := range tests {
		got, err := candlePeriodToInterval(tt.period)
		if tt.hasErr {
			require.ErrorIs(t, err, kline.ErrInvalidInterval)
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, tt.expected, got)
	}
}

func TestFormatExchangeKlineInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		interval kline.Interval
		output   string
	}{
		{
			kline.OneMin,
			"M1",
		},
		{
			kline.OneDay,
			"D1",
		},
		{
			kline.SevenDay,
			"D7",
		},
		{
			kline.OneMonth,
			"1M",
		},
	} {
		t.Run(tc.interval.String(), func(t *testing.T) {
			t.Parallel()
			ret, err := formatExchangeKlineInterval(tc.interval)
			require.NoError(t, err)
			assert.Equal(t, tc.output, ret)
		})
	}
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetRecentTrades(t.Context(), spotPair, asset.Spot)
	assert.NoError(t, err, "GetRecentTrades should not error")
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetHistoricTrades(t.Context(), spotPair, asset.Spot, time.Now().Add(-time.Minute*15), time.Now())
	assert.NoError(t, err, "GetHistoricTrades should not error")
	// longer term
	_, err = e.GetHistoricTrades(t.Context(), spotPair, asset.Spot, time.Now().Add(-time.Minute*60*200), time.Now().Add(-time.Minute*60*199))
	assert.NoError(t, err, "GetHistoricTrades should not error")
}

func TestGetActiveOrderByClientOrderID(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetActiveOrderByClientOrderID(t.Context(), "1234")
	if err != nil {
		t.Error(err)
	}
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)

	_, err := e.GetOrderInfo(t.Context(), "1234", currency.NewBTCUSD(), asset.Spot)
	if err != nil {
		t.Error(err)
	}
}

func TestOrderDetail(t *testing.T) {
	t.Parallel()
	got, err := e.orderDetail(&OrderHistoryResponse{ID: "123", Side: "hold", Status: "paused", Quantity: 2, CumQuantity: 2.5}, spotPair)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "orderDetail should report an unknown side")
	assert.ErrorContains(t, err, `"PAUSED" unrecognised order status`, "orderDetail should report an unknown status")
	assert.Equal(t, &order.Detail{
		OrderID: "123", Exchange: e.Name, Pair: spotPair, AssetType: asset.Spot, Status: order.UnknownStatus, Amount: 2, ExecutedAmount: 2.5,
	}, got, "orderDetail should return the order's other fields with the error")
}

func TestGetOrderInfoFilledHistory(t *testing.T) {
	t.Parallel()
	pair := currency.NewBTCUSD()
	formatted, err := e.FormatExchangeCurrency(pair, asset.Spot)
	require.NoError(t, err, "FormatExchangeCurrency must not error")
	ex := testexch.MockHTTPHandler[Exchange](t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/2/history/order", r.URL.Path, "lookup should use order history for exchange IDs")
		assert.Equal(t, formatted.String(), r.URL.Query().Get("symbol"), "lookup should filter by trading pair")
		_, err := w.Write([]byte(`[{"id":9007199254740994,"symbol":"` + formatted.String() + `","status":"new"},{"id":9007199254740993,"clientOrderId":"client-123","symbol":"` + formatted.String() + `","side":"sell","status":"filled","price":"61","avgPrice":"60.25","quantity":"2","cumQuantity":"2","createdAt":"2023-11-14T22:13:20Z","updatedAt":"2023-11-14T22:14:20Z"}]`))
		assert.NoError(t, err, "writing the order history response should not error")
	}))

	got, err := ex.GetOrderInfo(t.Context(), "9007199254740993", pair, asset.Spot)
	require.NoError(t, err, "GetOrderInfo must not error")
	assert.Equal(t, &order.Detail{
		OrderID: "9007199254740993", ClientOrderID: "client-123", Pair: formatted, Exchange: ex.Name, AssetType: asset.Spot,
		Status: order.Filled, Side: order.Sell, Price: 61, Amount: 2, ExecutedAmount: 2, AverageExecutedPrice: 60.25,
		Date: time.Unix(1700000000, 0).UTC(), LastUpdated: time.Unix(1700000060, 0).UTC(),
	}, got, "GetOrderInfo should return the matching filled order")

	lookupExchange := func(t *testing.T, handler http.HandlerFunc) *Exchange {
		t.Helper()
		return testexch.MockHTTPHandler[Exchange](t, handler)
	}

	t.Run("history statuses", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			status            string
			want              order.Status
			executed, average float64
		}{
			{"canceled", order.Cancelled, 0, 0},
			{"expired", order.Expired, 0, 0},
			{"partiallyFilled", order.PartiallyFilled, 0.5, 60.25},
			{"suspended", order.Pending, 0, 0},
			{"new", order.New, 0, 0},
			{"paused", order.UnknownStatus, 0, 0},
		} {
			t.Run(tc.status, func(t *testing.T) {
				t.Parallel()
				lookup := lookupExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "/api/2/history/order", r.URL.Path, "lookup should use order history for exchange IDs")
					assert.Equal(t, formatted.String(), r.URL.Query().Get("symbol"), "lookup should filter by trading pair")
					assert.Equal(t, "1000", r.URL.Query().Get("limit"), "exchange-ID lookup should request 1000 history entries")
					_, err := fmt.Fprintf(w, `[{"id":9007199254740992,"clientOrderId":"client-other","symbol":%[1]q,"side":"buy","status":"new","price":"62","quantity":"1","cumQuantity":"0","createdAt":"2023-11-14T22:20:00Z","updatedAt":"2023-11-14T22:20:00Z"},{"id":9007199254740993,"clientOrderId":"client-123","symbol":%[1]q,"side":"sell","status":%[2]q,"price":"61","avgPrice":"%[3]v","quantity":"2","cumQuantity":"%[4]v","createdAt":"2023-11-14T22:13:20Z","updatedAt":"2023-11-14T22:14:20Z"}]`, formatted.String(), tc.status, tc.average, tc.executed)
					assert.NoError(t, err, "writing the order history response should not error")
				})
				got, err := lookup.GetOrderInfo(t.Context(), "9007199254740993", pair, asset.Spot)
				if tc.want == order.UnknownStatus {
					require.ErrorContains(t, err, "unrecognised order status", "GetOrderInfo must report a status it doesn't know")
					return
				}
				require.NoError(t, err, "GetOrderInfo must not error")
				assert.Equal(t, &order.Detail{
					OrderID: "9007199254740993", ClientOrderID: "client-123", Pair: formatted, Exchange: lookup.Name, AssetType: asset.Spot,
					Status: tc.want, Side: order.Sell, Price: 61, Amount: 2, ExecutedAmount: tc.executed, RemainingAmount: 2 - tc.executed, AverageExecutedPrice: tc.average,
					Date: time.Unix(1700000000, 0).UTC(), LastUpdated: time.Unix(1700000060, 0).UTC(),
				}, got, "GetOrderInfo should map the history status")
			})
		}
	})

	t.Run("client order ID", func(t *testing.T) {
		t.Parallel()
		t.Run("open order", func(t *testing.T) {
			t.Parallel()
			lookup := lookupExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/"+apiv2OpenOrders, r.URL.Path, "lookup should read the open orders")
				assert.Equal(t, formatted.String(), r.URL.Query().Get("symbol"), "lookup should list open orders on the trading pair only")
				_, err := fmt.Fprintf(w, `[{"id":444,"clientOrderId":"client-other","symbol":%[1]q,"side":"sell","status":"new"},{"id":555,"clientOrderId":"client-open","symbol":"ETHBTC","side":"sell","status":"new"},{"id":9007199254740996,"clientOrderId":"client-open","symbol":%[1]q,"side":"buy","status":"partiallyFilled","type":"limit","timeInForce":"GTC","price":"60","quantity":"1","cumQuantity":"0.25","createdAt":"2023-11-14T22:13:20Z","updatedAt":"2023-11-14T22:13:50Z"}]`, formatted.String())
				assert.NoError(t, err, "writing the open order response should not error")
			})
			got, err := lookup.GetOrderInfo(t.Context(), "client-open", pair, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Equal(t, &order.Detail{
				OrderID: "9007199254740996", ClientOrderID: "client-open", Pair: formatted, Exchange: lookup.Name, AssetType: asset.Spot,
				Status: order.PartiallyFilled, Side: order.Buy, Price: 60, Amount: 1, ExecutedAmount: 0.25, RemainingAmount: 0.75,
				Date: time.Unix(1700000000, 0).UTC(), LastUpdated: time.Unix(1700000030, 0).UTC(),
			}, got, "GetOrderInfo should return the open order and leave its unreported average unknown")
		})
		older := `{"id":111,"clientOrderId":"client-done","symbol":%[1]q,"side":"buy","status":"canceled","price":"60","avgPrice":"59.9","quantity":"1","cumQuantity":"0.4","createdAt":"2023-11-12T10:00:00Z","updatedAt":"2023-11-12T10:05:00Z"}`
		otherPair := `{"id":333,"clientOrderId":"client-done","symbol":"ETHBTC","side":"sell","status":"filled","price":"0.05","avgPrice":"0.05","quantity":"3","cumQuantity":"3","createdAt":"2023-11-15T09:00:00Z","updatedAt":"2023-11-15T09:01:00Z"}`
		latest := `{"id":222,"clientOrderId":"client-done","symbol":%[1]q,"side":"buy","status":"filled","price":"60","avgPrice":"59.5","quantity":"1","cumQuantity":"1","createdAt":"2023-11-14T22:13:20Z","updatedAt":"2023-11-14T22:15:00Z"}`
		for _, tc := range []struct {
			name, open, history string
		}{
			{"finished order with a client order ID reused on other days, oldest first", fmt.Sprintf(`[{"id":444,"clientOrderId":"CLIENT-DONE","symbol":%q,"side":"sell","status":"new"}]`, formatted.String()), "[" + older + "," + latest + "," + otherPair + "]"},
			{"finished order with a client order ID reused on other days, newest first, and none open", "[]", "[" + otherPair + "," + latest + "," + older + "]"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var openLookups atomic.Int32
				lookup := lookupExchange(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/" + apiv2OpenOrders:
						openLookups.Add(1)
						assert.Equal(t, formatted.String(), r.URL.Query().Get("symbol"), "lookup should list open orders on the trading pair only")
						_, err := w.Write([]byte(tc.open))
						assert.NoError(t, err, "writing the open orders response should not error")
					case "/api/2/history/order":
						assert.Equal(t, "client-done", r.URL.Query().Get("clientOrderId"), "lookup should search history by client order ID")
						_, err := fmt.Fprintf(w, tc.history, formatted.String())
						assert.NoError(t, err, "writing the order history response should not error")
					default:
						assert.Failf(t, "lookup should read only the open order and order history", "path: %s", r.URL.Path)
					}
				})
				got, err := lookup.GetOrderInfo(t.Context(), "client-done", pair, asset.Spot)
				require.NoError(t, err, "GetOrderInfo must not error")
				assert.Equal(t, int32(1), openLookups.Load(), "lookup should check for an open order before falling back to history")
				assert.Equal(t, &order.Detail{
					OrderID: "222", ClientOrderID: "client-done", Pair: formatted, Exchange: lookup.Name, AssetType: asset.Spot,
					Status: order.Filled, Side: order.Buy, Price: 60, Amount: 1, ExecutedAmount: 1, AverageExecutedPrice: 59.5,
					Date: time.Unix(1700000000, 0).UTC(), LastUpdated: time.Unix(1700000100, 0).UTC(),
				}, got, "GetOrderInfo should return the latest order on the pair with that client order ID")
			})
		}
		for _, tc := range []struct {
			name, unavailable, history string
			want                       error
		}{
			{"open orders unavailable", "/" + apiv2OpenOrders, fmt.Sprintf("["+latest+"]", formatted.String()), request.ErrBadStatus},
			{"order history unavailable", "/api/2/history/order", "", request.ErrBadStatus},
			{"no order with that client order ID", "", "[]", order.ErrOrderNotFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				lookup := lookupExchange(t, func(w http.ResponseWriter, r *http.Request) {
					body := tc.history
					if r.URL.Path == "/"+apiv2OpenOrders {
						body = "[]"
					}
					if r.URL.Path == tc.unavailable {
						body = ""
						w.WriteHeader(http.StatusServiceUnavailable)
					}
					_, err := w.Write([]byte(body))
					assert.NoError(t, err, "writing the lookup response should not error")
				})
				_, err := lookup.GetOrderInfo(t.Context(), "client-done", pair, asset.Spot)
				require.ErrorIs(t, err, tc.want, "GetOrderInfo must not say an order is missing or finished while it can be open")
			})
		}
	})
}

func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()

	_, err := e.FetchTradablePairs(t.Context(), asset.Futures)
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	r, err := e.FetchTradablePairs(t.Context(), asset.Spot)
	require.NoError(t, err)
	require.NotEmpty(t, r)
	assert.Contains(t, r, spotPair, "BTC-USD should be in the fetched pairs")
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

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	testexch.UpdatePairsOnce(t, e)
	require.NoError(t, e.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error")
	pairs, err := e.CurrencyPairs.GetPairs(asset.Spot, false)
	require.NoError(t, err, "GetPairs must not error")
	require.NotEmpty(t, pairs, "GetPairs must return pairs")
	l, err := e.GetOrderExecutionLimits(asset.Spot, pairs[0])
	require.NoError(t, err, "GetOrderExecutionLimits must not error")
	assert.Positive(t, l.PriceStepIncrementSize, "PriceStepIncrementSize should be positive")
	assert.Positive(t, l.AmountStepIncrementSize, "AmountStepIncrementSize should be positive")

	require.ErrorIs(t, e.UpdateOrderExecutionLimits(t.Context(), asset.Binary), asset.ErrNotSupported, "UpdateOrderExecutionLimits must error")
}

func TestGenerateSubscriptions(t *testing.T) {
	t.Parallel()

	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")
	e.Websocket.SetCanUseAuthenticatedEndpoints(true)
	require.True(t, e.Websocket.CanUseAuthenticatedEndpoints(), "CanUseAuthenticatedEndpoints must return true")
	subs, err := e.generateSubscriptions(t.Context())
	require.NoError(t, err, "generateSubscriptions must not error")
	pairs, err := e.GetEnabledPairs(asset.Spot)
	require.NoErrorf(t, err, "GetEnabledPairs must not error")
	exp := make(subscription.List, 0, len(e.Features.Subscriptions)*len(pairs))
	for _, s := range e.Features.Subscriptions {
		for _, p := range pairs.Format(currency.PairFormat{Uppercase: true}) {
			s = s.Clone()
			s.Pairs = currency.Pairs{p}
			n := subscriptionNames[s.Channel]
			switch s.Channel {
			case subscription.MyAccountChannel:
				s.QualifiedChannel = `{"method":"` + n + `"}`
			case subscription.CandlesChannel:
				s.QualifiedChannel = `{"method":"` + n + `","params":{"symbol":"` + p.String() + `","period":"M30","limit":100}}`
			case subscription.AllTradesChannel:
				s.QualifiedChannel = `{"method":"` + n + `","params":{"symbol":"` + p.String() + `","limit":100}}`
			default:
				s.QualifiedChannel = `{"method":"` + n + `","params":{"symbol":"` + p.String() + `"}}`
			}
			exp = append(exp, s)
		}
	}
	testsubs.EqualLists(t, exp, subs)
}

func TestIsSymbolChannel(t *testing.T) {
	t.Parallel()
	assert.True(t, isSymbolChannel(&subscription.Subscription{Channel: subscription.TickerChannel}))
	assert.False(t, isSymbolChannel(&subscription.Subscription{Channel: subscription.MyAccountChannel}))
}

func TestSubToReq(t *testing.T) {
	t.Parallel()
	p := currency.NewPairWithDelimiter("BTC", "USD", "-")
	r := subToReq(&subscription.Subscription{Channel: subscription.TickerChannel}, p)
	assert.Equal(t, "Ticker", r.Method)
	assert.Equal(t, "BTC-USD", r.Params.Symbol)

	r = subToReq(&subscription.Subscription{Channel: subscription.CandlesChannel, Levels: 4, Interval: kline.OneHour}, p)
	assert.Equal(t, "Candles", r.Method)
	assert.Equal(t, "H1", r.Params.Period)
	assert.Equal(t, 4, r.Params.Limit)
	assert.Equal(t, "BTC-USD", r.Params.Symbol)

	r = subToReq(&subscription.Subscription{Channel: subscription.AllTradesChannel, Levels: 150})
	assert.Equal(t, "Trades", r.Method)
	assert.Equal(t, 150, r.Params.Limit)

	assert.PanicsWithError(
		t,
		"subscription channel not supported: myTrades",
		func() { subToReq(&subscription.Subscription{Channel: subscription.MyTradesChannel}, p) },
		"should panic on invalid channel",
	)
}
