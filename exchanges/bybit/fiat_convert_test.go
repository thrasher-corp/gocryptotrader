package bybit

import (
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

func TestGetFiatTradingPairList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFiatTradingPairList(t.Context(), "0")
	require.NoError(t, err, "GetFiatTradingPairList must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FiatTradingPairListResponse{
			Fiats: []FiatConvertCoin{
				{
					Coin:               currency.NewCode("GEL"),
					FullName:           "Georgian Lari",
					Icon:               "https://s1.bycsi.com/common-static/wove/fiat-admin/2023-5-4/GEL.svg",
					IconNight:          "https://s1.bycsi.com/common-static/wove/fiat-admin/2023-5-4/GEL.svg",
					Precision:          2,
					SingleFromMinLimit: 10,
					SingleFromMaxLimit: 100000,
				},
				{
					Coin:               currency.NewCode("KZT"),
					FullName:           "Kazakhstani Tenge",
					Icon:               "https://s1.bycsi.com/common-static/wove/fiat-admin/2023-5-4/KZT.svg",
					IconNight:          "https://s1.bycsi.com/common-static/wove/fiat-admin/2023-5-4/KZT.svg",
					Precision:          2,
					Disable:            true,
					SingleFromMinLimit: 2000,
					SingleFromMaxLimit: 20000000,
				},
			},
			Cryptos: []FiatConvertCoin{
				{
					Coin:               currency.USDT,
					FullName:           "Tether USDT",
					Icon:               "https://s1.bycsi.com/common-static/wove/fiat-admin/2024-8-5/8e50959d5f3e45bebf522e0cad456439_1726814031848.svg",
					IconNight:          "https://s1.bycsi.com/common-static/wove/fiat-admin/2024-8-5/8e50959d5f3e45bebf522e0cad456439_1726814031848.svg",
					Precision:          4,
					SingleFromMinLimit: 10,
					SingleFromMaxLimit: 10000,
				},
				{
					Coin:               currency.BTC,
					FullName:           "Bitcoin",
					Icon:               "https://s1.bycsi.com/common-static/wove/fiat-admin/20d09e76a0ab401f80bd545ae874c6a3_48x48.svg",
					IconNight:          "https://s1.bycsi.com/common-static/wove/fiat-admin/20d09e76a0ab401f80bd545ae874c6a3_48x48.svg",
					Precision:          8,
					Disable:            true,
					SingleFromMinLimit: 0.0001,
					SingleFromMaxLimit: 1,
				},
			},
		}
		assert.Equal(t, exp, result, "GetFiatTradingPairList should decode every field")
		return
	}
	assert.NotEmpty(t, result.Fiats, "GetFiatTradingPairList should return fiat coins")
}

func TestGetFiatReferencePrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetFiatReferencePrice(t.Context(), "")
	require.ErrorIs(t, err, errSymbolMissing, "GetFiatReferencePrice must reject an empty symbol")

	result, err := e.GetFiatReferencePrice(t.Context(), "EUR-USDT")
	require.NoError(t, err, "GetFiatReferencePrice must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FiatReferencePriceResponse{
			Symbol:    "EUR-USDT",
			Fiat:      currency.EUR,
			Crypto:    currency.USDT,
			Timestamp: types.Time(time.Unix(1791534382, 0)),
			Buys: []FiatReferencePriceItem{
				{
					UnitPrice:     0.8941268,
					PaymentMethod: "Credit Card",
				},
				{
					UnitPrice:     0.8950237,
					PaymentMethod: "My Bank SWIFT",
				},
			},
			Sells: []FiatReferencePriceItem{
				{
					UnitPrice:     0.8870396,
					PaymentMethod: "Card",
				},
				{
					UnitPrice:     0.8860914,
					PaymentMethod: "Cash Balance",
				},
			},
		}
		assert.Equal(t, exp, result, "GetFiatReferencePrice should decode every field")
		return
	}
	assert.Equal(t, "EUR-USDT", result.Symbol, "GetFiatReferencePrice should return the requested symbol")
	assert.True(t, result.Fiat.Equal(currency.EUR), "GetFiatReferencePrice should return the pair's fiat")
	assert.NotEmpty(t, result.Buys, "GetFiatReferencePrice should return buy prices")
}

func TestRequestFiatQuote(t *testing.T) {
	t.Parallel()
	_, err := e.RequestFiatQuote(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "RequestFiatQuote must reject a nil request")
	arg := &FiatQuoteRequest{}
	_, err = e.RequestFiatQuote(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "RequestFiatQuote must reject an empty from coin")
	arg.FromCoin = currency.NewCode("GEL")
	_, err = e.RequestFiatQuote(t.Context(), arg)
	require.ErrorIs(t, err, errCoinTypeRequired, "RequestFiatQuote must reject an empty from coin type")
	arg.FromCoinType = "fiat"
	_, err = e.RequestFiatQuote(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "RequestFiatQuote must reject an empty to coin")
	arg.ToCoin = currency.USDT
	_, err = e.RequestFiatQuote(t.Context(), arg)
	require.ErrorIs(t, err, errCoinTypeRequired, "RequestFiatQuote must reject an empty to coin type")
	arg.ToCoinType = "crypto"
	_, err = e.RequestFiatQuote(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrAmountIsInvalid, "RequestFiatQuote must reject a zero amount")
	testRequestBody(t, "required parameters alone", `{"fromCoin":"GEL","fromCoinType":"fiat","toCoin":"USDT","toCoinType":"crypto","requestAmount":"100"}`, func(ex *Exchange) error {
		_, err := ex.RequestFiatQuote(t.Context(), &FiatQuoteRequest{FromCoin: currency.NewCode("GEL"), FromCoinType: "fiat", ToCoin: currency.USDT, ToCoinType: "crypto", RequestAmount: 100})
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	arg.RequestAmount = 100
	arg.RequestCoinType = "fiat"
	result, err := e.RequestFiatQuote(t.Context(), arg)
	require.NoError(t, err, "RequestFiatQuote must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FiatQuoteResponse{
			QuoteTransactionID: "QuoteTaxId123456",
			ExchangeRate:       0.3685,
			FromCoin:           currency.NewCode("GEL"),
			FromCoinType:       "fiat",
			ToCoin:             currency.USDT,
			ToCoinType:         "crypto",
			FromAmount:         100,
			ToAmount:           36.85,
			ExpiredTime:        types.Time(time.UnixMilli(1764561045346)),
		}
		assert.Equal(t, exp, result, "RequestFiatQuote should decode every field")
		return
	}
	assert.NotEmpty(t, result.QuoteTransactionID, "RequestFiatQuote should return a quote")
}

func TestConfirmFiatQuote(t *testing.T) {
	t.Parallel()
	_, err := e.ConfirmFiatQuote(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ConfirmFiatQuote must reject a nil request")
	arg := &FiatConfirmQuoteRequest{}
	_, err = e.ConfirmFiatQuote(t.Context(), arg)
	require.ErrorIs(t, err, errQuoteTransactionIDEmpty, "ConfirmFiatQuote must reject an empty quote transaction ID")
	arg.QuoteTransactionID = "QuoteTaxId123456"
	_, err = e.ConfirmFiatQuote(t.Context(), arg)
	require.ErrorIs(t, err, errSubUserIDRequired, "ConfirmFiatQuote must reject an empty sub user ID")
	testRequestBody(t, "required parameters alone", `{"quoteTxId":"QuoteTaxId123456","subUserId":"123456"}`, func(ex *Exchange) error {
		_, err := ex.ConfirmFiatQuote(t.Context(), &FiatConfirmQuoteRequest{QuoteTransactionID: "QuoteTaxId123456", SubUserID: "123456"})
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	arg.SubUserID = "123456"
	arg.WebhookURL = "https://example.com/bybit/notify"
	arg.MerchantRequestID = "test-merchant-0001"
	result, err := e.ConfirmFiatQuote(t.Context(), arg)
	require.NoError(t, err, "ConfirmFiatQuote must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FiatConfirmQuoteResponse{
			TradeNumber:       "TradeNo123456",
			MerchantRequestID: "test-merchant-0001",
		}
		assert.Equal(t, exp, result, "ConfirmFiatQuote should decode every field")
		return
	}
	assert.NotEmpty(t, result.TradeNumber, "ConfirmFiatQuote should return the trade number")
}

func TestGetFiatConvertStatus(t *testing.T) {
	t.Parallel()
	_, err := e.GetFiatConvertStatus(t.Context(), "", "")
	require.ErrorIs(t, err, errTradeNumberOrMerchantRequestIDRequired, "GetFiatConvertStatus must reject an empty trade number and merchant request ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if mockTests {
		exp := &FiatConvertStatusResponse{
			TradeNumber:        "TradeNo123456",
			Status:             "success",
			QuoteTransactionID: "QuoteTaxId123456",
			ExchangeRate:       0.3685,
			FromCoin:           currency.NewCode("GEL"),
			FromCoinType:       "fiat",
			ToCoin:             currency.USDT,
			ToCoinType:         "crypto",
			FromAmount:         100,
			ToAmount:           36.85,
			CreatedAt:          types.Time(time.UnixMilli(1764558832014)),
			SubUserID:          "123456",
		}
		for _, tc := range []struct {
			name              string
			tradeNumber       string
			merchantRequestID string
		}{
			{name: "trade number", tradeNumber: "TradeNo123456"},
			{name: "merchant request ID", merchantRequestID: "test-merchant-0001"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				result, err := e.GetFiatConvertStatus(t.Context(), tc.tradeNumber, tc.merchantRequestID)
				require.NoError(t, err, "GetFiatConvertStatus must not error")
				if e.HTTPRecording {
					return
				}
				assert.Equal(t, exp, result, "GetFiatConvertStatus should decode every field")
			})
		}
		return
	}
	trades, err := e.GetFiatConvertHistory(t.Context(), &FiatConvertHistoryRequest{})
	require.NoError(t, err, "GetFiatConvertHistory must not error")
	if len(trades) == 0 {
		t.Skip("no fiat conversion to query")
	}
	result, err := e.GetFiatConvertStatus(t.Context(), trades[0].TradeNumber, "")
	require.NoError(t, err, "GetFiatConvertStatus must not error")
	assert.Equal(t, trades[0].TradeNumber, result.TradeNumber, "GetFiatConvertStatus should return the requested trade")
}

func TestGetFiatConvertHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetFiatConvertHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFiatConvertHistory must reject a nil request")
	_, err = e.GetFiatConvertHistory(t.Context(), &FiatConvertHistoryRequest{StartTime: time.UnixMilli(1764600000000), EndTime: time.UnixMilli(1764500000000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFiatConvertHistory must reject a reversed window")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFiatConvertHistory(t.Context(), &FiatConvertHistoryRequest{Index: 1, Limit: 20, StartTime: time.UnixMilli(1764500000000), EndTime: time.UnixMilli(1764600000000)})
	require.NoError(t, err, "GetFiatConvertHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []FiatTradeResponse{
			{
				TradeNumber:        "TradeNo123456",
				Status:             "success",
				QuoteTransactionID: "QuoteTaxId123456",
				ExchangeRate:       0.3685,
				FromCoin:           currency.NewCode("GEL"),
				FromCoinType:       "fiat",
				ToCoin:             currency.USDT,
				ToCoinType:         "crypto",
				FromAmount:         100,
				ToAmount:           36.85,
				CreatedAt:          types.Time(time.UnixMilli(1764560093588)),
				SubUserID:          "123456",
			},
			{
				TradeNumber:        "TradeNo123457",
				Status:             "processing",
				QuoteTransactionID: "QuoteTaxId123457",
				ExchangeRate:       2.7,
				FromCoin:           currency.USDT,
				FromCoinType:       "crypto",
				ToCoin:             currency.NewCode("GEL"),
				ToCoinType:         "fiat",
				FromAmount:         20,
				ToAmount:           54,
				CreatedAt:          types.Time(time.Unix(1764560200, 0)),
				SubUserID:          "123456",
			},
		}
		assert.Equal(t, exp, result, "GetFiatConvertHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFiatConvertHistory should return the trades")
}

func TestGetFiatBalance(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name         string
		fiatCurrency currency.Code
		exp          FiatBalances
	}{
		{
			name: "all currencies",
			exp: FiatBalances{
				{TotalBalance: 100000, Balance: 99900, FrozenBalance: 100, Currency: currency.NewCode("GEL")},
				{TotalBalance: 5000000, Balance: 5000000, Currency: currency.NewCode("KZT")},
			},
		},
		{
			name:         "one currency",
			fiatCurrency: currency.NewCode("GEL"),
			exp:          FiatBalances{{TotalBalance: 100000, Balance: 99900, FrozenBalance: 100, Currency: currency.NewCode("GEL")}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetFiatBalance(t.Context(), tc.fiatCurrency)
			require.NoError(t, err, "GetFiatBalance must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetFiatBalance should decode every field")
				return
			}
			assert.NotNil(t, result, "GetFiatBalance should return the balances")
		})
	}
}

func TestFiatBalancesUnmarshalJSON(t *testing.T) {
	t.Parallel()
	exp := FiatBalances{{TotalBalance: 100000, Balance: 99900, FrozenBalance: 100, Currency: currency.NewCode("GEL")}}
	for _, tc := range []struct {
		name string
		data string
	}{
		{"object", `{"currency":"GEL","totalBalance":"100000","balance":"99900","frozenBalance":"100"}`},
		{"array", `[{"currency":"GEL","totalBalance":"100000","balance":"99900","frozenBalance":"100"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got FiatBalances
			require.NoError(t, got.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON must not error")
			assert.Equal(t, exp, got, "UnmarshalJSON should decode the balances")
		})
	}
	var got FiatBalances
	assert.Error(t, got.UnmarshalJSON([]byte(`{"balance":true}`)), "UnmarshalJSON should reject an invalid balance object")
	assert.Error(t, got.UnmarshalJSON([]byte(`"GEL"`)), "UnmarshalJSON should reject a string")
}

func TestFiatQuoteResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	exp := FiatQuoteResponse{QuoteTransactionID: "QuoteTaxId123456", ExpiredTime: types.Time(time.UnixMilli(1764561045346))}
	for _, tc := range []struct {
		name string
		data string
	}{
		{"documented keys", `{"quoteTxId":"QuoteTaxId123456","expiredTime":"1764561045346"}`},
		{"sampled keys", `{"quoteTaxId":"QuoteTaxId123456","expireTime":"1764561045346"}`},
		{"mixed keys", `{"quoteTxId":"QuoteTaxId123456","expireTime":"1764561045346"}`},
		{"documented keys before sampled keys", `{"quoteTxId":"QuoteTaxId123456","expiredTime":"1764561045346","quoteTaxId":"QuoteTaxId654321","expireTime":"1764561099999"}`},
		{"documented keys after sampled keys", `{"quoteTaxId":"QuoteTaxId654321","expireTime":"1764561099999","quoteTxId":"QuoteTaxId123456","expiredTime":"1764561045346"}`},
		{"empty documented keys", `{"quoteTxId":"","expiredTime":"","quoteTaxId":"QuoteTaxId123456","expireTime":"1764561045346"}`},
		{"null documented keys", `{"quoteTxId":null,"expiredTime":null,"quoteTaxId":"QuoteTaxId123456","expireTime":"1764561045346"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got FiatQuoteResponse
			require.NoError(t, got.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON must not error")
			assert.Equal(t, exp, got, "UnmarshalJSON should decode the quote ID and expiry")
		})
	}
	var got FiatQuoteResponse
	require.NoError(t, got.UnmarshalJSON([]byte(`{"exchangeRate":"0.3685"}`)), "UnmarshalJSON must not error without either key")
	assert.Equal(t, FiatQuoteResponse{ExchangeRate: 0.3685}, got, "UnmarshalJSON should leave the quote ID and expiry empty without either key")
	// A quote decoded into a used one takes the new quote's values, whichever keys they arrive under
	reused := FiatQuoteResponse{QuoteTransactionID: "old", ExpiredTime: types.Time(time.UnixMilli(1764561000000))}
	require.NoError(t, reused.UnmarshalJSON([]byte(`{"quoteTaxId":"QuoteTaxId123456","expireTime":"1764561045346"}`)), "UnmarshalJSON must not error for a used quote")
	assert.Equal(t, exp, reused, "UnmarshalJSON should replace a used quote's ID and expiry with the sampled keys' values")
	assert.Error(t, got.UnmarshalJSON([]byte(`{"quoteTaxId":5}`)), "UnmarshalJSON should reject a non-string sampled quote ID")
}

func TestFiatConvertStatusResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var got FiatConvertStatusResponse
	require.NoError(t, got.UnmarshalJSON([]byte(`{"tradeNo":"TradeNo123456","quoteTaxId":"QuoteTaxId123456"}`)), "UnmarshalJSON must not error")
	assert.Equal(t, FiatConvertStatusResponse{TradeNumber: "TradeNo123456", QuoteTransactionID: "QuoteTaxId123456"}, got, "UnmarshalJSON should read the sampled quote ID as FiatTradeResponse does")
	assert.Error(t, got.UnmarshalJSON([]byte(`{"quoteTaxId":5}`)), "UnmarshalJSON should reject a non-string sampled quote ID")
}

func TestFiatTradeResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	exp := FiatTradeResponse{TradeNumber: "TradeNo123456", QuoteTransactionID: "QuoteTaxId123456"}
	for _, tc := range []struct {
		name   string
		used   FiatTradeResponse
		data   string
		expect FiatTradeResponse
	}{
		{name: "documented key", data: `{"tradeNo":"TradeNo123456","quoteTxId":"QuoteTaxId123456"}`, expect: exp},
		{name: "sampled key", data: `{"tradeNo":"TradeNo123456","quoteTaxId":"QuoteTaxId123456"}`, expect: exp},
		{name: "documented key before sampled key", data: `{"tradeNo":"TradeNo123456","quoteTxId":"QuoteTaxId123456","quoteTaxId":"QuoteTaxId654321"}`, expect: exp},
		{name: "documented key after sampled key", data: `{"tradeNo":"TradeNo123456","quoteTaxId":"QuoteTaxId654321","quoteTxId":"QuoteTaxId123456"}`, expect: exp},
		{name: "empty documented key", data: `{"tradeNo":"TradeNo123456","quoteTxId":"","quoteTaxId":"QuoteTaxId123456"}`, expect: exp},
		{name: "null documented key", data: `{"tradeNo":"TradeNo123456","quoteTxId":null,"quoteTaxId":"QuoteTaxId123456"}`, expect: exp},
		{name: "neither key", data: `{"tradeNo":"TradeNo123456"}`, expect: FiatTradeResponse{TradeNumber: "TradeNo123456"}},
		{name: "no trade number", data: `{"quoteTaxId":"QuoteTaxId123456"}`, expect: FiatTradeResponse{QuoteTransactionID: "QuoteTaxId123456"}},
		// A conversion decoded into a used one takes the new conversion's quote ID, whichever key it arrives under, and,
		// as encoding/json leaves a field the data leaves out, keeps its own when the data holds neither key
		{name: "sampled key into a used conversion", used: FiatTradeResponse{QuoteTransactionID: "old"}, data: `{"tradeNo":"TradeNo123456","quoteTaxId":"QuoteTaxId123456"}`, expect: exp},
		{name: "neither key into a used conversion", used: FiatTradeResponse{QuoteTransactionID: "old"}, data: `{"tradeNo":"TradeNo123456"}`, expect: FiatTradeResponse{TradeNumber: "TradeNo123456", QuoteTransactionID: "old"}},
		{name: "neither key with a status and sub-user into a used conversion", used: FiatTradeResponse{QuoteTransactionID: "old"}, data: `{"tradeNo":"TradeNo123456","status":"success","subUserId":"8123"}`, expect: FiatTradeResponse{TradeNumber: "TradeNo123456", Status: "success", QuoteTransactionID: "old", SubUserID: "8123"}},
		{name: "one-character quote ID", data: `{"tradeNo":"TradeNo123456","quoteTxId":"7"}`, expect: FiatTradeResponse{TradeNumber: "TradeNo123456", QuoteTransactionID: "7"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.used
			require.NoError(t, got.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.expect, got, "UnmarshalJSON should decode the trade number and quote ID")
		})
	}

	t.Run("non-string sampled quote ID into a decoded conversion", func(t *testing.T) {
		t.Parallel()
		got := FiatTradeResponse{TradeNumber: "TradeNo123456"}
		assert.Error(t, got.UnmarshalJSON([]byte(`{"quoteTaxId":5}`)), "UnmarshalJSON should reject a non-string sampled quote ID")
	})
}

func TestFiatTradeNotificationUnmarshal(t *testing.T) {
	t.Parallel()
	var got FiatTradeNotification
	require.NoError(t, json.Unmarshal([]byte(`{"tradeNo":"TradeNo123456","status":"success","quoteTxId":"QuoteTaxId123456","exchangeRate":"0.3685","fromCoin":"GEL","fromCoinType":"fiat","toCoin":"USDT","toCoinType":"crypto","fromAmount":"100","toAmount":"36.85","createdAt":"1764558832014"}`), &got), "Unmarshal must not error")
	exp := &FiatTradeNotification{
		TradeNumber:        "TradeNo123456",
		Status:             "success",
		QuoteTransactionID: "QuoteTaxId123456",
		ExchangeRate:       0.3685,
		FromCoin:           currency.NewCode("GEL"),
		FromCoinType:       "fiat",
		ToCoin:             currency.USDT,
		ToCoinType:         "crypto",
		FromAmount:         100,
		ToAmount:           36.85,
		CreatedAt:          types.Time(time.UnixMilli(1764558832014)),
	}
	assert.Equal(t, exp, &got, "FiatTradeNotificationUnmarshal should decode every field")
}
