package hyperliquid

import (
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
