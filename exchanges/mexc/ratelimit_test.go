package mexc

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"golang.org/x/time/rate"
)

// limitRoutes names the endpoints drawing on each rate limit, as http.ServeMux matches them. The 24hr and price ticker
// endpoints each draw on one limit for a symbol and another for every symbol
var limitRoutes = map[request.EndpointLimit][]string{
	systemTimeEPL:                         {"GET /api/v3/time"},
	defaultSymbolsEPL:                     {"GET /api/v3/defaultSymbols"},
	getSymbolsEPL:                         {"GET /api/v3/exchangeInfo"},
	orderbooksEPL:                         {"GET /api/v3/depth"},
	recentTradesListEPL:                   {"GET /api/v3/trades"},
	aggregatedTradesEPL:                   {"GET /api/v3/aggTrades"},
	candlestickEPL:                        {"GET /api/v3/klines"},
	currentAveragePriceEPL:                {"GET /api/v3/avgPrice"},
	symbolTickerPriceChangeStatisticsEPL:  {"GET /api/v3/ticker/24hr"},
	symbolsTickerPriceChangeStatisticsEPL: {"GET /api/v3/ticker/24hr"},
	symbolPriceTickerEPL:                  {"GET /api/v3/ticker/price"},
	symbolsPriceTickerEPL:                 {"GET /api/v3/ticker/price"},
	symbolOrderbookTickerEPL:              {"GET /api/v3/ticker/bookTicker"},
	createSubAccountEPL:                   {"POST /api/v3/sub-account/virtualSubAccount"},
	subAccountListEPL:                     {"GET /api/v3/sub-account/list"},
	createAPIKeyForSubAccountEPL:          {"POST /api/v3/sub-account/apiKey"},
	getSubAccountAPIKeyEPL:                {"GET /api/v3/sub-account/apiKey"},
	deleteSubAccountAPIKeyEPL:             {"DELETE /api/v3/sub-account/apiKey"},
	subAccountUniversalTransferEPL:        {"POST /api/v3/capital/sub-account/universalTransfer"},
	getSubAccountUniversalTransfersEPL:    {"GET /api/v3/capital/sub-account/universalTransfer"},
	getSubAccountAssetEPL:                 {"GET /api/v3/sub-account/asset"},
	getKYCStatusEPL:                       {"GET /api/v3/kyc/status"},
	selfSymbolsEPL:                        {"GET /api/v3/selfSymbols"},
	newOrderEPL:                           {"POST /api/v3/order"},
	testNewOrderEPL:                       {"POST /api/v3/order/test"},
	createBatchOrdersEPL:                  {"POST /api/v3/batchOrders"},
	cancelTradeOrderEPL:                   {"DELETE /api/v3/order"},
	cancelAllOpenOrdersBySymbolEPL:        {"DELETE /api/v3/openOrders"},
	cancelAllOrdersEPL:                    {"DELETE /api/v3/order/all"},
	getOrderByIDEPL:                       {"GET /api/v3/order"},
	getOpenOrdersEPL:                      {"GET /api/v3/openOrders"},
	allOrdersEPL:                          {"GET /api/v3/allOrders"},
	accountInformationEPL:                 {"GET /api/v3/account"},
	accountTradeListEPL:                   {"GET /api/v3/myTrades"},
	enableMXDeductEPL:                     {"POST /api/v3/mxDeduct/enable"},
	getMXDeductStatusEPL:                  {"GET /api/v3/mxDeduct/enable"},
	getSymbolTradingFeeEPL:                {"GET /api/v3/tradeFee"},
	getCurrencyInformationEPL:             {"GET /api/v3/capital/config/getall"},
	withdrawCapitalEPL:                    {"POST /api/v3/capital/withdraw"},
	cancelWithdrawalEPL:                   {"DELETE /api/v3/capital/withdraw"},
	getFundDepositHistoryEPL:              {"GET /api/v3/capital/deposit/hisrec"},
	getWithdrawalHistoryEPL:               {"GET /api/v3/capital/withdraw/history"},
	generateDepositAddressEPL:             {"POST /api/v3/capital/deposit/address"},
	getDepositAddressEPL:                  {"GET /api/v3/capital/deposit/address"},
	getWithdrawalAddressEPL:               {"GET /api/v3/capital/withdraw/address"},
	userUniversalTransferEPL:              {"POST /api/v3/capital/transfer"},
	getUniversalTransferDetailByIDEPL:     {"GET /api/v3/capital/transfer/tranId"},
	getAssetConvertedMXEPL:                {"GET /api/v3/capital/convert/list"},
	dustConvertEPL:                        {"POST /api/v3/capital/convert"},
	dustLogEPL:                            {"GET /api/v3/capital/convert"},
	internalTransferEPL:                   {"POST /api/v3/capital/transfer/internal"},
	getInternalTransferHistoryEPL:         {"GET /api/v3/capital/transfer/internal"},
	getUniversalTransferHistoryEPL:        {"GET /api/v3/capital/transfer"},
	getUserRebateHistoryEPL:               {"GET /api/v3/rebate/taxQuery"},
	getRebateRecordsDetailEPL:             {"GET /api/v3/rebate/detail"},
	selfRebateRecordsDetailsEPL:           {"GET /api/v3/rebate/detail/kickback"},
	getReferCodeEPL:                       {"GET /api/v3/rebate/referCode"},
	getAffiliateCommissionRecordEPL:       {"GET /api/v3/rebate/affiliate/commission"},
	getAffiliateWithdrawRecordEPL:         {"GET /api/v3/rebate/affiliate/withdraw"},
	getAffiliateCommissionDetailEPL:       {"GET /api/v3/rebate/affiliate/commission/detail"},
	affiliateCampaignDataEPL:              {"GET /api/v3/rebate/affiliate/campaign"},
	affiliateReferralDataEPL:              {"GET /api/v3/rebate/affiliate/referral"},
	subAffiliateDataEPL:                   {"GET /api/v3/rebate/affiliate/subaffiliates"},
	getUIDEPL:                             {"GET /api/v3/uid"},
	getAPIKeyInfoEPL:                      {"GET /api/v3/apiKeyInfo"},
	setAPIKeyInfoEPL:                      {"POST /api/v3/apiKeyInfo"},
	offlineSymbolsEPL:                     {"GET /api/v3/symbol/offline"},
	announcementsEPL:                      {"GET /api/v3/announcements"},
	createSelfTradePreventionGroupEPL:     {"POST /api/v3/strategy/group"},
	getSelfTradePreventionGroupEPL:        {"GET /api/v3/strategy/group"},
	deleteSelfTradePreventionGroupEPL:     {"DELETE /api/v3/strategy/group"},
	addSelfTradePreventionGroupUIDsEPL:    {"POST /api/v3/strategy/group/uid"},
	deleteSelfTradePreventionGroupUIDsEPL: {"DELETE /api/v3/strategy/group/uid"},
	listenKeyEPL: {
		"DELETE /api/v3/userDataStream",
		"GET /api/v3/userDataStream",
		"POST /api/v3/userDataStream",
		"PUT /api/v3/userDataStream",
	},
	brokerEPL: {
		"GET /api/v3/broker/capital/deposit/subAddress",
		"POST /api/v3/broker/capital/deposit/subAddress",
		"GET /api/v3/broker/capital/deposit/subHisrec",
		"GET /api/v3/broker/capital/deposit/subHisrec/getall",
		"DELETE /api/v3/broker/sub-account/apiKey",
		"GET /api/v3/broker/sub-account/apiKey",
		"POST /api/v3/broker/sub-account/apiKey",
		"GET /api/v3/broker/sub-account/list",
		"GET /api/v3/broker/sub-account/status",
		"GET /api/v3/broker/sub-account/universalTransfer",
		"POST /api/v3/broker/sub-account/virtualSubAccount",
	},
	futuresServerTimeEPL:                         {"GET /api/v1/contract/ping"},
	futuresContractsEPL:                          {"GET /api/v1/contract/detail/country"},
	futuresTransferableCurrenciesEPL:             {"GET /api/v1/contract/support_currencies"},
	futuresOrderbookEPL:                          {"GET /api/v1/contract/depth/{symbol}"},
	futuresDepthSnapshotsEPL:                     {"GET /api/v1/contract/depth_commits/{symbol}/{limit}"},
	futuresIndexPriceEPL:                         {"GET /api/v1/contract/index_price/{symbol}"},
	futuresFairPriceEPL:                          {"GET /api/v1/contract/fair_price/{symbol}"},
	futuresFundingRateEPL:                        {"GET /api/v1/contract/funding_rate", "GET /api/v1/contract/funding_rate/{symbol}"},
	futuresCandlesEPL:                            {"GET /api/v1/contract/kline/{symbol}"},
	futuresIndexPriceCandlesEPL:                  {"GET /api/v1/contract/kline/index_price/{symbol}"},
	futuresFairPriceCandlesEPL:                   {"GET /api/v1/contract/kline/fair_price/{symbol}"},
	futuresRecentTradesEPL:                       {"GET /api/v1/contract/deals/{symbol}"},
	futuresTickersEPL:                            {"GET /api/v1/contract/ticker"},
	futuresInsuranceFundEPL:                      {"GET /api/v1/contract/risk_reverse", "GET /api/v1/contract/risk_reverse/{symbol}"},
	futuresInsuranceFundHistoryEPL:               {"GET /api/v1/contract/risk_reverse/history"},
	futuresFundingRateHistoryEPL:                 {"GET /api/v1/contract/funding_rate/history"},
	futuresAccountAssetsEPL:                      {"GET /api/v1/private/account/assets"},
	futuresAccountAssetEPL:                       {"GET /api/v1/private/account/asset/{currency}"},
	futuresTransferRecordsEPL:                    {"GET /api/v1/private/account/transfer_record"},
	futuresProfitRateEPL:                         {"GET /api/v1/private/account/profit_rate/{period}"},
	futuresFeeDeductionConfigsEPL:                {"GET /api/v1/private/account/feeDeductConfigs"},
	futuresDiscountConfigsEPL:                    {"GET /api/v1/private/account/config/contractFeeDiscountConfig"},
	futuresFeeDeductionDetailsEPL:                {"GET /api/v1/private/order/fee_details"},
	futuresDiscountTypeEPL:                       {"GET /api/v1/private/account/discountType"},
	futuresFeeStatisticsEPL:                      {"GET /api/v1/private/account/asset_book/order_deal_fee/total"},
	futuresHistoricalPositionsEPL:                {"GET /api/v1/private/position/list/history_positions"},
	futuresOpenPositionsEPL:                      {"GET /api/v1/private/position/open_positions"},
	futuresFundingFeesEPL:                        {"GET /api/v1/private/position/funding_records"},
	futuresRiskLimitsEPL:                         {"GET /api/v1/private/account/risk_limit"},
	futuresFeeDetailsEPL:                         {"GET /api/v1/private/account/tiered_fee_rate/v2"},
	futuresChangeMarginEPL:                       {"POST /api/v1/private/position/change_margin"},
	futuresAutoAddMarginEPL:                      {"POST /api/v1/private/position/change_auto_add_im"},
	futuresLeverageEPL:                           {"GET /api/v1/private/position/leverage"},
	futuresSubAccountLeverageEPL:                 {"GET /api/v1/private/position/leverage/subaccount"},
	futuresChangeLeverageEPL:                     {"POST /api/v1/private/position/change_leverage"},
	futuresPositionModeEPL:                       {"GET /api/v1/private/position/position_mode"},
	futuresSubAccountPositionModeEPL:             {"GET /api/v1/private/position/position_mode/subaccount"},
	futuresChangePositionModeEPL:                 {"POST /api/v1/private/position/change_position_mode"},
	futuresMultiAssetModeEPL:                     {"POST /api/v1/private/multiAssets/changeMultiAssetMode/{enabled}"},
	futuresSelfTradePreventionGroupsEPL:          {"GET /api/v1/private/market_maker/self_trade/blacklist"},
	futuresSelfTradePreventionGroupEPL:           {"GET /api/v1/private/market_maker/self_trade/blacklist/search"},
	futuresCreateSelfTradePreventionGroupEPL:     {"POST /api/v1/private/market_maker/self_trade/blacklist/create"},
	futuresUpdateSelfTradePreventionGroupEPL:     {"POST /api/v1/private/market_maker/self_trade/blacklist/update"},
	futuresDeleteSelfTradePreventionGroupEPL:     {"POST /api/v1/private/market_maker/self_trade/blacklist/delete"},
	futuresPlaceOrderEPL:                         {"POST /api/v1/private/order/create"},
	futuresBatchPlaceOrdersEPL:                   {"POST /api/v1/private/order/submit_batch"},
	futuresChaseOrderEPL:                         {"POST /api/v1/private/order/chase_limit_order"},
	futuresModifyOrderEPL:                        {"POST /api/v1/private/order/change_limit_order"},
	futuresCancelOrdersEPL:                       {"POST /api/v1/private/order/cancel"},
	futuresBatchCancelByExternalIDEPL:            {"POST /api/v1/private/order/batch_cancel_with_external"},
	futuresCancelByExternalIDEPL:                 {"POST /api/v1/private/order/cancel_with_external"},
	futuresCancelAllOrdersEPL:                    {"POST /api/v1/private/order/cancel_all"},
	futuresReversePositionEPL:                    {"POST /api/v1/private/position/reverse"},
	futuresCloseAllPositionsEPL:                  {"POST /api/v1/private/position/close_all"},
	futuresOpenOrderCountsEPL:                    {"GET /api/v1/private/order/open_order_total_count"},
	futuresOrderByExternalIDEPL:                  {"GET /api/v1/private/order/external/{symbol}/{externalOrderID}"},
	futuresOrderEPL:                              {"GET /api/v1/private/order/get/{orderID}"},
	futuresOrdersByIDEPL:                         {"GET /api/v1/private/order/batch_query"},
	futuresOrdersByExternalIDEPL:                 {"POST /api/v1/private/order/batch_query_with_external"},
	futuresOpenOrdersEPL:                         {"GET /api/v1/private/order/list/open_orders"},
	futuresOrderHistoryEPL:                       {"GET /api/v1/private/order/list/history_orders"},
	futuresOrderDealsEPL:                         {"GET /api/v1/private/order/list/order_deals/v3"},
	futuresOrderDealDetailsEPL:                   {"GET /api/v1/private/order/deal_details/{orderID}"},
	futuresClosedOrdersEPL:                       {"GET /api/v1/private/order/list/close_orders"},
	futuresPlanOrdersEPL:                         {"GET /api/v1/private/planorder/list/orders"},
	futuresPlacePlanOrderEPL:                     {"POST /api/v1/private/planorder/place/v2"},
	futuresModifyPlanOrderEPL:                    {"POST /api/v1/private/planorder/change_price"},
	futuresCancelPlanOrdersEPL:                   {"POST /api/v1/private/planorder/cancel"},
	futuresCancelAllPlanOrdersEPL:                {"POST /api/v1/private/planorder/cancel_all"},
	futuresPlaceTakeProfitStopLossEPL:            {"POST /api/v1/private/stoporder/place"},
	futuresCancelTakeProfitStopLossEPL:           {"POST /api/v1/private/stoporder/cancel"},
	futuresCancelAllTakeProfitStopLossEPL:        {"POST /api/v1/private/stoporder/cancel_all"},
	futuresModifyLimitOrderTakeProfitStopLossEPL: {"POST /api/v1/private/stoporder/change_price"},
	futuresModifyTakeProfitStopLossEPL:           {"POST /api/v1/private/stoporder/change_plan_price"},
	futuresModifyPlanOrderTakeProfitStopLossEPL:  {"POST /api/v1/private/planorder/change_stop_order"},
	futuresTakeProfitStopLossOrdersEPL:           {"GET /api/v1/private/stoporder/list/orders"},
	futuresOpenTakeProfitStopLossOrdersEPL:       {"GET /api/v1/private/stoporder/open_orders"},
	futuresPlaceTrailingOrderEPL:                 {"POST /api/v1/private/trackorder/place"},
	futuresCancelTrailingOrderEPL:                {"POST /api/v1/private/trackorder/cancel"},
	futuresModifyTrailingOrderEPL:                {"POST /api/v1/private/trackorder/change_order"},
	futuresTrailingOrdersEPL:                     {"GET /api/v1/private/trackorder/list/orders"},
}

// limitsByRoute holds the rate limits an endpoint's requests may draw on, and endpointRoutes finds a request's endpoint
var limitsByRoute, endpointRoutes = func() (map[string][]request.EndpointLimit, *http.ServeMux) {
	limits, routes := make(map[string][]request.EndpointLimit), http.NewServeMux()
	for epl, endpoints := range limitRoutes {
		for _, route := range endpoints {
			if limits[route] == nil {
				routes.Handle(route, http.NotFoundHandler())
			}
			limits[route] = append(limits[route], epl)
		}
	}
	return limits, routes
}()

// limitChecker is a request.Reporter which reports a request that drew on none of its endpoint's rate limits
type limitChecker struct {
	budgets map[request.EndpointLimit]*rate.Limiter
	report  func(format string, args ...any)
	mu      sync.Mutex
	// matched counts the draws on each limit already matched to a request
	matched map[request.EndpointLimit]float64
}

// checkLimits has ex report each request to an endpoint of limitRoutes that draws on another endpoint's rate limit. Its
// limits are its own and hold no request back
func checkLimits(ex *Exchange, report func(format string, args ...any)) {
	checker := &limitChecker{budgets: make(map[request.EndpointLimit]*rate.Limiter), report: report, matched: make(map[request.EndpointLimit]float64)}
	limits := make(request.RateLimitDefinitions)
	for epl := range limitRoutes {
		checker.budgets[epl] = rate.NewLimiter(0, math.MaxInt32)
		limits[epl] = request.GetRateLimiterWithWeight(checker.budgets[epl], 1)
	}
	request.WithLimiter(limits)(ex.Requester)
	request.WithReporter(checker)(ex.Requester)
}

// Latency matches a request which the venue has answered to a draw on one of its endpoint's limits. A budget never refills,
// so what is gone from it counts its draws. A request to an endpoint limitRoutes doesn't name is passed over
func (c *limitChecker) Latency(_, method, path string, _ time.Duration) {
	u, err := url.Parse(path)
	if err != nil {
		c.report("a request's path should parse: %v", err)
		return
	}
	_, route := endpointRoutes.Handler(&http.Request{Method: method, URL: u})
	limits := limitsByRoute[route]
	c.mu.Lock()
	defer c.mu.Unlock()
	i := slices.IndexFunc(limits, func(epl request.EndpointLimit) bool {
		return c.matched[epl] < float64(c.budgets[epl].Burst())-c.budgets[epl].Tokens()
	})
	if i != -1 {
		c.matched[limits[i]]++
	} else if len(limits) != 0 {
		c.report("%s should draw on its own rate limit", route)
	}
}

func TestRateLimit_LimitStatic(t *testing.T) {
	t.Parallel()
	rl, err := request.New("rateLimitTest2", &http.Client{}, request.WithLimiter(rateLimits))
	require.NoError(t, err, "request.New must not error")
	assert.Len(t, rateLimits, len(limitRoutes), "limitRoutes should name the endpoints drawing on each rate limit")
	for epl, routes := range limitRoutes {
		t.Run(fmt.Sprintf("%s, limit %d", routes[0], epl), func(t *testing.T) {
			t.Parallel()
			require.NoError(t, rl.InitiateRateLimit(t.Context(), epl), "InitiateRateLimit must not error")
		})
	}
}

// TestRateLimitWeightsMatchDocumentation pins the endpoint weights re-derived from MEXC's current
// spot v3 documentation, so a regression to the retired 500-per-10-second table (every weight of
// which matched that page exactly) is caught. The budgets the weights draw on are pinned separately
// by TestRateLimitPoolBudgets.
func TestRateLimitWeightsMatchDocumentation(t *testing.T) {
	t.Parallel()
	rl := rateLimits
	for _, tc := range []struct {
		name   string
		epl    request.EndpointLimit
		weight request.Weight
	}{
		{"getSymbols", getSymbolsEPL, 25},
		{"orderbooks", orderbooksEPL, 3},
		{"symbolTickerPriceChangeStat", symbolTickerPriceChangeStatisticsEPL, 25},
		{"symbolsTickerPriceChangeStat", symbolsTickerPriceChangeStatisticsEPL, 25},
		{"symbolPriceTicker", symbolPriceTickerEPL, 10},
		{"symbolsPriceTicker", symbolsPriceTickerEPL, 10},
		{"symbolOrderbookTicker", symbolOrderbookTickerEPL, 10},
		{"newOrder", newOrderEPL, 1},
		{"testNewOrder", testNewOrderEPL, 1},
		{"createBatchOrders", createBatchOrdersEPL, 1},
		{"cancelTradeOrder", cancelTradeOrderEPL, 1},
		{"cancelAllOpenOrdersBySymbol", cancelAllOpenOrdersBySymbolEPL, 1},
		{"cancelAllOrders", cancelAllOrdersEPL, 1},
		{"withdrawCapital", withdrawCapitalEPL, 1},
		{"getUID", getUIDEPL, 1},
		{"getAPIKeyInfo", getAPIKeyInfoEPL, 1},
		{"setAPIKeyInfo", setAPIKeyInfoEPL, 1},
		{"offlineSymbols", offlineSymbolsEPL, 10},
		{"createSelfTradePreventionGroup", createSelfTradePreventionGroupEPL, 20},
		{"getSelfTradePreventionGroup", getSelfTradePreventionGroupEPL, 20},
		{"deleteSelfTradePreventionGroup", deleteSelfTradePreventionGroupEPL, 20},
		{"addSelfTradePreventionGroupUIDs", addSelfTradePreventionGroupUIDsEPL, 20},
		{"deleteSelfTradePreventionGroupUIDs", deleteSelfTradePreventionGroupUIDsEPL, 20},
		{"listenKey", listenKeyEPL, 1},
		{"broker", brokerEPL, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			limiter, ok := rl[tc.epl]
			require.Truef(t, ok, "%s must have a rate limiter", tc.name)
			assert.Equalf(t, tc.weight, limiter.Weight(), "%s weight should match the documentation", tc.name)
		})
	}
}

// TestRateLimitPoolBudgets pins the shared budgets themselves, which the weight table cannot express:
// the IP-weighted endpoints draw on 300 per 10 seconds, and place, batch, cancel and cancel-all draw
// on one shared 12 per second rather than 12 each.
func TestRateLimitPoolBudgets(t *testing.T) {
	t.Parallel()
	rl := rateLimits
	for _, tc := range []struct {
		name string
		epl  request.EndpointLimit
		rate rate.Limit
	}{
		{"IP pool at weight 1", systemTimeEPL, 30},
		{"shared order budget", newOrderEPL, 12},
		{"announcements at 5 per 2 seconds", announcementsEPL, 2.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.rate, rl[tc.epl].Limit(), "%s should draw on a budget of %v actions per second", tc.name, tc.rate)
		})
	}
	for _, tc := range []struct {
		name   string
		epl    request.EndpointLimit
		pool   request.EndpointLimit
		shares bool
	}{
		{"createBatchOrders shares the order budget", createBatchOrdersEPL, newOrderEPL, true},
		{"cancelTradeOrder shares the order budget", cancelTradeOrderEPL, newOrderEPL, true},
		{"cancelAllOpenOrdersBySymbol shares the order budget", cancelAllOpenOrdersBySymbolEPL, newOrderEPL, true},
		{"cancelAllOrders shares the order budget", cancelAllOrdersEPL, newOrderEPL, true},
		{"announcements are outside the IP pool", announcementsEPL, systemTimeEPL, false},
		{"listenKey draws on the IP pool", listenKeyEPL, systemTimeEPL, true},
		{"broker draws on the IP pool", brokerEPL, systemTimeEPL, true},
		// A test order is only validated, so it is weighted on the IP pool and leaves the order budget to real orders
		{"testNewOrder draws on the IP pool", testNewOrderEPL, systemTimeEPL, true},
		{"testNewOrder is outside the order budget", testNewOrderEPL, newOrderEPL, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.shares, rl[tc.epl].SharesBudgetWith(rl[tc.pool]), "%s should be %t", tc.name, tc.shares)
		})
	}
}

// TestRateLimitsAreSharedAcrossInstances asserts two instances built by SetDefaults draw every endpoint on
// the same budget: the venue's budgets are per IP address and per account, so each instance carrying its
// own limiters would let two of them together exceed the venue's limit.
func TestRateLimitsAreSharedAcrossInstances(t *testing.T) {
	t.Parallel()
	first, second := new(Exchange), new(Exchange)
	first.SetDefaults()
	second.SetDefaults()
	firstLimits := first.Requester.GetRateLimiterDefinitions()
	secondLimits := second.Requester.GetRateLimiterDefinitions()
	require.Len(t, firstLimits, len(rateLimits), "SetDefaults must limit every endpoint")
	require.Len(t, secondLimits, len(firstLimits), "both instances must define the same endpoints")
	for epl, limiter := range firstLimits {
		assert.Truef(t, limiter.SharesBudgetWith(secondLimits[epl]), "endpoint %d should draw on the same budget in both instances", epl)
	}
}

// TestFuturesRateLimitsMatchDocumentation pins the futures budgets to the documentation, which gives each endpoint a
// budget of its own rather than a share of a weighted pool. Each is spread over 200 ms more than the window documented
func TestFuturesRateLimitsMatchDocumentation(t *testing.T) {
	t.Parallel()
	var listed []request.EndpointLimit
	for _, tc := range []struct {
		budget    string
		rate      rate.Limit
		endpoints map[string]request.EndpointLimit
	}{
		{"20 per 2 seconds", 20 / 2.2, map[string]request.EndpointLimit{
			"serverTime":                     futuresServerTimeEPL,
			"transferableCurrencies":         futuresTransferableCurrenciesEPL,
			"depthSnapshots":                 futuresDepthSnapshotsEPL,
			"indexPrice":                     futuresIndexPriceEPL,
			"fairPrice":                      futuresFairPriceEPL,
			"fundingRate":                    futuresFundingRateEPL,
			"candles":                        futuresCandlesEPL,
			"indexPriceCandles":              futuresIndexPriceCandlesEPL,
			"fairPriceCandles":               futuresFairPriceCandlesEPL,
			"recentTrades":                   futuresRecentTradesEPL,
			"insuranceFund":                  futuresInsuranceFundEPL,
			"insuranceFundHistory":           futuresInsuranceFundHistoryEPL,
			"fundingRateHistory":             futuresFundingRateHistoryEPL,
			"accountAssets":                  futuresAccountAssetsEPL,
			"accountAsset":                   futuresAccountAssetEPL,
			"transferRecords":                futuresTransferRecordsEPL,
			"profitRate":                     futuresProfitRateEPL,
			"feeDeductionConfigs":            futuresFeeDeductionConfigsEPL,
			"discountConfigs":                futuresDiscountConfigsEPL,
			"feeDeductionDetails":            futuresFeeDeductionDetailsEPL,
			"discountType":                   futuresDiscountTypeEPL,
			"feeStatistics":                  futuresFeeStatisticsEPL,
			"historicalPositions":            futuresHistoricalPositionsEPL,
			"openPositions":                  futuresOpenPositionsEPL,
			"fundingFees":                    futuresFundingFeesEPL,
			"riskLimits":                     futuresRiskLimitsEPL,
			"feeDetails":                     futuresFeeDetailsEPL,
			"changeMargin":                   futuresChangeMarginEPL,
			"autoAddMargin":                  futuresAutoAddMarginEPL,
			"leverage":                       futuresLeverageEPL,
			"subAccountLeverage":             futuresSubAccountLeverageEPL,
			"positionMode":                   futuresPositionModeEPL,
			"subAccountPositionMode":         futuresSubAccountPositionModeEPL,
			"changePositionMode":             futuresChangePositionModeEPL,
			"multiAssetMode":                 futuresMultiAssetModeEPL,
			"selfTradePreventionGroups":      futuresSelfTradePreventionGroupsEPL,
			"selfTradePreventionGroup":       futuresSelfTradePreventionGroupEPL,
			"createSelfTradePreventionGroup": futuresCreateSelfTradePreventionGroupEPL,
			"updateSelfTradePreventionGroup": futuresUpdateSelfTradePreventionGroupEPL,
			"deleteSelfTradePreventionGroup": futuresDeleteSelfTradePreventionGroupEPL,
			"cancelOrders":                   futuresCancelOrdersEPL,
			"batchCancelByExternalID":        futuresBatchCancelByExternalIDEPL,
			"cancelByExternalID":             futuresCancelByExternalIDEPL,
			"cancelAllOrders":                futuresCancelAllOrdersEPL,
			"openOrderCounts":                futuresOpenOrderCountsEPL,
			"orderByExternalID":              futuresOrderByExternalIDEPL,
			"order":                          futuresOrderEPL,
			"ordersByExternalID":             futuresOrdersByExternalIDEPL,
			"openOrders":                     futuresOpenOrdersEPL,
			"orderHistory":                   futuresOrderHistoryEPL,
			"orderDeals":                     futuresOrderDealsEPL,
			"orderDealDetails":               futuresOrderDealDetailsEPL,
			"closedOrders":                   futuresClosedOrdersEPL,
			"planOrders":                     futuresPlanOrdersEPL,
			"cancelPlanOrders":               futuresCancelPlanOrdersEPL,
			"cancelAllPlanOrders":            futuresCancelAllPlanOrdersEPL,
			"cancelTakeProfitStopLoss":       futuresCancelTakeProfitStopLossEPL,
			"cancelAllTakeProfitStopLoss":    futuresCancelAllTakeProfitStopLossEPL,
			"takeProfitStopLossOrders":       futuresTakeProfitStopLossOrdersEPL,
			"openTakeProfitStopLossOrders":   futuresOpenTakeProfitStopLossOrdersEPL,
			"cancelTrailingOrder":            futuresCancelTrailingOrderEPL,
			"trailingOrders":                 futuresTrailingOrdersEPL,
		}},
		{"10 per 2 seconds", 10 / 2.2, map[string]request.EndpointLimit{
			"contracts": futuresContractsEPL,
			"orderbook": futuresOrderbookEPL,
			"tickers":   futuresTickersEPL,
		}},
		{"10 per 10 seconds", 10 / 10.2, map[string]request.EndpointLimit{
			"changeLeverage": futuresChangeLeverageEPL,
		}},
		{"5 per 2 seconds", 5 / 2.2, map[string]request.EndpointLimit{
			"ordersByID":              futuresOrdersByIDEPL,
			"placeTakeProfitStopLoss": futuresPlaceTakeProfitStopLossEPL,
		}},
		{"4 per 2 seconds", 4 / 2.2, map[string]request.EndpointLimit{
			"placeOrder":                         futuresPlaceOrderEPL,
			"batchPlaceOrders":                   futuresBatchPlaceOrdersEPL,
			"chaseOrder":                         futuresChaseOrderEPL,
			"modifyOrder":                        futuresModifyOrderEPL,
			"reversePosition":                    futuresReversePositionEPL,
			"closeAllPositions":                  futuresCloseAllPositionsEPL,
			"placePlanOrder":                     futuresPlacePlanOrderEPL,
			"modifyPlanOrder":                    futuresModifyPlanOrderEPL,
			"modifyLimitOrderTakeProfitStopLoss": futuresModifyLimitOrderTakeProfitStopLossEPL,
			"modifyTakeProfitStopLoss":           futuresModifyTakeProfitStopLossEPL,
			"modifyPlanOrderTakeProfitStopLoss":  futuresModifyPlanOrderTakeProfitStopLossEPL,
			"placeTrailingOrder":                 futuresPlaceTrailingOrderEPL,
			"modifyTrailingOrder":                futuresModifyTrailingOrderEPL,
		}},
	} {
		for name, epl := range tc.endpoints {
			listed = append(listed, epl)
			t.Run(name+" at "+tc.budget, func(t *testing.T) {
				t.Parallel()
				limiter, ok := rateLimits[epl]
				require.Truef(t, ok, "%s must have a rate limiter", name)
				assert.InDeltaf(t, float64(tc.rate), float64(limiter.Limit()), 1e-9, "%s should be limited to %v requests per second", name, tc.rate)
				assert.Equalf(t, request.Weight(1), limiter.Weight(), "%s should count each request once", name)
				for otherEPL, other := range rateLimits {
					if otherEPL != epl {
						assert.Falsef(t, limiter.SharesBudgetWith(other), "%s should not share its budget with endpoint %v", name, otherEPL)
					}
				}
			})
		}
	}
	var futures []request.EndpointLimit
	for key := range rateLimits {
		epl, ok := key.(request.EndpointLimit)
		require.Truef(t, ok, "%v must be an endpoint", key)
		// The futures endpoints are declared after brokerEPL, the last of the others
		if epl > brokerEPL {
			futures = append(futures, epl)
		}
	}
	assert.ElementsMatch(t, futures, listed, "each futures endpoint should be listed under its budget once")
}
