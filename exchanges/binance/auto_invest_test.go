package binance

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// testPortfolio is the Auto-Invest portfolio used by the plan and one-time transaction tests
var testPortfolio = []PortfolioDetail{{TargetAsset: currency.BTC, Percentage: 60}, {TargetAsset: currency.ETH, Percentage: 40}}

func TestGetTargetAssetList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetTargetAssetList(t.Context(), currency.BTC, 10, 40)
	require.NoError(t, err, "GetTargetAssetList must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AutoInvestTargetAssetListResponse{
			TargetAssets: []currency.Code{
				currency.BTC,
			},
			AutoInvestAssetList: []AutoInvestTargetAsset{
				{
					TargetAsset: currency.BTC,
					ReturnOnInvestmentAndDimensionTypeList: []AutoInvestReturnOnInvestmentDimension{
						{
							SimulateReturnOnInvestment: 5.004,
							DimensionValue:             3,
							DimensionUnit:              "year",
						},
						{
							SimulateReturnOnInvestment: 0.14,
							DimensionValue:             7,
							DimensionUnit:              "day",
						},
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetTargetAssetList should decode every field")
		return
	}
	assert.NotNil(t, result, "GetTargetAssetList should return a result")
}

func TestGetTargetAssetReturnOnInvestmentData(t *testing.T) {
	t.Parallel()
	_, err := e.GetTargetAssetReturnOnInvestmentData(t.Context(), currency.EMPTYCODE, "THREE_YEAR")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetTargetAssetReturnOnInvestmentData must reject an empty target asset")
	_, err = e.GetTargetAssetReturnOnInvestmentData(t.Context(), currency.ETH, "")
	require.ErrorIs(t, err, errHistoricalReturnOnInvestmentTypeRequired, "GetTargetAssetReturnOnInvestmentData must reject an empty ROI type")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetTargetAssetReturnOnInvestmentData(t.Context(), currency.ETH, "THREE_YEAR")
	require.NoError(t, err, "GetTargetAssetReturnOnInvestmentData must not error")
	if mockTests && !e.HTTPRecording {
		exp := []AutoInvestTargetAssetReturnOnInvestmentResponse{
			{
				Date:                       types.Time(time.Unix(1648378800, 0)),
				SimulateReturnOnInvestment: 1.75,
			},
			{
				Date:                       types.Time(time.Unix(1648478800, 0)),
				SimulateReturnOnInvestment: 2.9,
			},
		}
		assert.Equal(t, exp, result, "GetTargetAssetReturnOnInvestmentData should decode every field")
		return
	}
	assert.NotNil(t, result, "GetTargetAssetReturnOnInvestmentData should return a result")
}

func TestGetAllSourceAssetAndTargetAsset(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAllSourceAssetAndTargetAsset(t.Context())
	require.NoError(t, err, "GetAllSourceAssetAndTargetAsset must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AutoInvestAllAssetsResponse{
			TargetAssets: []currency.Code{
				currency.BTC,
				currency.BNB,
			},
			SourceAssets: []currency.Code{
				currency.USDT,
				currency.USDC,
			},
		}
		assert.Equal(t, exp, result, "GetAllSourceAssetAndTargetAsset should decode every field")
		return
	}
	assert.NotEmpty(t, result.SourceAssets, "GetAllSourceAssetAndTargetAsset should return source assets")
}

func TestGetSourceAssetList(t *testing.T) {
	t.Parallel()
	_, err := e.GetSourceAssetList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSourceAssetList must reject a nil request")
	_, err = e.GetSourceAssetList(t.Context(), &AutoInvestSourceAssetListRequest{TargetAsset: currency.BTC})
	require.ErrorIs(t, err, errUsageTypeRequired, "GetSourceAssetList must reject an empty usage type")

	t.Run("lists the source assets", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetSourceAssetList(t.Context(), &AutoInvestSourceAssetListRequest{
			TargetAsset:          currency.BTC,
			UsageType:            "RECURRING",
			FlexibleAllowedToUse: true,
			SourceType:           "MAIN_SITE",
		})
		require.NoError(t, err, "GetSourceAssetList must not error")
		if mockTests && !e.HTTPRecording {
			exp := &AutoInvestSourceAssetListResponse{
				FeeRate: 0.002,
				TaxRate: 0.001,
				SourceAssets: []AutoInvestSourceAsset{
					{
						SourceAsset:        currency.USDT,
						AssetMinimumAmount: 0.1,
						AssetMaximumAmount: 1000000,
						Scale:              2,
						FlexibleAmount:     1111,
					},
				},
			}
			assert.Equal(t, exp, result, "GetSourceAssetList should decode every field")
			return
		}
		assert.NotNil(t, result, "GetSourceAssetList should return a result")
	})
}

func TestInvestmentPlanCreation(t *testing.T) {
	t.Parallel()
	_, err := e.InvestmentPlanCreation(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "InvestmentPlanCreation must reject a nil request")
	schedule := InvestmentPlanSchedule{
		SubscriptionAmount:          4,
		SubscriptionCycle:           "MONTHLY",
		SubscriptionStartDayOfMonth: 1,
		SubscriptionStartHourOfDay:  8,
		SourceAsset:                 currency.USDT,
		FlexibleAllowedToUse:        true,
		Details:                     testPortfolio,
	}
	_, err = e.InvestmentPlanCreation(t.Context(), &InvestmentPlanCreationRequest{PlanType: "PORTFOLIO", InvestmentPlanSchedule: schedule})
	require.ErrorIs(t, err, errSourceTypeRequired, "InvestmentPlanCreation must reject an empty source type")
	_, err = e.InvestmentPlanCreation(t.Context(), &InvestmentPlanCreationRequest{SourceType: "MAIN_SITE", InvestmentPlanSchedule: schedule})
	require.ErrorIs(t, err, errPlanTypeRequired, "InvestmentPlanCreation must reject an empty plan type")
	invalid := schedule
	invalid.SubscriptionAmount = 0
	_, err = e.InvestmentPlanCreation(t.Context(), &InvestmentPlanCreationRequest{SourceType: "MAIN_SITE", PlanType: "PORTFOLIO", InvestmentPlanSchedule: invalid})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "InvestmentPlanCreation must reject a zero subscription amount")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.InvestmentPlanCreation(t.Context(), &InvestmentPlanCreationRequest{
		SourceType:             "MAIN_SITE",
		RequestID:              "MAIN_SITE12345",
		PlanType:               "PORTFOLIO",
		InvestmentPlanSchedule: schedule,
	})
	require.NoError(t, err, "InvestmentPlanCreation must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AutoInvestPlanResponse{
			PlanID:                12345,
			NextExecutionDateTime: types.Time(time.Unix(1746057600, 0)),
		}
		assert.Equal(t, exp, result, "InvestmentPlanCreation should decode every field")
		return
	}
	assert.NotZero(t, result.PlanID, "InvestmentPlanCreation should return a plan ID")
}

func TestInvestmentPlanAdjustment(t *testing.T) { //nolint:tparallel // The cases run in order before the adjustment, which calls the same method
	t.Parallel()
	_, err := e.InvestmentPlanAdjustment(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "InvestmentPlanAdjustment must reject a nil request")
	schedule := InvestmentPlanSchedule{
		SubscriptionAmount:       4,
		SubscriptionCycle:        "WEEKLY",
		SubscriptionStartWeekday: "MON",
		SourceAsset:              currency.USDT,
		Details:                  testPortfolio,
	}
	_, err = e.InvestmentPlanAdjustment(t.Context(), &InvestmentPlanAdjustmentRequest{InvestmentPlanSchedule: schedule})
	require.ErrorIs(t, err, errPlanIDRequired, "InvestmentPlanAdjustment must reject an empty plan ID")
	// The adjustment after the cases calls the same method, so they run in order before it
	for _, tc := range []struct {
		name   string
		modify func(*InvestmentPlanSchedule)
		err    error
	}{
		{"subscription amount", func(s *InvestmentPlanSchedule) { s.SubscriptionAmount = 0 }, limits.ErrAmountBelowMin},
		{"subscription cycle", func(s *InvestmentPlanSchedule) { s.SubscriptionCycle = "" }, errInvalidSubscriptionCycle},
		{"source asset", func(s *InvestmentPlanSchedule) { s.SourceAsset = currency.EMPTYCODE }, currency.ErrCurrencyCodeEmpty},
		{"details", func(s *InvestmentPlanSchedule) { s.Details = nil }, errPortfolioDetailRequired},
		{"detail target asset", func(s *InvestmentPlanSchedule) { s.Details = []PortfolioDetail{{Percentage: 100}} }, currency.ErrCurrencyCodeEmpty},
		{"detail percentage", func(s *InvestmentPlanSchedule) { s.Details = []PortfolioDetail{{TargetAsset: currency.BTC}} }, errInvalidPercentageAmount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := schedule
			tc.modify(&invalid)
			_, err = e.InvestmentPlanAdjustment(t.Context(), &InvestmentPlanAdjustmentRequest{PlanID: 1234232, InvestmentPlanSchedule: invalid})
			require.ErrorIsf(t, err, tc.err, "InvestmentPlanAdjustment must reject an invalid %s", tc.name)
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.InvestmentPlanAdjustment(t.Context(), &InvestmentPlanAdjustmentRequest{PlanID: 1234232, InvestmentPlanSchedule: schedule})
	require.NoError(t, err, "InvestmentPlanAdjustment must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AutoInvestPlanResponse{
			PlanID:                1234232,
			NextExecutionDateTime: types.Time(time.Unix(1744588800, 0)),
		}
		assert.Equal(t, exp, result, "InvestmentPlanAdjustment should decode every field")
		return
	}
	assert.NotZero(t, result.PlanID, "InvestmentPlanAdjustment should return the plan ID")
}

func TestSetInvestmentPlanParams(t *testing.T) {
	t.Parallel()
	monthly := InvestmentPlanSchedule{
		SubscriptionAmount:          4,
		SubscriptionCycle:           SubscriptionCycleMonthly,
		SubscriptionStartDayOfMonth: 1,
		SubscriptionStartHourOfDay:  8,
		SourceAsset:                 currency.USDT,
		FlexibleAllowedToUse:        true,
		Details:                     testPortfolio,
	}
	for _, tc := range []struct {
		name   string
		modify func(*InvestmentPlanSchedule)
		err    error
	}{
		{"zero subscription amount", func(s *InvestmentPlanSchedule) { s.SubscriptionAmount = 0 }, limits.ErrAmountBelowMin},
		{"negative subscription amount", func(s *InvestmentPlanSchedule) { s.SubscriptionAmount = -4 }, limits.ErrAmountBelowMin},
		{"empty subscription cycle", func(s *InvestmentPlanSchedule) { s.SubscriptionCycle = "" }, errInvalidSubscriptionCycle},
		{"empty source asset", func(s *InvestmentPlanSchedule) { s.SourceAsset = currency.EMPTYCODE }, currency.ErrCurrencyCodeEmpty},
		{"empty non-nil portfolio", func(s *InvestmentPlanSchedule) { s.Details = []PortfolioDetail{} }, errPortfolioDetailRequired},
		{"no portfolio details", func(s *InvestmentPlanSchedule) { s.Details = nil }, errPortfolioDetailRequired},
		{"portfolio detail without a target asset", func(s *InvestmentPlanSchedule) { s.Details = []PortfolioDetail{{Percentage: 100}} }, currency.ErrCurrencyCodeEmpty},
		{"portfolio detail without a percentage", func(s *InvestmentPlanSchedule) { s.Details = []PortfolioDetail{{TargetAsset: currency.BTC}} }, errInvalidPercentageAmount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			invalid := monthly
			tc.modify(&invalid)
			require.ErrorIs(t, setInvestmentPlanParams(url.Values{}, &invalid), tc.err, "setInvestmentPlanParams must return the expected error")
		})
	}
	for _, tc := range []struct {
		name     string
		schedule InvestmentPlanSchedule
		params   url.Values
		exp      url.Values
	}{
		{
			name:     "monthly plan creation",
			schedule: monthly,
			params:   url.Values{"sourceType": {"MAIN_SITE"}, "requestId": {"MAIN_SITE12345"}, "planType": {"PORTFOLIO"}},
			exp: url.Values{
				"sourceType": {"MAIN_SITE"}, "requestId": {"MAIN_SITE12345"}, "planType": {"PORTFOLIO"},
				"subscriptionAmount": {"4"}, "subscriptionCycle": {"MONTHLY"}, "subscriptionStartDay": {"1"}, "subscriptionStartTime": {"8"},
				"sourceAsset": {"USDT"}, "flexibleAllowedToUse": {"true"},
				"details[0].targetAsset": {"BTC"}, "details[0].percentage": {"60"}, "details[1].targetAsset": {"ETH"}, "details[1].percentage": {"40"},
			},
		},
		{
			name:     "weekly plan adjustment starting at midnight",
			schedule: InvestmentPlanSchedule{SubscriptionAmount: 4, SubscriptionCycle: SubscriptionCycleWeekly, SubscriptionStartWeekday: WeekdayMonday, SourceAsset: currency.USDT, Details: testPortfolio},
			params:   url.Values{"planId": {"1234232"}},
			exp: url.Values{
				"planId": {"1234232"}, "subscriptionAmount": {"4"}, "subscriptionCycle": {"WEEKLY"}, "subscriptionStartWeekday": {"MON"},
				"subscriptionStartTime": {"0"}, "sourceAsset": {"USDT"},
				"details[0].targetAsset": {"BTC"}, "details[0].percentage": {"60"}, "details[1].targetAsset": {"ETH"}, "details[1].percentage": {"40"},
			},
		},
		{
			name:     "fortnightly plan starting on a Monday at midnight",
			schedule: InvestmentPlanSchedule{SubscriptionAmount: 4, SubscriptionCycle: SubscriptionCycleBiWeekly, SubscriptionStartWeekday: WeekdayMonday, SourceAsset: currency.USDT, Details: testPortfolio},
			params:   url.Values{},
			exp: url.Values{
				"subscriptionAmount": {"4"}, "subscriptionCycle": {"BI_WEEKLY"}, "subscriptionStartWeekday": {"MON"}, "subscriptionStartTime": {"0"}, "sourceAsset": {"USDT"},
				"details[0].targetAsset": {"BTC"}, "details[0].percentage": {"60"}, "details[1].targetAsset": {"ETH"}, "details[1].percentage": {"40"},
			},
		},
		{
			name:     "fortnightly plan starting on a Thursday at midnight",
			schedule: InvestmentPlanSchedule{SubscriptionAmount: 4, SubscriptionCycle: SubscriptionCycleBiWeekly, SubscriptionStartWeekday: WeekdayThursday, SourceAsset: currency.USDT, Details: testPortfolio},
			params:   url.Values{},
			exp: url.Values{
				"subscriptionAmount": {"4"}, "subscriptionCycle": {"BI_WEEKLY"}, "subscriptionStartWeekday": {"THU"}, "subscriptionStartTime": {"0"}, "sourceAsset": {"USDT"},
				"details[0].targetAsset": {"BTC"}, "details[0].percentage": {"60"}, "details[1].targetAsset": {"ETH"}, "details[1].percentage": {"40"},
			},
		},
		{
			name:     "four-hourly plan of a lower-case source asset",
			schedule: InvestmentPlanSchedule{SubscriptionAmount: 10.5, SubscriptionCycle: SubscriptionCycle4Hours, SubscriptionStartHourOfDay: 23, SourceAsset: currency.NewCode("fdusd"), Details: []PortfolioDetail{{TargetAsset: currency.BTC, Percentage: 100}}},
			params:   url.Values{},
			exp: url.Values{
				"subscriptionAmount": {"10.5"}, "subscriptionCycle": {"H4"}, "subscriptionStartTime": {"23"}, "sourceAsset": {"FDUSD"},
				"details[0].targetAsset": {"BTC"}, "details[0].percentage": {"100"},
			},
		},
		{
			name:     "hourly plan of the smallest amount using flexible savings",
			schedule: InvestmentPlanSchedule{SubscriptionAmount: 0.1, SubscriptionCycle: SubscriptionCycle1Hour, SourceAsset: currency.USDT, FlexibleAllowedToUse: true, Details: testPortfolio},
			params:   url.Values{},
			exp: url.Values{
				"subscriptionAmount": {"0.1"}, "subscriptionCycle": {"H1"}, "subscriptionStartTime": {"0"}, "sourceAsset": {"USDT"}, "flexibleAllowedToUse": {"true"},
				"details[0].targetAsset": {"BTC"}, "details[0].percentage": {"60"}, "details[1].targetAsset": {"ETH"}, "details[1].percentage": {"40"},
			},
		},
		{
			name:     "daily plan of the largest amount",
			schedule: InvestmentPlanSchedule{SubscriptionAmount: 1000000, SubscriptionCycle: SubscriptionCycleDaily, SubscriptionStartHourOfDay: 12, SourceAsset: currency.USDT, Details: testPortfolio},
			params:   url.Values{},
			exp: url.Values{
				"subscriptionAmount": {"1000000"}, "subscriptionCycle": {"DAILY"}, "subscriptionStartTime": {"12"}, "sourceAsset": {"USDT"},
				"details[0].targetAsset": {"BTC"}, "details[0].percentage": {"60"}, "details[1].targetAsset": {"ETH"}, "details[1].percentage": {"40"},
			},
		},
		{
			name:     "monthly plan of a cent under the largest amount without flexible savings",
			schedule: InvestmentPlanSchedule{SubscriptionAmount: 999999.99, SubscriptionCycle: SubscriptionCycleMonthly, SubscriptionStartDayOfMonth: 28, SubscriptionStartHourOfDay: 8, SourceAsset: currency.USDT, Details: testPortfolio},
			params:   url.Values{},
			exp: url.Values{
				"subscriptionAmount": {"999999.99"}, "subscriptionCycle": {"MONTHLY"}, "subscriptionStartDay": {"28"}, "subscriptionStartTime": {"8"}, "sourceAsset": {"USDT"},
				"details[0].targetAsset": {"BTC"}, "details[0].percentage": {"60"}, "details[1].targetAsset": {"ETH"}, "details[1].percentage": {"40"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, setInvestmentPlanParams(tc.params, &tc.schedule), "setInvestmentPlanParams must not error")
			assert.Equal(t, tc.exp, tc.params, "setInvestmentPlanParams should add the schedule and portfolio to the caller's parameters")
		})
	}
}

func TestSetPortfolioDetailParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		details []PortfolioDetail
		err     error
	}{
		{"target asset missing from the second detail", []PortfolioDetail{{TargetAsset: currency.BTC, Percentage: 60}, {Percentage: 40}}, currency.ErrCurrencyCodeEmpty},
		{"percentage missing from the second detail", []PortfolioDetail{{TargetAsset: currency.BTC, Percentage: 60}, {TargetAsset: currency.ETH}}, errInvalidPercentageAmount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.ErrorIs(t, setPortfolioDetailParams(url.Values{}, tc.details), tc.err, "setPortfolioDetailParams must return the expected error")
		})
	}
	for _, tc := range []struct {
		name    string
		details []PortfolioDetail
		params  url.Values
		exp     url.Values
	}{
		{"no details beside a plan ID", nil, url.Values{"planId": {"12345"}}, url.Values{"planId": {"12345"}}},
		{"one target asset", []PortfolioDetail{{TargetAsset: currency.BTC, Percentage: 100}}, url.Values{}, url.Values{"details[0].targetAsset": {"BTC"}, "details[0].percentage": {"100"}}},
		{
			"two target assets beside the subscription",
			testPortfolio,
			url.Values{"sourceType": {"MAIN_SITE"}, "subscriptionAmount": {"4"}},
			url.Values{"sourceType": {"MAIN_SITE"}, "subscriptionAmount": {"4"}, "details[0].targetAsset": {"BTC"}, "details[0].percentage": {"60"}, "details[1].targetAsset": {"ETH"}, "details[1].percentage": {"40"}},
		},
		{"lower-case target asset", []PortfolioDetail{{TargetAsset: currency.NewCode("eth"), Percentage: 100}}, url.Values{}, url.Values{"details[0].targetAsset": {"ETH"}, "details[0].percentage": {"100"}}},
		{
			"a target asset at the smallest percentage",
			[]PortfolioDetail{{TargetAsset: currency.BTC, Percentage: 99}, {TargetAsset: currency.ETH, Percentage: 1}},
			url.Values{},
			url.Values{"details[0].targetAsset": {"BTC"}, "details[0].percentage": {"99"}, "details[1].targetAsset": {"ETH"}, "details[1].percentage": {"1"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, setPortfolioDetailParams(tc.params, tc.details), "setPortfolioDetailParams must not error")
			assert.Equal(t, tc.exp, tc.params, "setPortfolioDetailParams should add each detail to the caller's parameters by its index")
		})
	}
}

func TestChangePlanStatus(t *testing.T) {
	t.Parallel()
	_, err := e.ChangePlanStatus(t.Context(), 0, "PAUSED")
	require.ErrorIs(t, err, errPlanIDRequired, "ChangePlanStatus must reject an empty plan ID")
	_, err = e.ChangePlanStatus(t.Context(), 12345, "")
	require.ErrorIs(t, err, errPlanStatusRequired, "ChangePlanStatus must reject an empty status")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.ChangePlanStatus(t.Context(), 12345, "PAUSED")
	require.NoError(t, err, "ChangePlanStatus must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AutoInvestPlanStatusResponse{
			PlanID:                12345,
			NextExecutionDateTime: types.Time(time.Unix(1744588800, 0)),
			Status:                "PAUSED",
		}
		assert.Equal(t, exp, result, "ChangePlanStatus should decode every field")
		return
	}
	assert.Equal(t, AutoInvestPlanStatusPaused, result.Status, "ChangePlanStatus should return the new status")
}

func TestGetListOfPlans(t *testing.T) {
	t.Parallel()
	_, err := e.GetListOfPlans(t.Context(), "")
	require.ErrorIs(t, err, errPlanTypeRequired, "GetListOfPlans must reject an empty plan type")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetListOfPlans(t.Context(), "SINGLE")
	require.NoError(t, err, "GetListOfPlans must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AutoInvestPlanListResponse{
			PlanValueInUSD:     123,
			PlanValueInBTC:     0.0016,
			PNLInUSD:           12.3,
			ReturnOnInvestment: 0.111,
			Plans: []AutoInvestPlan{
				{
					PlanID:                      12345,
					PlanType:                    "SINGLE",
					EditAllowed:                 true,
					CreationDateTime:            types.Time(time.Unix(1744156800, 0)),
					FirstExecutionDateTime:      types.Time(time.Unix(1744156800, 0)),
					NextExecutionDateTime:       types.Time(time.Unix(1744761600, 0)),
					Status:                      "ONGOING",
					LastUpdatedDateTime:         types.Time(time.Unix(1744156800, 0)),
					TargetAsset:                 currency.BTC,
					TotalTargetAmount:           0.00111,
					SourceAsset:                 currency.USDT,
					TotalInvestedInUSD:          110.7,
					SubscriptionAmount:          10,
					SubscriptionCycle:           "MONTHLY",
					SubscriptionStartDayOfMonth: 1,
					SubscriptionStartHourOfDay:  1,
					SourceWallet:                "SPOT_WALLET",
					PlanValueInUSD:              123,
					PNLInUSD:                    12.3,
					ReturnOnInvestment:          0.111,
				},
				{
					PlanID:                     12346,
					PlanType:                   "SINGLE",
					CreationDateTime:           types.Time(time.Unix(1744156800, 0)),
					FirstExecutionDateTime:     types.Time(time.Unix(1744156800, 0)),
					NextExecutionDateTime:      types.Time(time.Unix(1744761600, 0)),
					Status:                     "PAUSED",
					LastUpdatedDateTime:        types.Time(time.Unix(1744156800, 0)),
					TargetAsset:                currency.ETH,
					TotalTargetAmount:          0.0123,
					SourceAsset:                currency.USDT,
					TotalInvestedInUSD:         20,
					SubscriptionAmount:         5,
					SubscriptionCycle:          "WEEKLY",
					SubscriptionStartWeekday:   "MON",
					SubscriptionStartHourOfDay: 2,
					SourceWallet:               "SPOT_WALLET_FLEXIBLE_SAVINGS",
					FlexibleAllowedToUse:       true,
					PlanValueInUSD:             19.5,
					PNLInUSD:                   -0.5,
					ReturnOnInvestment:         -0.025,
				},
			},
		}
		assert.Equal(t, exp, result, "GetListOfPlans should decode every field")
		return
	}
	assert.NotNil(t, result, "GetListOfPlans should return a result")
}

func TestGetHoldingDetailsOfPlan(t *testing.T) {
	t.Parallel()
	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/lending/auto-invest/plan/id?requestId=TR12354859", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetHoldingDetailsOfPlan(ctx, 0, "TR12354859")
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetHoldingDetailsOfPlan(t.Context(), 1234, "")
	require.NoError(t, err, "GetHoldingDetailsOfPlan must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AutoInvestPlanHoldingResponse{
			PlanID:                 1234,
			PlanType:               "INDEX",
			EditAllowed:            true,
			FlexibleAllowedToUse:   true,
			CreationDateTime:       types.Time(time.Unix(1744156800, 0)),
			FirstExecutionDateTime: types.Time(time.Unix(1744156800, 0)),
			NextExecutionDateTime:  types.Time(time.Unix(1744761600, 0)),
			Status:                 "ONGOING",
			TargetAsset:            currency.BTC,
			SourceAsset:            currency.USDT,
			PlanValueInUSD:         101.2,
			PNLInUSD:               1.2,
			ReturnOnInvestment:     0.012,
			TotalInvestedInUSD:     100,
			Details: []AutoInvestPlanHoldingDetail{
				{
					TargetAsset:         currency.ADA,
					AveragePriceInUSD:   0.64,
					TotalInvestedInUSD:  100,
					PurchasedAmount:     156.25,
					PurchasedAmountUnit: currency.ADA,
					PNLInUSD:            1.2,
					ReturnOnInvestment:  0.012,
					Percentage:          50,
					AssetStatus:         "ACTIVE",
					AvailableAmount:     150.25,
					AvailableAmountUnit: currency.ADA,
					RedeemedAmout:       6,
					RedeemedAmoutUnit:   currency.ADA,
					AssetValueInUSD:     101.2,
				},
			},
		}
		assert.Equal(t, exp, result, "GetHoldingDetailsOfPlan should decode every field")
		return
	}
	assert.NotNil(t, result, "GetHoldingDetailsOfPlan should return a result")
}

func TestGetSubscriptionsTransactionHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubscriptionsTransactionHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSubscriptionsTransactionHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetSubscriptionsTransactionHistory(t.Context(), &AutoInvestSubscriptionHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetSubscriptionsTransactionHistory must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSubscriptionsTransactionHistory(t.Context(), &AutoInvestSubscriptionHistoryRequest{
		PlanID:      1232,
		StartTime:   startTime,
		EndTime:     endTime,
		TargetAsset: currency.BTC,
		PlanType:    "PORTFOLIO",
		Size:        20,
	})
	require.NoError(t, err, "GetSubscriptionsTransactionHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []AutoInvestSubscriptionTransactionResponse{
			{
				ID:                  1111,
				TargetAsset:         currency.BTC,
				PlanType:            "PORTFOLIO",
				PlanName:            "BTC and ETH",
				PlanID:              1232,
				TransactionDateTime: types.Time(time.Unix(1744156800, 0)),
				TransactionStatus:   "FAILED",
				FailedType:          "INSUFFICIENT_BALANCE",
				SourceAsset:         currency.USDT,
				SourceAssetAmount:   297.12345,
				TargetAssetAmount:   0.005,
				SourceWallet:        "SPOT_WALLET_FLEXIBLE_SAVINGS",
				FlexibleUsed:        true,
				TransactionFee:      0.002,
				TransactionFeeUnit:  currency.USDT,
				ExecutionPrice:      59424.69,
				ExecutionType:       "RECURRING",
				SubscriptionCycle:   "WEEKLY",
			},
		}
		assert.Equal(t, exp, result, "GetSubscriptionsTransactionHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSubscriptionsTransactionHistory should return a result")
}

func TestOneTimeTransaction(t *testing.T) {
	t.Parallel()
	_, err := e.OneTimeTransaction(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "OneTimeTransaction must reject a nil request")
	// The transaction after the cases calls the same method, so they run in order before it
	for _, tc := range []struct {
		name string
		req  *OneTimeTransactionRequest
		err  error
	}{
		{"source type", &OneTimeTransactionRequest{SubscriptionAmount: 12, SourceAsset: currency.USDT, Details: testPortfolio}, errSourceTypeRequired},
		{"subscription amount", &OneTimeTransactionRequest{SourceType: "MAIN_SITE", SourceAsset: currency.USDT, Details: testPortfolio}, limits.ErrAmountBelowMin},
		{"source asset", &OneTimeTransactionRequest{SourceType: "MAIN_SITE", SubscriptionAmount: 12, Details: testPortfolio}, currency.ErrCurrencyCodeEmpty},
		{"plan or details", &OneTimeTransactionRequest{SourceType: "MAIN_SITE", SubscriptionAmount: 12, SourceAsset: currency.USDT}, errPortfolioDetailRequired},
		{"detail percentage", &OneTimeTransactionRequest{SourceType: "MAIN_SITE", SubscriptionAmount: 12, SourceAsset: currency.USDT, Details: []PortfolioDetail{{TargetAsset: currency.BTC}}}, errInvalidPercentageAmount},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err = e.OneTimeTransaction(t.Context(), tc.req)
			require.ErrorIsf(t, err, tc.err, "OneTimeTransaction must reject an invalid %s", tc.name)
		})
	}

	testRequestFields(t, exactRequest{"signed POST sapi.test/sapi/v1/lending/auto-invest/one-off?flexibleAllowedToUse=true&planId=17&requestId=TR12354859&sourceAsset=USDT&sourceType=TR&subscriptionAmount=12.5", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.OneTimeTransaction(ctx, &OneTimeTransactionRequest{SourceType: "TR", RequestID: "TR12354859", SubscriptionAmount: 12.5, SourceAsset: currency.USDT, FlexibleAllowedToUse: true, PlanID: 17})
	})
	t.Run("plan without details", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "17", r.URL.Query().Get("planId"), "OneTimeTransaction should send the plan ID")
			_, err := w.Write([]byte(`{"transactionId":12345,"waitSecond":5}`))
			assert.NoError(t, err, "Write should not error")
		})
		_, err := ex.OneTimeTransaction(t.Context(), &OneTimeTransactionRequest{SourceType: "MAIN_SITE", SubscriptionAmount: 12, SourceAsset: currency.USDT, PlanID: 17})
		assert.NoError(t, err, "OneTimeTransaction should accept a plan without details")
	})
	t.Run("places the transaction", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		result, err := e.OneTimeTransaction(t.Context(), &OneTimeTransactionRequest{
			SourceType:         "MAIN_SITE",
			SubscriptionAmount: 12,
			SourceAsset:        currency.USDT,
			Details:            testPortfolio,
		})
		require.NoError(t, err, "OneTimeTransaction must not error")
		if mockTests && !e.HTTPRecording {
			exp := &AutoInvestOneTimeTransactionResponse{
				TransactionID: 12345,
				WaitTime:      types.DurationSeconds(5 * time.Second),
			}
			assert.Equal(t, exp, result, "OneTimeTransaction should decode every field")
			return
		}
		assert.NotZero(t, result.TransactionID, "OneTimeTransaction should return a transaction ID")
	})
}

func TestGetOneTimeTransactionStatus(t *testing.T) {
	t.Parallel()
	_, err := e.GetOneTimeTransactionStatus(t.Context(), 0, "")
	require.ErrorIs(t, err, errTransactionIDRequired, "GetOneTimeTransactionStatus must reject neither a transaction nor request ID")

	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/lending/auto-invest/one-off/status?requestId=TR12354859&transactionId=1234", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetOneTimeTransactionStatus(ctx, 1234, "TR12354859")
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetOneTimeTransactionStatus(t.Context(), 1234, "")
	require.NoError(t, err, "GetOneTimeTransactionStatus must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AutoInvestOneTimeTransactionStatusResponse{
			TransactionID: 1234,
			Status:        "SUCCESS",
		}
		assert.Equal(t, exp, result, "GetOneTimeTransactionStatus should decode every field")
		return
	}
	assert.NotEmpty(t, result.Status, "GetOneTimeTransactionStatus should return a status")
}
