package mexc

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// The replies below are the venue's documented examples, as no credentials were available to record live ones. Some
// values are changed from the examples' zeros, so that more fields' decoding is checked

func TestSetFuturesTimeWindow(t *testing.T) {
	t.Parallel()
	start := time.UnixMilli(1761000000000)
	params := make(map[string][]string)
	require.NoError(t, setFuturesTimeWindow(params, start, start.Add(futuresHistoryWindow)), "a 90 day window must be accepted")
	assert.Equal(t, map[string][]string{"start_time": {"1761000000000"}, "end_time": {"1768776000000"}}, params, "the window should be sent in milliseconds")

	assert.ErrorIs(t, setFuturesTimeWindow(params, start, start.Add(futuresHistoryWindow+time.Millisecond)), errHistoryWindowTooWide)
	assert.ErrorIs(t, setFuturesTimeWindow(params, start, start.Add(-time.Second)), common.ErrStartAfterEnd)

	params = make(map[string][]string)
	require.NoError(t, setFuturesTimeWindow(params, time.Time{}, start), "an open start must be accepted")
	assert.Equal(t, map[string][]string{"end_time": {"1761000000000"}}, params, "only the set end should be sent")
}

func TestGetFuturesAccountAssets(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/assets",
		data: `[{"currency":"USDT","positionMargin":1.5,"availableBalance":32.80984793658,"cashBalance":32.80984793,` +
			`"frozenBalance":2,"equity":36.30984793,"unrealized":0,"bonus":0,"availableCash":32.80984793658,` +
			`"availableOpen":32.80984793658,"debtAmount":0,"contributeMarginAmount":0,"vcoinId":"128f589271cb4951b03e71e6323eb7be"}]`,
	}), liveReadOnly)
	result, err := ex.GetFuturesAccountAssets(t.Context())
	require.NoError(t, err, "GetFuturesAccountAssets must not error")
	if !mockTests {
		return
	}
	exp := []*FuturesAccountAssetResponse{{
		Currency:         currency.USDT,
		PositionMargin:   1.5,
		FrozenBalance:    2,
		AvailableBalance: 32.80984793658,
		CashBalance:      32.80984793,
		Equity:           36.30984793,
		AvailableCash:    32.80984793658,
		AvailableOpen:    32.80984793658,
		CurrencyID:       "128f589271cb4951b03e71e6323eb7be",
	}}
	assert.Equal(t, exp, result, "GetFuturesAccountAssets should decode every field")
}

func TestGetFuturesAccountAsset(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesAccountAsset(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/asset/MX",
		data: `{"currency":"MX","positionMargin":0,"availableBalance":0.9964714959772486,"cashBalance":0.99647149,"frozenBalance":0,` +
			`"equity":0.99647149,"unrealized":0,"bonus":0,"availableCash":0.9964714959772486,"availableOpen":0.9964714959772486,` +
			`"debtAmount":0,"contributeMarginAmount":0,"vcoinId":"8c1e92655f9a4064808ce03ec1a48d38"}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesAccountAsset(t.Context(), currency.NewCode("mx"))
	require.NoError(t, err, "GetFuturesAccountAsset must not error")
	if !mockTests {
		return
	}
	exp := &FuturesAccountAssetResponse{
		Currency:         currency.MX,
		AvailableBalance: 0.9964714959772486,
		CashBalance:      0.99647149,
		Equity:           0.99647149,
		AvailableCash:    0.9964714959772486,
		AvailableOpen:    0.9964714959772486,
		CurrencyID:       "8c1e92655f9a4064808ce03ec1a48d38",
	}
	assert.Equal(t, exp, result, "GetFuturesAccountAsset should decode every field")
}

func TestGetFuturesAssetTransferRecords(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesAssetTransferRecords(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.GetFuturesAssetTransferRecords(t.Context(), &FuturesTransferRecordsRequest{PageSize: futuresDefaultPageSizeLimit + 1})
	require.ErrorIs(t, err, errInvalidLimit)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/transfer_record",
		query:  "currency=USDT&page_num=1&page_size=20&state=SUCCESS&type=IN",
		data: `{"pageSize":20,"totalCount":1,"totalPage":1,"currentPage":1,"resultList":[{"id":303381159,` +
			`"txid":"86f334f8850346e89ce4d0ba52b7aa87","currency":"USDT","amount":1,"type":"IN","state":"SUCCESS",` +
			`"createTime":1760537642000,"updateTime":1760537641000}]}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesAssetTransferRecords(t.Context(), &FuturesTransferRecordsRequest{
		Currency: currency.USDT,
		State:    "SUCCESS",
		Type:     "IN",
		PageSize: 20,
	})
	require.NoError(t, err, "GetFuturesAssetTransferRecords must not error")
	if !mockTests {
		return
	}
	exp := &FuturesPageResponse[FuturesTransferRecordResponse]{
		PageSize:    20,
		TotalCount:  1,
		TotalPage:   1,
		CurrentPage: 1,
		ResultList: []FuturesTransferRecordResponse{{
			ID:            303381159,
			TransactionID: "86f334f8850346e89ce4d0ba52b7aa87",
			Currency:      currency.USDT,
			Amount:        1,
			Type:          "IN",
			State:         "SUCCESS",
			CreateTime:    types.Time(time.UnixMilli(1760537642000)),
			UpdateTime:    types.Time(time.UnixMilli(1760537641000)),
		}},
	}
	assert.Equal(t, exp, result, "GetFuturesAssetTransferRecords should decode the page")
}

func TestGetFuturesProfitRate(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesProfitRate(t.Context(), 3)
	require.ErrorIs(t, err, errInvalidProfitRateType)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/profit_rate/2",
		data:   `{"ranking":0,"profitRate":0.0125,"statisticTime":1666612800000}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesProfitRate(t.Context(), FuturesProfitRateWeek)
	require.NoError(t, err, "GetFuturesProfitRate must not error")
	if !mockTests {
		return
	}
	assert.Equal(t, &FuturesProfitRateResponse{ProfitRate: 0.0125, StatisticTime: types.Time(time.UnixMilli(1666612800000))}, result,
		"GetFuturesProfitRate should decode every field")
}

func TestGetFuturesFeeDeductionConfigs(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/feeDeductConfigs",
		data:   `[{"deductCoin":"MX","settleCoin":"USDT","discountRatio":0.8},{"deductCoin":"MXPOINT","settleCoin":"USDT","discountRatio":1}]`,
	}), liveReadOnly)
	result, err := ex.GetFuturesFeeDeductionConfigs(t.Context())
	require.NoError(t, err, "GetFuturesFeeDeductionConfigs must not error")
	if !mockTests {
		return
	}
	exp := []*FuturesFeeDeductionConfigResponse{
		{DeductCoin: currency.MX, SettleCoin: currency.USDT, DiscountRatio: 0.8},
		{DeductCoin: currency.NewCode("MXPOINT"), SettleCoin: currency.USDT, DiscountRatio: 1},
	}
	assert.Equal(t, exp, result, "GetFuturesFeeDeductionConfigs should decode every configuration")
}

func TestGetFuturesSpotDiscountConfigs(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/config/contractFeeDiscountConfig",
		data: `[{"id":1,"currency":"MX","state":"ENABLED","discountConfig":"[{\"day\":1,\"discount\":0.5,\"level\":1,` +
			`\"volMax\":2147483647,\"volMin\":500}]","ineffectiveDiscountConfig":"","operator":"","createTime":1699775818000,` +
			`"updateTime":1732982217000,"enabled":true}]`,
	}), liveReadOnly)
	result, err := ex.GetFuturesSpotDiscountConfigs(t.Context())
	require.NoError(t, err, "GetFuturesSpotDiscountConfigs must not error")
	if !mockTests {
		return
	}
	// The discount bands are held in a string, which is empty where there are none
	exp := []*FuturesDiscountConfigResponse{{
		ID:             1,
		Currency:       currency.MX,
		State:          "ENABLED",
		DiscountConfig: FuturesDiscountTiers{{Level: 1, VolumeMin: 500, VolumeMax: 2147483647, Day: 1, Discount: 0.5}},
		CreateTime:     types.Time(time.UnixMilli(1699775818000)),
		UpdateTime:     types.Time(time.UnixMilli(1732982217000)),
		Enabled:        true,
	}}
	assert.Equal(t, exp, result, "GetFuturesSpotDiscountConfigs should decode every field")
}

func TestFuturesDiscountTiersUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for input, exp := range map[string]FuturesDiscountTiers{
		`"[{\"level\":2,\"discount\":0.7}]"`: {{Level: 2, Discount: 0.7}},
		`[{"level":3,"discount":0.6}]`:       {{Level: 3, Discount: 0.6}},
		`""`:                                 nil,
		`null`:                               nil,
	} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			var tiers FuturesDiscountTiers
			require.NoErrorf(t, json.Unmarshal([]byte(input), &tiers), "Unmarshal must not error for %s", input)
			assert.Equalf(t, exp, tiers, "%s should decode exactly", input)
		})
	}
	var tiers FuturesDiscountTiers
	assert.Error(t, json.Unmarshal([]byte(`"{"`), &tiers), "malformed bands within a string should be refused")
}

func TestGetFuturesFeeDeductionDetails(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair})
		require.NoError(t, err, "GetFuturesFeeDeductionDetails must not error")
		for _, deal := range result {
			assert.NotEmpty(t, deal.ID, "every deal should carry its ID")
			assert.False(t, deal.FeeCurrency.IsEmpty(), "every deal should carry its fee currency")
		}
	})
	start := time.UnixMilli(1761800000000)
	_, err := e.GetFuturesFeeDeductionDetails(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair, DealIDs: make([]string, futuresFeeDeductionDealsLimit+1)})
	require.ErrorIs(t, err, errTooManyOrders)
	_, err = e.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair, StartTime: start, EndTime: start.Add(futuresHistoryWindow + time.Hour)})
	require.ErrorIs(t, err, errHistoryWindowTooWide)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/order/fee_details",
		query:  "end_time=1761886400000&ids=54236193%2C52060733&page_num=1&start_time=1761800000000&symbol=BTC_USDT",
		data: `[{"id":54236193,"orderId":739132568196170240,"feeCurrency":"USDT","fee":0.0906990372,"deductType":2,` +
			`"deductFeeCurrency":"USDT","deductFee":0.0906990372,"timestamp":1761893337000},{"id":52060733,` +
			`"orderId":735908917455962624,"feeCurrency":"USDT","fee":0.297936756,"deductType":0,"timestamp":1761124758000}]`,
	}), liveUnavailable)
	result, err := ex.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{
		Symbol:    futuresTradablePair,
		DealIDs:   []string{"54236193", "52060733"},
		StartTime: start,
		EndTime:   start.Add(24 * time.Hour),
	})
	require.NoError(t, err, "GetFuturesFeeDeductionDetails must not error")
	// The order IDs pass 2^53, so they must keep every digit
	exp := []*FuturesFeeDeductionDetailResponse{
		{
			ID:                "54236193",
			OrderID:           "739132568196170240",
			FeeCurrency:       currency.USDT,
			Fee:               0.0906990372,
			DeductType:        2,
			DeductFeeCurrency: currency.USDT,
			DeductFee:         0.0906990372,
			Timestamp:         types.Time(time.UnixMilli(1761893337000)),
		},
		{ID: "52060733", OrderID: "735908917455962624", FeeCurrency: currency.USDT, Fee: 0.297936756, Timestamp: types.Time(time.UnixMilli(1761124758000))},
	}
	assert.Equal(t, exp, result, "GetFuturesFeeDeductionDetails should decode every deal")

	t.Run("20 deals sent, 21 refused", func(t *testing.T) {
		t.Parallel()
		deals := make([]string, 21)
		for i := range deals {
			deals[i] = strconv.Itoa(54236193 + i)
		}
		requests := make(chan struct{}, 2)
		handler := futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/fee_details",
			query:  "ids=" + strings.Join(deals[:20], "%2C") + "&page_num=1&symbol=BTC_USDT",
			data:   "[]",
		})
		ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case requests <- struct{}{}:
			default:
			}
			handler(w, r)
		}, liveUnavailable)
		_, err := ex.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair, DealIDs: deals[:20]})
		require.NoError(t, err, "GetFuturesFeeDeductionDetails must send the 20 deals MEXC takes in one request")
		_, err = ex.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair, DealIDs: deals})
		require.ErrorIs(t, err, errTooManyOrders, "GetFuturesFeeDeductionDetails must refuse a 21st deal before sending")
		assert.Len(t, requests, 1, "the 20 should go in one request, and the 21 in none")
	})
}

func TestGetFuturesDiscountType(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/discountType",
		data:   `{"useFeeDiscount":true,"useFeeDeduct":false}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesDiscountType(t.Context())
	require.NoError(t, err, "GetFuturesDiscountType must not error")
	if !mockTests {
		return
	}
	assert.Equal(t, &FuturesDiscountTypeResponse{UseFeeDiscount: true}, result, "GetFuturesDiscountType should decode both flags")
}

func TestGetFuturesFeeStatistics(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/asset_book/order_deal_fee/total",
		data:   `{"totalFee":1.2345,"saveFee":0.1}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesFeeStatistics(t.Context())
	require.NoError(t, err, "GetFuturesFeeStatistics must not error")
	if !mockTests {
		return
	}
	assert.Equal(t, &FuturesFeeStatisticsResponse{TotalFee: 1.2345, SaveFee: 0.1}, result, "GetFuturesFeeStatistics should decode every field")
}

func TestFuturesPositionsParams(t *testing.T) {
	t.Parallel()
	_, err := futuresPositionsParams(nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = futuresPositionsParams(&FuturesPositionsRequest{PositionType: 3})
	require.ErrorIs(t, err, errInvalidPositionType)
	_, err = futuresPositionsParams(&FuturesPositionsRequest{PageSize: futuresDefaultPageSizeLimit + 1})
	require.ErrorIs(t, err, errInvalidLimit)

	params, err := futuresPositionsParams(&FuturesPositionsRequest{
		Symbol:       futuresTradablePair,
		PositionID:   "1027177055",
		PositionType: FuturesPositionTypeShort,
		StartTime:    time.UnixMilli(1757500000000),
		EndTime:      time.UnixMilli(1757600000000),
		PageNumber:   2, PageSize: 50,
	})
	require.NoError(t, err, "futuresPositionsParams must not error")
	assert.Equal(t, "end_time=1757600000000&page_num=2&page_size=50&position_id=1027177055&position_type=2&start_time=1757500000000&symbol=BTC_USDT",
		params.Encode(), "every filter should be sent")
}

func TestGetFuturesHistoricalPositions(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesHistoricalPositions(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/list/history_positions",
		query:  "page_num=1&symbol=BTC_USDT",
		data: `[{"positionId":1027177055,"symbol":"BTC_USDT","positionType":1,"openType":1,"state":3,"holdVol":0,"frozenVol":0,` +
			`"closeVol":2,"holdAvgPrice":112449.5,"holdAvgPriceFullyScale":"112449.5","openAvgPrice":112449.5,` +
			`"openAvgPriceFullyScale":"112449.5","closeAvgPrice":113572.3,"liquidatePrice":56314.7,"oim":0,"im":0,"holdFee":0,` +
			`"realised":0.2155,"leverage":2,"createTime":1757506663000,"updateTime":1757509217000,"autoAddIm":false,"version":3,` +
			`"profitRatio":0.0191,"newOpenAvgPrice":112449.5,"newCloseAvgPrice":113572.3,"closeProfitLoss":0.2245,"fee":-0.009,` +
			`"positionShowStatus":"CLOSED","deductFeeList":[],"totalFee":0.009,"zeroSaveTotalFeeBinance":0,"zeroTradeTotalFeeBinance":0.009}]`,
	}), liveReadOnly)
	result, err := ex.GetFuturesHistoricalPositions(t.Context(), &FuturesPositionsRequest{Symbol: futuresTradablePair})
	require.NoError(t, err, "GetFuturesHistoricalPositions must not error")
	if !mockTests {
		return
	}
	exp := []*FuturesPositionResponse{{
		PositionID:               "1027177055",
		Symbol:                   "BTC_USDT",
		PositionType:             FuturesPositionTypeLong,
		OpenType:                 FuturesOpenTypeIsolated,
		State:                    FuturesPositionStateClosed,
		CloseVolume:              2,
		HoldAveragePrice:         112449.5,
		HoldAveragePriceExact:    112449.5,
		CloseAveragePrice:        113572.3,
		OpenAveragePrice:         112449.5,
		OpenAveragePriceExact:    112449.5,
		NewOpenAveragePrice:      112449.5,
		NewCloseAveragePrice:     113572.3,
		LiquidatePrice:           56314.7,
		RealisedPNL:              0.2155,
		Leverage:                 2,
		ProfitRatio:              0.0191,
		CloseProfitLoss:          0.2245,
		Fee:                      -0.009,
		TotalFee:                 0.009,
		DeductFeeList:            []FuturesDeductFee{},
		PositionShowStatus:       "CLOSED",
		ZeroTradeTotalFeeBinance: 0.009,
		Version:                  3,
		CreateTime:               types.Time(time.UnixMilli(1757506663000)),
		UpdateTime:               types.Time(time.UnixMilli(1757509217000)),
	}}
	assert.Equal(t, exp, result, "GetFuturesHistoricalPositions should decode every field")
}

func TestGetFuturesOpenPositions(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/open_positions",
		query:  "symbol=BTC_USDT",
		data: `[{"positionId":1109973831,"symbol":"BTC_USDT","positionType":1,"openType":1,"state":1,"holdVol":5,"frozenVol":0,` +
			`"closeVol":0,"holdAvgPrice":109777.5,"holdAvgPriceFullyScale":"109777.5","openAvgPrice":109777.5,` +
			`"openAvgPriceFullyScale":"109777.5","closeAvgPrice":0,"liquidatePrice":55020.5,"oim":27.444375,"im":27.444375,` +
			`"holdFee":0,"realised":0,"leverage":2,"marginRatio":0.0027,"createTime":1761887133854,"updateTime":1761887133854,` +
			`"autoAddIm":false,"version":1,"profitRatio":0,"newOpenAvgPrice":109777.5,"newCloseAvgPrice":0,"closeProfitLoss":0,` +
			`"fee":0,"deductFeeList":[],"totalFee":0,"zeroSaveTotalFeeBinance":0.0301,"zeroTradeTotalFeeBinance":0.0301,` +
			`"lowSaveTotalFee":0,"positionDrop":false,"feeRates":{"min":0,"max":0.0002},"unRealizedPnl":-0.0039}]`,
	}), liveReadOnly)
	result, err := ex.GetFuturesOpenPositions(t.Context(), futuresTradablePair, "")
	require.NoError(t, err, "GetFuturesOpenPositions must not error")
	if !mockTests {
		return
	}
	exp := []*FuturesPositionResponse{{
		PositionID:               "1109973831",
		Symbol:                   "BTC_USDT",
		HoldVolume:               5,
		PositionType:             FuturesPositionTypeLong,
		OpenType:                 FuturesOpenTypeIsolated,
		State:                    FuturesPositionStateHolding,
		HoldAveragePrice:         109777.5,
		HoldAveragePriceExact:    109777.5,
		OpenAveragePrice:         109777.5,
		OpenAveragePriceExact:    109777.5,
		NewOpenAveragePrice:      109777.5,
		LiquidatePrice:           55020.5,
		OriginalInitialMargin:    27.444375,
		InitialMargin:            27.444375,
		Leverage:                 2,
		MarginRatio:              0.0027,
		DeductFeeList:            []FuturesDeductFee{},
		ZeroSaveTotalFeeBinance:  0.0301,
		ZeroTradeTotalFeeBinance: 0.0301,
		FeeRates:                 &FuturesFeeRange{Max: 0.0002},
		UnrealisedPNL:            -0.0039,
		Version:                  1,
		CreateTime:               types.Time(time.UnixMilli(1761887133854)),
		UpdateTime:               types.Time(time.UnixMilli(1761887133854)),
	}}
	assert.Equal(t, exp, result, "GetFuturesOpenPositions should decode every field")
}

func TestFuturesPositionResponseUnrealisedPNL(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 1.5, (&FuturesPositionResponse{UnrealisedPNL: 1.5, PushedUnrealisedPNL: 2}).unrealisedPNL(), "a REST reply's unrealised PNL should be preferred")
	assert.Equal(t, 2.0, (&FuturesPositionResponse{PushedUnrealisedPNL: 2}).unrealisedPNL(), "a push's unrealised PNL should be read without a REST one")
}

func TestGetFuturesFundingFees(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesFundingFees(t.Context(), &FuturesPositionsRequest{PositionType: 9})
	require.ErrorIs(t, err, errInvalidPositionType)

	t.Run("the venue's example", func(t *testing.T) {
		t.Parallel()
		// The first record's fundingType is changed from 0, to check a special dividend
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/position/funding_records",
			query:  "page_num=1&position_type=1&symbol=TAO_USDT",
			data: `{"pageSize":20,"totalCount":42,"totalPage":3,"currentPage":1,"resultList":[{"id":1884124797,` +
				`"symbol":"TAO_USDT","positionType":1,"positionValue":5128,"funding":-0.2564,"rate":0.00005,` +
				`"settleTime":1788840000000,"fundingType":1},{"id":1883838491,"symbol":"TAO_USDT","positionType":1,` +
				`"positionValue":5197.4,"funding":-0.25987,"rate":0.00005,"settleTime":1788825600000,"fundingType":0}]}`,
		}), liveUnavailable)
		result, err := ex.GetFuturesFundingFees(t.Context(), &FuturesPositionsRequest{
			Symbol:       currency.NewPairWithDelimiter("TAO", "USDT", currency.UnderscoreDelimiter),
			PositionType: FuturesPositionTypeLong,
		})
		require.NoError(t, err, "GetFuturesFundingFees must not error")
		exp := []*FuturesFundingFeeResponse{{
			ID:            1884124797,
			Symbol:        "TAO_USDT",
			PositionType:  FuturesPositionTypeLong,
			PositionValue: 5128,
			Funding:       -0.2564,
			Rate:          0.00005,
			SettleTime:    types.Time(time.UnixMilli(1788840000000)),
			FundingType:   1,
		}, {
			ID:            1883838491,
			Symbol:        "TAO_USDT",
			PositionType:  FuturesPositionTypeLong,
			PositionValue: 5197.4,
			Funding:       -0.25987,
			Rate:          0.00005,
			SettleTime:    types.Time(time.UnixMilli(1788825600000)),
		}}
		assert.Equal(t, exp, result, "GetFuturesFundingFees should decode every field")
	})

	// This record is constructed, to check positionId and an omitted fundingType
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/funding_records",
		query:  "page_num=1&position_type=1&symbol=BTC_USDT",
		data: `{"pageSize":20,"totalCount":1,"totalPage":1,"currentPage":1,"resultList":[{"id":7123,"symbol":"BTC_USDT",` +
			`"positionId":1109973831,"positionType":1,"positionValue":548.8875,"funding":-0.0104,"rate":-0.000019,` +
			`"settleTime":1761897600000}]}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesFundingFees(t.Context(), &FuturesPositionsRequest{Symbol: futuresTradablePair, PositionType: FuturesPositionTypeLong})
	require.NoError(t, err, "GetFuturesFundingFees must not error")
	if !mockTests {
		return
	}
	// A paid funding fee is negative
	exp := []*FuturesFundingFeeResponse{{
		ID:            7123,
		Symbol:        "BTC_USDT",
		PositionID:    "1109973831",
		PositionType:  FuturesPositionTypeLong,
		PositionValue: 548.8875,
		Funding:       -0.0104,
		Rate:          -0.000019,
		SettleTime:    types.Time(time.UnixMilli(1761897600000)),
	}}
	assert.Equal(t, exp, result, "GetFuturesFundingFees should decode every field")
}

func TestGetFuturesRiskLimits(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/risk_limit",
		query:  "symbol=BTC_USDT",
		data: `{"BTC_USDT":[{"level":6,"maxVol":4500000,"mmr":0.05,"imr":0.1,"maxLeverage":500,"symbol":"BTC_USDT",` +
			`"positionType":2,"openType":1,"leverage":2,"limitBySys":false,"currentMmr":0.05},{"level":1,"maxVol":50000,` +
			`"mmr":0.001,"imr":0.002,"maxLeverage":500,"symbol":"BTC_USDT","positionType":1,"openType":1,"leverage":2,"limitBySys":false}]}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesRiskLimits(t.Context(), futuresTradablePair)
	require.NoError(t, err, "GetFuturesRiskLimits must not error")
	if !mockTests {
		return
	}
	exp := map[string][]*FuturesRiskLimitResponse{"BTC_USDT": {
		{
			Symbol:                       "BTC_USDT",
			PositionType:                 FuturesPositionTypeShort,
			OpenType:                     FuturesOpenTypeIsolated,
			Level:                        6,
			MaxVolume:                    4500000,
			MaxLeverage:                  500,
			MaintenanceMarginRate:        0.05,
			InitialMarginRate:            0.1,
			Leverage:                     2,
			CurrentMaintenanceMarginRate: 0.05,
		},
		{
			Symbol:                "BTC_USDT",
			PositionType:          FuturesPositionTypeLong,
			OpenType:              FuturesOpenTypeIsolated,
			Level:                 1,
			MaxVolume:             50000,
			MaxLeverage:           500,
			MaintenanceMarginRate: 0.001,
			InitialMarginRate:     0.002,
			Leverage:              2,
		},
	}}
	assert.Equal(t, exp, result, "GetFuturesRiskLimits should decode both position sides")
}

func TestGetFuturesFeeDetails(t *testing.T) {
	t.Parallel()
	t.Run("a leverage fee schedule", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/account/tiered_fee_rate/v2",
			query:  "symbol=BTC_USDT",
			data:   futuresLeverageFeeReply,
		}), liveUnavailable)
		result, err := ex.GetFuturesFeeDetails(t.Context(), futuresTradablePair)
		require.NoError(t, err, "GetFuturesFeeDetails must not error")
		require.NotNil(t, result, "the fee details must be returned")
		assert.Equal(t, futuresLeverageFeeBands, result.LeverageFeeRates, "every band of the leverage fee schedule should be kept")
		assert.Equal(t, "LEVERAGE", result.FeeRateMode, "the fee rate mode should be decoded beside its schedule")
	})

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/tiered_fee_rate/v2",
		query:  "symbol=BTC_USDT",
		data: `{"symbol":"BTC_USDT","joinDiscount":true,"enjoyDiscount":true,"discountRate":0.5,"joinDeduct":true,"enjoyDeduct":true,` +
			`"deductRate":0.8,"originalMakerFee":0.0001,"originalTakerFee":0.0004,"realMakerFee":0.00005,"realTakerFee":0.0002,` +
			`"dealAmount":1250.5,"walletBalance":35.10272884,"inviterKyc":"","level":9999,"feeType":1,"agentFee":false,` +
			`"feeRateMode":"TIERED","leverageFeeRates":[],"tieredFeeRates":[{"takerFeeRate":0,"makerFeeRate":0,` +
			`"minTieredDealAmount":0,"maxTieredDealAmount":10000000,"realTakerFee":0,"realMakerFee":0},{"takerFeeRate":0.0004,` +
			`"makerFeeRate":0.0001,"minTieredDealAmount":10000001,"realTakerFee":0.0002,"realMakerFee":0.00005}],` +
			`"tieredDealAmount":54,"tieredEffectiveDay":0,"tieredAppointContract":true,"tieredExcludeContractId":true,` +
			`"tieredContractIds":[10,77,1104],"tieredExcludeZeroFee":false,"statisticType":"FIXED","fixedStartTime":1760544000000,` +
			`"fixedEndTime":1763049600000,"minLeverage":1,"maxLeverage":50,"isMaxLeverage":true}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesFeeDetails(t.Context(), futuresTradablePair)
	require.NoError(t, err, "GetFuturesFeeDetails must not error")
	if !mockTests {
		return
	}
	exp := &FuturesFeeDetailsResponse{
		Symbol:                  "BTC_USDT",
		OriginalMakerFee:        0.0001,
		OriginalTakerFee:        0.0004,
		JoinDiscount:            true,
		EnjoyDiscount:           true,
		JoinDeduct:              true,
		EnjoyDeduct:             true,
		RealMakerFee:            0.00005,
		RealTakerFee:            0.0002,
		DiscountRate:            0.5,
		DeductRate:              0.8,
		DealAmount:              1250.5,
		WalletBalance:           35.10272884,
		Level:                   9999,
		FeeType:                 1,
		FeeRateMode:             "TIERED",
		LeverageFeeRates:        []FuturesLeverageFeeRate{},
		TieredDealAmount:        54,
		TieredAppointContract:   true,
		TieredExcludeContractID: true,
		FixedEndTime:            types.Time(time.UnixMilli(1763049600000)),
		IsMaxLeverage:           true,
		TieredFeeRates: []FuturesTieredFeeRate{
			{MaxTieredDealAmount: 10000000},
			{TakerFeeRate: 0.0004, MakerFeeRate: 0.0001, MinTieredDealAmount: 10000001, RealTakerFee: 0.0002, RealMakerFee: 0.00005},
		},
		TieredContractIDs: []uint64{10, 77, 1104},
		StatisticType:     "FIXED",
		FixedStartTime:    types.Time(time.UnixMilli(1760544000000)),
		MinLeverage:       1,
		MaxLeverage:       50,
	}
	assert.Equal(t, exp, result, "GetFuturesFeeDetails should decode every field")
}

func TestChangeFuturesPositionMargin(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfExamplePositionHeld(t, ex)
		// The account holds no position of the example's ID, checked above, so there is no margin to move
		err := ex.ChangeFuturesPositionMargin(t.Context(), &FuturesChangeMarginRequest{PositionID: futuresExamplePositionID, Amount: 1, Type: FuturesMarginAdd})
		require.NoError(t, answeredOnMerits(err), "ChangeFuturesPositionMargin must be answered on its merits")
	})
	require.ErrorIs(t, e.ChangeFuturesPositionMargin(t.Context(), nil), common.ErrNilPointer)
	require.ErrorIs(t, e.ChangeFuturesPositionMargin(t.Context(), &FuturesChangeMarginRequest{Amount: 1, Type: FuturesMarginAdd}), errPositionIDRequired)
	require.ErrorIs(t, e.ChangeFuturesPositionMargin(t.Context(), &FuturesChangeMarginRequest{PositionID: 1, Type: FuturesMarginAdd}), limits.ErrAmountBelowMin)
	require.ErrorIs(t, e.ChangeFuturesPositionMargin(t.Context(), &FuturesChangeMarginRequest{PositionID: 1, Amount: 1, Type: "add"}), errInvalidMarginChangeType)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/position/change_margin",
		body:   `{"positionId":1109973831,"amount":1.5,"type":"SUB"}`,
	}), liveUnavailable)
	require.NoError(t, ex.ChangeFuturesPositionMargin(t.Context(), &FuturesChangeMarginRequest{PositionID: 1109973831, Amount: 1.5, Type: FuturesMarginSubtract}),
		"ChangeFuturesPositionMargin must not error")
}

func TestSetFuturesAutoAddMargin(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfExamplePositionHeld(t, ex)
		// The account holds no position of the example's ID, checked above, so there is no setting to change
		require.NoError(t, answeredOnMerits(ex.SetFuturesAutoAddMargin(t.Context(), futuresExamplePositionID, true)), "SetFuturesAutoAddMargin must be answered on its merits")
	})
	require.ErrorIs(t, e.SetFuturesAutoAddMargin(t.Context(), 0, true), errPositionIDRequired)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/position/change_auto_add_im",
		body:   `{"positionId":1109973831,"isEnabled":true}`,
	}), liveUnavailable)
	require.NoError(t, ex.SetFuturesAutoAddMargin(t.Context(), 1109973831, true), "SetFuturesAutoAddMargin must not error")
}

func TestGetFuturesLeverage(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesLeverage(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/leverage",
		query:  "symbol=BTC_USDT",
		data: `[{"level":6,"maxVol":4500000,"mmr":0.05,"imr":0.1,"positionType":1,"openType":1,"leverage":2,` +
			`"limitBySys":false,"currentMmr":0.001,"maxLeverageView":500},{"level":6,"maxVol":4500000,"mmr":0.05,` +
			`"imr":0.1,"positionType":2,"openType":1,"leverage":3,"limitBySys":false,"currentMmr":0.001,"maxLeverageView":500}]`,
	}), liveReadOnly)
	result, err := ex.GetFuturesLeverage(t.Context(), futuresTradablePair)
	require.NoError(t, err, "GetFuturesLeverage must not error")
	if !mockTests {
		return
	}
	exp := []*FuturesLeverageResponse{
		{
			PositionType:                 FuturesPositionTypeLong,
			OpenType:                     FuturesOpenTypeIsolated,
			Leverage:                     2,
			MaxLeverageView:              500,
			Level:                        6,
			MaxVolume:                    4500000,
			MaintenanceMarginRate:        0.05,
			InitialMarginRate:            0.1,
			CurrentMaintenanceMarginRate: 0.001,
		},
		{
			PositionType:                 FuturesPositionTypeShort,
			OpenType:                     FuturesOpenTypeIsolated,
			Leverage:                     3,
			MaxLeverageView:              500,
			Level:                        6,
			MaxVolume:                    4500000,
			MaintenanceMarginRate:        0.05,
			InitialMarginRate:            0.1,
			CurrentMaintenanceMarginRate: 0.001,
		},
	}
	assert.Equal(t, exp, result, "GetFuturesLeverage should decode both position sides")
}

func TestGetFuturesSubAccountLeverage(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		skipWithoutSubAccount(t)
		result, err := ex.GetFuturesSubAccountLeverage(t.Context(), liveSubAccount, futuresTradablePair)
		require.NoError(t, err, "GetFuturesSubAccountLeverage must not error")
		require.NotEmpty(t, result, "the sub-account's leverage must be returned")
		for _, side := range result {
			require.NotNil(t, side, "each position side must be returned")
			assert.Contains(t, []uint8{FuturesPositionTypeLong, FuturesPositionTypeShort}, side.PositionType, "each position side should be long or short")
			assert.Positive(t, side.Leverage, "each position side should carry its leverage")
		}
	})

	for _, tc := range []struct {
		name       string
		subAccount string
		symbol     currency.Pair
		cancelled  bool
		err        error
	}{
		{name: "an empty sub-account is refused", symbol: futuresTradablePair, err: errInvalidSubAccountName},
		{name: "an empty pair is refused", subAccount: "Mexc_Sub_01", symbol: currency.EMPTYPAIR, err: currency.ErrSymbolStringEmpty},
		{name: "a cancelled call is abandoned", subAccount: "Mexc_Sub_01", symbol: futuresTradablePair, cancelled: true, err: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, requests := newRefusingTestExchange(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			_, err := ex.GetFuturesSubAccountLeverage(ctx, tc.subAccount, tc.symbol)
			assert.ErrorIs(t, err, tc.err, "GetFuturesSubAccountLeverage should return why the call was not sent")
			assert.Zero(t, requests.Load(), "nothing should be sent")
		})
	}

	ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
	leverage := futuresRoute{
		method: http.MethodGet,
		path:   "private/position/leverage/subaccount",
		query:  "subAccount=Mexc_Sub_01&symbol=ETH_USDT",
		data: `[{"subAccount":"Mexc_Sub_01","subUid":"49910511","symbol":"ETH_USDT","level":6,"maxVol":4500000,"mmr":0.05,` +
			`"imr":0.1,"positionType":1,"openType":1,"leverage":2,"limitBySys":false,"currentMmr":0.001,"maxLeverageView":500},` +
			`{"subAccount":"Mexc_Sub_01","subUid":"49910511","symbol":"ETH_USDT","level":6,"maxVol":4500000,"mmr":0.05,"imr":0.1,` +
			`"positionType":2,"openType":1,"leverage":3,"limitBySys":true,"currentMmr":0.001,"maxLeverageView":500}]`,
	}

	for _, tc := range []struct {
		name string
		data string
		want []*FuturesSubAccountLeverageResponse
		err  error
	}{
		{name: "a reply naming another sub-account is refused", data: `[{"subAccount":"Mexc_Sub_02","symbol":"ETH_USDT","positionType":1,"leverage":2}]`, err: errSubAccountReplyMismatch},
		{name: "a reply naming another contract is refused", data: `[{"subAccount":"Mexc_Sub_01","symbol":"BTC_USDT","positionType":1,"leverage":2}]`, err: errSubAccountReplyMismatch},
		{name: "a second side naming another sub-account is refused", data: `[{"subAccount":"Mexc_Sub_01","symbol":"ETH_USDT","positionType":1,"leverage":2},{"subAccount":"Mexc_Sub_02","symbol":"ETH_USDT","positionType":2,"leverage":3}]`, err: errSubAccountReplyMismatch},
		{name: "a second side naming another contract is refused", data: `[{"subAccount":"Mexc_Sub_01","symbol":"ETH_USDT","positionType":1,"leverage":2},{"subAccount":"Mexc_Sub_01","symbol":"BTC_USDT","positionType":2,"leverage":3}]`, err: errSubAccountReplyMismatch},
		{name: "a reply naming another contract without a sub-account is refused", data: `[{"symbol":"BTC_USDT","positionType":1,"leverage":2}]`, err: errSubAccountReplyMismatch},
		{name: "a reply naming another sub-account without a contract is refused", data: `[{"subAccount":"Mexc_Sub_02","positionType":1,"leverage":2}]`, err: errSubAccountReplyMismatch},
		{name: "a null side is passed over and a later side naming another sub-account refused", data: `[null,{"subAccount":"Mexc_Sub_02","symbol":"ETH_USDT","positionType":1,"leverage":2}]`, err: errSubAccountReplyMismatch},
		{name: "a third side naming another contract is refused", data: `[{"subAccount":"Mexc_Sub_01","symbol":"ETH_USDT","positionType":1,"leverage":2},null,{"subAccount":"Mexc_Sub_01","symbol":"BTC_USDT","positionType":2,"leverage":3}]`, err: errSubAccountReplyMismatch},
		{
			name: "a null side before a matching one is accepted",
			data: `[null,{"subAccount":"Mexc_Sub_01","symbol":"ETH_USDT","positionType":1,"leverage":2}]`,
			want: []*FuturesSubAccountLeverageResponse{nil, {SubAccount: "Mexc_Sub_01", Symbol: "ETH_USDT", PositionType: FuturesPositionTypeLong, Leverage: 2}},
		},
		{
			name: "a reply leaving the names out is accepted",
			data: `[{"positionType":1,"leverage":2}]`,
			want: []*FuturesSubAccountLeverageResponse{{PositionType: FuturesPositionTypeLong, Leverage: 2}},
		},
		{
			name: "a reply naming only the sub-account is accepted",
			data: `[{"subAccount":"Mexc_Sub_01","positionType":1,"leverage":2}]`,
			want: []*FuturesSubAccountLeverageResponse{{SubAccount: "Mexc_Sub_01", PositionType: FuturesPositionTypeLong, Leverage: 2}},
		},
		{
			name: "a reply naming only the contract is accepted",
			data: `[{"symbol":"ETH_USDT","positionType":1,"leverage":2}]`,
			want: []*FuturesSubAccountLeverageResponse{{Symbol: "ETH_USDT", PositionType: FuturesPositionTypeLong, Leverage: 2}},
		},
		{
			name: "an empty reply is accepted",
			data: `[]`,
			want: []*FuturesSubAccountLeverageResponse{},
		},
		{
			name: "names in another case or form are accepted",
			data: `[{"subAccount":" mexc_sub_01","symbol":"ethusdt","positionType":1,"leverage":2}]`,
			want: []*FuturesSubAccountLeverageResponse{{SubAccount: " mexc_sub_01", Symbol: "ethusdt", PositionType: FuturesPositionTypeLong, Leverage: 2}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "private/position/leverage/subaccount",
				query:  "subAccount=Mexc_Sub_01&symbol=ETH_USDT",
				data:   tc.data,
			}), liveUnavailable)
			result, err := ex.GetFuturesSubAccountLeverage(t.Context(), "Mexc_Sub_01", ethUSDT)
			require.ErrorIs(t, err, tc.err, "GetFuturesSubAccountLeverage must refuse only a reply naming another sub-account or contract")
			if tc.err != nil {
				assert.ErrorContains(t, err, "Mexc_Sub_01", "the refusal should name the sub-account asked for")
				assert.Nil(t, result, "a refused reply should return no leverage")
				return
			}
			assert.Equal(t, tc.want, result, "GetFuturesSubAccountLeverage should return each position side as the venue sent it")
		})
	}

	t.Run("the read draws on its own rate limit", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, leverage), liveUnavailable)
		// With no other endpoint's limiter held, a request drawing on another budget fails before it is sent
		request.WithLimiter(request.RateLimitDefinitions{futuresSubAccountLeverageEPL: rateLimits[futuresSubAccountLeverageEPL]})(ex.Requester)
		_, err := ex.GetFuturesSubAccountLeverage(t.Context(), "Mexc_Sub_01", ethUSDT)
		require.NoError(t, err, "GetFuturesSubAccountLeverage must draw on its own rate limit")
	})

	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v1/private/position/leverage/subaccount", r.URL.Path, "the leverage should be read from its path")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":false,"code":1001,"message":"Contract does not exist"}`))
		}, liveUnavailable)
		result, err := ex.GetFuturesSubAccountLeverage(t.Context(), "Mexc_Sub_01", ethUSDT)
		assert.ErrorIs(t, err, errFuturesRequestFailed, "the venue's refusal should be returned")
		assert.Nil(t, result, "a refused request should return no leverage")
	})

	t.Run("both position sides", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, leverage), liveUnavailable)
		result, err := ex.GetFuturesSubAccountLeverage(t.Context(), "Mexc_Sub_01", ethUSDT)
		require.NoError(t, err, "GetFuturesSubAccountLeverage must not error")
		exp := []*FuturesSubAccountLeverageResponse{
			{
				SubAccount:                   "Mexc_Sub_01",
				SubUID:                       "49910511",
				Symbol:                       "ETH_USDT",
				PositionType:                 FuturesPositionTypeLong,
				OpenType:                     FuturesOpenTypeIsolated,
				Leverage:                     2,
				MaxLeverageView:              500,
				Level:                        6,
				MaxVolume:                    4500000,
				MaintenanceMarginRate:        0.05,
				InitialMarginRate:            0.1,
				CurrentMaintenanceMarginRate: 0.001,
			},
			{
				SubAccount:                   "Mexc_Sub_01",
				SubUID:                       "49910511",
				Symbol:                       "ETH_USDT",
				PositionType:                 FuturesPositionTypeShort,
				OpenType:                     FuturesOpenTypeIsolated,
				Leverage:                     3,
				MaxLeverageView:              500,
				Level:                        6,
				MaxVolume:                    4500000,
				MaintenanceMarginRate:        0.05,
				InitialMarginRate:            0.1,
				LimitBySystem:                true,
				CurrentMaintenanceMarginRate: 0.001,
			},
		}
		assert.Equal(t, exp, result, "GetFuturesSubAccountLeverage should decode both position sides of the sub-account")
	})
}

func TestChangeFuturesLeverage(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfExamplePositionHeld(t, ex)
		// The account holds no position of the example's ID, checked above, so there is no leverage to change
		err := ex.ChangeFuturesLeverage(t.Context(), &FuturesChangeLeverageRequest{PositionID: futuresExamplePositionID, Leverage: 20})
		require.NoError(t, answeredOnMerits(err), "ChangeFuturesLeverage must be answered on its merits")
	})
	require.ErrorIs(t, e.ChangeFuturesLeverage(t.Context(), nil), common.ErrNilPointer)
	require.ErrorIs(t, e.ChangeFuturesLeverage(t.Context(), &FuturesChangeLeverageRequest{PositionID: 1}), errInvalidLeverage)
	require.ErrorIs(t, e.ChangeFuturesLeverage(t.Context(), &FuturesChangeLeverageRequest{Leverage: 2, OpenType: FuturesOpenTypeIsolated, PositionType: FuturesPositionTypeLong}), currency.ErrSymbolStringEmpty)
	require.ErrorIs(t, e.ChangeFuturesLeverage(t.Context(), &FuturesChangeLeverageRequest{Leverage: 2, Symbol: "BTC_USDT", PositionType: FuturesPositionTypeLong}), errInvalidOpenType)
	require.ErrorIs(t, e.ChangeFuturesLeverage(t.Context(), &FuturesChangeLeverageRequest{Leverage: 2, Symbol: "BTC_USDT", OpenType: FuturesOpenTypeCross}), errInvalidPositionType)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/position/change_leverage",
		body:   `{"leverage":20,"openType":2,"symbol":"BTC_USDT","positionType":2}`,
	}), liveUnavailable)
	require.NoError(t, ex.ChangeFuturesLeverage(t.Context(), &FuturesChangeLeverageRequest{
		Leverage:     20,
		OpenType:     FuturesOpenTypeCross,
		Symbol:       "BTC_USDT",
		PositionType: FuturesPositionTypeShort,
	}), "ChangeFuturesLeverage must not error for a position side")

	ex = testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/position/change_leverage",
		body:   `{"positionId":1109973831,"leverage":5}`,
	}), liveUnavailable)
	require.NoError(t, ex.ChangeFuturesLeverage(t.Context(), &FuturesChangeLeverageRequest{PositionID: 1109973831, Leverage: 5}),
		"ChangeFuturesLeverage must not error for an open position")
}

func TestGetFuturesPositionMode(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/position/position_mode",
		data:   `2`,
	}), liveReadOnly)
	result, err := ex.GetFuturesPositionMode(t.Context())
	require.NoError(t, err, "GetFuturesPositionMode must not error")
	if !mockTests {
		assert.Contains(t, []uint8{FuturesPositionModeHedge, FuturesPositionModeOneWay}, result, "the position mode should be hedge or one-way")
		return
	}
	assert.EqualValues(t, FuturesPositionModeOneWay, result, "the position mode should be decoded")
}

func TestGetFuturesSubAccountPositionMode(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		skipWithoutSubAccount(t)
		result, err := ex.GetFuturesSubAccountPositionMode(t.Context(), liveSubAccount)
		require.NoError(t, err, "GetFuturesSubAccountPositionMode must not error")
		require.NotNil(t, result, "the sub-account's position mode must be returned")
		assert.Contains(t, []uint8{FuturesPositionModeHedge, FuturesPositionModeOneWay}, result.PositionMode, "the position mode should be hedge or one-way")
	})

	for _, tc := range []struct {
		name       string
		subAccount string
		cancelled  bool
		err        error
	}{
		{name: "an empty sub-account is refused", err: errInvalidSubAccountName},
		{name: "a cancelled call is abandoned", subAccount: "Mexc_Sub_01", cancelled: true, err: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, requests := newRefusingTestExchange(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			_, err := ex.GetFuturesSubAccountPositionMode(ctx, tc.subAccount)
			assert.ErrorIs(t, err, tc.err, "GetFuturesSubAccountPositionMode should return why the call was not sent")
			assert.Zero(t, requests.Load(), "nothing should be sent")
		})
	}

	for _, tc := range []struct {
		name string
		data string
		exp  *FuturesSubAccountPositionModeResponse
		err  error
	}{
		{name: "a sub-account in hedge mode", data: `{"subAccount":"Mexc_Sub_01","positionMode":1}`, exp: &FuturesSubAccountPositionModeResponse{SubAccount: "Mexc_Sub_01", PositionMode: FuturesPositionModeHedge}},
		{name: "a sub-account in one-way mode", data: `{"subAccount":"Mexc_Sub_01","positionMode":2}`, exp: &FuturesSubAccountPositionModeResponse{SubAccount: "Mexc_Sub_01", PositionMode: FuturesPositionModeOneWay}},
		{name: "a list of the sub-account alone", data: `[{"subAccount":"Mexc_Sub_01","positionMode":1}]`, exp: &FuturesSubAccountPositionModeResponse{SubAccount: "Mexc_Sub_01", PositionMode: FuturesPositionModeHedge}},
		{name: "a reply without a position mode is refused", data: `{"subAccount":"Mexc_Sub_01"}`, err: errInvalidPositionMode},
		{name: "an unknown position mode is refused", data: `{"subAccount":"Mexc_Sub_01","positionMode":3}`, err: errInvalidPositionMode},
		{name: "a reply without data is refused", err: errInvalidPositionMode},
		{name: "an empty list is refused", data: `[]`, err: errInvalidPositionMode},
		{name: "a list of null is refused", data: `[null]`, err: errInvalidPositionMode},
		{name: "a list of two sub-accounts is refused", data: `[{"subAccount":"Mexc_Sub_01","positionMode":1},{"subAccount":"Mexc_Sub_02","positionMode":2}]`, err: errInvalidPositionMode},
		{name: "a reply naming another sub-account is refused", data: `{"subAccount":"Mexc_Sub_02","positionMode":1}`, err: errSubAccountReplyMismatch},
		{name: "a reply leaving the sub-account out is accepted", data: `{"positionMode":2}`, exp: &FuturesSubAccountPositionModeResponse{PositionMode: FuturesPositionModeOneWay}},
		{name: "the sub-account in another case is accepted", data: `{"subAccount":"mexc_sub_01 ","positionMode":1}`, exp: &FuturesSubAccountPositionModeResponse{SubAccount: "mexc_sub_01 ", PositionMode: FuturesPositionModeHedge}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "private/position/position_mode/subaccount",
				query:  "subAccount=Mexc_Sub_01",
				data:   tc.data,
			}), liveUnavailable)
			result, err := ex.GetFuturesSubAccountPositionMode(t.Context(), "Mexc_Sub_01")
			require.ErrorIs(t, err, tc.err, "GetFuturesSubAccountPositionMode must read one sub-account's mode and refuse any other reply")
			if tc.err != nil {
				assert.ErrorContains(t, err, "Mexc_Sub_01", "the refusal should name the sub-account")
			}
			assert.Equal(t, tc.exp, result, "GetFuturesSubAccountPositionMode should decode the sub-account and its position mode")
		})
	}

	t.Run("the read draws on its own rate limit", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/position/position_mode/subaccount",
			query:  "subAccount=Mexc_Sub_01",
			data:   `{"subAccount":"Mexc_Sub_01","positionMode":1}`,
		}), liveUnavailable)
		// With no other endpoint's limiter held, a request drawing on another budget fails before it is sent
		request.WithLimiter(request.RateLimitDefinitions{futuresSubAccountPositionModeEPL: rateLimits[futuresSubAccountPositionModeEPL]})(ex.Requester)
		_, err := ex.GetFuturesSubAccountPositionMode(t.Context(), "Mexc_Sub_01")
		require.NoError(t, err, "GetFuturesSubAccountPositionMode must draw on its own rate limit")
	})

	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v1/private/position/position_mode/subaccount", r.URL.Path, "the position mode should be read from its path")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`))
		}, liveUnavailable)
		result, err := ex.GetFuturesSubAccountPositionMode(t.Context(), "Mexc_Sub_01")
		assert.ErrorIs(t, err, errFuturesRequestFailed, "the venue's refusal should be returned")
		assert.Nil(t, result, "a refused request should return no position mode")
	})

	// The page's example shows leverage rows, which carry no position mode
	t.Run("the page's example", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/position/position_mode/subaccount",
			query:  "subAccount=hahahhahaha",
			data: `[{"level":6,"maxVol":4500000,"subAccount":"hahahhahaha","mmr":0.05,"imr":0.1,"positionType":1,"openType":1,` +
				`"leverage":2,"limitBySys":false,"currentMmr":0.001,"maxLeverageView":500},{"level":6,"maxVol":4500000,` +
				`"subAccount":"hahahhahaha","mmr":0.05,"imr":0.1,"positionType":2,"openType":1,"leverage":2,"limitBySys":false,` +
				`"currentMmr":0.001,"maxLeverageView":500}]`,
		}), liveUnavailable)
		result, err := ex.GetFuturesSubAccountPositionMode(t.Context(), "hahahhahaha")
		assert.ErrorIs(t, err, errInvalidPositionMode, "a reply of leverage rows should be refused rather than read as a position mode")
		assert.Nil(t, result, "a refused reply should return no position mode")
	})
}

func TestChangeFuturesPositionMode(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		mode, err := ex.GetFuturesPositionMode(t.Context())
		require.NoError(t, err, "GetFuturesPositionMode must not error")
		// The mode just read, so the setting is left as it was
		require.NoError(t, answeredOnMerits(ex.ChangeFuturesPositionMode(t.Context(), mode)), "ChangeFuturesPositionMode must be answered on its merits")
	})
	require.ErrorIs(t, e.ChangeFuturesPositionMode(t.Context(), 0), errInvalidPositionMode)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/position/change_position_mode",
		body:   `{"positionMode":1}`,
	}), liveUnavailable)
	require.NoError(t, ex.ChangeFuturesPositionMode(t.Context(), FuturesPositionModeHedge), "ChangeFuturesPositionMode must not error")
}

func TestChangeFuturesMultiAssetMode(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		// There is no read of this mode to restore it from, so this switches multi-asset margin off
		require.NoError(t, answeredOnMerits(ex.ChangeFuturesMultiAssetMode(t.Context(), false)), "ChangeFuturesMultiAssetMode must be answered on its merits")
	})
	replay := futuresHandler(t, futuresRoute{method: http.MethodPost, path: "private/multiAssets/changeMultiAssetMode/true"})
	ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"), "ChangeFuturesMultiAssetMode should send a form request, as the venue documents")
		replay(w, r)
	}, liveUnavailable)
	require.NoError(t, ex.ChangeFuturesMultiAssetMode(t.Context(), true), "ChangeFuturesMultiAssetMode must not error")
}

func TestGetFuturesSelfTradePreventionGroups(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		skipUnlessMarketMaker(t)
		result, err := ex.GetFuturesSelfTradePreventionGroups(t.Context(), "")
		require.NoError(t, answeredOnMerits(err), "GetFuturesSelfTradePreventionGroups must be answered on its merits")
		for _, group := range result {
			assert.NotEmpty(t, group.GroupName, "every group should carry its name")
		}
	})
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/market_maker/self_trade/blacklist",
		query:  "configName=stpconfi001",
		data:   `[{"groupName":"stpconfi001","blackList":["45359845","72009483"],"createTime":1768804555000,"updateTime":1768804555000}]`,
	}), liveUnavailable)
	result, err := ex.GetFuturesSelfTradePreventionGroups(t.Context(), "stpconfi001")
	require.NoError(t, err, "GetFuturesSelfTradePreventionGroups must not error")
	exp := []*FuturesSelfTradePreventionGroupResponse{{
		GroupName:  "stpconfi001",
		BlackList:  []FuturesID{"45359845", "72009483"},
		CreateTime: types.Time(time.UnixMilli(1768804555000)),
		UpdateTime: types.Time(time.UnixMilli(1768804555000)),
	}}
	assert.Equal(t, exp, result, "GetFuturesSelfTradePreventionGroups should decode every field")
}

func TestGetFuturesSelfTradePreventionGroup(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		skipUnlessMarketMaker(t)
		result, err := ex.GetFuturesSelfTradePreventionGroup(t.Context())
		require.NoError(t, answeredOnMerits(err), "GetFuturesSelfTradePreventionGroup must be answered on its merits")
		if err == nil && result != nil {
			assert.NotEmpty(t, result.GroupName, "the account's group should carry its name")
		}
	})
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/market_maker/self_trade/blacklist/search",
		data:   `{"groupName":"stpconfi001","blackList":[45359845],"createTime":1768804555000}`,
	}), liveUnavailable)
	result, err := ex.GetFuturesSelfTradePreventionGroup(t.Context())
	require.NoError(t, err, "GetFuturesSelfTradePreventionGroup must not error")
	// The member is sent as a number
	exp := &FuturesSelfTradePreventionGroupResponse{GroupName: "stpconfi001", BlackList: []FuturesID{"45359845"}, CreateTime: types.Time(time.UnixMilli(1768804555000))}
	assert.Equal(t, exp, result, "GetFuturesSelfTradePreventionGroup should decode every field")
}

func TestCreateFuturesSelfTradePreventionGroup(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipUnlessMarketMaker(t)
		ctx := context.WithoutCancel(t.Context())
		name := "gct" + strconv.FormatInt(time.Now().UnixMilli(), 36)
		id, err := ex.CreateFuturesSelfTradePreventionGroup(t.Context(), &FuturesSelfTradePreventionGroupRequest{ConfigName: name, Blacklist: []uint64{45359845, 72009483}})
		require.NoError(t, answeredOnMerits(err), "CreateFuturesSelfTradePreventionGroup must be answered on its merits")
		if err != nil {
			return
		}
		t.Cleanup(func() {
			assert.NoError(t, answeredOnMerits(ex.DeleteFuturesSelfTradePreventionGroup(ctx, name)), "DeleteFuturesSelfTradePreventionGroup should be answered on its merits")
		})
		assert.Positive(t, id, "the created group's ID should be positive")
	})
	_, err := e.CreateFuturesSelfTradePreventionGroup(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer)
	_, err = e.CreateFuturesSelfTradePreventionGroup(t.Context(), &FuturesSelfTradePreventionGroupRequest{Blacklist: []uint64{1, 2}})
	require.ErrorIs(t, err, errSelfTradePreventionGroupNameRequired)
	_, err = e.CreateFuturesSelfTradePreventionGroup(t.Context(), &FuturesSelfTradePreventionGroupRequest{ConfigName: "stp"})
	require.ErrorIs(t, err, errUIDRequired)
	_, err = e.CreateFuturesSelfTradePreventionGroup(t.Context(), &FuturesSelfTradePreventionGroupRequest{ConfigName: "stp", Blacklist: []uint64{1}})
	require.ErrorIs(t, err, errSelfTradePreventionUIDsShort)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/market_maker/self_trade/blacklist/create",
		body:   `{"configName":"stpconfi001","blacklist":[45359845,72009483]}`,
		data:   `1`,
	}), liveUnavailable)
	result, err := ex.CreateFuturesSelfTradePreventionGroup(t.Context(), &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: []uint64{45359845, 72009483}})
	require.NoError(t, err, "CreateFuturesSelfTradePreventionGroup must not error")
	assert.EqualValues(t, 1, result, "the group's ID should be returned")
}

func TestUpdateFuturesSelfTradePreventionGroup(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipUnlessMarketMaker(t)
		// The account holds no group of the made-up name, checked as it is made, so there is none to change
		err := ex.UpdateFuturesSelfTradePreventionGroup(t.Context(), &FuturesSelfTradePreventionGroupRequest{ConfigName: absentGroupName(t, ex), Blacklist: []uint64{45359845}})
		require.NoError(t, answeredOnMerits(err), "UpdateFuturesSelfTradePreventionGroup must be answered on its merits")
	})
	require.ErrorIs(t, e.UpdateFuturesSelfTradePreventionGroup(t.Context(), &FuturesSelfTradePreventionGroupRequest{ConfigName: "stp"}), errUIDRequired)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/market_maker/self_trade/blacklist/update",
		body:   `{"configName":"stpconfi001","blacklist":[45359845]}`,
	}), liveUnavailable)
	require.NoError(t, ex.UpdateFuturesSelfTradePreventionGroup(t.Context(), &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: []uint64{45359845}}),
		"UpdateFuturesSelfTradePreventionGroup must not error")
}

func TestDeleteFuturesSelfTradePreventionGroup(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipUnlessMarketMaker(t)
		// The account holds no group of the made-up name, checked as it is made, so there is none to delete
		require.NoError(t, answeredOnMerits(ex.DeleteFuturesSelfTradePreventionGroup(t.Context(), absentGroupName(t, ex))), "DeleteFuturesSelfTradePreventionGroup must be answered on its merits")
	})
	require.ErrorIs(t, e.DeleteFuturesSelfTradePreventionGroup(t.Context(), ""), errSelfTradePreventionGroupNameRequired)

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodPost,
		path:   "private/market_maker/self_trade/blacklist/delete",
		body:   `{"configName":"stpconfi001"}`,
	}), liveUnavailable)
	require.NoError(t, ex.DeleteFuturesSelfTradePreventionGroup(t.Context(), "stpconfi001"), "DeleteFuturesSelfTradePreventionGroup must not error")
}

func TestSameSubAccount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		requested, replied string
		same               bool
	}{
		{requested: "Mexc_Sub_01", replied: "Mexc_Sub_01", same: true},
		{requested: "Mexc_Sub_01", replied: "mexc_sub_01", same: true},
		{requested: "Mexc_Sub_01", replied: " Mexc_Sub_01 ", same: true},
		{requested: " Mexc_Sub_01 ", replied: "Mexc_Sub_01", same: true},
		{requested: "Mexc_Sub_01", replied: "", same: true},
		{requested: "Mexc_Sub_01", replied: "  ", same: true},
		{requested: "Mexc_Sub_01", replied: "Mexc_Sub_02"},
		{requested: "Mexc_Sub_01", replied: "MexcSub01"},
		{requested: "Mexc_Sub_01", replied: "Mexc_Sub_012"},
		{requested: "Mexc_Sub_012", replied: "Mexc_Sub_01"},
	} {
		t.Run(tc.requested+" and "+strconv.Quote(tc.replied), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.same, sameSubAccount(tc.requested, tc.replied), "sameSubAccount should match the sub-account asked for or a reply leaving it out")
		})
	}
}

func TestSameContract(t *testing.T) {
	t.Parallel()
	ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
	// Built from items rather than with NewCode, which would keep the padded codes in the shared currency store
	padded := currency.Pair{
		Base:      currency.Code{Item: &currency.Item{Symbol: " ETH", Lower: " eth"}},
		Quote:     currency.Code{Item: &currency.Item{Symbol: "USDT ", Lower: "usdt "}},
		Delimiter: currency.UnderscoreDelimiter,
	}
	for _, tc := range []struct {
		requested currency.Pair
		replied   string
		same      bool
	}{
		{requested: ethUSDT, replied: "ETH_USDT", same: true},
		{requested: ethUSDT, replied: "eth_usdt", same: true},
		{requested: ethUSDT, replied: "ETHUSDT", same: true},
		{requested: ethUSDT, replied: " ETH-USDT ", same: true},
		{requested: ethUSDT, replied: "ETH/USDT", same: true},
		{requested: currency.NewPair(currency.ETH, currency.USDT), replied: "ETH_USDT", same: true},
		{requested: padded, replied: "ETH_USDT", same: true},
		{requested: currency.NewPairWithDelimiter("ETH", "USDT", "/"), replied: "ETH_USDT", same: true},
		{requested: ethUSDT, replied: "", same: true},
		{requested: ethUSDT, replied: "  ", same: true},
		{requested: ethUSDT, replied: "BTC_USDT"},
		{requested: ethUSDT, replied: "ETH_USDC"},
		{requested: ethUSDT, replied: "ETH_USDTX"},
		{requested: ethUSDT, replied: "ETH_USD"},
		{requested: ethUSDT, replied: "ETH.USDT"},
		{requested: ethUSDT, replied: "ETH USDT"},
	} {
		t.Run(tc.requested.String()+" and "+strconv.Quote(tc.replied), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.same, sameContract(tc.requested, tc.replied), "sameContract should match the contract asked for in any case or form, or a reply leaving it out")
		})
	}
}
