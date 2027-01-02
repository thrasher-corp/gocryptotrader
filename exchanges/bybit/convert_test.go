package bybit

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetConvertCoinList(t *testing.T) {
	t.Parallel()
	_, err := e.GetConvertCoinList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetConvertCoinList must reject a nil request")
	_, err = e.GetConvertCoinList(t.Context(), &ConvertCoinListRequest{})
	require.ErrorIs(t, err, errMissingAccountType, "GetConvertCoinList must reject an empty account type")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		arg  *ConvertCoinListRequest
		exp  *ConvertCoinListResponse
	}{
		{
			name: "to coins",
			arg:  &ConvertCoinListRequest{AccountType: "eb_convert_uta", Coin: currency.USDT, Side: 1},
			exp: &ConvertCoinListResponse{
				Coins: []ConvertCoin{
					{
						Coin:               currency.BTC,
						FullName:           "Bitcoin",
						Icon:               "https://t1.bycsi.com/app/assets/token/0717b8c28c2373bf714c964195411d0f.svg",
						IconNight:          "https://t1.bycsi.com/app/assets/token/9504b4c841194cc38f04041003ffbfdb.svg",
						AccuracyLength:     8,
						CoinType:           "crypto",
						Balance:            0.0105,
						USDTBalance:        1250.36,
						SingleFromMinLimit: 0.001,
						SingleFromMaxLimit: 1,
						DisableTo:          true,
						TimePeriod:         1,
						SingleToMinLimit:   0.0001,
						SingleToMaxLimit:   5,
						DailyFromMinLimit:  0.001,
						DailyFromMaxLimit:  10,
						DailyToMinLimit:    0.0001,
						DailyToMaxLimit:    50,
					},
					{
						Coin:               currency.XRP,
						FullName:           "XRP",
						Icon:               "https://s1.bycsi.com/app/assets/token/7fd3a6f3b1d3e2f3f1d9b9b6c1f6e1a6.svg",
						IconNight:          "https://s1.bycsi.com/app/assets/token/2c6b2d8b5a3a3e2f1d9b9b6c1f6e1a6c.svg",
						AccuracyLength:     6,
						CoinType:           "crypto",
						SingleFromMinLimit: 10,
						SingleFromMaxLimit: 500000,
						DisableFrom:        true,
					},
				},
			},
		},
		{
			name: "from coins",
			arg:  &ConvertCoinListRequest{AccountType: "eb_convert_uta"},
			exp: &ConvertCoinListResponse{
				Coins: []ConvertCoin{
					{
						Coin:               currency.SOL,
						FullName:           "SOL",
						Icon:               "https://s1.bycsi.com/app/assets/token/87ca5f1ca7229bdf0d9a16435653007c.svg",
						IconNight:          "https://t1.bycsi.com/app/assets/token/383a834046655ffe5ef1be1a025791cc.svg",
						AccuracyLength:     8,
						CoinType:           "crypto",
						Balance:            18.05988133,
						USDTBalance:        2458.4699021177503,
						SingleFromMinLimit: 0.1,
						SingleFromMaxLimit: 1250,
						TimePeriod:         1,
						SingleToMinLimit:   0.01,
						SingleToMaxLimit:   2500,
						DailyFromMinLimit:  0.1,
						DailyFromMaxLimit:  25000,
						DailyToMinLimit:    0.01,
						DailyToMaxLimit:    50000,
					},
					{
						Coin:               currency.ETH,
						FullName:           "ETH",
						Icon:               "https://s1.bycsi.com/app/assets/token/d6c17c9e767e1810875c702d86ac9f32.svg",
						IconNight:          "https://t1.bycsi.com/app/assets/token/9613ac8e7d62081f4ca20488ae5b168d.svg",
						AccuracyLength:     8,
						CoinType:           "crypto",
						Balance:            0.80264489,
						USDTBalance:        2596.097516500328,
						SingleFromMinLimit: 0.01,
						SingleFromMaxLimit: 250,
						DisableFrom:        true,
						DisableTo:          true,
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetConvertCoinList(t.Context(), tc.arg)
			require.NoError(t, err, "GetConvertCoinList must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetConvertCoinList should decode every field")
				return
			}
			assert.NotEmpty(t, result.Coins, "GetConvertCoinList should return coins")
		})
	}
}

func TestRequestQuote(t *testing.T) {
	t.Parallel()
	_, err := e.RequestQuote(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "RequestQuote must reject a nil request")
	arg := &RequestQuoteRequest{}
	_, err = e.RequestQuote(t.Context(), arg)
	require.ErrorIs(t, err, errMissingAccountType, "RequestQuote must reject an empty account type")
	arg.AccountType = "eb_convert_uta"
	_, err = e.RequestQuote(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "RequestQuote must reject an empty from coin")
	assert.ErrorContains(t, err, "from coin", "RequestQuote should name the missing field")
	arg.FromCoin = currency.XRP
	_, err = e.RequestQuote(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "RequestQuote must reject an empty to coin")
	for name, tc := range map[string]struct {
		toCoin, requestCoin currency.Code
		amount              float64
		err                 error
	}{
		"to coin that is the from coin":               {toCoin: currency.XRP, amount: 1, err: errCurrencyCodesEqual},
		"to coin that is the from coin in lower case": {toCoin: currency.XRP.Lower(), amount: 1, err: errCurrencyCodesEqual},
		"request coin that is neither coin":           {toCoin: currency.USDT, requestCoin: currency.WOO, amount: 1, err: errRequestCoinInvalid},
		"request coin that is the to coin":            {toCoin: currency.USDT, requestCoin: currency.USDT, amount: 1, err: errRequestCoinInvalid},
		"no amount":                                   {toCoin: currency.USDT, err: order.ErrAmountIsInvalid},
		"negative amount":                             {toCoin: currency.USDT, amount: -1, err: order.ErrAmountIsInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := e.RequestQuote(t.Context(), &RequestQuoteRequest{AccountType: "eb_convert_uta", FromCoin: currency.XRP, ToCoin: tc.toCoin, RequestCoin: tc.requestCoin, RequestAmount: tc.amount})
			require.ErrorIs(t, err, tc.err, "RequestQuote must reject the request")
		})
	}
	testRequestBody(t, "no request coin", `{"accountType":"eb_convert_uta","fromCoin":"XRP","toCoin":"USDT","requestCoin":"XRP","requestAmount":"0.0000000123456789"}`, func(ex *Exchange) error {
		_, err := ex.RequestQuote(t.Context(), &RequestQuoteRequest{AccountType: "eb_convert_uta", FromCoin: currency.XRP, ToCoin: currency.USDT, RequestAmount: 0.0000000123456789})
		return err
	})
	testRequestBody(t, "no to coin type", `{"accountType":"eb_convert_uta","fromCoin":"XRP","fromCoinType":"crypto","toCoin":"USDT","requestCoin":"XRP","requestAmount":"1"}`, func(ex *Exchange) error {
		_, err := ex.RequestQuote(t.Context(), &RequestQuoteRequest{AccountType: "eb_convert_uta", FromCoin: currency.XRP, FromCoinType: "crypto", ToCoin: currency.USDT, RequestAmount: 1})
		return err
	})
	for name, coins := range map[string]struct{ from, request currency.Code }{
		"lower case coins":                  {from: currency.XRP.Lower()},
		"lower case coins and request coin": {from: currency.XRP.Lower(), request: currency.XRP.Lower()},
		"lower case request coin":           {from: currency.XRP, request: currency.XRP.Lower()},
	} {
		testRequestBody(t, name, `{"accountType":"eb_convert_uta","fromCoin":"XRP","toCoin":"USDT","requestCoin":"XRP","requestAmount":"1"}`, func(ex *Exchange) error {
			_, err := ex.RequestQuote(t.Context(), &RequestQuoteRequest{AccountType: "eb_convert_uta", FromCoin: coins.from, ToCoin: currency.USDT.Lower(), RequestCoin: coins.request, RequestAmount: 1})
			return err
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	arg.ToCoin = currency.USDT
	arg.RequestAmount = 0.0088
	arg.FromCoinType = "crypto"
	arg.ToCoinType = "crypto"
	arg.ParamType = "opFrom"
	arg.ParamValue = "broker-id-001"
	arg.RequestID = "test-00002"
	// A request coin given explicitly as the from coin is accepted
	arg.RequestCoin = arg.FromCoin
	result, err := e.RequestQuote(t.Context(), arg)
	require.NoError(t, err, "RequestQuote must not error")
	if mockTests && !e.HTTPRecording {
		exp := &RequestQuoteResponse{
			QuoteTransactionID: "10175108571334212336947200",
			ExchangeRate:       2.84849953775,
			FromCoin:           currency.XRP,
			FromCoinType:       "crypto",
			ToCoin:             currency.USDT,
			ToCoinType:         "crypto",
			FromAmount:         0.0088,
			ToAmount:           0.0250667959322,
			ExpiredTime:        types.Time(time.UnixMilli(1758693506127)),
			RequestID:          "test-00002",
			ExtendedTaxAndFee:  []json.RawMessage{},
		}
		assert.Equal(t, exp, result, "RequestQuote should decode every field")
		return
	}
	assert.NotEmpty(t, result.QuoteTransactionID, "RequestQuote should return a quote")
}

func TestConfirmQuote(t *testing.T) {
	t.Parallel()
	_, err := e.ConfirmQuote(t.Context(), "")
	require.ErrorIs(t, err, errQuoteTransactionIDEmpty, "ConfirmQuote must reject an empty quote transaction ID")
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.ConfirmQuote(t.Context(), "10175108571334212336947200")
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.ConfirmQuote(t.Context(), "10175108571334212336947200")
	require.NoError(t, err, "ConfirmQuote must not error")
	if mockTests && !e.HTTPRecording {
		exp := &ConfirmQuoteResponse{
			QuoteTransactionID: "10175108571334212336947200",
			ExchangeStatus:     "processing",
		}
		assert.Equal(t, exp, result, "ConfirmQuote should decode every field")
		return
	}
	assert.NotEmpty(t, result.QuoteTransactionID, "ConfirmQuote should return the quote transaction ID")
}

func TestGetConvertStatus(t *testing.T) {
	t.Parallel()
	_, err := e.GetConvertStatus(t.Context(), "", "10414247553864074960678912")
	require.ErrorIs(t, err, errMissingAccountType, "GetConvertStatus must reject an empty account type")
	_, err = e.GetConvertStatus(t.Context(), "eb_convert_uta", "")
	require.ErrorIs(t, err, errQuoteTransactionIDEmpty, "GetConvertStatus must reject an empty quote transaction ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	accountType, quoteTransactionID := "eb_convert_uta", "10414247553864074960678912"
	if !sendsReplayInputs(e) {
		// A quote belongs to its account, so query one from the account's own history. A recording passes over the
		// fixture's quote, so it cannot save a new reply over the reply replay reads
		history, err := e.GetConvertHistory(t.Context(), &ConvertHistoryRequest{AccountTypes: []string{"eb_convert_uta", "eb_convert_funding"}})
		require.NoError(t, err, "GetConvertHistory must not error")
		i := slices.IndexFunc(history.List, func(r ConvertRecord) bool {
			return !e.HTTPRecording || r.ExchangeTransactionID != quoteTransactionID
		})
		if i < 0 {
			t.Skip("no conversion to query")
		}
		accountType, quoteTransactionID = history.List[i].AccountType, history.List[i].ExchangeTransactionID
	}
	result, err := e.GetConvertStatus(t.Context(), accountType, quoteTransactionID)
	require.NoError(t, err, "GetConvertStatus must not error")
	if mockTests && !e.HTTPRecording {
		exp := &ConvertStatusResponse{
			Result: ConvertRecord{
				AccountType:           "eb_convert_funding",
				ExchangeTransactionID: "10100108106409343501030232064",
				UserID:                "XXXXX",
				FromCoin:              currency.ETH,
				FromCoinType:          "crypto",
				FromAmount:            0.1,
				ToCoin:                currency.BTC,
				ToCoinType:            "crypto",
				ToAmount:              0.00534882723991,
				ExchangeStatus:        "success",
				ConvertRate:           0.0534882723991,
				CreatedAt:             types.Time(time.UnixMilli(1720071899995)),
			},
		}
		assert.Equal(t, exp, result, "GetConvertStatus should decode every field")
		return
	}
	assert.Equal(t, quoteTransactionID, result.Result.ExchangeTransactionID, "GetConvertStatus should return the requested conversion")
}

func TestGetConvertHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetConvertHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetConvertHistory must reject a nil request")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetConvertHistory(t.Context(), &ConvertHistoryRequest{AccountTypes: []string{"eb_convert_uta"}})
	require.NoError(t, err, "GetConvertHistory must not error")
	t.Run("second page of two wallets", func(t *testing.T) {
		t.Parallel()
		// Bybit takes several wallet types comma separated, and numbers pages from 1
		page, err := e.GetConvertHistory(t.Context(), &ConvertHistoryRequest{AccountTypes: []string{"eb_convert_uta", "eb_convert_funding"}, Index: 2, Limit: 1})
		require.NoError(t, err, "GetConvertHistory must not error")
		if mockTests && !e.HTTPRecording {
			exp := &ConvertHistoryResponse{
				List: []ConvertRecord{
					{
						AccountType:           "eb_convert_funding",
						ExchangeTransactionID: "10412345678901234567890123",
						UserID:                "100000001",
						FromCoin:              currency.USDT,
						FromCoinType:          "crypto",
						FromAmount:            100,
						ToCoin:                currency.BTC,
						ToCoinType:            "crypto",
						ToAmount:              0.0009433,
						ExchangeStatus:        "success",
						ConvertRate:           0.000009433,
						CreatedAt:             types.Time(time.UnixMilli(1754300000000)),
					},
				},
			}
			assert.Equal(t, exp, page, "GetConvertHistory should send the wallet types and page and decode the page")
			return
		}
		assert.NotNil(t, page, "GetConvertHistory should return a page")
	})
	if mockTests && !e.HTTPRecording {
		exp := &ConvertHistoryResponse{
			List: []ConvertRecord{
				{
					AccountType:           "eb_convert_uta",
					ExchangeTransactionID: "104231555340214158196736",
					UserID:                "100000001",
					FromCoin:              currency.NewCode("UXLINK"),
					FromCoinType:          "crypto",
					FromAmount:            7.9952,
					ToCoin:                currency.USDT,
					ToCoinType:            "crypto",
					ToAmount:              2.84509740190888,
					ExchangeStatus:        "success",
					ConvertRate:           0.35585068565,
					CreatedAt:             types.Time(time.UnixMilli(1754880224953)),
				},
				{
					AccountType:           "eb_convert_uta",
					ExchangeTransactionID: "10414247553864074960678912",
					UserID:                "100000001",
					FromCoin:              currency.NewCode("PIRATE"),
					FromCoinType:          "crypto",
					FromAmount:            49.96,
					ToCoin:                currency.USDT,
					ToCoinType:            "crypto",
					ToAmount:              2.3364201371342,
					ExchangeStatus:        "success",
					ExtendedInfo: ConvertExtendedInfo{
						ParamType:  "opFrom",
						ParamValue: "broker-id-001",
					},
					ConvertRate: 0.046765815395,
					CreatedAt:   types.Time(time.UnixMilli(1754528298061)),
				},
			},
		}
		assert.Equal(t, exp, result, "GetConvertHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetConvertHistory should return a page")
}
