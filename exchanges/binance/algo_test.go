package binance

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestCancelFuturesAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelFuturesAlgoOrder(t.Context(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelFuturesAlgoOrder must reject missing IDs")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	for _, tc := range []struct {
		name         string
		algoID       uint64
		clientAlgoID string
		exp          *CancelAlgoOrderResponse
	}{
		{name: "algoId", algoID: 1234, exp: &CancelAlgoOrderResponse{AlgoID: 1234, Success: true, Message: "OK"}},
		{name: "clientAlgoId", clientAlgoID: "65ce1630101a480b85915d7e11fd5078", exp: &CancelAlgoOrderResponse{AlgoID: 14511, Success: true, Message: "OK"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.CancelFuturesAlgoOrder(t.Context(), tc.algoID, tc.clientAlgoID)
			require.NoError(t, err, "CancelFuturesAlgoOrder must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "CancelFuturesAlgoOrder should decode every field")
				return
			}
			assert.True(t, result.Success, "CancelFuturesAlgoOrder should succeed")
		})
	}
}

func TestGetFuturesCurrentAlgoOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFuturesCurrentAlgoOpenOrders(t.Context())
	require.NoError(t, err, "GetFuturesCurrentAlgoOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FuturesAlgoOrdersResponse{
			Total: 2,
			Orders: []FuturesAlgoOrder{
				{
					AlgoID:           14517,
					Symbol:           "ETHUSDT",
					Side:             "SELL",
					PositionSide:     "SHORT",
					TotalQuantity:    5,
					ExecutedQuantity: 1,
					ExecutedAmount:   3229.44,
					AveragePrice:     3229.44,
					ClientAlgoID:     "d7096549481642f8a0bb69e9e2e31f2e",
					BookTime:         types.Time(time.UnixMilli(1649756817004)),
					AlgoStatus:       "WORKING",
					AlgoType:         "VP",
					Urgency:          "LOW",
				},
				{
					AlgoID:           14519,
					Symbol:           "BTCUSDT",
					Side:             "BUY",
					PositionSide:     "BOTH",
					TotalQuantity:    0.012,
					ExecutedQuantity: 0.004,
					ExecutedAmount:   312.4,
					AveragePrice:     78100,
					ClientAlgoID:     "65ce1630101a480b85915d7e11fd5078",
					BookTime:         types.Time(time.Unix(1744150000, 0)),
					EndTime:          types.Time(time.Unix(1744151000, 0)),
					AlgoStatus:       "WORKING",
					AlgoType:         "TWAP",
				},
			},
		}
		assert.Equal(t, exp, result, "GetFuturesCurrentAlgoOpenOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFuturesCurrentAlgoOpenOrders should return a result")
}

func TestGetFuturesHistoricalAlgoOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesHistoricalAlgoOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesHistoricalAlgoOrders must reject a nil request")
	startTime, endTime := getTime()
	arg := &AlgoHistoricalOrdersRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", StartTime: endTime, EndTime: startTime, Page: 10, PageSize: 100}
	_, err = e.GetFuturesHistoricalAlgoOrders(t.Context(), arg)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFuturesHistoricalAlgoOrders must reject a reversed window")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	arg.StartTime, arg.EndTime = startTime, endTime
	result, err := e.GetFuturesHistoricalAlgoOrders(t.Context(), arg)
	require.NoError(t, err, "GetFuturesHistoricalAlgoOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FuturesAlgoOrdersResponse{
			Total: 1,
			Orders: []FuturesAlgoOrder{
				{
					AlgoID:           14518,
					Symbol:           "BTCUSDT",
					Side:             "BUY",
					PositionSide:     "BOTH",
					TotalQuantity:    0.012,
					ExecutedQuantity: 0.005,
					ExecutedAmount:   390.5,
					AveragePrice:     78100,
					ClientAlgoID:     "acacab56b3c44bef9f6a8f8ebd2a8408",
					BookTime:         types.Time(time.Unix(1744150000, 0)),
					EndTime:          types.Time(time.UnixMilli(1744150068598)),
					AlgoStatus:       "CANCELLED",
					AlgoType:         "VP",
					Urgency:          "LOW",
				},
			},
		}
		assert.Equal(t, exp, result, "GetFuturesHistoricalAlgoOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFuturesHistoricalAlgoOrders should return a result")
}

func TestGetFuturesSubOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesSubOrders(t.Context(), 0, 0, 40)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetFuturesSubOrders must reject an empty algo ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFuturesSubOrders(t.Context(), 1234, 0, 40)
	require.NoError(t, err, "GetFuturesSubOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AlgoSubOrdersResponse{
			Total:            1,
			ExecutedQuantity: 1,
			ExecutedAmount:   3229.44,
			SubOrders: []AlgoSubOrder{
				{
					AlgoID:           1234,
					OrderID:          8389765519993909000,
					OrderStatus:      "FILLED",
					ExecutedQuantity: 1,
					ExecutedAmount:   3229.44,
					FeeAmount:        -1.61471999,
					FeeAsset:         currency.USDT,
					BookTime:         types.Time(time.UnixMilli(1649319001964)),
					AveragePrice:     3229.44,
					Side:             "SELL",
					Symbol:           "ETHUSDT",
					SubID:            1,
					TimeInForce:      "IMMEDIATE_OR_CANCEL",
					OriginalQuantity: 1,
				},
			},
		}
		assert.Equal(t, exp, result, "GetFuturesSubOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFuturesSubOrders should return a result")
}

func TestFuturesTWAPOrder(t *testing.T) {
	t.Parallel()
	_, err := e.FuturesTWAPOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "FuturesTWAPOrder must reject a nil request")
	arg := &FuturesTWAPOrderRequest{PositionSide: "BOTH", Duration: 1000 * time.Second}
	_, err = e.FuturesTWAPOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "FuturesTWAPOrder must reject an empty symbol")
	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.FuturesTWAPOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "FuturesTWAPOrder must reject an empty side")
	arg.Side = SideSell
	_, err = e.FuturesTWAPOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "FuturesTWAPOrder must reject an empty quantity")
	arg.Quantity, arg.Duration = 0.012, 0
	_, err = e.FuturesTWAPOrder(t.Context(), arg)
	require.ErrorIs(t, err, errDurationRequired, "FuturesTWAPOrder must reject an empty duration")
	// The cases share arg with the order placed after them, so they run in order before it
	for _, d := range []time.Duration{minTWAPDuration - time.Second, maxTWAPDuration + time.Second} {
		t.Run(d.String(), func(t *testing.T) {
			arg.Duration = d
			_, err = e.FuturesTWAPOrder(t.Context(), arg)
			require.ErrorIsf(t, err, errDurationRequired, "FuturesTWAPOrder must reject a duration of %s", d)
		})
	}

	testRequestFields(t, exactRequest{"signed POST sapi.test/sapi/v1/algo/futures/newOrderTwap?duration=1000&quantity=0.12&reduceOnly=true&side=SELL&symbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.FuturesTWAPOrder(ctx, &FuturesTWAPOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Quantity: 0.12, Duration: 1000 * time.Second, ReduceOnly: true})
	})
	for seconds, d := range map[string]time.Duration{"300": 5 * time.Minute, "86400": 24 * time.Hour} {
		testRequestFields(t, exactRequest{"signed POST sapi.test/sapi/v1/algo/futures/newOrderTwap?duration=" + seconds + "&quantity=0.12&side=SELL&symbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
			return ex.FuturesTWAPOrder(ctx, &FuturesTWAPOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Quantity: 0.12, Duration: d})
		})
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	arg.Duration = 1000 * time.Second
	result, err := e.FuturesTWAPOrder(t.Context(), arg)
	require.NoError(t, err, "FuturesTWAPOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AlgoOrderResponse{ClientAlgoID: "65ce1630101a480b85915d7e11fd5078", Success: true, Message: "OK"}
		assert.Equal(t, exp, result, "FuturesTWAPOrder should decode every field")
		return
	}
	assert.True(t, result.Success, "FuturesTWAPOrder should succeed")
}

func TestVolumeParticipationNewOrder(t *testing.T) {
	t.Parallel()
	_, err := e.VolumeParticipationNewOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "VolumeParticipationNewOrder must reject a nil request")
	arg := &VolumeParticipationOrderRequest{PositionSide: "BOTH"}
	_, err = e.VolumeParticipationNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "VolumeParticipationNewOrder must reject an empty symbol")
	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.VolumeParticipationNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "VolumeParticipationNewOrder must reject an empty side")
	arg.Side = SideSell
	_, err = e.VolumeParticipationNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "VolumeParticipationNewOrder must reject an empty quantity")
	arg.Quantity = 0.12
	_, err = e.VolumeParticipationNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, errPossibleValuesRequired, "VolumeParticipationNewOrder must reject an empty urgency")

	testRequestFields(t, exactRequest{"signed POST sapi.test/sapi/v1/algo/futures/newOrderVp?quantity=0.12&reduceOnly=true&side=SELL&symbol=BTCUSDT&urgency=HIGH", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.VolumeParticipationNewOrder(ctx, &VolumeParticipationOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Quantity: 0.12, Urgency: "HIGH", ReduceOnly: true})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	arg.Urgency = "HIGH"
	result, err := e.VolumeParticipationNewOrder(t.Context(), arg)
	require.NoError(t, err, "VolumeParticipationNewOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AlgoOrderResponse{ClientAlgoID: "00358ce6a268403398bd34eaa36dffe7", Success: true, Message: "OK"}
		assert.Equal(t, exp, result, "VolumeParticipationNewOrder should decode every field")
		return
	}
	assert.True(t, result.Success, "VolumeParticipationNewOrder should succeed")
}

func TestCancelSpotAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelSpotAlgoOrder(t.Context(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelSpotAlgoOrder must reject missing IDs")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	for _, tc := range []struct {
		name         string
		algoID       uint64
		clientAlgoID string
		exp          *CancelAlgoOrderResponse
	}{
		{name: "algoId", algoID: 1234, exp: &CancelAlgoOrderResponse{AlgoID: 1234, Success: true, Message: "OK"}},
		{name: "clientAlgoId", clientAlgoID: "65ce1630101a480b85915d7e11fd5078", exp: &CancelAlgoOrderResponse{AlgoID: 14511, Success: true, Message: "OK"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.CancelSpotAlgoOrder(t.Context(), tc.algoID, tc.clientAlgoID)
			require.NoError(t, err, "CancelSpotAlgoOrder must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "CancelSpotAlgoOrder should decode every field")
				return
			}
			assert.True(t, result.Success, "CancelSpotAlgoOrder should succeed")
		})
	}
}

func TestCancelAlgoOrder(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name string
		path string
	}{
		{"futures", "/sapi/v1/algo/futures/order"},
		{"spot", "/sapi/v1/algo/spot/order"},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			cancelled, err := e.cancelAlgoOrder(t.Context(), route.path, 0, "")
			require.ErrorIs(t, err, order.ErrOrderIDNotSet, "cancelAlgoOrder must require an algo ID or a client algo ID")
			assert.Nil(t, cancelled, "cancelAlgoOrder should return no cancellation")

			for _, tc := range []struct {
				name         string
				algoID       uint64
				clientAlgoID string
				params       url.Values
			}{
				{"an algo order named by its algo ID", 14511, "", url.Values{"algoId": {"14511"}}},
				{"an algo order named by the largest algo ID", math.MaxUint64, "", url.Values{"algoId": {"18446744073709551615"}}},
				{"an algo order named by its client algo ID", 0, "65ce1630101a480b85915d7e11fd5078", url.Values{"clientAlgoId": {"65ce1630101a480b85915d7e11fd5078"}}},
				{"an algo order named by both IDs", 14511, "65ce1630101a480b85915d7e11fd5078", url.Values{"algoId": {"14511"}, "clientAlgoId": {"65ce1630101a480b85915d7e11fd5078"}}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					ex, sent := newSupplementaryRequestExchange(t, supplementaryRequest{exchange.RestSpotSupplementary, http.MethodDelete, route.path, tc.params, sapiDefaultRate, `{"algoId":14511,"success":true,"code":0,"msg":"OK"}`})
					cancelled, err := ex.cancelAlgoOrder(t.Context(), route.path, tc.algoID, tc.clientAlgoID)
					require.NoErrorf(t, err, "cancelAlgoOrder must not error for %s", tc.name)
					assert.Equalf(t, &CancelAlgoOrderResponse{AlgoID: 14511, Success: true, Message: "OK"}, cancelled, "cancelAlgoOrder should decode the cancellation of %s", tc.name)
					assert.Equal(t, 1, sent(), "cancelAlgoOrder should send one request")
				})
			}
			t.Run("an algo order refused as unknown", func(t *testing.T) {
				t.Parallel()
				ex, _ := newSupplementaryRequestExchange(t, supplementaryRequest{exchange.RestSpotSupplementary, http.MethodDelete, route.path, url.Values{"algoId": {"1"}}, sapiDefaultRate, `{"code":-20124,"msg":"Invalid algo id or it has been completed."}`})
				cancelled, err := ex.cancelAlgoOrder(t.Context(), route.path, 1, "")
				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, "cancelAlgoOrder must return the refusal")
				assert.Equal(t, &APIError{Code: -20124, Message: "Invalid algo id or it has been completed."}, apiErr, "cancelAlgoOrder should return the refusal as sent")
				assert.ErrorIs(t, err, request.ErrBadStatus, "cancelAlgoOrder should return the refusal's HTTP status")
				assert.Nil(t, cancelled, "cancelAlgoOrder should return no cancellation")
			})
			t.Run("recorded cancellations", func(t *testing.T) {
				t.Parallel()
				if !mockTests || e.HTTPRecording {
					t.Skip("the recorded cancellations answer the mock build alone; live, the case below cancels an algo order Binance does not know")
				}
				for _, tc := range []struct {
					name         string
					algoID       uint64
					clientAlgoID string
					exp          *CancelAlgoOrderResponse
				}{
					{"algo ID", 1234, "", &CancelAlgoOrderResponse{AlgoID: 1234, Success: true, Message: "OK"}},
					{"client algo ID", 0, "65ce1630101a480b85915d7e11fd5078", &CancelAlgoOrderResponse{AlgoID: 14511, Success: true, Message: "OK"}},
				} {
					t.Run(tc.name, func(t *testing.T) {
						t.Parallel()
						cancelled, err := e.cancelAlgoOrder(t.Context(), route.path, tc.algoID, tc.clientAlgoID)
						require.NoError(t, err, "cancelAlgoOrder must not error")
						assert.Equal(t, tc.exp, cancelled, "cancelAlgoOrder should decode every field")
					})
				}
			})
			t.Run("an algo order Binance does not know", func(t *testing.T) {
				t.Parallel()
				if mockTests {
					t.Skip("the stand-in case above refuses algo ID 1 as Binance's error code table describes")
				}
				sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
				cancelled, err := e.cancelAlgoOrder(t.Context(), route.path, 1, "")
				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, "cancelAlgoOrder must return Binance's refusal")
				// Binance's error code table gives -20124 for an algo ID that is invalid or whose order has completed, not
				// verified live
				assert.Equalf(t, int64(-20124), apiErr.Code, "cancelAlgoOrder should be refused for the unknown algo order, not for the request: %s", apiErr)
				assert.Nil(t, cancelled, "cancelAlgoOrder should return no cancellation")
			})
		})
	}
}

func TestGetCurrentSpotAlgoOpenOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCurrentSpotAlgoOpenOrder(t.Context())
	require.NoError(t, err, "GetCurrentSpotAlgoOpenOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SpotAlgoOrdersResponse{
			Total: 1,
			Orders: []SpotAlgoOrder{
				{
					AlgoID:           14517,
					Symbol:           "BTCUSDT",
					Side:             "SELL",
					TotalQuantity:    0.012,
					ExecutedQuantity: 0.004,
					ExecutedAmount:   312.4,
					AveragePrice:     78100,
					ClientAlgoID:     "d7096549481642f8a0bb69e9e2e31f2e",
					BookTime:         types.Time(time.Unix(1744150000, 0)),
					EndTime:          types.Time(time.Unix(1744236400, 0)),
					AlgoStatus:       "WORKING",
					AlgoType:         "TWAP",
					Urgency:          "LOW",
					Duration:         types.DurationSeconds(24 * time.Hour),
				},
			},
		}
		assert.Equal(t, exp, result, "GetCurrentSpotAlgoOpenOrder should decode every field")
		return
	}
	assert.NotNil(t, result, "GetCurrentSpotAlgoOpenOrder should return a result")
}

func TestGetSpotHistoricalAlgoOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetSpotHistoricalAlgoOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSpotHistoricalAlgoOrders must reject a nil request")
	startTime, endTime := getTime()
	arg := &AlgoHistoricalOrdersRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", StartTime: endTime, EndTime: startTime, Page: 10, PageSize: 100}
	_, err = e.GetSpotHistoricalAlgoOrders(t.Context(), arg)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetSpotHistoricalAlgoOrders must reject a reversed window")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	arg.StartTime, arg.EndTime = startTime, endTime
	result, err := e.GetSpotHistoricalAlgoOrders(t.Context(), arg)
	require.NoError(t, err, "GetSpotHistoricalAlgoOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SpotAlgoOrdersResponse{
			Total: 1,
			Orders: []SpotAlgoOrder{
				{
					AlgoID:           14518,
					Symbol:           "BTCUSDT",
					Side:             "BUY",
					TotalQuantity:    0.012,
					ExecutedQuantity: 0.005,
					ExecutedAmount:   390.5,
					AveragePrice:     78100,
					ClientAlgoID:     "acacab56b3c44bef9f6a8f8ebd2a8408",
					BookTime:         types.Time(time.Unix(1744150000, 0)),
					EndTime:          types.Time(time.UnixMilli(1744150068598)),
					AlgoStatus:       "CANCELLED",
					AlgoType:         "TWAP",
					Urgency:          "LOW",
					Duration:         types.DurationSeconds(24 * time.Hour),
				},
			},
		}
		assert.Equal(t, exp, result, "GetSpotHistoricalAlgoOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSpotHistoricalAlgoOrders should return a result")
}

func TestAlgoHistoricalOrdersParams(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	future := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		name string
		arg  *AlgoHistoricalOrdersRequest
		a    asset.Item
		exp  url.Values
		err  error
	}{
		{name: "nil request", a: asset.USDTMarginedFutures, err: common.ErrNilPointer},
		{name: "start after end", arg: &AlgoHistoricalOrdersRequest{StartTime: endTime, EndTime: startTime}, a: asset.USDTMarginedFutures, err: common.ErrStartAfterEnd},
		{name: "start at the end", arg: &AlgoHistoricalOrdersRequest{StartTime: startTime, EndTime: startTime}, a: asset.Spot, err: common.ErrStartEqualsEnd},
		{name: "start in the future", arg: &AlgoHistoricalOrdersRequest{StartTime: future, EndTime: future.Add(time.Hour)}, a: asset.Spot, err: common.ErrStartAfterTimeNow},
		{name: "asset without a pair format", arg: &AlgoHistoricalOrdersRequest{Symbol: currency.NewBTCUSDT()}, a: asset.Futures, err: currency.ErrAssetNotFound},
		{name: "no filter", arg: &AlgoHistoricalOrdersRequest{}, a: asset.USDTMarginedFutures, exp: url.Values{}},
		{
			name: "futures every parameter",
			arg:  &AlgoHistoricalOrdersRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, StartTime: startTime, EndTime: endTime, Page: 10, PageSize: 100},
			a:    asset.USDTMarginedFutures,
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "page": {"10"}, "pageSize": {"100"}},
		},
		{
			name: "futures delivery contract",
			arg:  &AlgoHistoricalOrdersRequest{Symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225"))},
			a:    asset.USDTMarginedFutures,
			exp:  url.Values{"symbol": {"BTCUSDT_261225"}},
		},
		{
			name: "spot every parameter",
			arg:  &AlgoHistoricalOrdersRequest{Symbol: currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter), Side: SideSell, StartTime: startTime, EndTime: endTime, Page: 1, PageSize: 40},
			a:    asset.Spot,
			exp:  url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "page": {"1"}, "pageSize": {"40"}},
		},
		{name: "start time alone", arg: &AlgoHistoricalOrdersRequest{StartTime: startTime}, a: asset.Spot, exp: url.Values{"startTime": {"1744103854944"}}},
		{name: "end time alone", arg: &AlgoHistoricalOrdersRequest{EndTime: endTime}, a: asset.Spot, exp: url.Values{"endTime": {"1744190254944"}}},
		{name: "side alone", arg: &AlgoHistoricalOrdersRequest{Side: SideSell}, a: asset.USDTMarginedFutures, exp: url.Values{"side": {"SELL"}}},
		{name: "page alone", arg: &AlgoHistoricalOrdersRequest{Page: 2}, a: asset.Spot, exp: url.Values{"page": {"2"}}},
		{name: "page size alone", arg: &AlgoHistoricalOrdersRequest{PageSize: 50}, a: asset.USDTMarginedFutures, exp: url.Values{"pageSize": {"50"}}},
		{name: "the smallest page size", arg: &AlgoHistoricalOrdersRequest{PageSize: 1}, a: asset.Spot, exp: url.Values{"pageSize": {"1"}}},
		{name: "page above the largest page size", arg: &AlgoHistoricalOrdersRequest{Page: 101, PageSize: 1}, a: asset.Spot, exp: url.Values{"page": {"101"}, "pageSize": {"1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.algoHistoricalOrdersParams(tc.arg, tc.a)
			require.ErrorIs(t, err, tc.err, "algoHistoricalOrdersParams must return the expected error")
			assert.Equal(t, tc.exp, params, "algoHistoricalOrdersParams should return the expected parameters")
		})
	}
}

func TestGetSpotSubOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetSpotSubOrders(t.Context(), 0, 1, 40)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetSpotSubOrders must reject an empty algo ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSpotSubOrders(t.Context(), 1234, 1, 40)
	require.NoError(t, err, "GetSpotSubOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AlgoSubOrdersResponse{
			Total:            1,
			ExecutedQuantity: 1,
			ExecutedAmount:   3229.44,
			SubOrders: []AlgoSubOrder{
				{
					AlgoID:           1234,
					OrderID:          8389765519993909000,
					OrderStatus:      "FILLED",
					ExecutedQuantity: 1,
					ExecutedAmount:   3229.44,
					FeeAmount:        -1.61471999,
					FeeAsset:         currency.USDT,
					BookTime:         types.Time(time.UnixMilli(1649319001964)),
					AveragePrice:     3229.44,
					Side:             "SELL",
					Symbol:           "ETHUSDT",
					SubID:            1,
					TimeInForce:      "IMMEDIATE_OR_CANCEL",
					OriginalQuantity: 1,
				},
			},
		}
		assert.Equal(t, exp, result, "GetSpotSubOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSpotSubOrders should return a result")
}

func TestGetAlgoSubOrders(t *testing.T) {
	t.Parallel()
	exp := &AlgoSubOrdersResponse{
		Total:            1,
		ExecutedQuantity: 1,
		ExecutedAmount:   3229.44,
		SubOrders: []AlgoSubOrder{
			{
				AlgoID:           1234,
				OrderID:          8389765519993909000,
				OrderStatus:      "FILLED",
				ExecutedQuantity: 1,
				ExecutedAmount:   3229.44,
				FeeAmount:        -1.61471999,
				FeeAsset:         currency.USDT,
				BookTime:         types.Time(time.UnixMilli(1649319001964)),
				AveragePrice:     3229.44,
				Side:             "SELL",
				Symbol:           "ETHUSDT",
				SubID:            1,
				TimeInForce:      "IMMEDIATE_OR_CANCEL",
				OriginalQuantity: 1,
			},
		},
	}
	reply := `{"total":1,"executedQty":"1.000","executedAmt":"3229.44000000","subOrders":[{"algoId":1234,"orderId":8389765519993909000,"orderStatus":"FILLED","executedQty":"1.000","executedAmt":"3229.44000000","feeAmt":"-1.61471999","feeAsset":"USDT","bookTime":1649319001964,"avgPrice":"3229.44","side":"SELL","symbol":"ETHUSDT","subId":1,"timeInForce":"IMMEDIATE_OR_CANCEL","origQty":"1.000"}]}`
	// liveTestFuturesAlgoID and liveTestSpotAlgoID are the algo IDs of a futures and a spot algo order of the account's,
	// whose sub orders the live cases look up. Please supply your own for live testing
	liveTestFuturesAlgoID, liveTestSpotAlgoID := uint64(0), uint64(0)
	for _, route := range []struct {
		name         string
		path         string
		recordedPage uint64
		liveAlgoID   uint64
	}{
		{"futures", "/sapi/v1/algo/futures/subOrders", 0, liveTestFuturesAlgoID},
		{"spot", "/sapi/v1/algo/spot/subOrders", 1, liveTestSpotAlgoID},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			t.Run("missing algo ID", func(t *testing.T) {
				t.Parallel()
				result, err := e.getAlgoSubOrders(t.Context(), route.path, 0, 1, 40)
				require.ErrorIs(t, err, order.ErrOrderIDNotSet, "getAlgoSubOrders must require an algo ID")
				assert.Nil(t, result, "getAlgoSubOrders should return no sub orders")
			})
			for _, tc := range []struct {
				name                          string
				algoID, page, pageSize, total uint64
				params                        url.Values
			}{
				{"algo ID alone", 1234, 0, 0, 1, url.Values{"algoId": {"1234"}}},
				{"page", 1234, 2, 0, 101, url.Values{"algoId": {"1234"}, "page": {"2"}}},
				{"page size", 1234, 0, 40, 1, url.Values{"algoId": {"1234"}, "pageSize": {"40"}}},
				{"page and page size", 1234, 1, 40, 1, url.Values{"algoId": {"1234"}, "page": {"1"}, "pageSize": {"40"}}},
				{"smallest page size", 1234, 0, 1, 1, url.Values{"algoId": {"1234"}, "pageSize": {"1"}}},
				{"largest algo ID", math.MaxUint64, 0, 0, 1, url.Values{"algoId": {"18446744073709551615"}}},
				{"smallest algo ID", 1, 0, 0, 1, url.Values{"algoId": {"1"}}},
				{"a page of one of three sub orders", 1234, 1, 1, 3, url.Values{"algoId": {"1234"}, "page": {"1"}, "pageSize": {"1"}}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					rowExp := *exp
					rowExp.Total = tc.total
					rowExp.SubOrders = []AlgoSubOrder{exp.SubOrders[0]}
					rowExp.SubOrders[0].AlgoID = tc.algoID
					rowReply := strings.NewReplacer(`"total":1,`, `"total":`+strconv.FormatUint(tc.total, 10)+`,`, `"algoId":1234,`, `"algoId":`+strconv.FormatUint(tc.algoID, 10)+`,`).Replace(reply)
					ex, sent := newSupplementaryRequestExchange(t, supplementaryRequest{exchange.RestSpotSupplementary, http.MethodGet, route.path, tc.params, sapiDefaultRate, rowReply})
					result, err := ex.getAlgoSubOrders(t.Context(), route.path, tc.algoID, tc.page, tc.pageSize)
					require.NoError(t, err, "getAlgoSubOrders must not error")
					assert.Equal(t, &rowExp, result, "getAlgoSubOrders should decode the sub orders")
					assert.Equal(t, 1, sent(), "getAlgoSubOrders should send one request")
					require.NotNil(t, result, "getAlgoSubOrders must return the sub orders")
					for i := range result.SubOrders {
						assert.Equalf(t, tc.algoID, result.SubOrders[i].AlgoID, "getAlgoSubOrders should return sub order %d of the algo order asked for", i)
					}
				})
			}
			t.Run("a lookup refused for its timestamp", func(t *testing.T) {
				t.Parallel()
				ex, _ := newSupplementaryRequestExchange(t, supplementaryRequest{exchange.RestSpotSupplementary, http.MethodGet, route.path, url.Values{"algoId": {"1234"}}, sapiDefaultRate, `{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`})
				result, err := ex.getAlgoSubOrders(t.Context(), route.path, 1234, 0, 0)
				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, "getAlgoSubOrders must return the refusal")
				assert.Equal(t, &APIError{Code: -1021, Message: "Timestamp for this request is outside of the recvWindow."}, apiErr, "getAlgoSubOrders should return the refusal as sent")
				assert.ErrorIs(t, err, request.ErrBadStatus, "getAlgoSubOrders should return the refusal's HTTP status")
				assert.Nil(t, result, "getAlgoSubOrders should return no sub orders")
			})
			t.Run("mocked or live", func(t *testing.T) {
				t.Parallel()
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
				if mockTests && !e.HTTPRecording {
					result, err := e.getAlgoSubOrders(t.Context(), route.path, 1234, route.recordedPage, 40)
					require.NoError(t, err, "getAlgoSubOrders must not error")
					assert.Equal(t, exp, result, "getAlgoSubOrders should decode every field")
					return
				}
				if route.liveAlgoID == 0 {
					t.Skip("no algo order of the account's is named to look up")
				}
				result, err := e.getAlgoSubOrders(t.Context(), route.path, route.liveAlgoID, 1, 40)
				require.NoError(t, err, "getAlgoSubOrders must not error")
				require.NotNil(t, result, "getAlgoSubOrders must return the sub orders")
				for i := range result.SubOrders {
					assert.Equalf(t, route.liveAlgoID, result.SubOrders[i].AlgoID, "getAlgoSubOrders should return sub order %d of the algo order asked for", i)
				}
			})
		})
	}
}

func TestSpotTWAPNewOrder(t *testing.T) {
	t.Parallel()
	_, err := e.SpotTWAPNewOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SpotTWAPNewOrder must reject a nil request")
	arg := &SpotTWAPOrderRequest{Duration: 24 * time.Hour}
	_, err = e.SpotTWAPNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "SpotTWAPNewOrder must reject an empty symbol")
	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.SpotTWAPNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "SpotTWAPNewOrder must reject an empty side")
	arg.Side = SideSell
	_, err = e.SpotTWAPNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "SpotTWAPNewOrder must reject an empty quantity")
	arg.Quantity, arg.Duration = 0.012, 0
	_, err = e.SpotTWAPNewOrder(t.Context(), arg)
	require.ErrorIs(t, err, errDurationRequired, "SpotTWAPNewOrder must reject an empty duration")
	// The cases share arg with the order placed after them, so they run in order before it
	for _, d := range []time.Duration{minTWAPDuration - time.Second, maxTWAPDuration + time.Second} {
		t.Run(d.String(), func(t *testing.T) {
			arg.Duration = d
			_, err = e.SpotTWAPNewOrder(t.Context(), arg)
			require.ErrorIsf(t, err, errDurationRequired, "SpotTWAPNewOrder must reject a duration of %s", d)
		})
	}

	for seconds, d := range map[string]time.Duration{"300": 5 * time.Minute, "86400": 24 * time.Hour} {
		testRequestFields(t, exactRequest{"signed POST sapi.test/sapi/v1/algo/spot/newOrderTwap?duration=" + seconds + "&quantity=0.12&side=SELL&symbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
			return ex.SpotTWAPNewOrder(ctx, &SpotTWAPOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, Quantity: 0.12, Duration: d})
		})
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	arg.Duration = 24 * time.Hour
	result, err := e.SpotTWAPNewOrder(t.Context(), arg)
	require.NoError(t, err, "SpotTWAPNewOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AlgoOrderResponse{ClientAlgoID: "65ce1630101a480b85915d7e11fd5078", Success: true, Message: "OK"}
		assert.Equal(t, exp, result, "SpotTWAPNewOrder should decode every field")
		return
	}
	assert.True(t, result.Success, "SpotTWAPNewOrder should succeed")
}

func TestAlgoNewOrderParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		symbol       currency.Pair
		a            asset.Item
		side         string
		quantity     float64
		clientAlgoID string
		limitPrice   float64
		exp          url.Values
		err          error
	}{
		{name: "empty symbol", a: asset.Spot, side: "SELL", quantity: 0.012, err: currency.ErrCurrencyPairEmpty},
		{name: "empty side", symbol: currency.NewBTCUSDT(), a: asset.Spot, quantity: 0.012, err: order.ErrSideIsInvalid},
		{name: "zero quantity", symbol: currency.NewBTCUSDT(), a: asset.Spot, side: "SELL", err: limits.ErrAmountBelowMin},
		{name: "negative quantity", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, side: "SELL", quantity: -0.012, err: limits.ErrAmountBelowMin},
		{name: "asset without a pair format", symbol: currency.NewBTCUSDT(), a: asset.Futures, side: "SELL", quantity: 0.012, err: currency.ErrAssetNotFound},
		{name: "spot required parameters", symbol: currency.NewBTCUSDT(), a: asset.Spot, side: "SELL", quantity: 0.012, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "quantity": {"0.012"}}},
		{
			name: "spot every parameter", symbol: currency.NewBTCUSDT(), a: asset.Spot, side: "BUY", quantity: 0.012, clientAlgoID: "65ce1630101a480b85915d7e11fd5078", limitPrice: 78100.5,
			exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "quantity": {"0.012"}, "clientAlgoId": {"65ce1630101a480b85915d7e11fd5078"}, "limitPrice": {"78100.5"}},
		},
		{
			name: "client algo ID without a limit price", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, side: "SELL", quantity: 0.012, clientAlgoID: "65ce1630101a480b85915d7e11fd5078",
			exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "quantity": {"0.012"}, "clientAlgoId": {"65ce1630101a480b85915d7e11fd5078"}},
		},
		{
			name: "limit price without a client algo ID", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, side: "BUY", quantity: 0.012, limitPrice: 78100.5,
			exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "quantity": {"0.012"}, "limitPrice": {"78100.5"}},
		},
		{
			name: "USDⓈ-M delivery contract", symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), a: asset.USDTMarginedFutures, side: "SELL", quantity: 0.12,
			exp: url.Values{"symbol": {"BTCUSDT_261225"}, "side": {"SELL"}, "quantity": {"0.12"}},
		},
		{name: "negative limit price", symbol: currency.NewBTCUSDT(), a: asset.Spot, side: "BUY", quantity: 0.012, limitPrice: -78100.5, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "quantity": {"0.012"}, "limitPrice": {"-78100.5"}}},
		{name: "spot limit price in cents", symbol: currency.NewBTCUSDT(), a: asset.Spot, side: "BUY", quantity: 0.012, limitPrice: 150000.01, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "quantity": {"0.012"}, "limitPrice": {"150000.01"}}},
		{
			name: "spot quantity a step under the largest at the largest limit price", symbol: currency.NewBTCUSDT(), a: asset.Spot, side: "SELL", quantity: 8999.99999, limitPrice: 1000000,
			exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "quantity": {"8999.99999"}, "limitPrice": {"1000000"}},
		},
		{name: "the smallest BTC quantity", symbol: currency.NewBTCUSDT(), a: asset.Spot, side: "BUY", quantity: 0.00001, exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "quantity": {"0.00001"}}},
		{
			name: "BTC-quoted limit price to five decimals", symbol: currency.NewPair(currency.ETH, currency.BTC), a: asset.Spot, side: "BUY", quantity: 1, limitPrice: 0.03456,
			exp: url.Values{"symbol": {"ETHBTC"}, "side": {"BUY"}, "quantity": {"1"}, "limitPrice": {"0.03456"}},
		},
		{
			name: "BTC-quoted limit price to eight decimals", symbol: currency.NewPair(currency.NEO, currency.BTC), a: asset.Spot, side: "BUY", quantity: 1, limitPrice: 0.00012345,
			exp: url.Values{"symbol": {"NEOBTC"}, "side": {"BUY"}, "quantity": {"1"}, "limitPrice": {"0.00012345"}},
		},
		{
			name: "upper-case client algo ID", symbol: currency.NewBTCUSDT(), a: asset.Spot, side: "SELL", quantity: 0.012, clientAlgoID: "65CE1630101A480B85915D7E11FD5078",
			exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "quantity": {"0.012"}, "clientAlgoId": {"65CE1630101A480B85915D7E11FD5078"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.algoNewOrderParams(tc.symbol, tc.a, tc.side, tc.quantity, tc.clientAlgoID, tc.limitPrice)
			require.ErrorIs(t, err, tc.err, "algoNewOrderParams must return the expected error")
			assert.Equal(t, tc.exp, params, "algoNewOrderParams should return the expected parameters")
		})
	}
}
