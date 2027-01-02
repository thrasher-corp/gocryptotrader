package binance

import (
	"context"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestAdjustCrossMarginMaxLeverage(t *testing.T) {
	t.Parallel()
	_, err := e.AdjustCrossMarginMaxLeverage(t.Context(), 0)
	require.ErrorIs(t, err, errMaxLeverageRequired, "AdjustCrossMarginMaxLeverage must reject a zero max leverage")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.AdjustCrossMarginMaxLeverage(t.Context(), 5)
	require.NoError(t, err, "AdjustCrossMarginMaxLeverage must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AdjustCrossMarginMaxLeverageResponse{
			Success: true,
		}
		assert.Equal(t, exp, result, "AdjustCrossMarginMaxLeverage should decode every field")
		return
	}
	assert.True(t, result.Success, "AdjustCrossMarginMaxLeverage should succeed")
}

func TestGetIsolatedMarginAccountInfo(t *testing.T) {
	t.Parallel()
	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/margin/isolated/account?symbols=BTCUSDT%2CETHUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetIsolatedMarginAccountInfo(ctx, currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetIsolatedMarginAccountInfo(t.Context(), currency.Pairs{currency.NewBTCUSDT()})
	require.NoError(t, err, "GetIsolatedMarginAccountInfo must not error")
	if mockTests && !e.HTTPRecording {
		exp := &IsolatedMarginAccountInfoResponse{
			Assets: []IsolatedMarginAccountAsset{
				{
					BaseAsset: IsolatedMarginAssetBalance{
						Asset:         currency.BTC,
						BorrowEnabled: true,
						Borrowed:      0.0012,
						Free:          0.015,
						Interest:      0.00000081,
						Locked:        0.002,
						NetAsset:      0.01579919,
						NetAssetOfBTC: 0.01579919,
						RepayEnabled:  true,
						TotalAsset:    0.017,
					},
					QuoteAsset: IsolatedMarginAssetBalance{
						Asset:         currency.USDT,
						BorrowEnabled: true,
						Borrowed:      150,
						Free:          820.5,
						Interest:      0.0125,
						Locked:        25,
						NetAsset:      695.4875,
						NetAssetOfBTC: 0.01041214,
						RepayEnabled:  true,
						TotalAsset:    845.5,
					},
					Symbol:            "BTCUSDT",
					IsolatedCreated:   true,
					Enabled:           true,
					MarginLevel:       5.8621315,
					MarginLevelStatus: "EXCESSIVE",
					MarginRatio:       10,
					IndexPrice:        66798.52,
					LiquidatePrice:    33012.73,
					LiquidateRate:     55.123,
					TradeEnabled:      true,
				},
			},
			TotalAssetOfBTC:     0.0296579,
			TotalLiabilityOfBTC: 0.00344637,
			TotalNetAssetOfBTC:  0.02621133,
		}
		assert.Equal(t, exp, result, "GetIsolatedMarginAccountInfo should decode every field")
		return
	}
	assert.NotNil(t, result, "GetIsolatedMarginAccountInfo should return account info")
}

func TestEnableIsolatedMarginAccount(t *testing.T) {
	t.Parallel()
	_, err := e.EnableIsolatedMarginAccount(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "EnableIsolatedMarginAccount must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.EnableIsolatedMarginAccount(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "EnableIsolatedMarginAccount must not error")
	if mockTests && !e.HTTPRecording {
		exp := &IsolatedMarginAccountToggleResponse{
			Success: true,
			Symbol:  "BTCUSDT",
		}
		assert.Equal(t, exp, result, "EnableIsolatedMarginAccount should decode every field")
		return
	}
	assert.True(t, result.Success, "EnableIsolatedMarginAccount should succeed")
}

func TestDisableIsolatedMarginAccount(t *testing.T) {
	t.Parallel()
	_, err := e.DisableIsolatedMarginAccount(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "DisableIsolatedMarginAccount must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.DisableIsolatedMarginAccount(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "DisableIsolatedMarginAccount must not error")
	if mockTests && !e.HTTPRecording {
		exp := &IsolatedMarginAccountToggleResponse{
			Success: true,
			Symbol:  "BTCUSDT",
		}
		assert.Equal(t, exp, result, "DisableIsolatedMarginAccount should decode every field")
		return
	}
	assert.True(t, result.Success, "DisableIsolatedMarginAccount should succeed")
}

func TestGetBNBBurnStatus(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetBNBBurnStatus(t.Context())
	require.NoError(t, err, "GetBNBBurnStatus must not error")
	if mockTests && !e.HTTPRecording {
		exp := &BNBBurnStatusResponse{
			SpotBNBBurn:     true,
			InterestBNBBurn: true,
		}
		assert.Equal(t, exp, result, "GetBNBBurnStatus should decode every field")
		return
	}
	assert.NotNil(t, result, "GetBNBBurnStatus should return the burn status")
}

func TestGetSummaryOfMarginAccount(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSummaryOfMarginAccount(t.Context())
	require.NoError(t, err, "GetSummaryOfMarginAccount must not error")
	if mockTests && !e.HTTPRecording {
		exp := &MarginAccountSummaryResponse{
			NormalBar:           1.5,
			MarginCallBar:       1.3,
			ForceLiquidationBar: 1.1,
		}
		assert.Equal(t, exp, result, "GetSummaryOfMarginAccount should decode every field")
		return
	}
	assert.Positive(t, result.NormalBar.Float64(), "GetSummaryOfMarginAccount should return a normal bar")
}

func TestGetCrossOrIsolatedMarginCapitalFlow(t *testing.T) {
	t.Parallel()
	_, err := e.GetCrossOrIsolatedMarginCapitalFlow(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCrossOrIsolatedMarginCapitalFlow must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetCrossOrIsolatedMarginCapitalFlow(t.Context(), &MarginCapitalFlowRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCrossOrIsolatedMarginCapitalFlow must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCrossOrIsolatedMarginCapitalFlow(t.Context(), &MarginCapitalFlowRequest{
		Asset:     currency.ETH,
		Symbol:    currency.NewPair(currency.ETH, currency.USDT),
		Type:      "BORROW",
		StartTime: startTime,
		EndTime:   endTime,
		FromID:    10,
		Limit:     20,
	})
	require.NoError(t, err, "GetCrossOrIsolatedMarginCapitalFlow must not error")
	if mockTests && !e.HTTPRecording {
		exp := []MarginCapitalFlowResponse{
			{
				ID:            123456,
				TransactionID: 123123,
				Timestamp:     types.Time(time.UnixMilli(1744150000000)),
				Asset:         currency.ETH,
				Symbol:        "ETHUSDT",
				Type:          "BORROW",
				Amount:        1.5,
				Note:          "INSTITUTIONAL_LOAN_BORROW",
			},
		}
		assert.Equal(t, exp, result, "GetCrossOrIsolatedMarginCapitalFlow should decode every field")
		return
	}
	assert.NotNil(t, result, "GetCrossOrIsolatedMarginCapitalFlow should return a capital flow list")
}

func TestGetCrossMarginAccountDetail(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCrossMarginAccountDetail(t.Context())
	require.NoError(t, err, "GetCrossMarginAccountDetail must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CrossMarginAccountDetailResponse{
			Created:                    true,
			BorrowEnabled:              true,
			MarginLevel:                11.64405625,
			CollateralMarginLevel:      3.2,
			TotalAssetOfBTC:            6.82728457,
			TotalLiabilityOfBTC:        0.5864556,
			TotalNetAssetOfBTC:         6.24082897,
			TotalCollateralValueInUSDT: 5.82728457,
			TradeEnabled:               true,
			TransferInEnabled:          true,
			TransferOutEnabled:         true,
			AccountType:                "MARGIN_1",
			UserAssets: []CrossMarginUserAsset{
				{
					Asset:    currency.BTC,
					Borrowed: 0.58633215,
					Free:     6.81728457,
					Interest: 0.00012345,
					Locked:   0.01,
					NetAsset: 6.24082897,
				},
			},
		}
		assert.Equal(t, exp, result, "GetCrossMarginAccountDetail should decode every field")
		return
	}
	assert.NotEmpty(t, result.AccountType, "GetCrossMarginAccountDetail should return the account type")
}

// vipLevelZeroExchange serves path, checking each request asks for VIP level 0, which a zero value could not express
func vipLevelZeroExchange(t *testing.T, path string) *Exchange {
	t.Helper()
	return newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, path, r.URL.Path, "the request should be for the expected path")
		assert.Equal(t, "0", r.URL.Query().Get("vipLevel"), "the request should ask for VIP level 0")
		_, err := w.Write([]byte("[]"))
		assert.NoError(t, err, "Write should not error")
	})
}

func TestGetCrossMarginFeeData(t *testing.T) {
	t.Parallel()
	_, err := vipLevelZeroExchange(t, "/sapi/v1/margin/crossMarginData").GetCrossMarginFeeData(t.Context(), new(uint64(0)), currency.BTC)
	require.NoError(t, err, "GetCrossMarginFeeData must not error for VIP level 0")
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCrossMarginFeeData(t.Context(), nil, currency.BTC)
	require.NoError(t, err, "GetCrossMarginFeeData must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CrossMarginFeeResponse{
			{
				VIPLevel:       1,
				Coin:           currency.BTC,
				TransferIn:     true,
				Borrowable:     true,
				DailyInterest:  0.00026125,
				YearlyInterest: 0.0953,
				BorrowLimit:    180,
				MarginablePairs: []string{
					"BTCUSDT",
					"ETHBTC",
				},
			},
		}
		assert.Equal(t, exp, result, "GetCrossMarginFeeData should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCrossMarginFeeData should return fee data")
}

func TestGetEnabledIsolatedMarginAccountLimit(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetEnabledIsolatedMarginAccountLimit(t.Context())
	require.NoError(t, err, "GetEnabledIsolatedMarginAccountLimit must not error")
	if mockTests && !e.HTTPRecording {
		exp := &IsolatedMarginAccountLimitResponse{
			EnabledAccount: 5,
			MaxAccount:     20,
		}
		assert.Equal(t, exp, result, "GetEnabledIsolatedMarginAccountLimit should decode every field")
		return
	}
	assert.Positive(t, result.MaxAccount, "GetEnabledIsolatedMarginAccountLimit should return the maximum")
}

func TestGetIsolatedMarginFeeData(t *testing.T) {
	t.Parallel()
	_, err := vipLevelZeroExchange(t, "/sapi/v1/margin/isolatedMarginData").GetIsolatedMarginFeeData(t.Context(), new(uint64(0)), currency.NewBTCUSDT())
	require.NoError(t, err, "GetIsolatedMarginFeeData must not error for VIP level 0")
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetIsolatedMarginFeeData(t.Context(), new(uint64(1)), currency.NewBTCUSDT())
	require.NoError(t, err, "GetIsolatedMarginFeeData must not error")
	if mockTests && !e.HTTPRecording {
		exp := []IsolatedMarginFeeResponse{
			{
				VIPLevel: 1,
				Symbol:   "BTCUSDT",
				Leverage: 10,
				Data: []IsolatedMarginFeeCoin{
					{
						Coin:          currency.BTC,
						DailyInterest: 0.00026125,
						BorrowLimit:   270,
					},
					{
						Coin:          currency.USDT,
						DailyInterest: 0.0003,
						BorrowLimit:   2000000,
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetIsolatedMarginFeeData should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetIsolatedMarginFeeData should return fee data")
}

func TestGetFutureHourlyInterestRate(t *testing.T) {
	t.Parallel()
	_, err := e.GetFutureHourlyInterestRate(t.Context(), nil, true)
	require.ErrorIs(t, err, currency.ErrCurrencyCodesEmpty, "GetFutureHourlyInterestRate must reject empty assets")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFutureHourlyInterestRate(t.Context(), []currency.Code{currency.BTC, currency.ETH}, true)
	require.NoError(t, err, "GetFutureHourlyInterestRate must not error")
	if mockTests && !e.HTTPRecording {
		exp := []HourlyInterestRateResponse{
			{
				Asset:                  currency.BTC,
				NextHourlyInterestRate: 0.00000571,
			},
			{
				Asset:                  currency.ETH,
				NextHourlyInterestRate: 0.00000578,
			},
		}
		assert.Equal(t, exp, result, "GetFutureHourlyInterestRate should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetFutureHourlyInterestRate should return rates")
}

func TestGetUserMarginInterestHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserMarginInterestHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUserMarginInterestHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetUserMarginInterestHistory(t.Context(), &UserMarginInterestHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUserMarginInterestHistory must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	// Binance returns rawAsset for cross margin rows only and isolatedSymbol for isolated margin rows only
	for _, tc := range []struct {
		name           string
		isolatedSymbol currency.Pair
		exp            *UserMarginInterestHistoryResponse
	}{
		{
			name: "cross",
			exp: &UserMarginInterestHistoryResponse{
				Rows: []UserMarginInterestHistory{
					{
						TransactionID:       1352286576452864800,
						InterestAccuredTime: types.Time(time.UnixMilli(1744120800000)),
						Asset:               currency.USDT,
						RawAsset:            currency.USDT,
						Principal:           45.3313,
						Interest:            0.00024995,
						InterestRate:        0.00013233,
						Type:                "PERIODIC",
					},
				},
				Total: 1,
			},
		},
		{
			name:           "isolated",
			isolatedSymbol: currency.NewBTCUSDT(),
			exp: &UserMarginInterestHistoryResponse{
				Rows: []UserMarginInterestHistory{
					{
						TransactionID:       1352286576452864801,
						InterestAccuredTime: types.Time(time.UnixMilli(1744124400000)),
						Asset:               currency.USDT,
						Principal:           150,
						Interest:            0.00082708,
						InterestRate:        0.00000551,
						Type:                "ON_BORROW",
						IsolatedSymbol:      "BTCUSDT",
					},
				},
				Total: 1,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetUserMarginInterestHistory(t.Context(), &UserMarginInterestHistoryRequest{
				Asset:          currency.USDT,
				IsolatedSymbol: tc.isolatedSymbol,
				StartTime:      startTime,
				EndTime:        endTime,
				Current:        1,
				Size:           10,
			})
			require.NoError(t, err, "GetUserMarginInterestHistory must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetUserMarginInterestHistory should decode every field")
				return
			}
			assert.NotNil(t, result, "GetUserMarginInterestHistory should return a page")
		})
	}
}

func TestGetBorrowOrRepayRecordsInMarginAccount(t *testing.T) {
	t.Parallel()
	_, err := e.GetBorrowOrRepayRecordsInMarginAccount(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetBorrowOrRepayRecordsInMarginAccount must reject a nil request")
	_, err = e.GetBorrowOrRepayRecordsInMarginAccount(t.Context(), &MarginBorrowRepayRecordsRequest{Asset: currency.LTC})
	require.ErrorIs(t, err, errLendingTypeRequired, "GetBorrowOrRepayRecordsInMarginAccount must reject an empty type")
	startTime, endTime := getTime()
	_, err = e.GetBorrowOrRepayRecordsInMarginAccount(t.Context(), &MarginBorrowRepayRecordsRequest{Type: "REPAY", StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetBorrowOrRepayRecordsInMarginAccount must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	// Binance returns isolatedSymbol for isolated margin rows only
	for _, tc := range []struct {
		name string
		req  *MarginBorrowRepayRecordsRequest
		exp  *MarginBorrowRepayRecordsResponse
	}{
		{
			name: "cross",
			req:  &MarginBorrowRepayRecordsRequest{Type: "REPAY", Asset: currency.LTC, StartTime: startTime, EndTime: endTime, Current: 1, Size: 10},
			exp: &MarginBorrowRepayRecordsResponse{
				Rows: []MarginBorrowRepayRecord{
					{
						Type:          "BNB_AUTO_REPAY",
						Amount:        14,
						Asset:         currency.LTC,
						Interest:      0.01866667,
						Principal:     13.98133333,
						Status:        "CONFIRMED",
						Timestamp:     types.Time(time.UnixMilli(1744150000000)),
						TransactionID: 2970933056,
					},
				},
				Total: 1,
			},
		},
		{
			name: "isolated",
			req:  &MarginBorrowRepayRecordsRequest{Type: "REPAY", Asset: currency.BTC, IsolatedSymbol: currency.NewBTCUSDT(), TransactionID: 2970933057},
			exp: &MarginBorrowRepayRecordsResponse{
				Rows: []MarginBorrowRepayRecord{
					{
						Type:           "MANUAL",
						IsolatedSymbol: "BTCUSDT",
						Amount:         0.001,
						Asset:          currency.BTC,
						Interest:       0.00000012,
						Principal:      0.00099988,
						Status:         "CONFIRMED",
						Timestamp:      types.Time(time.UnixMilli(1744160000000)),
						TransactionID:  2970933057,
					},
				},
				Total: 1,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetBorrowOrRepayRecordsInMarginAccount(t.Context(), tc.req)
			require.NoError(t, err, "GetBorrowOrRepayRecordsInMarginAccount must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetBorrowOrRepayRecordsInMarginAccount should decode every field")
				return
			}
			assert.NotNil(t, result, "GetBorrowOrRepayRecordsInMarginAccount should return a page")
		})
	}
}

func TestMarginAccountBorrowRepay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		req  *MarginAccountBorrowRepayRequest
		err  error
	}{
		{"nil request", nil, common.ErrNilPointer},
		{"empty asset", &MarginAccountBorrowRepayRequest{IsIsolated: true}, currency.ErrCurrencyCodeEmpty},
		{"isolated margin without a symbol", &MarginAccountBorrowRepayRequest{Asset: currency.BTC, IsIsolated: true}, currency.ErrCurrencyPairEmpty},
		{"zero amount", &MarginAccountBorrowRepayRequest{Asset: currency.BTC, IsIsolated: true, Symbol: currency.NewBTCUSDT()}, limits.ErrAmountBelowMin},
		{"negative amount", &MarginAccountBorrowRepayRequest{Asset: currency.BTC, IsIsolated: true, Symbol: currency.NewBTCUSDT(), Amount: -0.001, Type: BorrowRepayTypeRepay}, limits.ErrAmountBelowMin},
		{"empty type", &MarginAccountBorrowRepayRequest{Asset: currency.BTC, IsIsolated: true, Symbol: currency.NewBTCUSDT(), Amount: 0.001}, errLendingTypeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.MarginAccountBorrowRepay(t.Context(), tc.req)
			require.ErrorIs(t, err, tc.err, "MarginAccountBorrowRepay must return the expected error")
			assert.Nil(t, result, "MarginAccountBorrowRepay should return no transaction")
		})
	}
	for _, tc := range []struct {
		name   string
		req    *MarginAccountBorrowRepayRequest
		params url.Values
	}{
		{
			"cross margin borrow",
			&MarginAccountBorrowRepayRequest{Asset: currency.ETH, Amount: 0.1234, Type: BorrowRepayTypeBorrow},
			url.Values{"asset": {"ETH"}, "isIsolated": {"FALSE"}, "amount": {"0.1234"}, "type": {"BORROW"}},
		},
		{
			"cross margin repayment leaving out a symbol",
			&MarginAccountBorrowRepayRequest{Asset: currency.ETH, Symbol: currency.NewBTCUSDT(), Amount: 0.1234, Type: BorrowRepayTypeRepay},
			url.Values{"asset": {"ETH"}, "isIsolated": {"FALSE"}, "amount": {"0.1234"}, "type": {"REPAY"}},
		},
		{
			"cross margin borrow of the smallest BTC amount",
			&MarginAccountBorrowRepayRequest{Asset: currency.BTC, Amount: 0.00000001, Type: BorrowRepayTypeBorrow},
			url.Values{"asset": {"BTC"}, "isIsolated": {"FALSE"}, "amount": {"0.00000001"}, "type": {"BORROW"}},
		},
		{
			"cross margin borrow to eight decimals",
			&MarginAccountBorrowRepayRequest{Asset: currency.ETH, Amount: 1.23456789, Type: BorrowRepayTypeBorrow},
			url.Values{"asset": {"ETH"}, "isIsolated": {"FALSE"}, "amount": {"1.23456789"}, "type": {"BORROW"}},
		},
		{
			"isolated margin borrow",
			&MarginAccountBorrowRepayRequest{Asset: currency.BTC, IsIsolated: true, Symbol: currency.NewBTCUSDT(), Amount: 0.001, Type: BorrowRepayTypeBorrow},
			url.Values{"asset": {"BTC"}, "isIsolated": {"TRUE"}, "symbol": {"BTCUSDT"}, "amount": {"0.001"}, "type": {"BORROW"}},
		},
		{
			"isolated margin repayment in lower case",
			&MarginAccountBorrowRepayRequest{Asset: currency.NewCode("usdt"), IsIsolated: true, Symbol: currency.NewPairWithDelimiter("btc", "usdt", currency.UnderscoreDelimiter), Amount: 25.5, Type: BorrowRepayTypeRepay},
			url.Values{"asset": {"USDT"}, "isIsolated": {"TRUE"}, "symbol": {"BTCUSDT"}, "amount": {"25.5"}, "type": {"REPAY"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newSupplementaryRequestExchange(t, supplementaryRequest{exchange.RestSpotSupplementary, http.MethodPost, "/sapi/v1/margin/borrow-repay", tc.params, marginAccountBorrowRepayRate, `{"tranId":100000001}`})
			result, err := ex.MarginAccountBorrowRepay(t.Context(), tc.req)
			require.NoError(t, err, "MarginAccountBorrowRepay must not error")
			assert.Equal(t, &MarginAccountBorrowRepayResponse{TransactionID: 100000001}, result, "MarginAccountBorrowRepay should decode the transaction")
			assert.Equal(t, 1, sent(), "MarginAccountBorrowRepay should send one request")
		})
	}
	t.Run("isolated margin without a margin pair format", func(t *testing.T) {
		t.Parallel()
		ex, sent := newSupplementaryRequestExchange(t, supplementaryRequest{exchange.RestSpotSupplementary, http.MethodPost, "/sapi/v1/margin/borrow-repay", url.Values{}, marginAccountBorrowRepayRate, `{"tranId":100000001}`})
		ex.CurrencyPairs.Delete(asset.Margin)
		result, err := ex.MarginAccountBorrowRepay(t.Context(), &MarginAccountBorrowRepayRequest{Asset: currency.BTC, IsIsolated: true, Symbol: currency.NewBTCUSDT(), Amount: 0.001, Type: BorrowRepayTypeBorrow})
		require.ErrorIs(t, err, currency.ErrAssetNotFound, "MarginAccountBorrowRepay must return the error of a missing pair format")
		assert.Nil(t, result, "MarginAccountBorrowRepay should return no transaction")
		assert.Zero(t, sent(), "MarginAccountBorrowRepay should send no request")
	})
	for _, tc := range []struct {
		name string
		req  *MarginAccountBorrowRepayRequest
		exp  *MarginAccountBorrowRepayResponse
	}{
		{
			name: "cross",
			req:  &MarginAccountBorrowRepayRequest{Asset: currency.ETH, Amount: 0.1234, Type: "BORROW"},
			exp:  &MarginAccountBorrowRepayResponse{TransactionID: 100000001},
		},
		{
			name: "isolated",
			req:  &MarginAccountBorrowRepayRequest{Asset: currency.BTC, IsIsolated: true, Symbol: currency.NewBTCUSDT(), Amount: 0.001, Type: "BORROW"},
			exp:  &MarginAccountBorrowRepayResponse{TransactionID: 100000002},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			result, err := e.MarginAccountBorrowRepay(t.Context(), tc.req)
			require.NoError(t, err, "MarginAccountBorrowRepay must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "MarginAccountBorrowRepay should decode every field")
				return
			}
			assert.NotZero(t, result.TransactionID, "MarginAccountBorrowRepay should return a transaction ID")
		})
	}
}

func TestGetMarginInterestRateHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginInterestRateHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetMarginInterestRateHistory must reject a nil request")
	_, err = e.GetMarginInterestRateHistory(t.Context(), &MarginInterestRateHistoryRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetMarginInterestRateHistory must reject an empty asset")
	startTime, endTime := getTime()
	_, err = e.GetMarginInterestRateHistory(t.Context(), &MarginInterestRateHistoryRequest{Asset: currency.ETH, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetMarginInterestRateHistory must reject a start after the end")
	_, err = vipLevelZeroExchange(t, "/sapi/v1/margin/interestRateHistory").GetMarginInterestRateHistory(t.Context(), &MarginInterestRateHistoryRequest{Asset: currency.ETH, VIPLevel: new(uint64(0))})
	require.NoError(t, err, "GetMarginInterestRateHistory must not error for VIP level 0")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMarginInterestRateHistory(t.Context(), &MarginInterestRateHistoryRequest{Asset: currency.ETH, StartTime: startTime, EndTime: endTime})
	require.NoError(t, err, "GetMarginInterestRateHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []MarginInterestRateResponse{
			{
				Asset:             currency.ETH,
				DailyInterestRate: 0.00025,
				Timestamp:         types.Time(time.UnixMilli(1744156800000)),
				VIPLevel:          1,
			},
		}
		assert.Equal(t, exp, result, "GetMarginInterestRateHistory should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetMarginInterestRateHistory should return rates")
}

func TestGetMaxBorrow(t *testing.T) {
	t.Parallel()
	_, err := e.GetMaxBorrow(t.Context(), currency.EMPTYCODE, currency.NewBTCUSDT())
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetMaxBorrow must reject an empty asset")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMaxBorrow(t.Context(), currency.BTC, currency.NewBTCUSDT())
	require.NoError(t, err, "GetMaxBorrow must not error")
	if mockTests && !e.HTTPRecording {
		exp := &MarginMaxBorrowableResponse{
			Amount:      1.69248805,
			BorrowLimit: 60,
		}
		assert.Equal(t, exp, result, "GetMaxBorrow should decode every field")
		return
	}
	assert.NotNil(t, result, "GetMaxBorrow should return the maximum")
}

func TestGetCrossMarginCollateralRatio(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCrossMarginCollateralRatio(t.Context())
	require.NoError(t, err, "GetCrossMarginCollateralRatio must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CrossMarginCollateralRatioResponse{
			{
				Collaterals: []CrossMarginCollateral{
					{
						MaxUSDValue:  13000000,
						DiscountRate: 1,
					},
					{
						MinUSDValue:  13000000,
						MaxUSDValue:  20000000,
						DiscountRate: 0.975,
					},
				},
				AssetNames: []currency.Code{
					currency.NewCode("BNX"),
				},
			},
		}
		assert.Equal(t, exp, result, "GetCrossMarginCollateralRatio should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCrossMarginCollateralRatio should return ratios")
}

func TestGetAllCrossMarginPairs(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAllCrossMarginPairs(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "GetAllCrossMarginPairs must not error")
	if mockTests && !e.HTTPRecording {
		exp := []CrossMarginPairResponse{
			{
				Base:          currency.BTC,
				ID:            351637150141315840,
				IsBuyAllowed:  true,
				IsMarginTrade: true,
				IsSellAllowed: true,
				Quote:         currency.USDT,
				Symbol:        "BTCUSDT",
				DelistTime:    types.Time(time.Unix(1893456000, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetAllCrossMarginPairs should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetAllCrossMarginPairs should return pairs")
}

func TestGetAllIsolatedMarginSymbols(t *testing.T) {
	t.Parallel()
	testRequestFields(t, exactRequest{"GET sapi.test/sapi/v1/margin/isolated/allPairs?symbol=BTCUSDT", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetAllIsolatedMarginSymbols(ctx, currency.NewBTCUSDT())
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAllIsolatedMarginSymbols(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "GetAllIsolatedMarginSymbols must not error")
	if mockTests && !e.HTTPRecording {
		exp := []IsolatedMarginSymbolResponse{
			{
				Base:          currency.BNB,
				IsBuyAllowed:  true,
				IsMarginTrade: true,
				IsSellAllowed: true,
				Quote:         currency.BTC,
				Symbol:        "BNBBTC",
			},
			{
				Base:          currency.BTC,
				IsBuyAllowed:  true,
				IsMarginTrade: true,
				IsSellAllowed: true,
				Quote:         currency.USDT,
				Symbol:        "BTCUSDT",
			},
		}
		assert.Equal(t, exp, result, "GetAllIsolatedMarginSymbols should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetAllIsolatedMarginSymbols should return symbols")
}

func TestGetAllMarginAssets(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAllMarginAssets(t.Context(), currency.BTC)
	require.NoError(t, err, "GetAllMarginAssets must not error")
	if mockTests && !e.HTTPRecording {
		exp := []MarginAssetInfoResponse{
			{
				AssetFullName:  "Bitcoin",
				AssetName:      currency.BTC,
				IsBorrowable:   true,
				IsMortgageable: true,
				UserMinBorrow:  0.00001,
				UserMinRepay:   0.00001,
				DelistTime:     types.Time(time.Unix(1893456000, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetAllMarginAssets should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetAllMarginAssets should return assets")
}

func TestGetTokensOrSymbolsDelistSchedule(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetTokensOrSymbolsDelistSchedule(t.Context())
	require.NoError(t, err, "GetTokensOrSymbolsDelistSchedule must not error")
	if mockTests && !e.HTTPRecording {
		exp := []MarginDelistScheduleResponse{
			{
				DelistTime: types.Time(time.UnixMilli(1759276800000)),
				CrossMarginAssets: []currency.Code{
					currency.NewCode("ANT"),
					currency.NewCode("MDT"),
				},
				IsolatedMarginSymbols: []string{
					"ANTUSDT",
					"MDTUSDT",
				},
			},
		}
		assert.Equal(t, exp, result, "GetTokensOrSymbolsDelistSchedule should decode every field")
		return
	}
	assert.NotNil(t, result, "GetTokensOrSymbolsDelistSchedule should return a schedule")
}

func TestGetIsolatedMarginTierData(t *testing.T) {
	t.Parallel()
	_, err := e.GetIsolatedMarginTierData(t.Context(), currency.EMPTYPAIR, 10)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetIsolatedMarginTierData must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetIsolatedMarginTierData(t.Context(), currency.NewBTCUSDT(), 10)
	require.NoError(t, err, "GetIsolatedMarginTierData must not error")
	if mockTests && !e.HTTPRecording {
		exp := []IsolatedMarginTierResponse{
			{
				Symbol:                  "BTCUSDT",
				Tier:                    10,
				EffectiveMultiple:       2,
				InitialRiskRatio:        2,
				LiquidationRiskRatio:    1.9,
				BaseAssetMaxBorrowable:  400,
				QuoteAssetMaxBorrowable: 30000000,
			},
		}
		assert.Equal(t, exp, result, "GetIsolatedMarginTierData should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetIsolatedMarginTierData should return tiers")
}

func TestGetMarginAvailableInventory(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginAvailableInventory(t.Context(), "")
	require.ErrorIs(t, err, margin.ErrInvalidMarginType, "GetMarginAvailableInventory must reject an empty margin type")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMarginAvailableInventory(t.Context(), "ISOLATED")
	require.NoError(t, err, "GetMarginAvailableInventory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &MarginAvailableInventoryResponse{
			Assets: map[currency.Code]types.Number{
				currency.BTC:  2.5,
				currency.USDT: 1500000,
			},
			UpdateTime: types.Time(time.Unix(1744190254, 0)),
		}
		assert.Equal(t, exp, result, "GetMarginAvailableInventory should decode every field")
		return
	}
	assert.NotEmpty(t, result.Assets, "GetMarginAvailableInventory should return assets")
}

func TestGetMarginPriceIndex(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginPriceIndex(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetMarginPriceIndex must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMarginPriceIndex(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "GetMarginPriceIndex must not error")
	if mockTests && !e.HTTPRecording {
		exp := &MarginPriceIndexResponse{
			CalculationTime: types.Time(time.UnixMilli(1744190254000)),
			Price:           76312.21,
			Symbol:          "BTCUSDT",
		}
		assert.Equal(t, exp, result, "GetMarginPriceIndex should decode every field")
		return
	}
	assert.Positive(t, result.Price.Float64(), "GetMarginPriceIndex should return a price")
}

func TestKeepaliveMarginUserDataStream(t *testing.T) {
	t.Parallel()
	if e.HTTPRecording {
		t.Skip("recording would write the account's listen key into the fixtures")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if !mockTests {
		// Keeps the close tests from invalidating the listen key between its start and keepalive
		liveListenKeys.RLock()
		defer liveListenKeys.RUnlock()
		_, err := e.StartMarginUserDataStream(t.Context())
		require.NoError(t, err, "StartMarginUserDataStream must not error")
	}
	assert.NoError(t, e.KeepaliveMarginUserDataStream(t.Context()), "KeepaliveMarginUserDataStream should not error")
}

func TestStartMarginUserDataStream(t *testing.T) {
	t.Parallel()
	if e.HTTPRecording {
		t.Skip("recording would write the account's listen key into the fixtures")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.StartMarginUserDataStream(t.Context())
	require.NoError(t, err, "StartMarginUserDataStream must not error")
	if mockTests {
		exp := &MarginListenKeyResponse{ListenKey: testMarginListenKey}
		assert.Equal(t, exp, result, "StartMarginUserDataStream should decode every field")
		return
	}
	assert.NotEmpty(t, result.ListenKey, "StartMarginUserDataStream should return a listen key")
}

func TestCloseMarginUserDataStream(t *testing.T) {
	t.Parallel()
	t.Run("closes the v2 listen key", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int32
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			assert.Equal(t, http.MethodDelete+" /sapi/v2/margin/listen-key", r.Method+" "+r.URL.Path, "CloseMarginUserDataStream should close the v2 listen key")
			assert.Equal(t, "listen-key.test", r.Host, "CloseMarginUserDataStream should be sent to the spot supplementary endpoint")
			assert.Equal(t, "test-key", r.Header.Get("X-MBX-APIKEY"), "CloseMarginUserDataStream should send the API key")
			_, err := w.Write([]byte(`{}`))
			assert.NoError(t, err, "Write should not error")
		})
		require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpotSupplementary.String(), "http://listen-key.test"), "SetRunningURL must not error")
		require.NoError(t, ex.CloseMarginUserDataStream(t.Context()), "CloseMarginUserDataStream must not error")
		assert.Equal(t, int32(1), requests.Load(), "CloseMarginUserDataStream should send one request")
	})
	t.Run("closes the stream", func(t *testing.T) {
		t.Parallel()
		// Closing invalidates the listen key every client of the account shares
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		if !mockTests {
			liveListenKeys.Lock()
			defer liveListenKeys.Unlock()
		}
		assert.NoError(t, e.CloseMarginUserDataStream(t.Context()), "CloseMarginUserDataStream should not error")
	})
}

func TestGetForceLiquidationRecord(t *testing.T) {
	t.Parallel()
	_, err := e.GetForceLiquidationRecord(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetForceLiquidationRecord must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetForceLiquidationRecord(t.Context(), &ForceLiquidationRecordRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetForceLiquidationRecord must reject a start after the end")

	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/margin/forceLiquidationRec?current=2&isolatedSymbol=BTCUSDT&size=12", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetForceLiquidationRecord(ctx, &ForceLiquidationRecordRequest{IsolatedSymbol: currency.NewBTCUSDT(), Current: 2, Size: 12})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetForceLiquidationRecord(t.Context(), &ForceLiquidationRecordRequest{StartTime: startTime, EndTime: endTime, IsolatedSymbol: currency.NewBTCUSDT(), Size: 12})
	require.NoError(t, err, "GetForceLiquidationRecord must not error")
	if mockTests && !e.HTTPRecording {
		exp := &ForceLiquidationRecordResponse{
			Rows: []ForceLiquidationRecord{
				{
					AveragePrice:     76000.5,
					ExecutedQuantity: 0.005,
					OrderID:          180015097,
					Price:            75900,
					Quantity:         0.005,
					Side:             "SELL",
					Symbol:           "BTCUSDT",
					TimeInForce:      "IOC",
					IsIsolated:       true,
					UpdatedTime:      types.Time(time.UnixMilli(1744150000000)),
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetForceLiquidationRecord should decode every field")
		return
	}
	assert.NotNil(t, result, "GetForceLiquidationRecord should return a page")
}

func TestGetSmallLiabilityExchangeCoinList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSmallLiabilityExchangeCoinList(t.Context())
	require.NoError(t, err, "GetSmallLiabilityExchangeCoinList must not error")
	if mockTests && !e.HTTPRecording {
		exp := []SmallLiabilityExchangeCoinResponse{
			{
				Asset:             currency.ETH,
				Interest:          0.00083334,
				Principal:         0.001,
				LiabilityAsset:    currency.USDT,
				LiabilityQuantity: 0.3552,
			},
		}
		assert.Equal(t, exp, result, "GetSmallLiabilityExchangeCoinList should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSmallLiabilityExchangeCoinList should return a list")
}

func TestMarginSmallLiabilityExchange(t *testing.T) {
	t.Parallel()
	err := e.MarginSmallLiabilityExchange(t.Context(), nil)
	require.ErrorIs(t, err, errEmptyCurrencyCodes, "MarginSmallLiabilityExchange must reject empty asset names")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	err = e.MarginSmallLiabilityExchange(t.Context(), []currency.Code{currency.BTC, currency.ETH})
	assert.NoError(t, err, "MarginSmallLiabilityExchange should not error")
}

func TestGetSmallLiabilityExchangeHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetSmallLiabilityExchangeHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSmallLiabilityExchangeHistory must reject a nil request")
	_, err = e.GetSmallLiabilityExchangeHistory(t.Context(), &SmallLiabilityExchangeHistoryRequest{Size: 10})
	require.ErrorIs(t, err, errPageNumberRequired, "GetSmallLiabilityExchangeHistory must reject a zero page number")
	_, err = e.GetSmallLiabilityExchangeHistory(t.Context(), &SmallLiabilityExchangeHistoryRequest{Current: 1})
	require.ErrorIs(t, err, errPageSizeRequired, "GetSmallLiabilityExchangeHistory must reject a zero page size")
	startTime, endTime := getTime()
	_, err = e.GetSmallLiabilityExchangeHistory(t.Context(), &SmallLiabilityExchangeHistoryRequest{Current: 1, Size: 10, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetSmallLiabilityExchangeHistory must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSmallLiabilityExchangeHistory(t.Context(), &SmallLiabilityExchangeHistoryRequest{Current: 1, Size: 10, StartTime: startTime, EndTime: endTime})
	require.NoError(t, err, "GetSmallLiabilityExchangeHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SmallLiabilityExchangeHistoryResponse{
			Total: 1,
			Rows: []SmallLiabilityExchangeRecord{
				{
					Asset:        currency.ETH,
					Amount:       0.00083434,
					TargetAsset:  currency.USDT,
					TargetAmount: 1.37576819,
					BusinessType: "EXCHANGE_SMALL_LIABILITY",
					Timestamp:    types.Time(time.UnixMilli(1744150000000)),
				},
			},
		}
		assert.Equal(t, exp, result, "GetSmallLiabilityExchangeHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSmallLiabilityExchangeHistory should return a page")
}

func TestGetMarginAccountsOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginAccountsOpenOrders(t.Context(), currency.EMPTYPAIR, true)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetMarginAccountsOpenOrders must reject isolated margin without a symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMarginAccountsOpenOrders(t.Context(), currency.NewBTCUSDT(), true)
	require.NoError(t, err, "GetMarginAccountsOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []MarginTradeOrderResponse{
			{
				ClientOrderID:           "qhcZw71gAkCCTv0t0k8LUK",
				CumulativeQuoteQuantity: 7.6005,
				ExecutedQuantity:        0.0001,
				IcebergQuantity:         0.0001,
				IsWorking:               true,
				OrderID:                 211842552,
				OriginalQuantity:        0.0003,
				Price:                   76005,
				Side:                    "SELL",
				Status:                  "PARTIALLY_FILLED",
				StopPrice:               76000,
				Symbol:                  "BTCUSDT",
				IsIsolated:              true,
				Time:                    types.Time(time.UnixMilli(1744150000000)),
				TimeInForce:             "GTC",
				Type:                    "TAKE_PROFIT_LIMIT",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				UpdateTime:              types.Time(time.UnixMilli(1744150100000)),
			},
		}
		assert.Equal(t, exp, result, "GetMarginAccountsOpenOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetMarginAccountsOpenOrders should return a list")
}

func TestCancelAllOpenMarginAccountOrdersOnSymbol(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllOpenMarginAccountOrdersOnSymbol(t.Context(), currency.EMPTYPAIR, true)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelAllOpenMarginAccountOrdersOnSymbol must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelAllOpenMarginAccountOrdersOnSymbol(t.Context(), currency.NewBTCUSDT(), true)
	require.NoError(t, err, "CancelAllOpenMarginAccountOrdersOnSymbol must not error")
	if mockTests && !e.HTTPRecording {
		exp := []MarginCancelledOrderResponse{
			{
				Symbol:                  "BTCUSDT",
				IsIsolated:              true,
				OriginalClientOrderID:   "E6APeyTJvkMvLMYMqu1KQ4",
				OrderID:                 11,
				OrderListID:             -1,
				ClientOrderID:           "pXLV6Hz6mprAcVYpVMTGgx",
				Price:                   70000,
				OriginalQuantity:        0.001,
				ExecutedQuantity:        0.0002,
				CumulativeQuoteQuantity: 14,
				Status:                  "CANCELED",
				TimeInForce:             "GTC",
				Type:                    "LIMIT",
				Side:                    "BUY",
				SelfTradePreventionMode: "NONE",
			},
			{
				Symbol:            "BTCUSDT",
				IsIsolated:        true,
				OrderListID:       1929,
				ContingencyType:   "OCO",
				ListStatusType:    "ALL_DONE",
				ListOrderStatus:   "ALL_DONE",
				ListClientOrderID: "2inzWQdDvZLHbbAmAozX2N",
				TransactionTime:   types.Time(time.UnixMilli(1744150000000)),
				Orders: []MarginOrderListOrder{
					{
						Symbol:        "BTCUSDT",
						OrderID:       20,
						ClientOrderID: "CwOOIPHSmYywx6jZX77TdL",
					},
					{
						Symbol:        "BTCUSDT",
						OrderID:       21,
						ClientOrderID: "461cPg51vQjV3zIMOXNz39",
					},
				},
				OrderReports: []MarginCancelledOrderReport{
					{
						Symbol:                  "BTCUSDT",
						OriginalClientOrderID:   "CwOOIPHSmYywx6jZX77TdL",
						OrderID:                 20,
						OrderListID:             1929,
						ClientOrderID:           "g6gwSwpWa6GQVmZ7iQqfWS",
						Price:                   80000,
						OriginalQuantity:        0.001,
						ExecutedQuantity:        0.0001,
						CumulativeQuoteQuantity: 8,
						Status:                  "CANCELED",
						TimeInForce:             "GTC",
						Type:                    "STOP_LOSS_LIMIT",
						Side:                    "BUY",
						StopPrice:               79900,
						IcebergQuantity:         0.0005,
					},
					{
						Symbol:                "BTCUSDT",
						OriginalClientOrderID: "461cPg51vQjV3zIMOXNz39",
						OrderID:               21,
						OrderListID:           1929,
						ClientOrderID:         "g6gwSwpWa6GQVmZ7iQqfWS",
						Price:                 70000,
						OriginalQuantity:      0.001,
						Status:                "CANCELED",
						TimeInForce:           "GTC",
						Type:                  "LIMIT_MAKER",
						Side:                  "BUY",
					},
				},
			},
		}
		assert.Equal(t, exp, result, "CancelAllOpenMarginAccountOrdersOnSymbol should decode every field")
		return
	}
	assert.NotNil(t, result, "CancelAllOpenMarginAccountOrdersOnSymbol should return the cancelled orders")
}

func TestGetMarginAccountOneCancelsTheOtherOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginAccountOneCancelsTheOtherOrder(t.Context(), currency.NewBTCUSDT(), true, 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetMarginAccountOneCancelsTheOtherOrder must reject a request naming no order list")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMarginAccountOneCancelsTheOtherOrder(t.Context(), currency.NewBTCUSDT(), true, 0, "12345")
	require.NoError(t, err, "GetMarginAccountOneCancelsTheOtherOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &MarginOrderListResponse{
			OrderListID:       27,
			ContingencyType:   "OCO",
			ListStatusType:    "EXEC_STARTED",
			ListOrderStatus:   "EXECUTING",
			ListClientOrderID: "12345",
			TransactionTime:   types.Time(time.UnixMilli(1744150000000)),
			Symbol:            "BTCUSDT",
			IsIsolated:        true,
			Orders: []MarginOrderListOrder{
				{
					Symbol:        "BTCUSDT",
					OrderID:       4,
					ClientOrderID: "qD1gy3kc3Gx0rihm9Y3xwS",
				},
				{
					Symbol:        "BTCUSDT",
					OrderID:       5,
					ClientOrderID: "ARzZ9I00CPM8i3NhmU9Ega",
				},
			},
		}
		assert.Equal(t, exp, result, "GetMarginAccountOneCancelsTheOtherOrder should decode every field")
		return
	}
	assert.NotNil(t, result, "GetMarginAccountOneCancelsTheOtherOrder should return an order list")
}

func TestCancelMarginAccountOneCancelsTheOtherOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelMarginAccountOneCancelsTheOtherOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelMarginAccountOneCancelsTheOtherOrder must reject a nil request")
	_, err = e.CancelMarginAccountOneCancelsTheOtherOrder(t.Context(), &MarginOneCancelsTheOtherCancelRequest{ListClientOrderID: "12345678"})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelMarginAccountOneCancelsTheOtherOrder must reject an empty symbol")
	_, err = e.CancelMarginAccountOneCancelsTheOtherOrder(t.Context(), &MarginOneCancelsTheOtherCancelRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelMarginAccountOneCancelsTheOtherOrder must reject a request naming no order list")

	testRequestFields(t, exactRequest{"signed DELETE sapi.test/sapi/v1/margin/orderList?listClientOrderId=list-1&newClientOrderId=cancel-1&orderListId=678&symbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.CancelMarginAccountOneCancelsTheOtherOrder(ctx, &MarginOneCancelsTheOtherCancelRequest{Symbol: currency.NewBTCUSDT(), OrderListID: 678, ListClientOrderID: "list-1", NewClientOrderID: "cancel-1"})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelMarginAccountOneCancelsTheOtherOrder(t.Context(), &MarginOneCancelsTheOtherCancelRequest{Symbol: currency.NewBTCUSDT(), IsIsolated: true, ListClientOrderID: "12345678"})
	require.NoError(t, err, "CancelMarginAccountOneCancelsTheOtherOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &MarginOneCancelsTheOtherCancelResponse{
			OrderListID:       1,
			ContingencyType:   "OCO",
			ListStatusType:    "ALL_DONE",
			ListOrderStatus:   "ALL_DONE",
			ListClientOrderID: "12345678",
			TransactionTime:   types.Time(time.UnixMilli(1744150000000)),
			Symbol:            "BTCUSDT",
			IsIsolated:        true,
			Orders: []MarginOrderListOrder{
				{
					Symbol:        "BTCUSDT",
					OrderID:       2,
					ClientOrderID: "pO9ufTiFGg3nw2fOdgeOXa",
				},
				{
					Symbol:        "BTCUSDT",
					OrderID:       3,
					ClientOrderID: "TXOvglzXuaubXAaENpaRCB",
				},
			},
			OrderReports: []MarginOneCancelsTheOtherCancelReport{
				{
					Symbol:                  "BTCUSDT",
					OriginalClientOrderID:   "pO9ufTiFGg3nw2fOdgeOXa",
					OrderID:                 2,
					OrderListID:             1,
					ClientOrderID:           "unfWT8ig8i0uj6lPuYLez6",
					Price:                   60000,
					OriginalQuantity:        0.001,
					ExecutedQuantity:        0.0002,
					CumulativeQuoteQuantity: 12,
					Status:                  "CANCELED",
					TimeInForce:             "GTC",
					Type:                    "STOP_LOSS_LIMIT",
					Side:                    "SELL",
					StopPrice:               60100,
					SelfTradePreventionMode: "NONE",
				},
				{
					Symbol:                  "BTCUSDT",
					OriginalClientOrderID:   "TXOvglzXuaubXAaENpaRCB",
					OrderID:                 3,
					OrderListID:             1,
					ClientOrderID:           "unfWT8ig8i0uj6lPuYLez6",
					Price:                   70000,
					OriginalQuantity:        0.001,
					Status:                  "CANCELED",
					TimeInForce:             "GTC",
					Type:                    "LIMIT_MAKER",
					Side:                    "SELL",
					SelfTradePreventionMode: "NONE",
				},
			},
		}
		assert.Equal(t, exp, result, "CancelMarginAccountOneCancelsTheOtherOrder should decode every field")
		return
	}
	assert.NotNil(t, result, "CancelMarginAccountOneCancelsTheOtherOrder should return the cancelled order list")
}

func TestGetMarginAccountsOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginAccountsOrder(t.Context(), currency.EMPTYPAIR, true, 112233424, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetMarginAccountsOrder must reject an empty symbol")
	_, err = e.GetMarginAccountsOrder(t.Context(), currency.NewBTCUSDT(), true, 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetMarginAccountsOrder must reject a missing order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMarginAccountsOrder(t.Context(), currency.NewBTCUSDT(), true, 112233424, "")
	require.NoError(t, err, "GetMarginAccountsOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &MarginTradeOrderResponse{
			ClientOrderID:           "ZwfQzuDIGpceVhKW5DvCmO",
			CumulativeQuoteQuantity: 15.16,
			ExecutedQuantity:        0.0002,
			IcebergQuantity:         0.0001,
			IsWorking:               true,
			OrderID:                 112233424,
			OriginalQuantity:        0.0005,
			Price:                   75800,
			Side:                    "SELL",
			Status:                  "PARTIALLY_FILLED",
			StopPrice:               75900,
			Symbol:                  "BTCUSDT",
			IsIsolated:              true,
			Time:                    types.Time(time.UnixMilli(1744150000000)),
			TimeInForce:             "GTC",
			Type:                    "STOP_LOSS_LIMIT",
			SelfTradePreventionMode: "EXPIRE_TAKER",
			UpdateTime:              types.Time(time.UnixMilli(1744150500000)),
		}
		assert.Equal(t, exp, result, "GetMarginAccountsOrder should decode every field")
		return
	}
	assert.NotNil(t, result, "GetMarginAccountsOrder should return the order")
}

func TestPostMarginAccountOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PostMarginAccountOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "PostMarginAccountOrder must reject a nil request")
	req := &MarginAccountOrderRequest{}
	_, err = e.PostMarginAccountOrder(t.Context(), req)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "PostMarginAccountOrder must reject an empty symbol")
	req.Symbol = currency.NewBTCUSDT()
	_, err = e.PostMarginAccountOrder(t.Context(), req)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "PostMarginAccountOrder must reject an empty side")
	req.Side = SideBuy
	_, err = e.PostMarginAccountOrder(t.Context(), req)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "PostMarginAccountOrder must reject an empty order type")

	testRequestFields(t, exactRequest{"signed POST sapi.test/sapi/v1/margin/order?autoRepayAtCancel=true&icebergQty=0.001&price=65000&quantity=0.01&side=SELL&symbol=BTCUSDT&timeInForce=GTC&trailingDelta=100&type=STOP_LOSS_LIMIT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.PostMarginAccountOrder(ctx, &MarginAccountOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideSell, OrderType: OrderTypeStopLossLimit, Quantity: 0.01, Price: 65000, IcebergQuantity: 0.001, TimeInForce: TimeInForceGoodTillCancel, TrailingDeltaInBasisPoints: 100, AutoRepayAtCancel: new(true)})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.PostMarginAccountOrder(t.Context(), &MarginAccountOrderRequest{
		Symbol:                  currency.NewBTCUSDT(),
		IsIsolated:              true,
		Side:                    SideBuy,
		OrderType:               OrderTypeLimit,
		Quantity:                0.001,
		Price:                   65982.53,
		NewClientOrderID:        "E156O3KP4gOif65bjuUK5V",
		NewOrderResponseType:    "FULL",
		SideEffectType:          "MARGIN_BUY",
		TimeInForce:             TimeInForceGoodTillCancel,
		SelfTradePreventionMode: "EXPIRE_MAKER",
		AutoRepayAtCancel:       new(bool),
	})
	require.NoError(t, err, "PostMarginAccountOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &MarginAccountNewOrderResponse{
			Symbol:                  "BTCUSDT",
			OrderID:                 26769564559,
			ClientOrderID:           "E156O3KP4gOif65bjuUK5V",
			IsIsolated:              true,
			TransactTime:            types.Time(time.UnixMilli(1744150000000)),
			Price:                   65982.53,
			OriginalQuantity:        0.001,
			ExecutedQuantity:        0.001,
			CumulativeQuoteQuantity: 65.98253,
			Status:                  "FILLED",
			TimeInForce:             "GTC",
			Type:                    "LIMIT",
			Side:                    "BUY",
			SelfTradePreventionMode: "EXPIRE_MAKER",
			MarginBuyBorrowAmount:   5,
			MarginBuyBorrowAsset:    currency.USDT,
			Fills: []MarginOrderFill{
				{
					Price:           65982.53,
					Quantity:        0.001,
					Commission:      0.000001,
					CommissionAsset: currency.BTC,
					TradeID:         3570680726,
				},
			},
		}
		assert.Equal(t, exp, result, "PostMarginAccountOrder should decode every field")
		return
	}
	assert.NotZero(t, result.OrderID, "PostMarginAccountOrder should return an order ID")
}

func TestCancelMarginAccountOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelMarginAccountOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelMarginAccountOrder must reject a nil request")
	_, err = e.CancelMarginAccountOrder(t.Context(), &MarginOrderCancelRequest{OrderID: 12314234})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelMarginAccountOrder must reject an empty symbol")
	_, err = e.CancelMarginAccountOrder(t.Context(), &MarginOrderCancelRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelMarginAccountOrder must reject a missing order ID")

	testRequestFields(t, exactRequest{"signed DELETE sapi.test/sapi/v1/margin/order?newClientOrderId=cancel-1&orderId=678&origClientOrderId=order-1&symbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.CancelMarginAccountOrder(ctx, &MarginOrderCancelRequest{Symbol: currency.NewBTCUSDT(), OrderID: 678, OriginalClientOrderID: "order-1", NewClientOrderID: "cancel-1"})
	})
	testRequestFields(t, exactRequest{"signed DELETE sapi.test/sapi/v1/margin/order?origClientOrderId=order-1&symbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.CancelMarginAccountOrder(ctx, &MarginOrderCancelRequest{Symbol: currency.NewBTCUSDT(), OriginalClientOrderID: "order-1"})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelMarginAccountOrder(t.Context(), &MarginOrderCancelRequest{Symbol: currency.NewBTCUSDT(), IsIsolated: true, OrderID: 12314234})
	require.NoError(t, err, "CancelMarginAccountOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &MarginOrderCancelResponse{
			Symbol:                  "BTCUSDT",
			OrderID:                 12314234,
			OriginalClientOrderID:   "myOrder1",
			ClientOrderID:           "cancelMyOrder1",
			Price:                   76000,
			OriginalQuantity:        0.001,
			ExecutedQuantity:        0.0008,
			CumulativeQuoteQuantity: 60.8,
			Status:                  "CANCELED",
			TimeInForce:             "GTC",
			Type:                    "LIMIT",
			Side:                    "SELL",
			IsIsolated:              true,
		}
		assert.Equal(t, exp, result, "CancelMarginAccountOrder should decode every field")
		return
	}
	assert.NotNil(t, result, "CancelMarginAccountOrder should return the cancelled order")
}

func TestNewMarginAccountOneCancelsTheOtherOrder(t *testing.T) {
	t.Parallel()
	_, err := e.NewMarginAccountOneCancelsTheOtherOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "NewMarginAccountOneCancelsTheOtherOrder must reject a nil request")
	req := &MarginOneCancelsTheOtherOrderRequest{IsIsolated: true}
	_, err = e.NewMarginAccountOneCancelsTheOtherOrder(t.Context(), req)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "NewMarginAccountOneCancelsTheOtherOrder must reject an empty symbol")
	req.Symbol = currency.NewBTCUSDT()
	_, err = e.NewMarginAccountOneCancelsTheOtherOrder(t.Context(), req)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "NewMarginAccountOneCancelsTheOtherOrder must reject an empty side")
	req.Side = SideSell
	_, err = e.NewMarginAccountOneCancelsTheOtherOrder(t.Context(), req)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "NewMarginAccountOneCancelsTheOtherOrder must reject a zero quantity")
	req.Quantity, req.StopPrice = 0.001, 60000
	_, err = e.NewMarginAccountOneCancelsTheOtherOrder(t.Context(), req)
	require.ErrorIs(t, err, limits.ErrPriceBelowMin, "NewMarginAccountOneCancelsTheOtherOrder must reject a zero price")
	req.Price, req.StopPrice = 70000, 0
	_, err = e.NewMarginAccountOneCancelsTheOtherOrder(t.Context(), req)
	require.ErrorIs(t, err, limits.ErrPriceBelowMin, "NewMarginAccountOneCancelsTheOtherOrder must reject a zero stop price")
	req.StopPrice = 60000
	req.StopLimitPrice = 59900
	_, err = e.NewMarginAccountOneCancelsTheOtherOrder(t.Context(), req)
	require.ErrorIs(t, err, order.ErrInvalidTimeInForce, "NewMarginAccountOneCancelsTheOtherOrder must reject a stop limit price without a time in force")

	testRequestFields(t, exactRequest{"signed POST sapi.test/sapi/v1/margin/order/oco?autoRepayAtCancel=true&limitClientOrderId=limit-1&limitIcebergQty=0.001&listClientOrderId=list-1&price=70000&quantity=0.01&selfTradePreventionMode=EXPIRE_MAKER&side=SELL&sideEffectType=MARGIN_BUY&stopClientOrderId=stop-1&stopIcebergQty=0.002&stopLimitPrice=59900&stopLimitTimeInForce=GTC&stopPrice=60000&symbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.NewMarginAccountOneCancelsTheOtherOrder(ctx, &MarginOneCancelsTheOtherOrderRequest{
			Symbol: currency.NewBTCUSDT(), Side: SideSell, Quantity: 0.01, ListClientOrderID: "list-1", SideEffectType: SideEffectTypeMarginBuy, SelfTradePreventionMode: "EXPIRE_MAKER", AutoRepayAtCancel: new(true),
			LimitClientOrderID: "limit-1", Price: 70000, LimitIcebergQuantity: 0.001,
			StopClientOrderID: "stop-1", StopPrice: 60000, StopLimitPrice: 59900, StopIcebergQuantity: 0.002, StopLimitTimeInForce: TimeInForceGoodTillCancel,
		})
	})
	testRequestFields(t, exactRequest{"signed POST sapi.test/sapi/v1/margin/order/oco?limitClientOrderId=limit-1&limitIcebergQty=10&price=0.6&quantity=100&side=SELL&stopPrice=0.5&symbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.NewMarginAccountOneCancelsTheOtherOrder(ctx, &MarginOneCancelsTheOtherOrderRequest{
			Symbol: currency.NewBTCUSDT(), Side: SideSell, Quantity: 100, LimitClientOrderID: "limit-1", Price: 0.6, LimitIcebergQuantity: 10, StopPrice: 0.5,
		})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.NewMarginAccountOneCancelsTheOtherOrder(t.Context(), &MarginOneCancelsTheOtherOrderRequest{
		Symbol:               currency.NewBTCUSDT(),
		IsIsolated:           true,
		ListClientOrderID:    "JYVpp3F0f5CAG15DhtrqLp",
		Side:                 SideSell,
		Quantity:             0.001,
		Price:                70000,
		StopPrice:            60000,
		StopLimitPrice:       59900,
		StopLimitTimeInForce: TimeInForceGoodTillCancel,
		NewOrderResponseType: "FULL",
		SideEffectType:       "MARGIN_BUY",
	})
	require.NoError(t, err, "NewMarginAccountOneCancelsTheOtherOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &MarginOneCancelsTheOtherOrderResponse{
			OrderListID:           2,
			ContingencyType:       "OCO",
			ListStatusType:        "EXEC_STARTED",
			ListOrderStatus:       "EXECUTING",
			ListClientOrderID:     "JYVpp3F0f5CAG15DhtrqLp",
			TransactionTime:       types.Time(time.UnixMilli(1744150000000)),
			Symbol:                "BTCUSDT",
			MarginBuyBorrowAmount: 0.001,
			MarginBuyBorrowAsset:  currency.BTC,
			IsIsolated:            true,
			Orders: []MarginOrderListOrder{
				{
					Symbol:        "BTCUSDT",
					OrderID:       4,
					ClientOrderID: "Kk7sqHb9J6mJWTMDVW7Vos",
				},
				{
					Symbol:        "BTCUSDT",
					OrderID:       5,
					ClientOrderID: "xTXKaGYd4bluPVp78IVRvl",
				},
			},
			OrderReports: []MarginOneCancelsTheOtherOrderReport{
				{
					Symbol:                  "BTCUSDT",
					OrderID:                 4,
					OrderListID:             2,
					ClientOrderID:           "Kk7sqHb9J6mJWTMDVW7Vos",
					TransactTime:            types.Time(time.UnixMilli(1744150000000)),
					Price:                   59900,
					OriginalQuantity:        0.001,
					Status:                  "NEW",
					TimeInForce:             "GTC",
					Type:                    "STOP_LOSS_LIMIT",
					Side:                    "SELL",
					StopPrice:               60000,
					SelfTradePreventionMode: "NONE",
				},
				{
					Symbol:                  "BTCUSDT",
					OrderID:                 5,
					OrderListID:             2,
					ClientOrderID:           "xTXKaGYd4bluPVp78IVRvl",
					TransactTime:            types.Time(time.UnixMilli(1744150000000)),
					Price:                   70000,
					OriginalQuantity:        0.001,
					ExecutedQuantity:        0.0001,
					CumulativeQuoteQuantity: 7,
					Status:                  "PARTIALLY_FILLED",
					TimeInForce:             "GTC",
					Type:                    "LIMIT_MAKER",
					Side:                    "SELL",
					SelfTradePreventionMode: "NONE",
				},
			},
		}
		assert.Equal(t, exp, result, "NewMarginAccountOneCancelsTheOtherOrder should decode every field")
		return
	}
	assert.NotNil(t, result, "NewMarginAccountOneCancelsTheOtherOrder should return the order list")
}

func TestMarginManualLiquidation(t *testing.T) {
	t.Parallel()
	_, err := e.MarginManualLiquidation(t.Context(), "", currency.EMPTYPAIR)
	require.ErrorIs(t, err, margin.ErrInvalidMarginType, "MarginManualLiquidation must reject an empty margin type")
	_, err = e.MarginManualLiquidation(t.Context(), "ISOLATED", currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "MarginManualLiquidation must reject isolated margin without a symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	for _, tc := range []struct {
		marginType MarginAccountType
		symbol     currency.Pair
		exp        *MarginManualLiquidationResponse
	}{
		{
			marginType: "MARGIN",
			exp: &MarginManualLiquidationResponse{
				Asset:             currency.ETH,
				Interest:          0.00083334,
				Principal:         0.001,
				LiabilityAsset:    currency.USDT,
				LiabilityQuantity: 0.3552,
			},
		},
		{
			marginType: "ISOLATED",
			symbol:     currency.NewBTCUSDT(),
			exp: &MarginManualLiquidationResponse{
				Asset:             currency.BTC,
				Interest:          0.00000123,
				Principal:         0.0001,
				LiabilityAsset:    currency.USDT,
				LiabilityQuantity: 7.6,
			},
		},
	} {
		t.Run(string(tc.marginType), func(t *testing.T) {
			t.Parallel()
			result, err := e.MarginManualLiquidation(t.Context(), tc.marginType, tc.symbol)
			require.NoError(t, err, "MarginManualLiquidation must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "MarginManualLiquidation should decode every field")
				return
			}
			assert.NotNil(t, result, "MarginManualLiquidation should return the repaid liability")
		})
	}
}

func TestGetCurrentMarginOrderCountUsage(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCurrentMarginOrderCountUsage(t.Context(), currency.NewBTCUSDT(), true)
	require.NoError(t, err, "GetCurrentMarginOrderCountUsage must not error")
	if mockTests && !e.HTTPRecording {
		exp := []MarginOrderCountUsageResponse{
			{
				RateLimitType:  "ORDERS",
				Interval:       "SECOND",
				IntervalNumber: 10,
				Limit:          10000,
				Count:          2,
			},
			{
				RateLimitType:  "ORDERS",
				Interval:       "DAY",
				IntervalNumber: 1,
				Limit:          20000,
				Count:          15,
			},
		}
		assert.Equal(t, exp, result, "GetCurrentMarginOrderCountUsage should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetCurrentMarginOrderCountUsage should return usage")
}

func TestGetMarginAccountAllOneCancelsTheOtherOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginAccountAllOneCancelsTheOtherOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetMarginAccountAllOneCancelsTheOtherOrders must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetMarginAccountAllOneCancelsTheOtherOrders(t.Context(), &MarginAccountAllOneCancelsTheOtherOrdersRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetMarginAccountAllOneCancelsTheOtherOrders must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMarginAccountAllOneCancelsTheOtherOrders(t.Context(), &MarginAccountAllOneCancelsTheOtherOrdersRequest{IsIsolated: true, Symbol: currency.NewBTCUSDT(), StartTime: startTime, EndTime: endTime, Limit: 12})
	require.NoError(t, err, "GetMarginAccountAllOneCancelsTheOtherOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []MarginOrderListResponse{
			{
				OrderListID:       29,
				ContingencyType:   "OCO",
				ListStatusType:    "EXEC_STARTED",
				ListOrderStatus:   "EXECUTING",
				ListClientOrderID: "amEEAXryFzFwYF1FeRpUoZ",
				TransactionTime:   types.Time(time.UnixMilli(1744150000000)),
				Symbol:            "BTCUSDT",
				IsIsolated:        true,
				Orders: []MarginOrderListOrder{
					{
						Symbol:        "BTCUSDT",
						OrderID:       4,
						ClientOrderID: "oD7aesZqjEGlZrbtRpy5zB",
					},
					{
						Symbol:        "BTCUSDT",
						OrderID:       5,
						ClientOrderID: "Jr1h6xirOxgeJOUuYQS7V3",
					},
				},
			},
			{
				OrderListID:       30,
				ContingencyType:   "OTO",
				ListStatusType:    "ALL_DONE",
				ListOrderStatus:   "ALL_DONE",
				ListClientOrderID: "q2Ve2RiVBk5DxGkcVQJTDK",
				TransactionTime:   types.Time(time.UnixMilli(1744160000000)),
				Symbol:            "BTCUSDT",
				IsIsolated:        true,
				Orders: []MarginOrderListOrder{
					{
						Symbol:        "BTCUSDT",
						OrderID:       6,
						ClientOrderID: "oCQCzKJvlUm89ShKDQWRle",
					},
					{
						Symbol:        "BTCUSDT",
						OrderID:       7,
						ClientOrderID: "UK3Fuz8RkZjzaePPvbOm4i",
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetMarginAccountAllOneCancelsTheOtherOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetMarginAccountAllOneCancelsTheOtherOrders should return a list")
}

func TestGetMarginAccountAllOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginAccountAllOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetMarginAccountAllOrders must reject a nil request")
	_, err = e.GetMarginAccountAllOrders(t.Context(), &MarginAccountAllOrdersRequest{IsIsolated: true})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetMarginAccountAllOrders must reject an empty symbol")
	// Binance requires windows shorter than 24 hours
	_, endTime := getTime()
	startTime := endTime.Add(-12 * time.Hour)
	_, err = e.GetMarginAccountAllOrders(t.Context(), &MarginAccountAllOrdersRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetMarginAccountAllOrders must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMarginAccountAllOrders(t.Context(), &MarginAccountAllOrdersRequest{Symbol: currency.NewBTCUSDT(), IsIsolated: true, OrderID: 1, StartTime: startTime, EndTime: endTime, Limit: 20})
	require.NoError(t, err, "GetMarginAccountAllOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []MarginTradeOrderResponse{
			{
				ClientOrderID:           "D2KDy4DIeS56PvkM13f8cP",
				CumulativeQuoteQuantity: 38,
				ExecutedQuantity:        0.0005,
				IcebergQuantity:         0.0001,
				IsWorking:               true,
				OrderID:                 41295,
				OriginalQuantity:        0.0005,
				Price:                   76000,
				Side:                    "SELL",
				Status:                  "FILLED",
				StopPrice:               75900,
				Symbol:                  "BTCUSDT",
				IsIsolated:              true,
				Time:                    types.Time(time.UnixMilli(1744150000000)),
				TimeInForce:             "GTC",
				Type:                    "TAKE_PROFIT_LIMIT",
				SelfTradePreventionMode: "NONE",
				UpdateTime:              types.Time(time.UnixMilli(1744150342148)),
			},
		}
		assert.Equal(t, exp, result, "GetMarginAccountAllOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetMarginAccountAllOrders should return a list")
}

func TestGetMarginAccountsOpenOneCancelsTheOtherOrder(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMarginAccountsOpenOneCancelsTheOtherOrder(t.Context(), currency.NewBTCUSDT(), true)
	require.NoError(t, err, "GetMarginAccountsOpenOneCancelsTheOtherOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := []MarginOrderListResponse{
			{
				OrderListID:       31,
				ContingencyType:   "OCO",
				ListStatusType:    "EXEC_STARTED",
				ListOrderStatus:   "EXECUTING",
				ListClientOrderID: "wuB13fmulKj3YjdqWEcsnp",
				TransactionTime:   types.Time(time.UnixMilli(1744150000000)),
				Symbol:            "BTCUSDT",
				IsIsolated:        true,
				Orders: []MarginOrderListOrder{
					{
						Symbol:        "BTCUSDT",
						OrderID:       4,
						ClientOrderID: "r3EH2N76dHfLoSZWIUw1bT",
					},
					{
						Symbol:        "BTCUSDT",
						OrderID:       5,
						ClientOrderID: "Cv1SnyPD3qhqpbjpYEHbd2",
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetMarginAccountsOpenOneCancelsTheOtherOrder should decode every field")
		return
	}
	assert.NotNil(t, result, "GetMarginAccountsOpenOneCancelsTheOtherOrder should return a list")
}

func TestGetMarginAccountTradeList(t *testing.T) {
	t.Parallel()
	_, err := e.GetMarginAccountTradeList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetMarginAccountTradeList must reject a nil request")
	_, err = e.GetMarginAccountTradeList(t.Context(), &MarginAccountTradeListRequest{IsIsolated: true})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetMarginAccountTradeList must reject an empty symbol")
	// Binance requires windows shorter than 24 hours
	_, endTime := getTime()
	startTime := endTime.Add(-12 * time.Hour)
	_, err = e.GetMarginAccountTradeList(t.Context(), &MarginAccountTradeListRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetMarginAccountTradeList must reject a start after the end")

	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/margin/myTrades?fromId=1234&limit=5&orderId=678&symbol=BTCUSDT", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetMarginAccountTradeList(ctx, &MarginAccountTradeListRequest{Symbol: currency.NewBTCUSDT(), OrderID: 678, FromID: 1234, Limit: 5})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMarginAccountTradeList(t.Context(), &MarginAccountTradeListRequest{Symbol: currency.NewBTCUSDT(), IsIsolated: true, StartTime: startTime, EndTime: endTime})
	require.NoError(t, err, "GetMarginAccountTradeList must not error")
	if mockTests && !e.HTTPRecording {
		exp := []MarginAccountTradeResponse{
			{
				Commission:      0.0000005,
				CommissionAsset: currency.BTC,
				ID:              34,
				IsBestMatch:     true,
				IsBuyer:         true,
				IsMaker:         true,
				OrderID:         39324,
				Price:           76000,
				Quantity:        0.0005,
				Symbol:          "BTCUSDT",
				IsIsolated:      true,
				Time:            types.Time(time.UnixMilli(1744150000000)),
			},
		}
		assert.Equal(t, exp, result, "GetMarginAccountTradeList should decode every field")
		return
	}
	assert.NotNil(t, result, "GetMarginAccountTradeList should return a list")
}

func TestGetCrossMarginTransferHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetCrossMarginTransferHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCrossMarginTransferHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetCrossMarginTransferHistory(t.Context(), &CrossMarginTransferHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCrossMarginTransferHistory must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCrossMarginTransferHistory(t.Context(), &CrossMarginTransferHistoryRequest{
		Asset:          currency.ETH,
		Type:           "ROLL_IN",
		StartTime:      startTime,
		EndTime:        endTime,
		Current:        10,
		Size:           30,
		IsolatedSymbol: currency.NewPair(currency.ETH, currency.USDT),
	})
	require.NoError(t, err, "GetCrossMarginTransferHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CrossMarginTransferHistoryResponse{
			Rows: []CrossMarginTransfer{
				{
					Amount:        0.1,
					Asset:         currency.ETH,
					Status:        "CONFIRMED",
					Timestamp:     types.Time(time.UnixMilli(1744150000000)),
					TransactionID: 5240372201,
					Type:          "ROLL_IN",
					TransferFrom:  "SPOT",
					TransferTo:    "ISOLATED_MARGIN",
					ToSymbol:      "ETHUSDT",
				},
				{
					Amount:        0.05,
					Asset:         currency.ETH,
					Status:        "CONFIRMED",
					Timestamp:     types.Time(time.UnixMilli(1744140000000)),
					TransactionID: 5240372100,
					Type:          "ROLL_IN",
					TransferFrom:  "ISOLATED_MARGIN",
					TransferTo:    "ISOLATED_MARGIN",
					FromSymbol:    "ETHBTC",
					ToSymbol:      "ETHUSDT",
				},
			},
			Total: 272,
		}
		assert.Equal(t, exp, result, "GetCrossMarginTransferHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetCrossMarginTransferHistory should return a page")
}

func TestGetMaxTransferOutAmount(t *testing.T) {
	t.Parallel()
	_, err := e.GetMaxTransferOutAmount(t.Context(), currency.EMPTYCODE, currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetMaxTransferOutAmount must reject an empty asset")

	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/margin/maxTransferable?asset=ETH&isolatedSymbol=ETHUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetMaxTransferOutAmount(ctx, currency.ETH, currency.NewPair(currency.ETH, currency.USDT))
	})
	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/margin/maxTransferable?asset=USDT&isolatedSymbol=BTCUSDT", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetMaxTransferOutAmount(ctx, currency.USDT, currency.NewBTCUSDT())
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMaxTransferOutAmount(t.Context(), currency.ETH, currency.EMPTYPAIR)
	require.NoError(t, err, "GetMaxTransferOutAmount must not error")
	if mockTests && !e.HTTPRecording {
		exp := &MaxTransferOutAmountResponse{
			Amount: 3.59498107,
		}
		assert.Equal(t, exp, result, "GetMaxTransferOutAmount should decode every field")
		return
	}
	assert.NotNil(t, result, "GetMaxTransferOutAmount should return the amount")
}
