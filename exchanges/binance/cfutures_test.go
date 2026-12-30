package binance

import (
	"cmp"
	"context"
	"math"
	"net/http"
	"net/url"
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
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetCoinMarginedFuturesAccountInfo(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCoinMarginedFuturesAccountInfo(t.Context())
	require.NoError(t, err, "GetCoinMarginedFuturesAccountInfo must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesAccountInformationResponse{
			Assets: []CoinMarginedFuturesAccountAsset{
				{
					Asset:                  currency.BTC,
					WalletBalance:          0.00241969,
					UnrealisedProfit:       -0.00000081,
					MarginBalance:          0.00241888,
					MaintenanceMargin:      0.00001102,
					InitialMargin:          0.00004533,
					PositionInitialMargin:  0.0000441,
					OpenOrderInitialMargin: 0.00000123,
					MaxWithdrawAmount:      0.00237355,
					CrossWalletBalance:     0.00241969,
					CrossUnPNL:             -0.00000081,
					AvailableBalance:       0.00237355,
					UpdateTime:             types.Time(time.UnixMilli(1625474304765)),
				},
			},
			Positions: []CoinMarginedFuturesAccountInformationPosition{
				{
					Symbol:                 "BTCUSD_PERP",
					PositionAmount:         3,
					InitialMargin:          0.0000441,
					MaintenanceMargin:      0.00001102,
					UnrealisedProfit:       -0.00000081,
					PositionInitialMargin:  0.0000441,
					OpenOrderInitialMargin: 0.00000123,
					Leverage:               8,
					Isolated:               true,
					PositionSide:           "BOTH",
					EntryPrice:             85642.5,
					BreakEvenPrice:         85676.8,
					MaxQuantity:            500,
					UpdateTime:             types.Time(time.UnixMilli(1625474304765)),
					NotionalValue:          0.00352812,
					IsolatedWallet:         0.0000453,
				},
			},
			CanDeposit:  true,
			CanTrade:    true,
			CanWithdraw: true,
			FeeTier:     2,
			UpdateTime:  types.Time(time.UnixMilli(1625474304765)),
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesAccountInfo should decode every field")
		return
	}
	assert.NotNil(t, result, "GetCoinMarginedFuturesAccountInfo should return account information")
}

func TestGetCoinMarginedFuturesAccountBalance(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCoinMarginedFuturesAccountBalance(t.Context())
	require.NoError(t, err, "GetCoinMarginedFuturesAccountBalance must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesAccountBalanceResponse{
			{
				AccountAlias:       "SgsR",
				Asset:              currency.BTC,
				Balance:            0.0025,
				WithdrawAvailable:  0.00237355,
				CrossWalletBalance: 0.00241969,
				CrossUnPNL:         -0.00000081,
				AvailableBalance:   0.00237355,
				UpdateTime:         types.Time(time.UnixMilli(1592468353979)),
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesAccountBalance should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesAccountBalance should return balances")
}

func TestCoinMarginedFuturesIncomeHistory(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesIncomeHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CoinMarginedFuturesIncomeHistory must reject a nil request")

	startTime, endTime := getTime()
	_, err = e.CoinMarginedFuturesIncomeHistory(t.Context(), &CoinMarginedFuturesIncomeHistoryRequest{IncomeType: "COMMISSION", StartTime: endTime, EndTime: startTime, Limit: 5})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "CoinMarginedFuturesIncomeHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.CoinMarginedFuturesIncomeHistory(t.Context(), &CoinMarginedFuturesIncomeHistoryRequest{Symbol: coinmTradablePair, IncomeType: "COMMISSION", StartTime: startTime, EndTime: endTime, Limit: 5})
	require.NoError(t, err, "CoinMarginedFuturesIncomeHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesIncomeHistoryResponse{
			{
				Symbol:        "BTCUSD_PERP",
				IncomeType:    "COMMISSION",
				Income:        -0.00000116,
				Asset:         currency.BTC,
				Info:          "COMMISSION",
				Time:          types.Time(time.Unix(1744120800, 0)),
				TransactionID: "9689322392",
				TradeID:       "1157458432",
			},
			{
				Symbol:        "BTCUSD_PERP",
				IncomeType:    "COMMISSION",
				Income:        -0.0001045,
				Asset:         currency.BTC,
				Info:          "COMMISSION",
				Time:          types.Time(time.Unix(1744124400, 0)),
				TransactionID: "9689322393",
				TradeID:       "1157458433",
			},
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesIncomeHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesIncomeHistory should return income records")
}

func TestCoinMarginedFuturesNotionalBracket(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	btcusd := NotionalBracketResponse{
		Pair: "BTCUSD",
		Brackets: []NotionalBracket{
			{Bracket: 1, InitialLeverage: 125, QuantityCap: 5, MaintenanceMarginRatio: 0.004},
			{Bracket: 2, InitialLeverage: 100, QuantityCap: 10, QuantityFloor: 5, MaintenanceMarginRatio: 0.005, Cumulative: 0.005},
		},
	}
	for _, tc := range []struct {
		name string
		pair currency.Code
		exp  []NotionalBracketResponse
	}{
		{"pair", currency.NewCode("BTCUSD"), []NotionalBracketResponse{btcusd}},
		{"every pair", currency.EMPTYCODE, []NotionalBracketResponse{btcusd, {
			Pair: "ETHUSD",
			Brackets: []NotionalBracket{
				{Bracket: 1, InitialLeverage: 75, QuantityCap: 150, MaintenanceMarginRatio: 0.0065},
				{Bracket: 2, InitialLeverage: 50, QuantityCap: 300, QuantityFloor: 150, MaintenanceMarginRatio: 0.01, Cumulative: 0.525},
			},
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.CoinMarginedFuturesNotionalBracket(t.Context(), tc.pair)
			require.NoError(t, err, "CoinMarginedFuturesNotionalBracket must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "CoinMarginedFuturesNotionalBracket should decode every field")
				return
			}
			assert.NotEmpty(t, result, "CoinMarginedFuturesNotionalBracket should return brackets")
		})
	}
}

func TestGetCoinMarginedFuturesBasisData(t *testing.T) {
	t.Parallel()
	_, err := e.GetCoinMarginedFuturesBasisData(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCoinMarginedFuturesBasisData must reject a nil request")
	_, err = e.GetCoinMarginedFuturesBasisData(t.Context(), &CoinMarginedFuturesStatisticsRequest{ContractType: "CURRENT_QUARTER", Period: kline.FiveMin})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCoinMarginedFuturesBasisData must reject an empty pair")
	_, err = e.GetCoinMarginedFuturesBasisData(t.Context(), &CoinMarginedFuturesStatisticsRequest{Pair: currency.NewCode("BTCUSD"), Period: kline.FiveMin})
	require.ErrorIs(t, err, errContractTypeIsRequired, "GetCoinMarginedFuturesBasisData must reject an empty contract type")
	_, err = e.GetCoinMarginedFuturesBasisData(t.Context(), &CoinMarginedFuturesStatisticsRequest{Pair: currency.NewCode("BTCUSD"), ContractType: "CURRENT_QUARTER"})
	require.ErrorIs(t, err, errInvalidPeriodOrInterval, "GetCoinMarginedFuturesBasisData must reject an empty period")

	startTime, endTime := getTime()
	_, err = e.GetCoinMarginedFuturesBasisData(t.Context(), &CoinMarginedFuturesStatisticsRequest{Pair: currency.NewCode("BTCUSD"), ContractType: "CURRENT_QUARTER", Period: kline.FiveMin, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCoinMarginedFuturesBasisData must reject a start time after the end time")

	t.Run("sends the period as Binance writes it", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			period kline.Interval
			exp    string
		}{
			{kline.FiveMin, "5m"},
			{kline.FifteenMin, "15m"},
			{kline.ThirtyMin, "30m"},
			{kline.OneHour, "1h"},
			{kline.TwoHour, "2h"},
			{kline.FourHour, "4h"},
			{kline.SixHour, "6h"},
			{kline.TwelveHour, "12h"},
			{kline.OneDay, "1d"},
		} {
			t.Run(tc.exp, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "/futures/data/basis", r.URL.Path, "GetCoinMarginedFuturesBasisData should request the basis path")
					assert.Equal(t, url.Values{"pair": {"BTCUSD"}, "contractType": {"PERPETUAL"}, "period": {tc.exp}}, r.URL.Query(), "GetCoinMarginedFuturesBasisData should send the period as Binance writes it")
					_, err := w.Write([]byte(`[]`))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := ex.GetCoinMarginedFuturesBasisData(t.Context(), &CoinMarginedFuturesStatisticsRequest{Pair: currency.NewCode("BTCUSD"), ContractType: ContractTypePerpetual, Period: tc.period})
				assert.NoError(t, err, "GetCoinMarginedFuturesBasisData should not error")
			})
		}
	})

	result, err := e.GetCoinMarginedFuturesBasisData(t.Context(), &CoinMarginedFuturesStatisticsRequest{Pair: currency.NewCode("BTCUSD"), ContractType: "CURRENT_QUARTER", Period: kline.FiveMin, StartTime: startTime, EndTime: endTime})
	require.NoError(t, err, "GetCoinMarginedFuturesBasisData must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesBasisResponse{
			{
				IndexPrice:          85913.95737453,
				ContractType:        "CURRENT_QUARTER",
				BasisRate:           0.0112,
				FuturesPrice:        86872.4,
				AnnualisedBasisRate: 0.0511,
				Basis:               958.44262547,
				Pair:                "BTCUSD",
				Timestamp:           types.Time(time.Unix(1791278100, 0)),
			},
			{
				IndexPrice:          85988.84769358,
				ContractType:        "CURRENT_QUARTER",
				BasisRate:           0.0111,
				FuturesPrice:        86942.1,
				AnnualisedBasisRate: 0.0507,
				Basis:               953.25230642,
				Pair:                "BTCUSD",
				Timestamp:           types.Time(time.Unix(1791278400, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesBasisData should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesBasisData should return basis records")
}

func TestFuturesStatisticsParams(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	pair := currency.NewCode("BTCUSD")
	for _, tc := range []struct {
		name                 string
		req                  *CoinMarginedFuturesStatisticsRequest
		contractTypeRequired bool
		exp                  url.Values
		err                  error
	}{
		{name: "nil request", contractTypeRequired: true, err: common.ErrNilPointer},
		{name: "empty pair", req: &CoinMarginedFuturesStatisticsRequest{ContractType: ContractTypeCurrentQuarter, Period: kline.FiveMin}, contractTypeRequired: true, err: currency.ErrCurrencyPairEmpty},
		{name: "required contract type unset", req: &CoinMarginedFuturesStatisticsRequest{Pair: pair, Period: kline.FiveMin}, contractTypeRequired: true, err: errContractTypeIsRequired},
		{name: "empty period", req: &CoinMarginedFuturesStatisticsRequest{Pair: pair, ContractType: ContractTypeCurrentQuarter}, contractTypeRequired: true, err: errInvalidPeriodOrInterval},
		{name: "start after end", req: &CoinMarginedFuturesStatisticsRequest{Pair: pair, ContractType: ContractTypeCurrentQuarter, Period: kline.FiveMin, StartTime: endTime, EndTime: startTime}, contractTypeRequired: true, err: common.ErrStartAfterEnd},
		{
			name:                 "every parameter",
			req:                  &CoinMarginedFuturesStatisticsRequest{Pair: currency.NewCode("btcusd"), ContractType: ContractTypeCurrentQuarter, Period: kline.FiveMin, Limit: 30, StartTime: startTime, EndTime: endTime},
			contractTypeRequired: true,
			exp:                  url.Values{"pair": {"BTCUSD"}, "contractType": {"CURRENT_QUARTER"}, "period": {"5m"}, "limit": {"30"}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}},
		},
		{
			name:                 "required parameters alone",
			req:                  &CoinMarginedFuturesStatisticsRequest{Pair: pair, ContractType: ContractTypePerpetual, Period: kline.OneDay},
			contractTypeRequired: true,
			exp:                  url.Values{"pair": {"BTCUSD"}, "contractType": {"PERPETUAL"}, "period": {"1d"}},
		},
		{name: "optional contract type unset", req: &CoinMarginedFuturesStatisticsRequest{Pair: pair, Period: kline.OneHour}, exp: url.Values{"pair": {"BTCUSD"}, "period": {"1h"}}},
		{name: "optional contract type unset for a lower-case pair", req: &CoinMarginedFuturesStatisticsRequest{Pair: currency.NewCode("btcusd"), Period: kline.FiveMin}, exp: url.Values{"pair": {"BTCUSD"}, "period": {"5m"}}},
		{name: "optional contract type set", req: &CoinMarginedFuturesStatisticsRequest{Pair: pair, ContractType: ContractTypeAll, Period: kline.FiveMin}, exp: url.Values{"pair": {"BTCUSD"}, "contractType": {"ALL"}, "period": {"5m"}}},
		{name: "start time alone", req: &CoinMarginedFuturesStatisticsRequest{Pair: pair, Period: kline.TwelveHour, StartTime: startTime}, exp: url.Values{"pair": {"BTCUSD"}, "period": {"12h"}, "startTime": {"1744103854944"}}},
		{name: "end time alone", req: &CoinMarginedFuturesStatisticsRequest{Pair: pair, Period: kline.FourHour, EndTime: endTime}, exp: url.Values{"pair": {"BTCUSD"}, "period": {"4h"}, "endTime": {"1744190254944"}}},
		{name: "limit alone", req: &CoinMarginedFuturesStatisticsRequest{Pair: pair, Period: kline.FifteenMin, Limit: 30}, exp: url.Values{"pair": {"BTCUSD"}, "period": {"15m"}, "limit": {"30"}}},
		{name: "largest limit alone", req: &CoinMarginedFuturesStatisticsRequest{Pair: pair, Period: kline.FifteenMin, Limit: 500}, exp: url.Values{"pair": {"BTCUSD"}, "period": {"15m"}, "limit": {"500"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.futuresStatisticsParams(tc.req, tc.contractTypeRequired)
			require.ErrorIs(t, err, tc.err, "futuresStatisticsParams must return the expected error")
			assert.Equal(t, tc.exp, params, "futuresStatisticsParams should return the parameters set")
		})
	}
}

func TestCoinMarginedFuturesServerTime(t *testing.T) {
	t.Parallel()
	result, err := e.CoinMarginedFuturesServerTime(t.Context())
	require.NoError(t, err, "CoinMarginedFuturesServerTime must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, time.UnixMilli(1791298531317), result, "CoinMarginedFuturesServerTime should decode the server time")
		return
	}
	assert.WithinDuration(t, time.Now(), result, time.Minute, "CoinMarginedFuturesServerTime should return the current time")
}

func TestGetCoinMarginedFuturesAggregatedTradesList(t *testing.T) {
	t.Parallel()
	_, err := e.GetCoinMarginedFuturesAggregatedTradesList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCoinMarginedFuturesAggregatedTradesList must reject a nil request")
	_, err = e.GetCoinMarginedFuturesAggregatedTradesList(t.Context(), &CoinMarginedFuturesAggregatedTradesRequest{Limit: 5})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCoinMarginedFuturesAggregatedTradesList must reject an empty symbol")

	testRequestFields(t, exactRequest{"GET dapi.test/dapi/v1/aggTrades?fromId=1234&limit=5&symbol=BTCUSD_PERP", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetCoinMarginedFuturesAggregatedTradesList(ctx, &CoinMarginedFuturesAggregatedTradesRequest{Symbol: testCoinMarginedFuturesPair, FromID: 1234, Limit: 5})
	})
	ensureTradablePairs(t)
	_, endTime := getTime()
	// Binance only serves the last 48 hours of aggregate trades, in windows shorter than an hour
	startTime := endTime.Add(-30 * time.Minute)
	_, err = e.GetCoinMarginedFuturesAggregatedTradesList(t.Context(), &CoinMarginedFuturesAggregatedTradesRequest{Symbol: coinmTradablePair, Limit: 5, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCoinMarginedFuturesAggregatedTradesList must reject a start time after the end time")

	result, err := e.GetCoinMarginedFuturesAggregatedTradesList(t.Context(), &CoinMarginedFuturesAggregatedTradesRequest{Symbol: coinmTradablePair, Limit: 5, StartTime: startTime, EndTime: endTime})
	require.NoError(t, err, "GetCoinMarginedFuturesAggregatedTradesList must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesAggregatedTradeResponse{
			{
				AggregateTradeID: 499297222,
				Price:            86060.2,
				Quantity:         46,
				FirstTradeID:     1157454712,
				LastTradeID:      1157454714,
				Timestamp:        types.Time(time.UnixMilli(1791283360152)),
			},
			{
				AggregateTradeID: 499297223,
				Price:            86060.4,
				Quantity:         1,
				FirstTradeID:     1157454715,
				LastTradeID:      1157454715,
				Timestamp:        types.Time(time.UnixMilli(1791283360296)),
			},
			{
				AggregateTradeID: 499297224,
				Price:            86060.6,
				Quantity:         40,
				FirstTradeID:     1157454716,
				LastTradeID:      1157454716,
				Timestamp:        types.Time(time.UnixMilli(1791283360296)),
				IsBuyerMaker:     true,
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesAggregatedTradesList should decode every field")
		return
	}
	assert.NotNil(t, result, "GetCoinMarginedFuturesAggregatedTradesList should return aggregate trades")
}

func TestGetCoinMarginedFuturesContinuousKlineData(t *testing.T) {
	t.Parallel()
	_, err := e.GetCoinMarginedFuturesContinuousKlineData(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCoinMarginedFuturesContinuousKlineData must reject a nil request")
	_, err = e.GetCoinMarginedFuturesContinuousKlineData(t.Context(), &CoinMarginedFuturesContinuousKlineRequest{ContractType: "CURRENT_QUARTER", Interval: kline.OneHour})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCoinMarginedFuturesContinuousKlineData must reject an empty pair")
	_, err = e.GetCoinMarginedFuturesContinuousKlineData(t.Context(), &CoinMarginedFuturesContinuousKlineRequest{Pair: currency.NewCode("BTCUSD"), Interval: kline.OneHour})
	require.ErrorIs(t, err, errContractTypeIsRequired, "GetCoinMarginedFuturesContinuousKlineData must reject an empty contract type")
	_, err = e.GetCoinMarginedFuturesContinuousKlineData(t.Context(), &CoinMarginedFuturesContinuousKlineRequest{Pair: currency.NewCode("BTCUSD"), ContractType: "CURRENT_QUARTER"})
	require.ErrorIs(t, err, kline.ErrInvalidInterval, "GetCoinMarginedFuturesContinuousKlineData must reject an empty interval")

	startTime, endTime := getTime()
	_, err = e.GetCoinMarginedFuturesContinuousKlineData(t.Context(), &CoinMarginedFuturesContinuousKlineRequest{Pair: currency.NewCode("BTCUSD"), ContractType: "CURRENT_QUARTER", Interval: kline.OneHour, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCoinMarginedFuturesContinuousKlineData must reject a start time after the end time")

	result, err := e.GetCoinMarginedFuturesContinuousKlineData(t.Context(), &CoinMarginedFuturesContinuousKlineRequest{Pair: currency.NewCode("BTCUSD"), ContractType: "CURRENT_QUARTER", Interval: kline.OneHour, StartTime: startTime, EndTime: endTime, Limit: 5})
	require.NoError(t, err, "GetCoinMarginedFuturesContinuousKlineData must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesCandleStickResponse{
			{
				OpenTime:                  types.Time(time.Unix(1744106400, 0)),
				Open:                      79836.5,
				High:                      80120.1,
				Low:                       79745.5,
				Close:                     79890.3,
				VolumeInContracts:         15708,
				CloseTime:                 types.Time(time.UnixMilli(1744109999999)),
				BaseAssetVolume:           19.64641546,
				NumberOfTrades:            507,
				TakerBuyVolumeInContracts: 8474,
				TakerBuyBaseAssetVolume:   10.60066335,
			},
			{
				OpenTime:                  types.Time(time.Unix(1744110000, 0)),
				Open:                      79954.9,
				High:                      80999.2,
				Low:                       79927,
				Close:                     80916.5,
				VolumeInContracts:         24560,
				CloseTime:                 types.Time(time.UnixMilli(1744113599999)),
				BaseAssetVolume:           30.511258,
				NumberOfTrades:            827,
				TakerBuyVolumeInContracts: 14297,
				TakerBuyBaseAssetVolume:   17.75126477,
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesContinuousKlineData should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesContinuousKlineData should return klines")
}

func TestKlineParams(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	for _, tc := range []struct {
		name               string
		interval           kline.Interval
		startTime, endTime time.Time
		limit              uint64
		exp                url.Values
		err                error
	}{
		{name: "empty interval", startTime: startTime, endTime: endTime, limit: 5, err: kline.ErrInvalidInterval},
		{name: "start after end", interval: kline.OneHour, startTime: endTime, endTime: startTime, limit: 5, err: common.ErrStartAfterEnd},
		{
			name: "every parameter", interval: kline.OneHour, startTime: startTime, endTime: endTime, limit: 5,
			exp: url.Values{"interval": {"1h"}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "limit": {"5"}},
		},
		{name: "interval alone", interval: kline.OneMonth, exp: url.Values{"interval": {"1M"}}},
		{name: "start time alone", interval: kline.OneDay, startTime: startTime, exp: url.Values{"interval": {"1d"}, "startTime": {"1744103854944"}}},
		{name: "end time alone", interval: kline.OneWeek, endTime: endTime, exp: url.Values{"interval": {"1w"}, "endTime": {"1744190254944"}}},
		{name: "limit alone", interval: kline.FifteenMin, limit: 1500, exp: url.Values{"interval": {"15m"}, "limit": {"1500"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.klineParams(tc.interval, tc.startTime, tc.endTime, tc.limit)
			require.ErrorIs(t, err, tc.err, "klineParams must return the expected error")
			assert.Equal(t, tc.exp, params, "klineParams should return the parameters set")
		})
	}
}

func TestCoinMarginedFuturesExchangeInfo(t *testing.T) {
	t.Parallel()
	result, err := e.CoinMarginedFuturesExchangeInfo(t.Context())
	require.NoError(t, err, "CoinMarginedFuturesExchangeInfo must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesExchangeInfoResponse{
			ExchangeFilters: []string{
				"EXCHANGE_MAX_NUM_ORDERS",
			},
			RateLimits: []RateLimitInfoResponse{
				{
					RateLimitType:  "REQUEST_WEIGHT",
					Interval:       "MINUTE",
					IntervalNumber: 1,
					Limit:          2400,
				},
				{
					RateLimitType:  "ORDERS",
					Interval:       "MINUTE",
					IntervalNumber: 1,
					Limit:          1200,
				},
			},
			ServerTime: types.Time(time.UnixMilli(1791278101111)),
			Symbols: []CoinMarginedFuturesSymbolInfo{
				{
					Filters: []CoinMarginedFuturesSymbolFilter{
						{
							FilterType: "PRICE_FILTER",
							MaxPrice:   4520958,
							MinPrice:   1000,
							TickSize:   0.1,
						},
						{
							FilterType:  "LOT_SIZE",
							MaxQuantity: 1000000,
							MinQuantity: 1,
							StepSize:    1,
						},
						{
							FilterType:  "MARKET_LOT_SIZE",
							MaxQuantity: 60000,
							MinQuantity: 1,
							StepSize:    1,
						},
						{
							FilterType: "MAX_NUM_ORDERS",
							Limit:      200,
						},
						{
							FilterType: "MAX_NUM_ALGO_ORDERS",
							Limit:      20,
						},
						{
							FilterType:        "PERCENT_PRICE",
							MultiplierUp:      1.05,
							MultiplierDown:    0.95,
							MultiplierDecimal: 4,
						},
					},
					OrderTypes: []OrderType{
						"LIMIT",
						"MARKET",
						"STOP",
						"STOP_MARKET",
						"TAKE_PROFIT",
						"TAKE_PROFIT_MARKET",
						"TRAILING_STOP_MARKET",
					},
					TimeInForce: []TimeInForce{
						"GTC",
						"IOC",
						"FOK",
						"GTX",
					},
					LiquidationFee:           0.015,
					MarketTakeBound:          0.05,
					Symbol:                   "BTCUSD_PERP",
					Pair:                     "BTCUSD",
					ContractType:             "PERPETUAL",
					DeliveryDate:             types.Time(time.Unix(4133404800, 0)),
					OnboardDate:              types.Time(time.Unix(1597042800, 0)),
					ContractStatus:           "TRADING",
					ContractSize:             100,
					QuoteAsset:               currency.USD,
					BaseAsset:                currency.BTC,
					MarginAsset:              currency.BTC,
					PricePrecision:           1,
					BaseAssetPrecision:       8,
					QuotePrecision:           8,
					EqualQuantityPrecision:   4,
					TriggerProtect:           0.05,
					MaintenanceMarginPercent: 2.5,
					RequiredMarginPercent:    5,
					UnderlyingType:           "COIN",
					UnderlyingSubType: []string{
						"PoW",
					},
					MaxMoveOrderLimit: 10000,
					PermissionSets: []string{
						"GRID",
					},
				},
				{
					Filters: []CoinMarginedFuturesSymbolFilter{
						{
							FilterType: "PRICE_FILTER",
							MaxPrice:   4671848,
							MinPrice:   1000,
							TickSize:   0.1,
						},
						{
							FilterType:  "LOT_SIZE",
							MaxQuantity: 1000000,
							MinQuantity: 1,
							StepSize:    1,
						},
						{
							FilterType:  "MARKET_LOT_SIZE",
							MaxQuantity: 1000,
							MinQuantity: 1,
							StepSize:    1,
						},
						{
							FilterType: "MAX_NUM_ORDERS",
							Limit:      200,
						},
						{
							FilterType: "MAX_NUM_ALGO_ORDERS",
							Limit:      20,
						},
						{
							FilterType:        "PERCENT_PRICE",
							MultiplierUp:      1.05,
							MultiplierDown:    0.95,
							MultiplierDecimal: 4,
						},
					},
					OrderTypes: []OrderType{
						"LIMIT",
						"MARKET",
						"STOP",
						"STOP_MARKET",
						"TAKE_PROFIT",
						"TAKE_PROFIT_MARKET",
						"TRAILING_STOP_MARKET",
					},
					TimeInForce: []TimeInForce{
						"GTC",
						"IOC",
						"FOK",
						"GTX",
					},
					LiquidationFee:           0.01,
					MarketTakeBound:          0.05,
					Symbol:                   "BTCUSD_261225",
					Pair:                     "BTCUSD",
					ContractType:             "CURRENT_QUARTER",
					DeliveryDate:             types.Time(time.Unix(1798185600, 0)),
					OnboardDate:              types.Time(time.Unix(1782460800, 0)),
					ContractStatus:           "TRADING",
					ContractSize:             100,
					QuoteAsset:               currency.USD,
					BaseAsset:                currency.BTC,
					MarginAsset:              currency.BTC,
					PricePrecision:           1,
					QuantityPrecision:        1,
					BaseAssetPrecision:       8,
					QuotePrecision:           8,
					EqualQuantityPrecision:   4,
					TriggerProtect:           0.05,
					MaintenanceMarginPercent: 2.5,
					RequiredMarginPercent:    5,
					UnderlyingType:           "COIN",
					UnderlyingSubType: []string{
						"PoW",
					},
					MaxMoveOrderLimit: 10000,
					PermissionSets: []string{
						"GRID",
					},
				},
			},
			Timezone: "UTC",
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesExchangeInfo should decode every field")
		return
	}
	assert.NotEmpty(t, result.Symbols, "CoinMarginedFuturesExchangeInfo should return symbols")
}

func TestCoinMarginedFuturesGetFundingHistory(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesGetFundingHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CoinMarginedFuturesGetFundingHistory must reject a nil request")
	_, err = e.CoinMarginedFuturesGetFundingHistory(t.Context(), &CoinMarginedFuturesFundingRateHistoryRequest{Limit: 5})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesGetFundingHistory must reject an empty symbol")

	ensureTradablePairs(t)
	startTime, endTime := getTime()
	_, err = e.CoinMarginedFuturesGetFundingHistory(t.Context(), &CoinMarginedFuturesFundingRateHistoryRequest{Symbol: coinmTradablePair, Limit: 5, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "CoinMarginedFuturesGetFundingHistory must reject a start time after the end time")

	result, err := e.CoinMarginedFuturesGetFundingHistory(t.Context(), &CoinMarginedFuturesFundingRateHistoryRequest{Symbol: coinmTradablePair, Limit: 5, StartTime: startTime, EndTime: endTime})
	require.NoError(t, err, "CoinMarginedFuturesGetFundingHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesFundingRateHistoryResponse{
			{
				Symbol:      "BTCUSD_PERP",
				FundingTime: types.Time(time.Unix(1744128000, 0)),
				FundingRate: 0.00005596,
				MarkPrice:   78436.8,
				RateType:    "Regular",
			},
			{
				Symbol:      "BTCUSD_PERP",
				FundingTime: types.Time(time.UnixMilli(1744156800001)),
				FundingRate: 0.0001,
				MarkPrice:   76227.5,
				RateType:    "Regular",
			},
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesGetFundingHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesGetFundingHistory should return funding rates")
}

func TestGetCoinMarginedFuturesFundingRateInfo(t *testing.T) {
	t.Parallel()
	result, err := e.GetCoinMarginedFuturesFundingRateInfo(t.Context())
	require.NoError(t, err, "GetCoinMarginedFuturesFundingRateInfo must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesFundingRateInfoResponse{
			{
				Symbol:                   "BTCUSD_PERP",
				AdjustedFundingRateCap:   0.025,
				AdjustedFundingRateFloor: -0.025,
				FundingIntervalHours:     8,
			},
			{
				Symbol:                   "SUIUSD_PERP",
				AdjustedFundingRateCap:   0.03,
				AdjustedFundingRateFloor: -0.03,
				FundingIntervalHours:     4,
				Disclaimer:               true,
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesFundingRateInfo should decode every field")
		return
	}
	assert.NotNil(t, result, "GetCoinMarginedFuturesFundingRateInfo should return a list, which may be empty")
}

func TestGetCoinMarginedFuturesIndexAndMarkPrice(t *testing.T) {
	t.Parallel()
	result, err := e.GetCoinMarginedFuturesIndexAndMarkPrice(t.Context(), currency.EMPTYPAIR, currency.NewCode("BTCUSD"))
	require.NoError(t, err, "GetCoinMarginedFuturesIndexAndMarkPrice must not error")
	if mockTests && !e.HTTPRecording {
		exp := []IndexMarkPriceResponse{
			{
				Symbol:               "BTCUSD_PERP",
				Pair:                 "BTCUSD",
				MarkPrice:            86068.2,
				IndexPrice:           86099.38841172,
				EstimatedSettlePrice: 86149.1986673,
				LastFundingRate:      0.00007223,
				InterestRate:         0.0001,
				NextFundingTime:      types.Time(time.Unix(1791302400, 0)),
				Time:                 types.Time(time.Unix(1791285129, 0)),
			},
			{
				Symbol:               "BTCUSD_270326",
				Pair:                 "BTCUSD",
				MarkPrice:            88252.18329554,
				IndexPrice:           86099.38841172,
				EstimatedSettlePrice: 86149.1986673,
				Time:                 types.Time(time.Unix(1791285129, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesIndexAndMarkPrice should decode every field and keep only the pair's symbols")
		return
	}
	require.NotEmpty(t, result, "GetCoinMarginedFuturesIndexAndMarkPrice must return prices")
	for i := range result {
		assert.Equalf(t, "BTCUSD", result[i].Pair, "GetCoinMarginedFuturesIndexAndMarkPrice should return only the pair's symbols, not %s", result[i].Symbol)
	}
}

func TestGetCoinMarginedFuturesIndexPriceKlines(t *testing.T) {
	t.Parallel()
	_, err := e.GetCoinMarginedFuturesIndexPriceKlines(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCoinMarginedFuturesIndexPriceKlines must reject a nil request")
	_, err = e.GetCoinMarginedFuturesIndexPriceKlines(t.Context(), &CoinMarginedFuturesIndexPriceKlineRequest{Interval: kline.OneHour})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCoinMarginedFuturesIndexPriceKlines must reject an empty pair")
	_, err = e.GetCoinMarginedFuturesIndexPriceKlines(t.Context(), &CoinMarginedFuturesIndexPriceKlineRequest{Pair: currency.NewCode("BTCUSD")})
	require.ErrorIs(t, err, kline.ErrInvalidInterval, "GetCoinMarginedFuturesIndexPriceKlines must reject an empty interval")

	startTime, endTime := getTime()
	_, err = e.GetCoinMarginedFuturesIndexPriceKlines(t.Context(), &CoinMarginedFuturesIndexPriceKlineRequest{Pair: currency.NewCode("BTCUSD"), Interval: kline.OneHour, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCoinMarginedFuturesIndexPriceKlines must reject a start time after the end time")

	result, err := e.GetCoinMarginedFuturesIndexPriceKlines(t.Context(), &CoinMarginedFuturesIndexPriceKlineRequest{Pair: currency.NewCode("BTCUSD"), Interval: kline.OneHour, StartTime: startTime, EndTime: endTime, Limit: 5})
	require.NoError(t, err, "GetCoinMarginedFuturesIndexPriceKlines must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesPriceCandleStickResponse{
			{
				OpenTime:          types.Time(time.Unix(1744106400, 0)),
				Open:              78885.27746235,
				High:              79141.48690615,
				Low:               78804.59561981,
				Close:             78973.53978691,
				CloseTime:         types.Time(time.UnixMilli(1744109999999)),
				NumberOfBasicData: 3600,
			},
			{
				OpenTime:          types.Time(time.Unix(1744110000, 0)),
				Open:              78980.18168094,
				High:              80033.66369347,
				Low:               78954.84431711,
				Close:             79957.39937586,
				CloseTime:         types.Time(time.UnixMilli(1744113599999)),
				NumberOfBasicData: 3600,
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesIndexPriceKlines should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesIndexPriceKlines should return klines")
}

// symbolKlineTests checks the request validation shared by the coin margined futures kline endpoints that take a
// symbol, and returns the request their success case sends
func symbolKlineTests(t *testing.T, fn func(*CoinMarginedFuturesKlineRequest) error) *CoinMarginedFuturesKlineRequest {
	t.Helper()
	require.ErrorIs(t, fn(nil), common.ErrNilPointer, "a nil request must be rejected")
	require.ErrorIs(t, fn(&CoinMarginedFuturesKlineRequest{Interval: kline.OneHour}), currency.ErrCurrencyPairEmpty, "an empty symbol must be rejected")
	ensureTradablePairs(t)
	require.ErrorIs(t, fn(&CoinMarginedFuturesKlineRequest{Symbol: coinmTradablePair}), kline.ErrInvalidInterval, "an empty interval must be rejected")
	startTime, endTime := getTime()
	require.ErrorIs(t, fn(&CoinMarginedFuturesKlineRequest{Symbol: coinmTradablePair, Interval: kline.OneHour, StartTime: endTime, EndTime: startTime}), common.ErrStartAfterEnd, "a start time after the end time must be rejected")
	return &CoinMarginedFuturesKlineRequest{Symbol: coinmTradablePair, Interval: kline.OneHour, StartTime: startTime, EndTime: endTime, Limit: 5}
}

func TestGetCoinMarginedFuturesKlineData(t *testing.T) {
	t.Parallel()
	t.Run("sends the interval as Binance writes it", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			interval kline.Interval
			exp      string
		}{
			{kline.OneMin, "1m"},
			{kline.ThreeMin, "3m"},
			{kline.FiveMin, "5m"},
			{kline.FifteenMin, "15m"},
			{kline.ThirtyMin, "30m"},
			{kline.OneHour, "1h"},
			{kline.TwoHour, "2h"},
			{kline.FourHour, "4h"},
			{kline.SixHour, "6h"},
			{kline.EightHour, "8h"},
			{kline.TwelveHour, "12h"},
			{kline.OneDay, "1d"},
			{kline.ThreeDay, "3d"},
			{kline.OneWeek, "1w"},
			{kline.OneMonth, "1M"},
		} {
			t.Run(tc.exp, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "/dapi/v1/klines", r.URL.Path, "GetCoinMarginedFuturesKlineData should request the klines path")
					assert.Equal(t, url.Values{"symbol": {"BTCUSD_PERP"}, "interval": {tc.exp}}, r.URL.Query(), "GetCoinMarginedFuturesKlineData should send the interval as Binance writes it")
					_, err := w.Write([]byte(`[]`))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := ex.GetCoinMarginedFuturesKlineData(t.Context(), &CoinMarginedFuturesKlineRequest{Symbol: testCoinMarginedFuturesPair, Interval: tc.interval})
				assert.NoError(t, err, "GetCoinMarginedFuturesKlineData should not error")
			})
		}
	})

	req := symbolKlineTests(t, func(r *CoinMarginedFuturesKlineRequest) error {
		_, err := e.GetCoinMarginedFuturesKlineData(t.Context(), r)
		return err
	})

	result, err := e.GetCoinMarginedFuturesKlineData(t.Context(), req)
	require.NoError(t, err, "GetCoinMarginedFuturesKlineData must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesCandleStickResponse{
			{
				OpenTime:                  types.Time(time.Unix(1744106400, 0)),
				Open:                      78844,
				High:                      79120,
				Low:                       78765,
				Close:                     78950,
				VolumeInContracts:         180128,
				CloseTime:                 types.Time(time.UnixMilli(1744109999999)),
				BaseAssetVolume:           228.21023657,
				NumberOfTrades:            8942,
				TakerBuyVolumeInContracts: 84148,
				TakerBuyBaseAssetVolume:   106.61711606,
			},
			{
				OpenTime:                  types.Time(time.Unix(1744110000, 0)),
				Open:                      78951.1,
				High:                      80000,
				Low:                       78910.1,
				Close:                     79916.1,
				VolumeInContracts:         818611,
				CloseTime:                 types.Time(time.UnixMilli(1744113599999)),
				BaseAssetVolume:           1028.54016988,
				NumberOfTrades:            23993,
				TakerBuyVolumeInContracts: 561352,
				TakerBuyBaseAssetVolume:   705.11758224,
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesKlineData should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesKlineData should return klines")
}

func TestSymbolKlineParams(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	for _, tc := range []struct {
		name string
		ex   *Exchange
		req  *CoinMarginedFuturesKlineRequest
		exp  url.Values
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "empty symbol", req: &CoinMarginedFuturesKlineRequest{Interval: kline.OneHour}, err: currency.ErrCurrencyPairEmpty},
		{name: "empty interval", req: &CoinMarginedFuturesKlineRequest{Symbol: testCoinMarginedFuturesPair}, err: kline.ErrInvalidInterval},
		{name: "start after end", req: &CoinMarginedFuturesKlineRequest{Symbol: testCoinMarginedFuturesPair, Interval: kline.OneHour, StartTime: endTime, EndTime: startTime}, err: common.ErrStartAfterEnd},
		{name: "symbol without a pair format", ex: new(Exchange), req: &CoinMarginedFuturesKlineRequest{Symbol: testCoinMarginedFuturesPair, Interval: kline.OneHour}, err: currency.ErrPairManagerNotInitialised},
		{
			name: "every parameter",
			req:  &CoinMarginedFuturesKlineRequest{Symbol: currency.NewPairWithDelimiter("btcusd", "perp", currency.UnderscoreDelimiter), Interval: kline.OneHour, StartTime: startTime, EndTime: endTime, Limit: 5},
			exp:  url.Values{"symbol": {"BTCUSD_PERP"}, "interval": {"1h"}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "limit": {"5"}},
		},
		{name: "symbol and interval alone", req: &CoinMarginedFuturesKlineRequest{Symbol: testCoinMarginedFuturesPair, Interval: kline.OneDay}, exp: url.Values{"symbol": {"BTCUSD_PERP"}, "interval": {"1d"}}},
		{
			name: "start time alone",
			req:  &CoinMarginedFuturesKlineRequest{Symbol: testCoinMarginedFuturesPair, Interval: kline.OneHour, StartTime: startTime},
			exp:  url.Values{"symbol": {"BTCUSD_PERP"}, "interval": {"1h"}, "startTime": {"1744103854944"}},
		},
		{
			name: "end time alone",
			req:  &CoinMarginedFuturesKlineRequest{Symbol: testCoinMarginedFuturesPair, Interval: kline.OneHour, EndTime: endTime},
			exp:  url.Values{"symbol": {"BTCUSD_PERP"}, "interval": {"1h"}, "endTime": {"1744190254944"}},
		},
		{
			name: "limit above the default",
			req:  &CoinMarginedFuturesKlineRequest{Symbol: testCoinMarginedFuturesPair, Interval: kline.FiveMin, Limit: 1000},
			exp:  url.Values{"symbol": {"BTCUSD_PERP"}, "interval": {"5m"}, "limit": {"1000"}},
		},
		{
			name: "delivery contract's symbol and interval alone",
			req:  &CoinMarginedFuturesKlineRequest{Symbol: currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")), Interval: kline.OneDay},
			exp:  url.Values{"symbol": {"BTCUSD_261225"}, "interval": {"1d"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := cmp.Or(tc.ex, e).symbolKlineParams(tc.req)
			require.ErrorIs(t, err, tc.err, "symbolKlineParams must return the expected error")
			assert.Equal(t, tc.exp, params, "symbolKlineParams should return the formatted symbol and the kline parameters set")
		})
	}
}

// futuresStatisticsTests checks the request validation shared by the coin margined futures statistics endpoints, and
// returns the request their success case sends
func futuresStatisticsTests(t *testing.T, contractType ContractType, fn func(*CoinMarginedFuturesStatisticsRequest) error) *CoinMarginedFuturesStatisticsRequest {
	t.Helper()
	require.ErrorIs(t, fn(nil), common.ErrNilPointer, "a nil request must be rejected")
	require.ErrorIs(t, fn(&CoinMarginedFuturesStatisticsRequest{ContractType: contractType, Period: kline.FiveMin}), currency.ErrCurrencyPairEmpty, "an empty pair must be rejected")
	require.ErrorIs(t, fn(&CoinMarginedFuturesStatisticsRequest{Pair: currency.NewCode("BTCUSD"), ContractType: contractType}), errInvalidPeriodOrInterval, "an empty period must be rejected")
	startTime, endTime := getTime()
	require.ErrorIs(t, fn(&CoinMarginedFuturesStatisticsRequest{Pair: currency.NewCode("BTCUSD"), ContractType: contractType, Period: kline.FiveMin, StartTime: endTime, EndTime: startTime}), common.ErrStartAfterEnd, "a start time after the end time must be rejected")
	return &CoinMarginedFuturesStatisticsRequest{Pair: currency.NewCode("BTCUSD"), ContractType: contractType, Period: kline.FiveMin, StartTime: startTime, EndTime: endTime}
}

func TestGetCoinMarginedFuturesMarketRatio(t *testing.T) {
	t.Parallel()
	req := futuresStatisticsTests(t, "", func(r *CoinMarginedFuturesStatisticsRequest) error {
		_, err := e.GetCoinMarginedFuturesMarketRatio(t.Context(), r)
		return err
	})
	result, err := e.GetCoinMarginedFuturesMarketRatio(t.Context(), req)
	require.NoError(t, err, "GetCoinMarginedFuturesMarketRatio must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesLongShortAccountRatioResponse{
			{
				Pair:           "BTCUSD",
				LongShortRatio: 3.662,
				LongAccount:    0.7844,
				ShortAccount:   0.2142,
				Timestamp:      types.Time(time.Unix(1791278100, 0)),
			},
			{
				Pair:           "BTCUSD",
				LongShortRatio: 3.6447,
				LongAccount:    0.7836,
				ShortAccount:   0.215,
				Timestamp:      types.Time(time.Unix(1791278400, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesMarketRatio should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesMarketRatio should return ratios")
}

func TestGetCoinMarginedFuturesMarkPriceKline(t *testing.T) {
	t.Parallel()
	req := symbolKlineTests(t, func(r *CoinMarginedFuturesKlineRequest) error {
		_, err := e.GetCoinMarginedFuturesMarkPriceKline(t.Context(), r)
		return err
	})
	result, err := e.GetCoinMarginedFuturesMarkPriceKline(t.Context(), req)
	require.NoError(t, err, "GetCoinMarginedFuturesMarkPriceKline must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesPriceCandleStickResponse{
			{
				OpenTime:          types.Time(time.Unix(1744106400, 0)),
				Open:              78844.32274145,
				High:              79119.9,
				Low:               78765,
				Close:             78940.2,
				CloseTime:         types.Time(time.UnixMilli(1744109999999)),
				NumberOfBasicData: 3600,
			},
			{
				OpenTime:          types.Time(time.Unix(1744110000, 0)),
				Open:              78946.81050573,
				High:              79999.9,
				Low:               78921.86379987,
				Close:             79916.1,
				CloseTime:         types.Time(time.UnixMilli(1744113599999)),
				NumberOfBasicData: 3600,
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesMarkPriceKline should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesMarkPriceKline should return klines")
}

func TestGetCoinMarginedFuturesHistoricalTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetCoinMarginedFuturesHistoricalTrades(t.Context(), currency.EMPTYPAIR, 0, 5)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCoinMarginedFuturesHistoricalTrades must reject an empty symbol")

	testRequestFields(t, exactRequest{"GET dapi.test/dapi/v1/historicalTrades?fromId=1234&limit=5&symbol=BTCUSD_PERP", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetCoinMarginedFuturesHistoricalTrades(ctx, testCoinMarginedFuturesPair, 1234, 5)
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetCoinMarginedFuturesHistoricalTrades(t.Context(), coinmTradablePair, 0, 5)
	require.NoError(t, err, "GetCoinMarginedFuturesHistoricalTrades must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesPublicTradesResponse{
			{
				ID:                  1157458431,
				Price:               86118.7,
				QuantityInContracts: 1,
				BaseQuantity:        0.00116118,
				Time:                types.Time(time.UnixMilli(1791285176377)),
			},
			{
				ID:                  1157458432,
				Price:               86118.7,
				QuantityInContracts: 180,
				BaseQuantity:        0.20901383,
				Time:                types.Time(time.UnixMilli(1791285176377)),
				IsBuyerMaker:        true,
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesHistoricalTrades should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesHistoricalTrades should return trades")
}

func TestCoinMarginedFuturesOpenInterest(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesOpenInterest(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesOpenInterest must reject an empty symbol")

	ensureTradablePairs(t)
	result, err := e.CoinMarginedFuturesOpenInterest(t.Context(), coinmTradablePair)
	require.NoError(t, err, "CoinMarginedFuturesOpenInterest must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesOpenInterestResponse{
			Symbol:       "BTCUSD_PERP",
			Pair:         "BTCUSD",
			OpenInterest: 12669867,
			ContractType: "PERPETUAL",
			Time:         types.Time(time.UnixMilli(1791282919818)),
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesOpenInterest should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesOpenInterest should return open interest")
}

func TestGetCoinMarginedFuturesOpenInterestStats(t *testing.T) {
	t.Parallel()
	req := futuresStatisticsTests(t, "CURRENT_QUARTER", func(r *CoinMarginedFuturesStatisticsRequest) error {
		_, err := e.GetCoinMarginedFuturesOpenInterestStats(t.Context(), r)
		return err
	})
	result, err := e.GetCoinMarginedFuturesOpenInterestStats(t.Context(), req)
	require.NoError(t, err, "GetCoinMarginedFuturesOpenInterestStats must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OpenInterestStatsResponse{
			{
				Pair:                            "BTCUSD",
				ContractType:                    "CURRENT_QUARTER",
				SumOpenInterestInContracts:      212983,
				SumOpenInterestValueInBaseAsset: 245.17046161,
				Timestamp:                       types.Time(time.Unix(1791278100, 0)),
			},
			{
				Pair:                            "BTCUSD",
				ContractType:                    "CURRENT_QUARTER",
				SumOpenInterestInContracts:      212974,
				SumOpenInterestValueInBaseAsset: 244.95863332,
				Timestamp:                       types.Time(time.Unix(1791278400, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesOpenInterestStats should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesOpenInterestStats should return statistics")
}

func TestGetCoinMarginedFuturesOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.GetCoinMarginedFuturesOrderbook(t.Context(), currency.EMPTYPAIR, 1000)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCoinMarginedFuturesOrderbook must reject an empty symbol")

	ensureTradablePairs(t)
	result, err := e.GetCoinMarginedFuturesOrderbook(t.Context(), coinmTradablePair, 1000)
	require.NoError(t, err, "GetCoinMarginedFuturesOrderbook must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesOrderBookResponse{
			LastUpdateID:      11747177501814,
			Symbol:            "BTCUSD_PERP",
			Pair:              "BTCUSD",
			MessageOutputTime: types.Time(time.UnixMilli(1791285170291)),
			TransactionTime:   types.Time(time.UnixMilli(1791285170281)),
			Bids: []orderbook.Level{
				{
					Amount: 4217,
					Price:  86110.6,
				},
				{
					Amount: 13,
					Price:  86110.5,
				},
				{
					Amount: 1,
					Price:  86109.3,
				},
			},
			Asks: []orderbook.Level{
				{
					Amount: 768,
					Price:  86110.7,
				},
				{
					Amount: 1,
					Price:  86111.4,
				},
				{
					Amount: 2,
					Price:  86112.6,
				},
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesOrderbook should decode every field")
		return
	}
	assert.NotEmpty(t, result.Bids, "GetCoinMarginedFuturesOrderbook should return bids")
}

func TestGetCoinMarginedFuturesPremiumIndexKlineData(t *testing.T) {
	t.Parallel()
	req := symbolKlineTests(t, func(r *CoinMarginedFuturesKlineRequest) error {
		_, err := e.GetCoinMarginedFuturesPremiumIndexKlineData(t.Context(), r)
		return err
	})
	result, err := e.GetCoinMarginedFuturesPremiumIndexKlineData(t.Context(), req)
	require.NoError(t, err, "GetCoinMarginedFuturesPremiumIndexKlineData must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesPremiumIndexCandleStickResponse{
			{
				OpenTime:  types.Time(time.Unix(1744106400, 0)),
				Open:      -0.00052326,
				High:      -0.00010773,
				Low:       -0.00074901,
				Close:     -0.00041092,
				CloseTime: types.Time(time.UnixMilli(1744109999999)),
			},
			{
				OpenTime:  types.Time(time.Unix(1744110000, 0)),
				Open:      -0.00028212,
				High:      0.00004144,
				Low:       -0.00073853,
				Close:     -0.00049728,
				CloseTime: types.Time(time.UnixMilli(1744113599999)),
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesPremiumIndexKlineData should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesPremiumIndexKlineData should return klines")
}

func TestGetCoinMarginedFuturesIndexPriceConstituents(t *testing.T) {
	t.Parallel()
	_, err := e.GetCoinMarginedFuturesIndexPriceConstituents(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCoinMarginedFuturesIndexPriceConstituents must reject an empty symbol")

	result, err := e.GetCoinMarginedFuturesIndexPriceConstituents(t.Context(), currency.NewCode("BTCUSD"))
	require.NoError(t, err, "GetCoinMarginedFuturesIndexPriceConstituents must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesIndexPriceConstituentsResponse{
			Symbol: "BTCUSD",
			Time:   types.Time(time.UnixMilli(1791282887128)),
			Constituents: []CoinMarginedFuturesIndexPriceConstituent{
				{
					Exchange: "binance_cross",
					Symbol:   "BTCUSDT*uindex(USDTUSD)",
					Price:    86029.70849087,
					Weight:   0.33333333,
				},
				{
					Exchange: "okex",
					Symbol:   "BTC-USDT*uindex(USDTUSD)",
					Price:    86027.99909296,
					Weight:   0.16666667,
				},
				{
					Exchange: "coinbase",
					Symbol:   "BTC-USD",
					Price:    86037.49,
					Weight:   0.33333333,
				},
				{
					Exchange: "bitstamp",
					Symbol:   "btcusd",
					Price:    86028.25,
					Weight:   0.16666667,
				},
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesIndexPriceConstituents should decode every field")
		return
	}
	assert.NotEmpty(t, result.Constituents, "GetCoinMarginedFuturesIndexPriceConstituents should return constituents")
}

func TestGetCoinMarginedFuturesPublicTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetCoinMarginedFuturesPublicTrades(t.Context(), currency.EMPTYPAIR, 5)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCoinMarginedFuturesPublicTrades must reject an empty symbol")

	ensureTradablePairs(t)
	result, err := e.GetCoinMarginedFuturesPublicTrades(t.Context(), coinmTradablePair, 5)
	require.NoError(t, err, "GetCoinMarginedFuturesPublicTrades must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesPublicTradesResponse{
			{
				ID:                  1157458431,
				Price:               86118.7,
				QuantityInContracts: 1,
				BaseQuantity:        0.00116118,
				Time:                types.Time(time.UnixMilli(1791285176377)),
			},
			{
				ID:                  1157458434,
				Price:               86118.7,
				QuantityInContracts: 20,
				BaseQuantity:        0.02322375,
				Time:                types.Time(time.UnixMilli(1791285176377)),
				IsBuyerMaker:        true,
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesPublicTrades should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesPublicTrades should return trades")
}

func TestGetCoinMarginedFuturesOrderbookTicker(t *testing.T) {
	t.Parallel()
	_, err := e.GetCoinMarginedFuturesOrderbookTicker(t.Context(), currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), currency.NewCode("BTCUSD"))
	require.ErrorIs(t, err, errSymbolAndPairMutuallyExclusive, "GetCoinMarginedFuturesOrderbookTicker must reject a symbol and a pair together")

	ensureTradablePairs(t)
	for _, tc := range []struct {
		name   string
		symbol currency.Pair
		exp    []SymbolOrderBookTickerResponse
	}{
		{"symbol", coinmTradablePair, []SymbolOrderBookTickerResponse{
			{
				LastUpdateID: 11746981095251,
				Symbol:       "BTCUSD_PERP",
				Pair:         "BTCUSD",
				BidPrice:     86002.7,
				BidQuantity:  3129,
				AskPrice:     86002.8,
				AskQuantity:  2247,
				Time:         types.Time(time.UnixMilli(1791282926732)),
			},
		}},
		{"every symbol", currency.EMPTYPAIR, []SymbolOrderBookTickerResponse{
			{
				LastUpdateID: 11747177394191,
				Symbol:       "BTCUSD_PERP",
				Pair:         "BTCUSD",
				BidPrice:     86110.6,
				BidQuantity:  4218,
				AskPrice:     86110.7,
				AskQuantity:  1013,
				Time:         types.Time(time.UnixMilli(1791285168243)),
			},
			{
				LastUpdateID: 11747177398717,
				Symbol:       "AAVEUSD_PERP",
				Pair:         "AAVEUSD",
				BidPrice:     180.84,
				BidQuantity:  63,
				AskPrice:     180.93,
				AskQuantity:  1,
				Time:         types.Time(time.UnixMilli(1791285168341)),
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetCoinMarginedFuturesOrderbookTicker(t.Context(), tc.symbol, currency.EMPTYCODE)
			require.NoError(t, err, "GetCoinMarginedFuturesOrderbookTicker must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetCoinMarginedFuturesOrderbookTicker should decode every field")
				return
			}
			assert.NotEmpty(t, result, "GetCoinMarginedFuturesOrderbookTicker should return tickers")
		})
	}
}

func TestSymbolOrPairParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		ex     *Exchange
		symbol currency.Pair
		pair   currency.Code
		exp    url.Values
		err    error
	}{
		{name: "symbol and pair together", symbol: testCoinMarginedFuturesPair, pair: currency.NewCode("BTCUSD"), err: errSymbolAndPairMutuallyExclusive},
		{name: "symbol without a pair format", ex: new(Exchange), symbol: testCoinMarginedFuturesPair, err: currency.ErrPairManagerNotInitialised},
		{name: "symbol", symbol: currency.NewPairWithDelimiter("btcusd", "perp", currency.UnderscoreDelimiter), exp: url.Values{"symbol": {"BTCUSD_PERP"}}},
		{name: "delivery contract's symbol", symbol: currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")), exp: url.Values{"symbol": {"BTCUSD_261225"}}},
		{name: "pair", pair: currency.NewCode("btcusd"), exp: url.Values{"pair": {"BTCUSD"}}},
		{name: "neither", exp: url.Values{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := cmp.Or(tc.ex, e).symbolOrPairParams(tc.symbol, tc.pair)
			require.ErrorIs(t, err, tc.err, "symbolOrPairParams must return the expected error")
			assert.Equal(t, tc.exp, params, "symbolOrPairParams should return the filter given")
		})
	}
}

func TestGetCoinMarginedFuturesSymbolPriceTicker(t *testing.T) {
	t.Parallel()
	_, err := e.GetCoinMarginedFuturesSymbolPriceTicker(t.Context(), currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), currency.NewCode("BTCUSD"))
	require.ErrorIs(t, err, errSymbolAndPairMutuallyExclusive, "GetCoinMarginedFuturesSymbolPriceTicker must reject a symbol and a pair together")

	ensureTradablePairs(t)
	for _, tc := range []struct {
		name   string
		symbol currency.Pair
		pair   currency.Code
		exp    []SymbolPriceTickerResponse
	}{
		{"symbol", coinmTradablePair, currency.EMPTYCODE, []SymbolPriceTickerResponse{
			{Symbol: "BTCUSD_PERP", Pair: "BTCUSD", Price: 86002.8, Time: types.Time(time.UnixMilli(1791282919817))},
		}},
		{"pair", currency.EMPTYPAIR, currency.NewCode("BTCUSD"), []SymbolPriceTickerResponse{
			{Symbol: "BTCUSD_PERP", Pair: "BTCUSD", Price: 86110.7, Time: types.Time(time.UnixMilli(1791285170154))},
			{Symbol: "BTCUSD_270326", Pair: "BTCUSD", Price: 88215.3, Time: types.Time(time.UnixMilli(1791285054739))},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetCoinMarginedFuturesSymbolPriceTicker(t.Context(), tc.symbol, tc.pair)
			require.NoError(t, err, "GetCoinMarginedFuturesSymbolPriceTicker must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetCoinMarginedFuturesSymbolPriceTicker should decode every field")
				return
			}
			assert.NotEmpty(t, result, "GetCoinMarginedFuturesSymbolPriceTicker should return tickers")
		})
	}
}

func TestGetCoinMarginedFuturesTakerVolume(t *testing.T) {
	t.Parallel()
	req := futuresStatisticsTests(t, "ALL", func(r *CoinMarginedFuturesStatisticsRequest) error {
		_, err := e.GetCoinMarginedFuturesTakerVolume(t.Context(), r)
		return err
	})
	_, err := e.GetCoinMarginedFuturesTakerVolume(t.Context(), &CoinMarginedFuturesStatisticsRequest{Pair: currency.NewCode("BTCUSD"), Period: kline.FiveMin})
	require.ErrorIs(t, err, errContractTypeIsRequired, "GetCoinMarginedFuturesTakerVolume must reject an empty contract type")

	result, err := e.GetCoinMarginedFuturesTakerVolume(t.Context(), req)
	require.NoError(t, err, "GetCoinMarginedFuturesTakerVolume must not error")
	if mockTests && !e.HTTPRecording {
		exp := []TakerBuySellVolumeResponse{
			{
				Pair:                            "BTCUSD",
				ContractType:                    "ALL",
				TakerBuyVolumeInContracts:       11049,
				TakerSellVolumeInContracts:      24801,
				TakerBuyVolumeValueInBaseAsset:  0.1286,
				TakerSellVolumeValueInBaseAsset: 0.2888,
				Timestamp:                       types.Time(time.Unix(1791277800, 0)),
			},
			{
				Pair:                            "BTCUSD",
				ContractType:                    "ALL",
				TakerBuyVolumeInContracts:       8673,
				TakerSellVolumeInContracts:      2939,
				TakerBuyVolumeValueInBaseAsset:  0.1009,
				TakerSellVolumeValueInBaseAsset: 0.0342,
				Timestamp:                       types.Time(time.Unix(1791278100, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesTakerVolume should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesTakerVolume should return volumes")
}

func TestGetCoinMarginedFuturesSwapTickerChangeStats(t *testing.T) {
	t.Parallel()
	_, err := e.GetCoinMarginedFuturesSwapTickerChangeStats(t.Context(), currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), currency.NewCode("BTCUSD"))
	require.ErrorIs(t, err, errSymbolAndPairMutuallyExclusive, "GetCoinMarginedFuturesSwapTickerChangeStats must reject a symbol and a pair together")

	ensureTradablePairs(t)
	for _, tc := range []struct {
		name   string
		symbol currency.Pair
		exp    []CoinMarginedFuturesPriceChangeStatsResponse
	}{
		{"symbol", coinmTradablePair, []CoinMarginedFuturesPriceChangeStatsResponse{
			{
				Symbol:               "BTCUSD_PERP",
				Pair:                 "BTCUSD",
				PriceChange:          -41,
				PriceChangePercent:   -0.048,
				WeightedAveragePrice: 85677.28191708,
				LastPrice:            85994.6,
				LastQuantity:         1,
				OpenPrice:            86035.6,
				HighPrice:            86664.7,
				LowPrice:             84911.4,
				VolumeInContracts:    7343590,
				BaseVolume:           8571.2,
				OpenTime:             types.Time(time.Unix(1791196500, 0)),
				CloseTime:            types.Time(time.UnixMilli(1791282919746)),
				FirstID:              1157292594,
				LastID:               1157454183,
				Count:                161590,
			},
		}},
		{"every symbol", currency.EMPTYPAIR, []CoinMarginedFuturesPriceChangeStatsResponse{
			{
				Symbol:               "BTCUSD_PERP",
				Pair:                 "BTCUSD",
				PriceChange:          229.7,
				PriceChangePercent:   0.267,
				WeightedAveragePrice: 85683.47028219,
				LastPrice:            86110.7,
				LastQuantity:         104,
				OpenPrice:            85881,
				HighPrice:            86664.7,
				LowPrice:             84911.4,
				VolumeInContracts:    7427276,
				BaseVolume:           8668.3,
				OpenTime:             types.Time(time.Unix(1791198720, 0)),
				CloseTime:            types.Time(time.UnixMilli(1791285170154)),
				FirstID:              1157295222,
				LastID:               1157458420,
				Count:                163199,
			},
			{
				Symbol:               "ETHUSD_PERP",
				Pair:                 "ETHUSD",
				PriceChange:          0.66,
				PriceChangePercent:   0.024,
				WeightedAveragePrice: 2704.01324921,
				LastPrice:            2710.63,
				LastQuantity:         5,
				OpenPrice:            2709.97,
				HighPrice:            2729.98,
				LowPrice:             2676.7,
				VolumeInContracts:    35914142,
				BaseVolume:           132817.92,
				OpenTime:             types.Time(time.Unix(1791198720, 0)),
				CloseTime:            types.Time(time.UnixMilli(1791285160251)),
				FirstID:              1240782270,
				LastID:               1240881063,
				Count:                98794,
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetCoinMarginedFuturesSwapTickerChangeStats(t.Context(), tc.symbol, currency.EMPTYCODE)
			require.NoError(t, err, "GetCoinMarginedFuturesSwapTickerChangeStats must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetCoinMarginedFuturesSwapTickerChangeStats should decode every field")
				return
			}
			assert.NotEmpty(t, result, "GetCoinMarginedFuturesSwapTickerChangeStats should return statistics")
		})
	}
}

func TestGetCoinMarginedFuturesTraderAccountRatio(t *testing.T) {
	t.Parallel()
	req := futuresStatisticsTests(t, "", func(r *CoinMarginedFuturesStatisticsRequest) error {
		_, err := e.GetCoinMarginedFuturesTraderAccountRatio(t.Context(), r)
		return err
	})
	result, err := e.GetCoinMarginedFuturesTraderAccountRatio(t.Context(), req)
	require.NoError(t, err, "GetCoinMarginedFuturesTraderAccountRatio must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesLongShortAccountRatioResponse{
			{
				Pair:           "BTCUSD",
				LongShortRatio: 3.946,
				LongAccount:    0.7967,
				ShortAccount:   0.2019,
				Timestamp:      types.Time(time.Unix(1791278100, 0)),
			},
			{
				Pair:           "BTCUSD",
				LongShortRatio: 3.9455,
				LongAccount:    0.7966,
				ShortAccount:   0.2019,
				Timestamp:      types.Time(time.Unix(1791278400, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesTraderAccountRatio should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesTraderAccountRatio should return ratios")
}

func TestGetCoinMarginedFuturesTraderPositionsRatio(t *testing.T) {
	t.Parallel()
	req := futuresStatisticsTests(t, "", func(r *CoinMarginedFuturesStatisticsRequest) error {
		_, err := e.GetCoinMarginedFuturesTraderPositionsRatio(t.Context(), r)
		return err
	})
	result, err := e.GetCoinMarginedFuturesTraderPositionsRatio(t.Context(), req)
	require.NoError(t, err, "GetCoinMarginedFuturesTraderPositionsRatio must not error")
	if mockTests && !e.HTTPRecording {
		exp := []TopTraderPositionRatioResponse{
			{
				Pair:           "BTCUSD",
				LongShortRatio: 2.3599,
				LongPosition:   0.7024,
				ShortPosition:  0.2976,
				Timestamp:      types.Time(time.Unix(1791278100, 0)),
			},
			{
				Pair:           "BTCUSD",
				LongShortRatio: 2.3645,
				LongPosition:   0.7028,
				ShortPosition:  0.2972,
				Timestamp:      types.Time(time.Unix(1791278400, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesTraderPositionsRatio should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCoinMarginedFuturesTraderPositionsRatio should return ratios")
}

func TestCheckSymbolOrPair(t *testing.T) {
	t.Parallel()
	symbol := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	for _, tc := range []struct {
		name    string
		symbol  currency.Pair
		pair    currency.Code
		orderID uint64
		err     error
	}{
		{"neither", currency.EMPTYPAIR, currency.EMPTYCODE, 0, errSymbolOrPairRequired},
		{"order ID with neither", currency.EMPTYPAIR, currency.EMPTYCODE, 1, errSymbolOrPairRequired},
		{"order ID with pair", currency.EMPTYPAIR, currency.NewCode("BTCUSD"), 1, errOrderIDRequiresSymbol},
		{"order ID with symbol", symbol, currency.EMPTYCODE, 1, nil},
		{"pair", currency.EMPTYPAIR, currency.NewCode("BTCUSD"), 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, checkSymbolOrPair(tc.symbol, tc.pair, tc.orderID), tc.err, "checkSymbolOrPair should return the expected error")
		})
	}
}

func TestCoinMarginedFuturesTradeHistory(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesTradeHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CoinMarginedFuturesTradeHistory must reject a nil request")
	_, err = e.CoinMarginedFuturesTradeHistory(t.Context(), &CoinMarginedFuturesAccountTradeListRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesTradeHistory must require a symbol or a pair")
	ensureTradablePairs(t)
	_, err = e.CoinMarginedFuturesTradeHistory(t.Context(), &CoinMarginedFuturesAccountTradeListRequest{Symbol: coinmTradablePair, Pair: currency.NewCode("BTCUSD")})
	require.ErrorIs(t, err, errSymbolAndPairMutuallyExclusive, "CoinMarginedFuturesTradeHistory must reject a symbol and a pair together")
	_, err = e.CoinMarginedFuturesTradeHistory(t.Context(), &CoinMarginedFuturesAccountTradeListRequest{Pair: currency.NewCode("BTCUSD"), FromID: 1})
	require.ErrorIs(t, err, errFromIDMutuallyExclusive, "CoinMarginedFuturesTradeHistory must reject a from ID with a pair")

	ensureTradablePairs(t)
	startTime, endTime := getTime()
	_, err = e.CoinMarginedFuturesTradeHistory(t.Context(), &CoinMarginedFuturesAccountTradeListRequest{Symbol: coinmTradablePair, StartTime: startTime, FromID: 1})
	require.ErrorIs(t, err, errFromIDMutuallyExclusive, "CoinMarginedFuturesTradeHistory must reject a from ID with a time window")
	_, err = e.CoinMarginedFuturesTradeHistory(t.Context(), &CoinMarginedFuturesAccountTradeListRequest{Symbol: coinmTradablePair, StartTime: endTime, EndTime: startTime, Limit: 5})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "CoinMarginedFuturesTradeHistory must reject a start time after the end time")

	testRequestFields(t, exactRequest{"signed GET dapi.test/dapi/v1/userTrades?fromId=1234&limit=5&orderId=678&symbol=BTCUSD_PERP", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.CoinMarginedFuturesTradeHistory(ctx, &CoinMarginedFuturesAccountTradeListRequest{Symbol: testCoinMarginedFuturesPair, OrderID: 678, FromID: 1234, Limit: 5})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	// The endpoint also returns USDⓈ-M trades since the integration, which carry a quote quantity instead of a base one
	for _, tc := range []struct {
		name   string
		symbol currency.Pair
		pair   currency.Code
		exp    []CoinMarginedFuturesAccountTradeListResponse
	}{
		{"coin margined symbol", coinmTradablePair, currency.EMPTYCODE, []CoinMarginedFuturesAccountTradeListResponse{
			{
				Symbol:          "BTCUSD_PERP",
				ID:              1157458432,
				OrderID:         28,
				Pair:            "BTCUSD",
				Side:            "SELL",
				Price:           86118.7,
				Quantity:        180,
				RealisedPNL:     0.00001574,
				MarginAsset:     currency.BTC,
				BaseQuantity:    0.20901383,
				Commission:      0.0001045,
				CommissionAsset: currency.BTC,
				Time:            types.Time(time.Unix(1744120800, 0)),
				PositionSide:    "BOTH",
				Maker:           true,
			},
			{
				Symbol:          "BTCUSD_PERP",
				ID:              1157458433,
				OrderID:         29,
				Pair:            "BTCUSD",
				Side:            "BUY",
				Price:           86120.1,
				Quantity:        1,
				MarginAsset:     currency.BTC,
				BaseQuantity:    0.00116116,
				Commission:      0.00000058,
				CommissionAsset: currency.BTC,
				Time:            types.Time(time.Unix(1744120801, 0)),
				PositionSide:    "BOTH",
				Buyer:           true,
			},
		}},
		{"USDⓈ-M pair", currency.EMPTYPAIR, currency.NewCode("BTCUSDT"), []CoinMarginedFuturesAccountTradeListResponse{
			{
				Symbol:          "BTCUSDT",
				ID:              6096753380,
				OrderID:         8886774,
				Pair:            "BTCUSDT",
				Side:            "BUY",
				Price:           78950.1,
				Quantity:        0.002,
				RealisedPNL:     1.20532,
				MarginAsset:     currency.USDT,
				QuoteQuantity:   157.9002,
				Commission:      0.06316008,
				CommissionAsset: currency.USDT,
				Time:            types.Time(time.Unix(1744120800, 0)),
				PositionSide:    "BOTH",
				Buyer:           true,
				Maker:           true,
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.CoinMarginedFuturesTradeHistory(t.Context(), &CoinMarginedFuturesAccountTradeListRequest{Symbol: tc.symbol, Pair: tc.pair, StartTime: startTime, EndTime: endTime, Limit: 5})
			require.NoError(t, err, "CoinMarginedFuturesTradeHistory must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "CoinMarginedFuturesTradeHistory should decode every field")
				return
			}
			assert.NotNil(t, result, "CoinMarginedFuturesTradeHistory should return trades")
		})
	}
}

func TestGetAllCoinMarginedFuturesOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetAllCoinMarginedFuturesOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAllCoinMarginedFuturesOrders must reject a nil request")
	_, err = e.GetAllCoinMarginedFuturesOrders(t.Context(), &CoinMarginedFuturesAllOrdersRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetAllCoinMarginedFuturesOrders must require a symbol or a pair")
	_, err = e.GetAllCoinMarginedFuturesOrders(t.Context(), &CoinMarginedFuturesAllOrdersRequest{Pair: currency.NewCode("BTCUSD"), OrderID: 1})
	require.ErrorIs(t, err, errOrderIDRequiresSymbol, "GetAllCoinMarginedFuturesOrders must reject an order ID with a pair")
	ensureTradablePairs(t)
	_, err = e.GetAllCoinMarginedFuturesOrders(t.Context(), &CoinMarginedFuturesAllOrdersRequest{Symbol: coinmTradablePair, Pair: currency.NewCode("BTCUSD")})
	require.ErrorIs(t, err, errSymbolAndPairMutuallyExclusive, "GetAllCoinMarginedFuturesOrders must reject a symbol and a pair together")

	ensureTradablePairs(t)
	startTime, endTime := getTime()
	_, err = e.GetAllCoinMarginedFuturesOrders(t.Context(), &CoinMarginedFuturesAllOrdersRequest{Symbol: coinmTradablePair, StartTime: endTime, EndTime: startTime, Limit: 2})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAllCoinMarginedFuturesOrders must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAllCoinMarginedFuturesOrders(t.Context(), &CoinMarginedFuturesAllOrdersRequest{Symbol: coinmTradablePair, StartTime: startTime, EndTime: endTime, Limit: 2})
	require.NoError(t, err, "GetAllCoinMarginedFuturesOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesAllOrdersResponse{
			{
				AveragePrice:            9022.5,
				ClientOrderID:           "abc",
				CumulativeBase:          0.04432225,
				ExecutedQuantity:        4,
				OrderID:                 1917641,
				OriginalQuantity:        10,
				OriginalType:            "TRAILING_STOP_MARKET",
				Price:                   9020.5,
				ReduceOnly:              true,
				Side:                    "BUY",
				PositionSide:            "SHORT",
				Status:                  "PARTIALLY_FILLED",
				StopPrice:               9300,
				ClosePosition:           true,
				Symbol:                  "BTCUSD_PERP",
				Pair:                    "BTCUSD",
				Time:                    types.Time(time.UnixMilli(1579276756075)),
				TimeInForce:             "GTD",
				OrderType:               "TRAILING_STOP_MARKET",
				ActivatePrice:           9020,
				PriceRate:               0.3,
				UpdateTime:              types.Time(time.UnixMilli(1579276756075)),
				WorkingType:             "CONTRACT_PRICE",
				PriceProtect:            true,
				PriceMatch:              "OPPONENT",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				CumulativeQuote:         400,
				GoodTillDate:            types.Time(time.Unix(1579385751, 0)),
			},
			{
				AveragePrice:            9022.5,
				ClientOrderID:           "gct-cm-filled",
				CumulativeBase:          0.11080556,
				ExecutedQuantity:        10,
				OrderID:                 1917642,
				OriginalQuantity:        10,
				OriginalType:            "LIMIT",
				Price:                   9020.5,
				Side:                    "BUY",
				PositionSide:            "SHORT",
				Status:                  "FILLED",
				Symbol:                  "BTCUSD_PERP",
				Pair:                    "BTCUSD",
				Time:                    types.Time(time.UnixMilli(1579276756075)),
				TimeInForce:             "GTC",
				OrderType:               "LIMIT",
				UpdateTime:              types.Time(time.UnixMilli(1579276756075)),
				WorkingType:             "CONTRACT_PRICE",
				PriceMatch:              "NONE",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				CumulativeQuote:         1000,
			},
		}
		assert.Equal(t, exp, result, "GetAllCoinMarginedFuturesOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetAllCoinMarginedFuturesOrders should return orders")
}

func TestCoinMarginedFuturesAutoCancelAllOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesAutoCancelAllOpenOrders(t.Context(), currency.EMPTYPAIR, 30*time.Second)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesAutoCancelAllOpenOrders must reject an empty symbol")
	t.Run("a countdown that would be sent as 0", func(t *testing.T) {
		t.Parallel()
		ctx, ex := newVenueStepsExchange(t, false)
		_, err := ex.CoinMarginedFuturesAutoCancelAllOpenOrders(ctx, currency.NewPairWithDelimiter("BTCUSD", "PERP", "_"), 30000)
		assert.ErrorIs(t, err, errDurationTooShort, "CoinMarginedFuturesAutoCancelAllOpenOrders should refuse the countdown")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.CoinMarginedFuturesAutoCancelAllOpenOrders(t.Context(), coinmTradablePair, 30*time.Second)
	require.NoError(t, err, "CoinMarginedFuturesAutoCancelAllOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesAutoCancelAllOpenOrdersResponse{
			Symbol:        "BTCUSD_PERP",
			CountdownTime: types.DurationMilliseconds(30 * time.Second),
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesAutoCancelAllOpenOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesAutoCancelAllOpenOrders should return the countdown")
}

func TestCoinMarginedFuturesCancelAllOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesCancelAllOpenOrders(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesCancelAllOpenOrders must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.CoinMarginedFuturesCancelAllOpenOrders(t.Context(), coinmTradablePair)
	require.NoError(t, err, "CoinMarginedFuturesCancelAllOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesStatusResponse{
			Code:    200,
			Message: "The operation of cancel all open order is done.",
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesCancelAllOpenOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesCancelAllOpenOrders should return the status")
}

func TestFuturesOrderParams(t *testing.T) {
	t.Parallel()
	_, err := e.futuresOrderParams(nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "futuresOrderParams must reject a nil request")
	_, err = e.futuresOrderParams(&CoinMarginedFuturesNewOrderRequest{Side: "BUY", OrderType: "LIMIT"})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "futuresOrderParams must reject an empty symbol")
	symbol := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	_, err = e.futuresOrderParams(&CoinMarginedFuturesNewOrderRequest{Symbol: symbol, OrderType: "LIMIT"})
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "futuresOrderParams must reject an empty side")
	_, err = e.futuresOrderParams(&CoinMarginedFuturesNewOrderRequest{Symbol: symbol, Side: "BUY"})
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "futuresOrderParams must reject an empty order type")

	for param, req := range map[string]*CoinMarginedFuturesNewOrderRequest{
		"activationPrice=0.5": {ActivationPrice: 0.5},
		"callbackRate=0.5":    {CallbackRate: 0.5},
		"closePosition=true":  {ClosePosition: true},
		"priceProtect=true":   {PriceProtect: true},
		"reduceOnly=true":     {ReduceOnly: true},
		"stopPrice=0.5":       {StopPrice: 0.5},
	} {
		t.Run(param+" alone", func(t *testing.T) {
			t.Parallel()
			req.Symbol, req.Side, req.OrderType = symbol, SideSell, "STOP_MARKET"
			params, err := e.futuresOrderParams(req)
			require.NoError(t, err, "futuresOrderParams must not error")
			name, value, _ := strings.Cut(param, "=")
			assert.Equal(t, url.Values{"symbol": {"BTCUSD_PERP"}, "side": {"SELL"}, "type": {"STOP_MARKET"}, name: {value}}, params, "futuresOrderParams should send the parameter in its own field")
		})
	}
	params, err := e.futuresOrderParams(&CoinMarginedFuturesNewOrderRequest{
		Symbol:                  symbol,
		Side:                    "SELL",
		PositionSide:            "SHORT",
		OrderType:               "TRAILING_STOP_MARKET",
		TimeInForce:             "GTC",
		Quantity:                1000000,
		Price:                   0.00001,
		ReduceOnly:              true,
		NewClientOrderID:        "testOrder",
		StopPrice:               9300.5,
		ClosePosition:           true,
		ActivationPrice:         9020.25,
		CallbackRate:            0.3,
		WorkingType:             "MARK_PRICE",
		PriceProtect:            true,
		NewOrderResponseType:    "RESULT",
		PriceMatch:              "OPPONENT",
		SelfTradePreventionMode: "EXPIRE_BOTH",
	})
	require.NoError(t, err, "futuresOrderParams must not error")
	exp := url.Values{
		"symbol":                  {"BTCUSD_PERP"},
		"side":                    {"SELL"},
		"positionSide":            {"SHORT"},
		"type":                    {"TRAILING_STOP_MARKET"},
		"timeInForce":             {"GTC"},
		"quantity":                {"1000000"},
		"price":                   {"0.00001"},
		"reduceOnly":              {"true"},
		"newClientOrderId":        {"testOrder"},
		"stopPrice":               {"9300.5"},
		"closePosition":           {"true"},
		"activationPrice":         {"9020.25"},
		"callbackRate":            {"0.3"},
		"workingType":             {"MARK_PRICE"},
		"priceProtect":            {"true"},
		"newOrderRespType":        {"RESULT"},
		"priceMatch":              {"OPPONENT"},
		"selfTradePreventionMode": {"EXPIRE_BOTH"},
	}
	assert.Equal(t, exp, params, "futuresOrderParams should send every parameter in plain decimal notation")

	params, err = e.futuresOrderParams(&CoinMarginedFuturesNewOrderRequest{Symbol: symbol, Side: "BUY", OrderType: "MARKET"})
	require.NoError(t, err, "futuresOrderParams must not error")
	assert.Equal(t, url.Values{"symbol": {"BTCUSD_PERP"}, "side": {"BUY"}, "type": {"MARKET"}}, params, "futuresOrderParams should omit unset parameters")
}

func TestCoinMarginedFuturesModifyMultipleOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesModifyMultipleOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrEmptyParams, "CoinMarginedFuturesModifyMultipleOrders must reject no orders")
	ensureTradablePairs(t)
	_, err = e.CoinMarginedFuturesModifyMultipleOrders(t.Context(), []CoinMarginedFuturesModifyOrderRequest{{Symbol: coinmTradablePair, OrderID: 1, Side: SideBuy}})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "CoinMarginedFuturesModifyMultipleOrders must reject an order without a quantity")
	t.Run("rejects an order without a price", func(t *testing.T) {
		t.Parallel()
		_, err := e.CoinMarginedFuturesModifyMultipleOrders(t.Context(), []CoinMarginedFuturesModifyOrderRequest{
			{Symbol: coinmTradablePair, OrderID: 20072994037, Side: SideBuy, Quantity: 2, Price: 30005},
			{Symbol: coinmTradablePair, OrderID: 1, Side: SideBuy, Quantity: 1},
		})
		require.ErrorIs(t, err, limits.ErrPriceBelowMin, "CoinMarginedFuturesModifyMultipleOrders must reject an order without a price")
	})

	t.Run("modifies the orders", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		result, err := e.CoinMarginedFuturesModifyMultipleOrders(t.Context(), []CoinMarginedFuturesModifyOrderRequest{
			{Symbol: coinmTradablePair, OrderID: 20072994037, Side: SideBuy, Quantity: 2, Price: 30005, ModifyID: 1},
			{Symbol: coinmTradablePair, OrigClientOrderID: "myOrder1", Side: SideSell, Quantity: 1, Price: 30006},
		})
		require.NoError(t, err, "CoinMarginedFuturesModifyMultipleOrders must not error")
		if mockTests && !e.HTTPRecording {
			exp := []CoinMarginedFuturesModifyBatchOrderResponse{
				{
					OrderID:                 20072994037,
					Symbol:                  "BTCUSD_PERP",
					Pair:                    "BTCUSD",
					Status:                  "PARTIALLY_FILLED",
					ClientOrderID:           "LJ9R4QZDihCaS8UAOOLpgW",
					ModifyID:                1,
					Price:                   30005,
					OriginalQuantity:        2,
					ExecutedQuantity:        1,
					CumulativeQuantity:      1,
					TimeInForce:             "GTX",
					OrderType:               "LIMIT",
					ReduceOnly:              true,
					ClosePosition:           true,
					Side:                    "BUY",
					PositionSide:            "LONG",
					StopPrice:               29000,
					WorkingType:             "MARK_PRICE",
					PriceProtect:            true,
					OriginalType:            "LIMIT",
					PriceMatch:              "QUEUE",
					SelfTradePreventionMode: "EXPIRE_MAKER",
					UpdateTime:              types.Time(time.UnixMilli(1629182711600)),
				},
				{Code: -2022, Message: "ReduceOnly Order is rejected."},
			}
			assert.Equal(t, exp, result, "CoinMarginedFuturesModifyMultipleOrders should decode every field and each rejection")
		}
	})
}

func TestCoinMarginedFuturesBatchOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesBatchOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrEmptyParams, "CoinMarginedFuturesBatchOrder must reject an empty batch")
	_, err = e.CoinMarginedFuturesBatchOrder(t.Context(), []CoinMarginedFuturesNewOrderRequest{{Side: "SELL", OrderType: "STOP_MARKET", StopPrice: 60000, ClosePosition: true}})
	require.ErrorIs(t, err, errBatchClosePosition, "CoinMarginedFuturesBatchOrder must reject a close position order")
	_, err = e.CoinMarginedFuturesBatchOrder(t.Context(), []CoinMarginedFuturesNewOrderRequest{{Side: "BUY", OrderType: "LIMIT"}})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "CoinMarginedFuturesBatchOrder must reject an order without a quantity")
	_, err = e.CoinMarginedFuturesBatchOrder(t.Context(), []CoinMarginedFuturesNewOrderRequest{{Side: "BUY", OrderType: "LIMIT", Quantity: 1}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesBatchOrder must reject an order without a symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.CoinMarginedFuturesBatchOrder(t.Context(), []CoinMarginedFuturesNewOrderRequest{
		{Symbol: coinmTradablePair, Side: "BUY", OrderType: "LIMIT", TimeInForce: "GTC", Quantity: 1, Price: 10001},
		{Symbol: coinmTradablePair, Side: "SELL", OrderType: "LIMIT", TimeInForce: "GTC", Quantity: 1, Price: 9000, ReduceOnly: true},
	})
	require.NoError(t, err, "CoinMarginedFuturesBatchOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesBatchOrderResponse{
			{
				ClientOrderID:           "testOrder1",
				CumulativeQuantity:      1,
				ExecutedQuantity:        1,
				OrderID:                 22542180,
				OriginalQuantity:        1,
				Price:                   10001,
				ReduceOnly:              true,
				ClosePosition:           true,
				Side:                    "BUY",
				PositionSide:            "BOTH",
				Status:                  "FILLED",
				StopPrice:               9300,
				Symbol:                  "BTCUSD_PERP",
				Pair:                    "BTCUSD",
				TimeInForce:             "GTC",
				OrderType:               "LIMIT",
				OriginalType:            "LIMIT",
				ActivatePrice:           9020,
				PriceRate:               0.3,
				UpdateTime:              types.Time(time.UnixMilli(1566818724722)),
				WorkingType:             "CONTRACT_PRICE",
				PriceProtect:            true,
				PriceMatch:              "OPPONENT",
				SelfTradePreventionMode: "EXPIRE_MAKER",
			},
			{
				Code:    -2022,
				Message: "ReduceOnly Order is rejected.",
			},
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesBatchOrder should decode every field")
		return
	}
	assert.NotEmpty(t, result, "CoinMarginedFuturesBatchOrder should return an entry per order")
}

func TestCoinMarginedFuturesBatchCancelOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesBatchCancelOrders(t.Context(), currency.EMPTYPAIR, []uint64{283194212}, nil)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesBatchCancelOrders must reject an empty symbol")

	ensureTradablePairs(t)
	_, err = e.CoinMarginedFuturesBatchCancelOrders(t.Context(), coinmTradablePair, nil, nil)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CoinMarginedFuturesBatchCancelOrders must require an order ID or a client order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CoinMarginedFuturesBatchCancelOrders(t.Context(), coinmTradablePair, []uint64{283194212}, []string{"myOrder2"})
	require.NoError(t, err, "CoinMarginedFuturesBatchCancelOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesBatchOrderResponse{
			{
				ClientOrderID:           "myOrder1",
				CumulativeQuantity:      4,
				ExecutedQuantity:        4,
				OrderID:                 283194212,
				OriginalQuantity:        10,
				Price:                   9020.5,
				ReduceOnly:              true,
				ClosePosition:           true,
				Side:                    "SELL",
				PositionSide:            "SHORT",
				Status:                  "CANCELED",
				StopPrice:               9300,
				Symbol:                  "BTCUSD_PERP",
				Pair:                    "BTCUSD",
				TimeInForce:             "GTC",
				OrderType:               "TRAILING_STOP_MARKET",
				OriginalType:            "TRAILING_STOP_MARKET",
				ActivatePrice:           9020,
				PriceRate:               0.3,
				UpdateTime:              types.Time(time.UnixMilli(1571110484038)),
				WorkingType:             "CONTRACT_PRICE",
				PriceProtect:            true,
				PriceMatch:              "OPPONENT",
				SelfTradePreventionMode: "EXPIRE_MAKER",
			},
			{
				Code:    -2011,
				Message: "Unknown order sent.",
			},
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesBatchCancelOrders should decode every field")
		return
	}
	assert.NotEmpty(t, result, "CoinMarginedFuturesBatchCancelOrders should return an entry per order")
}

func TestCoinMarginedFuturesGetOrderData(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesGetOrderData(t.Context(), currency.EMPTYPAIR, 1573346959, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesGetOrderData must reject an empty symbol")

	ensureTradablePairs(t)
	_, err = e.CoinMarginedFuturesGetOrderData(t.Context(), coinmTradablePair, 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CoinMarginedFuturesGetOrderData must require an order ID or a client order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.CoinMarginedFuturesGetOrderData(t.Context(), coinmTradablePair, 1573346959, "")
	require.NoError(t, err, "CoinMarginedFuturesGetOrderData must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesOrderDetailResponse{
			AveragePrice:            9022.5,
			ClientOrderID:           "abc",
			CumulativeBase:          0.04432225,
			ExecutedQuantity:        4,
			OrderID:                 1573346959,
			OriginalQuantity:        10,
			OriginalType:            "TRAILING_STOP_MARKET",
			Price:                   9020.5,
			ReduceOnly:              true,
			Side:                    "BUY",
			PositionSide:            "SHORT",
			Status:                  "PARTIALLY_FILLED",
			StopPrice:               9300,
			ClosePosition:           true,
			Symbol:                  "BTCUSD_PERP",
			Pair:                    "BTCUSD",
			Time:                    types.Time(time.UnixMilli(1579276756075)),
			TimeInForce:             "GTC",
			OrderType:               "TRAILING_STOP_MARKET",
			ActivatePrice:           9020,
			PriceRate:               0.3,
			UpdateTime:              types.Time(time.UnixMilli(1579276756075)),
			WorkingType:             "CONTRACT_PRICE",
			PriceProtect:            true,
			PriceMatch:              "OPPONENT",
			SelfTradePreventionMode: "EXPIRE_MAKER",
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesGetOrderData should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesGetOrderData should return the order")
}

func TestCoinMarginedFuturesGetOrderDataAtRate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		ex            *Exchange
		symbol        currency.Pair
		orderID       uint64
		clientOrderID string
		err           error
	}{
		{"empty symbol", e, currency.EMPTYPAIR, 1573346959, "gct-1", currency.ErrCurrencyPairEmpty},
		{"neither ID", e, testCoinMarginedFuturesPair, 0, "", order.ErrOrderIDNotSet},
		{"symbol without a pair format", new(Exchange), testCoinMarginedFuturesPair, 1573346959, "gct-1", currency.ErrPairManagerNotInitialised},
		{"neither ID nor a pair format", new(Exchange), testCoinMarginedFuturesPair, 0, "", currency.ErrPairManagerNotInitialised},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := tc.ex.coinMarginedFuturesGetOrderDataAtRate(t.Context(), tc.symbol, tc.orderID, tc.clientOrderID, coinMarginedFuturesDefaultRate)
			require.ErrorIs(t, err, tc.err, "coinMarginedFuturesGetOrderDataAtRate must return the expected error")
			assert.Nil(t, result, "coinMarginedFuturesGetOrderDataAtRate should return no order")
		})
	}

	// CoinMarginedFuturesGetOrderData looks an order up on the IP pool, and an untyped cancellation or modification on the
	// cancel pool
	for _, tc := range []struct {
		name          string
		symbol        currency.Pair
		orderID       uint64
		clientOrderID string
		limit         request.EndpointLimit
		query         string
		exp           CoinMarginedFuturesOrderDetailResponse
	}{
		{"order ID", testCoinMarginedFuturesPair, 1573346959, "", coinMarginedFuturesDefaultRate, "orderId=1573346959&symbol=BTCUSD_PERP", CoinMarginedFuturesOrderDetailResponse{OrderID: 1573346959, Symbol: "BTCUSD_PERP"}},
		{"order ID for a cancellation", testCoinMarginedFuturesPair, 1573346959, "", coinMarginedFuturesCancelRate, "orderId=1573346959&symbol=BTCUSD_PERP", CoinMarginedFuturesOrderDetailResponse{OrderID: 1573346959, Symbol: "BTCUSD_PERP"}},
		{"largest order ID", testCoinMarginedFuturesPair, math.MaxUint64, "", coinMarginedFuturesDefaultRate, "orderId=18446744073709551615&symbol=BTCUSD_PERP", CoinMarginedFuturesOrderDetailResponse{OrderID: math.MaxUint64, Symbol: "BTCUSD_PERP"}},
		{"client order ID", currency.NewPairWithDelimiter("btcusd", "perp", currency.DashDelimiter), 0, "gct-1", coinMarginedFuturesDefaultRate, "origClientOrderId=gct-1&symbol=BTCUSD_PERP", CoinMarginedFuturesOrderDetailResponse{OrderID: 1573346959, Symbol: "BTCUSD_PERP"}},
		{"client order ID for a cancellation", testCoinMarginedFuturesPair, 0, "gct-1", coinMarginedFuturesCancelRate, "origClientOrderId=gct-1&symbol=BTCUSD_PERP", CoinMarginedFuturesOrderDetailResponse{OrderID: 1573346959, Symbol: "BTCUSD_PERP"}},
		{"both IDs of a delivery contract's order", currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")), 1573346959, "gct-1", coinMarginedFuturesDefaultRate, "orderId=1573346959&origClientOrderId=gct-1&symbol=BTCUSD_261225", CoinMarginedFuturesOrderDetailResponse{OrderID: 1573346959, Symbol: "BTCUSD_261225"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reply := `{"symbol":"` + tc.exp.Symbol + `","orderId":` + strconv.FormatUint(tc.exp.OrderID, 10) + `,"clientOrderId":"gct-1","pair":"BTCUSD","price":"9020.5","avgPrice":"9022.5","origQty":"10","executedQty":"4","cumBase":"0.04432225","side":"SELL","positionSide":"SHORT","status":"PARTIALLY_FILLED","time":1579276756075,"updateTime":1579276756076}`
			ex, sent := newExactRequestsExchange(t, exactRequest{"signed GET dapi.test/dapi/v1/order?" + tc.query, reply})
			limitRequestsTo(t, ex, tc.limit)
			result, err := ex.coinMarginedFuturesGetOrderDataAtRate(t.Context(), tc.symbol, tc.orderID, tc.clientOrderID, tc.limit)
			require.NoError(t, err, "coinMarginedFuturesGetOrderDataAtRate must not error")
			exp := tc.exp
			exp.ClientOrderID, exp.Pair, exp.Price, exp.AveragePrice, exp.OriginalQuantity, exp.ExecutedQuantity, exp.CumulativeBase = "gct-1", "BTCUSD", 9020.5, 9022.5, 10, 4, 0.04432225
			exp.Side, exp.PositionSide, exp.Status = SideSell, "SHORT", "PARTIALLY_FILLED"
			exp.Time, exp.UpdateTime = types.Time(time.UnixMilli(1579276756075)), types.Time(time.UnixMilli(1579276756076))
			assert.Equal(t, &exp, result, "coinMarginedFuturesGetOrderDataAtRate should return the order asked for")
			assert.Equal(t, 1, sent(), "coinMarginedFuturesGetOrderDataAtRate should send one request")
		})
	}
	for _, tc := range []struct {
		name     string
		reply    string
		refusal  *APIError
		notFound bool
	}{
		{"an order refused as not existing", `{"code":-2013,"msg":"Order does not exist."}`, &APIError{Code: -2013, Message: "Order does not exist."}, true},
		{"a lookup refused for its timestamp", `{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`, &APIError{Code: -1021, Message: "Timestamp for this request is outside of the recvWindow."}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newExactRequestsExchange(t, exactRequest{"signed GET dapi.test/dapi/v1/order?orderId=1&symbol=BTCUSD_PERP", tc.reply})
			result, err := ex.coinMarginedFuturesGetOrderDataAtRate(t.Context(), testCoinMarginedFuturesPair, 1, "", coinMarginedFuturesDefaultRate)
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr, "coinMarginedFuturesGetOrderDataAtRate must return the refusal")
			assert.Equal(t, tc.refusal, apiErr, "coinMarginedFuturesGetOrderDataAtRate should return the refusal as sent")
			assert.ErrorIs(t, err, request.ErrBadStatus, "coinMarginedFuturesGetOrderDataAtRate should return the refusal's HTTP status")
			if tc.notFound {
				assert.ErrorIs(t, err, order.ErrOrderNotFound, "coinMarginedFuturesGetOrderDataAtRate should report the order as not found")
			} else {
				assert.NotErrorIs(t, err, order.ErrOrderNotFound, "coinMarginedFuturesGetOrderDataAtRate should not report the order as not found")
			}
			assert.Nil(t, result, "coinMarginedFuturesGetOrderDataAtRate should return no order")
		})
	}

	t.Run("mocked or live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ensureTradablePairs(t)
		if mockTests && !e.HTTPRecording {
			result, err := e.coinMarginedFuturesGetOrderDataAtRate(t.Context(), coinmTradablePair, 1573346959, "", coinMarginedFuturesCancelRate)
			require.NoError(t, err, "coinMarginedFuturesGetOrderDataAtRate must not error")
			exp := &CoinMarginedFuturesOrderDetailResponse{
				AveragePrice: 9022.5, ClientOrderID: "abc", CumulativeBase: 0.04432225, ExecutedQuantity: 4, OrderID: 1573346959,
				OriginalQuantity: 10, OriginalType: "TRAILING_STOP_MARKET", Price: 9020.5, ReduceOnly: true, Side: SideBuy, PositionSide: "SHORT",
				Status: "PARTIALLY_FILLED", StopPrice: 9300, ClosePosition: true, Symbol: "BTCUSD_PERP", Pair: "BTCUSD",
				Time: types.Time(time.UnixMilli(1579276756075)), TimeInForce: "GTC", OrderType: "TRAILING_STOP_MARKET", ActivatePrice: 9020,
				PriceRate: 0.3, UpdateTime: types.Time(time.UnixMilli(1579276756075)), WorkingType: "CONTRACT_PRICE", PriceProtect: true,
				PriceMatch: "OPPONENT", SelfTradePreventionMode: "EXPIRE_MAKER",
			}
			assert.Equal(t, exp, result, "coinMarginedFuturesGetOrderDataAtRate should decode every field")
			return
		}
		// liveTestOrderID is the order ID of a COIN-M order of the account's on coinmTradablePair. Please supply your own for
		// live testing
		liveTestOrderID := uint64(0)
		if liveTestOrderID == 0 {
			t.Skip("liveTestOrderID names no order of the account's to look up")
		}
		result, err := e.coinMarginedFuturesGetOrderDataAtRate(t.Context(), coinmTradablePair, liveTestOrderID, "", coinMarginedFuturesCancelRate)
		require.NoError(t, err, "coinMarginedFuturesGetOrderDataAtRate must not error")
		require.NotNil(t, result, "coinMarginedFuturesGetOrderDataAtRate must return the order")
		assert.Equal(t, liveTestOrderID, result.OrderID, "coinMarginedFuturesGetOrderDataAtRate should return the order asked for")
		assert.NotEmpty(t, result.Status, "coinMarginedFuturesGetOrderDataAtRate should return the order's status")
	})
	t.Run("an order Binance does not know", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("a stand-in case above refuses order ID 1 as Binance's error code table describes")
		}
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		ensureTradablePairs(t)
		result, err := e.coinMarginedFuturesGetOrderDataAtRate(t.Context(), coinmTradablePair, 1, "", coinMarginedFuturesDefaultRate)
		require.ErrorIs(t, err, order.ErrOrderNotFound, "coinMarginedFuturesGetOrderDataAtRate must report the order as not found")
		assert.Nil(t, result, "coinMarginedFuturesGetOrderDataAtRate should return no order")
	})
}

func TestOrderIdentityParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		ex                *Exchange
		symbol            currency.Pair
		orderID           uint64
		origClientOrderID string
		exp               url.Values
		err               error
	}{
		{name: "empty symbol", orderID: 1573346959, err: currency.ErrCurrencyPairEmpty},
		{name: "neither ID", symbol: testCoinMarginedFuturesPair, err: order.ErrOrderIDNotSet},
		{name: "symbol without a pair format", ex: new(Exchange), symbol: testCoinMarginedFuturesPair, orderID: 1573346959, err: currency.ErrPairManagerNotInitialised},
		{name: "order ID", symbol: currency.NewPairWithDelimiter("btcusd", "perp", currency.UnderscoreDelimiter), orderID: 1573346959, exp: url.Values{"symbol": {"BTCUSD_PERP"}, "orderId": {"1573346959"}}},
		{name: "client order ID", symbol: testCoinMarginedFuturesPair, origClientOrderID: "myOrder1", exp: url.Values{"symbol": {"BTCUSD_PERP"}, "origClientOrderId": {"myOrder1"}}},
		{name: "both IDs", symbol: testCoinMarginedFuturesPair, orderID: 283194212, origClientOrderID: "myOrder1", exp: url.Values{"symbol": {"BTCUSD_PERP"}, "orderId": {"283194212"}, "origClientOrderId": {"myOrder1"}}},
		{name: "order ID wider than 32 bits", symbol: testCoinMarginedFuturesPair, orderID: 20072994037, exp: url.Values{"symbol": {"BTCUSD_PERP"}, "orderId": {"20072994037"}}},
		{name: "order ID too wide for a float64", symbol: testCoinMarginedFuturesPair, orderID: 4611875134427365377, exp: url.Values{"symbol": {"BTCUSD_PERP"}, "orderId": {"4611875134427365377"}}},
		{
			name:    "order ID of a delivery contract",
			symbol:  currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")),
			orderID: 1573346959,
			exp:     url.Values{"symbol": {"BTCUSD_261225"}, "orderId": {"1573346959"}},
		},
		{
			name:              "client order ID of a delivery contract",
			symbol:            currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")),
			origClientOrderID: "myOrder1",
			exp:               url.Values{"symbol": {"BTCUSD_261225"}, "origClientOrderId": {"myOrder1"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := cmp.Or(tc.ex, e).orderIdentityParams(tc.symbol, tc.orderID, tc.origClientOrderID)
			require.ErrorIs(t, err, tc.err, "orderIdentityParams must return the expected error")
			assert.Equal(t, tc.exp, params, "orderIdentityParams should return the formatted symbol and the IDs given")
		})
	}
}

func TestCoinMarginedFuturesModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesModifyOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CoinMarginedFuturesModifyOrder must reject a nil request")
	req := &CoinMarginedFuturesModifyOrderRequest{}
	_, err = e.CoinMarginedFuturesModifyOrder(t.Context(), req)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesModifyOrder must reject an empty symbol")
	ensureTradablePairs(t)
	req.Symbol = coinmTradablePair
	_, err = e.CoinMarginedFuturesModifyOrder(t.Context(), req)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CoinMarginedFuturesModifyOrder must reject a missing order ID")
	req.OrderID = 20072994037
	_, err = e.CoinMarginedFuturesModifyOrder(t.Context(), req)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "CoinMarginedFuturesModifyOrder must reject an empty side")
	req.Side = SideBuy
	_, err = e.CoinMarginedFuturesModifyOrder(t.Context(), req)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "CoinMarginedFuturesModifyOrder must reject an empty quantity")
	req.Quantity = 2
	_, err = e.CoinMarginedFuturesModifyOrder(t.Context(), req)
	require.ErrorIs(t, err, limits.ErrPriceBelowMin, "CoinMarginedFuturesModifyOrder must reject an empty price")
	req.Price = 30005

	t.Run("modifies the order", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		req.ModifyID = 1
		result, err := e.CoinMarginedFuturesModifyOrder(t.Context(), req)
		require.NoError(t, err, "CoinMarginedFuturesModifyOrder must not error")
		if mockTests && !e.HTTPRecording {
			exp := &CoinMarginedFuturesModifyOrderResponse{
				OrderID:                 20072994037,
				Symbol:                  "BTCUSD_PERP",
				Pair:                    "BTCUSD",
				Status:                  "PARTIALLY_FILLED",
				ClientOrderID:           "LJ9R4QZDihCaS8UAOOLpgW",
				ModifyID:                1,
				Price:                   30005,
				OriginalQuantity:        2,
				ExecutedQuantity:        1,
				CumulativeQuantity:      1,
				TimeInForce:             "GTX",
				OrderType:               "LIMIT",
				ReduceOnly:              true,
				ClosePosition:           true,
				Side:                    "BUY",
				PositionSide:            "LONG",
				StopPrice:               29000,
				WorkingType:             "MARK_PRICE",
				PriceProtect:            true,
				OriginalType:            "LIMIT",
				PriceMatch:              "QUEUE",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				UpdateTime:              types.Time(time.UnixMilli(1629182711600)),
			}
			assert.Equal(t, exp, result, "CoinMarginedFuturesModifyOrder should decode every field")
		}
	})
}

func TestFuturesModifyOrderParams(t *testing.T) {
	t.Parallel()
	ensureTradablePairs(t)
	symbol, err := e.FormatSymbol(coinmTradablePair, asset.CoinMarginedFutures)
	require.NoError(t, err, "FormatSymbol must not error")
	for _, tc := range []struct {
		name string
		req  *CoinMarginedFuturesModifyOrderRequest
		exp  url.Values
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "without a price", req: &CoinMarginedFuturesModifyOrderRequest{Symbol: coinmTradablePair, OrderID: 1, Side: SideBuy, Quantity: 2}, err: limits.ErrPriceBelowMin},
		{name: "with a negative price", req: &CoinMarginedFuturesModifyOrderRequest{Symbol: coinmTradablePair, OrderID: 1, Side: SideBuy, Quantity: 2, Price: -1}, err: limits.ErrPriceBelowMin},
		{
			name: "with a price and quantity",
			req:  &CoinMarginedFuturesModifyOrderRequest{Symbol: coinmTradablePair, OrderID: 20072994037, Side: SideBuy, Quantity: 2, Price: 30005.5},
			exp:  url.Values{"symbol": {symbol}, "orderId": {"20072994037"}, "side": {"BUY"}, "quantity": {"2"}, "price": {"30005.5"}},
		},
		{
			name: "with a modify ID",
			req:  &CoinMarginedFuturesModifyOrderRequest{Symbol: coinmTradablePair, OrigClientOrderID: "myOrder1", Side: SideSell, Quantity: 1, Price: 30006, ModifyID: 7},
			exp:  url.Values{"symbol": {symbol}, "origClientOrderId": {"myOrder1"}, "side": {"SELL"}, "quantity": {"1"}, "price": {"30006"}, "modifyId": {"7"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.futuresModifyOrderParams(tc.req)
			require.ErrorIs(t, err, tc.err, "futuresModifyOrderParams must return the expected error")
			assert.Equal(t, tc.exp, params, "futuresModifyOrderParams should send the price and quantity Binance requires")
		})
	}
}

func TestCoinMarginedFuturesNewOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesNewOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CoinMarginedFuturesNewOrder must reject a nil request")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.CoinMarginedFuturesNewOrder(t.Context(), &CoinMarginedFuturesNewOrderRequest{Symbol: coinmTradablePair, Side: "BUY", OrderType: "LIMIT", TimeInForce: "GTC", Quantity: 1, Price: 1, NewClientOrderID: "testOrder"})
	require.NoError(t, err, "CoinMarginedFuturesNewOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesOrderResponse{
			ClientOrderID:           "testOrder",
			CumulativeQuantity:      1,
			ExecutedQuantity:        1,
			OrderID:                 22542179,
			OriginalQuantity:        1,
			Price:                   1,
			ReduceOnly:              true,
			ClosePosition:           true,
			Side:                    "BUY",
			PositionSide:            "BOTH",
			Status:                  "FILLED",
			StopPrice:               9300,
			Symbol:                  "BTCUSD_PERP",
			Pair:                    "BTCUSD",
			TimeInForce:             "GTC",
			OrderType:               "LIMIT",
			OriginalType:            "LIMIT",
			ActivatePrice:           9020,
			PriceRate:               0.3,
			UpdateTime:              types.Time(time.UnixMilli(1566818724722)),
			WorkingType:             "CONTRACT_PRICE",
			PriceProtect:            true,
			PriceMatch:              "OPPONENT",
			SelfTradePreventionMode: "EXPIRE_MAKER",
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesNewOrder should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesNewOrder should return the order")
}

func TestCoinMarginedFuturesCancelOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesCancelOrder(t.Context(), currency.EMPTYPAIR, 283194212, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesCancelOrder must reject an empty symbol")

	ensureTradablePairs(t)
	_, err = e.CoinMarginedFuturesCancelOrder(t.Context(), coinmTradablePair, 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CoinMarginedFuturesCancelOrder must require an order ID or a client order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CoinMarginedFuturesCancelOrder(t.Context(), coinmTradablePair, 283194212, "myOrder1")
	require.NoError(t, err, "CoinMarginedFuturesCancelOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesOrderResponse{
			ClientOrderID:           "myOrder1",
			CumulativeQuantity:      4,
			ExecutedQuantity:        4,
			OrderID:                 283194212,
			OriginalQuantity:        10,
			Price:                   9020.5,
			ReduceOnly:              true,
			ClosePosition:           true,
			Side:                    "SELL",
			PositionSide:            "SHORT",
			Status:                  "CANCELED",
			StopPrice:               9300,
			Symbol:                  "BTCUSD_PERP",
			Pair:                    "BTCUSD",
			TimeInForce:             "GTC",
			OrderType:               "TRAILING_STOP_MARKET",
			OriginalType:            "TRAILING_STOP_MARKET",
			ActivatePrice:           9020,
			PriceRate:               0.3,
			UpdateTime:              types.Time(time.UnixMilli(1571110484038)),
			WorkingType:             "CONTRACT_PRICE",
			PriceProtect:            true,
			PriceMatch:              "OPPONENT",
			SelfTradePreventionMode: "EXPIRE_MAKER",
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesCancelOrder should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesCancelOrder should return the order")
}

func TestCoinMarginedFuturesChangeInitialLeverage(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesChangeInitialLeverage(t.Context(), currency.EMPTYPAIR, 21)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesChangeInitialLeverage must reject an empty symbol")

	ensureTradablePairs(t)
	_, err = e.CoinMarginedFuturesChangeInitialLeverage(t.Context(), coinmTradablePair, 0)
	require.ErrorIs(t, err, errLeverageRequired, "CoinMarginedFuturesChangeInitialLeverage must reject an empty leverage")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CoinMarginedFuturesChangeInitialLeverage(t.Context(), coinmTradablePair, 21)
	require.NoError(t, err, "CoinMarginedFuturesChangeInitialLeverage must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesChangeLeverageResponse{
			Leverage:    21,
			MaxQuantity: 1000,
			Symbol:      "BTCUSD_PERP",
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesChangeInitialLeverage should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesChangeInitialLeverage should return the leverage")
}

func TestCoinMarginedFuturesChangeMarginType(t *testing.T) {
	t.Parallel()
	testRequestFields(t, exactRequest{"signed POST dapi.test/dapi/v1/marginType?marginType=ISOLATED&symbol=BTCUSD_PERP", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.CoinMarginedFuturesChangeMarginType(ctx, testCoinMarginedFuturesPair, "ISOLATED")
	})
	_, err := e.CoinMarginedFuturesChangeMarginType(t.Context(), currency.EMPTYPAIR, "ISOLATED")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesChangeMarginType must reject an empty symbol")

	ensureTradablePairs(t)
	_, err = e.CoinMarginedFuturesChangeMarginType(t.Context(), coinmTradablePair, "")
	require.ErrorIs(t, err, margin.ErrInvalidMarginType, "CoinMarginedFuturesChangeMarginType must reject an empty margin type")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CoinMarginedFuturesChangeMarginType(t.Context(), coinmTradablePair, "ISOLATED")
	require.NoError(t, err, "CoinMarginedFuturesChangeMarginType must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesStatusResponse{
			Code:    200,
			Message: "success",
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesChangeMarginType should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesChangeMarginType should return the status")
}

// coinMarginedAlgoOrderReply is a COIN-M algo order as Binance replies with it. Binance gives COIN-M the USDⓈ-M algo order
// endpoints, so the requests and replies match USDⓈ-M's on the COIN-M host
const coinMarginedAlgoOrderReply = `{"algoId":3100001,"clientAlgoId":"gct-cm-stop","algoType":"CONDITIONAL","orderType":"STOP_MARKET","symbol":"BTCUSD_PERP","side":"SELL","positionSide":"BOTH","timeInForce":"GTE_GTC","quantity":"1","algoStatus":"NEW","triggerPrice":"70000","price":"0","icebergQuantity":"null","selfTradePreventionMode":"EXPIRE_MAKER","workingType":"MARK_PRICE","priceMatch":"NONE","closePosition":false,"priceProtect":false,"reduceOnly":true,"createTime":1744120800000,"updateTime":1744120800000,"triggerTime":0,"goodTillDate":0}`

// coinMarginedAlgoOrder returns coinMarginedAlgoOrderReply decoded
func coinMarginedAlgoOrder() USDTMarginedFuturesAlgoOrderBase {
	return USDTMarginedFuturesAlgoOrderBase{
		AlgoID: 3100001, ClientAlgoID: "gct-cm-stop", AlgoType: "CONDITIONAL", OrderType: "STOP_MARKET", Symbol: "BTCUSD_PERP", Side: "SELL",
		PositionSide: "BOTH", TimeInForce: "GTE_GTC", Quantity: 1, AlgoStatus: "NEW", TriggerPrice: 70000, IcebergQuantity: "null",
		SelfTradePreventionMode: "EXPIRE_MAKER", WorkingType: "MARK_PRICE", PriceMatch: "NONE", ReduceOnly: true,
		CreateTime: types.Time(time.UnixMilli(1744120800000)), UpdateTime: types.Time(time.UnixMilli(1744120800000)),
	}
}

// newExactQueryExchange returns a test exchange whose every request must be a method request for path carrying exactly
// query, besides recvWindow, signature and timestamp, and is answered with reply, and a function reporting how many
// were sent
func newExactQueryExchange(t *testing.T, method, path string, query url.Values, reply string) (ex *Exchange, sent func() int32) {
	t.Helper()
	var requests atomic.Int32
	ex = newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		assert.Equal(t, method+" "+path, r.Method+" "+r.URL.Path, "the request should use its method and path")
		assert.Equal(t, query, unsignedQuery(r), "the request should carry exactly its parameters")
		_, err := w.Write([]byte(reply))
		assert.NoError(t, err, "Write should not error")
	})
	return ex, requests.Load
}

// liveCoinMarginedOrders is held for reading by the live cases whose COIN-M orders must stay open until they end, and
// for writing by the live cases cancelling every COIN-M order of the account or changing its position mode, which run
// in parallel with them
var liveCoinMarginedOrders sync.RWMutex

// placeLiveCoinMarginedAlgoOrder places a BTCUSD_PERP stop market order selling one contract at half the mark price, so
// it cannot trigger while the test runs, and cancels it when the test ends unless Binance reports it closed without
// trading
func placeLiveCoinMarginedAlgoOrder(t *testing.T) (*USDTMarginedFuturesNewAlgoOrderRequest, *USDTMarginedFuturesNewAlgoOrderResponse) {
	t.Helper()
	liveCoinMarginedOrders.RLock()
	t.Cleanup(liveCoinMarginedOrders.RUnlock)
	pair := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	prices, err := e.GetCoinMarginedFuturesIndexAndMarkPrice(t.Context(), pair, currency.EMPTYCODE)
	require.NoError(t, err, "GetCoinMarginedFuturesIndexAndMarkPrice must not error")
	require.Len(t, prices, 1, "GetCoinMarginedFuturesIndexAndMarkPrice must return the symbol's prices")
	req := &USDTMarginedFuturesNewAlgoOrderRequest{
		AlgoType:             AlgoTypeConditional,
		Symbol:               pair,
		Side:                 SideSell,
		OrderType:            OrderTypeStopMarket,
		Quantity:             1,
		TriggerPrice:         math.Floor(prices[0].MarkPrice.Float64() / 2),
		WorkingType:          WorkingTypeMarkPrice,
		ClientAlgoID:         "gct-test-" + strconv.FormatInt(time.Now().UnixNano(), 36),
		NewOrderResponseType: NewOrderResponseTypeResult,
	}
	require.Positive(t, req.TriggerPrice, "the mark price must give a positive trigger price")
	// An account in Hedge Mode takes an order only for the position of one direction
	hedgeMode, err := e.positionMode(t.Context())
	require.NoError(t, err, "positionMode must not error")
	if hedgeMode {
		req.PositionSide = "SHORT"
	}
	// Registered before placing, as Binance may have placed an order whose reply failed
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		if o, err := e.CoinMarginedFuturesQueryAlgoOrder(ctx, 0, req.ClientAlgoID); err == nil && slices.Contains([]string{"CANCELED", "EXPIRED", "REJECTED"}, o.AlgoStatus) {
			return
		}
		_, err := e.CoinMarginedFuturesCancelAlgoOrder(ctx, 0, req.ClientAlgoID)
		assert.NoErrorf(t, err, "CoinMarginedFuturesCancelAlgoOrder should cancel the test's stop order %s", req.ClientAlgoID)
	})
	// Placed from a copy, so that the checks and the cleanup use the request as built
	sent := *req
	placed, err := e.CoinMarginedFuturesNewAlgoOrder(t.Context(), &sent)
	require.NoError(t, err, "CoinMarginedFuturesNewAlgoOrder must place the stop order")
	require.NotNil(t, placed, "CoinMarginedFuturesNewAlgoOrder must return the placed order")
	return req, placed
}

func TestCoinMarginedFuturesNewAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesNewAlgoOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CoinMarginedFuturesNewAlgoOrder must reject a nil request")
	_, err = e.CoinMarginedFuturesNewAlgoOrder(t.Context(), &USDTMarginedFuturesNewAlgoOrderRequest{AlgoType: "CONDITIONAL"})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesNewAlgoOrder must reject an empty symbol")

	ex, sent := newCancelStepsExchange(t, []cancelStep{
		{http.MethodPost, "/dapi/v1/algoOrder", map[string]string{"algoType": "CONDITIONAL", "symbol": "BTCUSD_PERP", "side": "SELL", "type": "STOP_MARKET", "quantity": "1", "triggerPrice": "70000", "workingType": "MARK_PRICE", "reduceOnly": "true", "clientAlgoId": "gct-cm-stop"}, coinMarginedAlgoOrderReply},
	})
	pair := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	placed, err := ex.CoinMarginedFuturesNewAlgoOrder(t.Context(), &USDTMarginedFuturesNewAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: pair, Side: "SELL", OrderType: "STOP_MARKET", Quantity: 1, TriggerPrice: 70000, WorkingType: "MARK_PRICE", ReduceOnly: true, ClientAlgoID: "gct-cm-stop"})
	require.NoError(t, err, "CoinMarginedFuturesNewAlgoOrder must not error")
	assert.Equal(t, &USDTMarginedFuturesNewAlgoOrderResponse{USDTMarginedFuturesAlgoOrderBase: coinMarginedAlgoOrder()}, placed, "CoinMarginedFuturesNewAlgoOrder should decode the placed algo order")
	assert.Equal(t, 1, sent(), "CoinMarginedFuturesNewAlgoOrder should send one request")

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the order's trigger price and client algo ID change each run, which recorded responses cannot match")
		}
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		req, placed := placeLiveCoinMarginedAlgoOrder(t)
		assert.NotZero(t, placed.AlgoID, "CoinMarginedFuturesNewAlgoOrder should return the algo ID")
		assert.Equal(t, req.ClientAlgoID, placed.ClientAlgoID, "the algo order should have the client algo ID sent")
		assert.Equal(t, req.AlgoType, placed.AlgoType, "the algo order should have the algo type sent")
		assert.Equal(t, req.OrderType, placed.OrderType, "the algo order should have the order type sent")
		assert.Equal(t, "BTCUSD_PERP", placed.Symbol, "the algo order should have the symbol sent")
		assert.Equal(t, req.Side, placed.Side, "the algo order should have the side sent")
		assert.Equal(t, req.Quantity, placed.Quantity.Float64(), "the algo order should have the quantity sent")
		assert.Equal(t, req.TriggerPrice, placed.TriggerPrice.Float64(), "the algo order should have the trigger price sent")
		assert.Equal(t, req.WorkingType, placed.WorkingType, "the algo order should have the working type sent")
		assert.Equal(t, "NEW", placed.AlgoStatus, "the algo order should be new")
	})
}

func TestCoinMarginedFuturesQueryAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesQueryAlgoOrder(t.Context(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CoinMarginedFuturesQueryAlgoOrder must require an algo ID or a client algo ID")

	for _, tc := range []struct {
		name         string
		algoID       uint64
		clientAlgoID string
		params       map[string]string
		algoStatus   string
	}{
		{"an algo order named by both IDs", 3100001, "gct-cm-stop", map[string]string{"algoId": "3100001", "clientAlgoId": "", "orderId": "", "origClientOrderId": ""}, "NEW"},
		{"an algo order named by its algo ID", 3100001, "", map[string]string{"algoId": "3100001", "clientAlgoId": "", "orderId": "", "origClientOrderId": ""}, "NEW"},
		{"an algo order named by its client algo ID", 0, "gct-cm-stop", map[string]string{"algoId": "", "clientAlgoId": "gct-cm-stop", "orderId": "", "origClientOrderId": ""}, "NEW"},
		{"an algo order named by a client algo ID like a wrapper algo order ID", 0, algoOrderIDPrefix + "0073", map[string]string{"algoId": "", "clientAlgoId": algoOrderIDPrefix + "0073", "orderId": "", "origClientOrderId": ""}, "NEW"},
		{"an algo order named by a client algo ID with a slash", 0, "Desk/A:B", map[string]string{"algoId": "", "clientAlgoId": "Desk/A:B", "orderId": "", "origClientOrderId": ""}, "NEW"},
		{"a cancelled algo order named by its algo ID", 3100001, "", map[string]string{"algoId": "3100001", "clientAlgoId": "", "orderId": "", "origClientOrderId": ""}, "CANCELED"},
		{"an expired algo order named by its algo ID", 3100001, "", map[string]string{"algoId": "3100001", "clientAlgoId": "", "orderId": "", "origClientOrderId": ""}, "EXPIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			algoOrder := coinMarginedAlgoOrder()
			algoOrder.ClientAlgoID = cmp.Or(tc.clientAlgoID, algoOrder.ClientAlgoID)
			algoOrder.AlgoStatus = tc.algoStatus
			reply := strings.NewReplacer(`"clientAlgoId":"gct-cm-stop"`, `"clientAlgoId":"`+algoOrder.ClientAlgoID+`"`, `"algoStatus":"NEW"`, `"algoStatus":"`+tc.algoStatus+`"`).Replace(coinMarginedAlgoOrderReply)
			ex, sent := newCancelStepsExchange(t, []cancelStep{{http.MethodGet, "/dapi/v1/algoOrder", tc.params, reply}})
			queried, err := ex.CoinMarginedFuturesQueryAlgoOrder(t.Context(), tc.algoID, tc.clientAlgoID)
			require.NoErrorf(t, err, "CoinMarginedFuturesQueryAlgoOrder must not error for %s", tc.name)
			assert.Equalf(t, &USDTMarginedFuturesAlgoOrderResponse{USDTMarginedFuturesAlgoOrderBase: algoOrder}, queried, "CoinMarginedFuturesQueryAlgoOrder should decode %s", tc.name)
			assert.Equal(t, 1, sent(), "CoinMarginedFuturesQueryAlgoOrder should send one request")
		})
	}
	for _, tc := range []struct {
		name     string
		reply    string
		refusal  *APIError
		notFound bool
	}{
		{"an algo order refused as not existing", `{"code":-2013,"msg":"Order does not exist."}`, &APIError{Code: -2013, Message: "Order does not exist."}, true},
		{"a lookup refused for its timestamp", `{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`, &APIError{Code: -1021, Message: "Timestamp for this request is outside of the recvWindow."}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newCancelStepsExchange(t, []cancelStep{{http.MethodGet, "/dapi/v1/algoOrder", map[string]string{"algoId": "1", "clientAlgoId": "", "orderId": "", "origClientOrderId": ""}, tc.reply}})
			queried, err := ex.CoinMarginedFuturesQueryAlgoOrder(t.Context(), 1, "")
			var apiErr *APIError
			require.ErrorAsf(t, err, &apiErr, "CoinMarginedFuturesQueryAlgoOrder must return the refusal for %s", tc.name)
			assert.Equalf(t, tc.refusal, apiErr, "CoinMarginedFuturesQueryAlgoOrder should return the refusal as sent for %s", tc.name)
			assert.ErrorIsf(t, err, request.ErrBadStatus, "CoinMarginedFuturesQueryAlgoOrder should return the refusal's HTTP status for %s", tc.name)
			if tc.notFound {
				assert.ErrorIsf(t, err, order.ErrOrderNotFound, "CoinMarginedFuturesQueryAlgoOrder should report the algo order as not found for %s", tc.name)
			} else {
				assert.NotErrorIsf(t, err, order.ErrOrderNotFound, "CoinMarginedFuturesQueryAlgoOrder should not report the algo order as not found for %s", tc.name)
			}
			assert.Nilf(t, queried, "CoinMarginedFuturesQueryAlgoOrder should return no algo order for %s", tc.name)
		})
	}
	t.Run("an algo order of the account's", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the recorded responses hold no algo order of the account's to look up")
		}
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		// liveTestAlgoID is the algo ID of a COIN-M algo order of the account's, other than 1, which the cases for an
		// unknown algo order send. Binance reports only algo orders created within 90 days and, if cancelled or expired
		// without a fill, within three days. TestCancelAllOrders, run with canManipulateRealOrders, cancels open COIN-M
		// algo orders, so choose one created well within three days. Please supply your own for live testing
		liveTestAlgoID := uint64(0)
		if liveTestAlgoID == 0 {
			t.Skip("liveTestAlgoID names no algo order of the account's to look up")
		}
		queried, err := e.CoinMarginedFuturesQueryAlgoOrder(t.Context(), liveTestAlgoID, "")
		require.NoError(t, err, "CoinMarginedFuturesQueryAlgoOrder must not error")
		require.NotNil(t, queried, "CoinMarginedFuturesQueryAlgoOrder must return the algo order")
		assert.Equal(t, liveTestAlgoID, queried.AlgoID, "CoinMarginedFuturesQueryAlgoOrder should return the algo order asked for")
		assert.NotEmpty(t, queried.Symbol, "CoinMarginedFuturesQueryAlgoOrder should return the algo order's symbol")
		assert.NotEmpty(t, queried.AlgoType, "CoinMarginedFuturesQueryAlgoOrder should return the algo order's algo type")
		assert.NotEmpty(t, queried.OrderType, "CoinMarginedFuturesQueryAlgoOrder should return the algo order's order type")
		assert.NotEmpty(t, queried.Side, "CoinMarginedFuturesQueryAlgoOrder should return the algo order's side")
		assert.NotEmpty(t, queried.AlgoStatus, "CoinMarginedFuturesQueryAlgoOrder should return the algo order's status")
		assert.False(t, queried.CreateTime.Time().IsZero(), "CoinMarginedFuturesQueryAlgoOrder should return the algo order's creation time")
	})
	t.Run("an algo order Binance does not know", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("a stand-in case above refuses algo ID 1 as Binance's error code table describes")
		}
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		queried, err := e.CoinMarginedFuturesQueryAlgoOrder(t.Context(), 1, "")
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "CoinMarginedFuturesQueryAlgoOrder must return Binance's refusal")
		// Binance's COIN-M error code table gives -2013 for an order that does not exist, not verified live for algo
		// orders
		assert.Equalf(t, int64(-2013), apiErr.Code, "CoinMarginedFuturesQueryAlgoOrder should be refused for the unknown algo order, not for the request: %s", apiErr)
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "CoinMarginedFuturesQueryAlgoOrder should report the algo order as not found")
		assert.Nil(t, queried, "CoinMarginedFuturesQueryAlgoOrder should return no algo order")
	})
}

func TestFuturesQueryAlgoOrder(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name  string
		limit request.EndpointLimit
	}{
		{"lookup on the IP pool", coinMarginedFuturesDefaultRate},
		{"lookup on the cancel pool", coinMarginedFuturesCancelRate},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			t.Run("no ID", func(t *testing.T) {
				t.Parallel()
				_, err := e.futuresQueryAlgoOrder(t.Context(), 0, "", route.limit)
				require.ErrorIs(t, err, order.ErrOrderIDNotSet, "futuresQueryAlgoOrder must require an algo ID or a client algo ID")
			})
			for _, tc := range []struct {
				name         string
				algoID       uint64
				clientAlgoID string
				params       map[string]string
			}{
				{"an algo order named by both IDs", 3100001, "gct-cm-stop", map[string]string{"algoId": "3100001", "clientAlgoId": "", "orderId": "", "origClientOrderId": ""}},
				{"an algo order named by its algo ID", 3100001, "", map[string]string{"algoId": "3100001", "clientAlgoId": "", "orderId": "", "origClientOrderId": ""}},
				{"an algo order named by its client algo ID", 0, "gct-cm-stop", map[string]string{"algoId": "", "clientAlgoId": "gct-cm-stop", "orderId": "", "origClientOrderId": ""}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					ex, sent := newCancelStepsExchange(t, []cancelStep{{http.MethodGet, "/dapi/v1/algoOrder", tc.params, coinMarginedAlgoOrderReply}})
					limitRequestsTo(t, ex, route.limit)
					queried, err := ex.futuresQueryAlgoOrder(t.Context(), tc.algoID, tc.clientAlgoID, route.limit)
					require.NoErrorf(t, err, "futuresQueryAlgoOrder must not error for %s", tc.name)
					assert.Equalf(t, &USDTMarginedFuturesAlgoOrderResponse{USDTMarginedFuturesAlgoOrderBase: coinMarginedAlgoOrder()}, queried, "futuresQueryAlgoOrder should decode %s", tc.name)
					assert.Equal(t, 1, sent(), "futuresQueryAlgoOrder should send one request")
				})
			}
			for _, tc := range []struct {
				name     string
				reply    string
				refusal  *APIError
				notFound bool
			}{
				{"an algo order refused as not existing", `{"code":-2013,"msg":"Order does not exist."}`, &APIError{Code: -2013, Message: "Order does not exist."}, true},
				{"a lookup refused for its timestamp", `{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`, &APIError{Code: -1021, Message: "Timestamp for this request is outside of the recvWindow."}, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					ex, _ := newCancelStepsExchange(t, []cancelStep{{http.MethodGet, "/dapi/v1/algoOrder", map[string]string{"algoId": "1", "clientAlgoId": "", "orderId": "", "origClientOrderId": ""}, tc.reply}})
					limitRequestsTo(t, ex, route.limit)
					queried, err := ex.futuresQueryAlgoOrder(t.Context(), 1, "", route.limit)
					var apiErr *APIError
					require.ErrorAsf(t, err, &apiErr, "futuresQueryAlgoOrder must return the refusal for %s", tc.name)
					assert.Equalf(t, tc.refusal, apiErr, "futuresQueryAlgoOrder should return the refusal as sent for %s", tc.name)
					assert.ErrorIsf(t, err, request.ErrBadStatus, "futuresQueryAlgoOrder should return the refusal's HTTP status for %s", tc.name)
					if tc.notFound {
						assert.ErrorIsf(t, err, order.ErrOrderNotFound, "futuresQueryAlgoOrder should report the algo order as not found for %s", tc.name)
					} else {
						assert.NotErrorIsf(t, err, order.ErrOrderNotFound, "futuresQueryAlgoOrder should not report the algo order as not found for %s", tc.name)
					}
					assert.Nilf(t, queried, "futuresQueryAlgoOrder should return no algo order for %s", tc.name)
				})
			}
			t.Run("an algo order of the account's", func(t *testing.T) {
				t.Parallel()
				if mockTests {
					t.Skip("the recorded responses hold no algo order of the account's to look up")
				}
				sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
				// liveTestAlgoID is the algo ID of a COIN-M algo order of the account's, other than 1, which the cases for an
				// unknown algo order send. Binance reports only algo orders created within 90 days and, if cancelled or
				// expired without a fill, within three days. Please supply your own for live testing
				liveTestAlgoID := uint64(0)
				if liveTestAlgoID == 0 {
					t.Skip("liveTestAlgoID names no algo order of the account's to look up")
				}
				queried, err := e.futuresQueryAlgoOrder(t.Context(), liveTestAlgoID, "", route.limit)
				require.NoError(t, err, "futuresQueryAlgoOrder must not error")
				require.NotNil(t, queried, "futuresQueryAlgoOrder must return the algo order")
				assert.Equal(t, liveTestAlgoID, queried.AlgoID, "futuresQueryAlgoOrder should return the algo order asked for")
				assert.NotEmpty(t, queried.Symbol, "futuresQueryAlgoOrder should return the algo order's symbol")
				assert.NotEmpty(t, queried.AlgoType, "futuresQueryAlgoOrder should return the algo order's algo type")
				assert.NotEmpty(t, queried.OrderType, "futuresQueryAlgoOrder should return the algo order's order type")
				assert.NotEmpty(t, queried.Side, "futuresQueryAlgoOrder should return the algo order's side")
				assert.NotEmpty(t, queried.AlgoStatus, "futuresQueryAlgoOrder should return the algo order's status")
				assert.False(t, queried.CreateTime.Time().IsZero(), "futuresQueryAlgoOrder should return the algo order's creation time")
			})
			t.Run("an algo order Binance does not know", func(t *testing.T) {
				t.Parallel()
				if mockTests {
					t.Skip("a stand-in case above refuses algo ID 1 as Binance's error code table describes")
				}
				sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
				queried, err := e.futuresQueryAlgoOrder(t.Context(), 1, "", route.limit)
				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, "futuresQueryAlgoOrder must return Binance's refusal")
				// Binance's COIN-M error code table gives -2013 for an order that does not exist, not verified live for algo
				// orders
				assert.Equalf(t, int64(-2013), apiErr.Code, "futuresQueryAlgoOrder should be refused for the unknown algo order, not for the request: %s", apiErr)
				assert.ErrorIs(t, err, order.ErrOrderNotFound, "futuresQueryAlgoOrder should report the algo order as not found")
				assert.Nil(t, queried, "futuresQueryAlgoOrder should return no algo order")
			})
		})
	}
	t.Run("whole query", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name         string
			algoID       uint64
			clientAlgoID string
			exp          url.Values
		}{
			{"an algo order named by both IDs", 3100001, "gct-cm-stop", url.Values{"algoId": {"3100001"}}},
			{"an algo order named by its algo ID", 3100001, "", url.Values{"algoId": {"3100001"}}},
			{"an algo order named by its client algo ID", 0, "gct-cm-stop", url.Values{"clientAlgoId": {"gct-cm-stop"}}},
			{"an algo order named by an algo ID wider than 32 bits", 20072994037, "", url.Values{"algoId": {"20072994037"}}},
			{"an algo order named by a client algo ID with capitals and a slash", 0, "Desk/A:B", url.Values{"clientAlgoId": {"Desk/A:B"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				algoOrder := coinMarginedAlgoOrder()
				algoOrder.AlgoID, algoOrder.ClientAlgoID = cmp.Or(tc.algoID, algoOrder.AlgoID), cmp.Or(tc.clientAlgoID, algoOrder.ClientAlgoID)
				reply := strings.NewReplacer(`"algoId":3100001`, `"algoId":`+strconv.FormatUint(algoOrder.AlgoID, 10), `"clientAlgoId":"gct-cm-stop"`, `"clientAlgoId":"`+algoOrder.ClientAlgoID+`"`).Replace(coinMarginedAlgoOrderReply)
				ex, sent := newExactQueryExchange(t, http.MethodGet, "/dapi/v1/algoOrder", tc.exp, reply)
				queried, err := ex.futuresQueryAlgoOrder(t.Context(), tc.algoID, tc.clientAlgoID, coinMarginedFuturesDefaultRate)
				require.NoErrorf(t, err, "futuresQueryAlgoOrder must not error for %s", tc.name)
				assert.Equalf(t, &USDTMarginedFuturesAlgoOrderResponse{USDTMarginedFuturesAlgoOrderBase: algoOrder}, queried, "futuresQueryAlgoOrder should return %s", tc.name)
				assert.Equal(t, int32(1), sent(), "futuresQueryAlgoOrder should send one request")
			})
		}
	})
}

func TestCoinMarginedFuturesCancelAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesCancelAlgoOrder(t.Context(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CoinMarginedFuturesCancelAlgoOrder must require an algo ID or a client algo ID")

	for _, tc := range []struct {
		name         string
		algoID       uint64
		clientAlgoID string
		params       map[string]string
	}{
		{"an algo order named by both IDs", 3100001, "gct-cm-stop", map[string]string{"algoId": "3100001", "clientAlgoId": "", "orderId": "", "origClientOrderId": ""}},
		{"an algo order named by its algo ID", 3100001, "", map[string]string{"algoId": "3100001", "clientAlgoId": "", "orderId": "", "origClientOrderId": ""}},
		{"an algo order named by its client algo ID", 0, "gct-cm-stop", map[string]string{"algoId": "", "clientAlgoId": "gct-cm-stop", "orderId": "", "origClientOrderId": ""}},
		{"an algo order named by a client algo ID like a wrapper algo order ID", 0, algoOrderIDPrefix + "0073", map[string]string{"algoId": "", "clientAlgoId": algoOrderIDPrefix + "0073", "orderId": "", "origClientOrderId": ""}},
		{"an algo order named by a client algo ID with a slash", 0, "Desk/A:B", map[string]string{"algoId": "", "clientAlgoId": "Desk/A:B", "orderId": "", "origClientOrderId": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clientAlgoID := cmp.Or(tc.clientAlgoID, "gct-cm-stop")
			ex, sent := newCancelStepsExchange(t, []cancelStep{{http.MethodDelete, "/dapi/v1/algoOrder", tc.params, `{"algoId":3100001,"clientAlgoId":"` + clientAlgoID + `","code":"200","msg":"success"}`}})
			cancelled, err := ex.CoinMarginedFuturesCancelAlgoOrder(t.Context(), tc.algoID, tc.clientAlgoID)
			require.NoErrorf(t, err, "CoinMarginedFuturesCancelAlgoOrder must not error for %s", tc.name)
			assert.Equalf(t, &USDTMarginedFuturesCancelAlgoOrderResponse{AlgoID: 3100001, ClientAlgoID: clientAlgoID, Code: 200, Message: "success"}, cancelled, "CoinMarginedFuturesCancelAlgoOrder should decode the cancellation of %s", tc.name)
			assert.Equal(t, 1, sent(), "CoinMarginedFuturesCancelAlgoOrder should send one request")
		})
	}
	for _, tc := range []struct {
		name    string
		reply   string
		refusal *APIError
	}{
		{"an algo order refused as unknown", `{"code":-2011,"msg":"Unknown order sent."}`, &APIError{Code: -2011, Message: "Unknown order sent."}},
		{"an algo order refused as not existing", `{"code":-2013,"msg":"Order does not exist."}`, &APIError{Code: -2013, Message: "Order does not exist."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newCancelStepsExchange(t, []cancelStep{{http.MethodDelete, "/dapi/v1/algoOrder", map[string]string{"algoId": "1", "clientAlgoId": "", "orderId": "", "origClientOrderId": ""}, tc.reply}})
			cancelled, err := ex.CoinMarginedFuturesCancelAlgoOrder(t.Context(), 1, "")
			var apiErr *APIError
			require.ErrorAsf(t, err, &apiErr, "CoinMarginedFuturesCancelAlgoOrder must return the refusal for %s", tc.name)
			assert.Equalf(t, tc.refusal, apiErr, "CoinMarginedFuturesCancelAlgoOrder should return the refusal as sent for %s", tc.name)
			assert.ErrorIsf(t, err, request.ErrBadStatus, "CoinMarginedFuturesCancelAlgoOrder should return the refusal's HTTP status for %s", tc.name)
			assert.Nilf(t, cancelled, "CoinMarginedFuturesCancelAlgoOrder should return no cancellation for %s", tc.name)
		})
	}
	t.Run("an algo order Binance does not know", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the stand-in cases above refuse algo ID 1 as Binance's error code tables describe")
		}
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		cancelled, err := e.CoinMarginedFuturesCancelAlgoOrder(t.Context(), 1, "")
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "CoinMarginedFuturesCancelAlgoOrder must return Binance's refusal")
		// Binance's error code tables give -2011 for a rejected cancellation, which the USDⓈ-M table explains as no open
		// order found ("Unknown order sent"), and -2013 for an order that does not exist; neither is verified live for
		// algo orders
		unknown := apiErr.Code == -2013 || (apiErr.Code == -2011 && strings.HasPrefix(apiErr.Message, "Unknown order"))
		assert.Truef(t, unknown, "CoinMarginedFuturesCancelAlgoOrder should be refused for the unknown algo order, not for the request: %s", apiErr)
		assert.Nil(t, cancelled, "CoinMarginedFuturesCancelAlgoOrder should return no cancellation")
	})
}

func TestCoinMarginedFuturesCancelAllAlgoOpenOrders(t *testing.T) {
	t.Parallel()
	err := e.CoinMarginedFuturesCancelAllAlgoOpenOrders(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesCancelAllAlgoOpenOrders must reject an empty symbol")

	ex, sent := newCancelStepsExchange(t, []cancelStep{
		{http.MethodDelete, "/dapi/v1/algoOpenOrders", map[string]string{"symbol": "BTCUSD_PERP"}, `{"code":200,"msg":"The operation of cancel all open order is done."}`},
	})
	pair := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	require.NoError(t, ex.CoinMarginedFuturesCancelAllAlgoOpenOrders(t.Context(), pair), "CoinMarginedFuturesCancelAllAlgoOpenOrders must not error")
	assert.Equal(t, 1, sent(), "CoinMarginedFuturesCancelAllAlgoOpenOrders should send one request")
}

func TestCoinMarginedFuturesCurrentAllAlgoOpenOrders(t *testing.T) {
	t.Parallel()
	ex, sent := newCancelStepsExchange(t, []cancelStep{
		{http.MethodGet, "/dapi/v1/openAlgoOrders", map[string]string{"symbol": "BTCUSD_PERP", "algoType": "CONDITIONAL"}, "[" + coinMarginedAlgoOrderReply + "]"},
		{http.MethodGet, "/dapi/v1/openAlgoOrders", map[string]string{"symbol": ""}, "[" + coinMarginedAlgoOrderReply + "]"},
	})
	pair := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	open, err := ex.CoinMarginedFuturesCurrentAllAlgoOpenOrders(t.Context(), "CONDITIONAL", pair, 0)
	require.NoError(t, err, "CoinMarginedFuturesCurrentAllAlgoOpenOrders must not error")
	assert.Equal(t, []USDTMarginedFuturesAlgoOrderResponse{{USDTMarginedFuturesAlgoOrderBase: coinMarginedAlgoOrder()}}, open, "CoinMarginedFuturesCurrentAllAlgoOpenOrders should decode the open algo orders")
	_, err = ex.CoinMarginedFuturesCurrentAllAlgoOpenOrders(t.Context(), "", currency.EMPTYPAIR, 0)
	require.NoError(t, err, "CoinMarginedFuturesCurrentAllAlgoOpenOrders must list every symbol's open algo orders")
	assert.Equal(t, 2, sent(), "CoinMarginedFuturesCurrentAllAlgoOpenOrders should send a request for each listing")
}

func TestFuturesCurrentAllAlgoOpenOrders(t *testing.T) {
	t.Parallel()
	t.Run("symbol without a pair format", func(t *testing.T) {
		t.Parallel()
		_, err := new(Exchange).futuresCurrentAllAlgoOpenOrders(t.Context(), "", testCoinMarginedFuturesPair, 0, coinMarginedFuturesOpenAlgoOrdersAllRate)
		require.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "futuresCurrentAllAlgoOpenOrders must return the error formatting the symbol")
	})
	exp := []USDTMarginedFuturesAlgoOrderResponse{{USDTMarginedFuturesAlgoOrderBase: coinMarginedAlgoOrder()}}
	// CoinMarginedFuturesCurrentAllAlgoOpenOrders lists every symbol's open algo orders on the IP pool, and a cancellation
	// of every symbol's orders on the cancel pool, while one symbol's listing always draws the IP pool's single weight
	for _, tc := range []struct {
		name       string
		algoType   AlgoType
		symbol     currency.Pair
		algoID     uint64
		allSymbols request.EndpointLimit
		drawsOn    request.EndpointLimit
		params     map[string]string
	}{
		{"every symbol's", "", currency.EMPTYPAIR, 0, coinMarginedFuturesOpenAlgoOrdersAllRate, coinMarginedFuturesOpenAlgoOrdersAllRate, map[string]string{"algoType": "", "symbol": "", "algoId": "", "orderId": ""}},
		{"every symbol's for a cancellation", "", currency.EMPTYPAIR, 0, coinMarginedFuturesCancelAllListingRate, coinMarginedFuturesCancelAllListingRate, map[string]string{"algoType": "", "symbol": "", "algoId": "", "orderId": ""}},
		{"every symbol's of an algo type", AlgoTypeConditional, currency.EMPTYPAIR, 0, coinMarginedFuturesOpenAlgoOrdersAllRate, coinMarginedFuturesOpenAlgoOrdersAllRate, map[string]string{"algoType": "CONDITIONAL", "symbol": "", "algoId": "", "orderId": ""}},
		{"every symbol's of an algo ID", "", currency.EMPTYPAIR, 3100001, coinMarginedFuturesOpenAlgoOrdersAllRate, coinMarginedFuturesOpenAlgoOrdersAllRate, map[string]string{"algoType": "", "symbol": "", "algoId": "3100001", "orderId": ""}},
		{"a symbol's", "", currency.NewPairWithDelimiter("btcusd", "perp", currency.UnderscoreDelimiter), 0, coinMarginedFuturesOpenAlgoOrdersAllRate, coinMarginedFuturesDefaultRate, map[string]string{"algoType": "", "symbol": "BTCUSD_PERP", "algoId": "", "orderId": ""}},
		{"a symbol's of an algo type and algo ID", AlgoTypeConditional, testCoinMarginedFuturesPair, 3100001, coinMarginedFuturesOpenAlgoOrdersAllRate, coinMarginedFuturesDefaultRate, map[string]string{"algoType": "CONDITIONAL", "symbol": "BTCUSD_PERP", "algoId": "3100001", "orderId": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newCancelStepsExchange(t, []cancelStep{{http.MethodGet, "/dapi/v1/openAlgoOrders", tc.params, "[" + coinMarginedAlgoOrderReply + "]"}})
			limitRequestsTo(t, ex, tc.drawsOn)
			result, err := ex.futuresCurrentAllAlgoOpenOrders(t.Context(), tc.algoType, tc.symbol, tc.algoID, tc.allSymbols)
			require.NoError(t, err, "futuresCurrentAllAlgoOpenOrders must not error")
			assert.Equal(t, exp, result, "futuresCurrentAllAlgoOpenOrders should decode the open algo orders")
			assert.Equal(t, 1, sent(), "futuresCurrentAllAlgoOpenOrders should send one request")
		})
	}
	t.Run("whole query and every order listed", func(t *testing.T) {
		t.Parallel()
		algoOrder := func(algoID uint64, clientAlgoID, symbol string, side Side) USDTMarginedFuturesAlgoOrderResponse {
			o := coinMarginedAlgoOrder()
			o.AlgoID, o.ClientAlgoID, o.Symbol, o.Side = algoID, clientAlgoID, symbol, side
			return USDTMarginedFuturesAlgoOrderResponse{USDTMarginedFuturesAlgoOrderBase: o}
		}
		// Listed with the greater algo ID, client algo ID, symbol and side first, so that sorting the reply into ascending
		// order by any of them changes it
		descending := []USDTMarginedFuturesAlgoOrderResponse{algoOrder(3100002, "gct-cm-stop-2", "BTCUSD_PERP", SideSell), algoOrder(3100001, "gct-cm-stop", "BTCUSD_261225", SideBuy)}
		for _, tc := range []struct {
			name     string
			algoType AlgoType
			symbol   currency.Pair
			algoID   uint64
			exp      url.Values
			listed   []USDTMarginedFuturesAlgoOrderResponse
		}{
			{"every symbol's", "", currency.EMPTYPAIR, 0, url.Values{}, descending},
			{"every symbol's of an algo type", AlgoTypeConditional, currency.EMPTYPAIR, 0, url.Values{"algoType": {"CONDITIONAL"}}, descending},
			{"every symbol's of an algo ID", "", currency.EMPTYPAIR, 3100001, url.Values{"algoId": {"3100001"}}, []USDTMarginedFuturesAlgoOrderResponse{algoOrder(3100001, "gct-cm-stop", "BTCUSD_PERP", SideSell)}},
			{
				"every symbol's of an algo ID wider than 32 bits", "", currency.EMPTYPAIR, 20072994037,
				url.Values{"algoId": {"20072994037"}},
				[]USDTMarginedFuturesAlgoOrderResponse{algoOrder(20072994037, "gct-cm-stop", "BTCUSD_PERP", SideSell)},
			},
			{
				"a symbol's", "", testCoinMarginedFuturesPair, 0,
				url.Values{"symbol": {"BTCUSD_PERP"}},
				[]USDTMarginedFuturesAlgoOrderResponse{algoOrder(3100001, "gct-cm-stop", "BTCUSD_PERP", SideSell), algoOrder(3100002, "gct-cm-stop-2", "BTCUSD_PERP", SideSell)},
			},
			{
				"a delivery contract's", "", currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")), 0,
				url.Values{"symbol": {"BTCUSD_261225"}},
				[]USDTMarginedFuturesAlgoOrderResponse{algoOrder(3100001, "gct-cm-stop", "BTCUSD_261225", SideSell), algoOrder(3100002, "gct-cm-stop-2", "BTCUSD_261225", SideSell)},
			},
			{
				"a symbol's of an algo type and algo ID", AlgoTypeConditional, testCoinMarginedFuturesPair, 3100001,
				url.Values{"algoType": {"CONDITIONAL"}, "symbol": {"BTCUSD_PERP"}, "algoId": {"3100001"}},
				[]USDTMarginedFuturesAlgoOrderResponse{algoOrder(3100001, "gct-cm-stop", "BTCUSD_PERP", SideSell)},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				orders := make([]string, len(tc.listed))
				for i := range tc.listed {
					o := &tc.listed[i]
					orders[i] = strings.NewReplacer(
						`"algoId":3100001`, `"algoId":`+strconv.FormatUint(o.AlgoID, 10), `"clientAlgoId":"gct-cm-stop"`, `"clientAlgoId":"`+o.ClientAlgoID+`"`,
						`"symbol":"BTCUSD_PERP"`, `"symbol":"`+o.Symbol+`"`, `"side":"SELL"`, `"side":"`+string(o.Side)+`"`,
					).Replace(coinMarginedAlgoOrderReply)
				}
				ex, sent := newExactQueryExchange(t, http.MethodGet, "/dapi/v1/openAlgoOrders", tc.exp, "["+strings.Join(orders, ",")+"]")
				result, err := ex.futuresCurrentAllAlgoOpenOrders(t.Context(), tc.algoType, tc.symbol, tc.algoID, coinMarginedFuturesOpenAlgoOrdersAllRate)
				require.NoError(t, err, "futuresCurrentAllAlgoOpenOrders must not error")
				assert.Equal(t, tc.listed, result, "futuresCurrentAllAlgoOpenOrders should return every open algo order in the order listed")
				assert.Equal(t, int32(1), sent(), "futuresCurrentAllAlgoOpenOrders should send one request")
			})
		}
	})
	t.Run("every symbol's when none are open", func(t *testing.T) {
		t.Parallel()
		ex, sent := newCancelStepsExchange(t, []cancelStep{{http.MethodGet, "/dapi/v1/openAlgoOrders", map[string]string{"algoType": "", "symbol": "", "algoId": "", "orderId": ""}, "[]"}})
		result, err := ex.futuresCurrentAllAlgoOpenOrders(t.Context(), "", currency.EMPTYPAIR, 0, coinMarginedFuturesOpenAlgoOrdersAllRate)
		require.NoError(t, err, "futuresCurrentAllAlgoOpenOrders must not error when no algo order is open")
		assert.Empty(t, result, "futuresCurrentAllAlgoOpenOrders should return no algo orders")
		assert.Equal(t, 1, sent(), "futuresCurrentAllAlgoOpenOrders should send one request")
	})
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ensureTradablePairs(t)
		for _, tc := range []struct {
			name       string
			symbol     currency.Pair
			allSymbols request.EndpointLimit
		}{
			{"a symbol's", coinmTradablePair, coinMarginedFuturesOpenAlgoOrdersAllRate},
			{"every symbol's for a cancellation", currency.EMPTYPAIR, coinMarginedFuturesCancelAllListingRate},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				result, err := e.futuresCurrentAllAlgoOpenOrders(t.Context(), "", tc.symbol, 0, tc.allSymbols)
				require.NoError(t, err, "futuresCurrentAllAlgoOpenOrders must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, exp, result, "futuresCurrentAllAlgoOpenOrders should decode every field")
					return
				}
				assert.NotNil(t, result, "futuresCurrentAllAlgoOpenOrders should return the open algo orders")
			})
		}
	})
}

func TestCoinMarginedFuturesQueryAllAlgoOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesQueryAllAlgoOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CoinMarginedFuturesQueryAllAlgoOrders must reject a nil request")
	_, err = e.CoinMarginedFuturesQueryAllAlgoOrders(t.Context(), &USDTMarginedFuturesAllAlgoOrdersRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesQueryAllAlgoOrders must reject an empty symbol")

	ex, sent := newCancelStepsExchange(t, []cancelStep{
		{http.MethodGet, "/dapi/v1/allAlgoOrders", map[string]string{"symbol": "BTCUSD_PERP", "startTime": "1744103854944", "endTime": "1744190254944", "limit": "100"}, "[" + coinMarginedAlgoOrderReply + "]"},
	})
	pair := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	history, err := ex.CoinMarginedFuturesQueryAllAlgoOrders(t.Context(), &USDTMarginedFuturesAllAlgoOrdersRequest{Symbol: pair, StartTime: time.UnixMilli(1744103854944), EndTime: time.UnixMilli(1744190254944), Limit: 100})
	require.NoError(t, err, "CoinMarginedFuturesQueryAllAlgoOrders must not error")
	assert.Equal(t, []USDTMarginedFuturesAlgoOrderResponse{{USDTMarginedFuturesAlgoOrderBase: coinMarginedAlgoOrder()}}, history, "CoinMarginedFuturesQueryAllAlgoOrders should decode the algo orders")
	assert.Equal(t, 1, sent(), "CoinMarginedFuturesQueryAllAlgoOrders should send one request")
}

func TestGetCoinMarginedFuturesAllOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetCoinMarginedFuturesAllOpenOrders(t.Context(), coinmTradablePair, currency.EMPTYCODE)
	require.NoError(t, err, "GetCoinMarginedFuturesAllOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesOrderDetailResponse{
			{
				AveragePrice:            9022.5,
				ClientOrderID:           "abc",
				CumulativeBase:          0.04432225,
				ExecutedQuantity:        4,
				OrderID:                 1917641,
				OriginalQuantity:        10,
				OriginalType:            "TRAILING_STOP_MARKET",
				Price:                   9020.5,
				ReduceOnly:              true,
				Side:                    "BUY",
				PositionSide:            "SHORT",
				Status:                  "PARTIALLY_FILLED",
				StopPrice:               9300,
				ClosePosition:           true,
				Symbol:                  "BTCUSD_PERP",
				Pair:                    "BTCUSD",
				Time:                    types.Time(time.UnixMilli(1579276756075)),
				TimeInForce:             "GTC",
				OrderType:               "TRAILING_STOP_MARKET",
				ActivatePrice:           9020,
				PriceRate:               0.3,
				UpdateTime:              types.Time(time.UnixMilli(1579276756075)),
				WorkingType:             "CONTRACT_PRICE",
				PriceProtect:            true,
				PriceMatch:              "OPPONENT",
				SelfTradePreventionMode: "EXPIRE_MAKER",
			},
			{
				ClientOrderID:           "abe",
				OrderID:                 1917643,
				OriginalQuantity:        10,
				OriginalType:            "LIMIT",
				Price:                   9020.5,
				Side:                    "BUY",
				PositionSide:            "SHORT",
				Status:                  "NEW",
				Symbol:                  "BTCUSD_PERP",
				Pair:                    "BTCUSD",
				Time:                    types.Time(time.UnixMilli(1579276756075)),
				TimeInForce:             "GTX",
				OrderType:               "LIMIT",
				UpdateTime:              types.Time(time.UnixMilli(1579276756075)),
				WorkingType:             "CONTRACT_PRICE",
				PriceMatch:              "NONE",
				SelfTradePreventionMode: "EXPIRE_MAKER",
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesAllOpenOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetCoinMarginedFuturesAllOpenOrders should return orders")
}

func TestGetFuturesAllOpenOrders(t *testing.T) {
	t.Parallel()
	t.Run("symbol without a pair format", func(t *testing.T) {
		t.Parallel()
		_, err := new(Exchange).getFuturesAllOpenOrders(t.Context(), testCoinMarginedFuturesPair, currency.EMPTYCODE, coinMarginedFuturesGetAllOpenOrdersRate)
		require.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "getFuturesAllOpenOrders must return the error formatting the symbol")
	})
	const reply = `[{"avgPrice":"0","clientOrderId":"gct-cm-open","cumBase":"0","executedQty":"0","orderId":1573346962,"origQty":"1","origType":"LIMIT","price":"80000","reduceOnly":false,"side":"BUY","positionSide":"BOTH","status":"NEW","stopPrice":"0","closePosition":false,"symbol":"BTCUSD_PERP","pair":"BTCUSD","time":1744120300000,"timeInForce":"GTC","type":"LIMIT","activatePrice":"0","priceRate":"0","updateTime":1744120300000,"workingType":"CONTRACT_PRICE","priceProtect":false,"priceMatch":"NONE","selfTradePreventionMode":"NONE"}]`
	exp := []CoinMarginedFuturesOrderDetailResponse{
		{
			ClientOrderID:           "gct-cm-open",
			OrderID:                 1573346962,
			OriginalQuantity:        1,
			OriginalType:            "LIMIT",
			Price:                   80000,
			Side:                    "BUY",
			PositionSide:            "BOTH",
			Status:                  "NEW",
			Symbol:                  "BTCUSD_PERP",
			Pair:                    "BTCUSD",
			Time:                    types.Time(time.UnixMilli(1744120300000)),
			TimeInForce:             "GTC",
			OrderType:               "LIMIT",
			UpdateTime:              types.Time(time.UnixMilli(1744120300000)),
			WorkingType:             "CONTRACT_PRICE",
			PriceMatch:              "NONE",
			SelfTradePreventionMode: "NONE",
		},
	}
	// GetCoinMarginedFuturesAllOpenOrders lists every symbol's open orders on the IP pool, and a cancellation of every
	// symbol's orders on the cancel pool, while one symbol's listing always draws the IP pool's single weight
	for _, tc := range []struct {
		name       string
		symbol     currency.Pair
		pair       currency.Code
		allSymbols request.EndpointLimit
		drawsOn    request.EndpointLimit
		params     map[string]string
	}{
		{"every symbol's", currency.EMPTYPAIR, currency.EMPTYCODE, coinMarginedFuturesGetAllOpenOrdersRate, coinMarginedFuturesGetAllOpenOrdersRate, map[string]string{"symbol": "", "pair": ""}},
		{"every symbol's for a cancellation", currency.EMPTYPAIR, currency.EMPTYCODE, coinMarginedFuturesCancelAllListingRate, coinMarginedFuturesCancelAllListingRate, map[string]string{"symbol": "", "pair": ""}},
		{"a pair's", currency.EMPTYPAIR, currency.NewCode("btcusd"), coinMarginedFuturesGetAllOpenOrdersRate, coinMarginedFuturesGetAllOpenOrdersRate, map[string]string{"symbol": "", "pair": "BTCUSD"}},
		{"a symbol's", currency.NewPairWithDelimiter("btcusd", "perp", currency.UnderscoreDelimiter), currency.EMPTYCODE, coinMarginedFuturesGetAllOpenOrdersRate, coinMarginedFuturesDefaultRate, map[string]string{"symbol": "BTCUSD_PERP", "pair": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newCancelStepsExchange(t, []cancelStep{{http.MethodGet, "/dapi/v1/openOrders", tc.params, reply}})
			limitRequestsTo(t, ex, tc.drawsOn)
			result, err := ex.getFuturesAllOpenOrders(t.Context(), tc.symbol, tc.pair, tc.allSymbols)
			require.NoError(t, err, "getFuturesAllOpenOrders must not error")
			assert.Equal(t, exp, result, "getFuturesAllOpenOrders should decode the open orders")
			assert.Equal(t, 1, sent(), "getFuturesAllOpenOrders should send one request")
		})
	}
	t.Run("whole query and every order listed", func(t *testing.T) {
		t.Parallel()
		openOrder := func(orderID uint64, clientOrderID, symbol string, side Side) CoinMarginedFuturesOrderDetailResponse {
			o := exp[0]
			o.OrderID, o.ClientOrderID, o.Symbol, o.Side = orderID, clientOrderID, symbol, side
			return o
		}
		// Listed with the greater order ID, client order ID, symbol and side first, so that sorting the reply into ascending
		// order by any of them changes it
		descending := []CoinMarginedFuturesOrderDetailResponse{openOrder(1573346963, "gct-cm-open-2", "BTCUSD_PERP", SideSell), openOrder(1573346962, "gct-cm-open", "BTCUSD_261225", SideBuy)}
		for _, tc := range []struct {
			name   string
			symbol currency.Pair
			pair   currency.Code
			exp    url.Values
			listed []CoinMarginedFuturesOrderDetailResponse
		}{
			{"every symbol's", currency.EMPTYPAIR, currency.EMPTYCODE, url.Values{}, descending},
			{"a pair's", currency.EMPTYPAIR, currency.NewCode("btcusd"), url.Values{"pair": {"BTCUSD"}}, descending},
			{
				"a symbol's", testCoinMarginedFuturesPair, currency.EMPTYCODE,
				url.Values{"symbol": {"BTCUSD_PERP"}},
				[]CoinMarginedFuturesOrderDetailResponse{openOrder(1573346962, "gct-cm-open", "BTCUSD_PERP", SideBuy), openOrder(1573346963, "gct-cm-open-2", "BTCUSD_PERP", SideBuy)},
			},
			{
				"a delivery contract's", currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")), currency.EMPTYCODE,
				url.Values{"symbol": {"BTCUSD_261225"}},
				[]CoinMarginedFuturesOrderDetailResponse{openOrder(1573346962, "gct-cm-open", "BTCUSD_261225", SideBuy), openOrder(1573346963, "gct-cm-open-2", "BTCUSD_261225", SideBuy)},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				orders := make([]string, len(tc.listed))
				for i := range tc.listed {
					o := &tc.listed[i]
					orders[i] = strings.NewReplacer(
						`"orderId":1573346962`, `"orderId":`+strconv.FormatUint(o.OrderID, 10), `"clientOrderId":"gct-cm-open"`, `"clientOrderId":"`+o.ClientOrderID+`"`,
						`"symbol":"BTCUSD_PERP"`, `"symbol":"`+o.Symbol+`"`, `"side":"BUY"`, `"side":"`+string(o.Side)+`"`,
					).Replace(strings.Trim(reply, "[]"))
				}
				ex, sent := newExactQueryExchange(t, http.MethodGet, "/dapi/v1/openOrders", tc.exp, "["+strings.Join(orders, ",")+"]")
				result, err := ex.getFuturesAllOpenOrders(t.Context(), tc.symbol, tc.pair, coinMarginedFuturesGetAllOpenOrdersRate)
				require.NoError(t, err, "getFuturesAllOpenOrders must not error")
				assert.Equal(t, tc.listed, result, "getFuturesAllOpenOrders should return every open order in the order listed")
				assert.Equal(t, int32(1), sent(), "getFuturesAllOpenOrders should send one request")
			})
		}
	})
	t.Run("every symbol's when none are open", func(t *testing.T) {
		t.Parallel()
		ex, sent := newCancelStepsExchange(t, []cancelStep{{http.MethodGet, "/dapi/v1/openOrders", map[string]string{"symbol": "", "pair": ""}, "[]"}})
		result, err := ex.getFuturesAllOpenOrders(t.Context(), currency.EMPTYPAIR, currency.EMPTYCODE, coinMarginedFuturesGetAllOpenOrdersRate)
		require.NoError(t, err, "getFuturesAllOpenOrders must not error when no order is open")
		assert.Empty(t, result, "getFuturesAllOpenOrders should return no orders")
		assert.Equal(t, 1, sent(), "getFuturesAllOpenOrders should send one request")
	})
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		for _, tc := range []struct {
			name       string
			allSymbols request.EndpointLimit
		}{
			{"every symbol's", coinMarginedFuturesGetAllOpenOrdersRate},
			{"every symbol's for a cancellation", coinMarginedFuturesCancelAllListingRate},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				result, err := e.getFuturesAllOpenOrders(t.Context(), currency.EMPTYPAIR, currency.EMPTYCODE, tc.allSymbols)
				require.NoError(t, err, "getFuturesAllOpenOrders must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, exp, result, "getFuturesAllOpenOrders should decode every field")
					return
				}
				assert.NotNil(t, result, "getFuturesAllOpenOrders should return the open orders")
			})
		}
	})
}

func TestGetCoinMarginedFuturesOrderModifyHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetCoinMarginedFuturesOrderModifyHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCoinMarginedFuturesOrderModifyHistory must reject a nil request")
	_, err = e.GetCoinMarginedFuturesOrderModifyHistory(t.Context(), &CoinMarginedFuturesOrderModifyHistoryRequest{OrderID: 20072994037})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCoinMarginedFuturesOrderModifyHistory must reject an empty symbol")
	ensureTradablePairs(t)
	_, err = e.GetCoinMarginedFuturesOrderModifyHistory(t.Context(), &CoinMarginedFuturesOrderModifyHistoryRequest{Symbol: coinmTradablePair})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetCoinMarginedFuturesOrderModifyHistory must reject a missing order ID")
	startTime, endTime := getTime()
	_, err = e.GetCoinMarginedFuturesOrderModifyHistory(t.Context(), &CoinMarginedFuturesOrderModifyHistoryRequest{Symbol: coinmTradablePair, OrderID: 20072994037, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCoinMarginedFuturesOrderModifyHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCoinMarginedFuturesOrderModifyHistory(t.Context(), &CoinMarginedFuturesOrderModifyHistoryRequest{Symbol: coinmTradablePair, OrderID: 20072994037, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetCoinMarginedFuturesOrderModifyHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []FuturesOrderAmendmentResponse{
			{
				AmendmentID:   5363,
				Symbol:        "BTCUSD_PERP",
				Pair:          "BTCUSD",
				OrderID:       20072994037,
				ClientOrderID: "LJ9R4QZDihCaS8UAOOLpgW",
				Time:          types.Time(time.UnixMilli(1629184560899)),
				Amendment: OrderAmendment{
					Price:            AmendmentChange{Before: 30004, After: 30003.2},
					OriginalQuantity: AmendmentChange{Before: 1, After: 2},
					Count:            3,
					ModifyID:         123,
				},
			},
		}
		assert.Equal(t, exp, result, "GetCoinMarginedFuturesOrderModifyHistory should decode every field")
	}
}

func TestCoinMarginedFuturesMarginChangeHistory(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesMarginChangeHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CoinMarginedFuturesMarginChangeHistory must reject a nil request")
	_, err = e.CoinMarginedFuturesMarginChangeHistory(t.Context(), &CoinMarginedFuturesPositionMarginHistoryRequest{Type: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesMarginChangeHistory must reject an empty symbol")

	ensureTradablePairs(t)
	startTime, endTime := getTime()
	_, err = e.CoinMarginedFuturesMarginChangeHistory(t.Context(), &CoinMarginedFuturesPositionMarginHistoryRequest{Symbol: coinmTradablePair, Type: 1, StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "CoinMarginedFuturesMarginChangeHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.CoinMarginedFuturesMarginChangeHistory(t.Context(), &CoinMarginedFuturesPositionMarginHistoryRequest{Symbol: coinmTradablePair, Type: 1, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "CoinMarginedFuturesMarginChangeHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []GetPositionMarginChangeHistoryResponse{
			{
				Amount:       23.36332311,
				Asset:        currency.BTC,
				Symbol:       "BTCUSD_PERP",
				Time:         types.Time(time.Unix(1744120800, 0)),
				Type:         1,
				PositionSide: "BOTH",
			},
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesMarginChangeHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesMarginChangeHistory should return margin changes")
}

func TestCoinMarginedFuturesModifyIsolatedPositionMargin(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesModifyIsolatedPositionMargin(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CoinMarginedFuturesModifyIsolatedPositionMargin must reject a nil request")
	_, err = e.CoinMarginedFuturesModifyIsolatedPositionMargin(t.Context(), &CoinMarginedFuturesModifyIsolatedPositionMarginRequest{Amount: 100, Type: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesModifyIsolatedPositionMargin must reject an empty symbol")

	ensureTradablePairs(t)
	_, err = e.CoinMarginedFuturesModifyIsolatedPositionMargin(t.Context(), &CoinMarginedFuturesModifyIsolatedPositionMarginRequest{Symbol: coinmTradablePair, Type: 1})
	require.ErrorIs(t, err, order.ErrAmountIsInvalid, "CoinMarginedFuturesModifyIsolatedPositionMargin must reject an empty amount")
	_, err = e.CoinMarginedFuturesModifyIsolatedPositionMargin(t.Context(), &CoinMarginedFuturesModifyIsolatedPositionMarginRequest{Symbol: coinmTradablePair, Amount: 100})
	require.ErrorIs(t, err, errMarginChangeTypeInvalid, "CoinMarginedFuturesModifyIsolatedPositionMargin must reject an empty change type")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CoinMarginedFuturesModifyIsolatedPositionMargin(t.Context(), &CoinMarginedFuturesModifyIsolatedPositionMarginRequest{Symbol: coinmTradablePair, PositionSide: "BOTH", Amount: 100, Type: 1})
	require.NoError(t, err, "CoinMarginedFuturesModifyIsolatedPositionMargin must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesMarginUpdatedResponse{
			Amount:  100,
			Code:    200,
			Message: "Successfully modify position margin.",
			Type:    1,
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesModifyIsolatedPositionMargin should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesModifyIsolatedPositionMargin should return the result")
}

func TestCoinMarginedFuturesPositionsAutoDeleveragingEstimate(t *testing.T) {
	t.Parallel()
	testRequestFields(t, exactRequest{"signed GET dapi.test/dapi/v1/adlQuantile?symbol=BTCUSD_PERP", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.CoinMarginedFuturesPositionsAutoDeleveragingEstimate(ctx, testCoinMarginedFuturesPair)
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.CoinMarginedFuturesPositionsAutoDeleveragingEstimate(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "CoinMarginedFuturesPositionsAutoDeleveragingEstimate must not error")
	if mockTests && !e.HTTPRecording {
		exp := []AutoDeleveragingEstimateResponse{
			{
				Symbol: "BTCUSD_PERP",
				AutoDeleveragingQuantile: CoinMarginedFuturesAutoDeleveragingQuantile{
					Long:  2,
					Short: 2,
					Hedge: 2,
				},
			},
			{
				Symbol: "ETHUSD_PERP",
				AutoDeleveragingQuantile: CoinMarginedFuturesAutoDeleveragingQuantile{
					Both: 1,
				},
			},
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesPositionsAutoDeleveragingEstimate should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesPositionsAutoDeleveragingEstimate should return quantiles")
}

func TestCoinMarginedFuturesPositionsInfo(t *testing.T) {
	t.Parallel()
	testRequestFields(t, exactRequest{"signed GET dapi.test/dapi/v1/positionRisk?marginAsset=BTC&pair=BTCUSD", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.CoinMarginedFuturesPositionsInfo(ctx, currency.BTC, currency.NewCode("btcusd"))
	})
	t.Run("own request weight", func(t *testing.T) {
		t.Parallel()
		ex, sent := newCancelStepsExchange(t, []cancelStep{{http.MethodGet, "/dapi/v1/positionRisk", map[string]string{"pair": "BTCUSD"}, "[]"}})
		limitRequestsTo(t, ex, coinMarginedFuturesPositionRiskRate)
		_, err := ex.CoinMarginedFuturesPositionsInfo(t.Context(), currency.EMPTYCODE, currency.NewCode("btcusd"))
		require.NoError(t, err, "CoinMarginedFuturesPositionsInfo must not error")
		assert.Equal(t, 1, sent(), "CoinMarginedFuturesPositionsInfo should send one request")
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.CoinMarginedFuturesPositionsInfo(t.Context(), currency.BTC, currency.EMPTYCODE)
	require.NoError(t, err, "CoinMarginedFuturesPositionsInfo must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CoinMarginedFuturesPositionInformationResponse{
			{
				Symbol:           "BTCUSD_PERP",
				PositionAmount:   3,
				EntryPrice:       85642.5,
				BreakEvenPrice:   85676.8,
				MarkPrice:        86068.2,
				UnrealisedProfit: -0.00000081,
				LiquidationPrice: 74502.8,
				Leverage:         8,
				MaxQuantity:      500,
				MarginType:       "isolated",
				IsolatedMargin:   0.00004449,
				IsAutoAddMargin:  true,
				PositionSide:     "BOTH",
				UpdateTime:       types.Time(time.Unix(1744120800, 0)),
				NotionalValue:    0.00348561,
				IsolatedWallet:   0.0000453,
			},
			{
				Symbol:       "BTCUSD_261225",
				MarkPrice:    87060.31088175,
				Leverage:     20,
				MaxQuantity:  250,
				MarginType:   "cross",
				PositionSide: "BOTH",
			},
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesPositionsInfo should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesPositionsInfo should return positions")
}

func TestCoinMarginedFuturesOpenOrderData(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesOpenOrderData(t.Context(), currency.EMPTYPAIR, 1917641, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CoinMarginedFuturesOpenOrderData must reject an empty symbol")

	ensureTradablePairs(t)
	_, err = e.CoinMarginedFuturesOpenOrderData(t.Context(), coinmTradablePair, 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CoinMarginedFuturesOpenOrderData must require an order ID or a client order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.CoinMarginedFuturesOpenOrderData(t.Context(), coinmTradablePair, 1917641, "")
	require.NoError(t, err, "CoinMarginedFuturesOpenOrderData must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CoinMarginedFuturesOrderDetailResponse{
			AveragePrice:            9022.5,
			ClientOrderID:           "abc",
			CumulativeBase:          0.04432225,
			ExecutedQuantity:        4,
			OrderID:                 1917641,
			OriginalQuantity:        10,
			OriginalType:            "TRAILING_STOP_MARKET",
			Price:                   9020.5,
			ReduceOnly:              true,
			Side:                    "BUY",
			PositionSide:            "SHORT",
			Status:                  "PARTIALLY_FILLED",
			StopPrice:               9300,
			ClosePosition:           true,
			Symbol:                  "BTCUSD_PERP",
			Pair:                    "BTCUSD",
			Time:                    types.Time(time.UnixMilli(1579276756075)),
			TimeInForce:             "GTC",
			OrderType:               "TRAILING_STOP_MARKET",
			ActivatePrice:           9020,
			PriceRate:               0.3,
			UpdateTime:              types.Time(time.UnixMilli(1579276756075)),
			WorkingType:             "CONTRACT_PRICE",
			PriceProtect:            true,
			PriceMatch:              "OPPONENT",
			SelfTradePreventionMode: "EXPIRE_MAKER",
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesOpenOrderData should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesOpenOrderData should return the order")
}

func TestCoinMarginedFuturesForceOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesForceOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CoinMarginedFuturesForceOrders must reject a nil request")

	startTime, endTime := getTime()
	_, err = e.CoinMarginedFuturesForceOrders(t.Context(), &CoinMarginedFuturesForceOrdersRequest{AutoCloseType: "ADL", StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "CoinMarginedFuturesForceOrders must reject a start time after the end time")

	testRequestFields(t, exactRequest{"signed GET dapi.test/dapi/v1/forceOrders?autoCloseType=ADL&limit=5&symbol=BTCUSD_PERP", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.CoinMarginedFuturesForceOrders(ctx, &CoinMarginedFuturesForceOrdersRequest{Symbol: testCoinMarginedFuturesPair, AutoCloseType: "ADL", Limit: 5})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.CoinMarginedFuturesForceOrders(t.Context(), &CoinMarginedFuturesForceOrdersRequest{AutoCloseType: "ADL", StartTime: startTime, EndTime: endTime})
	require.NoError(t, err, "CoinMarginedFuturesForceOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []ForcedOrdersResponse{
			{
				OrderID:          165123080,
				Symbol:           "BTCUSD_PERP",
				Pair:             "BTCUSD",
				Status:           "FILLED",
				ClientOrderID:    "adl_autoclose",
				Price:            11326.9,
				AveragePrice:     11326.9,
				OriginalQuantity: 1,
				ExecutedQuantity: 1,
				CumulativeBase:   0.00882854,
				CumulativeQuote:  100,
				TimeInForce:      "IOC",
				OrderType:        "LIMIT",
				ReduceOnly:       true,
				ClosePosition:    true,
				Side:             "SELL",
				PositionSide:     "BOTH",
				StopPrice:        11300,
				WorkingType:      "CONTRACT_PRICE",
				PriceProtect:     true,
				OriginalType:     "LIMIT",
				Time:             types.Time(time.UnixMilli(1596542005019)),
				UpdateTime:       types.Time(time.UnixMilli(1596542005050)),
				GoodTillDate:     types.Time(time.UnixMilli(1596542005099)),
			},
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesForceOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "CoinMarginedFuturesForceOrders should return orders")
}

func TestCoinMarginedFuturesQuarterlyContractSettlementPrice(t *testing.T) {
	t.Parallel()
	_, err := e.CoinMarginedFuturesQuarterlyContractSettlementPrice(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "CoinMarginedFuturesQuarterlyContractSettlementPrice must reject an empty pair")

	result, err := e.CoinMarginedFuturesQuarterlyContractSettlementPrice(t.Context(), currency.NewCode("BTCUSD"))
	require.NoError(t, err, "CoinMarginedFuturesQuarterlyContractSettlementPrice must not error")
	if mockTests && !e.HTTPRecording {
		exp := []SettlementPriceResponse{
			{
				DeliveryTime:  types.Time(time.Unix(1782432000, 0)),
				DeliveryPrice: 60510.3,
			},
			{
				DeliveryTime:  types.Time(time.Unix(1774569600, 0)),
				DeliveryPrice: 68597.7,
			},
		}
		assert.Equal(t, exp, result, "CoinMarginedFuturesQuarterlyContractSettlementPrice should decode every field")
		return
	}
	assert.NotEmpty(t, result, "CoinMarginedFuturesQuarterlyContractSettlementPrice should return settlement prices")
}

func TestKeepaliveCoinMarginedFuturesUserDataStream(t *testing.T) {
	t.Parallel()
	if e.HTTPRecording {
		t.Skip("recording would write the account's listen key into the fixtures")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if !mockTests {
		// Keeps the close tests from invalidating the listen key between its start and keepalive
		liveListenKeys.RLock()
		defer liveListenKeys.RUnlock()
		_, err := e.StartCoinMarginedFuturesUserDataStream(t.Context())
		require.NoError(t, err, "StartCoinMarginedFuturesUserDataStream must not error")
	}
	result, err := e.KeepaliveCoinMarginedFuturesUserDataStream(t.Context())
	require.NoError(t, err, "KeepaliveCoinMarginedFuturesUserDataStream must not error")
	if mockTests {
		exp := &FuturesListenKeyResponse{ListenKey: "pqia91ma19a5s61cv6a81va65sdf19v8a65a1a5s61cv6a81va65sdf19v8a65a1"}
		assert.Equal(t, exp, result, "KeepaliveCoinMarginedFuturesUserDataStream should decode every field")
		return
	}
	assert.NotEmpty(t, result.ListenKey, "KeepaliveCoinMarginedFuturesUserDataStream should return the listen key")
}

func TestStartCoinMarginedFuturesUserDataStream(t *testing.T) {
	t.Parallel()
	if e.HTTPRecording {
		t.Skip("recording would write the account's listen key into the fixtures")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.StartCoinMarginedFuturesUserDataStream(t.Context())
	require.NoError(t, err, "StartCoinMarginedFuturesUserDataStream must not error")
	if mockTests {
		exp := &FuturesListenKeyResponse{ListenKey: "pqia91ma19a5s61cv6a81va65sdf19v8a65a1a5s61cv6a81va65sdf19v8a65a1"}
		assert.Equal(t, exp, result, "StartCoinMarginedFuturesUserDataStream should decode every field")
		return
	}
	assert.NotEmpty(t, result.ListenKey, "StartCoinMarginedFuturesUserDataStream should return a listen key")
}

func TestCloseCoinMarginedFuturesUserDataStream(t *testing.T) {
	t.Parallel()
	// Closing invalidates the listen key every client of the account shares
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests {
		liveListenKeys.Lock()
		defer liveListenKeys.Unlock()
	}
	assert.NoError(t, e.CloseCoinMarginedFuturesUserDataStream(t.Context()), "CloseCoinMarginedFuturesUserDataStream should not error")
}
