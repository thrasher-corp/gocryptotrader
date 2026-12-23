package mexc

import (
	"time"

	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

const (
	tenSecondsInterval  = time.Second * 10
	fiveSecondsInterval = time.Second * 5
	twoSecondsInterval  = time.Second * 2
	oneSecondInterval   = time.Second
)

// futuresWindowMargin lengthens the window each futures budget is spread over. Two requests let through a window apart
// can be sent less than a window apart, as when the first waits for its connection, and at the documented pace itself
// MEXC refuses some of those with code 510
const futuresWindowMargin = 200 * time.Millisecond

const (
	systemTimeEPL request.EndpointLimit = iota
	defaultSymbolsEPL
	getSymbolsEPL
	orderbooksEPL
	recentTradesListEPL
	aggregatedTradesEPL
	candlestickEPL
	currentAveragePriceEPL
	symbolTickerPriceChangeStatisticsEPL
	symbolsTickerPriceChangeStatisticsEPL
	symbolPriceTickerEPL
	symbolsPriceTickerEPL
	symbolOrderbookTickerEPL
	createSubAccountEPL
	subAccountListEPL
	createAPIKeyForSubAccountEPL
	getSubAccountAPIKeyEPL
	deleteSubAccountAPIKeyEPL
	subAccountUniversalTransferEPL
	getSubAccountUniversalTransfersEPL
	getSubAccountAssetEPL
	getKYCStatusEPL
	selfSymbolsEPL
	newOrderEPL
	testNewOrderEPL
	createBatchOrdersEPL
	cancelTradeOrderEPL
	cancelAllOpenOrdersBySymbolEPL
	cancelAllOrdersEPL
	getOrderByIDEPL
	getOpenOrdersEPL
	allOrdersEPL
	accountInformationEPL
	accountTradeListEPL
	enableMXDeductEPL
	getMXDeductStatusEPL
	getSymbolTradingFeeEPL
	getCurrencyInformationEPL
	withdrawCapitalEPL
	cancelWithdrawalEPL
	getFundDepositHistoryEPL
	getWithdrawalHistoryEPL
	generateDepositAddressEPL
	getDepositAddressEPL
	getWithdrawalAddressEPL
	userUniversalTransferEPL
	getUniversalTransferDetailByIDEPL
	getAssetConvertedMXEPL
	dustConvertEPL
	dustLogEPL
	internalTransferEPL
	getInternalTransferHistoryEPL

	getUniversalTransferHistoryEPL
	getUserRebateHistoryEPL
	getRebateRecordsDetailEPL
	selfRebateRecordsDetailsEPL
	getReferCodeEPL
	getAffiliateCommissionRecordEPL
	getAffiliateWithdrawRecordEPL
	getAffiliateCommissionDetailEPL
	affiliateCampaignDataEPL
	affiliateReferralDataEPL
	subAffiliateDataEPL
	getUIDEPL
	getAPIKeyInfoEPL
	setAPIKeyInfoEPL
	offlineSymbolsEPL
	announcementsEPL
	createSelfTradePreventionGroupEPL
	getSelfTradePreventionGroupEPL
	deleteSelfTradePreventionGroupEPL
	addSelfTradePreventionGroupUIDsEPL
	deleteSelfTradePreventionGroupUIDsEPL
	listenKeyEPL
	brokerEPL

	futuresServerTimeEPL
	futuresContractsEPL
	futuresTransferableCurrenciesEPL
	futuresOrderbookEPL
	futuresDepthSnapshotsEPL
	futuresIndexPriceEPL
	futuresFairPriceEPL
	futuresFundingRateEPL
	futuresCandlesEPL
	futuresIndexPriceCandlesEPL
	futuresFairPriceCandlesEPL
	futuresRecentTradesEPL
	futuresTickersEPL
	futuresInsuranceFundEPL
	futuresInsuranceFundHistoryEPL
	futuresFundingRateHistoryEPL

	futuresAccountAssetsEPL
	futuresAccountAssetEPL
	futuresTransferRecordsEPL
	futuresProfitRateEPL
	futuresFeeDeductionConfigsEPL
	futuresDiscountConfigsEPL
	futuresFeeDeductionDetailsEPL
	futuresDiscountTypeEPL
	futuresFeeStatisticsEPL
	futuresHistoricalPositionsEPL
	futuresOpenPositionsEPL
	futuresFundingFeesEPL
	futuresRiskLimitsEPL
	futuresFeeDetailsEPL
	futuresChangeMarginEPL
	futuresAutoAddMarginEPL
	futuresLeverageEPL
	futuresSubAccountLeverageEPL
	futuresChangeLeverageEPL
	futuresPositionModeEPL
	futuresSubAccountPositionModeEPL
	futuresChangePositionModeEPL
	futuresMultiAssetModeEPL
	futuresSelfTradePreventionGroupsEPL
	futuresSelfTradePreventionGroupEPL
	futuresCreateSelfTradePreventionGroupEPL
	futuresUpdateSelfTradePreventionGroupEPL
	futuresDeleteSelfTradePreventionGroupEPL

	futuresPlaceOrderEPL
	futuresBatchPlaceOrdersEPL
	futuresChaseOrderEPL
	futuresModifyOrderEPL
	futuresCancelOrdersEPL
	futuresBatchCancelByExternalIDEPL
	futuresCancelByExternalIDEPL
	futuresCancelAllOrdersEPL
	futuresReversePositionEPL
	futuresCloseAllPositionsEPL
	futuresOpenOrderCountsEPL
	futuresOrderByExternalIDEPL
	futuresOrderEPL
	futuresOrdersByIDEPL
	futuresOrdersByExternalIDEPL
	futuresOpenOrdersEPL
	futuresOrderHistoryEPL
	futuresOrderDealsEPL
	futuresOrderDealDetailsEPL
	futuresClosedOrdersEPL
	futuresPlanOrdersEPL
	futuresPlacePlanOrderEPL
	futuresModifyPlanOrderEPL
	futuresCancelPlanOrdersEPL
	futuresCancelAllPlanOrdersEPL
	futuresPlaceTakeProfitStopLossEPL
	futuresCancelTakeProfitStopLossEPL
	futuresCancelAllTakeProfitStopLossEPL
	futuresModifyLimitOrderTakeProfitStopLossEPL
	futuresModifyTakeProfitStopLossEPL
	futuresModifyPlanOrderTakeProfitStopLossEPL
	futuresTakeProfitStopLossOrdersEPL
	futuresOpenTakeProfitStopLossOrdersEPL
	futuresPlaceTrailingOrderEPL
	futuresCancelTrailingOrderEPL
	futuresModifyTrailingOrderEPL
	futuresTrailingOrdersEPL
)

// rateLimits holds the endpoint limits. The venue's budgets are per IP address and per account, not per
// Exchange instance, so every instance shares these limiters instead of building its own.
var rateLimits = func() request.RateLimitDefinitions {
	// IP-weighted endpoints share 300 weight per 10 seconds; the order-placement and cancel
	// endpoints are documented as a shared 12-requests-per-second budget, which is the binding
	// constraint on them (12/s is well inside the UID pool they also sit in), so they draw from one
	// per-second limiter rather than a weighted pool.
	ipModeRate := request.NewRateLimit(tenSecondsInterval, 300)
	orderRate := request.NewRateLimit(oneSecondInterval, 12)
	// Announcements are limited on their own at 5 requests per 2 seconds, outside the weighted pool.
	announcementsRate := request.NewRateLimit(twoSecondsInterval, 5)
	futuresLimit := func(window time.Duration, requests int) *request.RateLimiterWithWeight {
		return request.NewRateLimitWithWeight(window+futuresWindowMargin, requests, 1)
	}

	return request.RateLimitDefinitions{
		systemTimeEPL:          request.GetRateLimiterWithWeight(ipModeRate, 1),
		defaultSymbolsEPL:      request.GetRateLimiterWithWeight(ipModeRate, 1),
		getSymbolsEPL:          request.GetRateLimiterWithWeight(ipModeRate, 25),
		orderbooksEPL:          request.GetRateLimiterWithWeight(ipModeRate, 3),
		recentTradesListEPL:    request.GetRateLimiterWithWeight(ipModeRate, 5),
		aggregatedTradesEPL:    request.GetRateLimiterWithWeight(ipModeRate, 1),
		candlestickEPL:         request.GetRateLimiterWithWeight(ipModeRate, 1),
		currentAveragePriceEPL: request.GetRateLimiterWithWeight(ipModeRate, 1),

		// The 24hr ticker costs 25 whether one symbol or the whole catalogue is requested.
		symbolTickerPriceChangeStatisticsEPL:  request.GetRateLimiterWithWeight(ipModeRate, 25),
		symbolsTickerPriceChangeStatisticsEPL: request.GetRateLimiterWithWeight(ipModeRate, 25),

		symbolPriceTickerEPL:               request.GetRateLimiterWithWeight(ipModeRate, 10),
		symbolsPriceTickerEPL:              request.GetRateLimiterWithWeight(ipModeRate, 10),
		symbolOrderbookTickerEPL:           request.GetRateLimiterWithWeight(ipModeRate, 10),
		createSubAccountEPL:                request.GetRateLimiterWithWeight(ipModeRate, 1),
		subAccountListEPL:                  request.GetRateLimiterWithWeight(ipModeRate, 1),
		createAPIKeyForSubAccountEPL:       request.GetRateLimiterWithWeight(ipModeRate, 1),
		getSubAccountAPIKeyEPL:             request.GetRateLimiterWithWeight(ipModeRate, 1),
		deleteSubAccountAPIKeyEPL:          request.GetRateLimiterWithWeight(ipModeRate, 1),
		subAccountUniversalTransferEPL:     request.GetRateLimiterWithWeight(ipModeRate, 50),
		getSubAccountUniversalTransfersEPL: request.GetRateLimiterWithWeight(ipModeRate, 1),
		getSubAccountAssetEPL:              request.GetRateLimiterWithWeight(ipModeRate, 1),
		getKYCStatusEPL:                    request.GetRateLimiterWithWeight(ipModeRate, 1),
		selfSymbolsEPL:                     request.GetRateLimiterWithWeight(ipModeRate, 1),
		newOrderEPL:                        request.GetRateLimiterWithWeight(orderRate, 1),
		testNewOrderEPL:                    request.GetRateLimiterWithWeight(ipModeRate, 1), // only validated, so outside the order budget
		createBatchOrdersEPL:               request.GetRateLimiterWithWeight(orderRate, 1),
		cancelTradeOrderEPL:                request.GetRateLimiterWithWeight(orderRate, 1),
		cancelAllOpenOrdersBySymbolEPL:     request.GetRateLimiterWithWeight(orderRate, 1),
		cancelAllOrdersEPL:                 request.GetRateLimiterWithWeight(orderRate, 1),
		getOrderByIDEPL:                    request.GetRateLimiterWithWeight(ipModeRate, 2),
		getOpenOrdersEPL:                   request.GetRateLimiterWithWeight(ipModeRate, 3),
		allOrdersEPL:                       request.GetRateLimiterWithWeight(ipModeRate, 10),
		accountInformationEPL:              request.GetRateLimiterWithWeight(ipModeRate, 10),
		accountTradeListEPL:                request.GetRateLimiterWithWeight(ipModeRate, 10),
		enableMXDeductEPL:                  request.GetRateLimiterWithWeight(ipModeRate, 1),
		getMXDeductStatusEPL:               request.GetRateLimiterWithWeight(ipModeRate, 1),
		getSymbolTradingFeeEPL:             request.GetRateLimiterWithWeight(ipModeRate, 20),
		getCurrencyInformationEPL:          request.GetRateLimiterWithWeight(ipModeRate, 10),
		withdrawCapitalEPL:                 request.GetRateLimiterWithWeight(ipModeRate, 1),
		cancelWithdrawalEPL:                request.GetRateLimiterWithWeight(ipModeRate, 1),
		getFundDepositHistoryEPL:           request.GetRateLimiterWithWeight(ipModeRate, 10),
		getWithdrawalHistoryEPL:            request.GetRateLimiterWithWeight(ipModeRate, 1),
		generateDepositAddressEPL:          request.GetRateLimiterWithWeight(ipModeRate, 1),
		getDepositAddressEPL:               request.GetRateLimiterWithWeight(ipModeRate, 10),
		getWithdrawalAddressEPL:            request.GetRateLimiterWithWeight(ipModeRate, 10),
		userUniversalTransferEPL:           request.GetRateLimiterWithWeight(ipModeRate, 50),
		getUniversalTransferDetailByIDEPL:  request.GetRateLimiterWithWeight(ipModeRate, 1),
		getAssetConvertedMXEPL:             request.GetRateLimiterWithWeight(ipModeRate, 1),
		dustConvertEPL:                     request.GetRateLimiterWithWeight(ipModeRate, 10),
		dustLogEPL:                         request.GetRateLimiterWithWeight(ipModeRate, 1),
		internalTransferEPL:                request.GetRateLimiterWithWeight(ipModeRate, 1),
		getInternalTransferHistoryEPL:      request.GetRateLimiterWithWeight(ipModeRate, 1),

		getUniversalTransferHistoryEPL:  request.GetRateLimiterWithWeight(ipModeRate, 1),
		getUserRebateHistoryEPL:         request.GetRateLimiterWithWeight(ipModeRate, 1),
		getRebateRecordsDetailEPL:       request.GetRateLimiterWithWeight(ipModeRate, 1),
		selfRebateRecordsDetailsEPL:     request.GetRateLimiterWithWeight(ipModeRate, 1),
		getReferCodeEPL:                 request.GetRateLimiterWithWeight(ipModeRate, 1),
		getAffiliateCommissionRecordEPL: request.GetRateLimiterWithWeight(ipModeRate, 1),
		getAffiliateWithdrawRecordEPL:   request.GetRateLimiterWithWeight(ipModeRate, 1),
		getAffiliateCommissionDetailEPL: request.GetRateLimiterWithWeight(ipModeRate, 1),
		affiliateCampaignDataEPL:        request.GetRateLimiterWithWeight(ipModeRate, 1),
		affiliateReferralDataEPL:        request.GetRateLimiterWithWeight(ipModeRate, 1),
		subAffiliateDataEPL:             request.GetRateLimiterWithWeight(ipModeRate, 1),

		getUIDEPL:                             request.GetRateLimiterWithWeight(ipModeRate, 1),
		getAPIKeyInfoEPL:                      request.GetRateLimiterWithWeight(ipModeRate, 1),
		setAPIKeyInfoEPL:                      request.GetRateLimiterWithWeight(ipModeRate, 1),
		offlineSymbolsEPL:                     request.GetRateLimiterWithWeight(ipModeRate, 10),
		announcementsEPL:                      request.GetRateLimiterWithWeight(announcementsRate, 1),
		createSelfTradePreventionGroupEPL:     request.GetRateLimiterWithWeight(ipModeRate, 20),
		getSelfTradePreventionGroupEPL:        request.GetRateLimiterWithWeight(ipModeRate, 20),
		deleteSelfTradePreventionGroupEPL:     request.GetRateLimiterWithWeight(ipModeRate, 20),
		addSelfTradePreventionGroupUIDsEPL:    request.GetRateLimiterWithWeight(ipModeRate, 20),
		deleteSelfTradePreventionGroupUIDsEPL: request.GetRateLimiterWithWeight(ipModeRate, 20),

		// The user data stream endpoints share one limit; their weight is undocumented, so they are
		// charged at 1 on the IP pool.
		listenKeyEPL: request.GetRateLimiterWithWeight(ipModeRate, 1),

		// The broker endpoints share one limit; their weight is undocumented, so they are charged at 1
		// on the IP pool.
		brokerEPL: request.GetRateLimiterWithWeight(ipModeRate, 1),

		// The futures API documents a budget for each endpoint on its own, rather than a shared weighted pool
		futuresServerTimeEPL:             futuresLimit(twoSecondsInterval, 20),
		futuresContractsEPL:              futuresLimit(twoSecondsInterval, 10),
		futuresTransferableCurrenciesEPL: futuresLimit(twoSecondsInterval, 20),
		futuresOrderbookEPL:              futuresLimit(twoSecondsInterval, 10),
		futuresDepthSnapshotsEPL:         futuresLimit(twoSecondsInterval, 20),
		futuresIndexPriceEPL:             futuresLimit(twoSecondsInterval, 20),
		futuresFairPriceEPL:              futuresLimit(twoSecondsInterval, 20),
		futuresFundingRateEPL:            futuresLimit(twoSecondsInterval, 20),
		futuresCandlesEPL:                futuresLimit(twoSecondsInterval, 20),
		futuresIndexPriceCandlesEPL:      futuresLimit(twoSecondsInterval, 20),
		futuresFairPriceCandlesEPL:       futuresLimit(twoSecondsInterval, 20),
		futuresRecentTradesEPL:           futuresLimit(twoSecondsInterval, 20),
		futuresTickersEPL:                futuresLimit(twoSecondsInterval, 10),
		futuresInsuranceFundEPL:          futuresLimit(twoSecondsInterval, 20),
		futuresInsuranceFundHistoryEPL:   futuresLimit(twoSecondsInterval, 20),
		futuresFundingRateHistoryEPL:     futuresLimit(twoSecondsInterval, 20),

		futuresAccountAssetsEPL:                  futuresLimit(twoSecondsInterval, 20),
		futuresAccountAssetEPL:                   futuresLimit(twoSecondsInterval, 20),
		futuresTransferRecordsEPL:                futuresLimit(twoSecondsInterval, 20),
		futuresProfitRateEPL:                     futuresLimit(twoSecondsInterval, 20),
		futuresFeeDeductionConfigsEPL:            futuresLimit(twoSecondsInterval, 20),
		futuresDiscountConfigsEPL:                futuresLimit(twoSecondsInterval, 20),
		futuresFeeDeductionDetailsEPL:            futuresLimit(twoSecondsInterval, 20),
		futuresDiscountTypeEPL:                   futuresLimit(twoSecondsInterval, 20),
		futuresFeeStatisticsEPL:                  futuresLimit(twoSecondsInterval, 20),
		futuresHistoricalPositionsEPL:            futuresLimit(twoSecondsInterval, 20),
		futuresOpenPositionsEPL:                  futuresLimit(twoSecondsInterval, 20),
		futuresFundingFeesEPL:                    futuresLimit(twoSecondsInterval, 20),
		futuresRiskLimitsEPL:                     futuresLimit(twoSecondsInterval, 20),
		futuresFeeDetailsEPL:                     futuresLimit(twoSecondsInterval, 20),
		futuresChangeMarginEPL:                   futuresLimit(twoSecondsInterval, 20),
		futuresAutoAddMarginEPL:                  futuresLimit(twoSecondsInterval, 20),
		futuresLeverageEPL:                       futuresLimit(twoSecondsInterval, 20),
		futuresSubAccountLeverageEPL:             futuresLimit(twoSecondsInterval, 20),
		futuresChangeLeverageEPL:                 futuresLimit(tenSecondsInterval, 10),
		futuresPositionModeEPL:                   futuresLimit(twoSecondsInterval, 20),
		futuresSubAccountPositionModeEPL:         futuresLimit(twoSecondsInterval, 20),
		futuresChangePositionModeEPL:             futuresLimit(twoSecondsInterval, 20),
		futuresMultiAssetModeEPL:                 futuresLimit(twoSecondsInterval, 20),
		futuresSelfTradePreventionGroupsEPL:      futuresLimit(twoSecondsInterval, 20),
		futuresSelfTradePreventionGroupEPL:       futuresLimit(twoSecondsInterval, 20),
		futuresCreateSelfTradePreventionGroupEPL: futuresLimit(twoSecondsInterval, 20),
		futuresUpdateSelfTradePreventionGroupEPL: futuresLimit(twoSecondsInterval, 20),
		futuresDeleteSelfTradePreventionGroupEPL: futuresLimit(twoSecondsInterval, 20),

		futuresPlaceOrderEPL:                         futuresLimit(twoSecondsInterval, 4),
		futuresBatchPlaceOrdersEPL:                   futuresLimit(twoSecondsInterval, 4),
		futuresChaseOrderEPL:                         futuresLimit(twoSecondsInterval, 4),
		futuresModifyOrderEPL:                        futuresLimit(twoSecondsInterval, 4),
		futuresCancelOrdersEPL:                       futuresLimit(twoSecondsInterval, 20),
		futuresBatchCancelByExternalIDEPL:            futuresLimit(twoSecondsInterval, 20),
		futuresCancelByExternalIDEPL:                 futuresLimit(twoSecondsInterval, 20),
		futuresCancelAllOrdersEPL:                    futuresLimit(twoSecondsInterval, 20),
		futuresReversePositionEPL:                    futuresLimit(twoSecondsInterval, 4),
		futuresCloseAllPositionsEPL:                  futuresLimit(twoSecondsInterval, 4),
		futuresOpenOrderCountsEPL:                    futuresLimit(twoSecondsInterval, 20),
		futuresOrderByExternalIDEPL:                  futuresLimit(twoSecondsInterval, 20),
		futuresOrderEPL:                              futuresLimit(twoSecondsInterval, 20),
		futuresOrdersByIDEPL:                         futuresLimit(twoSecondsInterval, 5),
		futuresOrdersByExternalIDEPL:                 futuresLimit(twoSecondsInterval, 20),
		futuresOpenOrdersEPL:                         futuresLimit(twoSecondsInterval, 20),
		futuresOrderHistoryEPL:                       futuresLimit(twoSecondsInterval, 20),
		futuresOrderDealsEPL:                         futuresLimit(twoSecondsInterval, 20),
		futuresOrderDealDetailsEPL:                   futuresLimit(twoSecondsInterval, 20),
		futuresClosedOrdersEPL:                       futuresLimit(twoSecondsInterval, 20),
		futuresPlanOrdersEPL:                         futuresLimit(twoSecondsInterval, 20),
		futuresPlacePlanOrderEPL:                     futuresLimit(twoSecondsInterval, 4),
		futuresModifyPlanOrderEPL:                    futuresLimit(twoSecondsInterval, 4),
		futuresCancelPlanOrdersEPL:                   futuresLimit(twoSecondsInterval, 20),
		futuresCancelAllPlanOrdersEPL:                futuresLimit(twoSecondsInterval, 20),
		futuresPlaceTakeProfitStopLossEPL:            futuresLimit(twoSecondsInterval, 5),
		futuresCancelTakeProfitStopLossEPL:           futuresLimit(twoSecondsInterval, 20),
		futuresCancelAllTakeProfitStopLossEPL:        futuresLimit(twoSecondsInterval, 20),
		futuresModifyLimitOrderTakeProfitStopLossEPL: futuresLimit(twoSecondsInterval, 4),
		futuresModifyTakeProfitStopLossEPL:           futuresLimit(twoSecondsInterval, 4),
		futuresModifyPlanOrderTakeProfitStopLossEPL:  futuresLimit(twoSecondsInterval, 4),
		futuresTakeProfitStopLossOrdersEPL:           futuresLimit(twoSecondsInterval, 20),
		futuresOpenTakeProfitStopLossOrdersEPL:       futuresLimit(twoSecondsInterval, 20),
		futuresPlaceTrailingOrderEPL:                 futuresLimit(twoSecondsInterval, 4),
		futuresCancelTrailingOrderEPL:                futuresLimit(twoSecondsInterval, 20),
		futuresModifyTrailingOrderEPL:                futuresLimit(twoSecondsInterval, 4),
		futuresTrailingOrdersEPL:                     futuresLimit(twoSecondsInterval, 20),
	}
}()
