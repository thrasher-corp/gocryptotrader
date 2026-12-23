package mexc

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"golang.org/x/time/rate"
)

func TestRateLimit_LimitStatic(t *testing.T) {
	t.Parallel()
	testTable := map[string]request.EndpointLimit{
		"systemTime":                         systemTimeEPL,
		"defaultSymbols":                     defaultSymbolsEPL,
		"getSymbols":                         getSymbolsEPL,
		"orderbooks":                         orderbooksEPL,
		"recentTradesList":                   recentTradesListEPL,
		"aggregatedTrades":                   aggregatedTradesEPL,
		"candlestick":                        candlestickEPL,
		"currentAveragePrice":                currentAveragePriceEPL,
		"symbolTickerPriceChangeStat":        symbolTickerPriceChangeStatisticsEPL,
		"symbolsTickerPriceChangeStat":       symbolsTickerPriceChangeStatisticsEPL,
		"symbolPriceTicker":                  symbolPriceTickerEPL,
		"symbolsPriceTicker":                 symbolsPriceTickerEPL,
		"symbolOrderbookTicker":              symbolOrderbookTickerEPL,
		"createSubAccount":                   createSubAccountEPL,
		"subAccountList":                     subAccountListEPL,
		"createAPIKeyForSubAccount":          createAPIKeyForSubAccountEPL,
		"getSubAccountAPIKey":                getSubAccountAPIKeyEPL,
		"deleteSubAccountAPIKey":             deleteSubAccountAPIKeyEPL,
		"subAccountUniversalTransfer":        subAccountUniversalTransferEPL,
		"getSubAccountUniversalTransfers":    getSubAccountUniversalTransfersEPL,
		"getSubAccountAsset":                 getSubAccountAssetEPL,
		"getKYCStatus":                       getKYCStatusEPL,
		"selfSymbols":                        selfSymbolsEPL,
		"newOrder":                           newOrderEPL,
		"testNewOrder":                       testNewOrderEPL,
		"createBatchOrders":                  createBatchOrdersEPL,
		"cancelTradeOrder":                   cancelTradeOrderEPL,
		"cancelAllOpenOrdersBySymbol":        cancelAllOpenOrdersBySymbolEPL,
		"getOrderByID":                       getOrderByIDEPL,
		"getOpenOrders":                      getOpenOrdersEPL,
		"allOrders":                          allOrdersEPL,
		"accountInformation":                 accountInformationEPL,
		"accountTradeList":                   accountTradeListEPL,
		"enableMXDeduct":                     enableMXDeductEPL,
		"getMXDeductStatus":                  getMXDeductStatusEPL,
		"getSymbolTradingFee":                getSymbolTradingFeeEPL,
		"getCurrencyInformation":             getCurrencyInformationEPL,
		"withdrawCapital":                    withdrawCapitalEPL,
		"cancelWithdrawal":                   cancelWithdrawalEPL,
		"getFundDepositHistory":              getFundDepositHistoryEPL,
		"getWithdrawalHistory":               getWithdrawalHistoryEPL,
		"generateDepositAddress":             generateDepositAddressEPL,
		"getDepositAddress":                  getDepositAddressEPL,
		"getWithdrawalAddress":               getWithdrawalAddressEPL,
		"userUniversalTransfer":              userUniversalTransferEPL,
		"getUniversalTransferDetailByID":     getUniversalTransferDetailByIDEPL,
		"getAssetConvertedMX":                getAssetConvertedMXEPL,
		"dustConvert":                        dustConvertEPL,
		"dustLog":                            dustLogEPL,
		"internalTransfer":                   internalTransferEPL,
		"getInternalTransferHistory":         getInternalTransferHistoryEPL,
		"getUniversalTransferHistory":        getUniversalTransferHistoryEPL,
		"getUserRebateHistory":               getUserRebateHistoryEPL,
		"getRebateRecordsDetail":             getRebateRecordsDetailEPL,
		"selfRebateRecordsDetails":           selfRebateRecordsDetailsEPL,
		"getReferCode":                       getReferCodeEPL,
		"getAffiliateCommissionRecord":       getAffiliateCommissionRecordEPL,
		"getAffiliateWithdrawRecord":         getAffiliateWithdrawRecordEPL,
		"getAffiliateCommissionDetail":       getAffiliateCommissionDetailEPL,
		"affiliateCampaignData":              affiliateCampaignDataEPL,
		"affiliateReferralData":              affiliateReferralDataEPL,
		"subAffiliateData":                   subAffiliateDataEPL,
		"getUID":                             getUIDEPL,
		"getAPIKeyInfo":                      getAPIKeyInfoEPL,
		"setAPIKeyInfo":                      setAPIKeyInfoEPL,
		"offlineSymbols":                     offlineSymbolsEPL,
		"announcements":                      announcementsEPL,
		"createSelfTradePreventionGroup":     createSelfTradePreventionGroupEPL,
		"getSelfTradePreventionGroup":        getSelfTradePreventionGroupEPL,
		"deleteSelfTradePreventionGroup":     deleteSelfTradePreventionGroupEPL,
		"addSelfTradePreventionGroupUIDs":    addSelfTradePreventionGroupUIDsEPL,
		"deleteSelfTradePreventionGroupUIDs": deleteSelfTradePreventionGroupUIDsEPL,
		"listenKey":                          listenKeyEPL,
		"broker":                             brokerEPL,
	}
	rl, err := request.New("rateLimitTest2", &http.Client{}, request.WithLimiter(rateLimits))
	require.NoError(t, err, "request.New must not error")
	for name, tt := range testTable {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, rl.InitiateRateLimit(t.Context(), tt), "InitiateRateLimit must not error")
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
