package bitfinex

import (
	"maps"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
)

func TestRateLimits(t *testing.T) { //nolint:tparallel // the cases share one exchange and read the shared rateLimits map
	t.Parallel()
	limits := rateLimits
	ctx := t.Context()
	var sent atomic.Int64
	ex := newTestServerExchange(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { sent.Add(1) }))
	type call func() (any, error)
	rows := []struct {
		name      string
		epl       request.EndpointLimit
		perMinute float64
		// calls has a request for each place in the code that charges the limit
		calls []call
	}{
		{"platformStatus", platformStatusEPL, 30, []call{func() (any, error) { return ex.GetPlatformStatus(ctx) }}},
		{"ticker", tickerEPL, 90, []call{
			func() (any, error) { return ex.GetTicker(ctx, "tBTCUSD") },
			func() (any, error) { return ex.GetFundingTicker(ctx, "fUSD") },
		}},
		{"tickers", tickersEPL, 30, []call{func() (any, error) { return ex.GetTickers(ctx, []string{"tBTCUSD"}) }}},
		{"tickersHistory", tickersHistoryEPL, 10, []call{func() (any, error) {
			return ex.GetTickersHistory(ctx, &TickersHistoryRequest{Symbols: []string{"tBTCUSD"}})
		}}},
		{"publicTrades", publicTradesEPL, 15, []call{
			func() (any, error) { return ex.GetPublicTrades(ctx, &PublicTradesRequest{Symbol: "tBTCUSD"}) },
			func() (any, error) { return ex.GetPublicFundingTrades(ctx, &PublicTradesRequest{Symbol: "fUSD"}) },
		}},
		{"book", bookEPL, 240, []call{
			func() (any, error) { return ex.GetBook(ctx, &BookRequest{Symbol: "tBTCUSD"}) },
			func() (any, error) { return ex.GetFundingBook(ctx, &BookRequest{Symbol: "fUSD"}) },
			func() (any, error) { return ex.GetRawBook(ctx, &RawBookRequest{Symbol: "tBTCUSD"}) },
			func() (any, error) { return ex.GetRawFundingBook(ctx, &RawBookRequest{Symbol: "fUSD"}) },
		}},
		{"stats", statsEPL, 15, []call{
			func() (any, error) {
				return ex.GetLastStat(ctx, &StatsRequest{Key: StatsKeyPositionSize, Symbol: "tBTCUSD", Side: StatsSideLong})
			},
			func() (any, error) {
				return ex.GetStatsHistory(ctx, &StatsHistoryRequest{Key: StatsKeyPositionSize, Symbol: "tBTCUSD", Side: StatsSideLong})
			},
		}},
		{"candles", candlesEPL, 30, []call{
			func() (any, error) {
				return ex.GetLastCandle(ctx, &CandlesRequest{Symbol: "tBTCUSD", Interval: kline.OneDay})
			},
			func() (any, error) {
				return ex.GetCandlesHistory(ctx, &CandlesHistoryRequest{Symbol: "tBTCUSD", Interval: kline.OneDay})
			},
		}},
		{"derivativesStatus", derivativesStatusEPL, 90, []call{func() (any, error) { return ex.GetDerivativesStatus(ctx, []string{"tBTCF0:USTF0"}) }}},
		{"derivativesStatusHistory", derivativesStatusHistoryEPL, 90, []call{func() (any, error) {
			return ex.GetDerivativesStatusHistory(ctx, &DerivativesStatusHistoryRequest{Key: "tBTCF0:USTF0"})
		}}},
		{"liquidations", liquidationsEPL, 3, []call{func() (any, error) { return ex.GetLiquidations(ctx, &LiquidationsRequest{}) }}},
		{"leaderboards", leaderboardsEPL, 90, []call{func() (any, error) {
			return ex.GetLeaderboards(ctx, &LeaderboardsRequest{Key: LeaderboardKeyVolume, TimeFrame: kline.OneWeek, Symbol: LeaderboardSymbolGlobal})
		}}},
		{"fundingStatistics", fundingStatisticsEPL, 10, []call{func() (any, error) { return ex.GetFundingStatistics(ctx, &FundingStatisticsRequest{Symbol: "fUSD"}) }}},
		{"configs", configsEPL, 90, []call{func() (any, error) { return ex.GetCurrencySymbols(ctx) }}},
		{"virtualAssetServiceProviders", virtualAssetServiceProvidersEPL, 10, []call{func() (any, error) { return ex.GetVirtualAssetServiceProviders(ctx) }}},
		{"marketAveragePrice", marketAveragePriceEPL, 90, []call{
			func() (any, error) {
				return ex.GetMarketAveragePrice(ctx, &MarketAveragePriceRequest{Symbol: "tBTCUSD", Amount: 1})
			},
			func() (any, error) {
				return ex.GetFundingMarketAveragePrice(ctx, &FundingMarketAveragePriceRequest{Symbol: "fUSD", Amount: 100, Period: 2})
			},
		}},
		{"foreignExchangeRate", foreignExchangeRateEPL, 90, []call{func() (any, error) {
			return ex.GetForeignExchangeRate(ctx, &ForeignExchangeRateRequest{BaseCurrency: currency.EUR, QuoteCurrency: currency.USD})
		}}},
		{"wallets", walletsEPL, 90, []call{func() (any, error) { return ex.GetWallets(ctx) }}},
		{"retrieveOrders", retrieveOrdersEPL, 90, []call{func() (any, error) { return ex.GetOpenOrders(ctx, &OpenOrdersRequest{}) }}},
		{"retrieveOrdersBySymbol", retrieveOrdersBySymbolEPL, 90, []call{func() (any, error) {
			return ex.GetOpenOrdersBySymbol(ctx, &OpenOrdersBySymbolRequest{Symbol: "tBTCUSD"})
		}}},
		{"submitOrder", submitOrderEPL, 90, []call{func() (any, error) {
			return ex.PlaceOrder(ctx, &PlaceOrderRequest{Type: ExchangeOrderTypePrefix + OrderTypeLimit, Symbol: "tBTCUSD", Amount: 1, Price: 1})
		}}},
		{"updateOrder", updateOrderEPL, 90, []call{func() (any, error) { return ex.UpdateOrder(ctx, &UpdateOrderRequest{ID: 1, Price: 1}) }}},
		{"cancelOrder", cancelOrderEPL, 90, []call{func() (any, error) { return ex.CancelExistingOrder(ctx, &CancelExistingOrderRequest{ID: 1}) }}},
		{"cancelOrders", cancelOrdersEPL, 90, []call{func() (any, error) { return ex.CancelOrders(ctx, &CancelOrdersRequest{IDs: []uint64{1}}) }}},
		{"orderMultiOp", orderMultiOpEPL, 90, []call{func() (any, error) { return ex.OrderMultiOp(ctx, []OrderOperation{&CancelExistingOrderRequest{ID: 1}}) }}},
		{"ordersHistory", ordersHistoryEPL, 90, []call{func() (any, error) { return ex.GetOrdersHistory(ctx, &OrdersHistoryRequest{}) }}},
		{"ordersHistoryBySymbol", ordersHistoryBySymbolEPL, 90, []call{func() (any, error) {
			return ex.GetOrdersHistoryBySymbol(ctx, &OrdersHistoryBySymbolRequest{Symbol: "tBTCUSD"})
		}}},
		{"orderTrades", orderTradesEPL, 90, []call{func() (any, error) { return ex.GetOrderTrades(ctx, &OrderTradesRequest{Symbol: "tBTCUSD", OrderID: 1}) }}},
		{"trades", tradesEPL, 90, []call{func() (any, error) { return ex.GetAccountTrades(ctx, &AccountTradesRequest{}) }}},
		{"tradesBySymbol", tradesBySymbolEPL, 90, []call{func() (any, error) {
			return ex.GetAccountTradesBySymbol(ctx, &AccountTradesBySymbolRequest{Symbol: "tBTCUSD"})
		}}},
		{"overTheCounterOrdersHistory", overTheCounterOrdersHistoryEPL, 90, []call{func() (any, error) {
			return ex.GetOverTheCounterOrdersHistory(ctx, &OverTheCounterOrdersHistoryRequest{})
		}}},
		{"ledgers", ledgersEPL, 90, []call{func() (any, error) { return ex.GetLedgers(ctx, &LedgersRequest{}) }}},
		{"marginInfo", marginInfoEPL, 90, []call{
			func() (any, error) { return ex.GetMarginInfoBase(ctx) },
			func() (any, error) { return ex.GetMarginInfoBySymbol(ctx, "tBTCUSD") },
			func() (any, error) { return ex.GetMarginInfoAllSymbols(ctx) },
		}},
		{"positions", positionsEPL, 90, []call{func() (any, error) { return ex.GetActivePositions(ctx) }}},
		{"claimPosition", claimPositionEPL, 90, []call{func() (any, error) { return ex.ClaimPosition(ctx, &ClaimPositionRequest{PositionID: 1}) }}},
		{"increasePosition", increasePositionEPL, 90, []call{func() (any, error) {
			return ex.IncreasePosition(ctx, &IncreasePositionRequest{Symbol: "tBTCUSD", Amount: 1})
		}}},
		{"increasePositionInfo", increasePositionInfoEPL, 90, []call{func() (any, error) {
			return ex.GetIncreasePositionInfo(ctx, &IncreasePositionInfoRequest{Symbol: "tBTCUSD", Amount: 1})
		}}},
		{"positionsHistory", positionsHistoryEPL, 90, []call{func() (any, error) { return ex.GetPositionsHistory(ctx, &PositionsHistoryRequest{}) }}},
		{"positionsSnapshot", positionsSnapshotEPL, 90, []call{func() (any, error) { return ex.GetPositionsSnapshot(ctx, &PositionsSnapshotRequest{}) }}},
		{"positionsAudit", positionsAuditEPL, 90, []call{func() (any, error) { return ex.GetPositionsAudit(ctx, &PositionsAuditRequest{}) }}},
		{"updatePositionFundingType", updatePositionFundingTypeEPL, 10, []call{func() (any, error) {
			return ex.UpdatePositionFundingType(ctx, &UpdatePositionFundingTypeRequest{Symbol: "tBTCUSD"})
		}}},
		{"derivativePositionCollateral", derivativePositionCollateralEPL, 90, []call{func() (any, error) {
			return ex.SetDerivativePositionCollateral(ctx, &DerivativePositionCollateralRequest{Symbol: "tBTCF0:USTF0", Collateral: 1})
		}}},
		{"derivativePositionCollateralLimits", derivativePositionCollateralLimitsEPL, 90, []call{func() (any, error) { return ex.GetDerivativePositionCollateralLimits(ctx, "tBTCF0:USTF0") }}},
		{"fundingOffers", fundingOffersEPL, 90, []call{func() (any, error) { return ex.GetActiveFundingOffers(ctx, "fUSD") }}},
		{"submitFundingOffer", submitFundingOfferEPL, 90, []call{func() (any, error) {
			return ex.SubmitFundingOffer(ctx, &SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: 100, Rate: 0.1, Period: 2})
		}}},
		{"cancelFundingOffer", cancelFundingOfferEPL, 90, []call{func() (any, error) { return ex.CancelFundingOffer(ctx, 1) }}},
		{"cancelAllFundingOffers", cancelAllFundingOffersEPL, 90, []call{func() (any, error) { return ex.CancelAllFundingOffers(ctx, currency.USD) }}},
		{"fundingClose", fundingCloseEPL, 90, []call{func() (any, error) { return ex.FundingClose(ctx, 1) }}},
		{"fundingAutoRenew", fundingAutoRenewEPL, 90, []call{func() (any, error) { return ex.FundingAutoRenew(ctx, &FundingAutoRenewRequest{Currency: currency.USD}) }}},
		{"keepFunding", keepFundingEPL, 90, []call{func() (any, error) {
			return ex.KeepFunding(ctx, &KeepFundingRequest{Type: KeepFundingTypeLoan, IDs: []uint64{1}})
		}}},
		{"fundingOffersHistory", fundingOffersHistoryEPL, 90, []call{func() (any, error) { return ex.GetFundingOffersHistory(ctx, &FundingOffersHistoryRequest{}) }}},
		{"fundingLoans", fundingLoansEPL, 90, []call{func() (any, error) { return ex.GetFundingLoans(ctx, "fUSD") }}},
		{"fundingLoansHistory", fundingLoansHistoryEPL, 90, []call{func() (any, error) { return ex.GetFundingLoansHistory(ctx, &FundingLoansHistoryRequest{}) }}},
		{"fundingCredits", fundingCreditsEPL, 90, []call{func() (any, error) { return ex.GetFundingCredits(ctx, "fUSD") }}},
		{"fundingCreditsHistory", fundingCreditsHistoryEPL, 90, []call{func() (any, error) { return ex.GetFundingCreditsHistory(ctx, &FundingCreditsHistoryRequest{}) }}},
		{"fundingTrades", fundingTradesEPL, 90, []call{func() (any, error) { return ex.GetAccountFundingTrades(ctx, &AccountFundingTradesRequest{}) }}},
		{"fundingInfo", fundingInfoEPL, 90, []call{func() (any, error) { return ex.GetFundingInfo(ctx, "fUSD") }}},
		{"userInfo", userInfoEPL, 90, []call{func() (any, error) { return ex.GetUserInfo(ctx) }}},
		{"summary", summaryEPL, 90, []call{func() (any, error) { return ex.GetAccountSummary(ctx) }}},
		{"loginHistory", loginHistoryEPL, 90, []call{func() (any, error) { return ex.GetLoginHistory(ctx, &LoginHistoryRequest{}) }}},
		{"keyPermissions", keyPermissionsEPL, 90, []call{func() (any, error) { return ex.GetKeyPermissions(ctx) }}},
		{"generateToken", generateTokenEPL, 10, []call{func() (any, error) { return ex.GenerateToken(ctx, &GenerateTokenRequest{}) }}},
		{"changelog", changelogEPL, 90, []call{func() (any, error) { return ex.GetChangelog(ctx, &ChangelogRequest{}) }}},
		{"transfer", transferEPL, 10, []call{func() (any, error) {
			return ex.TransferBetweenWallets(ctx, &TransferBetweenWalletsRequest{From: WalletTypeExchange, To: WalletTypeMargin, Currency: currency.USD, Amount: 1})
		}}},
		{"depositAddress", depositAddressEPL, 10, []call{func() (any, error) {
			return ex.RequestDepositAddress(ctx, &DepositAddressRequest{Wallet: WalletTypeExchange, Method: "bitcoin"})
		}}},
		{"depositAddressList", depositAddressListEPL, 10, []call{func() (any, error) {
			return ex.GetDepositAddressList(ctx, &DepositAddressListRequest{Method: "bitcoin"})
		}}},
		{"generateInvoice", generateInvoiceEPL, 10, []call{func() (any, error) { return ex.GenerateInvoice(ctx, 0.001) }}},
		{"lightningNetworkInvoicePayments", lightningNetworkInvoicePaymentsEPL, 10, []call{func() (any, error) { return ex.GetLightningNetworkInvoices(ctx, 0) }}},
		{"withdrawal", withdrawalEPL, 10, []call{func() (any, error) {
			return ex.RequestWithdrawal(ctx, &WithdrawalRequest{Wallet: WalletTypeExchange, Method: "bitcoin", Amount: 1, Address: "address"})
		}}},
		{"movements", movementsEPL, 90, []call{func() (any, error) { return ex.GetMovements(ctx, &MovementsRequest{}) }}},
		{"movementInfo", movementInfoEPL, 90, []call{func() (any, error) { return ex.GetMovementInfo(ctx, 1) }}},
		{"alertList", alertListEPL, 45, []call{func() (any, error) { return ex.GetAlertList(ctx) }}},
		{"alertSet", alertSetEPL, 90, []call{func() (any, error) { return ex.SetAlert(ctx, &SetAlertRequest{Symbol: "tBTCUSD", Price: 1}) }}},
		{"alertDelete", alertDeleteEPL, 90, []call{func() (any, error) { return ex.DeleteAlert(ctx, &DeleteAlertRequest{Symbol: "tBTCUSD", Price: 1}) }}},
		{"balanceAvailable", balanceAvailableEPL, 90, []call{func() (any, error) {
			return ex.GetBalanceAvailable(ctx, &BalanceAvailableRequest{Symbol: "tBTCUSD", Type: "EXCHANGE", Direction: 1, Rate: 1})
		}}},
		{"userSettingsWrite", userSettingsWriteEPL, 90, []call{func() (any, error) {
			return ex.WriteUserSettings(ctx, map[string]json.RawMessage{"api:key": json.RawMessage(`1`)})
		}}},
		{"userSettingsRead", userSettingsReadEPL, 90, []call{func() (any, error) { return ex.GetUserSettings(ctx, []string{"api:key"}) }}},
		{"userSettingsDelete", userSettingsDeleteEPL, 90, []call{func() (any, error) { return ex.DeleteUserSettings(ctx, []string{"api:key"}) }}},
		{"thalexDeposit", thalexDepositEPL, 10, []call{func() (any, error) {
			return ex.RequestThalexDeposit(ctx, &ThalexTransferRequest{Currency: currency.BTC, Amount: 1, TwoFactorToken: testThalexTwoFactorToken()})
		}}},
		{"thalexWithdrawal", thalexWithdrawalEPL, 10, []call{func() (any, error) {
			return ex.RequestThalexWithdrawal(ctx, &ThalexTransferRequest{Currency: currency.BTC, Amount: 1, TwoFactorToken: testThalexTwoFactorToken()})
		}}},
		{"thalexFreeTransferCount", thalexFreeTransferCountEPL, 10, []call{func() (any, error) { return ex.GetThalexFreeTransferCount(ctx) }}},
		{"fiatWithdrawal", fiatWithdrawalEPL, 10, []call{func() (any, error) {
			return ex.RequestFiatWithdrawal(ctx, &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: &withdraw.Request{Currency: currency.USD, Amount: 1}})
		}}},
		// Four dials every 15 seconds
		{"websocketAccount", websocketAccountEPL, 16, []call{func() (any, error) {
			test, err := ex.Websocket.CreateTestConnection(wsAccountConnection)
			if err != nil {
				return nil, err
			}
			conn := &dialledConnection{Connection: &scriptedConnection{Connection: test}}
			err = ex.wsOpenAccount(ctx, conn, &websocket.ConnectionSetup{})
			sent.Add(int64(len(conn.dialled)))
			return nil, err
		}}},
	}
	epls := make([]request.EndpointLimit, 0, len(rows))
	// Serial, as the cases share one exchange and read the shared rateLimits map, which the checks after them read too
	for _, tc := range rows {
		epls = append(epls, tc.epl)
		t.Run(tc.name, func(t *testing.T) {
			require.Containsf(t, limits, tc.epl, "rateLimits must define endpoint limit %d", tc.epl)
			assert.InDeltaf(t, tc.perMinute/60, float64(limits[tc.epl].Limit()), 1e-9, "rateLimits should refill endpoint limit %d at its documented rate", tc.epl)
			assert.Equalf(t, request.Weight(1), limits[tc.epl].Weight(), "rateLimits should weigh endpoint limit %d as one request", tc.epl)

			// With no other limit defined, a request that draws on another is refused rather than sent
			request.WithLimiter(request.RateLimitDefinitions{tc.epl: limits[tc.epl]})(ex.Requester)
			require.NotEmptyf(t, tc.calls, "endpoint limit %d must have a request that draws on it", tc.epl)
			for i, send := range tc.calls {
				before := sent.Load()
				_, err := send()
				assert.Equalf(t, before+1, sent.Load(), "call %d should draw on endpoint limit %d alone and send one request, not return %v", i+1, tc.epl, err)
			}
		})
	}
	assert.ElementsMatch(t, slices.Collect(maps.Keys(limits)), epls, "rateLimits should define a limit for every endpoint and no more")
	for a, limitA := range limits {
		for b, limitB := range limits {
			if a != b {
				assert.Falsef(t, limitA.SharesBudgetWith(limitB), "Endpoint limits %v and %v should not share a budget, as Bitfinex limits each endpoint separately", a, b)
			}
		}
	}
}

func TestRateLimitsAreSharedAcrossInstances(t *testing.T) {
	t.Parallel()
	first, second := new(Exchange), new(Exchange)
	first.SetDefaults()
	second.SetDefaults()
	firstLimits := first.Requester.GetRateLimiterDefinitions()
	secondLimits := second.Requester.GetRateLimiterDefinitions()
	require.Len(t, secondLimits, len(firstLimits), "both instances must define the same endpoints")
	for epl, limiter := range firstLimits {
		assert.Truef(t, limiter.SharesBudgetWith(secondLimits[epl]), "endpoint %d should draw on the same budget in both instances, as Bitfinex limits each IP", epl)
	}
}
