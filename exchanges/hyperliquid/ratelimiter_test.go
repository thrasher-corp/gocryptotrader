package hyperliquid

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"golang.org/x/time/rate"
)

// productionWebsocketRateLimit is the limiter websocket connections use outside mock tests, whose TestMain lifts it
var productionWebsocketRateLimit = websocketRateLimit

// setWebsocketRateLimit sets the limiter that websocket posts wait for, and that an exchange set up after it gives its
// connections, until the test ends, so a test that calls it cannot run in parallel
func setWebsocketRateLimit(t *testing.T, limit *request.RateLimiterWithWeight) {
	t.Helper()
	previous := websocketRateLimit
	websocketRateLimit = limit
	t.Cleanup(func() { websocketRateLimit = previous })
}

func TestRateLimits(t *testing.T) {
	t.Parallel()
	limits := rateLimits
	assert.Len(t, limits, 11+84+26, "rateLimits should define only the info, candle and action weights")
	// Info requests weigh 2, 20 or 60, and per-item requests one more per 20 items they can return
	for _, tc := range []struct {
		name   string
		epl    request.EndpointLimit
		weight request.Weight
	}{
		{name: "standard info", epl: infoStandardEPL, weight: 20},
		{name: "light info", epl: infoLightEPL, weight: 2},
		{name: "recent trades", epl: infoRecentTradesEPL, weight: 21},
		{name: "user role", epl: infoUserRoleEPL, weight: 60},
		{name: "historical orders", epl: infoHistoricalOrdersEPL, weight: 120},
		{name: "funding history", epl: infoFundingHistoryEPL, weight: 45},
		{name: "user ledger", epl: infoUserLedgerEPL, weight: 120},
		{name: "user fills", epl: infoUserFillsEPL, weight: 120},
		{name: "user funding", epl: infoUserFundingEPL, weight: 45},
		{name: "staking history", epl: infoStakingHistoryEPL, weight: 120},
		{name: "TWAP history", epl: infoTWAPHistoryEPL, weight: 120},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Containsf(t, limits, tc.epl, "rateLimits must define endpoint limit %d", tc.epl)
			assert.Equalf(t, tc.weight, limits[tc.epl].Weight(), "rateLimits should weigh endpoint limit %d", tc.epl)
		})
	}
	// Candle snapshots weigh 20 plus one per 60 candles, up to the 5000 most recent candles Hyperliquid serves
	for extraWeight := request.Weight(1); extraWeight <= 84; extraWeight++ {
		t.Run("candle weight "+strconv.FormatUint(uint64(20+extraWeight), 10), func(t *testing.T) {
			t.Parallel()
			epl := candleEPLBase + request.EndpointLimit(extraWeight)
			require.Containsf(t, limits, epl, "rateLimits must define candle endpoint limit %d", epl)
			assert.Equalf(t, 20+extraWeight, limits[epl].Weight(), "rateLimits should weigh candle endpoint limit %d", epl)
		})
	}
	// Actions weigh 1 plus one per 40 batched items, up to the 1000 item batch cap
	for extraWeight := range request.Weight(26) {
		t.Run("action weight "+strconv.FormatUint(uint64(1+extraWeight), 10), func(t *testing.T) {
			t.Parallel()
			epl := exchangeActionEPLBase + request.EndpointLimit(extraWeight)
			require.Containsf(t, limits, epl, "rateLimits must define action endpoint limit %d", epl)
			assert.Equalf(t, 1+extraWeight, limits[epl].Weight(), "rateLimits should weigh action endpoint limit %d", epl)
		})
	}

	t.Run("one budget", func(t *testing.T) {
		t.Parallel()
		budget := limits[infoStandardEPL]
		assert.Equal(t, rate.Every(time.Minute/1200), budget.Limit(), "rateLimits should admit the weight of 1200 a minute Hyperliquid allows an IP address")
		for epl, limit := range limits {
			assert.Truef(t, limit.SharesBudgetWith(budget), "rateLimits should draw endpoint limit %d on the shared budget", epl)
		}
	})

	first, second := new(Exchange), new(Exchange)
	first.SetDefaults()
	second.SetDefaults()
	assert.True(t, first.Requester.GetRateLimiterDefinitions()[infoStandardEPL].SharesBudgetWith(second.Requester.GetRateLimiterDefinitions()[infoStandardEPL]), "Exchange instances should share the IP budget")

	t.Run("websocket messages", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, request.Weight(1), productionWebsocketRateLimit.Weight(), "websocketRateLimit should count each message once")
		assert.Equal(t, rate.Every(time.Minute/2000), productionWebsocketRateLimit.Limit(), "websocketRateLimit should admit the 2000 messages a minute Hyperliquid allows an IP address")
	})
}

func TestInfoRequestLimits(t *testing.T) {
	t.Parallel()
	const user, coin = testAccountAddress, "BTC"
	start := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name  string
		limit request.EndpointLimit
		send  func(ctx context.Context, ex *Exchange)
		exp   []string
	}{
		{
			name: "standard info", limit: infoStandardEPL,
			send: func(ctx context.Context, ex *Exchange) {
				_, _ = ex.GetOpenOrders(ctx, user, "")
				_, _ = ex.GetFrontendOpenOrders(ctx, user, "")
				_, _ = ex.GetUserRateLimit(ctx, user)
				_, _ = ex.GetMaxBuilderFee(ctx, user, user)
				_, _ = ex.GetSubAccounts(ctx, user)
				_, _ = ex.GetVaultDetails(ctx, testVaultAddress, "")
				_, _ = ex.GetUserVaultEquities(ctx, user)
				_, _ = ex.GetPortfolio(ctx, user)
				_, _ = ex.GetReferral(ctx, user)
				_, _ = ex.GetUserFees(ctx, user)
				_, _ = ex.GetDelegations(ctx, user)
				_, _ = ex.GetDelegatorSummary(ctx, user)
				_, _ = ex.GetUserAbstraction(ctx, user)
				_, _ = ex.GetBorrowLendUserState(ctx, user)
				_, _ = ex.GetBorrowLendReserveState(ctx, 0)
				_, _ = ex.GetAllBorrowLendReserveStates(ctx)
				_, _ = ex.GetApprovedBuilders(ctx, user)
				_, _ = ex.GetGossipPriorityAuctionStatus(ctx)
				_, _ = ex.GetPerpetualDEXs(ctx)
				_, _ = ex.GetPerpetualMetadata(ctx, "")
				_, _ = ex.GetPerpetualMetadataAndAssetContexts(ctx, "")
				_, _ = ex.GetPredictedFundings(ctx)
				_, _ = ex.GetPerpetualsAtOpenInterestCap(ctx, "")
				_, _ = ex.GetPerpetualDeployAuctionStatus(ctx)
				_, _ = ex.GetActiveAssetData(ctx, user, coin)
				_, _ = ex.GetPerpetualDEXLimits(ctx, "xyz")
				_, _ = ex.GetPerpetualDEXStatus(ctx, "xyz")
				_, _ = ex.GetAllPerpetualMetadata(ctx)
				_, _ = ex.GetPerpetualAnnotation(ctx, coin)
				_, _ = ex.GetPerpetualCategories(ctx)
				_, _ = ex.GetPerpetualConciseAnnotations(ctx)
				_, _ = ex.GetUserStarState(ctx, user)
				_, _ = ex.GetSpotMetadata(ctx)
				_, _ = ex.GetSpotMetadataAndAssetContexts(ctx)
				_, _ = ex.GetSpotDeployState(ctx, user)
				_, _ = ex.GetSpotPairDeployAuctionStatus(ctx)
				_, _ = ex.GetTokenDetails(ctx, "0x0d01dc56dcaaca66ad901c959b4011ec")
				_, _ = ex.GetOutcomeMetadata(ctx)
				_, _ = ex.GetSettledOutcome(ctx, 1)
				_, _ = ex.GetOutcomeDeployerLimits(ctx, "venue")
				_, _ = ex.GetOutcomeTemplates(ctx)
			},
			exp: []string{
				"openOrders", "frontendOpenOrders", "userRateLimit", "maxBuilderFee", "subAccounts", "vaultDetails", "userVaultEquities", "portfolio", "referral",
				"userFees", "delegations", "delegatorSummary", "userAbstraction", "borrowLendUserState", "borrowLendReserveState", "allBorrowLendReserveStates",
				"approvedBuilders", "gossipPriorityAuctionStatus", "perpDexs", "meta", "metaAndAssetCtxs", "predictedFundings", "perpsAtOpenInterestCap",
				"perpDeployAuctionStatus", "activeAssetData", "perpDexLimits", "perpDexStatus", "allPerpMetas", "perpAnnotation", "perpCategories",
				"perpConciseAnnotations", "userStarState", "spotMeta", "spotMetaAndAssetCtxs", "spotDeployState", "spotPairDeployAuctionStatus", "tokenDetails",
				"outcomeMeta", "settledOutcome", "outcomeDeployerLimits", "outcomeTemplates",
			},
		},
		{
			name: "light info", limit: infoLightEPL,
			send: func(ctx context.Context, ex *Exchange) {
				_, _ = ex.GetAllMids(ctx, "")
				_, _ = ex.GetOrderStatus(ctx, &OrderStatusRequest{User: user, OrderID: 1})
				_, _ = ex.GetL2Book(ctx, &L2BookRequest{Coin: coin})
				_, _ = ex.GetExchangeStatus(ctx)
				_, _ = ex.GetClearinghouseState(ctx, user, "")
				_, _ = ex.GetSpotClearinghouseState(ctx, user)
			},
			exp: []string{"allMids", "orderStatus", "l2Book", "exchangeStatus", "clearinghouseState", "spotClearinghouseState"},
		},
		{
			name: "recent trades", limit: infoRecentTradesEPL,
			send: func(ctx context.Context, ex *Exchange) { _, _ = ex.GetRecentTradesForCoin(ctx, coin) },
			exp:  []string{"recentTrades"},
		},
		{
			name: "user role", limit: infoUserRoleEPL,
			send: func(ctx context.Context, ex *Exchange) { _, _ = ex.GetUserRole(ctx, user) },
			exp:  []string{"userRole"},
		},
		{
			name: "historical orders", limit: infoHistoricalOrdersEPL,
			send: func(ctx context.Context, ex *Exchange) { _, _ = ex.GetHistoricalOrders(ctx, user) },
			exp:  []string{"historicalOrders"},
		},
		{
			name: "funding history", limit: infoFundingHistoryEPL,
			send: func(ctx context.Context, ex *Exchange) {
				_, _ = ex.GetFundingHistory(ctx, &FundingHistoryRequest{Coin: coin, StartTime: start})
			},
			exp: []string{"fundingHistory"},
		},
		{
			name: "user ledger", limit: infoUserLedgerEPL,
			send: func(ctx context.Context, ex *Exchange) {
				_, _ = ex.GetUserNonFundingLedgerUpdates(ctx, &UserNonFundingLedgerUpdatesRequest{User: user, StartTime: start})
			},
			exp: []string{"userNonFundingLedgerUpdates"},
		},
		{
			name: "user fills", limit: infoUserFillsEPL,
			send: func(ctx context.Context, ex *Exchange) {
				_, _ = ex.GetUserFills(ctx, user, false)
				_, _ = ex.GetUserFillsByTime(ctx, &UserFillsByTimeRequest{User: user, StartTime: start})
				_, _ = ex.GetUserTWAPSliceFills(ctx, user)
				_, _ = ex.GetUserTWAPSliceFillsByTime(ctx, &UserTWAPSliceFillsByTimeRequest{User: user, StartTime: start})
			},
			exp: []string{"userFills", "userFillsByTime", "userTwapSliceFills", "userTwapSliceFillsByTime"},
		},
		{
			name: "user funding", limit: infoUserFundingEPL,
			send: func(ctx context.Context, ex *Exchange) {
				_, _ = ex.GetUserFunding(ctx, &UserFundingRequest{User: user, StartTime: start})
			},
			exp: []string{"userFunding"},
		},
		{
			name: "staking history", limit: infoStakingHistoryEPL,
			send: func(ctx context.Context, ex *Exchange) {
				_, _ = ex.GetDelegatorHistory(ctx, user)
				_, _ = ex.GetDelegatorRewards(ctx, user)
			},
			exp: []string{"delegatorHistory", "delegatorRewards"},
		},
		{
			name: "TWAP history", limit: infoTWAPHistoryEPL,
			send: func(ctx context.Context, ex *Exchange) { _, _ = ex.GetTWAPHistory(ctx, user) },
			exp:  []string{"twapHistory"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var sent []string
			ex := newInfoAnswerExchange(t, func(body *InfoRequest) string {
				sent = append(sent, body.Type)
				return "null"
			})
			// A request drawing on any other limit fails unsent
			request.WithLimiter(request.RateLimitDefinitions{tc.limit: rateLimits[tc.limit]})(ex.Requester)
			tc.send(t.Context(), ex)
			assert.Equal(t, tc.exp, sent, "Each info request should draw on its own rate limit")
		})
	}
}

func TestCandleEndpointLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		count uint64
		exp   request.EndpointLimit
	}{
		{count: 0, exp: 1},
		{count: 1, exp: 1},
		{count: 60, exp: 1},
		{count: 61, exp: 2},
		{count: maximumCandleCount, exp: 84},
		{count: maximumCandleCount + 1, exp: 84},
		{count: 5041, exp: 84},
	} {
		t.Run(strconv.FormatUint(tc.count, 10), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, candleEPLBase+tc.exp, candleEndpointLimit(tc.count), "candleEndpointLimit should weigh %d candles", tc.count)
		})
	}
}

func TestExchangeActionEndpointLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		batchLength uint64
		exp         request.EndpointLimit
	}{
		{batchLength: 0, exp: 0},
		{batchLength: 1, exp: 0},
		{batchLength: 39, exp: 0},
		{batchLength: 40, exp: 1},
		{batchLength: 79, exp: 1},
		{batchLength: maximumActionBatchSize, exp: 25},
		{batchLength: maximumActionBatchSize + 1, exp: 25},
	} {
		t.Run(strconv.FormatUint(tc.batchLength, 10), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exchangeActionEPLBase+tc.exp, exchangeActionEndpointLimit(tc.batchLength), "exchangeActionEndpointLimit should weigh a batch of %d", tc.batchLength)
		})
	}
}

func TestCandleCount(t *testing.T) {
	t.Parallel()
	// Counts as Hyperliquid returned them live for BTC, which trades throughout: every candle overlapping the range, on a
	// grid from the Unix epoch, which puts 1w candles on Thursdays and 3d and 30 day 1M candles on epoch days divisible by
	// three and 30
	hour := time.Date(2026, 10, 23, 5, 0, 0, 0, time.UTC)
	week := time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC)
	month := time.Unix(20370*24*60*60, 0).UTC()
	for _, tc := range []struct {
		name       string
		start, end time.Time
		interval   kline.Interval
		exp        uint64
	}{
		{name: "an aligned range", start: hour, end: hour.Add(40 * time.Minute), interval: kline.OneMin, exp: 41},
		{name: "a range starting within a candle", start: hour.Add(30 * time.Second), end: hour.Add(40 * time.Minute), interval: kline.OneMin, exp: 41},
		{name: "a range ending within a candle", start: hour, end: hour.Add(40*time.Minute + 20*time.Second), interval: kline.OneMin, exp: 41},
		{name: "a range ending a millisecond short", start: hour, end: hour.Add(40*time.Minute - time.Millisecond), interval: kline.OneMin, exp: 40},
		{name: "weeks from a Thursday", start: week, end: week.Add(8 * 7 * 24 * time.Hour), interval: kline.OneWeek, exp: 9},
		{name: "weeks from a Monday", start: week.Add(4 * 24 * time.Hour), end: week.Add(8 * 7 * 24 * time.Hour), interval: kline.OneWeek, exp: 9},
		{name: "30 day months", start: month.Add(24 * time.Hour), end: month.Add(6 * 30 * 24 * time.Hour), interval: kline.OneMonth, exp: 7},
		{name: "a single instant", start: hour, end: hour, interval: kline.OneHour, exp: 1},
		{name: "an end before the start", start: hour, end: hour.Add(-3 * time.Hour), interval: kline.OneHour, exp: 0},
		{name: "no interval", start: hour, end: hour.Add(time.Hour), exp: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, candleCount(tc.start, tc.end, tc.interval), "candleCount should count the candles of %s", tc.name)
		})
	}
}
