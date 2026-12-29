package coinut

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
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
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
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

	t.Run("markets without an instrument", func(t *testing.T) {
		ex := newMockRESTExchange(t, func(string) string { return listWithEmptyMarkets })
		require.NoError(t, ex.SeedInstruments(t.Context()), "SeedInstruments must not error")
		assert.Equal(t, map[string]int64{"LTCUSDT": 7, "LTCBTC": 1, "ETHBTC": 2}, ex.instrumentMap.Instruments, "each other market's first instrument should be added")
	})
}

func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()
	for _, transport := range mockTransports {
		t.Run("markets without an instrument over "+transport.name, func(t *testing.T) {
			t.Parallel()
			ex := transport.newExchange(t, func(string) string { return listWithEmptyMarkets })
			pairs, err := ex.FetchTradablePairs(t.Context(), asset.Spot)
			require.NoError(t, err, "FetchTradablePairs must not error")
			assert.ElementsMatch(t, currency.Pairs{currency.NewPair(currency.LTC, currency.BTC), currency.NewPair(currency.ETH, currency.BTC)}, pairs, "each other market's pair should be returned once")
			assert.Equal(t, map[string]int64{"LTCUSDT": 7, "LTCBTC": 1, "ETHBTC": 2}, ex.instrumentMap.Instruments, "each other market's first instrument should be added")
		})
	}

	for _, tc := range []struct{ name, reply, err string }{
		{name: "refused list", reply: `"status":["JSON_VALIDATION_FAILED"]`, err: "JSON_VALIDATION_FAILED"},
		{name: "name that is not a currency", reply: `"reply":"inst_list","status":["OK"],"SPOT":{"LTCBTC":[{"base":"L TC","inst_id":1,"decimal_places":5,"quote":"BTC"}]}`, err: "[L TC]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newMockRESTExchange(t, func(string) string { return tc.reply }).FetchTradablePairs(t.Context(), asset.Spot)
			assert.ErrorContains(t, err, tc.err, "FetchTradablePairs should return the cause")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		pairs, err := e.FetchTradablePairs(t.Context(), asset.Spot)
		require.NoError(t, err, "FetchTradablePairs must not error")
		assert.NotEmpty(t, pairs, "Coinut's markets should be returned")
	})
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
	t.Parallel()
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
			t.Parallel()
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
			t.Parallel()
			var (
				requestMutex sync.Mutex
				requests     []WsTradeHistoryRequest
			)
			ex := newMockRESTExchange(t, refuseRequests(t))
			connectMockWebsocket(t, ex, func(_ testing.TB, payload []byte, conn *gws.Conn) error {
				var req WsTradeHistoryRequest
				if err := json.Unmarshal(payload, &req); err != nil {
					return err
				}
				requestMutex.Lock()
				requests = append(requests, req)
				received := len(requests)
				requestMutex.Unlock()
				if received > len(tc.wantStarts) {
					return fmt.Errorf("unexpected request for the page from %d", req.Start)
				}

				status := []string{"OK"}
				trades := make([]map[string]any, 0, 1)
				tradeCount := 1
				instrumentID := int64(123)
				side := "BUY"
				if tc.mode == "second page error" {
					if req.Start == 100 {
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
					"nonce":        req.Nonce,
					"reply":        "trade_history",
					"status":       status,
					"total_number": len(trades),
					"trades":       trades,
				})
				if err != nil {
					return err
				}
				return conn.WriteMessage(gws.TextMessage, response)
			})
			for instrument, id := range tc.instruments {
				ex.instrumentMap.Seed(instrument, id)
			}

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
		name, reply string
		wantErr     error
	}{
		{name: "accepted", reply: `"status":["OK"],"reply":"order_accepted","order_id":123`},
		{name: "rejected", reply: `"status":["OK"],"reply":"order_rejected","reasons":["invalid-order"]`, wantErr: request.ErrAuthRequestFailed},
	} {
		t.Run("client order identifier on the wire "+tc.name, func(t *testing.T) {
			t.Parallel()
			h := newMockRESTExchange(t, func(request string) string {
				assert.JSONEq(t, `{"client_ord_id":4242,"inst_id":1,"price":"100","qty":"1","request":"new_order","side":"BUY"}`, request, "dedicated client order ID should reach the exchange")
				return tc.reply
			})
			h.instrumentMap.Seed("BTCUSD", 1)
			submission := &order.Submit{Exchange: h.Name, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 100, Amount: 1, ClientID: "account", ClientOrderID: "4242"}
			response, err := h.SubmitOrder(t.Context(), submission)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr, "rejected orders must preserve the request sentinel")
				assert.ErrorContains(t, err, "client order ID 4242 rejected: [invalid-order]", "the error should give Coinut's reasons")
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
			h := newMockWebsocketExchange(t, func(request string) string {
				assert.JSONEq(t, fmt.Sprintf(`{"client_ord_id":%d,"inst_id":7,"price":"100","qty":"2","request":"new_order","side":"BUY"}`, tc.clientOrderID), request, "dedicated client order ID should reach Coinut over the websocket")
				return `"reply":"order_accepted","status":["OK"],"order_id":42,"inst_id":7,"side":"BUY","qty":"2","order_price":"100","open_qty":"2"`
			})
			submission := &order.Submit{Exchange: h.Name, Pair: currency.NewPair(currency.LTC, currency.USDT), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 100, Amount: 2, ClientID: "account", ClientOrderID: strconv.FormatUint(uint64(tc.clientOrderID), 10)}
			response, err := h.SubmitOrder(t.Context(), submission)
			require.NoError(t, err, "websocket order must accept the dedicated client order ID")
			assert.Equal(t, "42", response.OrderID, "websocket order ID should be returned")
			assert.Equal(t, submission.ClientOrderID, response.ClientOrderID, "response should retain the client order ID")
			assert.Equal(t, "account", submission.ClientID, "submission should retain its account identifier")
		})
	}

	limit := order.Submit{Exchange: e.Name, Pair: currency.NewPairWithDelimiter("LTC", "USDT", "-"), AssetType: asset.Spot, Side: order.Sell, Type: order.Limit, TimeInForce: order.GoodTillCancel, Price: 748.12345678, Amount: 0.02, ClientOrderID: "16777215"}
	marketWithPrice := limit
	marketWithPrice.Type, marketWithPrice.TimeInForce = order.Market, order.ImmediateOrCancel
	market := marketWithPrice
	market.Price = 0
	const accepted = `"reply":"order_accepted","status":["OK"],"order_id":9007199254740993,"open_qty":"0.02000000","inst_id":7,"qty":"0.02000000","client_ord_id":16777215,"order_price":"748.12345678","side":"BUY","trans_id":127303`
	fill := func(openQuantity, side string) string {
		return `"reply":"order_filled","status":["OK"],"commission":{"amount":"0.00799000","currency":"USDT"},"fill_price":"799.00000000","fill_qty":"0.01000000","order":{"client_ord_id":16777215,"inst_id":7,"open_qty":"` + openQuantity + `","order_id":9007199254740993,"price":"748.12345678","qty":"0.02000000","side":"` + side + `","timestamp":1482903034617491},"timestamp":1482903034617491,"trans_id":20859252`
	}
	for _, transport := range mockTransports {
		for _, tc := range []struct {
			name        string
			submission  order.Submit
			side        order.Side
			sent, reply string
			status      order.Status
		}{
			{name: "accepted limit buy", submission: limit, side: order.Buy, sent: `"price":"748.12345678","side":"BUY"`, reply: accepted, status: order.New},
			{name: "filled limit sell", submission: limit, side: order.Sell, sent: `"price":"748.12345678","side":"SELL"`, reply: fill("0.00000000", "SELL"), status: order.Filled},
			{name: "partly filled limit sell", submission: limit, side: order.Sell, sent: `"price":"748.12345678","side":"SELL"`, reply: fill("0.00000001", "SELL"), status: order.PartiallyFilled},
			{name: "limit bid", submission: limit, side: order.Bid, sent: `"price":"748.12345678","side":"BUY"`, reply: fill("0.00000001", "BUY"), status: order.PartiallyFilled},
			{name: "limit ask", submission: limit, side: order.Ask, sent: `"price":"748.12345678","side":"SELL"`, reply: fill("0.00000000", "SELL"), status: order.Filled},
			{name: "limit long", submission: limit, side: order.Long, sent: `"price":"748.12345678","side":"BUY"`, reply: fill("0.00000000", "BUY"), status: order.Filled},
			{name: "limit short", submission: limit, side: order.Short, sent: `"price":"748.12345678","side":"SELL"`, reply: fill("0.00000000", "SELL"), status: order.Filled},
			{name: "market buy", submission: market, side: order.Buy, sent: `"side":"BUY"`, reply: fill("0.00000001", "BUY"), status: order.PartiallyFilled},
			{name: "market sell with a price", submission: marketWithPrice, side: order.Sell, sent: `"side":"SELL"`, reply: fill("0.00000000", "SELL"), status: order.Filled},
		} {
			t.Run(tc.name+" over "+transport.name, func(t *testing.T) {
				t.Parallel()
				ex := transport.newExchange(t, func(request string) string {
					assert.JSONEq(t, `{"client_ord_id":16777215,"inst_id":7,"qty":"0.02","request":"new_order",`+tc.sent+`}`, request, "the order should be sent by its instrument's ID, with a price only when it is a limit order")
					return tc.reply
				})
				tc.submission.Side = tc.side
				submitted := tc.submission
				response, err := ex.SubmitOrder(t.Context(), &submitted)
				require.NoError(t, err, "SubmitOrder must not error")
				assert.Equal(t, tc.submission, submitted, "the caller's order should not change")
				assert.Equal(t, "9007199254740993", response.OrderID, "OrderID should be Coinut's")
				assert.Equal(t, tc.side, response.Side, "Side should be the one given")
				assert.Equal(t, tc.status, response.Status, "Status should say whether the order is still open")
			})
		}
		for _, tc := range []struct {
			name      string
			pair      currency.Pair
			side      order.Side
			orderType order.Type
			err       error
		}{
			{name: "unknown pair", pair: currency.NewBTCUSD(), side: order.Buy, orderType: order.Limit, err: errLookupInstrumentID},
			{name: "side that both buys and sells", pair: limit.Pair, side: order.Buy | order.Sell, orderType: order.Limit, err: order.ErrSideIsInvalid},
			{name: "stop limit", pair: limit.Pair, side: order.Short, orderType: order.StopLimit, err: order.ErrUnsupportedOrderType},
			{name: "market order good till cancelled", pair: limit.Pair, side: order.Buy, orderType: order.Market, err: order.ErrUnsupportedTimeInForce},
		} {
			t.Run(tc.name+" over "+transport.name, func(t *testing.T) {
				t.Parallel()
				refused := limit
				refused.Pair, refused.Side, refused.Type = tc.pair, tc.side, tc.orderType
				_, err := transport.newExchange(t, refuseRequests(t)).SubmitOrder(t.Context(), &refused)
				assert.ErrorIs(t, err, tc.err, "SubmitOrder should refuse the order before it sends anything")
			})
		}
		for _, tc := range []struct {
			name, reply, reason string
			err                 error
		}{
			{name: "refused order", reply: `"reply":"new_order","status":["AUTH_NEEDED"]`, reason: "AUTH_NEEDED", err: errStatusNotOK},
			{name: "rejected order", reply: `"reply":"order_rejected","status":["OK"],"order_id":7171,"open_qty":"0.02000000","price":"748.12345678","inst_id":7,"reasons":["NOT_ENOUGH_BALANCE"],"client_ord_id":16777215,"timestamp":1482080535098689,"qty":"0.02000000","side":"SELL","trans_id":3282993`, reason: "NOT_ENOUGH_BALANCE", err: request.ErrAuthRequestFailed},
			{name: "acceptance without a status", reply: `"reply":"order_accepted","order_id":331`, err: errStatusMissing},
			{name: "acceptance without an ID", reply: `"reply":"order_accepted","status":["OK"],"inst_id":7,"client_ord_id":16777215,"trans_id":127303`, err: order.ErrOrderIDNotSet},
			{name: "fill without an ID", reply: `"reply":"order_filled","status":["OK"],"order_id":331,"order":{"inst_id":7,"client_ord_id":16777215,"side":"SELL"},"trans_id":20859252`, err: order.ErrOrderIDNotSet},
			{name: "reply that is not known", reply: `"reply":"order_queued","status":["OK"],"order_id":9007199254740993`, err: order.ErrOrderIDNotSet},
		} {
			t.Run(tc.name+" over "+transport.name, func(t *testing.T) {
				t.Parallel()
				response, err := transport.newExchange(t, func(string) string { return tc.reply }).SubmitOrder(t.Context(), &limit)
				assert.ErrorIs(t, err, tc.err, "SubmitOrder should return the expected error")
				assert.ErrorContains(t, err, tc.reason, "SubmitOrder should give Coinut's reason")
				assert.Nil(t, response, "SubmitOrder should not return an order")
			})
		}
		for name, reply := range map[string]string{"accepted": accepted, "filled": fill("0.00000000", "BUY")} {
			t.Run(name+" order for a pair that is not enabled over "+transport.name, func(t *testing.T) {
				t.Parallel()
				ex := transport.newExchange(t, func(string) string { return strings.Replace(reply, `"inst_id":7`, `"inst_id":8`, 1) })
				ex.instrumentMap.Seed("BTCUSDT", 8)
				submission := limit
				submission.Pair, submission.Side = currency.NewBTCUSDT(), order.Buy
				response, err := ex.SubmitOrder(t.Context(), &submission)
				require.NoError(t, err, "SubmitOrder must not error")
				assert.Equal(t, "9007199254740993", response.OrderID, "OrderID should be Coinut's")
			})
		}
	}
	testWebsocketTimeout(t, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.SubmitOrder(ctx, &limit)
		return err
	})
	t.Run("timed out over REST", func(t *testing.T) {
		t.Parallel()
		ex := newMockRESTExchange(t, nil)
		require.NoError(t, ex.SetHTTPClient(standin.Client(standin.TimeoutOnce(t))), "SetHTTPClient must not error")
		_, err := ex.SubmitOrder(t.Context(), &limit)
		assert.ErrorIs(t, err, context.DeadlineExceeded, "SubmitOrder should return the timeout")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCannotManipulateOrders(t, e, canManipulateRealOrders)
		response, err := e.SubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 1, Amount: 1, ClientOrderID: "123"})
		if !sharedtestvalues.AreAPICredentialsSet(e) {
			assert.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled, "SubmitOrder should not send an order without API keys")
			return
		}
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, order.New, response.Status, "Status should be New")
	})
}

func TestCancelExchangeOrder(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("LTC", "USDT", "-")
	const (
		restRequest      = `{"entries":[{"inst_id":7,"order_id":35}],"request":"cancel_orders"}`
		websocketRequest = `{"inst_id":7,"order_id":35,"request":"cancel_order"}`
	)
	for _, tc := range []struct {
		name, request, reply string
		newExchange          func(t *testing.T, reply func(request string) string) *Exchange
		err                  error
	}{
		{name: "accepted over REST", newExchange: newMockRESTExchange, request: restRequest, reply: `"reply":"cancel_orders","status":["OK"],"results":[{"order_id":35,"status":"OK","inst_id":7,"client_ord_id":13561}]`},
		{name: "refused over REST", newExchange: newMockRESTExchange, request: restRequest, reply: `"reply":"cancel_orders","status":["OK"],"results":[{"order_id":35,"status":"INVALID_ORDER_ID","inst_id":7,"client_ord_id":0}]`, err: errStatusNotOK},
		{name: "accepted over websocket", newExchange: newMockWebsocketExchange, request: websocketRequest, reply: `"reply":"cancel_order","order_id":35,"client_ord_id":13556,"status":["OK"]`},
		{name: "refused over websocket", newExchange: newMockWebsocketExchange, request: websocketRequest, reply: `"reply":"cancel_order","order_id":35,"client_ord_id":0,"status":["INVALID_ORDER_ID"]`, err: errStatusNotOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := tc.newExchange(t, func(request string) string {
				assert.JSONEq(t, tc.request, request, "the order should be cancelled by its instrument's ID")
				return tc.reply
			})
			assert.ErrorIs(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "35", Pair: pair, AssetType: asset.Spot}), tc.err, "CancelOrder should return the expected error")
		})
	}

	for _, transport := range mockTransports {
		for _, tc := range []struct {
			name   string
			cancel order.Cancel
			err    error
		}{
			{name: "no order ID", cancel: order.Cancel{Pair: pair}, err: order.ErrOrderIDNotSet},
			{name: "order ID that is not a number before an unknown pair", cancel: order.Cancel{Pair: currency.NewBTCUSD(), OrderID: "abc"}, err: strconv.ErrSyntax},
			{name: "unknown pair", cancel: order.Cancel{Pair: currency.NewBTCUSD(), OrderID: "35"}, err: errLookupInstrumentID},
		} {
			t.Run(tc.name+" over "+transport.name, func(t *testing.T) {
				t.Parallel()
				ex := transport.newExchange(t, refuseRequests(t))
				assert.ErrorIs(t, ex.CancelOrder(t.Context(), &tc.cancel), tc.err, "CancelOrder should return the expected error")
			})
		}
	}
	testWebsocketTimeout(t, func(ctx context.Context, ex *Exchange) error {
		return ex.CancelOrder(ctx, &order.Cancel{OrderID: "35", Pair: pair, AssetType: asset.Spot})
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		err := e.CancelOrder(t.Context(), &order.Cancel{OrderID: "1", AccountID: "1", Pair: currency.NewPair(currency.LTC, currency.BTC), AssetType: asset.Spot})
		assert.ErrorIs(t, err, errStatusNotOK, "CancelOrder should return Coinut's refusal to cancel an order the account does not have")
	})
}

func TestCancelExistingOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reply string
		errs        []error
	}{
		{name: "accepted", reply: `"status":["OK"],"results":[{"order_id":35,"status":"OK","inst_id":7,"client_ord_id":13561}]`},
		{name: "refused", reply: `"status":["OK"],"results":[{"order_id":30,"status":"OK","inst_id":7,"client_ord_id":13562},{"order_id":35,"status":"INVALID_ORDER_ID","inst_id":7,"client_ord_id":0}]`, errs: []error{order.ErrCancelFailed, errStatusNotOK}},
		{name: "no result", reply: `"status":["OK"],"results":[]`, errs: []error{order.ErrCancelFailed, errStatusMissing}},
		{name: "another order's result", reply: `"status":["OK"],"results":[{"order_id":30,"status":"OK","inst_id":7,"client_ord_id":13562}]`, errs: []error{order.ErrCancelFailed, errStatusMissing}},
		{name: "refused batch", reply: `"status":["AUTH_NEEDED"]`, errs: []error{request.ErrAuthRequestFailed, errStatusNotOK}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newMockRESTExchange(t, func(request string) string {
				assert.JSONEq(t, `{"entries":[{"inst_id":7,"order_id":35}],"request":"cancel_orders"}`, request, "only the order given should be cancelled")
				return `"reply":"cancel_orders",` + tc.reply
			})
			cancelled, err := ex.CancelExistingOrder(t.Context(), 7, 35)
			for _, exp := range tc.errs {
				require.ErrorIs(t, err, exp, "CancelExistingOrder must return the expected error")
			}
			if len(tc.errs) == 0 {
				require.NoError(t, err, "CancelExistingOrder must not error")
			}
			assert.Equal(t, len(tc.errs) == 0, cancelled, "CancelExistingOrder should report whether the order was cancelled")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		_, err := e.CancelExistingOrder(t.Context(), 1, 1)
		assert.ErrorIs(t, err, order.ErrCancelFailed, "CancelExistingOrder should return Coinut's refusal to cancel an order the account does not have")
	})
}

func TestCancelAllExchangeOrders(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("LTC", "USDT", "-")
	const (
		buy35   = `{"order_id":35,"open_qty":"0.01000000","price":"750.58200000","inst_id":7,"client_ord_id":4,"timestamp":1481138766081720,"qty":"0.01000000","side":"BUY"}`
		other36 = `{"order_id":36,"open_qty":"0.01000000","price":"750.58200000","inst_id":8,"client_ord_id":6,"timestamp":1481138766081720,"qty":"0.01000000","side":"BUY"}`
		sell30  = `{"order_id":30,"open_qty":"0.01000000","price":"750.58100000","inst_id":7,"client_ord_id":5,"timestamp":1481137697919617,"qty":"0.01000000","side":"SELL"}`

		listed  = `"status":["OK"],"orders":[` + buy35 + `,` + other36 + `,` + sell30 + `]`
		entry35 = `{"inst_id":7,"order_id":35}`
		entry30 = `{"inst_id":7,"order_id":30}`
	)
	for _, transport := range mockTransports {
		for _, tc := range []struct {
			name    string
			side    order.Side
			list    string
			entries string
			results string
			refused map[string]string
			err     error
		}{
			{
				name:    "one cancellation refused",
				list:    listed,
				entries: entry35 + `,` + entry30,
				results: `"status":["OK"],"results":[{"inst_id":7,"order_id":35,"status":"OK"},{"inst_id":7,"order_id":30,"status":"INVALID_ORDER_ID"}]`,
				refused: map[string]string{"30": "INVALID_ORDER_ID"},
			},
			{
				name:    "every cancellation refused",
				list:    listed,
				entries: entry35 + `,` + entry30,
				results: `"status":["OK"],"results":[{"inst_id":7,"order_id":30,"status":"INVALID_ORDER_ID"},{"inst_id":7,"order_id":35,"status":"INVALID_INSTRUMENT"}]`,
				refused: map[string]string{"30": "INVALID_ORDER_ID", "35": "INVALID_INSTRUMENT"},
			},
			{
				name:    "one cancellation without a result",
				list:    listed,
				entries: entry35 + `,` + entry30,
				results: `"status":["OK"],"results":[{"inst_id":7,"order_id":35,"status":"OK"}]`,
				refused: map[string]string{"30": "not confirmed as cancelled"},
			},
			{
				name:    "no cancellation with a result",
				list:    listed,
				entries: entry35 + `,` + entry30,
				results: `"status":["OK"],"results":[]`,
				refused: map[string]string{"35": "not confirmed as cancelled", "30": "not confirmed as cancelled"},
			},
			{name: "any side", side: order.AnySide, list: listed, entries: entry35 + `,` + entry30, results: `"status":["OK"],"results":[{"inst_id":7,"order_id":35,"status":"OK"},{"inst_id":7,"order_id":30,"status":"OK"}]`},
			{name: "buy orders", side: order.Buy, list: listed, entries: entry35, results: `"status":["OK"],"results":[{"inst_id":7,"order_id":35,"status":"OK"}]`},
			{name: "sell orders", side: order.Sell, list: listed, entries: entry30, results: `"status":["OK"],"results":[{"inst_id":7,"order_id":30,"status":"OK"}]`},
			{name: "bids", side: order.Bid, list: listed, entries: entry35, results: `"status":["OK"],"results":[{"inst_id":7,"order_id":35,"status":"OK"}]`},
			{name: "asks", side: order.Ask, list: listed, entries: entry30, results: `"status":["OK"],"results":[{"inst_id":7,"order_id":30,"status":"OK"}]`},
			{name: "longs", side: order.Long, list: listed, entries: entry35, results: `"status":["OK"],"results":[{"inst_id":7,"order_id":35,"status":"OK"}]`},
			{name: "shorts", side: order.Short, list: listed, entries: entry30, results: `"status":["OK"],"results":[{"inst_id":7,"order_id":30,"status":"OK"}]`},
			{name: "no open orders", list: `"status":["OK"],"orders":[]`},
			{name: "another instrument's order", list: `"status":["OK"],"orders":[` + other36 + `]`},
			{name: "no orders on the side given", side: order.Sell, list: `"status":["OK"],"orders":[` + buy35 + `]`},
			{name: "refused list", list: `"status":["AUTH_NEEDED"]`, err: errStatusNotOK},
			{
				name:    "refused batch of one side",
				side:    order.Sell,
				list:    listed,
				entries: entry30,
				results: `"status":["AUTH_NEEDED"]`,
				refused: map[string]string{"30": "not confirmed as cancelled"},
				err:     errStatusNotOK,
			},
		} {
			t.Run(tc.name+" over "+transport.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var requests []string
				ex := transport.newExchange(t, func(request string) string {
					mu.Lock()
					defer mu.Unlock()
					requests = append(requests, request)
					if len(requests) == 1 {
						return `"reply":"user_open_orders",` + tc.list
					}
					// Coinut refuses a batch without entries
					return `"reply":"cancel_orders",` + cmp.Or(tc.results, `"status":["JSON_VALIDATION_FAILED"]`)
				})
				exp := []string{`{"inst_id":7,"request":"user_open_orders"}`}
				if tc.entries != "" {
					exp = append(exp, `{"entries":[`+tc.entries+`],"request":"cancel_orders"}`)
				}
				resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: pair, AssetType: asset.Spot, Side: tc.side})
				require.ErrorIs(t, err, tc.err, "CancelAllOrders must return the expected error")
				assert.Truef(t, maps.Equal(tc.refused, resp.Status), "only the orders Coinut did not cancel should be reported, not %v", resp.Status)
				mu.Lock()
				defer mu.Unlock()
				assert.Equal(t, exp, requests, "the pair's open orders should be listed once, and only those on the side given cancelled in one batch")
			})
		}

		for _, tc := range []struct {
			name         string
			refusedBatch int
			sent         int
			err          error
		}{
			{name: "more orders than one batch takes", sent: 3},
			{name: "second of three batches refused", refusedBatch: 2, sent: 2, err: errStatusNotOK},
		} {
			t.Run(tc.name+" over "+transport.name, func(t *testing.T) {
				t.Parallel()
				entries := make([]CancelOrders, 2001)
				orders := make([]string, len(entries))
				for i := range entries {
					entries[i] = CancelOrders{InstrumentID: 7, OrderID: int64(i + 1)}
					orders[i] = strings.Replace(buy35, `"order_id":35`, `"order_id":`+strconv.Itoa(i+1), 1)
				}
				var mu sync.Mutex
				var batches [][]CancelOrders
				ex := transport.newExchange(t, func(request string) string {
					if strings.Contains(request, `"user_open_orders"`) {
						return `"reply":"user_open_orders","status":["OK"],"orders":[` + strings.Join(orders, ",") + `]`
					}
					var batch struct {
						Entries []CancelOrders `json:"entries"`
					}
					assert.NoError(t, json.Unmarshal([]byte(request), &batch), "the batch should unmarshal")
					mu.Lock()
					defer mu.Unlock()
					batches = append(batches, batch.Entries)
					if len(batch.Entries) == 0 || len(batches) == tc.refusedBatch {
						return `"reply":"cancel_orders","status":["JSON_VALIDATION_FAILED"]`
					}
					results := make([]string, len(batch.Entries))
					for i := range batch.Entries {
						status := "OK"
						if i == 0 {
							status = "INVALID_ORDER_ID"
						}
						results[i] = `{"inst_id":7,"order_id":` + strconv.FormatInt(batch.Entries[i].OrderID, 10) + `,"status":"` + status + `"}`
					}
					return `"reply":"cancel_orders","status":["OK"],"results":[` + strings.Join(results, ",") + `]`
				})
				resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: pair, AssetType: asset.Spot})
				require.ErrorIs(t, err, tc.err, "CancelAllOrders must return the expected error")
				open := map[string]string{"1": "INVALID_ORDER_ID", "1001": "INVALID_ORDER_ID", "2001": "INVALID_ORDER_ID"}
				if tc.refusedBatch != 0 {
					for i := range entries[1000:] {
						open[strconv.Itoa(i+1001)] = "not confirmed as cancelled"
					}
				}
				assert.Equal(t, open, resp.Status, "every order Coinut did not say it cancelled should be reported")
				mu.Lock()
				defer mu.Unlock()
				assert.Equal(t, [][]CancelOrders{entries[:1000], entries[1000:2000], entries[2000:]}[:tc.sent], batches, "each order should be cancelled once, at most 1,000 to a batch, up to the first refused batch")
			})
		}

		for _, tc := range []struct {
			name   string
			cancel *order.Cancel
			err    error
		}{
			{name: "no request", err: order.ErrCancelOrderIsNil},
			{name: "no pair", cancel: &order.Cancel{}, err: currency.ErrCurrencyPairEmpty},
			{name: "unknown pair", cancel: &order.Cancel{Pair: currency.NewBTCUSD()}, err: errLookupInstrumentID},
			{name: "unsupported side", cancel: &order.Cancel{Pair: pair, Side: order.ClosePosition}, err: order.ErrSideIsInvalid},
		} {
			t.Run(tc.name+" over "+transport.name, func(t *testing.T) {
				t.Parallel()
				_, err := transport.newExchange(t, refuseRequests(t)).CancelAllOrders(t.Context(), tc.cancel)
				assert.ErrorIs(t, err, tc.err, "CancelAllOrders should return the expected error")
			})
		}
	}

	t.Run("live API", func(t *testing.T) {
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
	})
}

// mockTransports holds a mocked exchange for each way Coinut takes requests
var mockTransports = []struct {
	name        string
	newExchange func(t *testing.T, reply func(request string) string) *Exchange
}{
	{name: "REST", newExchange: newMockRESTExchange},
	{name: "websocket", newExchange: newMockWebsocketExchange},
}

// listWithEmptyMarkets also has a market with several instruments, as only a market's first is used
const listWithEmptyMarkets = `"reply":"inst_list","status":["OK"],"SPOT":{"ETHUSDT":[],"LTCBTC":[{"base":"LTC","inst_id":1,"decimal_places":0,"quote":"BTC"}],"LTCUSD":[],"ETHBTC":[{"base":"ETH","inst_id":2,"decimal_places":5,"quote":"BTC"},{"base":"ETH","inst_id":3,"decimal_places":5,"quote":"BTC"},{"base":"XRP","inst_id":4,"decimal_places":5,"quote":"BTC"}]}`

// newMockRESTExchange returns an exchange with credentials and LTCUSDT's instrument ID, whose REST requests mockReply answers
func newMockRESTExchange(t *testing.T, reply func(request string) string) *Exchange {
	t.Helper()
	reply = sentOnce(t, reply)
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.API.AuthenticatedSupport = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-key", ClientID: "mock-client"})
	ex.instrumentMap.Seed("LTCUSDT", 7)
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	require.NoError(t, ex.SetHTTPClient(standin.Client(func(r *http.Request) (standin.Reply, error) {
		assert.Equal(t, coinutAPIURL, r.URL.String(), "a request should go to Coinut's REST API")
		payload, err := io.ReadAll(r.Body)
		if err != nil {
			return standin.Reply{}, err
		}
		body, err := mockReply(payload, reply)
		return standin.Reply{Status: http.StatusOK, Body: body}, err
	})), "SetHTTPClient must not error")
	return ex
}

// connectMockWebsocket connects ex to a mock websocket that passes each message to handler, and disconnects it when the test ends
func connectMockWebsocket(t *testing.T, ex *Exchange, handler mockws.WsMockFunc) {
	t.Helper()
	server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, handler))
	server.Start()
	ex.API.AuthenticatedWebsocketSupport = false
	ex.Features.Subscriptions = nil
	require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(server.URL, "http")), "SetAllConnectionURLs must not error")
	ex.Websocket.SetSubscriptionsNotRequired()
	t.Cleanup(func() {
		if err := ex.Websocket.Disable(); err != nil {
			assert.ErrorIs(t, err, websocket.ErrAlreadyDisabled, "Disable should not error")
		}
		// Shutdown waits for every routine the websocket started, so bound it: a stuck reader fails the test instead of hanging it
		stopped := make(chan error, 1)
		go func() { stopped <- ex.Websocket.Shutdown() }()
		select {
		case err := <-stopped:
			if err != nil {
				assert.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown should not error")
			}
		case <-time.After(30 * time.Second):
			assert.Fail(t, "Shutdown should stop every routine the websocket started")
		}
	})
	require.NoError(t, ex.Websocket.Enable(t.Context()), "Enable must not error")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
}

// newMockWebsocketExchange returns an exchange like newMockRESTExchange's, connected to a mock websocket whose requests mockReply
// answers. A REST request fails the test
func newMockWebsocketExchange(t *testing.T, reply func(request string) string) *Exchange {
	t.Helper()
	reply = sentOnce(t, reply)
	ex := newMockRESTExchange(t, refuseRequests(t))
	connectMockWebsocket(t, ex, func(_ testing.TB, payload []byte, conn *gws.Conn) error {
		body, err := mockReply(payload, reply)
		if err != nil {
			return err
		}
		return conn.WriteMessage(gws.TextMessage, []byte(body))
	})
	return ex
}

// testWebsocketTimeout checks that send makes one request over the websocket and returns the timeout when Coinut does not
// answer it. Messages arrive in the order they are sent, so all of send's come before "end"
func testWebsocketTimeout(t *testing.T, send func(ctx context.Context, ex *Exchange) error) {
	t.Helper()
	t.Run("timed out over websocket", func(t *testing.T) {
		t.Parallel()
		received := make(chan string, 3)
		ex := newMockRESTExchange(t, refuseRequests(t))
		require.NoError(t, ex.Websocket.SetupNewConnection(&websocket.ConnectionSetup{ResponseMaxLimit: 50 * time.Millisecond}), "SetupNewConnection must not error")
		connectMockWebsocket(t, ex, func(_ testing.TB, payload []byte, _ *gws.Conn) error {
			received <- string(payload)
			return nil
		})
		require.ErrorIs(t, send(t.Context(), ex), websocket.ErrSignatureTimeout, "the timeout must be returned")
		require.NoError(t, ex.Websocket.Conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("end")), "SendRawMessage must not error")
		requests := 0
		for frame := <-received; frame != "end"; frame = <-received {
			requests++
		}
		assert.Equal(t, 1, requests, "the request should be sent once")
	})
}

// mockReply gives reply the request without its nonce, and returns that nonce with the members reply answers with, or a list as
// reply gives it
func mockReply(payload []byte, reply func(request string) string) (string, error) {
	var req struct {
		Nonce int64 `json:"nonce"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	nonce := `"nonce":` + strconv.FormatInt(req.Nonce, 10)
	members := reply(strings.NewReplacer(`,`+nonce, "", nonce+`,`, "").Replace(string(payload)))
	if strings.HasPrefix(members, "[") {
		return members, nil
	}
	return `{` + nonce + `,` + members + `}`, nil
}

// sentOnce returns reply for an exchange that should send each request once
func sentOnce(t *testing.T, reply func(request string) string) func(request string) string {
	t.Helper()
	var sent sync.Map
	return func(request string) string {
		if _, again := sent.LoadOrStore(request, true); !assert.Falsef(t, again, "a request should be sent once: %s", request) {
			return `"status":["JSON_VALIDATION_FAILED"]`
		}
		return reply(request)
	}
}

// refuseRequests returns a reply for an exchange that should send nothing
func refuseRequests(t *testing.T) func(request string) string {
	t.Helper()
	return func(request string) string {
		assert.Failf(t, "nothing should be sent", "request: %s", request)
		return `"status":["JSON_VALIDATION_FAILED"]`
	}
}

// relayedCancellations returns the IDs of the orders the websocket has relayed as cancelled
func relayedCancellations(t *testing.T, ex *Exchange) []string {
	t.Helper()
	ids := make([]string, 0, len(ex.Websocket.DataHandler.C))
	for range cap(ids) {
		detail, ok := (<-ex.Websocket.DataHandler.C).Data.(*order.Detail)
		require.True(t, ok, "an order must be relayed")
		assert.Equal(t, order.Cancelled, detail.Status, "Status should be cancelled")
		assert.Equal(t, asset.Spot, detail.AssetType, "AssetType should be spot")
		assert.Equal(t, ex.Name, detail.Exchange, "Exchange should be Coinut")
		assert.False(t, detail.LastUpdated.IsZero(), "LastUpdated should be set")
		ids = append(ids, detail.OrderID)
	}
	return ids
}

func TestCheckStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status []string
		err    error
		text   string
	}{
		{name: "accepted", status: []string{"OK"}},
		{name: "no status", err: errStatusMissing},
		{name: "empty status list", status: []string{}, err: errStatusMissing},
		{name: "refused", status: []string{"INVALID_ORDER_ID", "INST_NOT_AVAILABLE"}, err: errStatusNotOK, text: "status is not OK: INVALID_ORDER_ID, INST_NOT_AVAILABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkStatus(tc.status)
			require.ErrorIs(t, err, tc.err, "checkStatus must return the expected error")
			if tc.text != "" {
				assert.EqualError(t, err, tc.text, "the error should hold every status")
			}
		})
	}
}

func TestParseOrderContainer(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.instrumentMap.Seed("LTCUSDT", 7)

	traded := time.UnixMicro(1482903034617491)
	for _, tc := range []struct {
		name, reply string
		exp         order.Detail
	}{
		{
			name:  "accepted",
			reply: `{"nonce":956475,"status":["OK"],"order_id":1,"open_qty":"0.02","inst_id":7,"qty":"0.03","client_ord_id":1345,"order_price":"750.581","reply":"order_accepted","side":"SELL","trans_id":127303}`,
			exp:   order.Detail{OrderID: "1", Side: order.Sell, Status: order.Active, Price: 750.581, Amount: 0.03, RemainingAmount: 0.02},
		},
		{
			name:  "accepted in a batch",
			reply: `{"nonce":621701,"status":["OK"],"order_id":332,"open_qty":"0.02000000","price":"750.32100000","inst_id":7,"client_ord_id":50001346,"timestamp":1482903034617491,"reply":"order_accepted","qty":"0.03000000","side":"BUY","trans_id":15155497}`,
			exp:   order.Detail{OrderID: "332", Side: order.Buy, Status: order.Active, Price: 750.321, Amount: 0.03, RemainingAmount: 0.02, Date: traded},
		},
		{
			name:  "filled",
			reply: `{"commission":{"amount":"0.00799000","currency":"USDT"},"fill_price":"799.00000000","fill_qty":"0.01000000","nonce":956475,"order":{"client_ord_id":12345,"inst_id":7,"open_qty":"0.00000000","order_id":721923,"price":"748.12345678","qty":"0.01000000","side":"SELL","timestamp":1482903034617491},"reply":"order_filled","status":["OK"],"timestamp":1482903034617491,"trans_id":20859252}`,
			exp:   order.Detail{OrderID: "721923", Side: order.Sell, Status: order.Filled, Price: 748.12345678, Amount: 0.01, ExecutedAmount: 0.01, Date: traded, LastUpdated: traded, Trades: []order.TradeHistory{{Exchange: ex.Name, TID: "20859252", Side: order.Sell, Price: 799, Amount: 0.01, Timestamp: traded}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reply wsOrderContainer
			require.NoError(t, json.Unmarshal([]byte(tc.reply), &reply), "Unmarshal must not error")
			tc.exp.Exchange, tc.exp.AssetType, tc.exp.Pair = ex.Name, asset.Spot, currency.NewPair(currency.LTC, currency.USDT)
			detail, err := ex.parseOrderContainer(&reply)
			require.NoError(t, err, "parseOrderContainer must not error")
			assert.Equal(t, &tc.exp, detail, "the order should have the values Coinut gives for it")
		})
	}
	t.Run("partly filled", func(t *testing.T) {
		t.Parallel()
		var reply wsOrderContainer
		require.NoError(t, json.Unmarshal([]byte(`{"fill_price":"799","fill_qty":"0.25","order":{"inst_id":7,"open_qty":"0.75","order_id":721923,"price":"800","qty":"1","side":"BUY"},"reply":"order_filled","status":["OK"]}`), &reply), "Unmarshal must not error")
		detail, err := ex.parseOrderContainer(&reply)
		require.NoError(t, err, "parseOrderContainer must not error")
		assert.Equal(t, 0.75, detail.RemainingAmount, "the order's own open quantity should remain")
	})

	for _, tc := range []struct {
		name  string
		reply wsOrderContainer
		err   error
		text  string
	}{
		{name: "no status", reply: wsOrderContainer{Reply: "new_order"}, err: errStatusMissing},
		{name: "refused", reply: wsOrderContainer{Reply: "new_order", Status: []string{"AUTH_NEEDED"}}, err: errStatusNotOK, text: "AUTH_NEEDED"},
		{name: "refused with an unknown side", reply: wsOrderContainer{Reply: "order_rejected", Status: []string{"INVALID_SIDE"}, Side: "NEITHER"}, err: errStatusNotOK, text: "INVALID_SIDE"},
		{name: "rejected with an unknown side", reply: wsOrderContainer{Reply: "order_rejected", Status: []string{"OK"}, Side: "NEITHER", Reasons: []string{"INVALID_PRICE"}}, text: "INVALID_PRICE"},
		{name: "unknown reply", reply: wsOrderContainer{Reply: "order_queued", Status: []string{"OK"}}, text: "order_queued not recognised"},
		{name: "unknown side", reply: wsOrderContainer{Reply: "order_accepted", Status: []string{"OK"}, Side: "NEITHER"}, err: order.ErrSideIsInvalid},
		{name: "unknown instrument", reply: wsOrderContainer{Reply: "order_accepted", Status: []string{"OK"}, Side: "BUY", InstrumentID: 8}, err: currency.ErrPairNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ex.parseOrderContainer(&tc.reply)
			require.Error(t, err, "parseOrderContainer must error")
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "parseOrderContainer should return the expected error")
			}
			assert.ErrorContains(t, err, tc.text, "the error should give the reason")
		})
	}
}

func TestWebsocketReplyStatus(t *testing.T) {
	t.Parallel()
	pair := currency.NewPair(currency.LTC, currency.USDT)
	for _, tc := range []struct {
		name     string
		accepted string
		call     func(ctx context.Context, ex *Exchange) error
	}{
		{name: "account balance", accepted: `"reply":"user_balance","status":["OK"],"BTC":"192.46630415","LTC":"6000.00000000"`, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.wsGetAccountBalance(ctx)
			return err
		}},
		{name: "submit order", accepted: `"reply":"order_accepted","status":["OK"],"order_id":1,"open_qty":"0.01","inst_id":7,"qty":"0.01","client_ord_id":1345,"order_price":"750.581","side":"SELL"`, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.wsSubmitOrder(ctx, &WsSubmitOrderParameters{Currency: pair, Side: order.Sell, Amount: 0.01, Price: 750.581, OrderID: 1345})
			return err
		}},
		{name: "open orders", accepted: `"reply":"user_open_orders","status":["OK"],"orders":[{"order_id":35,"open_qty":"0.01000000","price":"750.58200000","inst_id":7,"client_ord_id":4,"timestamp":1481138766081720,"qty":"0.01000000","side":"BUY"}]`, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.wsGetOpenOrders(ctx, "LTCUSDT")
			return err
		}},
		{name: "cancel order", accepted: `"reply":"cancel_order","status":["OK"],"order_id":1,"client_ord_id":13556`, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.wsCancelOrder(ctx, &WsCancelOrderParameters{Currency: pair, OrderID: 1})
			return err
		}},
		{name: "cancel orders", accepted: `"reply":"cancel_orders","status":["OK"],"results":[{"order_id":1,"status":"OK","inst_id":7,"client_ord_id":13561}]`, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.wsCancelOrders(ctx, []WsCancelOrderParameters{{Currency: pair, OrderID: 1}})
			return err
		}},
		{name: "trade history", accepted: `"reply":"trade_history","status":["OK"],"trades":[]`, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.wsGetTradeHistory(ctx, pair, 0, 1)
			return err
		}},
	} {
		for _, reply := range []struct {
			name    string
			members string
			err     error
			restOff bool
		}{
			{name: "no status", members: `"reply":"order_accepted","side":"BUY"`, err: errStatusMissing},
			{name: "empty status", members: `"reply":"order_accepted","side":"BUY","status":[]`, err: errStatusMissing},
			{name: "refused", members: `"reply":"order_accepted","side":"BUY","status":["INVALID_ORDER_ID"]`, err: errStatusNotOK},
			{name: "accepted", members: tc.accepted},
			{name: "accepted with REST authentication off", members: tc.accepted, restOff: true},
		} {
			t.Run(tc.name+" "+reply.name, func(t *testing.T) {
				t.Parallel()
				var sent atomic.Bool
				ex := newMockWebsocketExchange(t, func(string) string {
					sent.Store(true)
					return reply.members
				})
				ex.API.AuthenticatedSupport = !reply.restOff // Websocket requests should not need REST authentication
				assert.ErrorIs(t, tc.call(t.Context(), ex), reply.err, "the reply's status should be checked")
				assert.True(t, sent.Load(), "the request should be sent")
			})
		}
	}
}

func TestSendHTTPRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		reply         string
		authenticated bool
		err           error
	}{
		{name: "no status", reply: `"reply":"mock_request"`, err: errStatusMissing},
		{name: "authenticated without a status", reply: `"reply":"mock_request"`, authenticated: true, err: errStatusMissing},
		{name: "empty status", reply: `"status":[]`, err: errStatusMissing},
		{name: "refused", reply: `"status":["INVALID_INST"]`, err: errStatusNotOK},
		{name: "authenticated and refused", reply: `"status":["INVALID_SIGNATURE"]`, authenticated: true, err: errStatusNotOK},
		{name: "accepted", reply: `"status":["OK"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newMockRESTExchange(t, func(string) string { return tc.reply })
			var result GenericResponse
			err := ex.SendHTTPRequest(t.Context(), exchange.RestSpot, "mock_request", nil, tc.authenticated, &result)
			require.ErrorIs(t, err, tc.err, "SendHTTPRequest must check the reply's status")
			if tc.err == nil {
				assert.Equal(t, []string{"OK"}, result.Status, "the reply should be decoded")
				return
			}
			assert.Equal(t, tc.authenticated, errors.Is(err, request.ErrAuthRequestFailed), "only an authenticated request should report a failed authenticated request")
		})
	}

	t.Run("list", func(t *testing.T) {
		t.Parallel()
		ex := newMockRESTExchange(t, func(string) string { return `[{"status":["INVALID_INST"]},{"status":["AUTH_NEEDED"]}]` })
		var result []GenericResponse
		require.NoError(t, ex.SendHTTPRequest(t.Context(), exchange.RestSpot, coinutOrders, nil, true, &result), "SendHTTPRequest must not error")
		assert.Equal(t, []GenericResponse{{Status: []string{"INVALID_INST"}}, {Status: []string{"AUTH_NEEDED"}}}, result, "each entry should keep its own status")
	})
	for _, tc := range []struct {
		name, request string
		result        any
	}{
		{name: "list for a single order", request: coinutOrder, result: new(any)},
		{name: "list for open orders", request: coinutOrdersOpen, result: new(any)},
		{name: "list for cancellations", request: coinutOrdersCancel, result: new(any)},
		{name: "list that does not fit", request: coinutOrders, result: new(GenericResponse)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newMockRESTExchange(t, func(string) string { return `[{"status":["OK"]}]` })
			assert.Error(t, ex.SendHTTPRequest(t.Context(), exchange.RestSpot, tc.request, nil, true, tc.result), "SendHTTPRequest should error")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		var result Instruments
		err := e.SendHTTPRequest(t.Context(), exchange.RestSpot, coinutInstruments, map[string]any{"sec_type": "SPOT"}, false, &result)
		require.NoError(t, err, "SendHTTPRequest must not error")
		assert.NotEmpty(t, result.Instruments, "the reply should be decoded")
	})
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	exp := map[currency.Code]float64{
		currency.BCH:  1.5,
		currency.BTC:  192.46630415,
		currency.BTG:  2.5,
		currency.CAD:  3.5,
		currency.DAI:  4.5,
		currency.ETC:  800,
		currency.ETH:  496.99938,
		currency.LCH:  5.5,
		currency.LTC:  6000,
		currency.MYR:  6.5,
		currency.SGD:  7.5,
		currency.USD:  8.5,
		currency.USDT: 9.5,
		currency.XIDR: 10.5,
		currency.XMR:  11.5,
		currency.XSGD: 12.5,
		currency.ZEC:  13.5,
	}
	var reply strings.Builder
	reply.WriteString(`"status":["OK"],"floating_pl":"0.00000000","initial_margin":"0.00000000","realized_pl":"0.00000000","maintenance_margin":"0.00000000","equity":"192.46630415","reply":"user_balance","trans_id":15159032`)
	for code, balance := range exp {
		fmt.Fprintf(&reply, `,%q:"%.8f"`, code, balance)
	}
	for _, transport := range mockTransports {
		t.Run("accepted over "+transport.name, func(t *testing.T) {
			t.Parallel()
			ex := transport.newExchange(t, func(request string) string {
				assert.JSONEq(t, `{"request":"user_balance"}`, request, "the balances should be requested")
				return reply.String()
			})
			subAccts, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
			require.NoError(t, err, "UpdateAccountBalances must not error")
			require.Len(t, subAccts, 1, "Coinut must have one account")
			assert.Equal(t, asset.Spot, subAccts[0].AssetType, "AssetType should be the one given")
			got := make(map[currency.Code]float64)
			for code, balance := range subAccts[0].Balances {
				assert.Equal(t, code, balance.Currency, "a balance should be in its own currency")
				got[code] = balance.Total
			}
			assert.Equal(t, exp, got, "each currency should have the balance Coinut gives")
			stored, err := ex.Accounts.CurrencyBalances(nil, asset.Spot)
			require.NoError(t, err, "CurrencyBalances must not error")
			assert.Equal(t, 4.5, stored[currency.DAI].Total, "the balances should be stored")
		})
		t.Run("refused over "+transport.name, func(t *testing.T) {
			t.Parallel()
			_, err := transport.newExchange(t, func(string) string { return `"reply":"user_balance","status":["AUTH_NEEDED"]` }).UpdateAccountBalances(t.Context(), asset.Spot)
			assert.ErrorIs(t, err, errStatusNotOK, "UpdateAccountBalances should return Coinut's refusal")
		})
	}
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		_, err := e.UpdateAccountBalances(t.Context(), asset.Spot)
		if sharedtestvalues.AreAPICredentialsSet(e) {
			assert.NoError(t, err, "UpdateAccountBalances should not error")
		} else {
			assert.Error(t, err, "UpdateAccountBalances should error without credentials")
		}
	})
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

func TestWebsocketSubmitOrder(t *testing.T) {
	t.Parallel()
	testNewOrderReplies(t, newMockWebsocketExchange, func(ctx context.Context, ex *Exchange) (*NewOrderResponse, error) {
		return ex.wsSubmitOrder(ctx, &WsSubmitOrderParameters{Currency: currency.NewPair(currency.LTC, currency.USDT), OrderID: 12345, Side: order.Sell, Amount: 0.01, Price: 750.581})
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		setupWSTestAuth(t)
		if !canManipulateRealOrders {
			t.Skip("API keys set, canManipulateRealOrders false, skipping test")
		}
		_, err := e.wsSubmitOrder(t.Context(), &WsSubmitOrderParameters{Currency: currency.NewPair(currency.LTC, currency.BTC), OrderID: 1, Side: order.Buy, Amount: 1, Price: 1})
		assert.NoError(t, err, "wsSubmitOrder should not error")
	})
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

func TestInstrumentID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pair currency.Pair
		exp  int64
		err  error
	}{
		{name: "requested format", pair: currency.NewPair(currency.LTC, currency.USDT), exp: 7},
		{name: "configured format", pair: currency.NewPairWithDelimiter("LTC", "USDT", "-"), exp: 7},
		{name: "lower case", pair: currency.NewPairWithDelimiter("ltc", "usdt", "/"), exp: 7},
		{name: "unknown pair", pair: currency.NewBTCUSD(), err: errLookupInstrumentID},
		{name: "no pair", err: currency.ErrCurrencyPairEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			id, err := newMockRESTExchange(t, refuseRequests(t)).instrumentID(t.Context(), tc.pair)
			require.ErrorIs(t, err, tc.err, "instrumentID must return the expected error")
			assert.Equal(t, tc.exp, id, "instrumentID should return the instrument's ID")
		})
	}

	for _, tc := range []struct {
		name, reply string
		exp         int64
		err         error
	}{
		{name: "instruments not loaded", reply: `"status":["OK"],"SPOT":{"LTCUSDT":[{"base":"LTC","inst_id":490590,"decimal_places":2,"quote":"USDT"}]}`, exp: 490590},
		{name: "instruments that cannot be loaded", reply: `"status":["UNKNOWN_ERROR"]`, err: errStatusNotOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newMockRESTExchange(t, func(request string) string {
				assert.JSONEq(t, `{"request":"inst_list","sec_type":"SPOT"}`, request, "the instruments should be loaded")
				return `"reply":"inst_list",` + tc.reply
			})
			ex.instrumentMap.Loaded = false
			id, err := ex.instrumentID(t.Context(), currency.NewPair(currency.LTC, currency.USDT))
			require.ErrorIs(t, err, tc.err, "instrumentID must return the expected error")
			assert.Equal(t, tc.exp, id, "instrumentID should return the instrument's ID")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		id, err := ex.instrumentID(t.Context(), currency.NewPairWithDelimiter("LTC", "BTC", "-"))
		require.NoError(t, err, "instrumentID must not error")
		assert.Positive(t, id, "instrumentID should return the instrument's ID")
	})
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
		h := new(Exchange)
		require.NoError(t, testexch.Setup(h), "exchange must initialise")
		h.instrumentMap.Seed("LTCUSDT", 7)
		connectMockWebsocket(t, h, func(_ testing.TB, payload []byte, conn *gws.Conn) error {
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
			return conn.WriteMessage(gws.TextMessage, []byte(`{"nonce":`+strconv.FormatInt(req.Nonce, 10)+`,"reply":"order_accepted","status":["OK"],"order_id":42,"inst_id":7,"side":"BUY","qty":"2","order_price":"100","open_qty":"2"}`))
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		response, err := h.SubmitOrder(ctx, &order.Submit{Exchange: h.Name, Pair: currency.NewPair(currency.LTC, currency.USDT), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 100, Amount: 2, ClientID: "account", ClientOrderID: "1"})
		require.NoError(t, err, "order reply after two heartbeat replies must be read")
		assert.Equal(t, "42", response.OrderID, "websocket order ID should be returned")
		assert.Empty(t, h.Websocket.DataHandler.C, "neither the heartbeats nor the order's reply should be relayed to the data handler")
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

	t.Run("markets without an instrument", func(t *testing.T) {
		ex := newMockWebsocketExchange(t, func(string) string { return listWithEmptyMarkets })
		ex.instrumentMap.Loaded = false
		list, err := ex.WsGetInstruments(t.Context())
		require.NoError(t, err, "WsGetInstruments must not error")
		assert.Len(t, list.Instruments, 4, "every market should be returned")
		assert.Len(t, list.Instruments["ETHBTC"], 3, "every instrument in a market should be returned")
		assert.Equal(t, map[string]int64{"LTCBTC": 1, "ETHBTC": 2}, ex.instrumentMap.Instruments, "each other market's first instrument should be added")
	})

	t.Run("live API", func(t *testing.T) {
		setupWSTestAuth(t)
		list, err := e.WsGetInstruments(t.Context())
		require.NoError(t, err, "WsGetInstruments must not error")
		assert.NotEmpty(t, list.Instruments, "Coinut's instruments should be returned")
	})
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

func TestWebsocketProcessCancellation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		status  []string
		relayed []string
		err     error
	}{
		{name: "accepted", status: []string{"OK"}, relayed: []string{"35"}},
		{name: "refused", status: []string{"INVALID_ORDER_ID"}, relayed: []string{}, err: errStatusNotOK},
		{name: "no status", relayed: []string{}, err: errStatusMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			err := ex.wsProcessCancellation(t.Context(), 35, tc.status)
			require.ErrorIs(t, err, tc.err, "wsProcessCancellation must return the expected error")
			if tc.err != nil {
				assert.ErrorIs(t, err, order.ErrCancelFailed, "the error should say the cancellation failed")
				assert.ErrorContains(t, err, "order ID 35", "the error should say which order it is")
			}
			assert.Equal(t, tc.relayed, relayedCancellations(t, ex), "only a cancelled order should be relayed")
		})
	}

	t.Run("full relay", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		for range cap(ex.Websocket.DataHandler.C) {
			require.NoError(t, ex.wsProcessCancellation(t.Context(), 35, []string{"OK"}), "wsProcessCancellation must not error")
		}
		assert.Error(t, ex.wsProcessCancellation(t.Context(), 30, []string{"OK"}), "wsProcessCancellation should report a cancellation it cannot relay")
	})
}

func TestWsCancelOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status string
		relayed      []string
		err          error
	}{
		{name: "accepted", status: "OK", relayed: []string{"1"}},
		{name: "refused", status: "INVALID_ORDER_ID", relayed: []string{}, err: order.ErrCancelFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			pressXToJSON := []byte(` {
    "nonce": 547201,
    "reply": "cancel_order",
    "order_id": 1,
    "client_ord_id": 13556,
    "status": [
      "` + tc.status + `"
    ]
  }`)
			require.ErrorIs(t, ex.wsHandleData(t.Context(), pressXToJSON), tc.err, "wsHandleData must return the expected error")
			assert.Equal(t, tc.relayed, relayedCancellations(t, ex), "only a cancelled order should be relayed")
		})
	}
}

func TestWsCancelOrders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, batch, first, second string
		relayed                    []string
		errs                       []string
	}{
		{name: "accepted", batch: "OK", first: "OK", second: "OK", relayed: []string{"329", "332", "335"}},
		{name: "first refused", batch: "OK", first: "INVALID_ORDER_ID", second: "OK", relayed: []string{"332", "335"}, errs: []string{"order ID 329"}},
		{name: "first two refused", batch: "OK", first: "INVALID_ORDER_ID", second: "INVALID_INSTRUMENT", relayed: []string{"335"}, errs: []string{"order ID 329", "order ID 332"}},
		{name: "batch refused", batch: "AUTH_NEEDED", first: "OK", second: "OK", relayed: []string{}, errs: []string{"batch"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			pressXToJSON := []byte(`{
  "nonce": 547201,
  "reply": "cancel_orders",
  "status": [
    "` + tc.batch + `"
  ],
  "results": [
    {
      "order_id": 329,
      "status": "` + tc.first + `",
      "inst_id": 490590,
      "client_ord_id": 13561
    },
    {
      "order_id": 332,
      "status": "` + tc.second + `",
      "inst_id": 490590,
      "client_ord_id": 13562
    },
    {
      "order_id": 335,
      "status": "OK",
      "inst_id": 490590,
      "client_ord_id": 13563
    }
  ],
  "trans_id": 15166063
}`)
			err := ex.wsHandleData(t.Context(), pressXToJSON)
			if len(tc.errs) == 0 {
				require.NoError(t, err, "wsHandleData must not error")
			}
			for _, exp := range tc.errs {
				require.ErrorIs(t, err, order.ErrCancelFailed, "wsHandleData must report a refused cancellation")
				assert.ErrorContains(t, err, exp, "the error should say what was refused")
			}
			assert.Equal(t, tc.relayed, relayedCancellations(t, ex), "only the cancelled orders should be relayed")
		})
	}

	t.Run("logged out", func(t *testing.T) {
		t.Parallel()
		ex := newMockWebsocketExchange(t, refuseRequests(t))
		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		_, err := ex.wsCancelOrders(t.Context(), []WsCancelOrderParameters{{Currency: currency.NewPair(currency.LTC, currency.USDT), OrderID: 1}})
		require.EqualError(t, err, "COINUT not authorised to cancel orders", "wsCancelOrders must require a login")
	})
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
	pair := currency.NewPairWithDelimiter("LTC", "USDT", "-")

	t.Run("one cancellation refused", func(t *testing.T) {
		t.Parallel()
		var requests []string
		ex := newMockRESTExchange(t, func(request string) string {
			requests = append(requests, request)
			return `"reply":"cancel_orders","status":["OK"],"results":[{"order_id":30,"status":"INVALID_ORDER_ID","inst_id":8,"client_ord_id":0},{"order_id":35,"status":"OK","inst_id":7,"client_ord_id":13561}]`
		})
		ex.instrumentMap.Seed("ETHUSDT", 8)
		resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "35", Pair: pair}, {OrderID: "30", Pair: currency.NewPairWithDelimiter("ETH", "USDT", "-")}})
		require.NoError(t, err, "CancelBatchOrders must not error")
		assert.Equal(t, []string{`{"entries":[{"inst_id":7,"order_id":35},{"inst_id":8,"order_id":30}],"request":"cancel_orders"}`}, requests, "the orders should be cancelled in one batch, each by its instrument's ID")
		assert.Equal(t, map[string]string{"35": "OK", "30": "INVALID_ORDER_ID"}, resp.Status, "each order should have the status Coinut returned for it")
	})

	t.Run("as many orders as one batch takes", func(t *testing.T) {
		t.Parallel()
		ex := newMockRESTExchange(t, func(request string) string {
			assert.Equal(t, 1000, strings.Count(request, `{"inst_id":7,"order_id":35}`), "every order should be cancelled in one batch")
			return `"reply":"cancel_orders","status":["OK"],"results":[{"order_id":35,"status":"OK","inst_id":7}]`
		})
		resp, err := ex.CancelBatchOrders(t.Context(), slices.Repeat([]order.Cancel{{OrderID: "35", Pair: pair}}, 1000))
		require.NoError(t, err, "CancelBatchOrders must not error")
		assert.Equal(t, map[string]string{"35": "OK"}, resp.Status, "the status Coinut returned should be reported")
	})

	t.Run("refused batch", func(t *testing.T) {
		t.Parallel()
		ex := newMockRESTExchange(t, func(string) string { return `"status":["AUTH_NEEDED"]` })
		_, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "35", Pair: pair}})
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "CancelBatchOrders should return Coinut's refusal")
	})

	for _, tc := range []struct {
		name   string
		orders []order.Cancel
		err    error
	}{
		{name: "no orders", err: order.ErrCancelOrderIsNil},
		{name: "more orders than one batch takes", orders: slices.Repeat([]order.Cancel{{OrderID: "35", Pair: pair}}, 1001), err: errBatchTooLong},
		{name: "client order ID", orders: []order.Cancel{{ClientOrderID: "4242", Pair: pair}}, err: order.ErrClientOrderIDNotSupported},
		{name: "no order ID", orders: []order.Cancel{{OrderID: "35", Pair: pair}, {Pair: pair}}, err: order.ErrOrderIDNotSet},
		{name: "order ID that is not a number before an unknown pair", orders: []order.Cancel{{OrderID: "35", Pair: pair}, {OrderID: "abc", Pair: currency.NewBTCUSD()}}, err: strconv.ErrSyntax},
		{name: "unknown pair", orders: []order.Cancel{{OrderID: "35", Pair: pair}, {OrderID: "30", Pair: currency.NewBTCUSD()}}, err: errLookupInstrumentID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newMockRESTExchange(t, refuseRequests(t)).CancelBatchOrders(t.Context(), tc.orders)
			assert.ErrorIs(t, err, tc.err, "CancelBatchOrders should return the expected error")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		_, err := e.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1234", AssetType: asset.Spot, Pair: currency.NewPair(currency.LTC, currency.BTC)}})
		assert.NoError(t, err, "CancelBatchOrders should not error")
	})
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

// testNewOrderReplies checks that place, which passes on the parameters of the request below, sends Coinut each of them and
// returns the reply, as REST and the websocket share both
func testNewOrderReplies(t *testing.T, newExchange func(t *testing.T, reply func(request string) string) *Exchange, place func(ctx context.Context, ex *Exchange) (*NewOrderResponse, error)) {
	t.Helper()
	for _, tc := range []struct {
		name, reply string
		exp         *NewOrderResponse
	}{
		{
			name:  "accepted",
			reply: `"reply":"order_accepted","status":["OK"],"order_id":331,"open_qty":"0.01000000","inst_id":7,"qty":"0.01000000","client_ord_id":12345,"order_price":"750.58100000","side":"SELL","trans_id":127303`,
			exp:   &NewOrderResponse{Reply: "order_accepted", Status: []string{"OK"}, TransactionID: 127303, OrderID: 331, OpenQuantity: 0.01, InstrumentID: 7, Quantity: 0.01, ClientOrderID: 12345, OrderPrice: 750.581, Side: "SELL"},
		},
		{
			name:  "rejected",
			reply: `"reply":"order_rejected","status":["OK"],"order_id":7171,"open_qty":"0.01000000","price":"750.58100000","inst_id":7,"reasons":["NOT_ENOUGH_BALANCE","INVALID_PRICE"],"client_ord_id":12345,"timestamp":1482080535098689,"qty":"0.01000000","side":"SELL","trans_id":3282993`,
			exp:   &NewOrderResponse{Reply: "order_rejected", Status: []string{"OK"}, TransactionID: 3282993, OrderID: 7171, OpenQuantity: 0.01, Price: 750.581, InstrumentID: 7, Reasons: []string{"NOT_ENOUGH_BALANCE", "INVALID_PRICE"}, ClientOrderID: 12345, Timestamp: types.Time(time.UnixMicro(1482080535098689)), Quantity: 0.01, Side: "SELL"},
		},
		{
			name:  "filled",
			reply: `"reply":"order_filled","status":["OK"],"commission":{"amount":"0.00799000","currency":"USD"},"fill_price":"799.00000000","fill_qty":"0.01000000","order":{"client_ord_id":12345,"inst_id":7,"open_qty":"0.00000000","order_id":721923,"price":"750.58100000","qty":"0.01000000","side":"SELL","timestamp":1482903034617491},"timestamp":1482903034617492,"trans_id":20859252`,
			exp: &NewOrderResponse{
				Reply: "order_filled", Status: []string{"OK"}, TransactionID: 20859252, Commission: Commission{Currency: "USD", Amount: 0.00799}, FillPrice: 799, FillQuantity: 0.01, Timestamp: types.Time(time.UnixMicro(1482903034617492)),
				Order: OrderResponse{OrderID: 721923, InstrumentID: 7, Price: 750.581, Quantity: 0.01, ClientOrderID: 12345, Side: "SELL", Timestamp: types.Time(time.UnixMicro(1482903034617491))},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			response, err := place(t.Context(), newExchange(t, func(request string) string {
				assert.JSONEq(t, `{"request":"new_order","inst_id":7,"price":"750.581","qty":"0.01","client_ord_id":12345,"side":"SELL"}`, request, "the order should be sent")
				return tc.reply
			}))
			require.NoError(t, err, "placing an order must not error")
			assert.NotZero(t, response.Nonce, "Nonce should be the request's")
			tc.exp.Nonce = response.Nonce
			assert.Equal(t, tc.exp, response, "Coinut's reply should be returned")
		})
	}
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		_, err := place(t.Context(), newExchange(t, func(string) string { return `"reply":"new_order","status":["AUTH_NEEDED"]` }))
		assert.ErrorIs(t, err, errStatusNotOK, "Coinut's refusal should be returned")
	})
	t.Run("reply that does not decode", func(t *testing.T) {
		t.Parallel()
		_, err := place(t.Context(), newExchange(t, func(string) string { return `"reply":"order_accepted","status":["OK"],"order_id":331,"trans_id":"x"` }))
		assert.Error(t, err, "a reply that does not decode should be an error")
	})
}

func TestNewOrder(t *testing.T) {
	t.Parallel()
	testNewOrderReplies(t, newMockRESTExchange, func(ctx context.Context, ex *Exchange) (*NewOrderResponse, error) {
		return ex.NewOrder(ctx, 7, 0.01, 750.581, false, 12345)
	})

	for _, price := range []float64{748, -748, math.Inf(1), math.Inf(-1), math.NaN()} {
		t.Run(fmt.Sprintf("refused price %v", price), func(t *testing.T) {
			t.Parallel()
			_, err := newMockRESTExchange(t, func(request string) string {
				assert.Contains(t, request, fmt.Sprintf(`"price":"%v"`, price), "a price Coinut cannot take should be sent, as an order without one is a market order")
				return `"status":["JSON_VALIDATION_FAILED"]`
			}).NewOrder(t.Context(), 2, 0.01, price, false, 12345)
			assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "NewOrder should return the refusal of an authenticated request")
		})
	}

	t.Run("timed out", func(t *testing.T) {
		t.Parallel()
		ex := newMockRESTExchange(t, nil)
		require.NoError(t, ex.SetHTTPClient(standin.Client(standin.TimeoutOnce(t))), "SetHTTPClient must not error")
		_, err := ex.NewOrder(t.Context(), 1, 1, 100, true, 4242)
		assert.ErrorIs(t, err, context.DeadlineExceeded, "NewOrder should return the timeout")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		response, err := e.NewOrder(t.Context(), 1, 0.01, 0.0001, true, 4242)
		require.NoError(t, err, "NewOrder must not error")
		assert.NotEmpty(t, response.Reply, "Reply should say what became of the order")
	})
}

func TestNewOrders(t *testing.T) {
	t.Parallel()
	orders := []Order{
		{InstrumentID: 1, Price: 750.581, Quantity: 0.01, ClientOrderID: 1345, Side: "SELL"},
		{InstrumentID: 2, Price: 750.6, Quantity: 100000, ClientOrderID: 4, Side: "BUY"},
	}

	t.Run("one accepted and one rejected", func(t *testing.T) {
		t.Parallel()
		ex := newMockRESTExchange(t, func(request string) string {
			assert.JSONEq(t, `{"request":"new_orders","orders":[{"inst_id":1,"price":"750.581","qty":"0.01","client_ord_id":1345,"side":"SELL"},{"inst_id":2,"price":"750.6","qty":"100000","client_ord_id":4,"side":"BUY"}]}`, request, "both orders should be sent")
			return `[{"nonce":621701,"status":["OK"],"order_id":331,"open_qty":"0.01000000","price":"750.58100000","inst_id":1,"client_ord_id":1345,"timestamp":1490713990542441,"reply":"order_accepted","qty":"0.01000000","side":"SELL","trans_id":15155495},{"nonce":621701,"status":["OK"],"order_id":7171,"open_qty":"100000.00000000","price":"750.60000000","inst_id":2,"reasons":["NOT_ENOUGH_BALANCE"],"client_ord_id":4,"timestamp":1482080535098689,"reply":"order_rejected","qty":"100000.00000000","side":"BUY","trans_id":3282993}]`
		})
		response, err := ex.NewOrders(t.Context(), orders)
		require.NoError(t, err, "NewOrders must not error")
		assert.Equal(t, []NewOrderResponse{
			{Nonce: 621701, Reply: "order_accepted", Status: []string{"OK"}, TransactionID: 15155495, OrderID: 331, OpenQuantity: 0.01, Price: 750.581, Quantity: 0.01, InstrumentID: 1, ClientOrderID: 1345, Timestamp: types.Time(time.UnixMicro(1490713990542441)), Side: "SELL"},
			{Nonce: 621701, Reply: "order_rejected", Status: []string{"OK"}, TransactionID: 3282993, OrderID: 7171, OpenQuantity: 100000, Price: 750.6, Quantity: 100000, InstrumentID: 2, ClientOrderID: 4, Timestamp: types.Time(time.UnixMicro(1482080535098689)), Side: "BUY", Reasons: []string{"NOT_ENOUGH_BALANCE"}},
		}, response, "each order should have Coinut's reply to it")
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		_, err := newMockRESTExchange(t, func(string) string { return `"reply":"new_orders","status":["AUTH_NEEDED"]` }).NewOrders(t.Context(), orders)
		assert.ErrorIs(t, err, errStatusNotOK, "NewOrders should return Coinut's refusal")
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "NewOrders should send an authenticated request")
	})

	t.Run("timed out", func(t *testing.T) {
		t.Parallel()
		ex := newMockRESTExchange(t, nil)
		require.NoError(t, ex.SetHTTPClient(standin.Client(standin.TimeoutOnce(t))), "SetHTTPClient must not error")
		_, err := ex.NewOrders(t.Context(), orders)
		assert.ErrorIs(t, err, context.DeadlineExceeded, "NewOrders should return the timeout")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		response, err := e.NewOrders(t.Context(), []Order{{InstrumentID: 1, Price: 0.0001, Quantity: 0.01, ClientOrderID: 4242, Side: "BUY"}})
		require.NoError(t, err, "NewOrders must not error")
		assert.Len(t, response, 1, "the order should have a reply")
	})
}
