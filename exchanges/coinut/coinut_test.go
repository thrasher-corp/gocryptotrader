package coinut

import (
	"context"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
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
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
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

// Please supply your own keys here to do better tests
const canManipulateRealOrders = false

// Please supply your own credentials here to do authenticated endpoint testing
var apiCredentials = &accounts.Credentials{
	Key:      "",
	ClientID: "",
}

func TestMain(m *testing.M) {
	e = new(Exchange)
	if err := testexch.Setup(e); err != nil {
		log.Fatalf("Coinut Setup error: %s", err)
	}

	if apiCredentials.Key != "" && apiCredentials.ClientID != "" {
		e.API.AuthenticatedSupport = true
		e.API.AuthenticatedWebsocketSupport = true
		e.SetCredentials(apiCredentials)
	}

	if err := e.SeedInstruments(context.Background()); err != nil {
		log.Fatalf("Coinut SeedInstruments error: %s", err)
	}

	os.Exit(m.Run())
}

func setupWSTestAuth(t *testing.T) {
	t.Helper()
	if wsSetupRan {
		return
	}

	testexch.SkipTestIfCannotUseAuthenticatedWebsocket(t, e)
	e.Websocket.SetCanUseAuthenticatedEndpoints(true)

	var dialer gws.Dialer
	err := e.Websocket.Conn.Dial(t.Context(), &dialer, http.Header{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	go e.wsReadData(t.Context())
	err = e.wsAuthenticate(t.Context())
	if err != nil {
		t.Error(err)
	}
	wsSetupRan = true
	_, err = e.WsGetInstruments(t.Context())
	if err != nil {
		t.Error(err)
	}
}

func TestGetInstruments(t *testing.T) {
	_, err := e.GetInstruments(t.Context())
	if err != nil {
		t.Error("GetInstruments() error", err)
	}
}

func TestSeedInstruments(t *testing.T) {
	err := e.SeedInstruments(t.Context())
	if err != nil {
		// No point checking the next condition
		t.Fatal(err)
	}

	if len(e.instrumentMap.GetInstrumentIDs()) == 0 {
		t.Error("instrument map hasn't been seeded")
	}
}

func TestGetTradeHistoryPagination(t *testing.T) {
	t.Parallel()

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name  string
			start uint64
			limit uint64
		}{
			{name: "omit pagination"},
			{name: "limit only", limit: 2},
			{name: "start only", start: 101},
			{name: "start and limit", start: 101, limit: 2},
			{name: "maximum start", start: math.MaxUint64},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				type requestResult struct {
					payload map[string]json.RawMessage
					err     error
				}
				requestC := make(chan requestResult, 1)
				server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var payload map[string]json.RawMessage
					err := json.NewDecoder(r.Body).Decode(&payload)
					requestC <- requestResult{payload: payload, err: err}
					_, err = w.Write([]byte(`{"status":["OK"],"total_number":0,"trades":[]}`))
					assert.NoError(t, err, "GetTradeHistory fixture response writing should not error")
				}))

				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Test exchange setup must not error")
				ex.SkipAuthCheck = true
				require.NoError(t, ex.SetHTTPClient(server.Client()), "Setting the HTTP client must not error")
				require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "Setting the REST endpoint must not error")

				result, err := ex.GetTradeHistory(t.Context(), 123, tc.start, tc.limit)
				require.NoError(t, err, "GetTradeHistory must not error")
				assert.Equal(t, TradeHistory{Trades: []OrderFilledResponse{}}, result, "GetTradeHistory should return the correct trade history")

				var capturedRequest requestResult
				select {
				case capturedRequest = <-requestC:
				case <-time.After(time.Second):
					t.Fatal("GetTradeHistory must send a request to the mock server")
				}
				require.NoError(t, capturedRequest.err, "GetTradeHistory fixture request decoding must not error")
				delete(capturedRequest.payload, "nonce")
				expected := map[string]json.RawMessage{
					"inst_id": []byte("123"),
					"request": []byte(strconv.Quote(coinutTradeHistory)),
				}
				if tc.start != 0 {
					expected["start"] = []byte(strconv.FormatUint(tc.start, 10))
				}
				if tc.limit != 0 {
					expected["limit"] = []byte(strconv.FormatUint(tc.limit, 10))
				}
				assert.Equal(t, expected, capturedRequest.payload, "GetTradeHistory request should contain the correct parameters")
			})
		}
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		instrumentIDs := e.instrumentMap.GetInstrumentIDs()
		require.NotEmpty(t, instrumentIDs, "instrumentIDs must contain a live instrument")
		slices.Sort(instrumentIDs)

		result, err := e.GetTradeHistory(t.Context(), instrumentIDs[0], 101, 2)
		require.NoError(t, err, "GetTradeHistory must not error")
		assert.LessOrEqual(t, len(result.Trades), 2, "GetTradeHistory should honour the requested limit")
	})
}

func setFeeBuilder() *exchange.FeeBuilder {
	return &exchange.FeeBuilder{
		Amount:        1,
		FeeType:       exchange.CryptocurrencyTradeFee,
		Pair:          currency.NewPair(currency.BTC, currency.LTC),
		PurchasePrice: 1,
	}
}

func TestGetFeeByTypeOfflineTradeFee(t *testing.T) {
	feeBuilder := setFeeBuilder()
	_, err := e.GetFeeByType(t.Context(), feeBuilder)
	if err != nil {
		t.Fatal(err)
	}
	if apiCredentials.Key == "" {
		if feeBuilder.FeeType != exchange.OfflineTradeFee {
			t.Errorf("Expected %v, received %v", exchange.OfflineTradeFee, feeBuilder.FeeType)
		}
	} else {
		if feeBuilder.FeeType != exchange.CryptocurrencyTradeFee {
			t.Errorf("Expected %v, received %v", exchange.CryptocurrencyTradeFee, feeBuilder.FeeType)
		}
	}
}

func TestGetFee(t *testing.T) {
	t.Parallel()
	feeBuilder := setFeeBuilder()
	// CryptocurrencyTradeFee Basic
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}

	// CryptocurrencyTradeFee High quantity
	feeBuilder = setFeeBuilder()
	feeBuilder.Amount = 1000
	feeBuilder.PurchasePrice = 1000
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}

	// CryptocurrencyTradeFee IsMaker
	feeBuilder = setFeeBuilder()
	feeBuilder.IsMaker = true
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}

	// CryptocurrencyTradeFee Negative purchase price
	feeBuilder = setFeeBuilder()
	feeBuilder.PurchasePrice = -1000
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}

	// CryptocurrencyWithdrawalFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.CryptocurrencyWithdrawalFee
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}

	// CryptocurrencyDepositFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.CryptocurrencyDepositFee
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}

	// InternationalBankDepositFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankDepositFee
	feeBuilder.FiatCurrency = currency.EUR
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}

	// InternationalBankDepositFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankDepositFee
	feeBuilder.FiatCurrency = currency.USD
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}

	// InternationalBankDepositFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankDepositFee
	feeBuilder.FiatCurrency = currency.SGD
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}

	// InternationalBankWithdrawalFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankWithdrawalFee
	feeBuilder.FiatCurrency = currency.USD
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}

	// InternationalBankWithdrawalFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankWithdrawalFee
	feeBuilder.FiatCurrency = currency.CAD
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}

	// InternationalBankWithdrawalFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankWithdrawalFee
	feeBuilder.FiatCurrency = currency.SGD
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}

	// InternationalBankWithdrawalFee Basic
	feeBuilder = setFeeBuilder()
	feeBuilder.FeeType = exchange.InternationalBankWithdrawalFee
	feeBuilder.FiatCurrency = currency.CAD
	if _, err := e.GetFee(feeBuilder); err != nil {
		t.Error(err)
	}
}

func TestFormatWithdrawPermissions(t *testing.T) {
	t.Parallel()
	expectedResult := exchange.WithdrawCryptoViaWebsiteOnlyText + " & " + exchange.WithdrawFiatViaWebsiteOnlyText
	withdrawPermissions := e.FormatWithdrawPermissions()
	if withdrawPermissions != expectedResult {
		t.Errorf("Expected: %s, Received: %s", expectedResult, withdrawPermissions)
	}
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	getOrdersRequest := order.MultiOrderRequest{
		Type:      order.AnyType,
		AssetType: asset.Spot,
		Side:      order.AnySide,
	}
	_, err := e.GetActiveOrders(t.Context(), &getOrdersRequest)
	if sharedtestvalues.AreAPICredentialsSet(e) && err != nil {
		t.Errorf("Could not get open orders: %s", err)
	}
}

func TestGetOrderHistory(t *testing.T) {
	const (
		emptyTradeHistoryResponse = `{"status":["OK"],"total_number":0,"trades":[]}`
		validTradeHistoryResponse = `{"status":["OK"],"total_number":1,"trades":[{"commission":{"currency":"USD","amount":"0.1"},"fill_price":"10","fill_qty":"2","order":{"order_id":42,"open_qty":"0","price":"10","qty":"2","inst_id":123,"timestamp":1700000000,"order_price":"10","side":"BUY"}}]}`
		invalidSideResponse       = `{"status":["OK"],"total_number":1,"trades":[{"commission":{"currency":"USD","amount":"0.1"},"fill_price":"10","fill_qty":"2","order":{"order_id":42,"open_qty":"0","price":"10","qty":"2","inst_id":123,"timestamp":1700000000,"order_price":"10","side":"INVALID"}}]}`
	)

	for _, tc := range []struct {
		name                   string
		request                *order.MultiOrderRequest
		instruments            map[string]int64
		enabledPairs           currency.Pairs
		disableSpot            bool
		clearRequestFormat     bool
		response               string
		wantError              bool
		wantErrorIs            error
		wantOrders             order.FilteredOrders
		wantRequestCount       int
		wantTradeInstrumentIDs []float64
		wantOmittedPagination  bool
	}{
		{
			name:        "nil request validation",
			wantErrorIs: order.ErrGetOrdersRequestIsNil,
		},
		{
			name:             "instrument load failure",
			request:          &order.MultiOrderRequest{AssetType: asset.Spot, Type: order.AnyType, Side: order.AnySide},
			response:         `{`,
			wantError:        true,
			wantRequestCount: 1,
		},
		{
			name:        "REST empty pair formatting failure",
			request:     &order.MultiOrderRequest{Pairs: currency.Pairs{currency.EMPTYPAIR}, AssetType: asset.Spot, Type: order.AnyType, Side: order.AnySide},
			instruments: map[string]int64{"BTCUSD": 123},
			wantErrorIs: currency.ErrCurrencyPairEmpty,
		},
		{
			name:         "REST mapped pair success",
			request:      &order.MultiOrderRequest{Pairs: currency.Pairs{currency.NewBTCUSD()}, AssetType: asset.Spot, Type: order.AnyType, Side: order.AnySide},
			instruments:  map[string]int64{"BTCUSD": 123},
			enabledPairs: currency.Pairs{currency.NewBTCUSD()},
			response:     validTradeHistoryResponse,
			wantOrders: order.FilteredOrders{{
				OrderID:  "42",
				Amount:   2,
				Price:    10,
				Exchange: "COINUT",
				Side:     order.Buy,
				Date:     time.Unix(1700000000, 0),
				Pair:     currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter),
			}},
			wantRequestCount:       1,
			wantTradeInstrumentIDs: []float64{123},
			wantOmittedPagination:  true,
		},
		{
			name:                   "REST unmapped pair falls back to all instruments",
			request:                &order.MultiOrderRequest{Pairs: currency.Pairs{currency.NewBTCUSD()}, AssetType: asset.Spot, Type: order.AnyType, Side: order.AnySide},
			instruments:            map[string]int64{"ETHUSDT": 456, "LTCUSDT": 123},
			response:               emptyTradeHistoryResponse,
			wantOrders:             order.FilteredOrders{},
			wantRequestCount:       2,
			wantTradeInstrumentIDs: []float64{123, 456},
			wantOmittedPagination:  true,
		},
		{
			name:        "disabled spot store fails enabled pairs",
			request:     &order.MultiOrderRequest{AssetType: asset.Spot, Type: order.AnyType, Side: order.AnySide},
			instruments: map[string]int64{"LTCUSDT": 123},
			disableSpot: true,
			wantErrorIs: asset.ErrNotEnabled,
		},
		{
			name:               "missing request format fails pair format",
			request:            &order.MultiOrderRequest{AssetType: asset.Spot, Type: order.AnyType, Side: order.AnySide},
			instruments:        map[string]int64{"LTCUSDT": 123},
			clearRequestFormat: true,
			wantErrorIs:        currency.ErrPairFormatIsNil,
		},
		{
			name:                   "REST trade history decode failure",
			request:                &order.MultiOrderRequest{Pairs: currency.Pairs{currency.NewBTCUSD()}, AssetType: asset.Spot, Type: order.AnyType, Side: order.AnySide},
			instruments:            map[string]int64{"BTCUSD": 123},
			enabledPairs:           currency.Pairs{currency.NewBTCUSD()},
			response:               `{`,
			wantError:              true,
			wantRequestCount:       1,
			wantTradeInstrumentIDs: []float64{123},
			wantOmittedPagination:  true,
		},
		{
			name:                   "REST malformed instrument pair conversion",
			request:                &order.MultiOrderRequest{AssetType: asset.Spot, Type: order.AnyType, Side: order.AnySide},
			instruments:            map[string]int64{"": 123},
			response:               validTradeHistoryResponse,
			wantError:              true,
			wantRequestCount:       1,
			wantTradeInstrumentIDs: []float64{123},
			wantOmittedPagination:  true,
		},
		{
			name:                   "REST invalid order side",
			request:                &order.MultiOrderRequest{Pairs: currency.Pairs{currency.NewBTCUSD()}, AssetType: asset.Spot, Type: order.AnyType, Side: order.AnySide},
			instruments:            map[string]int64{"BTCUSD": 123},
			enabledPairs:           currency.Pairs{currency.NewBTCUSD()},
			response:               invalidSideResponse,
			wantErrorIs:            order.ErrSideIsInvalid,
			wantRequestCount:       1,
			wantTradeInstrumentIDs: []float64{123},
			wantOmittedPagination:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				requestMutex sync.Mutex
				requests     []map[string]any
			)
			server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				err := json.NewDecoder(r.Body).Decode(&payload)
				requestMutex.Lock()
				requests = append(requests, payload)
				requestMutex.Unlock()
				assert.NoError(t, err, "GetOrderHistory fixture request decoding should not error")
				response := tc.response
				if response == "" {
					response = emptyTradeHistoryResponse
				}
				_, err = w.Write([]byte(response))
				assert.NoError(t, err, "GetOrderHistory fixture response writing should not error")
			}))

			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "GetOrderHistory exchange setup must not error")
			ex.SkipAuthCheck = true
			require.NoError(t, ex.SetHTTPClient(server.Client()), "GetOrderHistory HTTP client setup must not error")
			require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "GetOrderHistory REST endpoint setup must not error")
			for instrument, id := range tc.instruments {
				ex.instrumentMap.Seed(instrument, id)
			}
			if tc.enabledPairs != nil {
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, tc.enabledPairs, false), "GetOrderHistory available-pair setup must not error")
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, tc.enabledPairs, true), "GetOrderHistory enabled-pair setup must not error")
			}
			if tc.disableSpot {
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "GetOrderHistory disabled-asset setup must not error")
			}
			if tc.clearRequestFormat {
				ex.CurrencyPairs.RequestFormat = nil
			}

			orders, err := ex.GetOrderHistory(t.Context(), tc.request)
			switch {
			case tc.wantErrorIs != nil:
				assert.ErrorIs(t, err, tc.wantErrorIs, "GetOrderHistory should error correctly")
			case tc.wantError:
				assert.Error(t, err, "GetOrderHistory should error")
			default:
				require.NoError(t, err, "GetOrderHistory must not error")
			}
			if tc.wantOrders != nil {
				assert.Equal(t, tc.wantOrders, orders, "GetOrderHistory should return the correct orders")
			}

			requestMutex.Lock()
			capturedRequests := append([]map[string]any(nil), requests...)
			requestMutex.Unlock()
			assert.Len(t, capturedRequests, tc.wantRequestCount, "GetOrderHistory should send the correct number of REST requests")
			var instrumentIDs []float64
			for _, request := range capturedRequests {
				if request["request"] != coinutTradeHistory {
					continue
				}
				if tc.wantOmittedPagination {
					assert.NotContains(t, request, "start", "GetOrderHistory request should omit start")
					assert.NotContains(t, request, "limit", "GetOrderHistory request should omit limit")
				}
				instrumentID, ok := request["inst_id"].(float64)
				require.True(t, ok, "GetOrderHistory request instrument ID must be numeric")
				instrumentIDs = append(instrumentIDs, instrumentID)
			}
			sort.Float64s(instrumentIDs)
			assert.Equal(t, tc.wantTradeInstrumentIDs, instrumentIDs, "GetOrderHistory should request the correct instruments")
		})
	}

	for _, tc := range []struct {
		name        string
		mode        string
		instruments map[string]int64
		wantError   bool
		wantErrorIs error
		wantOrders  int
		wantStarts  []int64
	}{
		{
			name:        "websocket valid single trade",
			mode:        "single",
			instruments: map[string]int64{"BTCUSD": 123},
			wantOrders:  1,
			wantStarts:  []int64{0},
		},
		{
			name:        "websocket partial results on second page error",
			mode:        "second page error",
			instruments: map[string]int64{"BTCUSD": 123},
			wantError:   true,
			wantOrders:  100,
			wantStarts:  []int64{0, 100},
		},
		{
			name:        "websocket malformed instrument pair conversion",
			mode:        "malformed pair",
			instruments: map[string]int64{"": 456, "BTCUSD": 123},
			wantError:   true,
			wantStarts:  []int64{0},
		},
		{
			name:        "websocket invalid order side",
			mode:        "invalid side",
			instruments: map[string]int64{"BTCUSD": 123},
			wantErrorIs: order.ErrSideIsInvalid,
			wantStarts:  []int64{0},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				requestMutex sync.Mutex
				requests     []WsTradeHistoryRequest
			)
			server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, payload []byte, conn *gws.Conn) error {
				var request WsTradeHistoryRequest
				if err := json.Unmarshal(payload, &request); err != nil {
					return err
				}
				requestMutex.Lock()
				requests = append(requests, request)
				requestMutex.Unlock()

				status := []string{"OK"}
				trades := make([]map[string]any, 0, 1)
				tradeCount := 1
				instrumentID := int64(123)
				side := "BUY"
				if tc.mode == "second page error" {
					if request.Start == 100 {
						status = []string{"ERROR"}
						tradeCount = 0
					} else {
						tradeCount = 100
						trades = make([]map[string]any, 0, tradeCount)
					}
				}
				if tc.mode == "malformed pair" {
					instrumentID = 456
				}
				if tc.mode == "invalid side" {
					side = "INVALID"
				}
				for i := range tradeCount {
					trades = append(trades, map[string]any{
						"client_ord_id": i + 1000,
						"inst_id":       instrumentID,
						"open_qty":      "0.5",
						"order_id":      i + 42,
						"price":         "10",
						"qty":           "2",
						"side":          side,
						"status":        []string{"FILLED"},
						"timestamp":     1700000000,
					})
				}
				response, err := json.Marshal(map[string]any{
					"nonce":        request.Nonce,
					"reply":        "trade_history",
					"status":       status,
					"total_number": len(trades),
					"trades":       trades,
				})
				if err != nil {
					return err
				}
				return conn.WriteMessage(gws.TextMessage, response)
			}))
			server.Start()

			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "GetOrderHistory exchange setup must not error")
			for instrument, id := range tc.instruments {
				ex.instrumentMap.Seed(instrument, id)
			}
			ex.API.AuthenticatedWebsocketSupport = false
			ex.Features.Subscriptions = nil
			require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(server.URL, "http")), "GetOrderHistory websocket URL setup must not error")
			ex.Websocket.SetSubscriptionsNotRequired()
			t.Cleanup(func() {
				if err := ex.Websocket.Disable(); err != nil {
					assert.ErrorIs(t, err, websocket.ErrAlreadyDisabled, "GetOrderHistory websocket should disable")
				}
				if err := ex.Websocket.Shutdown(); err != nil {
					assert.ErrorIs(t, err, websocket.ErrNotConnected, "GetOrderHistory websocket should shut down")
				}
			})
			require.NoError(t, ex.Websocket.Enable(t.Context()), "GetOrderHistory websocket connection must not error")
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)

			orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
				Pairs:     currency.Pairs{currency.NewBTCUSD()},
				AssetType: asset.Spot,
				Type:      order.AnyType,
				Side:      order.AnySide,
			})
			switch {
			case tc.wantErrorIs != nil:
				assert.ErrorIs(t, err, tc.wantErrorIs, "GetOrderHistory should error correctly")
			case tc.wantError:
				assert.Error(t, err, "GetOrderHistory should error")
			default:
				require.NoError(t, err, "GetOrderHistory must not error")
			}
			assert.Len(t, orders, tc.wantOrders, "GetOrderHistory should return the correct number of websocket orders")
			if tc.mode == "single" {
				require.Len(t, orders, 1, "GetOrderHistory must return one websocket order")
				assert.Equal(t, "42", orders[0].OrderID, "GetOrderHistory should return the correct websocket order ID")
				assert.Equal(t, currency.NewBTCUSD(), orders[0].Pair, "GetOrderHistory should return the correct websocket pair")
				assert.Equal(t, order.Buy, orders[0].Side, "GetOrderHistory should return the correct websocket side")
			}

			requestMutex.Lock()
			capturedRequests := append([]WsTradeHistoryRequest(nil), requests...)
			requestMutex.Unlock()
			starts := make([]int64, len(capturedRequests))
			for i := range capturedRequests {
				starts[i] = capturedRequests[i].Start
				assert.Equal(t, int64(100), capturedRequests[i].Limit, "GetOrderHistory websocket request should use the correct page limit")
			}
			assert.Equal(t, tc.wantStarts, starts, "GetOrderHistory should request the correct websocket pages")
		})
	}
}

// Any tests below this line have the ability to impact your orders on the exchange. Enable canManipulateRealOrders to run them
// ----------------------------------------------------------------------------------------------------------------------------

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	for _, clientOrderID := range []string{"", "bogus", "-1", "4294967296"} {
		t.Run("invalid client order ID "+clientOrderID, func(t *testing.T) {
			t.Parallel()
			h := new(Exchange)
			require.NoError(t, testexch.Setup(h), "exchange must initialise")
			_, err := h.SubmitOrder(t.Context(), &order.Submit{Exchange: h.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 100, Amount: 1, ClientID: "123", ClientOrderID: clientOrderID})
			require.ErrorIs(t, err, errInvalidClientOrderID, "invalid unsigned client order IDs must be rejected")
		})
	}

	for _, tc := range []struct {
		name, body string
		wantErr    error
	}{
		{name: "accepted", body: `{"status":["OK"],"reply":"order_accepted","order_id":123}`},
		{name: "rejected", body: `{"status":["OK"],"reply":"order_rejected","reasons":["invalid-order"]}`, wantErr: request.ErrAuthRequestFailed},
	} {
		t.Run("client order identifier on the wire "+tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&payload), "order payload should decode") {
					return
				}
				assert.Equal(t, 4242.0, payload["client_ord_id"], "dedicated client order ID should reach the exchange")
				_, err := w.Write([]byte(tc.body))
				assert.NoError(t, err, "mock response should write")
			}))
			t.Cleanup(server.Close)
			h := new(Exchange)
			require.NoError(t, testexch.Setup(h), "exchange must initialise")
			h.SkipAuthCheck = true
			h.SetCredentials(&accounts.Credentials{Key: "key", Secret: "c2VjcmV0", ClientID: "account"})
			require.NoError(t, h.SetHTTPClient(server.Client()), "mock HTTP client must install")
			require.NoError(t, h.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "mock endpoint must install")
			h.instrumentMap.Seed("BTCUSD", 1)
			submission := &order.Submit{Exchange: h.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 100, Amount: 1, ClientID: "account", ClientOrderID: "4242"}
			response, err := h.SubmitOrder(t.Context(), submission)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr, "rejected orders must preserve the request sentinel")
				assert.Nil(t, response, "rejected orders should not return a successful response")
				return
			}
			require.NoError(t, err, "order must accept the dedicated client order ID")
			assert.Equal(t, "4242", response.ClientOrderID, "response should retain the client order ID")
			assert.Equal(t, "account", submission.ClientID, "submission should retain its account identifier")
		})
	}
	for _, tc := range []struct {
		name          string
		clientOrderID uint32
	}{
		{name: "minimum positive identifier", clientOrderID: 1},
		{name: "ordinary identifier", clientOrderID: 4242},
		{name: "maximum identifier", clientOrderID: math.MaxUint32},
	} {
		t.Run("client order identifier over the websocket "+tc.name, func(t *testing.T) {
			t.Parallel()
			// WebSockets start with an HTTP upgrade; the handler below inspects the order frame.
			server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, payload []byte, conn *gws.Conn) error {
				var req WsSubmitOrderRequest
				if err := json.Unmarshal(payload, &req); err != nil {
					return err
				}
				if req.Request != "new_order" {
					return nil
				}
				assert.Equal(t, int64(tc.clientOrderID), req.OrderID, "dedicated client order ID should reach Coinut over the websocket")
				return conn.WriteMessage(gws.TextMessage, []byte(`{"nonce":`+strconv.FormatInt(req.Nonce, 10)+`,"reply":"order_accepted","status":["OK"],"order_id":42,"inst_id":7,"side":"BUY","qty":"2","price":"100","open_qty":"2"}`))
			}))
			server.Start()
			h := new(Exchange)
			require.NoError(t, testexch.Setup(h), "exchange must initialise")
			h.instrumentMap.Seed("LTCUSDT", 7)
			h.API.AuthenticatedWebsocketSupport = false
			h.Features.Subscriptions = nil
			require.NoError(t, h.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(server.URL, "http")), "mock websocket URL must install")
			h.Websocket.SetSubscriptionsNotRequired()
			t.Cleanup(func() {
				if err := h.Websocket.Disable(); err != nil {
					assert.ErrorIs(t, err, websocket.ErrAlreadyDisabled, "mock websocket should disable")
				}
				if err := h.Websocket.Shutdown(); err != nil {
					assert.ErrorIs(t, err, websocket.ErrNotConnected, "mock websocket should shut down")
				}
			})
			require.NoError(t, h.Websocket.Enable(t.Context()), "mock websocket must connect")
			h.Websocket.SetCanUseAuthenticatedEndpoints(true)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			submission := &order.Submit{Exchange: h.Name, Pair: currency.NewPair(currency.LTC, currency.USDT), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 100, Amount: 2, ClientID: "account", ClientOrderID: strconv.FormatUint(uint64(tc.clientOrderID), 10)}
			response, err := h.SubmitOrder(ctx, submission)
			require.NoError(t, err, "websocket order must accept the dedicated client order ID")
			assert.Equal(t, "42", response.OrderID, "websocket order ID should be returned")
			assert.Equal(t, submission.ClientOrderID, response.ClientOrderID, "response should retain the client order ID")
			assert.Equal(t, "account", submission.ClientID, "submission should retain its account identifier")
		})
	}
	sharedtestvalues.SkipTestIfCannotManipulateOrders(t, e, canManipulateRealOrders)

	orderSubmission := &order.Submit{
		Exchange: e.Name,
		Pair: currency.Pair{
			Base:  currency.BTC,
			Quote: currency.USD,
		},
		Side:          order.Buy,
		Type:          order.Limit,
		Price:         1,
		Amount:        1,
		ClientOrderID: "123",
		AssetType:     asset.Spot,
	}
	response, err := e.SubmitOrder(t.Context(), orderSubmission)
	if sharedtestvalues.AreAPICredentialsSet(e) && (err != nil || response.Status != order.New) {
		t.Errorf("Order failed to be placed: %v", err)
	} else if !sharedtestvalues.AreAPICredentialsSet(e) && err == nil {
		t.Error("Expecting an error when no keys are set")
	}
}

func TestCancelExchangeOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCannotManipulateOrders(t, e, canManipulateRealOrders)

	currencyPair := currency.NewBTCUSD()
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

func TestGetAccountInfo(t *testing.T) {
	t.Parallel()
	if apiCredentials.Key != "" || apiCredentials.ClientID != "" {
		_, err := e.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error")
	} else {
		_, err := e.UpdateAccountBalances(t.Context(), asset.Spot)
		require.Error(t, err, "UpdateAccountBalances must error")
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
	if err != common.ErrFunctionNotSupported {
		t.Errorf("Expected 'Not supported', received %v", err)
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
	_, err := e.GetDepositAddress(t.Context(), currency.BTC, "", "")
	if err == nil {
		t.Error("GetDepositAddress() function unsupported cannot be nil")
	}
}

func TestWsAuthGetAccountBalance(t *testing.T) {
	setupWSTestAuth(t)
	if _, err := e.wsGetAccountBalance(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestWsAuthSubmitOrder(t *testing.T) {
	setupWSTestAuth(t)
	if !canManipulateRealOrders {
		t.Skip("API keys set, canManipulateRealOrders false, skipping test")
	}
	ord := WsSubmitOrderParameters{
		Amount:   1,
		Currency: currency.NewPair(currency.LTC, currency.BTC),
		OrderID:  1,
		Price:    1,
		Side:     order.Buy,
	}
	if _, err := e.wsSubmitOrder(t.Context(), &ord); err != nil {
		t.Error(err)
	}
}

func TestWsAuthSubmitOrders(t *testing.T) {
	setupWSTestAuth(t)
	if !canManipulateRealOrders {
		t.Skip("API keys set, canManipulateRealOrders false, skipping test")
	}
	order1 := WsSubmitOrderParameters{
		Amount:   1,
		Currency: currency.NewPair(currency.LTC, currency.BTC),
		OrderID:  1,
		Price:    1,
		Side:     order.Buy,
	}
	order2 := WsSubmitOrderParameters{
		Amount:   3,
		Currency: currency.NewPair(currency.LTC, currency.BTC),
		OrderID:  2,
		Price:    2,
		Side:     order.Buy,
	}
	_, err := e.wsSubmitOrders(t.Context(), []WsSubmitOrderParameters{order1, order2})
	if err != nil {
		t.Error(err)
	}
}

func TestWsAuthCancelOrders(t *testing.T) {
	setupWSTestAuth(t)
	if !canManipulateRealOrders {
		t.Skip("API keys set, canManipulateRealOrders false, skipping test")
	}
	ord := WsCancelOrderParameters{
		Currency: currency.NewPair(currency.LTC, currency.BTC),
		OrderID:  1,
	}
	order2 := WsCancelOrderParameters{
		Currency: currency.NewPair(currency.LTC, currency.BTC),
		OrderID:  2,
	}
	resp, err := e.wsCancelOrders(t.Context(), []WsCancelOrderParameters{ord, order2})
	if err != nil {
		t.Error(err)
	}
	if resp.Status[0] != "OK" {
		t.Error("Order failed to cancel")
	}
}

func TestWsAuthCancelOrdersWrapper(t *testing.T) {
	setupWSTestAuth(t)
	if !canManipulateRealOrders {
		t.Skip("API keys set, canManipulateRealOrders false, skipping test")
	}
	orderDetails := order.Cancel{
		Pair: currency.NewPair(currency.LTC, currency.BTC),
	}
	_, err := e.CancelAllOrders(t.Context(), &orderDetails)
	if err != nil {
		t.Error(err)
	}
}

func TestWsAuthCancelOrder(t *testing.T) {
	setupWSTestAuth(t)
	if !canManipulateRealOrders {
		t.Skip("API keys set, canManipulateRealOrders false, skipping test")
	}
	ord := &WsCancelOrderParameters{
		Currency: currency.NewPair(currency.LTC, currency.BTC),
		OrderID:  1,
	}
	resp, err := e.wsCancelOrder(t.Context(), ord)
	if err != nil {
		t.Error(err)
	}
	if len(resp.Status) >= 1 && resp.Status[0] != "OK" {
		t.Errorf("Failed to cancel order")
	}
}

func TestWsAuthGetOpenOrders(t *testing.T) {
	setupWSTestAuth(t)
	_, err := e.wsGetOpenOrders(t.Context(), currency.NewPair(currency.LTC, currency.BTC).String())
	if err != nil {
		t.Error(err)
	}
}

func TestCurrencyMapIsLoaded(t *testing.T) {
	t.Parallel()
	var i instrumentMap
	if l := i.IsLoaded(); l {
		t.Error("unexpected result")
	}

	i.Seed("BTCUSD", 1337)
	if l := i.IsLoaded(); !l {
		t.Error("unexpected result")
	}
}

func TestCurrencyMapSeed(t *testing.T) {
	t.Parallel()
	var i instrumentMap
	// Test non-seeded lookups
	if id := i.LookupInstrument(1234); id != "" {
		t.Error("unexpected result")
	}
	if id := i.LookupID("BLAH"); id != 0 {
		t.Error("unexpected result")
	}

	// Test seeded lookups
	i.Seed("BTCUSD", 1337)
	if id := i.LookupID("BTCUSD"); id != 1337 {
		t.Error("unexpected result")
	}
	if id := i.LookupInstrument(1337); id != "BTCUSD" {
		t.Error("unexpected result")
	}

	// Test invalid lookups
	if id := i.LookupInstrument(1234); id != "" {
		t.Error("unexpected result")
	}
	if id := i.LookupID("BLAH"); id != 0 {
		t.Error("unexpected result")
	}

	// Test seeding existing item
	i.Seed("BTCUSD", 1234)
	if id := i.LookupID("BTCUSD"); id != 1337 {
		t.Error("unexpected result")
	}
	if id := i.LookupInstrument(1337); id != "BTCUSD" {
		t.Error("unexpected result")
	}
}

func TestCurrencyMapInstrumentIDs(t *testing.T) {
	t.Parallel()

	var i instrumentMap
	assert.Empty(t, i.GetInstrumentIDs())

	// Seed the instrument map
	i.Seed("BTCUSD", 1234)
	i.Seed("LTCUSD", 1337)

	// Test 2 valid instruments and one invalid
	ids := i.GetInstrumentIDs()
	assert.Contains(t, ids, int64(1234))
	assert.Contains(t, ids, int64(1337))
	assert.NotContains(t, ids, int64(4321))
}

func TestGetNonce(t *testing.T) {
	result := getNonce()
	for range 100000 {
		if result <= 0 || result > coinutMaxNonce {
			t.Fatal("invalid nonce value")
		}
	}
}

func TestWsOrderbook(t *testing.T) {
	pressXToJSON := []byte(`{
  "buy":
   [ { "count": 1, "price": "751.34500000", "qty": "0.01000000" },
   { "count": 1, "price": "751.00000000", "qty": "0.01000000" },
   { "count": 7, "price": "750.00000000", "qty": "0.07000000" } ],
  "sell":
   [ { "count": 6, "price": "750.58100000", "qty": "0.06000000" },
     { "count": 1, "price": "750.58200000", "qty": "0.01000000" },
     { "count": 1, "price": "750.58300000", "qty": "0.01000000" } ],
  "inst_id": 1,
  "nonce": 704114,
  "total_buy": "67.52345000",
  "total_sell": "0.08000000",
  "reply": "inst_order_book",
  "status": [ "OK" ]
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}

	pressXToJSON = []byte(`{ "count": 7,
  "inst_id": 1,
  "price": "750.58100000",
  "qty": "0.07000000",
  "total_buy": "120.06412000",
  "reply": "inst_order_book_update",
  "side": "BUY",
  "trans_id": 169384
}`)
	err = e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsTicker(t *testing.T) {
	pressXToJSON := []byte(`{
  "highest_buy": "750.58100000",
  "inst_id": 1,
  "last": "752.00000000",
  "lowest_sell": "752.00000000",
  "reply": "inst_tick",
  "timestamp": 1481355058109705,
  "trans_id": 170064,
  "volume": "0.07650000",
  "volume24": "56.07650000"
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWebsocketHandleData(t *testing.T) {
	t.Parallel()
	heartbeat := []byte(`{"nonce":1,"reply":"hb","status":["OK"]}`)

	t.Run("heartbeat replies are handled when nothing has connected", func(t *testing.T) {
		t.Parallel()
		h := new(Exchange)
		require.NoError(t, testexch.Setup(h), "exchange must initialise")
		for i := range 2 {
			done := make(chan error, 1)
			go func() { done <- h.wsHandleData(t.Context(), heartbeat) }()
			select {
			case err := <-done:
				require.NoErrorf(t, err, "heartbeat reply %d must not error", i+1)
			case <-time.After(time.Second):
				require.FailNowf(t, "heartbeat reply must not block", "reply %d", i+1)
			}
		}
		assert.Empty(t, h.Websocket.DataHandler.C, "heartbeat replies should not be relayed to the data handler")
	})

	t.Run("heartbeat replies do not stall the connection reader", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, payload []byte, conn *gws.Conn) error {
			var req WsSubmitOrderRequest
			if err := json.Unmarshal(payload, &req); err != nil {
				return err
			}
			if req.Request != "new_order" {
				return nil
			}
			// The heartbeat nonce must differ from the order's nonce, so the order reply is the only match for the request
			hb := []byte(`{"nonce":` + strconv.FormatInt(req.Nonce+1, 10) + `,"reply":"hb","status":["OK"]}`)
			for range 2 {
				if err := conn.WriteMessage(gws.TextMessage, hb); err != nil {
					return err
				}
			}
			return conn.WriteMessage(gws.TextMessage, []byte(`{"nonce":`+strconv.FormatInt(req.Nonce, 10)+`,"reply":"order_accepted","status":["OK"],"order_id":42,"inst_id":7,"side":"BUY","qty":"2","price":"100","open_qty":"2"}`))
		}))
		server.Start()
		h := new(Exchange)
		require.NoError(t, testexch.Setup(h), "exchange must initialise")
		h.instrumentMap.Seed("LTCUSDT", 7)
		h.API.AuthenticatedWebsocketSupport = false
		h.Features.Subscriptions = nil
		require.NoError(t, h.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(server.URL, "http")), "mock websocket URL must install")
		h.Websocket.SetSubscriptionsNotRequired()
		t.Cleanup(func() {
			if err := h.Websocket.Disable(); err != nil {
				assert.ErrorIs(t, err, websocket.ErrAlreadyDisabled, "mock websocket should disable")
			}
			// Shutdown waits for every routine the websocket started, so bound it: a stuck reader fails the test instead of hanging it
			stopped := make(chan error, 1)
			go func() { stopped <- h.Websocket.Shutdown() }()
			select {
			case err := <-stopped:
				if err != nil {
					assert.ErrorIs(t, err, websocket.ErrNotConnected, "mock websocket should shut down")
				}
			case <-time.After(30 * time.Second):
				assert.Fail(t, "Shutdown should stop every routine the websocket started")
			}
		})
		require.NoError(t, h.Websocket.Enable(t.Context()), "mock websocket must connect")
		h.Websocket.SetCanUseAuthenticatedEndpoints(true)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		response, err := h.SubmitOrder(ctx, &order.Submit{Exchange: h.Name, Pair: currency.NewPair(currency.LTC, currency.USDT), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 100, Amount: 2, ClientID: "account", ClientOrderID: "1"})
		require.NoError(t, err, "order reply after two heartbeat replies must be read")
		assert.Equal(t, "42", response.OrderID, "websocket order ID should be returned")
	})
}

func TestWsGetInstruments(t *testing.T) {
	pressXToJSON := []byte(`{
   "SPOT":{
      "LTCBTC":[
         {
            "base":"LTC",
            "inst_id":1,
            "decimal_places":5,
            "quote":"BTC"
         }
      ],
      "ETHBTC":[
         {
            "quote":"BTC",
            "base":"ETH",
            "decimal_places":5,
            "inst_id":2
         }
      ]
   },
   "nonce":39116,
   "reply":"inst_list",
   "status":[
      "OK"
   ]
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
	if e.instrumentMap.LookupID("ETHBTC") != 2 {
		t.Error("Expected id to load")
	}
}

func TestWsTrades(t *testing.T) {
	pressXToJSON := []byte(`{
  "inst_id": 1,
  "nonce": 450319,
  "reply": "inst_trade",
  "status": [
    "OK"
  ],
  "trades": [
    {
      "price": "750.00000000",
      "qty": "0.01000000",
      "side": "BUY",
      "timestamp": 1481193563288963,
      "trans_id": 169514
    },
    {
      "price": "750.00000000",
      "qty": "0.01000000",
      "side": "BUY",
      "timestamp": 1481193345279104,
      "trans_id": 169510
    },
    {
      "price": "750.00000000",
      "qty": "0.01000000",
      "side": "BUY",
      "timestamp": 1481193333272230,
      "trans_id": 169506
    },
    {
      "price": "750.00000000",
      "qty": "0.01000000",
      "side": "BUY",
      "timestamp": 1481193007342874,
      "trans_id": 169502
    }]
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}

	pressXToJSON = []byte(`{
  "inst_id": 1,
  "price": "750.58300000",
  "reply": "inst_trade_update",
  "side": "BUY",
  "timestamp": 0,
  "trans_id": 169478
}`)
	err = e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsLogin(t *testing.T) {
	pressXToJSON := []byte(`{
   "api_key":"b46e658f-d4c4-433c-b032-093423b1aaa4",
   "country":"NA",
   "email":"tester@test.com",
   "failed_times":0,
   "lang":"en_US",
   "nonce":829055,
   "otp_enabled":false,
   "products_enabled":[
      "SPOT",
      "FUTURE",
      "BINARY_OPTION",
      "OPTION"
   ],
   "reply":"login",
   "session_id":"f8833081-af69-4266-904d-eea088cdcc52",
   "status":[
      "OK"
   ],
   "timezone":"Asia/Singapore",
   "unverified_email":"",
   "username":"test"
}`)
	ctx := accounts.DeployCredentialsToContext(t.Context(),
		&accounts.Credentials{Key: "b46e658f-d4c4-433c-b032-093423b1aaa4", ClientID: "dummy"})
	err := e.wsHandleData(ctx, pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsAccountBalance(t *testing.T) {
	pressXToJSON := []byte(`{
  "nonce": 306254,
  "status": [
    "OK"
  ],
  "BTC": "192.46630415",
  "LTC": "6000.00000000",
  "ETC": "800.00000000",
  "ETH": "496.99938000",
  "floating_pl": "0.00000000",
  "initial_margin": "0.00000000",
  "realized_pl": "0.00000000",
  "maintenance_margin": "0.00000000",
  "equity": "192.46630415",
  "reply": "user_balance",
  "trans_id": 15159032
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsOrder(t *testing.T) {
	pressXToJSON := []byte(`{
      "nonce":956475,
      "status":[
         "OK"
      ],
      "order_id":1,
      "open_qty": "0.01",
      "inst_id": 490590,
      "qty":"0.01",
      "client_ord_id": 1345,
      "order_price":"750.581",
      "reply":"order_accepted",
      "side":"SELL",
      "trans_id":127303
   }`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}

	pressXToJSON = []byte(` {
    "commission": {
      "amount": "0.00799000",
      "currency": "USD"
    },
    "fill_price": "799.00000000",
    "fill_qty": "0.01000000",
    "nonce": 956475,
    "order": {
      "client_ord_id": 12345,
      "inst_id": 490590,
      "open_qty": "0.00000000",
      "order_id": 721923,
      "price": "748.00000000",
      "qty": "0.01000000",
      "side": "SELL",
      "timestamp": 1482903034617491
    },
    "reply": "order_filled",
    "status": [
      "OK"
    ],
    "timestamp": 1482903034617491,
    "trans_id": 20859252
  }`)
	err = e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}

	pressXToJSON = []byte(` {
    "nonce": 275825,
    "status": [
        "OK"
    ],
    "order_id": 7171,
    "open_qty": "100000.00000000",
    "price": "750.60000000",
    "inst_id": 490590,
    "reasons": [
        "NOT_ENOUGH_BALANCE"
    ],
    "client_ord_id": 4,
    "timestamp": 1482080535098689,
    "reply": "order_rejected",
    "qty": "100000.00000000",
    "side": "BUY",
    "trans_id": 3282993
}`)
	err = e.wsHandleData(t.Context(), pressXToJSON)
	if err == nil {
		t.Error("Expected not enough balance error")
	}
}

func TestWsOrders(t *testing.T) {
	pressXToJSON := []byte(`[
  {
    "nonce": 621701,
    "status": [
      "OK"
    ],
    "order_id": 331,
    "open_qty": "0.01000000",
    "price": "750.58100000",
    "inst_id": 490590,
    "client_ord_id": 1345,
    "timestamp": 1490713990542441,
    "reply": "order_accepted",
    "qty": "0.01000000",
    "side": "SELL",
    "trans_id": 15155495
  },
  {
    "nonce": 621701,
    "status": [
      "OK"
    ],
    "order_id": 332,
    "open_qty": "0.01000000",
    "price": "750.32100000",
    "inst_id": 490590,
    "client_ord_id": 50001346,
    "timestamp": 1490713990542441,
    "reply": "order_accepted",
    "qty": "0.01000000",
    "side": "BUY",
    "trans_id": 15155497
  }
]`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsOpenOrders(t *testing.T) {
	pressXToJSON := []byte(`{
    "nonce": 1234,
    "reply": "user_open_orders",
    "status": [
        "OK"
    ],
    "orders": [
        {
            "order_id": 35,
            "open_qty": "0.01000000",
            "price": "750.58200000",
            "inst_id": 490590,
            "client_ord_id": 4,
            "timestamp": 1481138766081720,
            "qty": "0.01000000",
            "side": "BUY"
        },
        {
            "order_id": 30,
            "open_qty": "0.01000000",
            "price": "750.58100000",
            "inst_id": 490590,
            "client_ord_id": 5,
            "timestamp": 1481137697919617,
            "qty": "0.01000000",
            "side": "BUY"
        }
    ]
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsCancelOrder(t *testing.T) {
	pressXToJSON := []byte(` {
    "nonce": 547201,
    "reply": "cancel_order",
    "order_id": 1,
    "client_ord_id": 13556,
    "status": [
      "OK"
    ]
  }`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsCancelOrders(t *testing.T) {
	pressXToJSON := []byte(`{
  "nonce": 547201,
  "reply": "cancel_orders",
  "status": [
    "OK"
  ],
  "results": [
    {
      "order_id": 329,
      "status": "OK",
      "inst_id": 490590,
      "client_ord_id": 13561
    },
    {
      "order_id": 332,
      "status": "OK",
      "inst_id": 490590,
      "client_ord_id": 13562
    }
  ],
  "trans_id": 15166063
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestWsOrderHistory(t *testing.T) {
	pressXToJSON := []byte(`{
  "nonce": 326181,
  "reply": "trade_history",
  "status": [
    "OK"
  ],
  "total_number": 261,
  "trades": [
    {
      "commission": {
        "amount": "0.00000100",
        "currency": "BTC"
      },
      "order": {
        "client_ord_id": 297125564,
        "inst_id": 490590,
        "open_qty": "0.00000000",
        "order_id": 721327,
        "price": "1.00000000",
        "qty": "0.00100000",
        "side": "SELL",
        "timestamp": 1482490337560987
      },
      "fill_price": "1.00000000",
      "fill_qty": "0.00100000",
      "timestamp": 1482490337560987,
      "trans_id": 10020695
    },
    {
      "commission": {
        "amount": "0.00000100",
        "currency": "BTC"
      },
      "order": {
        "client_ord_id": 297118937,
        "inst_id": 490590,
        "open_qty": "0.00000000",
        "order_id": 721326,
        "price": "1.00000000",
        "qty": "0.00100000",
        "side": "SELL",
        "timestamp": 1482490330557949
      },
      "fill_price": "1.00000000",
      "fill_qty": "0.00100000",
      "timestamp": 1482490330557949,
      "trans_id": 10020514
    }
  ]
}`)
	err := e.wsHandleData(t.Context(), pressXToJSON)
	if err != nil {
		t.Error(err)
	}
}

func TestStringToStatus(t *testing.T) {
	type TestCases struct {
		Case     string
		Quantity float64
		Result   order.Status
	}
	testCases := []TestCases{
		{Case: "order_accepted", Result: order.Active},
		{Case: "order_filled", Quantity: 1, Result: order.PartiallyFilled},
		{Case: "order_rejected", Result: order.Rejected},
		{Case: "order_filled", Result: order.Filled},
		{Case: "LOL", Result: order.UnknownStatus},
	}
	for i := range testCases {
		result, _ := stringToOrderStatus(testCases[i].Case, testCases[i].Quantity)
		if result != testCases[i].Result {
			t.Errorf("Expected: %v, received: %v", testCases[i].Result, result)
		}
	}
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	currencyPair, err := currency.NewPairFromString("LTC-USDT")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.GetRecentTrades(t.Context(), currencyPair, asset.Spot)
	if err != nil {
		t.Error(err)
	}
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	currencyPair, err := currency.NewPairFromString("BTCUSD")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.GetHistoricTrades(t.Context(),
		currencyPair, asset.Spot, time.Now().Add(-time.Minute*15), time.Now())
	if err != nil && err != common.ErrFunctionNotSupported {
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
			Pair:      currency.NewBTCUSD(),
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

func TestNewOrder(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte(`{"status":["OK"],"reply":"order_accepted","order_id":123}`))
		assert.NoError(t, err, "mock response should write")
	}))
	t.Cleanup(server.Close)
	h := new(Exchange)
	require.NoError(t, testexch.Setup(h), "exchange must initialise")
	h.SkipAuthCheck = true
	h.SetCredentials(&accounts.Credentials{Key: "key", ClientID: "account"})
	require.NoError(t, h.SetHTTPClient(server.Client()), "mock client must install")
	require.NoError(t, h.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "mock endpoint must install")
	response, err := h.NewOrder(t.Context(), 1, 1, 100, true, 4242)
	require.NoError(t, err, "successful order must decode")
	require.NotNil(t, response, "decoded response must be returned after the request finishes")
}

func TestGenerateDefaultSubscriptions(t *testing.T) {
	t.Parallel()

	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	pairs := currency.Pairs{currency.NewPair(currency.LTC, currency.USDT), currency.NewPair(currency.ETH, currency.BTC)}
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, pairs, false), "StorePairs must not error for available pairs")
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, pairs, true), "StorePairs must not error for enabled pairs")

	subs, err := ex.GenerateDefaultSubscriptions(t.Context())
	require.NoError(t, err, "GenerateDefaultSubscriptions must not error")
	_, err = subscription.NewExpandedList(subs)
	require.NoError(t, err, "GenerateDefaultSubscriptions must return subscriptions the websocket manager accepts")

	exp := make(subscription.List, 0, 6)
	for i, symbol := range []string{"LTC-USDT", "ETH-BTC"} {
		for _, channel := range []string{"inst_tick", "inst_order_book", "inst_trade"} {
			exp = append(exp, &subscription.Subscription{Channel: channel, QualifiedChannel: channel + ":" + symbol, Asset: asset.Spot, Pairs: pairs[i : i+1]})
		}
	}
	assert.Len(t, subs, len(exp), "GenerateDefaultSubscriptions should return each subscription once")
	testsubs.EqualLists(t, exp, subs)
}
