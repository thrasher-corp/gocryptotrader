package binance

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestCheckCollateralRepayRate(t *testing.T) {
	t.Parallel()
	_, err := e.CheckCollateralRepayRate(t.Context(), currency.EMPTYCODE, currency.USDT)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "CheckCollateralRepayRate must reject an empty loan coin")
	_, err = e.CheckCollateralRepayRate(t.Context(), currency.BTC, currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "CheckCollateralRepayRate must reject an empty collateral coin")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.CheckCollateralRepayRate(t.Context(), currency.BTC, currency.USDT)
	require.NoError(t, err, "CheckCollateralRepayRate must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FlexibleLoanCollateralRepayRateResponse{
			LoanCoin:       currency.BTC,
			CollateralCoin: currency.USDT,
			Rate:           0.00001612,
		}
		assert.Equal(t, exp, result, "CheckCollateralRepayRate should decode every field")
		return
	}
	assert.Positive(t, result.Rate.Float64(), "CheckCollateralRepayRate should return a rate")
}

func TestFlexibleLoanAdjustLTV(t *testing.T) {
	t.Parallel()
	_, err := e.FlexibleLoanAdjustLTV(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "FlexibleLoanAdjustLTV must reject a nil request")
	_, err = e.FlexibleLoanAdjustLTV(t.Context(), &FlexibleLoanAdjustLTVRequest{CollateralCoin: currency.BTC, AdjustmentAmount: 1, Direction: "REDUCED"})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "FlexibleLoanAdjustLTV must reject an empty loan coin")
	_, err = e.FlexibleLoanAdjustLTV(t.Context(), &FlexibleLoanAdjustLTVRequest{LoanCoin: currency.USDT, AdjustmentAmount: 1, Direction: "REDUCED"})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "FlexibleLoanAdjustLTV must reject an empty collateral coin")
	_, err = e.FlexibleLoanAdjustLTV(t.Context(), &FlexibleLoanAdjustLTVRequest{LoanCoin: currency.USDT, CollateralCoin: currency.BTC, Direction: "REDUCED"})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "FlexibleLoanAdjustLTV must reject a zero amount")
	_, err = e.FlexibleLoanAdjustLTV(t.Context(), &FlexibleLoanAdjustLTVRequest{LoanCoin: currency.USDT, CollateralCoin: currency.BTC, AdjustmentAmount: 1})
	require.ErrorIs(t, err, errLTVAdjustmentDirectionRequired, "FlexibleLoanAdjustLTV must reject an empty direction")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.FlexibleLoanAdjustLTV(t.Context(), &FlexibleLoanAdjustLTVRequest{
		LoanCoin:         currency.USDT,
		CollateralCoin:   currency.BTC,
		AdjustmentAmount: 1,
		Direction:        "REDUCED",
	})
	require.NoError(t, err, "FlexibleLoanAdjustLTV must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FlexibleLoanAdjustLTVResponse{
			LoanCoin:         currency.USDT,
			CollateralCoin:   currency.BTC,
			Direction:        "REDUCED",
			AdjustmentAmount: 1,
			CurrentLTV:       0.62,
			Status:           "Succeeds",
		}
		assert.Equal(t, exp, result, "FlexibleLoanAdjustLTV should decode every field")
		return
	}
	assert.NotEmpty(t, result.Status, "FlexibleLoanAdjustLTV should return a status")
}

func TestFlexibleLoanAdjustLTVResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	exp := FlexibleLoanAdjustLTVResponse{
		LoanCoin:         currency.USDT,
		CollateralCoin:   currency.BTC,
		Direction:        "REDUCED",
		AdjustmentAmount: 1,
		CurrentLTV:       0.62,
		Status:           "Succeeds",
	}
	for _, tc := range []struct {
		name string
		data string
	}{
		{"documented adjustmentAmount", `{"loanCoin":"USDT","collateralCoin":"BTC","direction":"REDUCED","adjustmentAmount":"1","currentLTV":"0.62","status":"Succeeds"}`},
		{"v1 amount", `{"loanCoin":"USDT","collateralCoin":"BTC","direction":"REDUCED","amount":"1","currentLTV":"0.62","status":"Succeeds"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got FlexibleLoanAdjustLTVResponse
			require.NoError(t, json.Unmarshal([]byte(tc.data), &got), "Unmarshal must not error")
			assert.Equal(t, exp, got, "Unmarshal should decode every field")
		})
	}
	var got FlexibleLoanAdjustLTVResponse
	assert.Error(t, json.Unmarshal([]byte(`{"amount":true}`), &got), "Unmarshal should reject a non-numeric amount")

	// Which field holds the amount depends on which the reply sends, not on the value decoded so far
	for _, tc := range []struct {
		name    string
		initial types.Number
		data    string
		exp     types.Number
	}{
		{"v1 amount into a reused value", 3.5, `{"amount":"7.5"}`, 7.5},
		{"documented zero beside a v1 amount", 0, `{"adjustmentAmount":"0","amount":"7.5"}`, 0},
		{"documented null into a reused value", 3.5, `{"adjustmentAmount":null}`, 0},
		{"documented null beside a v1 amount", 3.5, `{"adjustmentAmount":null,"amount":"7.5"}`, 0},
		{"v1 null into a reused value", 3.5, `{"amount":null}`, 0},
		{"neither field", 3.5, `{"status":"Succeeds"}`, 3.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := FlexibleLoanAdjustLTVResponse{AdjustmentAmount: tc.initial}
			require.NoError(t, json.Unmarshal([]byte(tc.data), &got), "Unmarshal must not error")
			assert.Equal(t, tc.exp, got.AdjustmentAmount, "Unmarshal should take the amount from the field the reply sends")
		})
	}
}

func TestSentNumberUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		initial sentNumber
		data    string
		exp     sentNumber
	}{
		{"quoted number", sentNumber{}, `"1.5"`, sentNumber{value: 1.5, sent: true}},
		{"bare number", sentNumber{}, `7.5`, sentNumber{value: 7.5, sent: true}},
		{"negative number", sentNumber{}, `"-0.25"`, sentNumber{value: -0.25, sent: true}},
		{"an amount below a cent", sentNumber{}, `"0.005"`, sentNumber{value: 0.005, sent: true}},
		{"a bare amount below a cent", sentNumber{}, `0.005`, sentNumber{value: 0.005, sent: true}},
		{"zero", sentNumber{}, `"0"`, sentNumber{sent: true}},
		{"null into a reused value", sentNumber{value: 3.5}, `null`, sentNumber{sent: true}},
		{"empty string into a reused value", sentNumber{value: 3.5}, `""`, sentNumber{sent: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.initial
			require.NoError(t, got.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.exp, got, "UnmarshalJSON should decode the number and record that it was sent")
		})
	}
	t.Run("non-finite number", func(t *testing.T) {
		t.Parallel()
		var got sentNumber
		assert.ErrorIs(t, got.UnmarshalJSON([]byte(`"NaN"`)), types.ErrNonFiniteNumber, "UnmarshalJSON should return the number's error")
	})
}

func TestFlexibleLoanBorrow(t *testing.T) {
	t.Parallel()
	_, err := e.FlexibleLoanBorrow(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "FlexibleLoanBorrow must reject a nil request")
	_, err = e.FlexibleLoanBorrow(t.Context(), &FlexibleLoanBorrowRequest{CollateralCoin: currency.USDC, LoanAmount: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "FlexibleLoanBorrow must reject an empty loan coin")
	_, err = e.FlexibleLoanBorrow(t.Context(), &FlexibleLoanBorrowRequest{LoanCoin: currency.ATOM, LoanAmount: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "FlexibleLoanBorrow must reject an empty collateral coin")
	_, err = e.FlexibleLoanBorrow(t.Context(), &FlexibleLoanBorrowRequest{LoanCoin: currency.ATOM, CollateralCoin: currency.USDC})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "FlexibleLoanBorrow must reject no loan or collateral amount")

	t.Run("negative loan amount", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t, exactRequest{"signed POST sapi.test/sapi/v2/loan/flexible/borrow?collateralAmount=5&collateralCoin=USDC&loanAmount=-1&loanCoin=ATOM", `{"code":-1100,"msg":"Illegal characters found in a parameter."}`})
		_, err := ex.FlexibleLoanBorrow(t.Context(), &FlexibleLoanBorrowRequest{LoanCoin: currency.ATOM, CollateralCoin: currency.USDC, LoanAmount: -1, CollateralAmount: 5})
		assert.ErrorIs(t, err, errAPIResponse, "FlexibleLoanBorrow should return the refusal")
		assert.Equal(t, 1, sent(), "FlexibleLoanBorrow should send it for Binance to refuse")
	})

	t.Run("negative collateral amount", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t, exactRequest{"signed POST sapi.test/sapi/v2/loan/flexible/borrow?collateralAmount=-5&collateralCoin=USDC&loanAmount=1&loanCoin=ATOM", `{"code":-1100,"msg":"Illegal characters found in a parameter."}`})
		_, err := ex.FlexibleLoanBorrow(t.Context(), &FlexibleLoanBorrowRequest{LoanCoin: currency.ATOM, CollateralCoin: currency.USDC, LoanAmount: 1, CollateralAmount: -5})
		assert.ErrorIs(t, err, errAPIResponse, "FlexibleLoanBorrow should return the refusal")
		assert.Equal(t, 1, sent(), "FlexibleLoanBorrow should send it for Binance to refuse")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.FlexibleLoanBorrow(t.Context(), &FlexibleLoanBorrowRequest{
		LoanCoin:       currency.ATOM,
		LoanAmount:     1,
		CollateralCoin: currency.USDC,
	})
	require.NoError(t, err, "FlexibleLoanBorrow must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FlexibleLoanBorrowResponse{
			LoanCoin:         currency.ATOM,
			LoanAmount:       1,
			CollateralCoin:   currency.USDC,
			CollateralAmount: 7.69,
			Status:           "Succeeds",
		}
		assert.Equal(t, exp, result, "FlexibleLoanBorrow should decode every field")
		return
	}
	assert.NotEmpty(t, result.Status, "FlexibleLoanBorrow should return a status")
}

func TestFlexibleLoanRepay(t *testing.T) {
	t.Parallel()
	_, err := e.FlexibleLoanRepay(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "FlexibleLoanRepay must reject a nil request")
	_, err = e.FlexibleLoanRepay(t.Context(), &FlexibleLoanRepayRequest{CollateralCoin: currency.USDC, RepayAmount: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "FlexibleLoanRepay must reject an empty loan coin")
	_, err = e.FlexibleLoanRepay(t.Context(), &FlexibleLoanRepayRequest{LoanCoin: currency.ATOM, RepayAmount: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "FlexibleLoanRepay must reject an empty collateral coin")
	_, err = e.FlexibleLoanRepay(t.Context(), &FlexibleLoanRepayRequest{LoanCoin: currency.ATOM, CollateralCoin: currency.USDC, FullRepayment: true})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "FlexibleLoanRepay must reject a zero repay amount")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	for _, tc := range []struct {
		name string
		req  *FlexibleLoanRepayRequest
		exp  *FlexibleLoanRepayResponse
	}{
		{
			name: "partial with loan asset",
			req:  &FlexibleLoanRepayRequest{LoanCoin: currency.ATOM, CollateralCoin: currency.USDC, RepayAmount: 1, CollateralReturn: new(false), RepaymentType: 1},
			exp: &FlexibleLoanRepayResponse{
				LoanCoin:            currency.ATOM,
				CollateralCoin:      currency.USDC,
				RemainingDebt:       0.5,
				RemainingCollateral: 7.69,
				CurrentLTV:          0.33,
				RepayStatus:         "REPAID",
			},
		},
		{
			name: "full with collateral",
			req:  &FlexibleLoanRepayRequest{LoanCoin: currency.ATOM, CollateralCoin: currency.USDC, RepayAmount: 1.5, CollateralReturn: new(true), FullRepayment: true, RepaymentType: 2},
			exp: &FlexibleLoanRepayResponse{
				LoanCoin:       currency.ATOM,
				CollateralCoin: currency.USDC,
				FullRepayment:  true,
				RepayStatus:    "REPAID",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.FlexibleLoanRepay(t.Context(), tc.req)
			require.NoError(t, err, "FlexibleLoanRepay must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "FlexibleLoanRepay should decode every field")
				return
			}
			assert.NotEmpty(t, result.RepayStatus, "FlexibleLoanRepay should return a repayment status")
		})
	}
}

func TestFlexibleLoanAssetsData(t *testing.T) {
	t.Parallel()
	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v2/loan/flexible/loanable/data?loanCoin=ATOM", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.FlexibleLoanAssetsData(ctx, currency.ATOM)
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.FlexibleLoanAssetsData(t.Context(), currency.EMPTYCODE)
	require.NoError(t, err, "FlexibleLoanAssetsData must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FlexibleLoanAssetsDataResponse{
			Rows: []FlexibleLoanAsset{
				{
					LoanCoin:             currency.ATOM,
					FlexibleInterestRate: 0.00000491,
					FlexibleMinimumLimit: 100,
					FlexibleMaximumLimit: 1000000,
				},
				{
					LoanCoin:             currency.USDT,
					FlexibleInterestRate: 0.00000512,
					FlexibleMinimumLimit: 10,
					FlexibleMaximumLimit: 5000000,
				},
			},
			Total: 2,
		}
		assert.Equal(t, exp, result, "FlexibleLoanAssetsData should decode every field")
		return
	}
	assert.NotEmpty(t, result.Rows, "FlexibleLoanAssetsData should return loanable assets")
}

func TestFlexibleLoanBorrowHistory(t *testing.T) {
	t.Parallel()
	_, err := e.FlexibleLoanBorrowHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "FlexibleLoanBorrowHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.FlexibleLoanBorrowHistory(t.Context(), &FlexibleLoanHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "FlexibleLoanBorrowHistory must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.FlexibleLoanBorrowHistory(t.Context(), &FlexibleLoanHistoryRequest{StartTime: startTime, EndTime: endTime, Current: 1, Limit: 100})
	require.NoError(t, err, "FlexibleLoanBorrowHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FlexibleLoanBorrowHistoryResponse{
			Rows: []FlexibleLoanBorrowRecord{
				{
					LoanCoin:                currency.ATOM,
					InitialLoanAmount:       1,
					CollateralCoin:          currency.USDC,
					InitialCollateralAmount: 7.69,
					BorrowTime:              types.Time(time.Unix(1744156800, 0)),
					Status:                  "SUCCESS",
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "FlexibleLoanBorrowHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "FlexibleLoanBorrowHistory should return a result")
}

func TestFlexibleCollateralAssetsData(t *testing.T) {
	t.Parallel()
	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v2/loan/flexible/collateral/data?collateralCoin=USDC", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.FlexibleCollateralAssetsData(ctx, currency.USDC)
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.FlexibleCollateralAssetsData(t.Context(), currency.EMPTYCODE)
	require.NoError(t, err, "FlexibleCollateralAssetsData must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FlexibleCollateralAssetsDataResponse{
			Rows: []FlexibleLoanCollateralAsset{
				{
					CollateralCoin: currency.USDC,
					InitialLTV:     0.65,
					MarginCallLTV:  0.75,
					LiquidationLTV: 0.83,
					MaximumLimit:   1000000,
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "FlexibleCollateralAssetsData should decode every field")
		return
	}
	assert.NotEmpty(t, result.Rows, "FlexibleCollateralAssetsData should return collateral assets")
}

func TestGetFlexibleLoanLiquidationHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetFlexibleLoanLiquidationHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFlexibleLoanLiquidationHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetFlexibleLoanLiquidationHistory(t.Context(), &FlexibleLoanHistoryRequest{LoanCoin: currency.BTC, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFlexibleLoanLiquidationHistory must reject a start after the end")

	t.Run("fee in another coin than the collateral", func(t *testing.T) {
		t.Parallel()
		var coins FlexibleLoanLiquidation
		require.NoError(t, json.Unmarshal([]byte(`{"collateralCoin":"BNB","liquidationFeeCoin":"USDT"}`), &coins), "Unmarshal must not error")
		assert.Equal(t, FlexibleLoanLiquidation{CollateralCoin: currency.BNB, LiquidationFeeCoin: currency.USDT}, coins, "the fee should keep its own coin")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFlexibleLoanLiquidationHistory(t.Context(), &FlexibleLoanHistoryRequest{LoanCoin: currency.BTC, StartTime: startTime, EndTime: endTime, Current: 1, Limit: 100})
	require.NoError(t, err, "GetFlexibleLoanLiquidationHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FlexibleLoanLiquidationHistoryResponse{
			Rows: []FlexibleLoanLiquidation{
				{
					LoanCoin:                    currency.BTC,
					LiquidationDebt:             0.01,
					CollateralCoin:              currency.USDT,
					LiquidationCollateralAmount: 750,
					ReturnCollateralAmount:      0.2,
					LiquidationFee:              1.2,
					LiquidationFeeCoin:          currency.USDT,
					LiquidationStartingPrice:    75012.5,
					LiquidationStartingTime:     types.Time(time.Unix(1744156800, 0)),
					Status:                      "Liquidated",
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetFlexibleLoanLiquidationHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFlexibleLoanLiquidationHistory should return a result")
}

func TestFlexibleLoanLTVAdjustmentHistory(t *testing.T) {
	t.Parallel()
	_, err := e.FlexibleLoanLTVAdjustmentHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "FlexibleLoanLTVAdjustmentHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.FlexibleLoanLTVAdjustmentHistory(t.Context(), &FlexibleLoanHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "FlexibleLoanLTVAdjustmentHistory must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.FlexibleLoanLTVAdjustmentHistory(t.Context(), &FlexibleLoanHistoryRequest{StartTime: startTime, EndTime: endTime, Current: 1, Limit: 100})
	require.NoError(t, err, "FlexibleLoanLTVAdjustmentHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FlexibleLoanLTVAdjustmentHistoryResponse{
			Rows: []FlexibleLoanLTVAdjustment{
				{
					LoanCoin:         currency.USDT,
					CollateralCoin:   currency.BTC,
					Direction:        "ADDITIONAL",
					CollateralAmount: 0.005,
					PreLTV:           0.78,
					AfterLTV:         0.56,
					AdjustTime:       types.Time(time.Unix(1744156800, 0)),
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "FlexibleLoanLTVAdjustmentHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "FlexibleLoanLTVAdjustmentHistory should return a result")
}

func TestFlexibleLoanOngoingOrders(t *testing.T) {
	t.Parallel()
	_, err := e.FlexibleLoanOngoingOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "FlexibleLoanOngoingOrders must reject a nil request")

	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v2/loan/flexible/ongoing/orders?collateralCoin=USDC&current=2&limit=10&loanCoin=ATOM", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.FlexibleLoanOngoingOrders(ctx, &FlexibleLoanOngoingOrdersRequest{LoanCoin: currency.ATOM, CollateralCoin: currency.USDC, Current: 2, Limit: 10})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.FlexibleLoanOngoingOrders(t.Context(), &FlexibleLoanOngoingOrdersRequest{})
	require.NoError(t, err, "FlexibleLoanOngoingOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FlexibleLoanOngoingOrdersResponse{
			Rows: []FlexibleLoanOngoingOrder{
				{
					LoanCoin:         currency.ATOM,
					TotalDebt:        1.0001,
					CollateralCoin:   currency.USDC,
					CollateralAmount: 7.69,
					CurrentLTV:       0.57,
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "FlexibleLoanOngoingOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "FlexibleLoanOngoingOrders should return a result")
}

func TestFlexibleLoanRepayHistory(t *testing.T) {
	t.Parallel()
	_, err := e.FlexibleLoanRepayHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "FlexibleLoanRepayHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.FlexibleLoanRepayHistory(t.Context(), &FlexibleLoanHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "FlexibleLoanRepayHistory must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.FlexibleLoanRepayHistory(t.Context(), &FlexibleLoanHistoryRequest{StartTime: startTime, EndTime: endTime, Current: 1, Limit: 100})
	require.NoError(t, err, "FlexibleLoanRepayHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FlexibleLoanRepayHistoryResponse{
			Rows: []FlexibleLoanRepayment{
				{
					LoanCoin:         currency.ATOM,
					RepayAmount:      0.5,
					CollateralCoin:   currency.USDC,
					CollateralReturn: 3.84,
					RepayStatus:      "REPAID",
					RepayTime:        types.Time(time.Unix(1744156800, 0)),
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "FlexibleLoanRepayHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "FlexibleLoanRepayHistory should return a result")
}

func TestFlexibleLoanHistoryParams(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	for _, tc := range []struct {
		name string
		req  *FlexibleLoanHistoryRequest
		exp  url.Values
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "start after end", req: &FlexibleLoanHistoryRequest{LoanCoin: currency.BTC, StartTime: endTime, EndTime: startTime}, err: common.ErrStartAfterEnd},
		{name: "no filter", req: &FlexibleLoanHistoryRequest{}, exp: url.Values{}},
		{
			name: "every parameter",
			req:  &FlexibleLoanHistoryRequest{LoanCoin: currency.USDT, CollateralCoin: currency.BTC, StartTime: startTime, EndTime: endTime, Current: 1, Limit: 100},
			exp:  url.Values{"loanCoin": {"USDT"}, "collateralCoin": {"BTC"}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "current": {"1"}, "limit": {"100"}},
		},
		{name: "lower-case coins", req: &FlexibleLoanHistoryRequest{LoanCoin: currency.NewCode("atom"), CollateralCoin: currency.NewCode("usdc")}, exp: url.Values{"loanCoin": {"ATOM"}, "collateralCoin": {"USDC"}}},
		{name: "start time alone", req: &FlexibleLoanHistoryRequest{StartTime: startTime}, exp: url.Values{"startTime": {"1744103854944"}}},
		{name: "end time alone", req: &FlexibleLoanHistoryRequest{EndTime: endTime}, exp: url.Values{"endTime": {"1744190254944"}}},
		{name: "loan coin alone", req: &FlexibleLoanHistoryRequest{LoanCoin: currency.USDT}, exp: url.Values{"loanCoin": {"USDT"}}},
		{name: "collateral coin alone", req: &FlexibleLoanHistoryRequest{CollateralCoin: currency.BTC}, exp: url.Values{"collateralCoin": {"BTC"}}},
		{name: "page alone", req: &FlexibleLoanHistoryRequest{Current: 2}, exp: url.Values{"current": {"2"}}},
		{name: "limit alone", req: &FlexibleLoanHistoryRequest{Limit: 50}, exp: url.Values{"limit": {"50"}}},
		{name: "limit of one", req: &FlexibleLoanHistoryRequest{Limit: 1}, exp: url.Values{"limit": {"1"}}},
		{name: "page 256 with a limit of one", req: &FlexibleLoanHistoryRequest{Current: 256, Limit: 1}, exp: url.Values{"current": {"256"}, "limit": {"1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := flexibleLoanHistoryParams(tc.req)
			require.ErrorIs(t, err, tc.err, "flexibleLoanHistoryParams must return the expected error")
			assert.Equal(t, tc.exp, params, "flexibleLoanHistoryParams should return the expected parameters")
		})
	}
}
