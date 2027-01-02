package binance

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetAccountFundingFlow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		payload string
		symbol  string
	}{
		{name: "symbol returned", payload: `[{"symbol":"BTC-250425-90000-C"}]`, symbol: "BTC-250425-90000-C"},
		{name: "symbol omitted for account transfer", payload: `[{"type":"TRANSFER"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var response []OptionsAccountFundingResponse
			require.NoError(t, json.Unmarshal([]byte(tc.payload), &response), "funding flow response must decode")
			require.Len(t, response, 1, "funding flow response must contain one record")
			assert.Equal(t, tc.symbol, response[0].Symbol, "funding flow should retain its symbol or expose an empty symbol when omitted")
		})
	}
	_, err := e.GetAccountFundingFlow(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAccountFundingFlow must reject a nil request")
	_, err = e.GetAccountFundingFlow(t.Context(), &OptionsAccountFundingFlowRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetAccountFundingFlow must reject an empty currency")

	startTime, endTime := getTime()
	_, err = e.GetAccountFundingFlow(t.Context(), &OptionsAccountFundingFlowRequest{Currency: currency.USDT, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAccountFundingFlow must reject a start time after the end time")

	testRequestFields(t, exactRequest{"signed GET eapi.test/eapi/v1/bill?currency=USDT&limit=100&recordId=1234", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetAccountFundingFlow(ctx, &OptionsAccountFundingFlowRequest{Currency: currency.USDT, RecordID: 1234, Limit: 100})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAccountFundingFlow(t.Context(), &OptionsAccountFundingFlowRequest{Currency: currency.USDT, StartTime: startTime, EndTime: endTime})
	require.NoError(t, err, "GetAccountFundingFlow must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OptionsAccountFundingResponse{
			{
				ID:         1125899906842624000,
				Symbol:     "BTC-200730-9000-C",
				Asset:      currency.USDT,
				Amount:     -0.552,
				Type:       "FEE",
				CreateDate: types.Time(time.Unix(1744120800, 0)),
			},
			{
				ID:         1125899906842624001,
				Asset:      currency.USDT,
				Amount:     1000,
				Type:       "TRANSFER",
				CreateDate: types.Time(time.Unix(1744124400, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetAccountFundingFlow should decode every field")
		return
	}
	assert.NotNil(t, result, "GetAccountFundingFlow should return funding flows")
}

func TestGetOptionMarginAccountInformation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetOptionMarginAccountInformation(t.Context())
	require.NoError(t, err, "GetOptionMarginAccountInformation must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsMarginAccountInformationResponse{
			Asset: []OptionsMarginAccountAsset{
				{
					Asset:             currency.USDT,
					MarginBalance:     10099.448,
					Equity:            10094.44662,
					Available:         8725.92524,
					InitialMargin:     1084.52138,
					MaintenanceMargin: 151.00138,
					UnrealisedPNL:     -5.00138,
					AdjustedEquity:    34.13282285,
				},
			},
			Greek: []OptionsGreek{
				{
					Underlying: "BTCUSDT",
					Delta:      -0.05,
					Gamma:      -0.002,
					Theta:      -0.05,
					Vega:       -0.002,
				},
			},
			Time:         types.Time(time.UnixMilli(1762843368098)),
			CanTrade:     true,
			CanDeposit:   true,
			CanWithdraw:  true,
			ReduceOnly:   true,
			TradeGroupID: -1,
		}
		assert.Equal(t, exp, result, "GetOptionMarginAccountInformation should decode every field")
		return
	}
	assert.NotNil(t, result, "GetOptionMarginAccountInformation should return account information")
}

func TestGetDownloadIDForOptionTransactionHistory(t *testing.T) {
	t.Parallel()
	startTime, endTime := getTime()
	_, err := e.GetDownloadIDForOptionTransactionHistory(t.Context(), endTime, startTime)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetDownloadIDForOptionTransactionHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetDownloadIDForOptionTransactionHistory(t.Context(), startTime, endTime)
	require.NoError(t, err, "GetDownloadIDForOptionTransactionHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsTransactionHistoryDownloadIDResponse{
			AverageDownloadTimeOfLast30Days: types.DurationMilliseconds(7241837 * time.Millisecond),
			DownloadID:                      "546975389218332672",
		}
		assert.Equal(t, exp, result, "GetDownloadIDForOptionTransactionHistory should decode every field")
		return
	}
	assert.NotEmpty(t, result.DownloadID, "GetDownloadIDForOptionTransactionHistory should return a download ID")
}

func TestGetOptionTransactionHistoryDownloadLinkByID(t *testing.T) {
	t.Parallel()
	_, err := e.GetOptionTransactionHistoryDownloadLinkByID(t.Context(), "")
	require.ErrorIs(t, err, errDownloadIDRequired, "GetOptionTransactionHistoryDownloadLinkByID must reject an empty download ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetOptionTransactionHistoryDownloadLinkByID(t.Context(), "545923594199212032")
	require.NoError(t, err, "GetOptionTransactionHistoryDownloadLinkByID must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsTransactionHistoryDownloadLinkResponse{
			DownloadID:          "545923594199212032",
			Status:              "completed",
			URL:                 "https://example.com/545923594199212032.zip",
			Notified:            true,
			ExpirationTimestamp: 1645009771000,
			IsExpired:           true,
		}
		assert.Equal(t, exp, result, "GetOptionTransactionHistoryDownloadLinkByID should decode every field")
		return
	}
	assert.NotNil(t, result, "GetOptionTransactionHistoryDownloadLinkByID should return the download link")
}

func TestCheckEOptionsServerTime(t *testing.T) {
	t.Parallel()
	result, err := e.CheckEOptionsServerTime(t.Context())
	require.NoError(t, err, "CheckEOptionsServerTime must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsServerTimeResponse{
			ServerTime: types.Time(time.UnixMilli(1791285187287)),
		}
		assert.Equal(t, exp, result, "CheckEOptionsServerTime should decode every field")
		return
	}
	assert.NotZero(t, result.ServerTime, "CheckEOptionsServerTime should return the server time")
}

func TestGetOptionsExchangeInformation(t *testing.T) {
	t.Parallel()
	result, err := e.GetOptionsExchangeInformation(t.Context())
	require.NoError(t, err, "GetOptionsExchangeInformation must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsExchangeInformationResponse{
			Timezone:   "UTC",
			ServerTime: types.Time(time.UnixMilli(1791282968917)),
			OptionContracts: []OptionsContract{
				{
					BaseAsset:   currency.NewCode("XAG"),
					QuoteAsset:  currency.USDT,
					Underlying:  "XAGUSDT",
					SettleAsset: currency.USDT,
				},
				{
					BaseAsset:   currency.BTC,
					QuoteAsset:  currency.USDT,
					Underlying:  "BTCUSDT",
					SettleAsset: currency.USDT,
					NakedSell:   true,
				},
			},
			OptionAssets: []OptionsAsset{
				{
					Name: currency.USDT,
				},
			},
			OptionSymbols: []OptionsSymbolDetail{
				{
					ExpiryDate: types.Time(time.Unix(1775808000, 0)),
					Filters: []OptionsSymbolFilter{
						{
							FilterType: "PRICE_FILTER",
							MinPrice:   965,
							MaxPrice:   8675,
							TickSize:   5,
						},
						{
							FilterType:  "LOT_SIZE",
							MinQuantity: 0.01,
							MaxQuantity: 200,
							StepSize:    0.01,
						},
					},
					Symbol:               "BTC-260410-72000-P",
					Side:                 "PUT",
					StrikePrice:          72000,
					Underlying:           "BTCUSDT",
					Unit:                 1,
					LiquidationFeeRate:   0.0019,
					MinQuantity:          0.01,
					MaxQuantity:          200,
					InitialMargin:        0.15,
					MaintenanceMargin:    0.075,
					MinInitialMargin:     0.1,
					MinMaintenanceMargin: 0.05,
					PriceScale:           3,
					QuantityScale:        2,
					QuoteAsset:           currency.USDT,
					ContractType:         "CRYPTO_OPTIONS",
					UnderlyingType:       "CRYPTO",
					Status:               "TRADING",
				},
				{
					ExpiryDate: types.Time(time.Unix(1798185600, 0)),
					Filters: []OptionsSymbolFilter{
						{
							FilterType: "PRICE_FILTER",
							MinPrice:   1375,
							MaxPrice:   12360,
							TickSize:   5,
						},
						{
							FilterType:  "LOT_SIZE",
							MinQuantity: 0.01,
							MaxQuantity: 200,
							StepSize:    0.01,
						},
					},
					Symbol:               "BTC-261225-85000-C",
					Side:                 "CALL",
					StrikePrice:          85000,
					Underlying:           "BTCUSDT",
					Unit:                 1,
					LiquidationFeeRate:   0.0019,
					MinQuantity:          0.01,
					MaxQuantity:          200,
					InitialMargin:        0.15,
					MaintenanceMargin:    0.075,
					MinInitialMargin:     0.1,
					MinMaintenanceMargin: 0.05,
					PriceScale:           3,
					QuantityScale:        2,
					QuoteAsset:           currency.USDT,
					ContractType:         "CRYPTO_OPTIONS",
					UnderlyingType:       "CRYPTO",
					NakedSell:            true,
					Status:               "TRADING",
				},
			},
			RateLimits: []RateLimitInfoResponse{
				{
					RateLimitType:  "REQUEST_WEIGHT",
					Interval:       "MINUTE",
					IntervalNumber: 1,
					Limit:          400,
				},
				{
					RateLimitType:  "ORDERS",
					Interval:       "MINUTE",
					IntervalNumber: 1,
					Limit:          100,
				},
				{
					RateLimitType:  "ORDERS",
					Interval:       "SECOND",
					IntervalNumber: 10,
					Limit:          30,
				},
			},
		}
		assert.Equal(t, exp, result, "GetOptionsExchangeInformation should decode every field")
		return
	}
	assert.NotEmpty(t, result.OptionSymbols, "GetOptionsExchangeInformation should return option symbols")
}

func TestGetEOptionsHistoricalExerciseRecords(t *testing.T) {
	t.Parallel()
	_, err := e.GetEOptionsHistoricalExerciseRecords(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetEOptionsHistoricalExerciseRecords must reject a nil request")

	startTime, endTime := getTime()
	_, err = e.GetEOptionsHistoricalExerciseRecords(t.Context(), &OptionsExerciseHistoryRequest{Underlying: "BTCUSDT", StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetEOptionsHistoricalExerciseRecords must reject a start time after the end time")

	result, err := e.GetEOptionsHistoricalExerciseRecords(t.Context(), &OptionsExerciseHistoryRequest{Underlying: "BTCUSDT", StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetEOptionsHistoricalExerciseRecords must not error")
	if mockTests && !e.HTTPRecording {
		exp := []ExerciseHistoryItemResponse{
			{
				Symbol:          "BTC-261006-90000-C",
				StrikePrice:     90000,
				RealStrikePrice: 85507.724,
				ExpiryDate:      types.Time(time.Unix(1791273600, 0)),
				StrikeResult:    "EXTRINSIC_VALUE_EXPIRED",
			},
			{
				Symbol:          "BTC-261006-90000-P",
				StrikePrice:     90000,
				RealStrikePrice: 85507.724,
				ExpiryDate:      types.Time(time.Unix(1791273600, 0)),
				StrikeResult:    "REALISTIC_VALUE_STRICKEN",
			},
		}
		assert.Equal(t, exp, result, "GetEOptionsHistoricalExerciseRecords should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetEOptionsHistoricalExerciseRecords should return exercise records")
}

func TestGetOptionsIndexPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetOptionsIndexPrice(t.Context(), "")
	require.ErrorIs(t, err, errUnderlyingIsRequired, "GetOptionsIndexPrice must reject an empty underlying")

	result, err := e.GetOptionsIndexPrice(t.Context(), "BTCUSDT")
	require.NoError(t, err, "GetOptionsIndexPrice must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsIndexPriceResponse{
			Time:       types.Time(time.Unix(1791285189, 0)),
			IndexPrice: 86162.79847826,
		}
		assert.Equal(t, exp, result, "GetOptionsIndexPrice should decode every field")
		return
	}
	assert.Positive(t, result.IndexPrice.Float64(), "GetOptionsIndexPrice should return the index price")
}

func TestGetEOptionsCandlesticks(t *testing.T) {
	t.Parallel()
	_, err := e.GetEOptionsCandlesticks(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetEOptionsCandlesticks must reject a nil request")
	_, err = e.GetEOptionsCandlesticks(t.Context(), &OptionsKlineRequest{Interval: kline.OneDay})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetEOptionsCandlesticks must reject an empty symbol")

	ensureTradablePairs(t)
	_, err = e.GetEOptionsCandlesticks(t.Context(), &OptionsKlineRequest{Symbol: optionsTradablePair})
	require.ErrorIs(t, err, kline.ErrInvalidInterval, "GetEOptionsCandlesticks must reject an empty interval")

	startTime, endTime := getTime()
	_, err = e.GetEOptionsCandlesticks(t.Context(), &OptionsKlineRequest{Symbol: optionsTradablePair, Interval: kline.OneDay, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetEOptionsCandlesticks must reject a start time after the end time")

	result, err := e.GetEOptionsCandlesticks(t.Context(), &OptionsKlineRequest{Symbol: optionsTradablePair, Interval: kline.OneDay, StartTime: startTime, EndTime: endTime, Limit: 1000})
	require.NoError(t, err, "GetEOptionsCandlesticks must not error")
	if mockTests && !e.HTTPRecording {
		exp := []EOptionsCandlestickResponse{
			{
				OpenTime:                 types.Time(time.Unix(1791072000, 0)),
				Open:                     380,
				High:                     940,
				Low:                      380,
				Close:                    885,
				Volume:                   8.27,
				CloseTime:                types.Time(time.UnixMilli(1791158399999)),
				QuoteAssetVolume:         5683.05,
				NumberOfTrades:           31,
				TakerBuyBaseAssetVolume:  6.05,
				TakerBuyQuoteAssetVolume: 3822.5,
			},
			{
				OpenTime:                 types.Time(time.Unix(1791158400, 0)),
				Open:                     810,
				High:                     980,
				Low:                      190,
				Close:                    305,
				Volume:                   43.19,
				CloseTime:                types.Time(time.UnixMilli(1791244799999)),
				QuoteAssetVolume:         18514.35,
				NumberOfTrades:           137,
				TakerBuyBaseAssetVolume:  22.49,
				TakerBuyQuoteAssetVolume: 10575.2,
			},
		}
		assert.Equal(t, exp, result, "GetEOptionsCandlesticks should decode every field")
		return
	}
	assert.NotNil(t, result, "GetEOptionsCandlesticks should return klines")
}

func TestEOptionsCandlestickResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		data string
		exp  EOptionsCandlestickResponse
	}{
		{
			name: "an array",
			data: `[1791158400000,"810.000","980.000","190.000","305.000","43.19",1791244799999,"18514.35000",137,"22.49","10575.20000","0"]`,
			exp: EOptionsCandlestickResponse{
				OpenTime:                 types.Time(time.UnixMilli(1791158400000)),
				Open:                     810,
				High:                     980,
				Low:                      190,
				Close:                    305,
				Volume:                   43.19,
				CloseTime:                types.Time(time.UnixMilli(1791244799999)),
				QuoteAssetVolume:         18514.35,
				NumberOfTrades:           137,
				TakerBuyBaseAssetVolume:  22.49,
				TakerBuyQuoteAssetVolume: 10575.2,
			},
		},
		{
			name: "a recorded kline without trades",
			data: `[1791127800000,"6225.000","6225.000","6225.000","6225.000","0.00",1791128099999,"0.00000",0,"0.00","0.00000","0"]`,
			exp: EOptionsCandlestickResponse{
				OpenTime:  types.Time(time.UnixMilli(1791127800000)),
				Open:      6225,
				High:      6225,
				Low:       6225,
				Close:     6225,
				CloseTime: types.Time(time.UnixMilli(1791128099999)),
			},
		},
		{
			name: "fractional prices to the option price scale",
			data: `[1791158400000,"810.123","980.456","190.789","305.012","43.19",1791244799999,"18514.35000",137,"22.49","10575.20000","0"]`,
			exp: EOptionsCandlestickResponse{
				OpenTime:                 types.Time(time.UnixMilli(1791158400000)),
				Open:                     810.123,
				High:                     980.456,
				Low:                      190.789,
				Close:                    305.012,
				Volume:                   43.19,
				CloseTime:                types.Time(time.UnixMilli(1791244799999)),
				QuoteAssetVolume:         18514.35,
				NumberOfTrades:           137,
				TakerBuyBaseAssetVolume:  22.49,
				TakerBuyQuoteAssetVolume: 10575.2,
			},
		},
		{
			name: "a quote volume to five decimals",
			data: `[1791158400000,"810.000","980.000","190.000","305.000","43.19",1791244799999,"18514.35001",137,"22.49","10575.20000","0"]`,
			exp: EOptionsCandlestickResponse{
				OpenTime:                 types.Time(time.UnixMilli(1791158400000)),
				Open:                     810,
				High:                     980,
				Low:                      190,
				Close:                    305,
				Volume:                   43.19,
				CloseTime:                types.Time(time.UnixMilli(1791244799999)),
				QuoteAssetVolume:         18514.35001,
				NumberOfTrades:           137,
				TakerBuyBaseAssetVolume:  22.49,
				TakerBuyQuoteAssetVolume: 10575.2,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var c EOptionsCandlestickResponse
			require.NoError(t, c.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.exp, c, "UnmarshalJSON should decode every element")
		})
	}
	for _, tc := range []struct {
		name string
		data string
	}{
		{"an object", `{"open":"810.000"}`},
		{"a malformed trade count", `[1791158400000,"810.000","980.000","190.000","305.000","43.19",1791244799999,"18514.35000","many"]`},
		{"a malformed trade count in a complete kline", `[1791158400000,"810.000","980.000","190.000","305.000","43.19",1791244799999,"18514.35000","many","22.49","10575.20000","0"]`},
		{"a fractional trade count in a complete kline", `[1791158400000,"810.000","980.000","190.000","305.000","43.19",1791244799999,"18514.35000",137.5,"22.49","10575.20000","0"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var c EOptionsCandlestickResponse
			assert.Errorf(t, c.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON should error on %s", tc.name)
		})
	}
	t.Run("a non-finite open price", func(t *testing.T) {
		t.Parallel()
		var c EOptionsCandlestickResponse
		assert.ErrorIs(t, c.UnmarshalJSON([]byte(`[1791158400000,"NaN","980.000","190.000","305.000","43.19",1791244799999,"18514.35000",137,"22.49","10575.20000","0"]`)), types.ErrNonFiniteNumber, "UnmarshalJSON should return the open price's error")
	})
}

func TestGetEOptionsOpenInterests(t *testing.T) {
	t.Parallel()
	_, err := e.GetEOptionsOpenInterests(t.Context(), currency.EMPTYCODE, time.Now())
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetEOptionsOpenInterests must reject an empty underlying asset")
	_, err = e.GetEOptionsOpenInterests(t.Context(), currency.BTC, time.Time{})
	require.ErrorIs(t, err, errExpirationTimeRequired, "GetEOptionsOpenInterests must reject an empty expiration")

	ensureTradablePairs(t)
	// Option symbols carry their expiry as YYMMDD, so a listed option names an expiry Binance holds open interest for
	expiration, err := time.Parse("060102", optionsTradablePair.Quote.String()[:6])
	require.NoError(t, err, "the option expiry must parse")
	result, err := e.GetEOptionsOpenInterests(t.Context(), optionsTradablePair.Base, expiration)
	require.NoError(t, err, "GetEOptionsOpenInterests must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OptionsOpenInterestResponse{
			{
				Symbol:             "BTC-260410-87000-C",
				SumOpenInterest:    134.21,
				SumOpenInterestUSD: 11563950.497106813,
				Timestamp:          types.Time(time.Unix(1791285180, 0)),
			},
			{
				Symbol:             "BTC-260410-82000-C",
				SumOpenInterest:    0.01,
				SumOpenInterestUSD: 861.6310630435,
				Timestamp:          types.Time(time.Unix(1791285180, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetEOptionsOpenInterests should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetEOptionsOpenInterests should return open interest")
}

func TestGetOptionMarkPrice(t *testing.T) {
	t.Parallel()
	ensureTradablePairs(t)
	for _, tc := range []struct {
		name   string
		symbol currency.Pair
		exp    []OptionMarkPriceResponse
	}{
		{"every symbol", currency.EMPTYPAIR, []OptionMarkPriceResponse{
			{
				Symbol:           "BTC-261225-85000-C",
				MarkPrice:        6935.765,
				BidIV:            0.36595106,
				AskIV:            0.36914587,
				MarkIV:           0.366,
				Delta:            0.59185483,
				Theta:            -36.01368586,
				Gamma:            0.00002621,
				Vega:             156.51072692,
				HighPriceLimit:   12480,
				LowPriceLimit:    1390,
				RiskFreeInterest: 0.0527,
			},
			{
				Symbol:           "BTC-261225-85000-P",
				MarkPrice:        4798.435,
				BidIV:            0.36961377,
				AskIV:            0.37025273,
				MarkIV:           0.366,
				Delta:            -0.40814517,
				Theta:            -36.24735514,
				Gamma:            0.00002604,
				Vega:             156.51072692,
				HighPriceLimit:   8635,
				LowPriceLimit:    960,
				RiskFreeInterest: 0.0527,
			},
		}},
		{"symbol", optionsTradablePair, []OptionMarkPriceResponse{
			{
				Symbol:           "BTC-260410-72000-P",
				MarkPrice:        4798.435,
				BidIV:            0.36961377,
				AskIV:            0.37025273,
				MarkIV:           0.366,
				Delta:            -0.40814517,
				Theta:            -36.24735514,
				Gamma:            0.00002604,
				Vega:             156.51072692,
				HighPriceLimit:   8635,
				LowPriceLimit:    960,
				RiskFreeInterest: 0.0527,
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetOptionMarkPrice(t.Context(), tc.symbol)
			require.NoError(t, err, "GetOptionMarkPrice must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetOptionMarkPrice should decode every field")
				return
			}
			assert.NotEmpty(t, result, "GetOptionMarkPrice should return mark prices")
		})
	}
}

func TestGetEOptionsOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.GetEOptionsOrderbook(t.Context(), currency.EMPTYPAIR, 10)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetEOptionsOrderbook must reject an empty symbol")

	ensureTradablePairs(t)
	result, err := e.GetEOptionsOrderbook(t.Context(), optionsTradablePair, 10)
	require.NoError(t, err, "GetEOptionsOrderbook must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsOrderBookResponse{
			Bids: []orderbook.Level{
				{
					Amount: 7.78,
					Price:  295,
				},
				{
					Amount: 49.9,
					Price:  290,
				},
				{
					Amount: 12.59,
					Price:  285,
				},
			},
			Asks: []orderbook.Level{
				{
					Amount: 18.98,
					Price:  300,
				},
				{
					Amount: 17.29,
					Price:  305,
				},
				{
					Amount: 46.92,
					Price:  310,
				},
			},
			TransactionTime: types.Time(time.UnixMilli(1791285203088)),
			LastUpdateID:    42791009448,
		}
		assert.Equal(t, exp, result, "GetEOptionsOrderbook should decode every field")
		return
	}
	assert.NotNil(t, result, "GetEOptionsOrderbook should return the order book")
}

func TestGetEOptionsRecentTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetEOptionsRecentTrades(t.Context(), currency.EMPTYPAIR, 10)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetEOptionsRecentTrades must reject an empty symbol")

	ensureTradablePairs(t)
	result, err := e.GetEOptionsRecentTrades(t.Context(), optionsTradablePair, 10)
	require.NoError(t, err, "GetEOptionsRecentTrades must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OptionsTradeResponse{
			{
				ID:            2332864780648238564,
				TradeID:       466,
				Symbol:        "BTC-260410-72000-P",
				Price:         275,
				Quantity:      1,
				QuoteQuantity: 275,
				Side:          1,
				Time:          types.Time(time.UnixMilli(1791283421518)),
			},
			{
				ID:            2323857542484164932,
				TradeID:       469,
				Symbol:        "BTC-260410-72000-P",
				Price:         285,
				Quantity:      0.8,
				QuoteQuantity: 228,
				Side:          -1,
				Time:          types.Time(time.UnixMilli(1791283521651)),
			},
		}
		assert.Equal(t, exp, result, "GetEOptionsRecentTrades should decode every field")
		return
	}
	assert.NotNil(t, result, "GetEOptionsRecentTrades should return trades")
}

func TestGetEOptions24HourTickerPriceChangeStatistics(t *testing.T) {
	t.Parallel()
	ensureTradablePairs(t)
	for _, tc := range []struct {
		name   string
		symbol currency.Pair
		exp    []EOptionTickerResponse
	}{
		{"every symbol", currency.EMPTYPAIR, []EOptionTickerResponse{
			{
				Symbol:             "BTC-261225-85000-C",
				PriceChange:        255,
				PriceChangePercent: 0.041,
				LastPrice:          6480,
				LastQuantity:       0.02,
				Open:               6225,
				High:               6480,
				Low:                6225,
				VolumeInContracts:  0.02,
				AmountInQuoteAsset: 129.6,
				BidPrice:           6935,
				AskPrice:           6985,
				OpenTime:           types.Time(time.Unix(1791017220, 0)),
				CloseTime:          types.Time(time.UnixMilli(1791128468463)),
				FirstTradeID:       214,
				TradeCount:         1,
				StrikePrice:        85000,
				ExercisePrice:      86162.79847826,
			},
			{
				Symbol:             "BTC-261225-85000-P",
				PriceChange:        345,
				PriceChangePercent: 0.071,
				LastPrice:          5210,
				LastQuantity:       0.01,
				Open:               4865,
				High:               6730,
				Low:                4865,
				VolumeInContracts:  0.02,
				AmountInQuoteAsset: 101,
				BidPrice:           4855,
				AskPrice:           4865,
				OpenTime:           types.Time(time.Unix(1790949720, 0)),
				CloseTime:          types.Time(time.UnixMilli(1791177609822)),
				FirstTradeID:       70,
				TradeCount:         2,
				StrikePrice:        85000,
				ExercisePrice:      86162.79847826,
			},
		}},
		{"symbol", optionsTradablePair, []EOptionTickerResponse{
			{
				Symbol:             "BTC-260410-72000-P",
				PriceChange:        345,
				PriceChangePercent: 0.071,
				LastPrice:          5210,
				LastQuantity:       0.01,
				Open:               4865,
				High:               6730,
				Low:                4865,
				VolumeInContracts:  0.02,
				AmountInQuoteAsset: 101,
				BidPrice:           4855,
				AskPrice:           4865,
				OpenTime:           types.Time(time.Unix(1790949720, 0)),
				CloseTime:          types.Time(time.UnixMilli(1791177609822)),
				FirstTradeID:       70,
				TradeCount:         2,
				StrikePrice:        72000,
				ExercisePrice:      86162.79847826,
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetEOptions24HourTickerPriceChangeStatistics(t.Context(), tc.symbol)
			require.NoError(t, err, "GetEOptions24HourTickerPriceChangeStatistics must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetEOptions24HourTickerPriceChangeStatistics should decode every field")
				return
			}
			assert.NotEmpty(t, result, "GetEOptions24HourTickerPriceChangeStatistics should return tickers")
		})
	}
}

func TestSendOptionsAutoCancelAllOpenOrdersHeartbeat(t *testing.T) {
	t.Parallel()
	_, err := e.SendOptionsAutoCancelAllOpenOrdersHeartbeat(t.Context(), nil)
	require.ErrorIs(t, err, errUnderlyingIsRequired, "SendOptionsAutoCancelAllOpenOrdersHeartbeat must reject an empty underlying list")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.SendOptionsAutoCancelAllOpenOrdersHeartbeat(t.Context(), []string{"BTCUSDT", "ETHUSDT"})
	require.NoError(t, err, "SendOptionsAutoCancelAllOpenOrdersHeartbeat must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsAutoCancelAllOpenOrdersHeartbeatResponse{
			Underlyings: []string{
				"BTCUSDT",
				"ETHUSDT",
			},
		}
		assert.Equal(t, exp, result, "SendOptionsAutoCancelAllOpenOrdersHeartbeat should decode every field")
		return
	}
	assert.NotNil(t, result, "SendOptionsAutoCancelAllOpenOrdersHeartbeat should return the reset underlyings")
}

func TestGetAutoCancelAllOpenOrdersConfig(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAutoCancelAllOpenOrdersConfig(t.Context(), "BTCUSDT")
	require.NoError(t, err, "GetAutoCancelAllOpenOrdersConfig must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsAutoCancelAllOpenOrdersConfigResponse{
			Underlying:    "BTCUSDT",
			CountdownTime: types.DurationMilliseconds(100 * time.Second),
		}
		assert.Equal(t, exp, result, "GetAutoCancelAllOpenOrdersConfig should decode every field")
		return
	}
	assert.NotNil(t, result, "GetAutoCancelAllOpenOrdersConfig should return the config")
}

func TestSetOptionsAutoCancelAllOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.SetOptionsAutoCancelAllOpenOrders(t.Context(), "", 30*time.Second)
	require.ErrorIs(t, err, errUnderlyingIsRequired, "SetOptionsAutoCancelAllOpenOrders must reject an empty underlying")
	t.Run("a countdown that would be sent as 0", func(t *testing.T) {
		t.Parallel()
		ctx, ex := newVenueStepsExchange(t, false)
		_, err := ex.SetOptionsAutoCancelAllOpenOrders(ctx, "BTCUSDT", 30000)
		assert.ErrorIs(t, err, errDurationTooShort, "SetOptionsAutoCancelAllOpenOrders should refuse the countdown")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.SetOptionsAutoCancelAllOpenOrders(t.Context(), "BTCUSDT", 30*time.Second)
	require.NoError(t, err, "SetOptionsAutoCancelAllOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsAutoCancelAllOpenOrdersConfigResponse{
			Underlying:    "BTCUSDT",
			CountdownTime: types.DurationMilliseconds(30 * time.Second),
		}
		assert.Equal(t, exp, result, "SetOptionsAutoCancelAllOpenOrders should decode every field")
	} else {
		assert.NotNil(t, result, "SetOptionsAutoCancelAllOpenOrders should return the config")
	}

	// A zero countdown turns the auto-cancel off, so it must be sent rather than rejected
	result, err = e.SetOptionsAutoCancelAllOpenOrders(t.Context(), "BTCUSDT", 0)
	require.NoError(t, err, "SetOptionsAutoCancelAllOpenOrders must not error turning the countdown off")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, &OptionsAutoCancelAllOpenOrdersConfigResponse{Underlying: "BTCUSDT"}, result, "SetOptionsAutoCancelAllOpenOrders should return a zero countdown")
	}
}

func TestGetOptionsMarketMakerProtection(t *testing.T) {
	t.Parallel()
	_, err := e.GetOptionsMarketMakerProtection(t.Context(), "")
	require.ErrorIs(t, err, errUnderlyingIsRequired, "GetOptionsMarketMakerProtection must reject an empty underlying")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetOptionsMarketMakerProtection(t.Context(), "BTCUSDT")
	require.NoError(t, err, "GetOptionsMarketMakerProtection must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsMarketMakerProtectionResponse{
			UnderlyingID:    2,
			Underlying:      "BTCUSDT",
			WindowTime:      types.DurationMilliseconds(3 * time.Second),
			FrozenTime:      types.DurationMilliseconds(5 * time.Minute),
			QuantityLimit:   2,
			DeltaLimit:      2.3,
			LastTriggerTime: types.Time(time.Unix(1744120800, 0)),
		}
		assert.Equal(t, exp, result, "GetOptionsMarketMakerProtection should decode every field")
		return
	}
	assert.NotNil(t, result, "GetOptionsMarketMakerProtection should return the config")
}

func TestResetOptionsMarketMakerProtection(t *testing.T) {
	t.Parallel()
	_, err := e.ResetOptionsMarketMakerProtection(t.Context(), "")
	require.ErrorIs(t, err, errUnderlyingIsRequired, "ResetOptionsMarketMakerProtection must reject an empty underlying")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.ResetOptionsMarketMakerProtection(t.Context(), "BTCUSDT")
	require.NoError(t, err, "ResetOptionsMarketMakerProtection must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsMarketMakerProtectionResponse{
			UnderlyingID:    2,
			Underlying:      "BTCUSDT",
			WindowTime:      types.DurationMilliseconds(3 * time.Second),
			FrozenTime:      types.DurationMilliseconds(5 * time.Minute),
			QuantityLimit:   2,
			DeltaLimit:      2.3,
			LastTriggerTime: types.Time(time.Unix(1744120800, 0)),
		}
		assert.Equal(t, exp, result, "ResetOptionsMarketMakerProtection should decode every field")
		return
	}
	assert.NotNil(t, result, "ResetOptionsMarketMakerProtection should return the config")
}

func TestSetOptionsMarketMakerProtectionConfig(t *testing.T) {
	t.Parallel()
	_, err := e.SetOptionsMarketMakerProtectionConfig(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SetOptionsMarketMakerProtectionConfig must reject a nil request")
	_, err = e.SetOptionsMarketMakerProtectionConfig(t.Context(), &OptionsMarketMakerProtectionConfigRequest{WindowTime: 3 * time.Second, FrozenTime: 5 * time.Minute, QuantityLimit: 1.5, DeltaLimit: 1.5})
	require.ErrorIs(t, err, errUnderlyingIsRequired, "SetOptionsMarketMakerProtectionConfig must reject an empty underlying")
	_, err = e.SetOptionsMarketMakerProtectionConfig(t.Context(), &OptionsMarketMakerProtectionConfigRequest{Underlying: "BTCUSDT", WindowTime: 3 * time.Second, FrozenTime: 5 * time.Minute, DeltaLimit: 1.5})
	require.ErrorIs(t, err, errQuantityLimitRequired, "SetOptionsMarketMakerProtectionConfig must reject an empty quantity limit")
	_, err = e.SetOptionsMarketMakerProtectionConfig(t.Context(), &OptionsMarketMakerProtectionConfigRequest{Underlying: "BTCUSDT", WindowTime: 3 * time.Second, FrozenTime: 5 * time.Minute, QuantityLimit: 1.5})
	require.ErrorIs(t, err, errDeltaLimitRequired, "SetOptionsMarketMakerProtectionConfig must reject an empty delta limit")
	for name, req := range map[string]OptionsMarketMakerProtectionConfigRequest{
		"window time": {WindowTime: 3000, FrozenTime: 5 * time.Minute},
		"frozen time": {WindowTime: 3 * time.Second, FrozenTime: 300000},
	} {
		t.Run("a "+name+" that would be sent as 0", func(t *testing.T) {
			t.Parallel()
			ctx, ex := newVenueStepsExchange(t, false)
			req.Underlying, req.QuantityLimit, req.DeltaLimit = "BTCUSDT", 1.5, 1.5
			_, err := ex.SetOptionsMarketMakerProtectionConfig(ctx, &req)
			assert.ErrorIsf(t, err, errDurationTooShort, "SetOptionsMarketMakerProtectionConfig should refuse the %s", name)
		})
	}

	testRequestFields(t, exactRequest{"signed POST eapi.test/eapi/v1/mmpSet?deltaLimit=2.5&frozenTimeInMilliseconds=300000&qtyLimit=1.5&underlying=BTCUSDT&windowTimeInMilliseconds=3000", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.SetOptionsMarketMakerProtectionConfig(ctx, &OptionsMarketMakerProtectionConfigRequest{Underlying: "BTCUSDT", WindowTime: 3 * time.Second, FrozenTime: 5 * time.Minute, QuantityLimit: 1.5, DeltaLimit: 2.5})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.SetOptionsMarketMakerProtectionConfig(t.Context(), &OptionsMarketMakerProtectionConfigRequest{
		Underlying:    "BTCUSDT",
		WindowTime:    3 * time.Second,
		FrozenTime:    5 * time.Minute,
		QuantityLimit: 1.5,
		DeltaLimit:    1.5,
	})
	require.NoError(t, err, "SetOptionsMarketMakerProtectionConfig must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsMarketMakerProtectionResponse{
			UnderlyingID:    2,
			Underlying:      "BTCUSDT",
			WindowTime:      types.DurationMilliseconds(3 * time.Second),
			FrozenTime:      types.DurationMilliseconds(5 * time.Minute),
			QuantityLimit:   1.5,
			DeltaLimit:      1.5,
			LastTriggerTime: types.Time(time.Unix(1744120800, 0)),
		}
		assert.Equal(t, exp, result, "SetOptionsMarketMakerProtectionConfig should decode every field")
		return
	}
	assert.NotNil(t, result, "SetOptionsMarketMakerProtectionConfig should return the config")
}

func TestGetEOptionsAccountTradeList(t *testing.T) {
	t.Parallel()
	_, err := e.GetEOptionsAccountTradeList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetEOptionsAccountTradeList must reject a nil request")
	_, err = e.GetEOptionsAccountTradeList(t.Context(), &OptionsAccountTradeListRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetEOptionsAccountTradeList must reject an empty symbol")

	ensureTradablePairs(t)
	startTime, endTime := getTime()
	_, err = e.GetEOptionsAccountTradeList(t.Context(), &OptionsAccountTradeListRequest{Symbol: optionsTradablePair, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetEOptionsAccountTradeList must reject a start time after the end time")

	testRequestFields(t, exactRequest{"signed GET eapi.test/eapi/v1/userTrades?fromId=1234&limit=5&symbol=BTC-261030-85000-C", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetEOptionsAccountTradeList(ctx, &OptionsAccountTradeListRequest{Symbol: testOptionsPair, FromID: 1234, Limit: 5})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetEOptionsAccountTradeList(t.Context(), &OptionsAccountTradeListRequest{Symbol: optionsTradablePair, StartTime: startTime, EndTime: endTime})
	require.NoError(t, err, "GetEOptionsAccountTradeList must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OptionsAccountTradeItemResponse{
			{
				ID:             4611875134427365000,
				TradeID:        239,
				OrderID:        4611875134427365377,
				Symbol:         "BTC-260410-72000-P",
				Price:          1300,
				Quantity:       0.01,
				Fee:            -0.00624,
				RealisedProfit: 1.25,
				Side:           "SELL",
				Type:           "LIMIT",
				Liquidity:      "MAKER",
				Time:           types.Time(time.Unix(1744120800, 0)),
				PriceScale:     3,
				QuantityScale:  2,
				OptionSide:     "PUT",
				QuoteAsset:     currency.USDT,
			},
		}
		assert.Equal(t, exp, result, "GetEOptionsAccountTradeList should decode every field")
		return
	}
	assert.NotNil(t, result, "GetEOptionsAccountTradeList should return trades")
}

func TestCancelAllOptionsOrdersByUnderlying(t *testing.T) {
	t.Parallel()
	err := e.CancelAllOptionsOrdersByUnderlying(t.Context(), "")
	require.ErrorIs(t, err, errUnderlyingIsRequired, "CancelAllOptionsOrdersByUnderlying must reject an empty underlying")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	assert.NoError(t, e.CancelAllOptionsOrdersByUnderlying(t.Context(), "BTCUSDT"), "CancelAllOptionsOrdersByUnderlying should not error")
}

func TestCancelAllOptionOrdersOnSpecificSymbol(t *testing.T) {
	t.Parallel()
	err := e.CancelAllOptionOrdersOnSpecificSymbol(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelAllOptionOrdersOnSpecificSymbol must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	assert.NoError(t, e.CancelAllOptionOrdersOnSpecificSymbol(t.Context(), optionsTradablePair), "CancelAllOptionOrdersOnSpecificSymbol should not error")
}

func TestOptionsOrderParams(t *testing.T) {
	t.Parallel()
	_, err := e.optionsOrderParams(nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "optionsOrderParams must reject a nil request")
	_, err = e.optionsOrderParams(&OptionsOrderRequest{Side: "SELL", OrderType: "LIMIT", Quantity: 1, Price: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "optionsOrderParams must reject an empty symbol")
	symbol := currency.Pair{Base: currency.BTC, Quote: currency.NewCode("260410-72000-P"), Delimiter: currency.DashDelimiter}
	_, err = e.optionsOrderParams(&OptionsOrderRequest{Symbol: symbol, OrderType: "LIMIT", Quantity: 1, Price: 1})
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "optionsOrderParams must reject an empty side")
	_, err = e.optionsOrderParams(&OptionsOrderRequest{Symbol: symbol, Side: "SELL", Quantity: 1, Price: 1})
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "optionsOrderParams must reject an empty order type")
	_, err = e.optionsOrderParams(&OptionsOrderRequest{Symbol: symbol, Side: "SELL", OrderType: "LIMIT", Price: 1})
	require.ErrorIs(t, err, order.ErrAmountIsInvalid, "optionsOrderParams must reject an empty quantity")
	_, err = e.optionsOrderParams(&OptionsOrderRequest{Symbol: symbol, Side: "SELL", OrderType: "LIMIT", Quantity: 1})
	require.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder, "optionsOrderParams must reject a limit order without a price")

	params, err := e.optionsOrderParams(&OptionsOrderRequest{
		Symbol:                  symbol,
		Side:                    "SELL",
		OrderType:               "LIMIT",
		Quantity:                1000000,
		Price:                   0.00001,
		TimeInForce:             "GTX",
		ReduceOnly:              true,
		PostOnly:                true,
		NewOrderResponseType:    "RESULT",
		ClientOrderID:           "the-client-order-id",
		IsMarketMakerProtection: true,
		SelfTradePreventionMode: "EXPIRE_BOTH",
	})
	require.NoError(t, err, "optionsOrderParams must not error")
	exp := url.Values{
		"symbol":                  {"BTC-260410-72000-P"},
		"side":                    {"SELL"},
		"type":                    {"LIMIT"},
		"quantity":                {"1000000"},
		"price":                   {"0.00001"},
		"timeInForce":             {"GTX"},
		"reduceOnly":              {"true"},
		"postOnly":                {"true"},
		"newOrderRespType":        {"RESULT"},
		"clientOrderId":           {"the-client-order-id"},
		"isMmp":                   {"true"},
		"selfTradePreventionMode": {"EXPIRE_BOTH"},
	}
	assert.Equal(t, exp, params, "optionsOrderParams should send every parameter in plain decimal notation")
}

func TestPlaceBatchEOptionsOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PlaceBatchEOptionsOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrEmptyParams, "PlaceBatchEOptionsOrder must reject an empty batch")
	_, err = e.PlaceBatchEOptionsOrder(t.Context(), []OptionsOrderRequest{{Side: "SELL", OrderType: "LIMIT", Quantity: 1, Price: 1}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "PlaceBatchEOptionsOrder must reject an order without a symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.PlaceBatchEOptionsOrder(t.Context(), []OptionsOrderRequest{
		{Symbol: optionsTradablePair, Side: "SELL", OrderType: "LIMIT", Quantity: 0.01, Price: 1300, PostOnly: true, ClientOrderID: "the-client-order-id"},
		{Symbol: optionsTradablePair, Side: "BUY", OrderType: "LIMIT", Quantity: 0.01, Price: 1000, TimeInForce: "IOC", ClientOrderID: "the-client-order-id-2"},
	})
	require.NoError(t, err, "PlaceBatchEOptionsOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OptionsOrderResponse{
			{
				OrderID:                 4611875134427365377,
				Symbol:                  "BTC-260410-72000-P",
				Price:                   1300,
				Quantity:                0.01,
				Side:                    "SELL",
				Type:                    "LIMIT",
				TimeInForce:             "GTC",
				UpdateTime:              types.Time(time.Unix(1744120801, 0)),
				Status:                  "NEW",
				ClientOrderID:           "the-client-order-id",
				PriceScale:              3,
				QuantityScale:           2,
				OptionSide:              "PUT",
				QuoteAsset:              currency.USDT,
				PostOnly:                true,
				CreateTime:              types.Time(time.Unix(1744120800, 0)),
				Source:                  "API",
				SelfTradePreventionMode: "EXPIRE_MAKER",
			},
			{
				OrderID:                 4611875134427365378,
				Symbol:                  "BTC-260410-72000-P",
				Price:                   1000,
				Quantity:                0.01,
				ExecutedQuantity:        0.01,
				Side:                    "BUY",
				Type:                    "LIMIT",
				TimeInForce:             "IOC",
				ReduceOnly:              true,
				UpdateTime:              types.Time(time.Unix(1744120801, 0)),
				Status:                  "FILLED",
				AveragePrice:            1300,
				ClientOrderID:           "the-client-order-id-2",
				PriceScale:              3,
				QuantityScale:           2,
				OptionSide:              "PUT",
				QuoteAsset:              currency.USDT,
				MarketMakerProtection:   true,
				Fee:                     0.0624,
				CreateTime:              types.Time(time.Unix(1744120800, 0)),
				Source:                  "API",
				SelfTradePreventionMode: "EXPIRE_TAKER",
			},
		}
		assert.Equal(t, exp, result, "PlaceBatchEOptionsOrder should decode every field")
		return
	}
	assert.NotEmpty(t, result, "PlaceBatchEOptionsOrder should return an entry per order")
}

func TestCancelBatchOptionsOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelBatchOptionsOrders(t.Context(), currency.EMPTYPAIR, []uint64{4611875134427365377}, nil)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelBatchOptionsOrders must reject an empty symbol")

	ensureTradablePairs(t)
	_, err = e.CancelBatchOptionsOrders(t.Context(), optionsTradablePair, nil, nil)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelBatchOptionsOrders must require an order ID or a client order ID")

	t.Run("at most ten orders", func(t *testing.T) {
		t.Parallel()
		symbol := currency.Pair{Base: currency.BTC, Quote: currency.NewCode("260410-72000-P"), Delimiter: currency.DashDelimiter}
		for _, tc := range []struct {
			name                string
			orderIDs, clientIDs int
		}{
			{"ten order IDs", 10, 0},
			{"ten client order IDs", 0, 10},
			{"six order IDs and four client order IDs", 6, 4},
			{"eleven order IDs", 11, 0},
			{"eleven client order IDs", 0, 11},
			{"six order IDs and five client order IDs", 6, 5},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				orderIDs := make([]uint64, tc.orderIDs)
				for i := range orderIDs {
					orderIDs[i] = uint64(i + 1)
				}
				clientIDs := make([]string, tc.clientIDs)
				for i := range clientIDs {
					clientIDs[i] = "gct-option-" + strconv.Itoa(i+1)
				}
				exp := url.Values{"symbol": {"BTC-260410-72000-P"}}
				if len(orderIDs) != 0 {
					ids, err := json.Marshal(orderIDs)
					require.NoError(t, err, "Marshal must not error")
					exp.Set("orderIds", string(ids))
				}
				if len(clientIDs) != 0 {
					ids, err := json.Marshal(clientIDs)
					require.NoError(t, err, "Marshal must not error")
					exp.Set("clientOrderIds", string(ids))
				}
				var requests atomic.Int32
				ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					assert.Equal(t, http.MethodDelete+" /eapi/v1/batchOrders", r.Method+" "+r.URL.Path, "the request should be Cancel Multiple Option Orders")
					q := r.URL.Query()
					for _, param := range []string{"symbol", "orderIds", "clientOrderIds"} {
						assert.Equalf(t, exp[param], q[param], "the request should carry %s as given", param)
					}
					_, err := w.Write([]byte(`[]`))
					assert.NoError(t, err, "Write should not error")
				})
				result, err := ex.CancelBatchOptionsOrders(t.Context(), symbol, orderIDs, clientIDs)
				if tc.orderIDs+tc.clientIDs > 10 {
					assert.ErrorIs(t, err, errTooManyItems, "CancelBatchOptionsOrders should refuse more than ten orders")
					assert.Nil(t, result, "CancelBatchOptionsOrders should return no result for the refused request")
					assert.Zero(t, requests.Load(), "CancelBatchOptionsOrders should send nothing for the refused request")
					return
				}
				require.NoError(t, err, "CancelBatchOptionsOrders must send up to ten orders")
				assert.Equal(t, int32(1), requests.Load(), "CancelBatchOptionsOrders should send one request")
			})
		}
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelBatchOptionsOrders(t.Context(), optionsTradablePair, []uint64{4611875134427365377}, []string{"the-client-order-id-2"})
	require.NoError(t, err, "CancelBatchOptionsOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OptionsCancelledOrderResponse{
			{
				OrderID:                 4611875134427365377,
				Symbol:                  "BTC-260410-72000-P",
				Price:                   1300,
				Quantity:                0.01,
				ExecutedQuantity:        0.004,
				Side:                    "SELL",
				Type:                    "LIMIT",
				TimeInForce:             "GTC",
				ReduceOnly:              true,
				UpdateTime:              types.Time(time.Unix(1744120801, 0)),
				Status:                  "CANCELLED",
				AveragePrice:            1300,
				ClientOrderID:           "the-client-order-id",
				PriceScale:              3,
				QuantityScale:           2,
				OptionSide:              "PUT",
				QuoteAsset:              currency.USDT,
				MarketMakerProtection:   true,
				Fee:                     0.0624,
				CreateTime:              types.Time(time.Unix(1744120800, 0)),
				Source:                  "API",
				SelfTradePreventionMode: "EXPIRE_MAKER",
			},
			{
				OrderID:                 4611875134427365378,
				Symbol:                  "BTC-260410-72000-P",
				Price:                   1300,
				Quantity:                0.01,
				Side:                    "SELL",
				Type:                    "LIMIT",
				TimeInForce:             "GTC",
				UpdateTime:              types.Time(time.Unix(1744120801, 0)),
				Status:                  "CANCELLED",
				ClientOrderID:           "the-client-order-id-2",
				PriceScale:              3,
				QuantityScale:           2,
				OptionSide:              "PUT",
				QuoteAsset:              currency.USDT,
				CreateTime:              types.Time(time.Unix(1744120800, 0)),
				Source:                  "API",
				SelfTradePreventionMode: "EXPIRE_MAKER",
			},
		}
		assert.Equal(t, exp, result, "CancelBatchOptionsOrders should decode every field")
		return
	}
	assert.NotEmpty(t, result, "CancelBatchOptionsOrders should return the cancelled orders")
}

func TestGetSingleEOptionsOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetSingleEOptionsOrder(t.Context(), currency.EMPTYPAIR, "", 4611875134427365377)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetSingleEOptionsOrder must reject an empty symbol")

	ensureTradablePairs(t)
	_, err = e.GetSingleEOptionsOrder(t.Context(), optionsTradablePair, "", 0)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetSingleEOptionsOrder must require an order ID or a client order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSingleEOptionsOrder(t.Context(), optionsTradablePair, "", 4611875134427365377)
	require.NoError(t, err, "GetSingleEOptionsOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsOrderStatusResponse{
			OrderID:                 4611875134427365377,
			Symbol:                  "BTC-260410-72000-P",
			Price:                   1300,
			Quantity:                0.01,
			ExecutedQuantity:        0.01,
			Side:                    "SELL",
			Type:                    "LIMIT",
			TimeInForce:             "GTC",
			ReduceOnly:              true,
			UpdateTime:              types.Time(time.Unix(1744120801, 0)),
			Status:                  "FILLED",
			AveragePrice:            1300,
			ClientOrderID:           "the-client-order-id",
			PriceScale:              3,
			QuantityScale:           2,
			OptionSide:              "PUT",
			QuoteAsset:              currency.USDT,
			MarketMakerProtection:   true,
			PostOnly:                true,
			CreateTime:              types.Time(time.Unix(1744120800, 0)),
			SelfTradePreventionMode: "EXPIRE_MAKER",
		}
		assert.Equal(t, exp, result, "GetSingleEOptionsOrder should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSingleEOptionsOrder should return the order")
}

func TestNewOptionsOrder(t *testing.T) {
	t.Parallel()
	_, err := e.NewOptionsOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "NewOptionsOrder must reject a nil request")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.NewOptionsOrder(t.Context(), &OptionsOrderRequest{
		Symbol:                  optionsTradablePair,
		Side:                    "SELL",
		OrderType:               "LIMIT",
		Quantity:                0.01,
		Price:                   1300,
		PostOnly:                true,
		NewOrderResponseType:    "RESULT",
		ClientOrderID:           "the-client-order-id",
		IsMarketMakerProtection: true,
	})
	require.NoError(t, err, "NewOptionsOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsOrderResponse{
			OrderID:                 4611875134427365377,
			Symbol:                  "BTC-260410-72000-P",
			Price:                   1300,
			Quantity:                0.01,
			ExecutedQuantity:        0.004,
			Side:                    "SELL",
			Type:                    "LIMIT",
			TimeInForce:             "GTC",
			ReduceOnly:              true,
			UpdateTime:              types.Time(time.Unix(1744120801, 0)),
			Status:                  "PARTIALLY_FILLED",
			AveragePrice:            1300,
			ClientOrderID:           "the-client-order-id",
			PriceScale:              3,
			QuantityScale:           2,
			OptionSide:              "PUT",
			QuoteAsset:              currency.USDT,
			MarketMakerProtection:   true,
			Fee:                     0.0249,
			PostOnly:                true,
			CreateTime:              types.Time(time.Unix(1744120800, 0)),
			Source:                  "API",
			SelfTradePreventionMode: "EXPIRE_MAKER",
		}
		assert.Equal(t, exp, result, "NewOptionsOrder should decode every field")
		return
	}
	assert.NotNil(t, result, "NewOptionsOrder should return the order")
}

func TestCancelOptionsOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelOptionsOrder(t.Context(), currency.EMPTYPAIR, "213123", 4611875134427365377)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelOptionsOrder must reject an empty symbol")

	ensureTradablePairs(t)
	_, err = e.CancelOptionsOrder(t.Context(), optionsTradablePair, "", 0)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelOptionsOrder must require an order ID or a client order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelOptionsOrder(t.Context(), optionsTradablePair, "213123", 4611875134427365377)
	require.NoError(t, err, "CancelOptionsOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OptionsCancelOrderResponse{
			OrderID:                 4611875134427365377,
			Symbol:                  "BTC-260410-72000-P",
			Price:                   1300,
			Quantity:                0.01,
			ExecutedQuantity:        0.004,
			Side:                    "SELL",
			Type:                    "LIMIT",
			TimeInForce:             "GTC",
			ReduceOnly:              true,
			UpdateTime:              types.Time(time.Unix(1744120801, 0)),
			Status:                  "CANCELLED",
			AveragePrice:            1300,
			ClientOrderID:           "213123",
			PriceScale:              3,
			QuantityScale:           2,
			OptionSide:              "PUT",
			QuoteAsset:              currency.USDT,
			MarketMakerProtection:   true,
			CreateDate:              types.Time(time.Unix(1744120800, 0)),
			Source:                  "API",
			SelfTradePreventionMode: "EXPIRE_MAKER",
		}
		assert.Equal(t, exp, result, "CancelOptionsOrder should decode every field")
		return
	}
	assert.NotNil(t, result, "CancelOptionsOrder should return the order")
}

func TestGetOptionPositionInformation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetOptionPositionInformation(t.Context(), optionsTradablePair)
	require.NoError(t, err, "GetOptionPositionInformation must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OptionPositionResponse{
			{
				EntryPrice:    1000,
				Symbol:        "BTC-260410-72000-P",
				Side:          "SHORT",
				Quantity:      -0.1,
				MarkValue:     105.00138,
				UnrealisedPNL: -5.00138,
				MarkPrice:     1050.0138,
				StrikePrice:   72000,
				ExpiryDate:    types.Time(time.Unix(1775808000, 0)),
				PriceScale:    2,
				QuantityScale: 2,
				OptionSide:    "PUT",
				QuoteAsset:    currency.USDT,
				Time:          types.Time(time.UnixMilli(1762872654561)),
				BidQuantity:   0.02,
				AskQuantity:   0.01,
			},
		}
		assert.Equal(t, exp, result, "GetOptionPositionInformation should decode every field")
		return
	}
	assert.NotNil(t, result, "GetOptionPositionInformation should return positions")
}

func TestGetCurrentOpenOptionsOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetCurrentOpenOptionsOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCurrentOpenOptionsOrders must reject a nil request")

	ensureTradablePairs(t)
	startTime, endTime := getTime()
	_, err = e.GetCurrentOpenOptionsOrders(t.Context(), &OptionsOpenOrdersRequest{Symbol: optionsTradablePair, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCurrentOpenOptionsOrders must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCurrentOpenOptionsOrders(t.Context(), &OptionsOpenOrdersRequest{Symbol: optionsTradablePair, OrderID: 4611875134427365377, StartTime: startTime, EndTime: endTime})
	require.NoError(t, err, "GetCurrentOpenOptionsOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OptionsOpenOrderResponse{
			{
				OrderID:                 4611875134427365377,
				Symbol:                  "BTC-260410-72000-P",
				Price:                   1300,
				Quantity:                0.01,
				ExecutedQuantity:        0.004,
				Side:                    "SELL",
				Type:                    "LIMIT",
				TimeInForce:             "GTC",
				ReduceOnly:              true,
				UpdateTime:              types.Time(time.Unix(1744120801, 0)),
				Status:                  "PARTIALLY_FILLED",
				AveragePrice:            1300,
				ClientOrderID:           "the-client-order-id",
				PriceScale:              3,
				QuantityScale:           2,
				OptionSide:              "PUT",
				QuoteAsset:              currency.USDT,
				MarketMakerProtection:   true,
				CreateTime:              types.Time(time.Unix(1744120800, 0)),
				SelfTradePreventionMode: "EXPIRE_MAKER",
			},
		}
		assert.Equal(t, exp, result, "GetCurrentOpenOptionsOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetCurrentOpenOptionsOrders should return orders")
}

func TestGetCurrentOpenOptionsOrdersAtRate(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254945)
	put := currency.NewPairWithDelimiter("BTC", "260410-72000-P", currency.DashDelimiter)
	for _, tc := range []struct {
		name string
		req  *OptionsOpenOrdersRequest
		err  error
	}{
		{"nil request", nil, common.ErrNilPointer},
		{"start after end", &OptionsOpenOrdersRequest{Symbol: put, StartTime: endTime, EndTime: startTime}, common.ErrStartAfterEnd},
		{"symbol without a pair format", &OptionsOpenOrdersRequest{Symbol: put, StartTime: startTime, EndTime: endTime}, currency.ErrPairManagerNotInitialised},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := new(Exchange).getCurrentOpenOptionsOrdersAtRate(t.Context(), tc.req, optionsAllQueryOpenOrdersRate)
			require.ErrorIs(t, err, tc.err, "getCurrentOpenOptionsOrdersAtRate must return the expected error")
			assert.Nil(t, result, "getCurrentOpenOptionsOrdersAtRate should return no orders")
		})
	}

	// Listed with the greater ID, symbol and client order ID first, so that sorting a listing changes it
	const (
		ethOrder    = `{"orderId":18446744073709551615,"symbol":"ETH-261225-3000-C","price":"123456789.12345678","quantity":"0.02","executedQty":"0.00000001","side":"BUY","clientOrderId":"gct-3","createTime":1744121400000}`
		btcOrder    = `{"orderId":4611875134427365377,"symbol":"BTC-260410-72000-P","price":"1300","quantity":"0.01","executedQty":"0.004","side":"SELL","clientOrderId":"gct-2","createTime":1744120800000}`
		oldBTCOrder = `{"orderId":4611875134427365376,"symbol":"BTC-260410-72000-P","price":"1200","quantity":"0.03","executedQty":"0","side":"BUY","clientOrderId":"gct-1","createTime":1744120700000}`
	)
	openOrder := func(orderID uint64, symbol string, price, quantity, executed types.Number, side Side, clientOrderID string, created int64) OptionsOpenOrderResponse {
		return OptionsOpenOrderResponse{OrderID: orderID, Symbol: symbol, Price: price, Quantity: quantity, ExecutedQuantity: executed, Side: side, ClientOrderID: clientOrderID, CreateTime: types.Time(time.UnixMilli(created))}
	}
	eth := openOrder(math.MaxUint64, "ETH-261225-3000-C", 123456789.12345678, 0.02, 0.00000001, SideBuy, "gct-3", 1744121400000)
	btc := openOrder(4611875134427365377, "BTC-260410-72000-P", 1300, 0.01, 0.004, SideSell, "gct-2", 1744120800000)
	oldBTC := openOrder(4611875134427365376, "BTC-260410-72000-P", 1200, 0.03, 0, SideBuy, "gct-1", 1744120700000)
	// GetCurrentOpenOptionsOrders lists every symbol's orders on the IP pool, and a cancellation of every symbol's on the
	// cancel pool, while one symbol's listing always draws the IP pool's single weight
	for _, tc := range []struct {
		name                string
		req                 *OptionsOpenOrdersRequest
		allSymbols, drawsOn request.EndpointLimit
		query, reply        string
		exp                 []OptionsOpenOrderResponse
	}{
		{"every symbol's", &OptionsOpenOrdersRequest{}, optionsAllQueryOpenOrdersRate, optionsAllQueryOpenOrdersRate, "", "[" + ethOrder + "," + btcOrder + "]", []OptionsOpenOrderResponse{eth, btc}},
		{"every symbol's for a cancellation", &OptionsOpenOrdersRequest{}, optionsCancelAllListingRate, optionsCancelAllListingRate, "", "[" + ethOrder + "," + btcOrder + "]", []OptionsOpenOrderResponse{eth, btc}},
		{"every symbol's with none open", &OptionsOpenOrdersRequest{}, optionsAllQueryOpenOrdersRate, optionsAllQueryOpenOrdersRate, "", "[]", []OptionsOpenOrderResponse{}},
		{"every symbol's of the largest order ID", &OptionsOpenOrdersRequest{OrderID: math.MaxUint64}, optionsAllQueryOpenOrdersRate, optionsAllQueryOpenOrdersRate, "?orderId=18446744073709551615", "[" + ethOrder + "]", []OptionsOpenOrderResponse{eth}},
		{"every symbol's since a time", &OptionsOpenOrdersRequest{StartTime: startTime}, optionsAllQueryOpenOrdersRate, optionsAllQueryOpenOrdersRate, "?startTime=1744103854944", "[" + ethOrder + "," + btcOrder + "]", []OptionsOpenOrderResponse{eth, btc}},
		{"every symbol's until a time", &OptionsOpenOrdersRequest{EndTime: endTime}, optionsAllQueryOpenOrdersRate, optionsAllQueryOpenOrdersRate, "?endTime=1744190254945", "[" + ethOrder + "," + btcOrder + "]", []OptionsOpenOrderResponse{eth, btc}},
		{"a symbol's", &OptionsOpenOrdersRequest{Symbol: put}, optionsAllQueryOpenOrdersRate, optionsDefaultRate, "?symbol=BTC-260410-72000-P", "[" + btcOrder + "," + oldBTCOrder + "]", []OptionsOpenOrderResponse{btc, oldBTC}},
		{"a symbol's for a cancellation", &OptionsOpenOrdersRequest{Symbol: currency.NewPairWithDelimiter("btc", "260410-72000-p", currency.UnderscoreDelimiter)}, optionsCancelAllListingRate, optionsDefaultRate, "?symbol=BTC-260410-72000-P", "[" + btcOrder + "," + oldBTCOrder + "]", []OptionsOpenOrderResponse{btc, oldBTC}},
		{"a symbol's of an order ID between two times", &OptionsOpenOrdersRequest{Symbol: put, OrderID: 4611875134427365377, StartTime: startTime, EndTime: endTime}, optionsAllQueryOpenOrdersRate, optionsDefaultRate, "?endTime=1744190254945&orderId=4611875134427365377&startTime=1744103854944&symbol=BTC-260410-72000-P", "[" + btcOrder + "]", []OptionsOpenOrderResponse{btc}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newExactRequestsExchange(t, exactRequest{"signed GET eapi.test/eapi/v1/openOrders" + tc.query, tc.reply})
			limitRequestsTo(t, ex, tc.drawsOn)
			result, err := ex.getCurrentOpenOptionsOrdersAtRate(t.Context(), tc.req, tc.allSymbols)
			require.NoError(t, err, "getCurrentOpenOptionsOrdersAtRate must not error")
			assert.Equal(t, tc.exp, result, "getCurrentOpenOptionsOrdersAtRate should return each order in the order listed")
			assert.Equal(t, 1, sent(), "getCurrentOpenOptionsOrdersAtRate should send one request")
		})
	}
	t.Run("a listing refused for its symbol", func(t *testing.T) {
		t.Parallel()
		ex, _ := newExactRequestsExchange(t, exactRequest{"signed GET eapi.test/eapi/v1/openOrders?symbol=BTC-260410-72000-P", `{"code":-1121,"msg":"Invalid symbol."}`})
		result, err := ex.getCurrentOpenOptionsOrdersAtRate(t.Context(), &OptionsOpenOrdersRequest{Symbol: put}, optionsAllQueryOpenOrdersRate)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "getCurrentOpenOptionsOrdersAtRate must return the refusal")
		assert.Equal(t, &APIError{Code: -1121, Message: "Invalid symbol."}, apiErr, "getCurrentOpenOptionsOrdersAtRate should return the refusal as sent")
		assert.ErrorIs(t, err, request.ErrBadStatus, "getCurrentOpenOptionsOrdersAtRate should return the refusal's HTTP status")
		assert.Nil(t, result, "getCurrentOpenOptionsOrdersAtRate should return no orders")
	})

	recorded := func(orderID uint64, clientOrderID, status string, executed, average types.Number, created, updated int64) OptionsOpenOrderResponse {
		return OptionsOpenOrderResponse{
			OrderID: orderID, Symbol: "BTC-260410-72000-P", Price: 1300, Quantity: 0.01, ExecutedQuantity: executed, Side: SideSell,
			Type: OrderTypeLimit, TimeInForce: "GTC", UpdateTime: types.Time(time.UnixMilli(updated)), Status: status, AveragePrice: average,
			ClientOrderID: clientOrderID, QuantityScale: 2, OptionSide: "PUT", QuoteAsset: currency.USDT, MarketMakerProtection: true,
			CreateTime: types.Time(time.UnixMilli(created)), SelfTradePreventionMode: "EXPIRE_MAKER",
		}
	}
	accepted := recorded(4611875134427365380, "gct-options-open", "ACCEPTED", 0, 0, 1744121300000, 1744121300000)
	for _, tc := range []struct {
		name       string
		everyPair  bool
		allSymbols request.EndpointLimit
		exp        []OptionsOpenOrderResponse
	}{
		{"every symbol's, mocked or live", true, optionsCancelAllListingRate, []OptionsOpenOrderResponse{accepted}},
		{"a symbol's, mocked or live", false, optionsAllQueryOpenOrdersRate, []OptionsOpenOrderResponse{accepted, recorded(4611875134427365381, "gct-options-partial", "PARTIALLY_FILLED", 0.004, 1300, 1744121400000, 1744121500000)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
			ensureTradablePairs(t)
			req := &OptionsOpenOrdersRequest{}
			if !tc.everyPair {
				req.Symbol = optionsTradablePair
			}
			result, err := e.getCurrentOpenOptionsOrdersAtRate(t.Context(), req, tc.allSymbols)
			require.NoError(t, err, "getCurrentOpenOptionsOrdersAtRate must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "getCurrentOpenOptionsOrdersAtRate should decode every field")
				return
			}
			assert.NotNil(t, result, "getCurrentOpenOptionsOrdersAtRate should return the orders")
		})
	}
}

func TestGetOptionsOrdersHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetOptionsOrdersHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOptionsOrdersHistory must reject a nil request")
	_, err = e.GetOptionsOrdersHistory(t.Context(), &OptionsOrderHistoryRequest{Limit: 10})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetOptionsOrdersHistory must reject an empty symbol")

	ensureTradablePairs(t)
	startTime, endTime := getTime()
	_, err = e.GetOptionsOrdersHistory(t.Context(), &OptionsOrderHistoryRequest{Symbol: optionsTradablePair, StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetOptionsOrdersHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetOptionsOrdersHistory(t.Context(), &OptionsOrderHistoryRequest{Symbol: optionsTradablePair, OrderID: 4611875134427365377, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetOptionsOrdersHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []OptionsOrderHistoryItemResponse{
			{
				OrderID:               4611875134427365377,
				Symbol:                "BTC-260410-72000-P",
				Price:                 1300,
				Quantity:              0.01,
				ExecutedQuantity:      0.01,
				Side:                  "SELL",
				Type:                  "LIMIT",
				TimeInForce:           "GTC",
				ReduceOnly:            true,
				UpdateTime:            types.Time(time.Unix(1744120801, 0)),
				Status:                "FILLED",
				AveragePrice:          1300,
				ClientOrderID:         "the-client-order-id",
				PriceScale:            3,
				QuantityScale:         2,
				OptionSide:            "PUT",
				QuoteAsset:            currency.USDT,
				MarketMakerProtection: true,
				CreateTime:            types.Time(time.Unix(1744120800, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetOptionsOrdersHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetOptionsOrdersHistory should return orders")
}

func TestGetUserOptionsExerciseRecord(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserOptionsExerciseRecord(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUserOptionsExerciseRecord must reject a nil request")

	ensureTradablePairs(t)
	startTime, endTime := getTime()
	_, err = e.GetUserOptionsExerciseRecord(t.Context(), &OptionsUserExerciseRecordRequest{Symbol: optionsTradablePair, StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUserOptionsExerciseRecord must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetUserOptionsExerciseRecord(t.Context(), &OptionsUserExerciseRecordRequest{Symbol: optionsTradablePair, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetUserOptionsExerciseRecord must not error")
	if mockTests && !e.HTTPRecording {
		exp := []UserOptionsExerciseRecordResponse{
			{
				ID:            "1125899906842624042",
				Currency:      currency.USDT,
				Symbol:        "BTC-260410-72000-P",
				ExercisePrice: 72000,
				Quantity:      1,
				Amount:        1250.5,
				Fee:           1.25,
				CreateDate:    types.Time(time.Unix(1775808000, 0)),
				PriceScale:    2,
				QuantityScale: 2,
				OptionSide:    "PUT",
				PositionSide:  "LONG",
				QuoteAsset:    currency.USDT,
			},
		}
		assert.Equal(t, exp, result, "GetUserOptionsExerciseRecord should decode every field")
		return
	}
	assert.NotNil(t, result, "GetUserOptionsExerciseRecord should return exercise records")
}

func TestKeepaliveOptionsUserDataStream(t *testing.T) {
	t.Parallel()
	if e.HTTPRecording {
		t.Skip("recording would write the account's listen key into the fixtures")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if !mockTests {
		// Keeps the close tests from invalidating the listen key between its start and keepalive
		liveListenKeys.RLock()
		defer liveListenKeys.RUnlock()
		_, err := e.StartOptionsUserDataStream(t.Context())
		require.NoError(t, err, "StartOptionsUserDataStream must not error")
	}
	assert.NoError(t, e.KeepaliveOptionsUserDataStream(t.Context()), "KeepaliveOptionsUserDataStream should not error")
}

func TestStartOptionsUserDataStream(t *testing.T) {
	t.Parallel()
	if e.HTTPRecording {
		t.Skip("recording would write the account's listen key into the fixtures")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.StartOptionsUserDataStream(t.Context())
	require.NoError(t, err, "StartOptionsUserDataStream must not error")
	if mockTests {
		exp := &OptionsListenKeyResponse{
			ListenKey:  "pqia91ma19a5s61cv6a81va65sdf19v8a65a1a5s61cv6a81va65sdf19v8a65a1",
			Expiration: types.Time(time.UnixMilli(1762855900452)),
		}
		assert.Equal(t, exp, result, "StartOptionsUserDataStream should decode every field")
		return
	}
	assert.NotEmpty(t, result.ListenKey, "StartOptionsUserDataStream should return a listen key")
}

func TestCloseOptionsUserDataStream(t *testing.T) {
	t.Parallel()
	// Closing invalidates the listen key every client of the account shares
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests {
		liveListenKeys.Lock()
		defer liveListenKeys.Unlock()
	}
	assert.NoError(t, e.CloseOptionsUserDataStream(t.Context()), "CloseOptionsUserDataStream should not error")
}

func TestOptionsOrderIdentityParams(t *testing.T) {
	t.Parallel()
	pair := currency.Pair{Base: currency.BTC, Quote: currency.NewCode("260410-72000-P"), Delimiter: currency.DashDelimiter}
	for _, tc := range []struct {
		name, clientOrderID string
		pair                currency.Pair
		orderID             uint64
		exp                 url.Values
		err                 error
	}{
		{name: "empty pair", orderID: 1, err: currency.ErrCurrencyPairEmpty},
		{name: "missing identity", pair: pair, err: order.ErrOrderIDNotSet},
		{name: "numeric identity", pair: pair, orderID: math.MaxUint64, exp: url.Values{"symbol": {"BTC-260410-72000-P"}, "orderId": {"18446744073709551615"}}},
		{name: "client identity", pair: pair, clientOrderID: "client-order", exp: url.Values{"symbol": {"BTC-260410-72000-P"}, "clientOrderId": {"client-order"}}},
		{name: "both identities", pair: pair, orderID: 123, clientOrderID: "client-order", exp: url.Values{"symbol": {"BTC-260410-72000-P"}, "orderId": {"123"}, "clientOrderId": {"client-order"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.optionsOrderIdentityParams(tc.pair, tc.clientOrderID, tc.orderID)
			require.ErrorIs(t, err, tc.err, "optionsOrderIdentityParams must return the expected error")
			assert.Equal(t, tc.exp, params, "optionsOrderIdentityParams should format the symbol and preserve each supplied identity")
		})
	}
}
