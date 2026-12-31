package mexc

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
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
	sydney, err := time.LoadLocation("Australia/Sydney")
	require.NoError(t, err, "LoadLocation must not error")
	august := time.Date(2025, time.August, 1, 0, 0, 0, 0, sydney)
	for _, tc := range []struct {
		name       string
		start, end time.Time
		exp        url.Values
		err        error
	}{
		{name: "a 90 day window", start: start, end: start.Add(futuresHistoryWindow), exp: url.Values{"start_time": {"1761000000000"}, "end_time": {"1768776000000"}}},
		{name: "a 90 day window in which clocks go forward an hour", start: august, end: august.Add(futuresHistoryWindow), exp: url.Values{"start_time": {"1753970400000"}, "end_time": {"1761746400000"}}},
		{name: "an open start", end: start, exp: url.Values{"end_time": {"1761000000000"}}},
		{name: "an open end", start: start, exp: url.Values{"start_time": {"1761000000000"}}},
		{name: "a window within one millisecond", start: start, end: start.Add(time.Nanosecond), exp: url.Values{"start_time": {"1761000000000"}, "end_time": {"1761000000000"}}},
		{name: "a window wider than 90 days", start: start, end: start.Add(futuresHistoryWindow + time.Millisecond), exp: url.Values{}, err: errHistoryWindowTooWide},
		{name: "a window a nanosecond wider than 90 days", start: start, end: start.Add(futuresHistoryWindow + time.Nanosecond), exp: url.Values{}, err: errHistoryWindowTooWide},
		{name: "a window wider than 90 days from before 1970", start: time.UnixMilli(-1), end: start, exp: url.Values{}, err: errHistoryWindowTooWide},
		{name: "a window wider than 90 days from the epoch", start: time.UnixMilli(0), end: start, exp: url.Values{}, err: errHistoryWindowTooWide},
		{name: "a window wider than 90 days from a time to come", start: time.Now().Add(time.Hour), end: time.Now().Add(2*time.Hour + futuresHistoryWindow), exp: url.Values{}, err: errHistoryWindowTooWide},
		{name: "a window ending before it starts", start: start, end: start.Add(-time.Second), exp: url.Values{}, err: common.ErrStartAfterEnd},
		{name: "a window ending more than 90 days before it starts", start: start, end: start.Add(-futuresHistoryWindow - time.Hour), exp: url.Values{}, err: common.ErrStartAfterEnd},
		{name: "a start before 1970", start: time.UnixMilli(-1), exp: url.Values{}, err: common.ErrTimeBeforeUnixEpoch},
		{name: "an end before 1970", end: time.UnixMilli(-1), exp: url.Values{}, err: common.ErrTimeBeforeUnixEpoch},
		{name: "a start too late", start: lateTime, exp: url.Values{}, err: common.ErrTimeTooLate},
		{name: "an end too late", end: lateTime, exp: url.Values{}, err: common.ErrTimeTooLate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			require.ErrorIs(t, setFuturesTimeWindow(params, tc.start, tc.end), tc.err, "setFuturesTimeWindow must return the expected error")
			assert.Equal(t, tc.exp, params, "setFuturesTimeWindow should set the window's bounds in milliseconds, and nothing when it refuses the window")
		})
	}
}

func TestValidPositionType(t *testing.T) {
	t.Parallel()
	testUint8Validator(t, validPositionType, FuturesPositionTypeLong, FuturesPositionTypeShort)
}

func TestGetFuturesAccountAssets(t *testing.T) {
	t.Parallel()
	testReplyNames(t, `{"unrealized":1,"bonus":2,"bonusExpireTime":1761888808839,"availableCash":3,"availableOpen":4,"contributeMarginAmount":5}`, FuturesAccountAssetResponse{
		Unrealised: 1, Bonus: 2, BonusExpireTime: types.Time(time.UnixMilli(1761888808839)), AvailableCash: 3, AvailableOpen: 4, ContributeMarginAmount: 5,
	})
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
		currencies := make(common.Seen[string], len(result))
		for _, a := range result {
			assertLiveFuturesAsset(t, a)
			assert.Falsef(t, currencies.CheckAndRecord(a.Currency.Upper().String()), "%s should be listed once", a.Currency)
		}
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

// assertLiveFuturesAsset checks a live futures balance names its currency and holds no negative amount
func assertLiveFuturesAsset(t *testing.T, a *FuturesAccountAssetResponse) {
	t.Helper()
	require.NotNil(t, a, "each asset must be returned")
	assert.False(t, a.Currency.IsEmpty(), "each asset should name its currency")
	for name, amount := range map[string]float64{
		"position margin": a.PositionMargin, "frozen balance": a.FrozenBalance, "available balance": a.AvailableBalance,
		"cash balance": a.CashBalance, "available cash": a.AvailableCash, "balance available to open": a.AvailableOpen,
	} {
		assert.GreaterOrEqualf(t, amount, 0.0, "%s's %s should not be negative", a.Currency, name)
	}
}

func TestGetFuturesAccountAsset(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		assets, err := ex.GetFuturesAccountAssets(t.Context())
		require.NoError(t, err, "GetFuturesAccountAssets must not error")
		if len(assets) == 0 {
			t.Skip("the account holds no futures asset to read back")
		}
		require.NotNil(t, assets[0], "the first asset listed must be returned")
		result, err := ex.GetFuturesAccountAsset(t.Context(), assets[0].Currency)
		require.NoError(t, err, "GetFuturesAccountAsset must not error")
		assertLiveFuturesAsset(t, result)
		assert.True(t, assets[0].Currency.Equal(result.Currency), "the currency asked for should be returned")
	})
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			_, err := ex.GetFuturesAccountAsset(t.Context(), currency.USDT)
			return err
		})
	})
	_, err := e.GetFuturesAccountAsset(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetFuturesAccountAsset must refuse an empty currency")

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/asset/MX",
		data: `{"currency":"MX","positionMargin":0,"availableBalance":0.9964714959772486,"cashBalance":0.99647149,"frozenBalance":0,` +
			`"equity":0.99647149,"unrealized":0,"bonus":0,"availableCash":0.9964714959772486,"availableOpen":0.9964714959772486,` +
			`"debtAmount":0,"contributeMarginAmount":0,"vcoinId":"8c1e92655f9a4064808ce03ec1a48d38"}`,
	}), liveUnavailable)
	result, err := ex.GetFuturesAccountAsset(t.Context(), currency.NewCode("mx"))
	require.NoError(t, err, "GetFuturesAccountAsset must not error")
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
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesAssetTransferRecords must refuse a nil request")
	testPageSizeRefused(t, 100, func(ctx context.Context, ex *Exchange, size uint64) error {
		_, err := ex.GetFuturesAssetTransferRecords(ctx, &FuturesTransferRecordsRequest{PageSize: size})
		return err
	})

	t.Run("a page number above 2^63 sent exactly", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/account/transfer_record",
			query:  "page_num=18446744073709551615",
			data:   `{"pageSize":20,"totalCount":1,"totalPage":1,"currentPage":18446744073709551615,"resultList":[]}`,
		}), liveUnavailable)
		result, err := ex.GetFuturesAssetTransferRecords(t.Context(), &FuturesTransferRecordsRequest{PageNumber: math.MaxUint64})
		require.NoError(t, err, "GetFuturesAssetTransferRecords must send the page number's exact decimal")
		exp := &FuturesPageResponse[FuturesTransferRecordResponse]{PageSize: 20, TotalCount: 1, TotalPage: 1, CurrentPage: math.MaxUint64, ResultList: []FuturesTransferRecordResponse{}}
		assert.Equal(t, exp, result, "GetFuturesAssetTransferRecords should decode the page past the last")
	})

	for name, tc := range map[string]struct {
		req   *FuturesTransferRecordsRequest
		query string
	}{
		"a state alone": {&FuturesTransferRecordsRequest{State: "SUCCESS"}, "page_num=1&state=SUCCESS"},
		"a type alone":  {&FuturesTransferRecordsRequest{Type: "OUT"}, "page_num=1&type=OUT"},
		"a full page":   {&FuturesTransferRecordsRequest{PageSize: futuresDefaultPageSizeLimit}, "page_num=1&page_size=100"},
		"lower case":    {&FuturesTransferRecordsRequest{Currency: currency.BTC.Lower()}, "currency=BTC&page_num=1"},
	} {
		testFuturesRequest(t, name, &futuresRoute{method: http.MethodGet, path: "private/account/transfer_record", query: tc.query, data: `{"resultList":[]}`}, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetFuturesAssetTransferRecords(ctx, tc.req)
			return err
		})
	}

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
		assertLiveFuturesPage(t, result, 20)
		for i, r := range result.ResultList {
			assert.Truef(t, currency.USDT.Equal(r.Currency), "record %d should be of the currency asked for", i)
			assert.Equalf(t, "SUCCESS", r.State, "record %d should be in the state asked for", i)
			assert.Equalf(t, "IN", r.Type, "record %d should be of the type asked for", i)
			assert.Positivef(t, r.Amount, "record %d should move an amount", i)
			assert.Falsef(t, r.CreateTime.Time().After(time.Now()), "record %d should not be made in the future", i)
		}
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
	testFuturesRequest(t, "a week", &futuresRoute{method: http.MethodGet, path: "private/account/profit_rate/2", data: `{}`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesProfitRate(ctx, FuturesProfitRateWeek)
		return err
	})
	t.Run("a day", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/account/profit_rate/1", data: `{"ranking":1}`}), liveUnavailable)
		result, err := ex.GetFuturesProfitRate(t.Context(), FuturesProfitRateDay)
		require.NoError(t, err, "GetFuturesProfitRate must not error")
		assert.Equal(t, &FuturesProfitRateResponse{Ranking: 1}, result, "the account's ranking should be returned")
	})
	_, err := e.GetFuturesProfitRate(t.Context(), 3)
	require.ErrorIs(t, err, errInvalidProfitRateType, "GetFuturesProfitRate must refuse an unknown period")

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/profit_rate/2",
		data:   `{"ranking":0,"profitRate":0.0125,"statisticTime":1666612800000}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesProfitRate(t.Context(), FuturesProfitRateWeek)
	require.NoError(t, err, "GetFuturesProfitRate must not error")
	if !mockTests {
		require.NotNil(t, result, "the profit rate must be returned")
		assert.False(t, result.StatisticTime.Time().After(time.Now().Add(time.Minute)), "the profit rate should not be reckoned in the future")
		return
	}
	assert.Equal(t, &FuturesProfitRateResponse{ProfitRate: 0.0125, StatisticTime: types.Time(time.UnixMilli(1666612800000))}, result,
		"GetFuturesProfitRate should decode every field")
}

func TestGetFuturesFeeDeductionConfigs(t *testing.T) {
	t.Parallel()
	testFuturesRequest(t, "every currency", &futuresRoute{method: http.MethodGet, path: "private/account/feeDeductConfigs", data: `[]`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesFeeDeductionConfigs(ctx)
		return err
	})
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/feeDeductConfigs",
		data:   `[{"deductCoin":"MX","settleCoin":"USDT","discountRatio":0.8},{"deductCoin":"MXPOINT","settleCoin":"USDT","discountRatio":1}]`,
	}), liveReadOnly)
	result, err := ex.GetFuturesFeeDeductionConfigs(t.Context())
	require.NoError(t, err, "GetFuturesFeeDeductionConfigs must not error")
	if !mockTests {
		for _, c := range result {
			require.NotNil(t, c, "each configuration must be returned")
			assert.False(t, c.DeductCoin.IsEmpty(), "each configuration should name the currency deducted")
			assert.Falsef(t, c.SettleCoin.IsEmpty(), "%s's configuration should name the settlement currency", c.DeductCoin)
			assert.Positivef(t, c.DiscountRatio, "%s's discount ratio should be positive", c.DeductCoin)
			assert.LessOrEqualf(t, c.DiscountRatio, 1.0, "%s's discount ratio should be at most 1", c.DeductCoin)
		}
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
	testFuturesRequest(t, "every currency", &futuresRoute{method: http.MethodGet, path: "private/account/config/contractFeeDiscountConfig", data: `[]`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesSpotDiscountConfigs(ctx)
		return err
	})
	testReplyNames(t, `{"ineffectiveDiscountConfig":[{"level":1}],"operator":"2"}`, FuturesDiscountConfigResponse{
		IneffectiveDiscountConfig: FuturesDiscountTiers{{Level: 1}}, Operator: "2",
	})
	// MEXC's example omits the contracts a configuration excludes, which its field table lists
	t.Run("contracts excluded from the discount", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method:   http.MethodGet,
			path:     "private/account/config/contractFeeDiscountConfig",
			data:     `[{"id":1,"currency":"MX","state":"ENABLED","discountConfig":"","createTime":1699775818000,"updateTime":1732982217000,"enabled":true,"blackContractIdSet":[42,73]}]`,
			envelope: `"success":true,"code":200,"message":"success"`,
		}), liveUnavailable)
		result, err := ex.GetFuturesSpotDiscountConfigs(t.Context())
		require.NoError(t, err, "GetFuturesSpotDiscountConfigs must not error")
		exp := []*FuturesDiscountConfigResponse{{
			ID:                 1,
			Currency:           currency.MX,
			State:              "ENABLED",
			CreateTime:         types.Time(time.UnixMilli(1699775818000)),
			UpdateTime:         types.Time(time.UnixMilli(1732982217000)),
			Enabled:            true,
			BlackContractIDSet: []uint64{42, 73},
		}}
		assert.Equal(t, exp, result, "the contracts the configuration excludes should be decoded")
	})

	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/config/contractFeeDiscountConfig",
		data: `[{"id":1,"currency":"MX","state":"ENABLED","discountConfig":"[{\"day\":1,\"discount\":0.5,\"level\":1,` +
			`\"volMax\":2147483647,\"volMin\":500}]","ineffectiveDiscountConfig":"","operator":"","createTime":1699775818000,` +
			`"updateTime":1732982217000,"enabled":true}]`,
		envelope: `"success":true,"code":200,"message":"success"`,
	}), liveReadOnly)
	result, err := ex.GetFuturesSpotDiscountConfigs(t.Context())
	require.NoError(t, err, "GetFuturesSpotDiscountConfigs must not error")
	if !mockTests {
		for _, c := range result {
			require.NotNil(t, c, "each configuration must be returned")
			assert.False(t, c.Currency.IsEmpty(), "each configuration should name its currency")
			assert.Positivef(t, c.ID, "%s's configuration should carry its ID", c.Currency)
			assert.Falsef(t, c.UpdateTime.Time().Before(c.CreateTime.Time()), "%s's configuration should not be updated before it was made", c.Currency)
			for _, tier := range slices.Concat(c.DiscountConfig, c.IneffectiveDiscountConfig) {
				assert.LessOrEqualf(t, tier.VolumeMin, tier.VolumeMax, "%s's band %d should not start above its end", c.Currency, tier.Level)
				assert.Positivef(t, tier.Discount, "%s's band %d should carry a discount", c.Currency, tier.Level)
				assert.LessOrEqualf(t, tier.Discount, 1.0, "%s's band %d should discount at most the whole fee", c.Currency, tier.Level)
			}
		}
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
			for _, tiers := range []FuturesDiscountTiers{nil, {{Level: 1, Discount: 0.8}}} {
				require.NoErrorf(t, json.Unmarshal([]byte(input), &tiers), "Unmarshal must not error for %s", input)
				assert.Equalf(t, exp, tiers, "%s should decode exactly, in place of any bands held", input)
			}
		})
	}
	var tiers FuturesDiscountTiers
	assert.Error(t, json.Unmarshal([]byte(`"{"`), &tiers), "malformed bands within a string should be refused")
}

func TestGetFuturesFeeDeductionDetails(t *testing.T) {
	t.Parallel()
	testReplyNames(t, `{"symbol":"1"}`, FuturesFeeDeductionDetailResponse{Symbol: "1"})
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		sent := time.Now()
		result, err := ex.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair})
		require.NoError(t, err, "GetFuturesFeeDeductionDetails must not error")
		assert.LessOrEqual(t, len(result), 20, "no more deals should be returned than a default page holds")
		for i, deal := range result {
			require.NotNilf(t, deal, "deal %d must be returned", i)
			assert.NotEmptyf(t, deal.ID, "deal %d should carry its ID", i)
			assert.NotEmptyf(t, deal.OrderID, "deal %d should carry its order's ID", i)
			assert.Falsef(t, deal.FeeCurrency.IsEmpty(), "deal %d should carry its fee currency", i)
			assert.Containsf(t, []float64{0, 1, 2}, deal.DeductType.Float64(), "deal %d should carry a documented deduction type", i)
			assert.WithinRangef(t, deal.Timestamp.Time(), sent.Add(-7*24*time.Hour-time.Minute), time.Now().Add(time.Minute), "deal %d should be made within the default week", i)
		}
	})
	start := time.UnixMilli(1761800000000)
	_, err := e.GetFuturesFeeDeductionDetails(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesFeeDeductionDetails must refuse a nil request")
	_, err = e.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetFuturesFeeDeductionDetails must refuse a request without a symbol")
	_, err = e.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair, DealIDs: make([]string, futuresFeeDeductionDealsLimit+1)})
	require.ErrorIs(t, err, errTooManyOrders, "GetFuturesFeeDeductionDetails must refuse more than 20 deals")
	testPageSizeRefused(t, 100, func(ctx context.Context, ex *Exchange, size uint64) error {
		_, err := ex.GetFuturesFeeDeductionDetails(ctx, &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair, PageSize: size})
		return err
	})
	testFuturesWindowRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetFuturesFeeDeductionDetails(ctx, &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair, StartTime: start, EndTime: end})
		return err
	})

	t.Run("a page number above 2^63 sent exactly", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/fee_details",
			query:  "page_num=18446744073709551615&symbol=BTC_USDT",
			data:   "[]",
		}), liveUnavailable)
		result, err := ex.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair, PageNumber: math.MaxUint64})
		require.NoError(t, err, "GetFuturesFeeDeductionDetails must send the page number's exact decimal")
		assert.Equal(t, []*FuturesFeeDeductionDetailResponse{}, result, "GetFuturesFeeDeductionDetails should decode a page past the last")
	})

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

	testFuturesRequest(t, "a full page", &futuresRoute{method: http.MethodGet, path: "private/order/fee_details", query: "page_num=1&page_size=100&symbol=BTC_USDT", data: "[]"}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesFeeDeductionDetails(ctx, &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair, PageSize: futuresDefaultPageSizeLimit})
		return err
	})
	testFuturesRequest(t, "one deal", &futuresRoute{method: http.MethodGet, path: "private/order/fee_details", query: "ids=54236193&page_num=1&symbol=BTC_USDT", data: "[]"}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesFeeDeductionDetails(ctx, &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair, DealIDs: []string{"54236193"}})
		return err
	})
	t.Run("20 deals sent, 21 refused", func(t *testing.T) {
		t.Parallel()
		deals := make([]string, 21)
		for i := range deals {
			deals[i] = strconv.Itoa(54236193 + i)
		}
		handler, requests := countRequests(futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "private/order/fee_details",
			query:  "ids=" + strings.Join(deals[:20], "%2C") + "&page_num=1&symbol=BTC_USDT",
			data:   "[]",
		}))
		ex := testExchangeFor(t, handler, liveUnavailable)
		result, err := ex.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair, DealIDs: deals[:20]})
		require.NoError(t, err, "GetFuturesFeeDeductionDetails must send the 20 deals MEXC takes in one request")
		assert.Equal(t, []*FuturesFeeDeductionDetailResponse{}, result, "GetFuturesFeeDeductionDetails should decode a reply of no deals")
		_, err = ex.GetFuturesFeeDeductionDetails(t.Context(), &FuturesFeeDeductionDetailsRequest{Symbol: futuresTradablePair, DealIDs: deals})
		require.ErrorIs(t, err, errTooManyOrders, "GetFuturesFeeDeductionDetails must refuse a 21st deal before sending")
		assert.EqualValues(t, 1, requests.Load(), "the 20 should go in one request, and the 21 in none")
	})
}

func TestGetFuturesDiscountType(t *testing.T) {
	t.Parallel()
	testFuturesRequest(t, "no parameters", &futuresRoute{method: http.MethodGet, path: "private/account/discountType", data: `{}`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesDiscountType(ctx)
		return err
	})
	testReplyNames(t, `{"useFeeDeduct":true}`, FuturesDiscountTypeResponse{UseFeeDeduct: true})
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/discountType",
		data:   `{"useFeeDiscount":true,"useFeeDeduct":false}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesDiscountType(t.Context())
	require.NoError(t, err, "GetFuturesDiscountType must not error")
	if !mockTests {
		// Either flag may be set, so there is no value to check beyond the reply
		require.NotNil(t, result, "the discount usage must be returned")
		return
	}
	assert.Equal(t, &FuturesDiscountTypeResponse{UseFeeDiscount: true}, result, "GetFuturesDiscountType should decode both flags")
}

func TestGetFuturesFeeStatistics(t *testing.T) {
	t.Parallel()
	testFuturesRequest(t, "no parameters", &futuresRoute{method: http.MethodGet, path: "private/account/asset_book/order_deal_fee/total", data: `{}`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesFeeStatistics(ctx)
		return err
	})
	ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
		method: http.MethodGet,
		path:   "private/account/asset_book/order_deal_fee/total",
		data:   `{"totalFee":1.2345,"saveFee":0.1}`,
	}), liveReadOnly)
	result, err := ex.GetFuturesFeeStatistics(t.Context())
	require.NoError(t, err, "GetFuturesFeeStatistics must not error")
	if !mockTests {
		require.NotNil(t, result, "the fee statistics must be returned")
		assert.GreaterOrEqual(t, result.TotalFee, 0.0, "the fees paid should not be negative")
		assert.GreaterOrEqual(t, result.SaveFee, 0.0, "the fees saved should not be negative")
		return
	}
	assert.Equal(t, &FuturesFeeStatisticsResponse{TotalFee: 1.2345, SaveFee: 0.1}, result, "GetFuturesFeeStatistics should decode every field")
}

func TestFuturesPositionsParams(t *testing.T) {
	t.Parallel()
	_, err := futuresPositionsParams(nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "futuresPositionsParams must refuse a nil request")
	_, err = futuresPositionsParams(&FuturesPositionsRequest{PositionType: 3})
	require.ErrorIs(t, err, errInvalidPositionType, "futuresPositionsParams must refuse an unknown position type")
	_, err = futuresPositionsParams(&FuturesPositionsRequest{PageSize: futuresDefaultPageSizeLimit + 1})
	require.ErrorIs(t, err, errInvalidLimit, "futuresPositionsParams must refuse a page size over 100")
	_, err = futuresPositionsParams(&FuturesPositionsRequest{PageSize: math.MaxUint64})
	require.ErrorIs(t, err, errInvalidLimit, "futuresPositionsParams must refuse a page size above 2^63")
	for name, tc := range map[string]struct {
		req *FuturesPositionsRequest
		err error
	}{
		"a start before 1970": {&FuturesPositionsRequest{StartTime: time.UnixMilli(-1)}, common.ErrTimeBeforeUnixEpoch},
		"an end before 1970":  {&FuturesPositionsRequest{EndTime: time.UnixMilli(-1)}, common.ErrTimeBeforeUnixEpoch},
		"a start too late":    {&FuturesPositionsRequest{StartTime: lateTime}, common.ErrTimeTooLate},
		"an end too late":     {&FuturesPositionsRequest{EndTime: lateTime}, common.ErrTimeTooLate},
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := futuresPositionsParams(tc.req)
			assert.ErrorIsf(t, err, tc.err, "futuresPositionsParams should refuse %s", name)
		})
	}

	for name, tc := range map[string]struct {
		req   *FuturesPositionsRequest
		query string
	}{
		"a full page":                           {&FuturesPositionsRequest{PageSize: futuresDefaultPageSizeLimit}, "page_num=1&page_size=100"},
		"a page number above 2^63 sent exactly": {&FuturesPositionsRequest{PageNumber: math.MaxUint64}, "page_num=18446744073709551615"},
		"a position ID alone":                   {&FuturesPositionsRequest{PositionID: "1027177055"}, "page_num=1&position_id=1027177055"},
		"a position type alone":                 {&FuturesPositionsRequest{PositionType: FuturesPositionTypeShort}, "page_num=1&position_type=2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			params, err := futuresPositionsParams(tc.req)
			require.NoError(t, err, "futuresPositionsParams must not error")
			assert.Equal(t, tc.query, params.Encode(), "only what the request sets should be sent, beside the page")
		})
	}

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
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesHistoricalPositions must refuse a nil request")
	testFuturesWindowRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetFuturesHistoricalPositions(ctx, &FuturesPositionsRequest{StartTime: start, EndTime: end})
		return err
	})
	testFuturesFilters(t, (*Exchange).GetFuturesHistoricalPositions,
		&FuturesPositionsRequest{Symbol: futuresTradablePair, PositionType: FuturesPositionTypeShort, StartTime: requestFieldsStart, EndTime: requestFieldsEnd, PageNumber: 3, PageSize: 10},
		"private/position/list/history_positions", "end_time=1793577600456&page_num=3&page_size=10&position_type=2&start_time=1793491200123&symbol=BTC_USDT")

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
		assert.LessOrEqual(t, len(result), 20, "no more positions should be returned than a default page holds")
		for _, p := range result {
			assertLiveFuturesPosition(t, p)
			assert.Containsf(t, []uint8{FuturesPositionStateHolding, FuturesPositionStateSystemHeld, FuturesPositionStateClosed}, p.State,
				"position %s should be in a documented state", p.PositionID)
		}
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

// assertLiveFuturesPosition checks a live BTC_USDT position's documented enums, leverage and times
func assertLiveFuturesPosition(t *testing.T, p *FuturesPositionResponse) {
	t.Helper()
	require.NotNil(t, p, "each position must be returned")
	assert.Equalf(t, futuresTradablePair.String(), p.Symbol, "position %s should be of the contract asked for", p.PositionID)
	assert.Containsf(t, []uint8{FuturesPositionTypeLong, FuturesPositionTypeShort}, p.PositionType, "position %s should be long or short", p.PositionID)
	assert.Containsf(t, []uint8{FuturesOpenTypeIsolated, FuturesOpenTypeCross}, p.OpenType, "position %s should be isolated or cross", p.PositionID)
	assert.Positivef(t, p.Leverage, "position %s should carry its leverage", p.PositionID)
	assert.GreaterOrEqualf(t, p.HoldVolume, 0.0, "position %s should hold no negative volume", p.PositionID)
	assert.GreaterOrEqualf(t, p.CloseVolume, 0.0, "position %s should have closed no negative volume", p.PositionID)
	assert.Falsef(t, p.CreateTime.Time().After(time.Now()), "position %s should not be opened in the future", p.PositionID)
	assert.Falsef(t, p.UpdateTime.Time().Before(p.CreateTime.Time()), "position %s should not be updated before it was opened", p.PositionID)
}

func TestGetFuturesOpenPositions(t *testing.T) {
	t.Parallel()
	testReplyNames(t, `[{"positionDrop":true},{"state":2,"frozenVol":3,"holdAvgPrice":4,"closeAvgPrice":5,"adlLevel":6,"holdFee":7,"autoAddIm":true,"newOpenAvgPrice":8,`+
		`"newCloseAvgPrice":9,"lowSaveTotalFee":"10","deductFeeList":[{"currency":"USDT","deductFee":11,"convertSettleFee":12}],"feeRates":{"min":13}}]`, []FuturesPositionResponse{{PositionDrop: true}, {
		State: FuturesPositionStateSystemHeld, FrozenVolume: 3, HoldAveragePrice: 4, CloseAveragePrice: 5, AutoDeleverageLevel: 6, HoldFee: 7, AutoAddInitialMargin: true,
		NewOpenAveragePrice: 8, NewCloseAveragePrice: 9, LowSaveTotalFee: 10, DeductFeeList: []FuturesDeductFee{{Currency: currency.USDT, DeductFee: 11, ConvertSettleFee: 12}},
		FeeRates: &FuturesFeeRange{Min: 13},
	}})
	testFuturesRequest(t, "a position of a contract", &futuresRoute{method: http.MethodGet, path: "private/position/open_positions", query: "positionId=1109973831&symbol=BTC_USDT", data: "[]"}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesOpenPositions(ctx, futuresTradablePair, "1109973831")
		return err
	})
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
		for _, p := range result {
			assertLiveFuturesPosition(t, p)
			assert.Containsf(t, []uint8{FuturesPositionStateHolding, FuturesPositionStateSystemHeld}, p.State, "position %s should be held", p.PositionID)
			assert.Positivef(t, p.HoldVolume, "position %s should hold contracts", p.PositionID)
			assert.Positivef(t, p.HoldAveragePrice, "position %s should be held at a price", p.PositionID)
		}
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

func TestFuturesPositionResponseOpeningPrice(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 109777.463, (&FuturesPositionResponse{OpenAveragePrice: 109777.5, OpenAveragePriceExact: 109777.463}).openingPrice(), "the opening price in full precision should be preferred")
	assert.Equal(t, 109777.5, (&FuturesPositionResponse{OpenAveragePrice: 109777.5}).openingPrice(), "the rounded opening price should be returned without one in full precision")
}

func TestFuturesPositionResponseUnrealisedPNL(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		position *FuturesPositionResponse
		exp      float64
	}{
		"a REST reply's profit":     {&FuturesPositionResponse{UnrealisedPNL: 1.5, PushedUnrealisedPNL: 2}, 1.5},
		"a REST reply's loss":       {&FuturesPositionResponse{UnrealisedPNL: -1.5, PushedUnrealisedPNL: 2}, -1.5},
		"a push without a REST one": {&FuturesPositionResponse{PushedUnrealisedPNL: 2}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.position.unrealisedPNL(), "a REST reply's unrealised PNL should be preferred to a push's")
		})
	}
}

func TestGetFuturesFundingFees(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesFundingFees(t.Context(), &FuturesPositionsRequest{PositionType: 9})
	require.ErrorIs(t, err, errInvalidPositionType, "GetFuturesFundingFees must refuse an unknown position type")
	testFuturesWindowRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetFuturesFundingFees(ctx, &FuturesPositionsRequest{StartTime: start, EndTime: end})
		return err
	})
	testFuturesFilters(t, (*Exchange).GetFuturesFundingFees,
		&FuturesPositionsRequest{Symbol: futuresTradablePair, PositionID: "7", PositionType: FuturesPositionTypeShort, StartTime: requestFieldsStart, EndTime: requestFieldsEnd, PageNumber: 3, PageSize: 10},
		"private/position/funding_records", "end_time=1793577600456&page_num=3&page_size=10&position_id=7&position_type=2&start_time=1793491200123&symbol=BTC_USDT")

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
		assert.LessOrEqual(t, len(result), 20, "no more fees should be returned than a default page holds")
		for i, f := range result {
			require.NotNilf(t, f, "fee %d must be returned", i)
			assert.Equalf(t, futuresTradablePair.String(), f.Symbol, "fee %d should be of the contract asked for", i)
			assert.EqualValuesf(t, FuturesPositionTypeLong, f.PositionType, "fee %d should be of the position side asked for", i)
			assert.Containsf(t, []uint8{0, 1}, f.FundingType, "fee %d should be a funding fee or a special dividend", i)
			assert.GreaterOrEqualf(t, f.PositionValue, 0.0, "fee %d should be charged on no negative position value", i)
			assert.Falsef(t, f.SettleTime.Time().After(time.Now()), "fee %d should be settled already", i)
		}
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
	testReplyNames(t, `{"limitBySys":true}`, FuturesRiskLimitResponse{LimitBySystem: true})
	testFuturesRequest(t, "every contract", &futuresRoute{method: http.MethodGet, path: "private/account/risk_limit", data: `{}`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesRiskLimits(ctx, currency.EMPTYPAIR)
		return err
	})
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
		for symbol, tiers := range result {
			assert.Equal(t, futuresTradablePair.String(), symbol, "only the contract asked for should be returned")
			for i, l := range tiers {
				require.NotNilf(t, l, "%s's risk limit %d must be returned", symbol, i)
				assert.Equalf(t, symbol, l.Symbol, "%s's risk limit %d should name its contract", symbol, i)
				assert.Containsf(t, []uint8{FuturesPositionTypeLong, FuturesPositionTypeShort}, l.PositionType, "%s's risk limit %d should be long or short", symbol, i)
				assert.Containsf(t, []uint8{FuturesOpenTypeIsolated, FuturesOpenTypeCross}, l.OpenType, "%s's risk limit %d should be isolated or cross", symbol, i)
				assert.LessOrEqualf(t, l.MaintenanceMarginRate, l.InitialMarginRate, "%s's risk limit %d should keep its maintenance margin within its initial", symbol, i)
				assert.LessOrEqualf(t, l.Leverage, l.MaxLeverage, "%s's risk limit %d should set a leverage within its most", symbol, i)
			}
		}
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
	testReplyNames(t, `[{"joinDiscount":true,"inviterKyc":"1","feeType":2,"tieredEffectiveDay":3,"minLeverage":4},{"enjoyDiscount":true},{"joinDeduct":true},`+
		`{"enjoyDeduct":true},{"agentFee":true},{"tieredAppointContract":true},{"tieredExcludeContractId":true},{"tieredExcludeZeroFee":true},`+
		`{"isMaxLeverage":true}]`, []FuturesFeeDetailsResponse{
		{JoinDiscount: true, InviterKYC: "1", FeeType: 2, TieredEffectiveDay: 3, MinLeverage: 4},
		{EnjoyDiscount: true},
		{JoinDeduct: true},
		{EnjoyDeduct: true},
		{AgentFee: true},
		{TieredAppointContract: true},
		{TieredExcludeContractID: true},
		{TieredExcludeZeroFee: true},
		{IsMaxLeverage: true},
	})
	testFuturesRequest(t, "every contract", &futuresRoute{method: http.MethodGet, path: "private/account/tiered_fee_rate/v2", data: `{}`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesFeeDetails(ctx, currency.EMPTYPAIR)
		return err
	})
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			_, err := ex.GetFuturesFeeDetails(t.Context(), futuresTradablePair)
			return err
		})
	})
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
		exp := &FuturesFeeDetailsResponse{Symbol: "BTC_USDT", FeeRateMode: "LEVERAGE", LeverageFeeRates: futuresLeverageFeeBands, TieredFeeRates: []FuturesTieredFeeRate{}}
		assert.Equal(t, exp, result, "GetFuturesFeeDetails should keep every band of the leverage fee schedule beside its mode")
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
		require.NotNil(t, result, "the fee details must be returned")
		assert.Equal(t, futuresTradablePair.String(), result.Symbol, "the contract asked for should be returned")
		assert.Contains(t, []string{"NORMAL", "LEVERAGE", "TIERED"}, result.FeeRateMode, "the fee mode should be a documented one")
		assert.LessOrEqual(t, result.RealTakerFee, result.OriginalTakerFee, "the taker fee charged should not pass the original")
		assert.LessOrEqual(t, result.RealMakerFee, result.OriginalMakerFee, "the maker fee charged should not pass the original")
		assert.LessOrEqual(t, result.MinLeverage, result.MaxLeverage, "the least leverage should not pass the most")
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
	require.ErrorIs(t, e.ChangeFuturesPositionMargin(t.Context(), nil), common.ErrNilPointer, "ChangeFuturesPositionMargin must refuse a nil request")
	require.ErrorIs(t, e.ChangeFuturesPositionMargin(t.Context(), &FuturesChangeMarginRequest{Amount: 1, Type: FuturesMarginAdd}), errPositionIDRequired, "ChangeFuturesPositionMargin must refuse a request without a position ID")
	require.ErrorIs(t, e.ChangeFuturesPositionMargin(t.Context(), &FuturesChangeMarginRequest{PositionID: 1, Type: FuturesMarginAdd}), limits.ErrAmountBelowMin, "ChangeFuturesPositionMargin must refuse a request without an amount")
	t.Run("negative amount", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, newUnsentTestExchange(t).ChangeFuturesPositionMargin(t.Context(), &FuturesChangeMarginRequest{PositionID: 1, Amount: -1, Type: FuturesMarginAdd}), limits.ErrAmountBelowMin, "ChangeFuturesPositionMargin should refuse a negative amount")
	})
	require.ErrorIs(t, e.ChangeFuturesPositionMargin(t.Context(), &FuturesChangeMarginRequest{PositionID: 1, Amount: 1, Type: "add"}), errInvalidMarginChangeType, "ChangeFuturesPositionMargin must refuse a change type other than ADD or SUB")

	testFuturesRequest(t, "a reduction", &futuresRoute{
		method: http.MethodPost, path: "private/position/change_margin", body: `{"positionId":1109973831,"amount":1.5,"type":"SUB"}`,
	}, func(ctx context.Context, ex *Exchange) error {
		return ex.ChangeFuturesPositionMargin(ctx, &FuturesChangeMarginRequest{PositionID: 1109973831, Amount: 1.5, Type: FuturesMarginSubtract})
	})
}

func TestSetFuturesAutoAddMargin(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.SetFuturesAutoAddMargin(t.Context(), 1109973831, true)
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfExamplePositionHeld(t, ex)
		// The account holds no position of the example's ID, checked above, so there is no setting to change
		require.NoError(t, answeredOnMerits(ex.SetFuturesAutoAddMargin(t.Context(), futuresExamplePositionID, true)), "SetFuturesAutoAddMargin must be answered on its merits")
	})
	testFuturesRequest(t, "a position ID of 1", &futuresRoute{
		method: http.MethodPost, path: "private/position/change_auto_add_im", body: `{"positionId":1,"isEnabled":true}`,
	}, func(ctx context.Context, ex *Exchange) error { return ex.SetFuturesAutoAddMargin(ctx, 1, true) })
	for _, enabled := range []bool{true, false} {
		t.Run(strconv.FormatBool(enabled), func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(futuresHandler(t, futuresRoute{
				method: http.MethodPost,
				path:   "private/position/change_auto_add_im",
				body:   `{"positionId":1109973831,"isEnabled":` + strconv.FormatBool(enabled) + `}`,
			}))
			// Refused locally, so checked in a live build too, which skips the request below
			require.ErrorIs(t, newPrivateTestExchange(t, handler).SetFuturesAutoAddMargin(t.Context(), 0, enabled), errPositionIDRequired, "SetFuturesAutoAddMargin must refuse a request without a position ID")
			assert.Zero(t, requests.Load(), "nothing should be sent without a position ID")
			ex := testExchangeFor(t, handler, liveUnavailable)
			require.NoError(t, ex.SetFuturesAutoAddMargin(t.Context(), 1109973831, enabled), "SetFuturesAutoAddMargin must not error")
			assert.EqualValues(t, 1, requests.Load(), "SetFuturesAutoAddMargin should send one request")
		})
	}
}

func TestGetFuturesLeverage(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesLeverage(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetFuturesLeverage must refuse an empty pair")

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
		require.NotEmpty(t, result, "the leverage of each position side must be returned")
		type sideKey struct{ positionType, openType uint8 }
		sides := make(common.Seen[sideKey], len(result))
		for _, side := range result {
			require.NotNil(t, side, "each position side must be returned")
			assertLiveFuturesLeverage(t, side)
			assert.Falsef(t, sides.CheckAndRecord(sideKey{side.PositionType, side.OpenType}), "position side %d should be returned once for margin type %d", side.PositionType, side.OpenType)
		}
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

// assertLiveFuturesLeverage checks a live position side's documented enums, leverage and margin rates
func assertLiveFuturesLeverage(t *testing.T, l *FuturesLeverageResponse) {
	t.Helper()
	assert.Contains(t, []uint8{FuturesPositionTypeLong, FuturesPositionTypeShort}, l.PositionType, "each position side should be long or short")
	assert.Containsf(t, []uint8{FuturesOpenTypeIsolated, FuturesOpenTypeCross}, l.OpenType, "position side %d should be isolated or cross", l.PositionType)
	assert.Positivef(t, l.Leverage, "position side %d should carry its leverage", l.PositionType)
	assert.LessOrEqualf(t, l.Leverage, l.MaxLeverageView, "position side %d's leverage should not pass its most", l.PositionType)
	assert.LessOrEqualf(t, l.MaintenanceMarginRate, l.InitialMarginRate, "position side %d should keep its maintenance margin within its initial", l.PositionType)
}

func TestGetFuturesSubAccountLeverage(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		skipWithoutSubAccount(t)
		result, err := ex.GetFuturesSubAccountLeverage(t.Context(), liveSubAccount, futuresTradablePair)
		require.NoError(t, err, "GetFuturesSubAccountLeverage must not error")
		var populated int
		for _, side := range result {
			// The method keeps a null side the venue sends, which names no leverage
			if side == nil {
				continue
			}
			populated++
			assert.Truef(t, sameContract(futuresTradablePair, side.Symbol), "position side %d should be of the contract asked for, not %q", side.PositionType, side.Symbol)
			assert.Truef(t, sameSubAccount(liveSubAccount, side.SubAccount), "position side %d should be of the sub-account asked for, not %q", side.PositionType, side.SubAccount)
			assertLiveFuturesLeverage(t, &side.FuturesLeverageResponse)
		}
		if populated == 0 {
			t.Skip("the sub-account holds no leverage for the contract to check")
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
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			_, err := newUnsentTestExchange(t).GetFuturesSubAccountLeverage(ctx, tc.subAccount, tc.symbol)
			assert.ErrorIs(t, err, tc.err, "GetFuturesSubAccountLeverage should return why the call was not sent")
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
		{name: "a first side naming another sub-account is refused", data: `[{"subAccount":"Mexc_Sub_02","symbol":"ETH_USDT","positionType":1,"leverage":2},{"subAccount":"Mexc_Sub_01","symbol":"ETH_USDT","positionType":2,"leverage":3}]`, err: errSubAccountReplyMismatch},
		{name: "a first side naming another contract is refused", data: `[{"subAccount":"Mexc_Sub_01","symbol":"BTC_USDT","positionType":1,"leverage":2},{"subAccount":"Mexc_Sub_01","symbol":"ETH_USDT","positionType":2,"leverage":3}]`, err: errSubAccountReplyMismatch},
		{name: "a second side naming another sub-account is refused", data: `[{"subAccount":"Mexc_Sub_01","symbol":"ETH_USDT","positionType":1,"leverage":2},{"subAccount":"Mexc_Sub_02","symbol":"ETH_USDT","positionType":2,"leverage":3}]`, err: errSubAccountReplyMismatch},
		{name: "a second side naming another contract is refused", data: `[{"subAccount":"Mexc_Sub_01","symbol":"ETH_USDT","positionType":1,"leverage":2},{"subAccount":"Mexc_Sub_01","symbol":"BTC_USDT","positionType":2,"leverage":3}]`, err: errSubAccountReplyMismatch},
		{name: "a reply naming another contract without a sub-account is refused", data: `[{"symbol":"BTC_USDT","positionType":1,"leverage":2}]`, err: errSubAccountReplyMismatch},
		{name: "a reply naming another sub-account without a contract is refused", data: `[{"subAccount":"Mexc_Sub_02","positionType":1,"leverage":2}]`, err: errSubAccountReplyMismatch},
		{name: "a null side is passed over and a later side naming another sub-account refused", data: `[null,{"subAccount":"Mexc_Sub_02","symbol":"ETH_USDT","positionType":1,"leverage":2}]`, err: errSubAccountReplyMismatch},
		{name: "a side naming another sub-account and contract is refused before a null one", data: `[{"subAccount":"Mexc_Sub_02","symbol":"BTC_USDT","positionType":1,"leverage":2},null]`, err: errSubAccountReplyMismatch},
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

	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v1/private/position/leverage/subaccount", r.URL.Path, "the leverage should be read from its path")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":false,"code":1001,"message":"Contract does not exist"}`))
		}, liveUnavailable)
		result, err := ex.GetFuturesSubAccountLeverage(t.Context(), "Mexc_Sub_01", ethUSDT)
		assert.ErrorIs(t, err, errFuturesRequestFailed, "the venue's refusal should be returned")
		assert.ErrorContains(t, err, "code 1001: Contract does not exist", "the refusal should carry the venue's code and message")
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
	testRequestNames(t, &FuturesChangeLeverageRequest{
		PositionID: 1, Leverage: 2, OpenType: 3, Symbol: "BTC_USDT", PositionType: 4, LeverageMode: 5, MarginSelected: new(true), LeverageSelected: new(false),
	}, `{"positionId":1,"leverage":2,"openType":3,"symbol":"BTC_USDT","positionType":4,"leverageMode":5,"marginSelected":true,"leverageSelected":false}`)
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.ChangeFuturesLeverage(t.Context(), &FuturesChangeLeverageRequest{PositionID: futuresExamplePositionID, Leverage: 20})
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		skipIfExamplePositionHeld(t, ex)
		// The account holds no position of the example's ID, checked above, so there is no leverage to change
		err := ex.ChangeFuturesLeverage(t.Context(), &FuturesChangeLeverageRequest{PositionID: futuresExamplePositionID, Leverage: 20})
		require.NoError(t, answeredOnMerits(err), "ChangeFuturesLeverage must be answered on its merits")
	})
	require.ErrorIs(t, e.ChangeFuturesLeverage(t.Context(), nil), common.ErrNilPointer, "ChangeFuturesLeverage must refuse a nil request")
	for name, tc := range map[string]struct {
		req *FuturesChangeLeverageRequest
		err error
	}{
		"a position change without a leverage":           {&FuturesChangeLeverageRequest{PositionID: 1}, errInvalidLeverage},
		"a position side change without a symbol":        {&FuturesChangeLeverageRequest{Leverage: 2, OpenType: FuturesOpenTypeIsolated, PositionType: FuturesPositionTypeLong}, currency.ErrSymbolStringEmpty},
		"a position side change without an open type":    {&FuturesChangeLeverageRequest{Leverage: 2, Symbol: "BTC_USDT", PositionType: FuturesPositionTypeLong}, errInvalidOpenType},
		"a position side change of open type 3":          {&FuturesChangeLeverageRequest{Leverage: 2, Symbol: "BTC_USDT", OpenType: 3, PositionType: FuturesPositionTypeLong}, errInvalidOpenType},
		"a position side change without a position type": {&FuturesChangeLeverageRequest{Leverage: 2, Symbol: "BTC_USDT", OpenType: FuturesOpenTypeCross}, errInvalidPositionType},
		"a position side change of position type 3":      {&FuturesChangeLeverageRequest{Leverage: 2, Symbol: "BTC_USDT", OpenType: FuturesOpenTypeCross, PositionType: 3}, errInvalidPositionType},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, newUnsentTestExchange(t).ChangeFuturesLeverage(t.Context(), tc.req), tc.err, "ChangeFuturesLeverage should refuse %s", name)
		})
	}

	for name, tc := range map[string]struct {
		req  *FuturesChangeLeverageRequest
		body string
	}{
		"a position side": {
			&FuturesChangeLeverageRequest{Leverage: 20, OpenType: FuturesOpenTypeCross, Symbol: "BTC_USDT", PositionType: FuturesPositionTypeShort},
			`{"leverage":20,"openType":2,"symbol":"BTC_USDT","positionType":2}`,
		},
		"an open position": {&FuturesChangeLeverageRequest{PositionID: 1109973831, Leverage: 5}, `{"positionId":1109973831,"leverage":5}`},
	} {
		testFuturesRequest(t, name, &futuresRoute{method: http.MethodPost, path: "private/position/change_leverage", body: tc.body}, func(ctx context.Context, ex *Exchange) error {
			return ex.ChangeFuturesLeverage(ctx, tc.req)
		})
	}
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
		assert.Truef(t, sameSubAccount(liveSubAccount, result.SubAccount), "the sub-account asked for should be returned, not %q", result.SubAccount)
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
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			_, err := newUnsentTestExchange(t).GetFuturesSubAccountPositionMode(ctx, tc.subAccount)
			assert.ErrorIs(t, err, tc.err, "GetFuturesSubAccountPositionMode should return why the call was not sent")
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

	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v1/private/position/position_mode/subaccount", r.URL.Path, "the position mode should be read from its path")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`))
		}, liveUnavailable)
		result, err := ex.GetFuturesSubAccountPositionMode(t.Context(), "Mexc_Sub_01")
		assert.ErrorIs(t, err, errFuturesRequestFailed, "the venue's refusal should be returned")
		assert.ErrorContains(t, err, "code 510: Requests are too frequent, please try again later", "the refusal should carry the venue's code and message")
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
	require.ErrorIs(t, e.ChangeFuturesPositionMode(t.Context(), 0), errInvalidPositionMode, "ChangeFuturesPositionMode must refuse an unknown position mode")

	for name, tc := range map[string]struct {
		mode uint8
		body string
	}{
		"to hedge":   {FuturesPositionModeHedge, `{"positionMode":1}`},
		"to one-way": {FuturesPositionModeOneWay, `{"positionMode":2}`},
	} {
		testFuturesRequest(t, name, &futuresRoute{method: http.MethodPost, path: "private/position/change_position_mode", body: tc.body}, func(ctx context.Context, ex *Exchange) error {
			return ex.ChangeFuturesPositionMode(ctx, tc.mode)
		})
	}
}

func TestChangeFuturesMultiAssetMode(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error {
			return ex.ChangeFuturesMultiAssetMode(t.Context(), true)
		})
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		// There is no read of this mode to restore it from, so this switches multi-asset margin off
		require.NoError(t, answeredOnMerits(ex.ChangeFuturesMultiAssetMode(t.Context(), false)), "ChangeFuturesMultiAssetMode must be answered on its merits")
	})
	for _, enabled := range []bool{true, false} {
		t.Run(strconv.FormatBool(enabled), func(t *testing.T) {
			t.Parallel()
			replay := futuresHandler(t, futuresRoute{method: http.MethodPost, path: "private/multiAssets/changeMultiAssetMode/" + strconv.FormatBool(enabled)})
			handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"), "ChangeFuturesMultiAssetMode should send a form request, as the venue documents")
				replay(w, r)
			})
			ex := testExchangeFor(t, handler, liveUnavailable)
			require.NoError(t, ex.ChangeFuturesMultiAssetMode(t.Context(), enabled), "ChangeFuturesMultiAssetMode must not error")
			assert.EqualValues(t, 1, requests.Load(), "ChangeFuturesMultiAssetMode should send one request")
		})
	}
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
			require.NotNil(t, group, "each group must be returned")
			assert.NotEmpty(t, group.GroupName, "every group should carry its name")
			assert.NotEmptyf(t, group.BlackList, "group %s should hold its members", group.GroupName)
			assert.Falsef(t, group.CreateTime.Time().After(time.Now()), "group %s should not be made in the future", group.GroupName)
		}
	})
	testFuturesRequest(t, "every group", &futuresRoute{method: http.MethodGet, path: "private/market_maker/self_trade/blacklist", data: `[]`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesSelfTradePreventionGroups(ctx, "")
		return err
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
		if err == nil && !assert.ObjectsAreEqual(&FuturesSelfTradePreventionGroupResponse{}, result) {
			assert.NotEmpty(t, result.GroupName, "the account's group should carry its name")
			assert.NotEmpty(t, result.BlackList, "the account's group should hold its members")
			assert.False(t, result.CreateTime.Time().After(time.Now()), "the account's group should not be made in the future")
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

	for name, data := range map[string]string{"the documented reply without data": "", "a reply with null data": "null"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/market_maker/self_trade/blacklist/search", data: data}), liveUnavailable)
			result, err := ex.GetFuturesSelfTradePreventionGroup(t.Context())
			require.NoError(t, err, "GetFuturesSelfTradePreventionGroup must not error for a reply without a group")
			assert.Equal(t, &FuturesSelfTradePreventionGroupResponse{}, result, "a reply without data should return an empty group")
		})
	}

	for name, tc := range map[string]struct {
		data string
		exp  *FuturesSelfTradePreventionGroupResponse
	}{
		"an empty group": {
			data: `{}`,
			exp:  &FuturesSelfTradePreventionGroupResponse{},
		},
		"a group without a name": {
			data: `{"blackList":["45359845","72009483"],"createTime":1768804555000}`,
			exp:  &FuturesSelfTradePreventionGroupResponse{BlackList: []FuturesID{"45359845", "72009483"}, CreateTime: types.Time(time.UnixMilli(1768804555000))},
		},
		"a group without members": {
			data: `{"groupName":"stpconfi001","createTime":1768804555000}`,
			exp:  &FuturesSelfTradePreventionGroupResponse{GroupName: "stpconfi001", CreateTime: types.Time(time.UnixMilli(1768804555000))},
		},
		"a group with an empty member list": {
			data: `{"groupName":"stpconfi001","blackList":[],"createTime":1768804555000}`,
			exp:  &FuturesSelfTradePreventionGroupResponse{GroupName: "stpconfi001", BlackList: []FuturesID{}, CreateTime: types.Time(time.UnixMilli(1768804555000))},
		},
		"a group with only an update time": {
			data: `{"updateTime":1768804556000}`,
			exp:  &FuturesSelfTradePreventionGroupResponse{UpdateTime: types.Time(time.UnixMilli(1768804556000))},
		},
		"a group without a creation time": {
			data: `{"groupName":"stpconfi001","blackList":[72009483,"45359845"],"updateTime":1768804556000}`,
			exp:  &FuturesSelfTradePreventionGroupResponse{GroupName: "stpconfi001", BlackList: []FuturesID{"72009483", "45359845"}, UpdateTime: types.Time(time.UnixMilli(1768804556000))},
		},
		"a group as the group list documents it": {
			data: `{"groupName":"stpconfi001","blackList":["45359845","72009483"],"createTime":1768804555000,"updateTime":1768804555000}`,
			exp: &FuturesSelfTradePreventionGroupResponse{
				GroupName:  "stpconfi001",
				BlackList:  []FuturesID{"45359845", "72009483"},
				CreateTime: types.Time(time.UnixMilli(1768804555000)),
				UpdateTime: types.Time(time.UnixMilli(1768804555000)),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/market_maker/self_trade/blacklist/search", data: tc.data}), liveUnavailable)
			result, err := ex.GetFuturesSelfTradePreventionGroup(t.Context())
			require.NoError(t, err, "GetFuturesSelfTradePreventionGroup must not error")
			assert.Equal(t, tc.exp, result, "GetFuturesSelfTradePreventionGroup should return the group as sent")
		})
	}

	t.Run("a member ID that doesn't parse is refused", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/market_maker/self_trade/blacklist/search", data: `{"groupName":"stpconfi001","blackList":[1.5]}`}), liveUnavailable)
		_, err := ex.GetFuturesSelfTradePreventionGroup(t.Context())
		assert.ErrorIs(t, err, errInvalidFuturesID, "a member ID that doesn't parse should be refused")
	})

	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method:   http.MethodGet,
			path:     "private/market_maker/self_trade/blacklist/search",
			envelope: `"success":false,"code":510,"message":"Requests are too frequent, please try again later"`,
		}), liveUnavailable)
		_, err := ex.GetFuturesSelfTradePreventionGroup(t.Context())
		assert.ErrorIs(t, err, errFuturesRequestFailed, "the venue's refusal should be returned")
		assert.ErrorContains(t, err, "code 510: Requests are too frequent, please try again later", "the refusal should carry the venue's code and message")
	})

	t.Run("an HTTP error status is returned", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "Forbidden", http.StatusForbidden)
		}, liveUnavailable)
		_, err := ex.GetFuturesSelfTradePreventionGroup(t.Context())
		assert.ErrorIs(t, err, request.ErrBadStatus, "an HTTP error status should be returned")
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "an authenticated request failure should still report as such")
	})

	for name, readErr := range map[string]error{
		"a failed read with no response as its error is returned": common.ErrNoResponse,
		"a failed read wrapping no response is returned":          fmt.Errorf("read refused: %w", common.ErrNoResponse),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "private/market_maker/self_trade/blacklist/search"}), liveUnavailable)
			request.WithRetryPolicy(func(*http.Response, error) (bool, error) { return false, readErr })(ex.Requester)
			_, err := ex.GetFuturesSelfTradePreventionGroup(t.Context())
			assert.ErrorIs(t, err, readErr, "a failed read should be returned rather than taken for a reply without data")
			assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "an authenticated request failure should still report as such")
		})
	}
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
		groups, err := ex.GetFuturesSelfTradePreventionGroups(t.Context(), name)
		require.NoError(t, err, "GetFuturesSelfTradePreventionGroups must not error")
		require.Len(t, groups, 1, "the created group must be found by its name")
		require.NotNil(t, groups[0], "the created group must be returned")
		assert.Equal(t, name, groups[0].GroupName, "the created group should carry its name")
		assert.ElementsMatch(t, []FuturesID{"45359845", "72009483"}, groups[0].BlackList, "the created group should hold its members")
	})
	_, err := e.CreateFuturesSelfTradePreventionGroup(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CreateFuturesSelfTradePreventionGroup must refuse a nil request")
	_, err = e.CreateFuturesSelfTradePreventionGroup(t.Context(), &FuturesSelfTradePreventionGroupRequest{Blacklist: []uint64{1, 2}})
	require.ErrorIs(t, err, errSelfTradePreventionGroupNameRequired, "CreateFuturesSelfTradePreventionGroup must refuse a group without a name")
	_, err = e.CreateFuturesSelfTradePreventionGroup(t.Context(), &FuturesSelfTradePreventionGroupRequest{ConfigName: "stp"})
	require.ErrorIs(t, err, errUIDRequired, "CreateFuturesSelfTradePreventionGroup must refuse a group without members")
	_, err = e.CreateFuturesSelfTradePreventionGroup(t.Context(), &FuturesSelfTradePreventionGroupRequest{ConfigName: "stp", Blacklist: []uint64{1}})
	require.ErrorIs(t, err, errSelfTradePreventionUIDsShort, "CreateFuturesSelfTradePreventionGroup must refuse a group of one member")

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
	require.ErrorIs(t, e.UpdateFuturesSelfTradePreventionGroup(t.Context(), &FuturesSelfTradePreventionGroupRequest{ConfigName: "stp"}), errUIDRequired, "UpdateFuturesSelfTradePreventionGroup must refuse a group without members")

	testFuturesRequest(t, "one member", &futuresRoute{
		method: http.MethodPost, path: "private/market_maker/self_trade/blacklist/update", body: `{"configName":"stpconfi001","blacklist":[45359845]}`,
	}, func(ctx context.Context, ex *Exchange) error {
		return ex.UpdateFuturesSelfTradePreventionGroup(ctx, &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: []uint64{45359845}})
	})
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
	require.ErrorIs(t, e.DeleteFuturesSelfTradePreventionGroup(t.Context(), ""), errSelfTradePreventionGroupNameRequired, "DeleteFuturesSelfTradePreventionGroup must refuse an empty group name")

	testFuturesRequest(t, "a named group", &futuresRoute{
		method: http.MethodPost, path: "private/market_maker/self_trade/blacklist/delete", body: `{"configName":"stpconfi001"}`,
	}, func(ctx context.Context, ex *Exchange) error {
		return ex.DeleteFuturesSelfTradePreventionGroup(ctx, "stpconfi001")
	})
}

func TestValidateSelfTradePreventionGroup(t *testing.T) {
	t.Parallel()
	one, two, three := []uint64{45359845}, []uint64{45359845, 72009483}, []uint64{45359845, 72009483, 81234567}
	for _, tc := range []struct {
		name     string
		req      *FuturesSelfTradePreventionGroupRequest
		creating bool
		err      error
		mention  string
	}{
		{name: "a nil new group", creating: true, err: common.ErrNilPointer},
		{name: "a nil update", err: common.ErrNilPointer},
		{name: "a new group without a name or members", req: &FuturesSelfTradePreventionGroupRequest{}, creating: true, err: errSelfTradePreventionGroupNameRequired},
		{name: "an update without a name or members", req: &FuturesSelfTradePreventionGroupRequest{}, err: errSelfTradePreventionGroupNameRequired},
		{name: "a new group without a name", req: &FuturesSelfTradePreventionGroupRequest{Blacklist: two}, creating: true, err: errSelfTradePreventionGroupNameRequired},
		{name: "a new group of one member without a name", req: &FuturesSelfTradePreventionGroupRequest{Blacklist: one}, creating: true, err: errSelfTradePreventionGroupNameRequired},
		{name: "an update without a name", req: &FuturesSelfTradePreventionGroupRequest{Blacklist: one}, err: errSelfTradePreventionGroupNameRequired},
		{name: "a new group without members", req: &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001"}, creating: true, err: errUIDRequired},
		{name: "a new group with an empty member list", req: &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: []uint64{}}, creating: true, err: errUIDRequired},
		{name: "an update to an empty member list", req: &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: []uint64{}}, err: errUIDRequired},
		{name: "a new group with a member list emptied in place", req: &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: two[:0]}, creating: true, err: errUIDRequired},
		{name: "an update to a member list emptied in place", req: &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: two[:0]}, err: errUIDRequired},
		{name: "a new group of one member", req: &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: one}, creating: true, err: errSelfTradePreventionUIDsShort, mention: "1 given"},
		{name: "a new group of one member taken from a longer list", req: &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: two[:1]}, creating: true, err: errSelfTradePreventionUIDsShort, mention: "1 given"},
		{name: "a new group of two members", req: &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: two}, creating: true},
		{name: "a new group of three members", req: &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: three}, creating: true},
		{name: "an update to one member", req: &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: one}},
		{name: "an update to two members", req: &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: two}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateSelfTradePreventionGroup(tc.req, tc.creating)
			assert.ErrorIs(t, err, tc.err, "validateSelfTradePreventionGroup should refuse only a nil request, a group without a name or members, or a new one of fewer than two")
			if tc.mention != "" {
				assert.ErrorContains(t, err, tc.mention, "the refusal should give the number of members sent")
			}
		})
	}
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
