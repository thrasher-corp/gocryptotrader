package bybit

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetCardAssetRecords(t *testing.T) {
	t.Parallel()
	_, err := e.GetCardAssetRecords(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCardAssetRecords must reject a nil request")
	_, err = e.GetCardAssetRecords(t.Context(), &CardAssetRecordsRequest{})
	require.ErrorIs(t, err, errCardQueryTypeRequired, "GetCardAssetRecords must require a query type without a transaction ID or order number")
	ctx := t.Context()
	// Cases share e and come before its requests below, so they run in order
	for _, req := range []*CardAssetRecordsRequest{
		{Type: "SIDE_QUERY_FINANCIAL", TransactionID: "txn-0001"},
		{Type: "SIDE_QUERY_FINANCIAL", OrderNumber: "order-0001"},
		{Type: "SIDE_QUERY_REFUND", TransactionID: "txn-0001"},
		{Type: "SIDE_QUERY_REFUND", OrderNumber: "order-0001"},
	} {
		t.Run(req.Type+" "+req.TransactionID+req.OrderNumber, func(t *testing.T) {
			_, err := e.GetCardAssetRecords(ctx, req)
			require.ErrorIsf(t, err, errCardTransactionIDAndOrderNotSet, "GetCardAssetRecords must require a transaction ID and order number for %s", req.Type)
		})
	}
	queried := restReplyTestInstance(t, map[string]string{"/v5/card/transaction/query-asset-records": `{"retCode":0,"retMsg":"success","result":{},"retExtInfo":{},"time":1760000000000}`})
	// Cases share queried's server and come before more requests, so they run in order
	for _, queryType := range []string{"SIDE_QUERY_FINANCIAL", "SIDE_QUERY_REFUND"} {
		t.Run(queryType+" with a transaction ID and order number", func(t *testing.T) {
			_, err := queried.GetCardAssetRecords(ctx, &CardAssetRecordsRequest{Type: queryType, TransactionID: "txn-0001", OrderNumber: "order-0001"})
			require.NoErrorf(t, err, "GetCardAssetRecords must accept %s with a transaction ID and order number", queryType)
		})
	}
	_, err = e.GetCardAssetRecords(t.Context(), &CardAssetRecordsRequest{
		Type: "SIDE_QUERY_AUTH_ALL", CreateBeginTime: time.UnixMilli(1672329600000), CreateEndTime: time.UnixMilli(1672156800000),
	})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCardAssetRecords must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		req  *CardAssetRecordsRequest
		exp  *CardAssetRecordsResponse
	}{
		{
			name: "filters",
			req: &CardAssetRecordsRequest{
				StatusCode: "1", Limit: 10, Page: 1, PAN4: "1234", CreateBeginTime: time.UnixMilli(1672156800000),
				CreateEndTime: time.UnixMilli(1672329600000), MerchantName: "Amazon", Type: "SIDE_QUERY_FINANCIAL_ALL",
				CardToken: "card-token-0001",
			},
			exp: &CardAssetRecordsResponse{
				PageSize:   10,
				PageNumber: 1,
				TotalCount: 2,
				Data: []CardAssetRecord{
					{
						PAN4:                        "1234",
						PAN6:                        "456789",
						TradeStatus:                 "1",
						Side:                        "3",
						BasicAmount:                 101.5,
						BasicCurrency:               currency.USD,
						TransactionAmount:           100,
						TransactionCurrency:         currency.USD,
						TransactionCreate:           types.Time(time.UnixMilli(1672211918471)),
						MerchantCountry:             "US",
						MerchantCity:                "New York",
						MerchantName:                "Amazon",
						TransactionID:               "TXN20230101001",
						TotalFees:                   1.5,
						UID:                         100000001,
						TransactionCurrencyAmount:   100,
						FXPad:                       0.35,
						InterchangeFee:              0.5,
						BillAmount:                  101.5,
						PaidAmount:                  101.5,
						PaidCurrency:                currency.USDT,
						BonusAmount:                 1,
						ForeignTransactionFee:       0.5,
						TotalTax:                    1.5,
						Status:                      "1",
						OrderNumber:                 "ORD20230101001",
						MerchantCategoryCode:        "5411",
						MerchantCategoryDescription: "Grocery Stores",
					},
					{
						PAN4:                        "5678",
						PAN6:                        "456789",
						TradeStatus:                 "2",
						Side:                        "13",
						BasicAmount:                 52.5,
						BasicCurrency:               currency.EUR,
						TransactionAmount:           50,
						TransactionCurrency:         currency.EUR,
						TransactionCreate:           types.Time(time.UnixMilli(1672298318471)),
						MerchantCountry:             "DE",
						MerchantCity:                "Berlin",
						MerchantName:                "Sparkasse ATM",
						TransactionID:               "TXN20230102001",
						DeclinedReason:              "Insufficient balance",
						TotalFees:                   2.5,
						UID:                         100000001,
						TransactionCurrencyAmount:   50,
						BillAmount:                  52.5,
						PaidCurrency:                currency.USDT,
						PaidFiat:                    52.5,
						WithdrawalFee:               2.5,
						Status:                      "2",
						OrderNumber:                 "ORD20230102001",
						MerchantCategoryCode:        "6011",
						MerchantCategoryDescription: "Automated Cash Disbursements",
					},
				},
			},
		},
		{
			name: "transaction",
			req:  &CardAssetRecordsRequest{TransactionID: "TXN20230101001", OrderNumber: "ORD20230101001"},
			exp: &CardAssetRecordsResponse{
				PageSize:   100,
				PageNumber: 1,
				TotalCount: 1,
				Data: []CardAssetRecord{
					{
						PAN4:                        "1234",
						PAN6:                        "456789",
						TradeStatus:                 "1",
						Side:                        "3",
						BasicAmount:                 101.5,
						BasicCurrency:               currency.USD,
						TransactionAmount:           100,
						TransactionCurrency:         currency.USD,
						TransactionCreate:           types.Time(time.UnixMilli(1672211918471)),
						MerchantCountry:             "US",
						MerchantCity:                "New York",
						MerchantName:                "Amazon",
						TransactionID:               "TXN20230101001",
						TotalFees:                   1.5,
						UID:                         100000001,
						TransactionCurrencyAmount:   100,
						FXPad:                       0.35,
						InterchangeFee:              0.5,
						BillAmount:                  101.5,
						PaidAmount:                  101.5,
						PaidCurrency:                currency.USDT,
						BonusAmount:                 1,
						ForeignTransactionFee:       0.5,
						TotalTax:                    1.5,
						Status:                      "1",
						OrderNumber:                 "ORD20230101001",
						MerchantCategoryCode:        "5411",
						MerchantCategoryDescription: "Grocery Stores",
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetCardAssetRecords(t.Context(), tc.req)
			require.NoError(t, err, "GetCardAssetRecords must not error")
			require.NotNil(t, result, "GetCardAssetRecords must return a result")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetCardAssetRecords should decode every field")
			}
		})
	}
}

func TestGetCardList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	active := CardDetail{
		CardID:                 "180585395564494848",
		CardProductCode:        1,
		ProductID:              4,
		CardHolderName:         "TEST HOLDER",
		CardType:               1,
		MaskedCardNumber:       "539900******5497",
		PAN6:                   "539900",
		PAN4:                   "5497",
		CardExpireDate:         "12/29",
		CardCurrency:           currency.USD,
		Status:                 2,
		SubStatus:              200,
		CountryAlpha3:          "AUS",
		CardActivateTime:       types.Time(time.UnixMilli(1672211918471)),
		CreateTime:             types.Time(time.UnixMilli(1672211918471)),
		AllowOnlineTransaction: new(true),
		AllowATMWithdrawal:     new(true),
		SupportedCurrencyList:  []currency.Code{currency.USD},
	}
	for _, tc := range []struct {
		name              string
		includeFinalCards bool
		exp               *CardListResponse
	}{
		{
			name: "default filtering",
			exp:  &CardListResponse{PageNumber: 1, PageSize: 1, TotalPages: 1, TotalCount: 1, Data: []CardDetail{active}},
		},
		{
			name:              "final cards included",
			includeFinalCards: true,
			exp: &CardListResponse{PageNumber: 1, PageSize: 4, TotalPages: 1, TotalCount: 4, Data: []CardDetail{active, {
				CardID:           "180585395564494849",
				CardProductCode:  2,
				ProductID:        5,
				CardHolderName:   "TEST HOLDER",
				CardType:         2,
				MaskedCardNumber: "539900******6120",
				PAN6:             "539900",
				PAN4:             "6120",
				CardExpireDate:   "03/28",
				CardCurrency:     currency.EUR,
				Status:           5,
				SubStatus:        501,
				CountryAlpha3:    "AUS",
				CardActivateTime: types.Time(time.UnixMilli(1672298318471)),
				CreateTime:       types.Time(time.UnixMilli(1672211918000)),
				// Bybit may send null for a permission, which stays nil rather than false
				AllowOnlineTransaction: nil,
				AllowATMWithdrawal:     new(false),
				// Bybit documents that entries of the list can be null
				SupportedCurrencyList: []currency.Code{currency.EUR, currency.EMPTYCODE},
				ShippingInfo: &CardShippingInfo{
					DeliveryProvider:     "DHL",
					TrackingNumber:       "JD014600006281230000",
					ShipmentTime:         types.Time(time.UnixMilli(1672225518471)),
					ShippingStatus:       "DELIVERED",
					ShippingStatusDetail: "Delivered to the cardholder",
					TrackingURL:          "https://www.dhl.com/track?trackingNo=JD014600006281230000",
					AllowToChangeAddress: new(false),
					DeliverReminderCode:  "R01",
				},
				IsGooglePayAvailable: true,
				IsApplePayAvailable:  true,
			}, {
				CardID:                 "180585395564494850",
				CardProductCode:        2,
				ProductID:              5,
				CardHolderName:         "TEST HOLDER",
				CardType:               2,
				MaskedCardNumber:       "539900******7301",
				PAN6:                   "539900",
				PAN4:                   "7301",
				CardExpireDate:         "06/30",
				CardCurrency:           currency.GBP,
				Status:                 3,
				SubStatus:              300,
				CountryAlpha3:          "AUS",
				CardActivateTime:       types.Time(time.UnixMilli(1672384718471)),
				CreateTime:             types.Time(time.UnixMilli(1672298318000)),
				AllowOnlineTransaction: new(false),
				AllowATMWithdrawal:     nil,
				SupportedCurrencyList:  []currency.Code{currency.GBP},
				// Bybit documents that some physical cards without shipping records return a shipping object of empty fields
				ShippingInfo: &CardShippingInfo{AllowToChangeAddress: nil},
			}, {
				CardID:                 "180585395564494851",
				CardProductCode:        2,
				ProductID:              5,
				CardHolderName:         "TEST HOLDER",
				CardType:               2,
				MaskedCardNumber:       "539900******8402",
				PAN6:                   "539900",
				PAN4:                   "8402",
				CardExpireDate:         "09/31",
				CardCurrency:           currency.USD,
				Status:                 1,
				SubStatus:              100,
				CountryAlpha3:          "AUS",
				CreateTime:             types.Time(time.UnixMilli(1672427918000)),
				AllowOnlineTransaction: new(true),
				AllowATMWithdrawal:     new(true),
				SupportedCurrencyList:  []currency.Code{currency.USD},
				ShippingInfo: &CardShippingInfo{
					DeliveryProvider:     "DHL",
					TrackingNumber:       "JD014600006281230001",
					ShipmentTime:         types.Time(time.UnixMilli(1672441118471)),
					ShippingStatus:       "IN_TRANSIT",
					ShippingStatusDetail: "On its way to the cardholder",
					TrackingURL:          "https://www.dhl.com/track?trackingNo=JD014600006281230001",
					AllowToChangeAddress: new(true),
				},
			}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetCardList(t.Context(), tc.includeFinalCards)
			require.NoError(t, err, "GetCardList must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetCardList should decode every field")
				return
			}
			assert.NotNil(t, result, "GetCardList should return a result")
		})
	}
}

func TestGetCardLimits(t *testing.T) {
	t.Parallel()
	const whiteSpace = "\t\n\v\f\r \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"
	blank := []struct{ name, cardID string }{
		{"empty card ID", ""},
		{"card ID of spaces", "   "},
		{"card ID of a tab and a newline", "\t\n"},
		{"card ID of a carriage return, a vertical tab and a form feed", "\r\v\f"},
		{"card ID of a no-break space and an em space", "\u00a0\u2003"},
		{"card ID of every Unicode white space character", whiteSpace},
	}
	blank = slices.Grow(blank, utf8.RuneCountInString(whiteSpace))
	for _, r := range whiteSpace {
		blank = append(blank, struct{ name, cardID string }{fmt.Sprintf("card ID of U+%04X alone", r), string(r)})
	}
	for _, tc := range blank {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetCardLimits(t.Context(), tc.cardID)
			assert.ErrorIs(t, err, errCardIDNotSet, "GetCardLimits should refuse a blank card ID before sending it")
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	cardID := "180585395564494848"
	if !sendsReplayInputs(e) {
		cards, err := e.GetCardList(t.Context(), false)
		require.NoError(t, err, "GetCardList must not error")
		// Bybit may send null for a card's ID
		i := slices.IndexFunc(cards.Data, func(c CardDetail) bool { return strings.TrimSpace(c.CardID) != "" })
		if i < 0 {
			t.Skip("the account has no card to query the limits of")
		}
		cardID = cards.Data[i].CardID
	}
	result, err := e.GetCardLimits(t.Context(), cardID)
	require.NoError(t, err, "GetCardLimits must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CardLimitsResponse{LimitItems: []CardLimitItem{
			{
				BaseFiat:       currency.USD,
				ItemType:       "SPENDING",
				SingleAllowed:  new(2500.0),
				DailyUsed:      new(1000.0),
				DailyAllowed:   new(5000.0),
				MonthlyUsed:    new(5000.0),
				MonthlyAllowed: new(50000.0),
			},
			{
				BaseFiat:       currency.USD,
				ItemType:       "ATM_WITHDRAW",
				SingleAllowed:  new(500.0),
				DailyUsed:      new(200.0),
				DailyAllowed:   new(1000.0),
				MonthlyUsed:    new(1000.0),
				MonthlyAllowed: new(10000.0),
			},
			{
				BaseFiat:           currency.USD,
				ItemType:           "5",
				SingleAllowed:      new(300.0),
				SingleCustomLimit:  new(150.0),
				DailyUsed:          new(0.0),
				DailyAllowed:       new(1000.0),
				DailyCustomLimit:   new(400.5),
				MonthlyUsed:        new(120.25),
				MonthlyAllowed:     new(5000.0),
				MonthlyCustomLimit: new(2000.0),
				YearlyUsed:         new(860.75),
				YearlyAllowed:      new(20000.0),
				LifetimeUsed:       new(1860.75),
				LifetimeAllowed:    new(100000.0),
			},
		}}
		assert.Equal(t, exp, result, "GetCardLimits should decode every field, and leave null amounts nil")
		return
	}
	assert.NotNil(t, result, "GetCardLimits should return a result")
}

func TestGetCardPointBalance(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCardPointBalance(t.Context())
	require.NoError(t, err, "GetCardPointBalance must not error")
	require.NotNil(t, result, "GetCardPointBalance must return a result")
	if mockTests && !e.HTTPRecording {
		exp := &CardPointBalanceResponse{
			AccountID:        "100001",
			AvailablePoint:   5000,
			PendingPoint:     200,
			Status:           "active",
			UpdateTime:       types.Time(time.UnixMilli(1672211918471)),
			SettlementPeriod: 30,
		}
		assert.Equal(t, exp, result, "GetCardPointBalance should decode every field")
	}
}

func TestGetCardPointRecords(t *testing.T) {
	t.Parallel()
	_, err := e.GetCardPointRecords(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCardPointRecords must reject a nil request")
	_, err = e.GetCardPointRecords(t.Context(), &CardPointRecordsRequest{StartTime: time.UnixMilli(1672329600000), EndTime: time.UnixMilli(1672156800000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCardPointRecords must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCardPointRecords(t.Context(), &CardPointRecordsRequest{
		Type: "CASHBACK", PageSize: 10, PageNumber: 1, StartTime: time.UnixMilli(1672156800000), EndTime: time.UnixMilli(1672329600000),
		OutOrderID: "ORD20230101001", BusinessID: "BIZ20230101001", BusinessTransactionID: "TXN20230101001", Side: "1",
	})
	require.NoError(t, err, "GetCardPointRecords must not error")
	require.NotNil(t, result, "GetCardPointRecords must return a result")
	if mockTests && !e.HTTPRecording {
		exp := &CardPointRecordsResponse{
			PageSize:   10,
			PageNumber: 1,
			TotalCount: 2,
			Data: []CardPointRecord{
				{
					OutOrderID:                  "ORD20230101001",
					Point:                       100,
					Side:                        "1",
					Type:                        "CASHBACK",
					SubType:                     "CARD_SPEND",
					CreateTime:                  types.Time(time.UnixMilli(1672211918471)),
					UpdateTime:                  types.Time(time.UnixMilli(1672211919471)),
					BusinessID:                  "BIZ20230101001",
					BusinessTransactionID:       "TXN20230101001",
					TransactionDate:             "2023-01-01 12:00:00",
					TransactionID:               "TXN20230101001",
					TransactionAmount:           100,
					BasicCurrency:               currency.USD,
					MerchantCategoryDescription: "Grocery Stores",
					MerchantName:                "Amazon",
					MerchantCountry:             "US",
					MerchantCity:                "New York",
					PAN4:                        "1234",
					TransactionCurrencyAmount:   100,
				},
				{
					OutOrderID:                  "ORD20230101002",
					Point:                       40,
					Side:                        "1",
					Type:                        "CASHBACK",
					SubType:                     "CARD_SPEND",
					CreateTime:                  types.Time(time.UnixMilli(1672215518471)),
					UpdateTime:                  types.Time(time.UnixMilli(1672215519471)),
					BusinessID:                  "BIZ20230101002",
					BusinessTransactionID:       "TXN20230101002",
					TransactionDate:             "2023-01-01 13:00:00",
					TransactionID:               "TXN20230101002",
					TransactionAmount:           40,
					BasicCurrency:               currency.USD,
					MerchantCategoryDescription: "Eating Places",
					MerchantName:                "Cafe",
					MerchantCountry:             "US",
					MerchantCity:                "New York",
					PAN4:                        "1234",
					PayFiatAmount:               40,
				},
			},
		}
		assert.Equal(t, exp, result, "GetCardPointRecords should decode every field")
	}
}

func TestGetCardTierInfo(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCardTierInfo(t.Context())
	require.NoError(t, err, "GetCardTierInfo must not error")
	require.NotNil(t, result, "GetCardTierInfo must return a result")
	if mockTests && !e.HTTPRecording {
		exp := &CardTierInfoResponse{
			UsedLimitInUSD: 10,
			Limit:          500,
			Unit:           "1",
			Tier:           "GOLD",
			AutoCashback:   true,
		}
		assert.Equal(t, exp, result, "GetCardTierInfo should decode every field")
	}
}

func TestGetCardMallItemList(t *testing.T) {
	t.Parallel()
	_, err := e.GetCardMallItemList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCardMallItemList must reject a nil request")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ascending := true
	result, err := e.GetCardMallItemList(t.Context(), &CardMallItemListRequest{
		PageNumber: 1, PageSize: 10, ItemType: 1, ItemBusinessType: 1, OrderBy: 3, Ascending: &ascending, Source: 1,
	})
	require.NoError(t, err, "GetCardMallItemList must not error")
	require.NotNil(t, result, "GetCardMallItemList must return a result")
	if mockTests && !e.HTTPRecording {
		exp := &CardMallItemListResponse{
			PageNumber: 1,
			PageSize:   10,
			TotalCount: 5,
			Data: []CardMallItem{
				{
					ItemID:           "ITEM001",
					ItemName:         "Amazon Gift Card $10",
					Priority:         1,
					OnTime:           types.Time(time.UnixMilli(1672211918471)),
					OffTime:          types.Time(time.Unix(1704000000, 0)),
					Price:            5000,
					DiscountPrice:    4500,
					TotalNumber:      1000,
					RedeemNumber:     200,
					PicturePath:      "/images/item001.png",
					Currency:         currency.NewCode("POINT"),
					CurrencyType:     3,
					ItemType:         1,
					ItemBusinessType: 1,
				},
			},
		}
		assert.Equal(t, exp, result, "GetCardMallItemList should decode every field")
	}
}

func TestGetCardCashbackDetail(t *testing.T) {
	t.Parallel()
	_, err := e.GetCardCashbackDetail(t.Context(), "")
	require.ErrorIs(t, err, errCardBusinessTransactionIDNotSet, "GetCardCashbackDetail must require a business transaction ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetCardCashbackDetail(t.Context(), "TXN20230101001")
	require.NoError(t, err, "GetCardCashbackDetail must not error")
	require.NotNil(t, result, "GetCardCashbackDetail must return a result")
	if mockTests && !e.HTTPRecording {
		exp := &CardCashbackDetailResponse{
			Points:                500,
			Amount:                1,
			Currency:              currency.USDT,
			CurrencyType:          "CRYPTO",
			CreateTime:            "2023-01-01 12:00:00",
			BusinessTransactionID: "TXN20230101001",
			SourceID:              12345,
			SourceCode:            "ORD20230101001",
			OrderStatus:           3,
			OrderSubStatus:        2,
			OrderShowStatus:       "ORDER_FAIL",
			FailedBusinessCode:    "POINT_NOT_ENOUGH",
		}
		assert.Equal(t, exp, result, "GetCardCashbackDetail should decode every field")
	}
}
