package bybit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetVIPMarginData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		vipLevel string
		coin     currency.Code
		exp      *VIPMarginDataResponse
	}{
		{name: "every VIP level", exp: &VIPMarginDataResponse{
			VIPCoinList: []VIPMarginLevel{
				{
					List: []VIPMarginCoin{
						{
							Borrowable:         true,
							CollateralRatio:    1,
							Currency:           currency.USDT,
							HourlyBorrowRate:   0.000004455751,
							LiquidationOrder:   1,
							MarginCollateral:   true,
							MaxBorrowingAmount: 8000000,
						},
						{
							CollateralRatio:  0.999,
							Currency:         currency.NewCode("BYUSDT"),
							LiquidationOrder: 2,
							MarginCollateral: true,
						},
					},
					VIPLevel: "No VIP",
				},
				{
					List: []VIPMarginCoin{
						{
							Borrowable:         true,
							CollateralRatio:    1,
							Currency:           currency.USDT,
							HourlyBorrowRate:   0.0000043608435037,
							LiquidationOrder:   1,
							MarginCollateral:   true,
							MaxBorrowingAmount: 11000000,
						},
						{
							CollateralRatio:  0.999,
							Currency:         currency.NewCode("BYUSDT"),
							LiquidationOrder: 2,
							MarginCollateral: true,
						},
					},
					VIPLevel: "VIP-1",
				},
			},
		}},
		{name: "one VIP level and coin", vipLevel: "No VIP", coin: currency.BTC, exp: &VIPMarginDataResponse{
			VIPCoinList: []VIPMarginLevel{
				{
					List: []VIPMarginCoin{
						{
							Borrowable:         true,
							CollateralRatio:    0.98,
							Currency:           currency.BTC,
							HourlyBorrowRate:   0.000000486539,
							LiquidationOrder:   3,
							MarginCollateral:   true,
							MaxBorrowingAmount: 300,
						},
					},
					VIPLevel: "No VIP",
				},
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetVIPMarginData(t.Context(), tc.vipLevel, tc.coin)
			// A type assertion, unlike errors.As, matches only a bare refusal, so a decoding or HTTP error alongside one
			// still fails
			if apiErr, ok := err.(*APIError); ok && apiErr.Code == 10006 && !mockTests {
				t.Skip("Bybit intermittently refuses Get VIP Margin Data with retCode 10006, filtered or not")
			}
			require.NoError(t, err, "GetVIPMarginData must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetVIPMarginData should decode every field")
				return
			}
			require.NotEmpty(t, result.VIPCoinList, "GetVIPMarginData must return VIP levels")
			assert.NotEmpty(t, result.VIPCoinList[0].List, "GetVIPMarginData should return coins")
		})
	}
}

func TestGetTieredCollateralRatio(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		coin currency.Code
		exp  *TieredCollateralRatioResponse
	}{
		{name: "every coin", exp: &TieredCollateralRatioResponse{
			List: []TieredCollateralRatio{
				{
					Currency: currency.NewCode("AGLD"),
					CollateralRatioList: []CollateralRatioTier{
						{
							MaxQuantity:     9430,
							CollateralRatio: 0.7,
						},
						{
							MaxQuantity:     11300,
							MinQuantity:     9430,
							CollateralRatio: 0.6,
						},
						{
							MinQuantity: 99999999999,
						},
					},
				},
				{
					Currency: currency.NewCode("SCR"),
					CollateralRatioList: []CollateralRatioTier{
						{
							MaxQuantity:     380000,
							CollateralRatio: 0.7,
						},
						{
							MaxQuantity:     770000,
							MinQuantity:     380000,
							CollateralRatio: 0.6,
						},
						{
							MinQuantity: 99999999999,
						},
					},
				},
			},
		}},
		{name: "one coin", coin: currency.BTC, exp: &TieredCollateralRatioResponse{
			List: []TieredCollateralRatio{
				{
					Currency: currency.BTC,
					CollateralRatioList: []CollateralRatioTier{
						{
							CollateralRatio: 0.98,
						},
					},
				},
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetTieredCollateralRatio(t.Context(), tc.coin)
			require.NoError(t, err, "GetTieredCollateralRatio must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetTieredCollateralRatio should decode every field")
				return
			}
			require.NotEmpty(t, result.List, "GetTieredCollateralRatio must return coins")
			assert.NotEmpty(t, result.List[0].CollateralRatioList, "GetTieredCollateralRatio should return tiers")
		})
	}
}

func TestGetSpotMarginCurrencyData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		coin currency.Code
		exp  *SpotMarginCurrencyDataResponse
	}{
		{name: "every coin", exp: &SpotMarginCurrencyDataResponse{
			List: []SpotMarginCurrency{
				{
					Currency:                        currency.LTC,
					FlexibleManualBorrowable:        true,
					MinFlexibleManualBorrowQuantity: 0.4,
					FlexibleManualBorrowAccuracy:    4,
				},
				{
					Currency:                        currency.USDT,
					FlexibleManualBorrowable:        true,
					MinFlexibleManualBorrowQuantity: 20,
					FlexibleManualBorrowAccuracy:    4,
					FixedManualBorrowable:           true,
					MinFixedManualBorrowQuantity:    2000,
					FixedManualBorrowAccuracy:       4,
					FixedInterestRateAccuracy:       4,
					MinFixedInterestRate:            0.01,
					MaxFixedInterestRate:            0.8,
				},
			},
		}},
		{name: "one coin", coin: currency.BTC, exp: &SpotMarginCurrencyDataResponse{
			List: []SpotMarginCurrency{
				{
					Currency:                        currency.BTC,
					FlexibleManualBorrowable:        true,
					MinFlexibleManualBorrowQuantity: 0.0011,
					FlexibleManualBorrowAccuracy:    4,
					FixedManualBorrowable:           true,
					MinFixedManualBorrowQuantity:    0.2,
					FixedManualBorrowAccuracy:       8,
					FixedInterestRateAccuracy:       4,
					MinFixedInterestRate:            0.003,
					MaxFixedInterestRate:            0.4,
				},
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetSpotMarginCurrencyData(t.Context(), tc.coin)
			require.NoError(t, err, "GetSpotMarginCurrencyData must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetSpotMarginCurrencyData should decode every field")
				return
			}
			assert.NotEmpty(t, result.List, "GetSpotMarginCurrencyData should return coins")
		})
	}
}

func TestGetSpotMarginHistoricalInterestRate(t *testing.T) {
	t.Parallel()
	_, err := e.GetSpotMarginHistoricalInterestRate(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSpotMarginHistoricalInterestRate must reject a nil request")
	_, err = e.GetSpotMarginHistoricalInterestRate(t.Context(), &SpotMarginHistoricalInterestRateRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetSpotMarginHistoricalInterestRate must reject a request without a currency")
	_, err = e.GetSpotMarginHistoricalInterestRate(t.Context(), &SpotMarginHistoricalInterestRateRequest{Currency: currency.BTC, StartTime: time.UnixMilli(1788220800000)})
	require.ErrorIs(t, err, common.ErrDateUnset, "GetSpotMarginHistoricalInterestRate must reject a start time without an end time")
	_, err = e.GetSpotMarginHistoricalInterestRate(t.Context(), &SpotMarginHistoricalInterestRateRequest{Currency: currency.BTC, StartTime: time.UnixMilli(1788231600000), EndTime: time.UnixMilli(1788220800000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetSpotMarginHistoricalInterestRate must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		req  *SpotMarginHistoricalInterestRateRequest
		exp  *SpotMarginHistoricalInterestRateResponse
	}{
		{
			name: "VIP level in a window",
			req:  &SpotMarginHistoricalInterestRateRequest{Currency: currency.USDC, VIPLevel: "No VIP", StartTime: time.UnixMilli(1788220800000), EndTime: time.UnixMilli(1788231600000)},
			exp: &SpotMarginHistoricalInterestRateResponse{
				List: []SpotMarginInterestRate{
					{
						Timestamp:        types.Time(time.Unix(1788231600, 0)),
						Currency:         currency.USDC,
						HourlyBorrowRate: 0.000014621596,
						VIPLevel:         "No VIP",
					},
					{
						Timestamp:        types.Time(time.Unix(1788228000, 0)),
						Currency:         currency.USDC,
						HourlyBorrowRate: 0.000014598301,
						VIPLevel:         "No VIP",
					},
				},
			},
		},
		{
			name: "account's VIP level",
			req:  &SpotMarginHistoricalInterestRateRequest{Currency: currency.BTC},
			exp: &SpotMarginHistoricalInterestRateResponse{
				List: []SpotMarginInterestRate{
					{
						Timestamp:        types.Time(time.Unix(1791532800, 0)),
						Currency:         currency.BTC,
						HourlyBorrowRate: 0.000000486539,
						VIPLevel:         "VIP-1",
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetSpotMarginHistoricalInterestRate(t.Context(), tc.req)
			require.NoError(t, err, "GetSpotMarginHistoricalInterestRate must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetSpotMarginHistoricalInterestRate should decode every field")
				return
			}
			assert.NotEmpty(t, result.List, "GetSpotMarginHistoricalInterestRate should return rates")
		})
	}
}

func TestToggleMarginTrade(t *testing.T) { //nolint:tparallel // Cases share e and change the account in turn
	t.Parallel()
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.ToggleMarginTrade(t.Context(), true)
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ctx := t.Context()
	// Cases share e and change the account in turn, so they run in order
	for _, tc := range []struct {
		name string
		on   bool
		exp  *SpotMarginModeResponse
	}{
		{name: "on", on: true, exp: &SpotMarginModeResponse{
			SpotMarginMode: true,
		}},
		{name: "off", on: false, exp: &SpotMarginModeResponse{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := e.ToggleMarginTrade(ctx, tc.on)
			require.NoErrorf(t, err, "ToggleMarginTrade must not error turning it %t", tc.on)
			if mockTests && !e.HTTPRecording {
				assert.Equalf(t, tc.exp, result, "ToggleMarginTrade should decode every field turning it %t", tc.on)
				return
			}
			assert.Equalf(t, tc.on, result.SpotMarginMode.Bool(), "ToggleMarginTrade should turn it %t", tc.on)
		})
	}
}

func TestSetSpotMarginTradeLeverage(t *testing.T) { //nolint:tparallel // Cases share e and change the account in turn
	t.Parallel()
	err := e.SetSpotMarginTradeLeverage(t.Context(), 0, currency.EMPTYCODE)
	require.ErrorIs(t, err, errInvalidLeverage, "SetSpotMarginTradeLeverage must reject a request without a leverage")
	requireRefusal(t, func(ex *Exchange) error { return ex.SetSpotMarginTradeLeverage(t.Context(), 4, currency.EMPTYCODE) })

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ctx := t.Context()
	// Cases share e and change the account in turn, so they run in order
	for _, tc := range []struct {
		name     string
		leverage float64
		coin     currency.Code
	}{
		{name: "account", leverage: 4},
		{name: "coin", leverage: 3, coin: currency.BTC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.NoErrorf(t, e.SetSpotMarginTradeLeverage(ctx, tc.leverage, tc.coin), "SetSpotMarginTradeLeverage should not error for coin %q", tc.coin)
		})
	}
}

func TestGetSpotMarginStatusAndLeverage(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSpotMarginStatusAndLeverage(t.Context())
	require.NoError(t, err, "GetSpotMarginStatusAndLeverage must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SpotMarginStatusResponse{
			SpotLeverage:      10,
			SpotMarginMode:    true,
			EffectiveLeverage: 1.25,
		}
		assert.Equal(t, exp, result, "GetSpotMarginStatusAndLeverage should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSpotMarginStatusAndLeverage should return the status")
}

func TestGetMaxBorrowableAmount(t *testing.T) {
	t.Parallel()
	_, err := e.GetMaxBorrowableAmount(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetMaxBorrowableAmount must reject a request without a currency")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetMaxBorrowableAmount(t.Context(), currency.BTC)
	require.NoError(t, err, "GetMaxBorrowableAmount must not error")
	if mockTests && !e.HTTPRecording {
		exp := &MaxBorrowableAmountResponse{
			Currency: currency.BTC,
			MaxLoan:  17.54689892,
		}
		assert.Equal(t, exp, result, "GetMaxBorrowableAmount should decode every field")
		return
	}
	assert.Equal(t, currency.BTC, result.Currency, "GetMaxBorrowableAmount should return the requested currency")
}

func TestGetSpotMarginPositionTiers(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	tiers := SpotMarginPositionTiers{
		Currency: currency.BTC,
		PositionTiersRatioList: []SpotMarginPositionTier{
			{
				Tier:                          1,
				BorrowLimit:                   390,
				PositionMaintenanceMarginRate: 0.04,
				PositionInitialMarginRate:     0.2,
				MaxLeverage:                   5,
			},
			{
				Tier:                          2,
				BorrowLimit:                   391,
				PositionMaintenanceMarginRate: 0.04,
				PositionInitialMarginRate:     0.25,
				MaxLeverage:                   4,
			},
		},
	}
	for _, tc := range []struct {
		name string
		coin currency.Code
		exp  *SpotMarginPositionTiersResponse
	}{
		{name: "one coin", coin: currency.BTC, exp: &SpotMarginPositionTiersResponse{
			List: []SpotMarginPositionTiers{
				tiers,
			},
		}},
		{name: "every coin", exp: &SpotMarginPositionTiersResponse{
			List: []SpotMarginPositionTiers{
				tiers,
				{
					Currency: currency.ETH,
					PositionTiersRatioList: []SpotMarginPositionTier{
						{
							Tier:                          1,
							BorrowLimit:                   5000,
							PositionMaintenanceMarginRate: 0.05,
							PositionInitialMarginRate:     0.33333333,
							MaxLeverage:                   3,
						},
					},
				},
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetSpotMarginPositionTiers(t.Context(), tc.coin)
			require.NoError(t, err, "GetSpotMarginPositionTiers must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetSpotMarginPositionTiers should decode every field")
				return
			}
			assert.NotEmpty(t, result.List, "GetSpotMarginPositionTiers should return coins")
		})
	}
}

func TestGetSpotMarginCoinState(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		coin currency.Code
		exp  *SpotMarginCoinStateResponse
	}{
		{name: "every coin", exp: &SpotMarginCoinStateResponse{
			List: []SpotMarginCoinState{
				{
					Currency:     currency.BTC,
					SpotLeverage: 3,
				},
				{
					Currency:     currency.ETH,
					SpotLeverage: 4,
				},
			},
		}},
		{name: "one coin", coin: currency.BTC, exp: &SpotMarginCoinStateResponse{
			List: []SpotMarginCoinState{
				{
					Currency:     currency.BTC,
					SpotLeverage: 3,
				},
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetSpotMarginCoinState(t.Context(), tc.coin)
			require.NoError(t, err, "GetSpotMarginCoinState must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetSpotMarginCoinState should decode every field")
				return
			}
			assert.NotNil(t, result, "GetSpotMarginCoinState should return the coins")
		})
	}
}

func TestGetSpotMarginAvailableAmountToRepay(t *testing.T) {
	t.Parallel()
	_, err := e.GetSpotMarginAvailableAmountToRepay(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetSpotMarginAvailableAmountToRepay must reject a request without a currency")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSpotMarginAvailableAmountToRepay(t.Context(), currency.BTC)
	require.NoError(t, err, "GetSpotMarginAvailableAmountToRepay must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SpotMarginAvailableAmountToRepayResponse{
			Currency:                currency.BTC,
			LossLessRepaymentAmount: 0.02,
		}
		assert.Equal(t, exp, result, "GetSpotMarginAvailableAmountToRepay should decode every field")
		return
	}
	assert.Equal(t, currency.BTC, result.Currency, "GetSpotMarginAvailableAmountToRepay should return the requested currency")
}

func TestSetSpotMarginAutoRepayMode(t *testing.T) {
	t.Parallel()
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.SetSpotMarginAutoRepayMode(t.Context(), currency.ETH, true)
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	for _, tc := range []struct {
		name string
		coin currency.Code
		on   bool
		exp  *SpotMarginAutoRepayModeResponse
	}{
		{name: "turn one coin on", coin: currency.ETH, on: true, exp: &SpotMarginAutoRepayModeResponse{
			Data: []SpotMarginAutoRepayMode{
				{
					Currency:      currency.ETH,
					AutoRepayMode: true,
				},
			},
		}},
		{name: "turn every coin off", exp: &SpotMarginAutoRepayModeResponse{
			Data: []SpotMarginAutoRepayMode{
				{
					Currency: currency.BTC,
				},
				{
					Currency: currency.ETH,
				},
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.SetSpotMarginAutoRepayMode(t.Context(), tc.coin, tc.on)
			require.NoError(t, err, "SetSpotMarginAutoRepayMode must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "SetSpotMarginAutoRepayMode should decode every field")
				return
			}
			assert.NotEmpty(t, result.Data, "SetSpotMarginAutoRepayMode should return the coins it set")
		})
	}
}

func TestGetSpotMarginAutoRepayMode(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		coin currency.Code
		exp  *SpotMarginAutoRepayModeResponse
	}{
		{name: "one coin", coin: currency.ETH, exp: &SpotMarginAutoRepayModeResponse{
			Data: []SpotMarginAutoRepayMode{
				{
					Currency:      currency.ETH,
					AutoRepayMode: true,
				},
			},
		}},
		{name: "every coin", exp: &SpotMarginAutoRepayModeResponse{
			Data: []SpotMarginAutoRepayMode{
				{
					Currency: currency.BTC,
				},
				{
					Currency:      currency.ETH,
					AutoRepayMode: true,
				},
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetSpotMarginAutoRepayMode(t.Context(), tc.coin)
			require.NoError(t, err, "GetSpotMarginAutoRepayMode must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetSpotMarginAutoRepayMode should decode every field")
				return
			}
			assert.NotEmpty(t, result.Data, "GetSpotMarginAutoRepayMode should return coins")
		})
	}
}

func TestGetSpotMarginFixedRateBorrowOrderQuote(t *testing.T) {
	t.Parallel()
	_, err := e.GetSpotMarginFixedRateBorrowOrderQuote(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSpotMarginFixedRateBorrowOrderQuote must reject a nil request")
	_, err = e.GetSpotMarginFixedRateBorrowOrderQuote(t.Context(), &SpotMarginFixedRateBorrowOrderQuoteRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetSpotMarginFixedRateBorrowOrderQuote must reject a request without a currency")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		req  *SpotMarginFixedRateBorrowOrderQuoteRequest
		exp  *SpotMarginFixedRateBorrowOrderQuoteResponse
	}{
		{
			name: "by annual rate",
			req:  &SpotMarginFixedRateBorrowOrderQuoteRequest{OrderCurrency: currency.ETH, OrderBy: "apy", Limit: 10},
			exp: &SpotMarginFixedRateBorrowOrderQuoteResponse{
				List: []SpotMarginFixedRateBorrowOrderQuote{
					{
						OrderCurrency: currency.ETH,
						TermInDays:    30,
						AnnualRate:    0.026,
						Quantity:      0.1,
					},
					{
						OrderCurrency: currency.ETH,
						TermInDays:    90,
						AnnualRate:    0.038,
						Quantity:      0.1,
					},
				},
			},
		},
		{
			name: "one term by quantity, descending",
			req:  &SpotMarginFixedRateBorrowOrderQuoteRequest{OrderCurrency: currency.ETH, TermInDays: 30, OrderBy: "quantity", Sort: 1, Limit: 2},
			exp: &SpotMarginFixedRateBorrowOrderQuoteResponse{
				List: []SpotMarginFixedRateBorrowOrderQuote{
					{
						OrderCurrency: currency.ETH,
						TermInDays:    30,
						AnnualRate:    0.1,
						Quantity:      0.6,
					},
					{
						OrderCurrency: currency.ETH,
						TermInDays:    30,
						AnnualRate:    0.026,
						Quantity:      0.1,
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetSpotMarginFixedRateBorrowOrderQuote(t.Context(), tc.req)
			require.NoError(t, err, "GetSpotMarginFixedRateBorrowOrderQuote must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetSpotMarginFixedRateBorrowOrderQuote should decode every field")
				return
			}
			assert.NotNil(t, result, "GetSpotMarginFixedRateBorrowOrderQuote should return the offers")
		})
	}
}

func TestSpotMarginFixedRateBorrow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		req  *SpotMarginFixedRateBorrowRequest
		err  error
	}{
		{name: "nil", err: common.ErrNilPointer},
		{name: "no currency", req: &SpotMarginFixedRateBorrowRequest{}, err: currency.ErrCurrencyCodeEmpty},
		{name: "no amount", req: &SpotMarginFixedRateBorrowRequest{OrderCurrency: currency.BTC}, err: limits.ErrAmountBelowMin},
		{name: "no annual rate", req: &SpotMarginFixedRateBorrowRequest{OrderCurrency: currency.BTC, OrderAmount: 0.01}, err: errAnnualRateNotSet},
		{name: "no term", req: &SpotMarginFixedRateBorrowRequest{OrderCurrency: currency.BTC, OrderAmount: 0.01, AnnualRate: 0.02}, err: errTermNotSet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.SpotMarginFixedRateBorrow(t.Context(), tc.req)
			assert.ErrorIs(t, err, tc.err, "SpotMarginFixedRateBorrow should return the expected error")
		})
	}
	req := &SpotMarginFixedRateBorrowRequest{OrderCurrency: currency.BTC, OrderAmount: 0.01, AnnualRate: 0.02, TermInDays: 30}
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.SpotMarginFixedRateBorrow(t.Context(), req)
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	for _, tc := range []struct {
		name string
		req  *SpotMarginFixedRateBorrowRequest
		exp  *SpotMarginFixedRateBorrowResponse
	}{
		{
			name: "default repayment and fill",
			req:  req,
			exp: &SpotMarginFixedRateBorrowResponse{
				OrderID: "FIXED_BORROW_4563567182f746ec9f73e4357264d8c7187",
			},
		},
		{
			name: "flexible loan when due, full fill only",
			req:  &SpotMarginFixedRateBorrowRequest{OrderCurrency: currency.USDT, OrderAmount: 1000, AnnualRate: 0.05, TermInDays: 7, RepayType: "2", StrategyType: "FULL"},
			exp: &SpotMarginFixedRateBorrowResponse{
				OrderID: "FIXED_BORROW_a17089fc526441faa52eb99b0b9feb69185",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.SpotMarginFixedRateBorrow(t.Context(), tc.req)
			require.NoError(t, err, "SpotMarginFixedRateBorrow must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "SpotMarginFixedRateBorrow should decode every field")
				return
			}
			assert.NotEmpty(t, result.OrderID, "SpotMarginFixedRateBorrow should return the loan order ID")
		})
	}
}

func TestRenewSpotMarginFixedRateBorrow(t *testing.T) {
	t.Parallel()
	err := e.RenewSpotMarginFixedRateBorrow(t.Context(), "", 0)
	require.ErrorIs(t, err, errLoanIDNotSet, "RenewSpotMarginFixedRateBorrow must reject a request without a loan ID")
	requireOneRequest(t, "", `{"retCode":0,"retMsg":"OK","result":"Success","retExtInfo":{},"time":1760000000000}`, func(ex *Exchange) error {
		return ex.RenewSpotMarginFixedRateBorrow(t.Context(), "2092341042506646784", 0)
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if mockTests && !e.HTTPRecording {
		err = e.RenewSpotMarginFixedRateBorrow(t.Context(), "2091991237922142464", 500)
		require.ErrorIs(t, err, errFixedRateBorrowRenewalFailed, "RenewSpotMarginFixedRateBorrow must return a failed renewal as an error")
		err = e.RenewSpotMarginFixedRateBorrow(t.Context(), "2000000000000000000", 0)
		require.ErrorIs(t, err, request.ErrAuthRequestFailed, "RenewSpotMarginFixedRateBorrow must return an API error")
	}
	assert.NoError(t, e.RenewSpotMarginFixedRateBorrow(t.Context(), "2092341042506646784", 0), "RenewSpotMarginFixedRateBorrow should not error")
}

func TestGetSpotMarginFixedRateBorrowOrderInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetSpotMarginFixedRateBorrowOrderInfo(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSpotMarginFixedRateBorrowOrderInfo must reject a nil request")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		req  *SpotMarginFixedRateBorrowOrderInfoRequest
		// mockOnly marks requests with a placeholder cursor that Bybit could reject live
		mockOnly bool
		exp      *SpotMarginFixedRateBorrowOrderInfoResponse
	}{
		{
			name: "coin",
			req:  &SpotMarginFixedRateBorrowOrderInfoRequest{OrderCurrency: currency.ETH, Limit: 10},
			exp: &SpotMarginFixedRateBorrowOrderInfoResponse{
				List: []SpotMarginFixedRateBorrowOrder{
					{
						AnnualRate:     0.07,
						OrderID:        "FIXED_BORROW_4563567182f746ec9f73e4357264d8c7187",
						OrderTime:      types.Time(time.Unix(1775616125, 0)),
						FilledQuantity: 0.4,
						OrderQuantity:  1,
						OrderCurrency:  currency.ETH,
						State:          2,
						TermInDays:     7,
						RepayType:      "1",
						StrategyType:   "PARTIAL",
					},
					{
						AnnualRate:    0.06,
						OrderID:       "FIXED_BORROW_9b0c2b8f6a4d4e1b8f3c2a1d0e9f8a7b112",
						OrderTime:     types.Time(time.Unix(1764120783, 0)),
						OrderQuantity: 2,
						OrderCurrency: currency.ETH,
						State:         1,
						TermInDays:    30,
						RepayType:     "2",
						StrategyType:  "FULL",
					},
				},
				NextPageCursor: "30",
			},
		},
		{
			name:     "filled order of a term",
			req:      &SpotMarginFixedRateBorrowOrderInfoRequest{OrderID: "FIXED_BORROW_a17089fc526441faa52eb99b0b9feb69185", OrderCurrency: currency.USDT, State: 3, TermInDays: 7, Limit: 1, Cursor: "30"},
			mockOnly: true,
			exp: &SpotMarginFixedRateBorrowOrderInfoResponse{
				List: []SpotMarginFixedRateBorrowOrder{
					{
						AnnualRate:     0.05,
						OrderID:        "FIXED_BORROW_a17089fc526441faa52eb99b0b9feb69185",
						OrderTime:      types.Time(time.Unix(1775616124, 0)),
						FilledQuantity: 1000,
						OrderQuantity:  1000,
						OrderCurrency:  currency.USDT,
						State:          3,
						TermInDays:     7,
						RepayType:      "2",
						StrategyType:   "FULL",
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.mockOnly && !sendsReplayInputs(e) {
				t.Skip("request carries a placeholder cursor")
			}
			result, err := e.GetSpotMarginFixedRateBorrowOrderInfo(t.Context(), tc.req)
			require.NoError(t, err, "GetSpotMarginFixedRateBorrowOrderInfo must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetSpotMarginFixedRateBorrowOrderInfo should decode every field")
				return
			}
			assert.NotNil(t, result, "GetSpotMarginFixedRateBorrowOrderInfo should return a page")
		})
	}
}

func TestGetSpotMarginFixedRateBorrowContractInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetSpotMarginFixedRateBorrowContractInfo(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSpotMarginFixedRateBorrowContractInfo must reject a nil request")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		req  *SpotMarginFixedRateBorrowContractInfoRequest
		// mockOnly marks requests with a placeholder cursor that Bybit could reject live
		mockOnly bool
		exp      *SpotMarginFixedRateBorrowContractInfoResponse
	}{
		{
			name: "coin",
			req:  &SpotMarginFixedRateBorrowContractInfoRequest{OrderCurrency: currency.USDT, Limit: 10},
			exp: &SpotMarginFixedRateBorrowContractInfoResponse{
				List: []SpotMarginFixedRateBorrowContract{
					{
						AnnualRate:              1,
						BorrowCurrency:          currency.USDT,
						BorrowTime:              types.Time(time.Unix(1764162490, 0)),
						InterestPaid:            1.0657534246575342,
						LoanID:                  "2092341042506646784",
						OrderID:                 "FIXED_BORROW_a17089fc526441faa52eb99b0b9feb69185",
						RepaymentTime:           types.Time(time.Unix(1764288000, 0)),
						ResidualPenaltyInterest: 0.012,
						ResidualPrincipal:       400,
						Status:                  3,
						TermInDays:              1,
						RepayType:               "1",
						StrategyType:            "PARTIAL",
					},
					{
						AnnualRate:     1,
						BorrowCurrency: currency.USDT,
						BorrowTime:     types.Time(time.Unix(1764149170, 0)),
						InterestPaid:   0.030136986301369864,
						LoanID:         "2092229306860452864",
						OrderID:        "FIXED_BORROW_a17089fc526441faa52eb99b0b9feb69185",
						RepaymentTime:  types.Time(time.Unix(1764244800, 0)),
						Status:         2,
						TermInDays:     1,
						RepayType:      "0",
						StrategyType:   "PARTIAL",
					},
				},
				NextPageCursor: "0",
			},
		},
		{
			name:     "loans of an order",
			req:      &SpotMarginFixedRateBorrowContractInfoRequest{OrderID: "FIXED_BORROW_4563567182f746ec9f73e4357264d8c7187", OrderCurrency: currency.ETH, TermInDays: 7, Limit: 1, Cursor: "0"},
			mockOnly: true,
			exp: &SpotMarginFixedRateBorrowContractInfoResponse{
				List: []SpotMarginFixedRateBorrowContract{
					{
						AnnualRate:        0.07,
						BorrowCurrency:    currency.ETH,
						BorrowTime:        types.Time(time.Unix(1775616126, 0)),
						LoanID:            "2101543977219727360",
						OrderID:           "FIXED_BORROW_4563567182f746ec9f73e4357264d8c7187",
						RepaymentTime:     types.Time(time.Unix(1776220926, 0)),
						ResidualPrincipal: 0.4,
						Status:            1,
						TermInDays:        7,
						RepayType:         "1",
						StrategyType:      "PARTIAL",
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.mockOnly && !sendsReplayInputs(e) {
				t.Skip("request carries a placeholder cursor")
			}
			result, err := e.GetSpotMarginFixedRateBorrowContractInfo(t.Context(), tc.req)
			require.NoError(t, err, "GetSpotMarginFixedRateBorrowContractInfo must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetSpotMarginFixedRateBorrowContractInfo should decode every field")
				return
			}
			assert.NotNil(t, result, "GetSpotMarginFixedRateBorrowContractInfo should return a page")
		})
	}
}

func TestGetSpotMarginLiability(t *testing.T) {
	t.Parallel()
	_, err := e.GetSpotMarginLiability(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetSpotMarginLiability must reject a request without a currency")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSpotMarginLiability(t.Context(), currency.BTC)
	require.NoError(t, err, "GetSpotMarginLiability must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SpotMarginLiabilityResponse{
			Currency:             currency.BTC,
			TotalBorrowAmount:    0.05,
			FixedBorrowAmount:    0.02,
			FlexibleBorrowAmount: 0.03,
			SpotTotalBorrow:      0.04,
			DerivativesBorrow:    0.01,
		}
		assert.Equal(t, exp, result, "GetSpotMarginLiability should decode every field")
		return
	}
	assert.Equal(t, currency.BTC, result.Currency, "GetSpotMarginLiability should return the requested currency")
}

func TestGetSpotMarginFlexibleAvailableInventory(t *testing.T) {
	t.Parallel()
	_, err := e.GetSpotMarginFlexibleAvailableInventory(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetSpotMarginFlexibleAvailableInventory must reject a request without a currency")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSpotMarginFlexibleAvailableInventory(t.Context(), currency.BTC)
	require.NoError(t, err, "GetSpotMarginFlexibleAvailableInventory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SpotMarginFlexibleAvailableInventoryResponse{
			Currency:           currency.BTC,
			AvailableInventory: 17.54689892,
			UpdateTime:         types.Time(time.UnixMilli(1756261353733)),
		}
		assert.Equal(t, exp, result, "GetSpotMarginFlexibleAvailableInventory should decode every field")
		return
	}
	assert.Equal(t, currency.BTC, result.Currency, "GetSpotMarginFlexibleAvailableInventory should return the requested currency")
}

func TestGetSpotMarginFixedRateAvailableInventory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		req  *SpotMarginFixedRateAvailableInventoryRequest
		err  error
	}{
		{name: "nil", err: common.ErrNilPointer},
		{name: "no currency", req: &SpotMarginFixedRateAvailableInventoryRequest{}, err: currency.ErrCurrencyCodeEmpty},
		{name: "no term", req: &SpotMarginFixedRateAvailableInventoryRequest{Currency: currency.USDT}, err: errTermNotSet},
		{name: "no annual rate", req: &SpotMarginFixedRateAvailableInventoryRequest{Currency: currency.USDT, TermInDays: 7}, err: errAnnualRateNotSet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetSpotMarginFixedRateAvailableInventory(t.Context(), tc.req)
			assert.ErrorIs(t, err, tc.err, "GetSpotMarginFixedRateAvailableInventory should return the expected error")
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSpotMarginFixedRateAvailableInventory(t.Context(), &SpotMarginFixedRateAvailableInventoryRequest{Currency: currency.USDT, TermInDays: 7, AnnualRate: 0.02})
	require.NoError(t, err, "GetSpotMarginFixedRateAvailableInventory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SpotMarginFixedRateAvailableInventoryResponse{
			Currency:           currency.USDT,
			TermInDays:         7,
			AnnualRate:         0.02,
			AvailableInventory: 500000,
			UpdateTime:         types.Time(time.Unix(1699272487, 0)),
		}
		assert.Equal(t, exp, result, "GetSpotMarginFixedRateAvailableInventory should decode every field")
		return
	}
	assert.Equal(t, currency.USDT, result.Currency, "GetSpotMarginFixedRateAvailableInventory should return the requested currency")
}

func TestGetSpotMarginFixedRateBorrowPenaltyInterest(t *testing.T) {
	t.Parallel()
	_, err := e.GetSpotMarginFixedRateBorrowPenaltyInterest(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSpotMarginFixedRateBorrowPenaltyInterest must reject a nil request")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		req  *SpotMarginFixedRateBorrowPenaltyInterestRequest
		// mockOnly marks requests with a placeholder cursor that Bybit could reject live
		mockOnly bool
		exp      *SpotMarginFixedRateBorrowPenaltyInterestResponse
	}{
		{
			name: "coin",
			req:  &SpotMarginFixedRateBorrowPenaltyInterestRequest{OrderCurrency: currency.NewCode("usdt"), Limit: 10},
			exp: &SpotMarginFixedRateBorrowPenaltyInterestResponse{
				List: []SpotMarginFixedRateBorrowPenaltyInterest{
					{
						ReferenceID:  "26",
						Currency:     currency.USDT,
						OrderID:      "FIXED_BORROW_example",
						LoanAmount:   6.019203532535780822,
						Interest:     0.000206137107278623,
						InterestRate: 0.3,
						Timestamp:    types.Time(time.UnixMilli(1792117143000)),
					},
				},
				NextPageCursor: "eyJ0aW1lIjoxNzkyMTE3MTQzLCJpZCI6MjZ9",
			},
		},
		{
			name:     "next page of an order",
			req:      &SpotMarginFixedRateBorrowPenaltyInterestRequest{OrderID: "FIXED_BORROW_example", OrderCurrency: currency.USDT, Limit: 1, Cursor: "eyJ0aW1lIjoxNzkyMTE3MTQzLCJpZCI6MjZ9"},
			mockOnly: true,
			exp: &SpotMarginFixedRateBorrowPenaltyInterestResponse{
				List: []SpotMarginFixedRateBorrowPenaltyInterest{
					{
						ReferenceID:  "25",
						Currency:     currency.USDT,
						OrderID:      "FIXED_BORROW_example",
						LoanAmount:   6.019203532535780822,
						Interest:     0.000206137107278623,
						InterestRate: 0.3,
						Timestamp:    types.Time(time.UnixMilli(1792030743000)),
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.mockOnly && !sendsReplayInputs(e) {
				t.Skip("request carries a placeholder cursor")
			}
			result, err := e.GetSpotMarginFixedRateBorrowPenaltyInterest(t.Context(), tc.req)
			require.NoError(t, err, "GetSpotMarginFixedRateBorrowPenaltyInterest must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetSpotMarginFixedRateBorrowPenaltyInterest should decode every field")
				return
			}
			assert.NotNil(t, result, "GetSpotMarginFixedRateBorrowPenaltyInterest should return a page")
		})
	}
}

func TestCancelSpotMarginFixedRateBorrowOrder(t *testing.T) {
	t.Parallel()
	err := e.CancelSpotMarginFixedRateBorrowOrder(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelSpotMarginFixedRateBorrowOrder must reject an empty order ID")
	requireRefusal(t, func(ex *Exchange) error {
		return ex.CancelSpotMarginFixedRateBorrowOrder(t.Context(), "FIXED_BORROW_9b0c2b8f6a4d4e1b8f3c2a1d0e9f8a7b112")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if mockTests && !e.HTTPRecording {
		// A fully filled order is no longer cancellable
		err = e.CancelSpotMarginFixedRateBorrowOrder(t.Context(), "FIXED_BORROW_a17089fc526441faa52eb99b0b9feb69185")
		require.ErrorIs(t, err, request.ErrAuthRequestFailed, "CancelSpotMarginFixedRateBorrowOrder must return a refused cancellation as an error")
	}
	assert.NoError(t, e.CancelSpotMarginFixedRateBorrowOrder(t.Context(), "FIXED_BORROW_9b0c2b8f6a4d4e1b8f3c2a1d0e9f8a7b112"), "CancelSpotMarginFixedRateBorrowOrder should not error")
}

func TestGetSpotMarginTradeAutoRepay(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSpotMarginTradeAutoRepay(t.Context())
	require.NoError(t, err, "GetSpotMarginTradeAutoRepay must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, &SpotMarginTradeAutoRepayResponse{AutoRepay: true}, result, "GetSpotMarginTradeAutoRepay should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSpotMarginTradeAutoRepay should return the setting")
}

func TestSetSpotMarginTradeAutoRepay(t *testing.T) {
	t.Parallel()
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.SetSpotMarginTradeAutoRepay(t.Context(), true)
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	for _, tc := range []struct {
		name      string
		autoRepay bool
	}{
		{name: "turn on", autoRepay: true},
		{name: "turn off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.SetSpotMarginTradeAutoRepay(t.Context(), tc.autoRepay)
			require.NoError(t, err, "SetSpotMarginTradeAutoRepay must not error")
			assert.Equal(t, types.Boolean(tc.autoRepay), result.AutoRepay, "SetSpotMarginTradeAutoRepay should return the saved setting")
		})
	}
}
