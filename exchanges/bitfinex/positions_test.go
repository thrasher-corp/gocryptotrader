package bitfinex

import (
	"io"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// newRequestCheckExchange returns an exchange whose REST requests must be those given, in order, each its method, path
// as sent, with any query, and body separated by spaces, and each answered with response and status, for request shapes
// a recorded fixture cannot show, such as the exact text of a number
func newRequestCheckExchange(t *testing.T, status int, response string, requests ...string) *Exchange {
	t.Helper()
	var mu sync.Mutex
	var sent int
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, len(requests), sent, "Every expected request should be sent")
	})
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err, "Reading the request body should not error")
		mu.Lock()
		if assert.Less(t, sent, len(requests), "Only the expected requests should be sent") {
			assert.Equal(t, requests[sent], r.Method+" "+r.URL.RequestURI()+" "+string(body), "The request should reach the expected endpoint with the expected body")
		}
		sent++
		mu.Unlock()
		w.WriteHeader(status)
		_, err = w.Write([]byte(response))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

// activePositionOfType returns one of the account's active positions of a type, skipping a live test when it has none
func activePositionOfType(t *testing.T, positionType uint64) *PositionResponse {
	t.Helper()
	positions, err := e.GetActivePositions(t.Context())
	require.NoError(t, err, "GetActivePositions must not error")
	for i := range positions {
		if positions[i].Type == positionType {
			return &positions[i]
		}
	}
	t.Skipf("The account has no active position of type %d", positionType)
	return nil
}

func TestGetMarginInfoBase(t *testing.T) {
	t.Parallel()
	t.Run("the account's base margin info", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetMarginInfoBase(t.Context())
		require.NoError(t, err, "GetMarginInfoBase must not error")
		if mockTests {
			exp := &MarginInfoBaseResponse{
				Key: "base",
				Info: MarginInfoBase{
					UserProfitLoss: -3631.798995959999,
					UserSwaps:      5.6376,
					MarginBalance:  299933.09380832,
					MarginNet:      296301.29481236,
					MarginMinimum:  4975.291049394,
				},
			}
			assert.Equal(t, exp, result, "GetMarginInfoBase should decode every field")
		} else {
			assert.Equal(t, "base", result.Key, "GetMarginInfoBase should return the base margin info")
		}
	})

	_, err := newResponseServerExchange(t, `null`).GetMarginInfoBase(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetMarginInfoBase should error for a null response")
	_, err = newUnavailableServerExchange(t).GetMarginInfoBase(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetMarginInfoBase should return the request failure")
}

func TestGetMarginInfoBySymbol(t *testing.T) {
	t.Parallel()
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"", "t", "fUSD", "base", "sym_all"} {
		t.Run(subtestName(symbol), func(t *testing.T) {
			_, err := e.GetMarginInfoBySymbol(t.Context(), symbol)
			assert.ErrorIsf(t, err, errTradingSymbolRequired, "GetMarginInfoBySymbol should refuse symbol %q", symbol)
		})
	}

	t.Run("the account's margin info on a pair", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetMarginInfoBySymbol(t.Context(), "tBTCUSD")
		require.NoError(t, err, "GetMarginInfoBySymbol must not error")
		if mockTests {
			exp := &MarginInfoSymbolResponse{
				Key:    "sym",
				Symbol: "tBTCUSD",
				Info: MarginInfoSymbol{
					TradableBalance: 854774.7939165855,
					GrossBalance:    909999.9796645334,
					BuyAmount:       52.08334097688924,
					SellAmount:      62.676711921295684,
				},
			}
			assert.Equal(t, exp, result, "GetMarginInfoBySymbol should decode every field")
		} else {
			assert.Equal(t, "tBTCUSD", result.Symbol, "GetMarginInfoBySymbol should return the pair's margin info")
		}
	})

	_, err := newResponseServerExchange(t, `null`).GetMarginInfoBySymbol(t.Context(), "tBTCUSD")
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetMarginInfoBySymbol should error for a null response")
	_, err = newUnavailableServerExchange(t).GetMarginInfoBySymbol(t.Context(), "tBTCUSD")
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetMarginInfoBySymbol should return the request failure")
}

func TestGetMarginInfoAllSymbols(t *testing.T) {
	t.Parallel()
	t.Run("the account's margin info on every pair", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetMarginInfoAllSymbols(t.Context())
		require.NoError(t, err, "GetMarginInfoAllSymbols must not error")
		if mockTests {
			exp := []MarginInfoSymbolResponse{{
				Key:    "sym",
				Symbol: "tBTCUSD",
				Info: MarginInfoSymbol{
					TradableBalance: 909998.8707081091,
					GrossBalance:    909998.8707081091,
					BuyAmount:       54.66115273354812,
					SellAmount:      61.63633640667225,
				},
			}}
			assert.Equal(t, exp, result, "GetMarginInfoAllSymbols should decode every field")
		} else {
			assert.NotEmpty(t, result, "GetMarginInfoAllSymbols should return every margin pair's info")
		}
	})

	_, err := newUnavailableServerExchange(t).GetMarginInfoAllSymbols(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetMarginInfoAllSymbols should return the request failure")
}

func TestGetActivePositions(t *testing.T) {
	t.Parallel()
	t.Run("the account's active positions", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetActivePositions(t.Context())
		require.NoError(t, err, "GetActivePositions must not error")
		if mockTests {
			exp := []PositionResponse{{
				Symbol:               "tBTCUSD",
				Status:               "ACTIVE",
				Amount:               0.0195,
				BasePrice:            8565.0267019,
				ProfitLoss:           -0.33455568705000516,
				ProfitLossPercentage: -0.0003117550117425625,
				LiquidationPrice:     7045.876419249083,
				Leverage:             3.0673001895895604,
				ID:                   142355652,
				CreatedAt:            types.Time(time.UnixMilli(1574002216000)),
				UpdatedAt:            types.Time(time.UnixMilli(1574002216000)),
				Meta:                 json.RawMessage(`{"reason":"TRADE","order_id":34271018124,"liq_stage":null,"trade_price":"8565.0267019","trade_amount":"0.0195","order_id_oppo":34277498022}`),
			}, {
				Symbol:               "tBTCF0:USTF0",
				Status:               "ACTIVE",
				Amount:               0.2,
				BasePrice:            80000,
				ProfitLoss:           -12.5,
				ProfitLossPercentage: -0.0625,
				LiquidationPrice:     79400,
				Leverage:             80,
				ID:                   142355653,
				CreatedAt:            types.Time(time.UnixMilli(1792022400000)),
				UpdatedAt:            types.Time(time.UnixMilli(1792026000000)),
				Type:                 PositionTypeDerivative,
				Collateral:           200,
				MinimumCollateral:    160,
				Meta:                 json.RawMessage(`{"reason":"TRADE","order_id":1747566430,"liq_stage":null,"trade_price":"80000","trade_amount":"0.2","order_id_oppo":1747566431}`),
			}}
			assert.Equal(t, exp, result, "GetActivePositions should decode every field")
		} else {
			for i := range result {
				assert.Truef(t, isTradingSymbol(result[i].Symbol), "GetActivePositions should return position %d's trading pair", i)
			}
		}
	})

	_, err := newUnavailableServerExchange(t).GetActivePositions(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetActivePositions should return the request failure")
}

func TestClaimPosition(t *testing.T) {
	t.Parallel()
	_, err := e.ClaimPosition(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ClaimPosition must reject a nil request")
	_, err = e.ClaimPosition(t.Context(), &ClaimPositionRequest{Amount: 0.001})
	require.ErrorIs(t, err, errPositionIDRequired, "ClaimPosition must require a position ID")

	// ClaimPosition settles a position, which a test cannot undo, so the live case names a position no account holds
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The mock records no reply to a request built to be refused")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.ClaimPosition(t.Context(), &ClaimPositionRequest{PositionID: liveForeignID, Amount: 0.001})
		requireRefusedOnMerits(t, err, "ClaimPosition")
	})

	if mockTests && !e.HTTPRecording {
		result, err := e.ClaimPosition(t.Context(), &ClaimPositionRequest{PositionID: 142031891, Amount: 0.001})
		require.NoError(t, err, "ClaimPosition must not error")
		exp := &Notification[PositionResponse]{
			Time: types.Time(time.UnixMilli(1568650414540)),
			Type: "pm-req",
			Data: PositionResponse{
				Symbol:    "tBTCUSD",
				Status:    "ACTIVE",
				Amount:    -0.001,
				BasePrice: 10119,
				ID:        142031891,
				CreatedAt: types.Time(time.UnixMilli(1568650294000)),
				UpdatedAt: types.Time(time.UnixMilli(1568650294000)),
				// The docs give this endpoint's meta as a string holding JSON, where the others give an object
				Meta: json.RawMessage(`"{\"reason\": \"TRADE\", \"order_id\": 31089337681, \"liq_stage\": null, \"trade_price\": \"10119.0\", \"trade_amount\": \"-0.001\", \"user_id_oppo\": 183923, \"order_id_oppo\": 31089692490}"`),
			},
			Status: NotificationStatusSuccess,
		}
		assert.Equal(t, exp, result, "ClaimPosition should decode every field")
	}

	for amount, body := range map[float64]string{
		0:                  `{"id":142031891}`,
		1.12345678:         `{"id":142031891,"amount":"1.12345678"}`,
		-1.12345678:        `{"id":142031891,"amount":"-1.12345678"}`,
		1234567.1234567892: `{"id":142031891,"amount":"1234567.1234567892"}`,
	} {
		t.Run("an amount of "+strconv.FormatFloat(amount, 'f', -1, 64), func(t *testing.T) {
			t.Parallel()
			_, err := newRequestCheckExchange(t, http.StatusOK, `["error",10001,"claim refused"]`, "POST /v2/auth/w/position/claim "+body).
				ClaimPosition(t.Context(), &ClaimPositionRequest{PositionID: 142031891, Amount: amount})
			var apiErr *APIError
			assert.ErrorAsf(t, err, &apiErr, "ClaimPosition should return the error Bitfinex reports for an amount of %v", amount)
		})
	}

	_, err = newResponseServerExchange(t, `null`).ClaimPosition(t.Context(), &ClaimPositionRequest{PositionID: 142031891})
	assert.ErrorIs(t, err, common.ErrNoResponse, "ClaimPosition should error for a null response")
	_, err = newUnavailableServerExchange(t).ClaimPosition(t.Context(), &ClaimPositionRequest{PositionID: 142031891})
	assert.ErrorIs(t, err, request.ErrBadStatus, "ClaimPosition should return the request failure")
}

func TestIncreasePosition(t *testing.T) {
	t.Parallel()
	_, err := e.IncreasePosition(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "IncreasePosition must reject a nil request")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"", "fUSD"} {
		t.Run(subtestName(symbol), func(t *testing.T) {
			_, err = e.IncreasePosition(t.Context(), &IncreasePositionRequest{Symbol: symbol, Amount: 1})
			require.ErrorIsf(t, err, errTradingSymbolRequired, "IncreasePosition must refuse symbol %q", symbol)
		})
	}
	_, err = e.IncreasePosition(t.Context(), &IncreasePositionRequest{Symbol: "tBTCUSD"})
	require.ErrorIs(t, err, errInvalidAmount, "IncreasePosition must refuse a zero amount")

	// IncreasePosition opens or grows a position, which a test cannot undo, so the live case names a pair Bitfinex lists
	// nowhere
	t.Run("live", func(t *testing.T) {
		if mockTests {
			t.Skip("The mock records no reply to a request built to be refused")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.IncreasePosition(t.Context(), &IncreasePositionRequest{Symbol: "t" + liveUnlistedCurrency.String() + ":USD", Amount: 1})
		requireRefusedOnMerits(t, err, "IncreasePosition")
	})

	if mockTests && !e.HTTPRecording {
		result, err := e.IncreasePosition(t.Context(), &IncreasePositionRequest{Symbol: "tBTCUSD", Amount: 1})
		require.NoError(t, err, "IncreasePosition must not error")
		exp := &Notification[PositionResponse]{
			Time:   types.Time(time.UnixMilli(1612447904081)),
			Type:   "pmi-req",
			Data:   PositionResponse{Symbol: "tBTCUSD", Amount: 1, BasePrice: 100},
			Status: NotificationStatusSuccess,
			Text:   "Submitting position increase.",
		}
		assert.Equal(t, exp, result, "IncreasePosition should decode every field")
	}

	for name, tc := range map[string]struct {
		amount float64
		sent   string
	}{
		"a short position":         {amount: -1.5, sent: "-1.5"},
		"every digit of an amount": {amount: 1234567.1234567892, sent: "1234567.1234567892"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := newRequestCheckExchange(t, http.StatusOK, `["error",10001,"increase refused"]`, `POST /v2/auth/w/position/increase {"symbol":"tBTCUSD","amount":"`+tc.sent+`"}`).
				IncreasePosition(t.Context(), &IncreasePositionRequest{Symbol: "tBTCUSD", Amount: tc.amount})
			var apiErr *APIError
			assert.ErrorAs(t, err, &apiErr, "IncreasePosition should send the amount exactly, and return the error Bitfinex reports")
		})
	}

	_, err = newResponseServerExchange(t, `null`).IncreasePosition(t.Context(), &IncreasePositionRequest{Symbol: "tBTCUSD", Amount: 1})
	assert.ErrorIs(t, err, common.ErrNoResponse, "IncreasePosition should error for a null response")
	_, err = newUnavailableServerExchange(t).IncreasePosition(t.Context(), &IncreasePositionRequest{Symbol: "tBTCUSD", Amount: 1})
	assert.ErrorIs(t, err, request.ErrBadStatus, "IncreasePosition should return the request failure")
}

func TestGetIncreasePositionInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetIncreasePositionInfo(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetIncreasePositionInfo must reject a nil request")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"", "fUSD"} {
		t.Run(subtestName(symbol), func(t *testing.T) {
			_, err = e.GetIncreasePositionInfo(t.Context(), &IncreasePositionInfoRequest{Symbol: symbol})
			require.ErrorIsf(t, err, errTradingSymbolRequired, "GetIncreasePositionInfo must refuse symbol %q", symbol)
		})
	}

	req := &IncreasePositionInfoRequest{Symbol: "tBTCUSD", Amount: 1.5}
	if !mockTests {
		req.Amount = 0.001
	}
	t.Run("the account's position increase info", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetIncreasePositionInfo(t.Context(), req)
		require.NoError(t, err, "GetIncreasePositionInfo must not error")
		if mockTests {
			exp := &IncreasePositionInfoResponse{
				Position: IncreasePositionInfoPosition{MaximumPosition: 10, CurrentPosition: 0.1},
				Balance: IncreasePositionInfoBalance{
					BaseCurrencyBalance: 1.09965743,
					TradableBalance: IncreasePositionInfoTradableBalance{
						QuoteCurrency:      516734.60048924293,
						QuoteCurrencyTotal: 518415.66409424297,
						BaseCurrency:       11.5085657124553,
						BaseCurrencyTotal:  11.702877580552862,
					},
					FundingAvailable: 6843080.04050819,
				},
				Funding:         IncreasePositionInfoFunding{Value: 1.5, Required: 63345},
				FundingCurrency: IncreasePositionInfoFundingCurrency{ValueCurrency: currency.BTC, RequiredCurrency: currency.USD},
			}
			assert.Equal(t, exp, result, "GetIncreasePositionInfo should decode every field")
		} else {
			assert.False(t, result.FundingCurrency.RequiredCurrency.IsEmpty(), "GetIncreasePositionInfo should return the funding's currency")
		}
	})

	for amount, body := range map[float64]string{0: `{"symbol":"tBTCUSD"}`, -1.5: `{"symbol":"tBTCUSD","amount":"-1.5"}`, 1234567.1234567892: `{"symbol":"tBTCUSD","amount":"1234567.1234567892"}`} {
		t.Run("an amount of "+strconv.FormatFloat(amount, 'f', -1, 64), func(t *testing.T) {
			t.Parallel()
			_, err := newRequestCheckExchange(t, http.StatusOK, `[[10,0.1],[1.09,[516734.6,518415.6,11.5,11.7,null,null,null,null],6843080.04],null,null,[1.5,63345],["BTC","USD"]]`, "POST /v2/auth/r/position/increase/info "+body).
				GetIncreasePositionInfo(t.Context(), &IncreasePositionInfoRequest{Symbol: "tBTCUSD", Amount: amount})
			assert.NoErrorf(t, err, "GetIncreasePositionInfo should not error for an amount of %v", amount)
		})
	}

	_, err = newResponseServerExchange(t, `null`).GetIncreasePositionInfo(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetIncreasePositionInfo should error for a null response")
	_, err = newUnavailableServerExchange(t).GetIncreasePositionInfo(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetIncreasePositionInfo should return the request failure")
}

func TestGetPositionsHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetPositionsHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPositionsHistory must reject a nil request")
	_, err = e.GetPositionsHistory(t.Context(), &PositionsHistoryRequest{Start: time.UnixMilli(1574100000000), End: time.UnixMilli(1574000000000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPositionsHistory must refuse a reversed window")

	req := &PositionsHistoryRequest{Start: time.UnixMilli(1574000000000), End: time.UnixMilli(1574100000000), Limit: 50, PositionID: 142355652}
	if !mockTests {
		req = &PositionsHistoryRequest{Start: time.Now().AddDate(0, -1, 0), End: time.Now(), Limit: 50}
	}
	t.Run("the account's position history", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetPositionsHistory(t.Context(), req)
		require.NoError(t, err, "GetPositionsHistory must not error")
		if mockTests {
			exp := []PositionResponse{{
				Symbol:    "tBTCUSD",
				Status:    "CLOSED",
				BasePrice: 8639.50216298,
				ID:        142355652,
				CreatedAt: types.Time(time.UnixMilli(1574002216000)),
				UpdatedAt: types.Time(time.UnixMilli(1574003099000)),
			}}
			assert.Equal(t, exp, result, "GetPositionsHistory should decode every field")
		} else {
			for i := range result {
				assert.Truef(t, isTradingSymbol(result[i].Symbol), "GetPositionsHistory should return position %d's trading pair", i)
			}
		}
	})

	t.Run("one position", func(t *testing.T) {
		t.Parallel()
		_, err := newRequestCheckExchange(t, http.StatusOK, `[]`, `POST /v2/auth/r/positions/hist {"id":142355652}`).GetPositionsHistory(t.Context(), &PositionsHistoryRequest{PositionID: 142355652})
		assert.NoError(t, err, "GetPositionsHistory should not error")
	})

	_, err = newUnavailableServerExchange(t).GetPositionsHistory(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetPositionsHistory should return the request failure")
}

func TestGetPositionsSnapshot(t *testing.T) {
	t.Parallel()
	_, err := e.GetPositionsSnapshot(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPositionsSnapshot must reject a nil request")
	_, err = e.GetPositionsSnapshot(t.Context(), &PositionsSnapshotRequest{Start: time.UnixMilli(1579600000000), End: time.UnixMilli(1579500000000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPositionsSnapshot must refuse a reversed window")

	req := &PositionsSnapshotRequest{Start: time.UnixMilli(1579500000000), End: time.UnixMilli(1579600000000), Limit: 500, PositionID: 142661142}
	if !mockTests {
		req = &PositionsSnapshotRequest{Start: time.Now().AddDate(0, -1, 0), End: time.Now(), Limit: 50}
	}
	t.Run("the account's position snapshot", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetPositionsSnapshot(t.Context(), req)
		require.NoError(t, err, "GetPositionsSnapshot must not error")
		if mockTests {
			exp := []PositionResponse{{
				Symbol:    "tETHUSD",
				Status:    "ACTIVE",
				Amount:    -0.2,
				BasePrice: 167.01,
				ID:        142661142,
				CreatedAt: types.Time(time.UnixMilli(1579552390000)),
				UpdatedAt: types.Time(time.UnixMilli(1579552390000)),
			}}
			assert.Equal(t, exp, result, "GetPositionsSnapshot should decode every field")
		} else {
			for i := range result {
				assert.Truef(t, isTradingSymbol(result[i].Symbol), "GetPositionsSnapshot should return snapshot %d's trading pair", i)
			}
		}
	})

	t.Run("one position", func(t *testing.T) {
		t.Parallel()
		_, err := newRequestCheckExchange(t, http.StatusOK, `[]`, `POST /v2/auth/r/positions/snap {"id":142661142}`).GetPositionsSnapshot(t.Context(), &PositionsSnapshotRequest{PositionID: 142661142})
		assert.NoError(t, err, "GetPositionsSnapshot should not error")
	})

	_, err = newUnavailableServerExchange(t).GetPositionsSnapshot(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetPositionsSnapshot should return the request failure")
}

func TestGetPositionsAudit(t *testing.T) {
	t.Parallel()
	_, err := e.GetPositionsAudit(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPositionsAudit must reject a nil request")
	_, err = e.GetPositionsAudit(t.Context(), &PositionsAuditRequest{Start: time.UnixMilli(1574100000000), End: time.UnixMilli(1574000000000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPositionsAudit must refuse a reversed window")

	req := &PositionsAuditRequest{PositionIDs: []uint64{142358085}, Start: time.UnixMilli(1574000000000), End: time.UnixMilli(1574100000000), Limit: 250}
	if !mockTests {
		req = &PositionsAuditRequest{Start: time.Now().AddDate(0, -1, 0), End: time.Now(), Limit: 25}
	}
	t.Run("the account's position audit", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetPositionsAudit(t.Context(), req)
		require.NoError(t, err, "GetPositionsAudit must not error")
		if mockTests {
			exp := []PositionResponse{{
				Symbol:    "tETHUSD",
				Status:    "ACTIVE",
				Amount:    0.9682,
				BasePrice: 182.76,
				ID:        142358085,
				CreatedAt: types.Time(time.UnixMilli(1574088504000)),
				UpdatedAt: types.Time(time.UnixMilli(1574088504000)),
				Meta:      json.RawMessage(`{"reason":"TRADE","order_id":34319724780,"liq_stage":null,"trade_price":"182.76","trade_amount":"0.9682","user_id_oppo":411107,"order_id_oppo":34326729830}`),
			}}
			assert.Equal(t, exp, result, "GetPositionsAudit should decode every field")
		} else {
			for i := range result {
				assert.Truef(t, isTradingSymbol(result[i].Symbol), "GetPositionsAudit should return entry %d's trading pair", i)
			}
		}
	})

	t.Run("positions by their IDs", func(t *testing.T) {
		t.Parallel()
		_, err := newRequestCheckExchange(t, http.StatusOK, `[]`, `POST /v2/auth/r/positions/audit {"id":[142358085]}`).GetPositionsAudit(t.Context(), &PositionsAuditRequest{PositionIDs: []uint64{142358085}})
		assert.NoError(t, err, "GetPositionsAudit should not error")
	})

	_, err = newUnavailableServerExchange(t).GetPositionsAudit(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetPositionsAudit should return the request failure")
}

func TestUpdatePositionFundingType(t *testing.T) { //nolint:tparallel // The subtests share e in order, and the local cases reuse the input the account case selects
	t.Parallel()
	_, err := e.UpdatePositionFundingType(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "UpdatePositionFundingType must reject a nil request")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"", "fUSD"} {
		t.Run(subtestName(symbol), func(t *testing.T) {
			_, err = e.UpdatePositionFundingType(t.Context(), &UpdatePositionFundingTypeRequest{Symbol: symbol})
			require.ErrorIsf(t, err, errTradingSymbolRequired, "UpdatePositionFundingType must refuse symbol %q", symbol)
		})
	}
	_, err = e.UpdatePositionFundingType(t.Context(), &UpdatePositionFundingTypeRequest{Symbol: "tBTCUSD", FundingType: 2})
	require.ErrorIs(t, err, errInvalidPositionFundingType, "UpdatePositionFundingType must refuse an undocumented funding type")

	// Daily funding is type 0, which must be sent rather than left out
	_, err = newRequestCheckExchange(t, http.StatusOK, `[1753796568064,"puft-req",null,null,null,null,"SUCCESS",null]`,
		`POST /v2/auth/w/position/update/funding/type {"symbol":"tBTCUSD","type":0}`,
	).UpdatePositionFundingType(t.Context(), &UpdatePositionFundingTypeRequest{Symbol: "tBTCUSD", FundingType: PositionFundingTypeDaily})
	require.NoError(t, err, "UpdatePositionFundingType must not error for daily funding")

	req := &UpdatePositionFundingTypeRequest{Symbol: "tBTCUSD", FundingType: PositionFundingTypeTerm}
	// Serial, as the local cases after it reuse the request it selects
	t.Run("the funding type of a position of the account's", func(t *testing.T) {
		if !mockTests || e.HTTPRecording {
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			// Setting a position's own funding type leaves the account unchanged
			position := activePositionOfType(t, PositionTypeMargin)
			req = &UpdatePositionFundingTypeRequest{Symbol: position.Symbol, FundingType: position.MarginFundingType}
		}
		result, err := e.UpdatePositionFundingType(t.Context(), req)
		require.NoError(t, err, "UpdatePositionFundingType must not error")
		if mockTests && !e.HTTPRecording {
			exp := &Notification[json.RawMessage]{
				Time:   types.Time(time.UnixMilli(1753796568064)),
				Type:   "puft-req",
				Status: NotificationStatusSuccess,
				Text:   "Submitting position funding type update.",
			}
			assert.Equal(t, exp, result, "UpdatePositionFundingType should decode every field")
		} else {
			assert.Equal(t, NotificationStatusSuccess, result.Status, "UpdatePositionFundingType should succeed")
		}
	})

	_, err = newResponseServerExchange(t, `null`).UpdatePositionFundingType(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrNoResponse, "UpdatePositionFundingType should error for a null response")
	_, err = newUnavailableServerExchange(t).UpdatePositionFundingType(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "UpdatePositionFundingType should return the request failure")
}

func TestSetDerivativePositionCollateral(t *testing.T) {
	t.Parallel()
	_, err := e.SetDerivativePositionCollateral(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SetDerivativePositionCollateral must reject a nil request")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"", "fUSD"} {
		t.Run("symbol "+subtestName(symbol), func(t *testing.T) {
			_, err = e.SetDerivativePositionCollateral(t.Context(), &DerivativePositionCollateralRequest{Symbol: symbol, Collateral: 1})
			require.ErrorIsf(t, err, errTradingSymbolRequired, "SetDerivativePositionCollateral must refuse symbol %q", symbol)
		})
	}
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, collateral := range []float64{0, -1} {
		t.Run("collateral "+strconv.FormatFloat(collateral, 'f', -1, 64), func(t *testing.T) {
			_, err = e.SetDerivativePositionCollateral(t.Context(), &DerivativePositionCollateralRequest{Symbol: "tBTCF0:USTF0", Collateral: collateral})
			require.ErrorIsf(t, err, errInvalidPositionCollateral, "SetDerivativePositionCollateral must refuse collateral %v", collateral)
		})
	}

	// The docs take the collateral as a number, and encoding a float would send a small one in exponent notation
	for collateral, sent := range map[float64]string{1e-7: "0.0000001", 1234567.1234567892: "1234567.1234567892"} {
		t.Run("collateral "+sent, func(t *testing.T) {
			t.Parallel()
			_, err := newRequestCheckExchange(t, http.StatusOK, `[[1]]`, `POST /v2/auth/w/deriv/collateral/set {"symbol":"tBTCF0:USTF0","collateral":`+sent+`}`).
				SetDerivativePositionCollateral(t.Context(), &DerivativePositionCollateralRequest{Symbol: "tBTCF0:USTF0", Collateral: collateral})
			assert.NoError(t, err, "SetDerivativePositionCollateral should not error, sending the collateral exactly")
		})
	}

	req := &DerivativePositionCollateralRequest{Symbol: "tBTCF0:USTF0", Collateral: 1150.61}
	// Serial, as the local cases after it reuse the request it selects
	t.Run("the collateral of a derivative position of the account's", func(t *testing.T) {
		if !mockTests || e.HTTPRecording {
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			// Setting a position's own collateral leaves the account unchanged
			position := activePositionOfType(t, PositionTypeDerivative)
			if position.Collateral == 0 {
				t.Skip("The derivative position reports no collateral to set")
			}
			req = &DerivativePositionCollateralRequest{Symbol: position.Symbol, Collateral: position.Collateral}
		}
		result, err := e.SetDerivativePositionCollateral(t.Context(), req)
		require.NoError(t, err, "SetDerivativePositionCollateral must not error")
		assert.Equal(t, &DerivativePositionCollateralResponse{Success: true}, result, "SetDerivativePositionCollateral should report the collateral set")
		if mockTests && !e.HTTPRecording {
			_, err = e.SetDerivativePositionCollateral(t.Context(), &DerivativePositionCollateralRequest{Symbol: "tBTCF0:USTF0", Collateral: 1e9})
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr, "SetDerivativePositionCollateral must return the error Bitfinex reports")
			assert.Equal(t, &APIError{Code: 10020, Message: "collateral: insufficient"}, apiErr, "SetDerivativePositionCollateral should decode the reported error")
		}
	})

	// Serial, as the cases share req and SetDerivativePositionCollateral is called again after them
	for _, response := range []string{`null`, `[]`} {
		t.Run("response "+response, func(t *testing.T) {
			_, err = newResponseServerExchange(t, response).SetDerivativePositionCollateral(t.Context(), req)
			assert.ErrorIsf(t, err, common.ErrNoResponse, "SetDerivativePositionCollateral should error for response %s", response)
		})
	}
	_, err = newUnavailableServerExchange(t).SetDerivativePositionCollateral(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SetDerivativePositionCollateral should return the request failure")
}

func TestGetDerivativePositionCollateralLimits(t *testing.T) { //nolint:tparallel // The subtests share e in order, and the local cases reuse the input the account case selects
	t.Parallel()
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"", "t", "fUSD"} {
		t.Run(subtestName(symbol), func(t *testing.T) {
			_, err := e.GetDerivativePositionCollateralLimits(t.Context(), symbol)
			assert.ErrorIsf(t, err, errTradingSymbolRequired, "GetDerivativePositionCollateralLimits should refuse symbol %q", symbol)
		})
	}

	symbol := "tBTCF0:USTF0"
	// Serial, as the local cases after it reuse the symbol it selects
	t.Run("the account's derivative position collateral limits", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		if !mockTests {
			// Bitfinex calculates the limits only for a pair with an active position
			symbol = activePositionOfType(t, PositionTypeDerivative).Symbol
		}
		result, err := e.GetDerivativePositionCollateralLimits(t.Context(), symbol)
		require.NoError(t, err, "GetDerivativePositionCollateralLimits must not error")
		if mockTests {
			exp := &DerivativePositionCollateralLimitsResponse{MinimumCollateral: 18.289, MaximumCollateral: 896.67400419}
			assert.Equal(t, exp, result, "GetDerivativePositionCollateralLimits should decode every field")
		} else {
			assert.LessOrEqual(t, result.MinimumCollateral, result.MaximumCollateral, "GetDerivativePositionCollateralLimits should return a minimum within the maximum")
		}
	})

	_, err := newResponseServerExchange(t, `null`).GetDerivativePositionCollateralLimits(t.Context(), symbol)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetDerivativePositionCollateralLimits should error for a null response")
	_, err = newUnavailableServerExchange(t).GetDerivativePositionCollateralLimits(t.Context(), symbol)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetDerivativePositionCollateralLimits should return the request failure")
}

func TestIncreasePositionInfoResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `[[0.5,1.5],[10.5,[110.5,111.5,112.5,113.5],12.5],null,null,[40.5,41.5],["BTC","USD"]]`,
		IncreasePositionInfoResponse{
			Position: IncreasePositionInfoPosition{MaximumPosition: 0.5, CurrentPosition: 1.5},
			Balance: IncreasePositionInfoBalance{
				BaseCurrencyBalance: 10.5,
				TradableBalance:     IncreasePositionInfoTradableBalance{QuoteCurrency: 110.5, QuoteCurrencyTotal: 111.5, BaseCurrency: 112.5, BaseCurrencyTotal: 113.5},
				FundingAvailable:    12.5,
			},
			Funding:         IncreasePositionInfoFunding{Value: 40.5, Required: 41.5},
			FundingCurrency: IncreasePositionInfoFundingCurrency{ValueCurrency: currency.BTC, RequiredCurrency: currency.USD},
		})
	testTupleRefusesObject[IncreasePositionInfoResponse](t)
}

func TestIncreasePositionInfoPositionUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `[0.5,1.5]`, IncreasePositionInfoPosition{MaximumPosition: 0.5, CurrentPosition: 1.5})
	testTupleRefusesObject[IncreasePositionInfoPosition](t)
}

func TestIncreasePositionInfoBalanceUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `[0.5,[1.5,2.5,3.5,4.5],5.5]`, IncreasePositionInfoBalance{
		BaseCurrencyBalance: 0.5,
		TradableBalance:     IncreasePositionInfoTradableBalance{QuoteCurrency: 1.5, QuoteCurrencyTotal: 2.5, BaseCurrency: 3.5, BaseCurrencyTotal: 4.5},
		FundingAvailable:    5.5,
	})
	testTupleRefusesObject[IncreasePositionInfoBalance](t)
}

func TestIncreasePositionInfoTradableBalanceUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `[0.5,1.5,2.5,3.5]`,
		IncreasePositionInfoTradableBalance{QuoteCurrency: 0.5, QuoteCurrencyTotal: 1.5, BaseCurrency: 2.5, BaseCurrencyTotal: 3.5})
	testTupleRefusesObject[IncreasePositionInfoTradableBalance](t)
}

func TestIncreasePositionInfoFundingUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `[0.5,1.5]`, IncreasePositionInfoFunding{Value: 0.5, Required: 1.5})
	testTupleRefusesObject[IncreasePositionInfoFunding](t)
}

func TestIncreasePositionInfoFundingCurrencyUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `["BTC","USD"]`, IncreasePositionInfoFundingCurrency{ValueCurrency: currency.BTC, RequiredCurrency: currency.USD})
	testTupleRefusesObject[IncreasePositionInfoFundingCurrency](t)
}

func TestDerivativePositionCollateralResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `[1]`, DerivativePositionCollateralResponse{Success: true})
	testTupleRefusesObject[DerivativePositionCollateralResponse](t)
}

func TestDerivativePositionCollateralLimitsResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `[0.5,1.5]`, DerivativePositionCollateralLimitsResponse{MinimumCollateral: 0.5, MaximumCollateral: 1.5})
	testTupleRefusesObject[DerivativePositionCollateralLimitsResponse](t)
}
