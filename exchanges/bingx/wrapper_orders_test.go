package bingx

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

const (
	wrapperHedgeModeReply  = `{"code":0,"data":{"dualSidePosition":"true"}}`
	wrapperOneWayModeReply = `{"code":0,"data":{"dualSidePosition":"false"}}`
)

func TestPositionModeCacheGet(t *testing.T) {
	t.Parallel()
	var c positionModeCache
	_, ok, generation := c.get("a")
	assert.False(t, ok, "get should report an account without a cached mode")
	assert.Zero(t, generation, "get should start an account at the first generation")
	c.set("a", generation, true)
	hedgeMode, ok, _ := c.get("a")
	require.True(t, ok, "get must return the mode set")
	assert.True(t, hedgeMode, "get should return the hedge mode set")
	c.forget("a")
	_, _, generation = c.get("a")
	assert.Equal(t, uint64(1), generation, "get should return the generation a lookup started now keeps its mode at")
}

func TestPositionModeCacheSet(t *testing.T) {
	t.Parallel()
	var c positionModeCache
	_, _, generation := c.get("a")
	c.forget("a")
	c.set("a", generation, false)
	_, ok, _ := c.get("a")
	assert.False(t, ok, "set should drop a mode looked up before the account's mode was forgotten")
	_, _, generation = c.get("a")
	c.set("a", generation, false)
	hedgeMode, ok, _ := c.get("a")
	assert.True(t, ok, "set should keep a mode looked up since the account's mode was forgotten")
	assert.False(t, hedgeMode, "set should keep the one-way mode")
}

func TestPositionModeCacheForget(t *testing.T) {
	t.Parallel()
	var c positionModeCache
	c.forget("a")
	_, _, generation := c.get("a")
	c.set("a", generation, true)
	c.set("b", 0, true)
	c.forget("a")
	_, ok, generation := c.get("a")
	assert.False(t, ok, "forget should drop the account's mode")
	assert.Equal(t, uint64(2), generation, "forget should advance the account's generation")
	_, ok, _ = c.get("b")
	assert.True(t, ok, "forget should keep other accounts' modes")
}

// testOrderModificationHolders returns the count of modifications holding or waiting for the lock of each order
func testOrderModificationHolders(l *orderModificationLocks) map[orderModificationKey]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	holders := make(map[orderModificationKey]int, len(l.locks))
	for k, entry := range l.locks {
		holders[k] = entry.holders
	}
	return holders
}

func TestOrderModificationLocksLock(t *testing.T) {
	t.Parallel()
	held := orderModificationKey{account: "a", asset: asset.Spot, orderID: 11}
	t.Run("same order", func(t *testing.T) {
		t.Parallel()
		var l orderModificationLocks
		unlock, err := l.lock(t.Context(), held)
		require.NoError(t, err, "lock must not error")
		type result struct {
			unlock func()
			err    error
		}
		acquired := make(chan result, 1)
		go func() {
			second, err := l.lock(t.Context(), held)
			acquired <- result{second, err}
		}()
		require.Eventually(t, func() bool { return testOrderModificationHolders(&l)[held] == 2 }, 5*time.Second, time.Millisecond, "lock must count a modification waiting for the order's lock")
		select {
		case <-acquired:
			require.FailNow(t, "lock must wait while another modification holds the order's lock")
		default:
		}
		unlock()
		var second result
		select {
		case second = <-acquired:
		case <-time.After(10 * time.Second):
			require.FailNow(t, "lock must return once the order's lock is released")
		}
		require.NoError(t, second.err, "lock must not error once the order's lock is released")
		assert.Equal(t, map[orderModificationKey]int{held: 1}, testOrderModificationHolders(&l), "lock should count only the modification left holding the order's lock")
		second.unlock()
		assert.Empty(t, testOrderModificationHolders(&l), "lock should drop an order's entry once its last holder releases it")
	})

	for _, tc := range []struct {
		name  string
		other orderModificationKey
	}{
		{name: "another account", other: orderModificationKey{account: "b", asset: asset.Spot, orderID: 11}},
		{name: "another asset", other: orderModificationKey{account: "a", asset: asset.USDTMarginedFutures, orderID: 11}},
		{name: "another order ID", other: orderModificationKey{account: "a", asset: asset.Spot, orderID: 12}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var l orderModificationLocks
			unlock, err := l.lock(t.Context(), held)
			require.NoError(t, err, "lock must not error")
			defer unlock()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			otherUnlock, err := l.lock(ctx, tc.other)
			require.NoError(t, err, "lock must not wait for another order's lock")
			assert.Equal(t, map[orderModificationKey]int{held: 1, tc.other: 1}, testOrderModificationHolders(&l), "lock should keep each order's lock apart")
			otherUnlock()
			assert.Equal(t, map[orderModificationKey]int{held: 1}, testOrderModificationHolders(&l), "lock should drop the other order's entry once it is released")
		})
	}

	t.Run("context ends while waiting", func(t *testing.T) {
		t.Parallel()
		var l orderModificationLocks
		unlock, err := l.lock(t.Context(), held)
		require.NoError(t, err, "lock must not error")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		testWaitFor(t, "a wait whose context has ended", func() { _, err = l.lock(ctx, held) })
		assert.ErrorIs(t, err, context.Canceled, "lock should return the context's error when it ends while waiting")
		assert.Equal(t, map[orderModificationKey]int{held: 1}, testOrderModificationHolders(&l), "lock should stop counting a modification that gave up waiting")
		unlock()
		assert.Empty(t, testOrderModificationHolders(&l), "lock should drop an order's entry once its last holder releases it")
	})
}

func TestCredentialsContext(t *testing.T) {
	t.Parallel()
	ex, _ := wrapperTestServer(t, map[string][]string{})
	ctx, err := ex.credentialsContext(t.Context())
	require.NoError(t, err, "credentialsContext must not error")
	ex.SetCredentials(&accounts.Credentials{Key: "second-key", Secret: "second-secret"})
	creds, err := ex.GetCredentials(ctx)
	require.NoError(t, err, "GetCredentials must not error")
	assert.Equal(t, testAPIKey, creds.Key, "credentialsContext should keep the credentials ctx named although the default credentials change")
	contextCreds := &accounts.Credentials{Key: "context-key", Secret: "context-secret"}
	ctx, err = ex.credentialsContext(accounts.DeployCredentialsToContext(t.Context(), contextCreds))
	require.NoError(t, err, "credentialsContext must not error for context credentials")
	creds, err = ex.GetCredentials(ctx)
	require.NoError(t, err, "GetCredentials must not error")
	assert.Equal(t, contextCreds.Key, creds.Key, "credentialsContext should keep the context's own credentials")
	ex.SetCredentials(&accounts.Credentials{})
	_, err = ex.credentialsContext(t.Context())
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "credentialsContext should return the credentials error")
}

func TestProductAccount(t *testing.T) { //nolint:tparallel // the cases share the exchange whose endpoint and credentials the test changes after them
	t.Parallel()
	ex, _ := wrapperTestServer(t, map[string][]string{})
	for _, ePath := range []exchange.URL{exchange.RestUSDTMargined, exchange.RestCoinMargined} {
		t.Run(ePath.String(), func(t *testing.T) {
			endpoint, err := ex.API.Endpoints.GetURL(ePath)
			require.NoErrorf(t, err, "GetURL must not error for %s", ePath)
			account, err := ex.productAccount(t.Context(), ePath)
			require.NoErrorf(t, err, "productAccount must not error for %s", ePath)
			assert.Equalf(t, endpoint+" "+testAPIKey, account, "productAccount should key the %s account by endpoint and API key", ePath)
		})
	}
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestCoinMargined.String(), "https://coin-margined.example"), "SetRunningURL must not error")
	account, err := ex.productAccount(t.Context(), exchange.RestCoinMargined)
	require.NoError(t, err, "productAccount must not error")
	assert.Equal(t, "https://coin-margined.example "+testAPIKey, account, "productAccount should key the account by the product's own endpoint")
	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-key", Secret: "other-secret"})
	account, err = ex.productAccount(ctx, exchange.RestCoinMargined)
	require.NoError(t, err, "productAccount must not error")
	assert.Equal(t, "https://coin-margined.example other-key", account, "productAccount should key the context's account by its own API key")
	withoutEndpoints, _ := wrapperTestServer(t, map[string][]string{})
	withoutEndpoints.API.Endpoints = withoutEndpoints.NewEndpoints()
	_, err = withoutEndpoints.productAccount(t.Context(), exchange.RestUSDTMargined)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "productAccount should return the endpoint lookup's error")
	ex.SetCredentials(&accounts.Credentials{})
	_, err = ex.productAccount(t.Context(), exchange.RestUSDTMargined)
	assert.Error(t, err, "productAccount should return the credentials error")
}

func TestSwapHedgeMode(t *testing.T) { //nolint:tparallel // the calls share the exchange's cached mode, which the test counts after them
	t.Parallel()
	ex, requests := wrapperTestServer(t, map[string][]string{
		"GET /openApi/swap/v1/positionSide/dual": {wrapperHedgeModeReply, wrapperOneWayModeReply, `{"code":100500,"msg":"busy"}`},
	})
	for _, name := range []string{"first call", "second call"} {
		t.Run(name, func(t *testing.T) {
			hedgeMode, err := ex.swapHedgeMode(t.Context())
			require.NoError(t, err, "swapHedgeMode must not error")
			assert.True(t, hedgeMode, "swapHedgeMode should return hedge mode")
		})
	}
	assert.Len(t, requests(), 1, "swapHedgeMode should look the mode up once and then keep it")
	ex.forgetSwapPositionMode(t.Context())
	hedgeMode, err := ex.swapHedgeMode(t.Context())
	require.NoError(t, err, "swapHedgeMode must not error")
	assert.False(t, hedgeMode, "swapHedgeMode should look the mode up again once forgotten")
	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-key", Secret: testAPISecret})
	_, err = ex.swapHedgeMode(ctx)
	assert.ErrorIs(t, err, errAPIResponse, "swapHedgeMode should return another account's lookup error")
	ex.SetCredentials(&accounts.Credentials{})
	_, err = ex.swapHedgeMode(t.Context())
	assert.Error(t, err, "swapHedgeMode should return the credentials error")
	assert.Len(t, requests(), 3, "swapHedgeMode should look up each account's mode")
}

func TestForgetSwapPositionMode(t *testing.T) {
	t.Parallel()
	ex, requests := wrapperTestServer(t, map[string][]string{
		"GET /openApi/swap/v1/positionSide/dual": {wrapperHedgeModeReply, wrapperHedgeModeReply},
	})
	_, err := ex.swapHedgeMode(t.Context())
	require.NoError(t, err, "swapHedgeMode must not error")
	ex.forgetSwapPositionMode(t.Context())
	_, err = ex.swapHedgeMode(t.Context())
	require.NoError(t, err, "swapHedgeMode must not error")
	assert.Len(t, requests(), 2, "forgetSwapPositionMode should make the next order look the mode up")
	ex.SetCredentials(&accounts.Credentials{})
	assert.NotPanics(t, func() { ex.forgetSwapPositionMode(t.Context()) }, "forgetSwapPositionMode should ignore a context without credentials")
}

func TestCoinMarginedHedgeMode(t *testing.T) {
	t.Parallel()
	ex, requests := wrapperTestServer(t, map[string][]string{})
	hedgeMode, err := ex.coinMarginedHedgeMode(t.Context())
	require.NoError(t, err, "coinMarginedHedgeMode must not error")
	assert.True(t, hedgeMode, "coinMarginedHedgeMode should take an account to be in hedge mode until BingX refuses an order")
	ex.recordCoinMarginedPositionMode(t.Context(), false)
	hedgeMode, err = ex.coinMarginedHedgeMode(t.Context())
	require.NoError(t, err, "coinMarginedHedgeMode must not error")
	assert.False(t, hedgeMode, "coinMarginedHedgeMode should return the mode recorded for the account")
	hedgeMode, err = ex.coinMarginedHedgeMode(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-key", Secret: "other-secret"}))
	require.NoError(t, err, "coinMarginedHedgeMode must not error")
	assert.True(t, hedgeMode, "coinMarginedHedgeMode should keep each account's mode apart")
	assert.Empty(t, requests(), "coinMarginedHedgeMode should not query BingX, which offers no coin-M position mode query")
	ex.SetCredentials(&accounts.Credentials{})
	_, err = ex.coinMarginedHedgeMode(t.Context())
	assert.Error(t, err, "coinMarginedHedgeMode should return the credentials error")
}

func TestRecordCoinMarginedPositionMode(t *testing.T) { //nolint:tparallel // each step records over the mode the step before recorded
	t.Parallel()
	ex, _ := wrapperTestServer(t, map[string][]string{})
	for _, tc := range []struct {
		name      string
		hedgeMode bool
	}{
		{"one-way mode", false},
		{"hedge mode", true},
		{"one-way mode again", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex.recordCoinMarginedPositionMode(t.Context(), tc.hedgeMode)
			recorded, err := ex.coinMarginedHedgeMode(t.Context())
			require.NoError(t, err, "coinMarginedHedgeMode must not error")
			assert.Equalf(t, tc.hedgeMode, recorded, "recordCoinMarginedPositionMode should record hedge mode %t", tc.hedgeMode)
		})
	}
	account, err := ex.productAccount(t.Context(), exchange.RestUSDTMargined)
	require.NoError(t, err, "productAccount must not error")
	_, cached, _ := ex.positionModes.get(account)
	assert.False(t, cached, "recordCoinMarginedPositionMode should leave the USDT-M mode alone")
	ex.SetCredentials(&accounts.Credentials{})
	assert.NotPanics(t, func() { ex.recordCoinMarginedPositionMode(t.Context(), false) }, "recordCoinMarginedPositionMode should ignore a context without credentials")
}

func TestPerpetualPositionSide(t *testing.T) { //nolint:tparallel // the cases on each exchange share its one position mode reply
	t.Parallel()
	hedge, _ := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v1/positionSide/dual": {wrapperHedgeModeReply}})
	oneWay, _ := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v1/positionSide/dual": {wrapperOneWayModeReply}})
	coinMarginedOneWay, _ := wrapperTestServer(t, map[string][]string{})
	coinMarginedOneWay.recordCoinMarginedPositionMode(t.Context(), false)
	for _, tc := range []struct {
		name          string
		ex            *Exchange
		a             asset.Item
		side          order.Side
		reduceOnly    bool
		expSide       PositionSide
		expReduceOnly bool
	}{
		{"hedge mode USDT-M buy", hedge, asset.USDTMarginedFutures, order.Buy, false, PositionSideLong, false},
		{"hedge mode USDT-M short", hedge, asset.USDTMarginedFutures, order.Short, false, PositionSideShort, false},
		{"hedge mode USDT-M reduce only sell", hedge, asset.USDTMarginedFutures, order.Sell, true, PositionSideLong, false},
		{"hedge mode USDT-M reduce only long", hedge, asset.USDTMarginedFutures, order.Long, true, PositionSideShort, false},
		{"one-way mode USDT-M buy", oneWay, asset.USDTMarginedFutures, order.Buy, false, PositionSideBoth, false},
		{"one-way mode USDT-M reduce only sell", oneWay, asset.USDTMarginedFutures, order.Sell, true, PositionSideBoth, true},
		{"hedge mode USDC-M sell", hedge, asset.USDCMarginedFutures, order.Sell, false, PositionSideShort, false},
		{"one-way mode USDC-M buy", oneWay, asset.USDCMarginedFutures, order.Buy, false, PositionSideBoth, false},
		{"coin-M buy without a recorded mode", oneWay, asset.CoinMarginedFutures, order.Buy, false, PositionSideLong, false},
		{"coin-M reduce only buy without a recorded mode", oneWay, asset.CoinMarginedFutures, order.Buy, true, PositionSideShort, false},
		{"one-way mode coin-M buy", coinMarginedOneWay, asset.CoinMarginedFutures, order.Buy, false, PositionSideBoth, false},
		{"one-way mode coin-M reduce only sell", coinMarginedOneWay, asset.CoinMarginedFutures, order.Sell, true, PositionSideBoth, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			side, reduceOnly, err := tc.ex.perpetualPositionSide(t.Context(), tc.a, tc.side, tc.reduceOnly)
			require.NoErrorf(t, err, "perpetualPositionSide must not error for %s %s", tc.a, tc.side)
			assert.Equalf(t, tc.expSide, side, "perpetualPositionSide should place a %s %s order with reduce only %t on %s", tc.a, tc.side, tc.reduceOnly, tc.expSide)
			assert.Equalf(t, tc.expReduceOnly, reduceOnly, "perpetualPositionSide should send reduce only %t for a %s %s order", tc.expReduceOnly, tc.a, tc.side)
		})
	}
	failing, _ := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v1/positionSide/dual": {`{"code":100500,"msg":"busy"}`}})
	_, _, err := failing.perpetualPositionSide(t.Context(), asset.USDTMarginedFutures, order.Buy, false)
	assert.ErrorIs(t, err, errAPIResponse, "perpetualPositionSide should return the position mode lookup's error")
	failing.SetCredentials(&accounts.Credentials{})
	_, _, err = failing.perpetualPositionSide(t.Context(), asset.CoinMarginedFutures, order.Buy, false)
	assert.Error(t, err, "perpetualPositionSide should return the coin-M credentials error")
}

func TestHedgePositionSide(t *testing.T) {
	t.Parallel()
	assert.Equal(t, PositionSideLong, hedgePositionSide(order.Buy, false), "hedgePositionSide should open a long position with a buy")
	assert.Equal(t, PositionSideShort, hedgePositionSide(order.Sell, false), "hedgePositionSide should open a short position with a sell")
	assert.Equal(t, PositionSideShort, hedgePositionSide(order.Buy, true), "hedgePositionSide should close a short position with a reduce only buy")
	assert.Equal(t, PositionSideLong, hedgePositionSide(order.Sell, true), "hedgePositionSide should close a long position with a reduce only sell")
}

func TestIsPositionModeRejection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		exp  bool
	}{
		{"invalid LONG position side", &APIError{Code: 109400, Message: "positionSide: LONG is invalid"}, true},
		{"reduce only refused in hedge mode", &APIError{Code: 109400, Message: "Reduce Only order is not allowed in hedge mode"}, true},
		{"position side not matching the mode", &APIError{Code: 109400, Message: "the position side does not match the position mode"}, true},
		{"wrapped reduce only refusal", fmt.Errorf("error placing order: %w", &APIError{Code: 109400, Message: "reduceOnly is invalid"}), true},
		{"other invalid parameters", &APIError{Code: 109400, Message: "Invalid parameters"}, false},
		{"position side with another code", &APIError{Code: 101204, Message: "positionSide insufficient margin"}, false},
		{"other error naming the position side", errors.New("positionSide"), false},
		{"no error", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isPositionModeRejection(tc.err), "isPositionModeRejection should report %v as %t", tc.err, tc.exp)
		})
	}
}

func TestParseOrderID(t *testing.T) {
	t.Parallel()
	id, err := parseOrderID("")
	require.NoError(t, err, "parseOrderID must not error for an empty ID")
	assert.Zero(t, id, "parseOrderID should read an empty ID as none")
	id, err = parseOrderID("1736012449498123456")
	require.NoError(t, err, "parseOrderID must not error")
	assert.Equal(t, uint64(1736012449498123456), id, "parseOrderID should read the whole ID")
	for _, orderID := range []string{"abc", "-1", "1.5"} {
		t.Run(orderID, func(t *testing.T) {
			t.Parallel()
			_, err := parseOrderID(orderID)
			assert.ErrorIsf(t, err, errInvalidOrderID, "parseOrderID should reject %q", orderID)
		})
	}
}

func TestAveragePrice(t *testing.T) {
	t.Parallel()
	// beyondPrecision is positive as a float but below the udecimal_on backend's 19 decimal places
	const beyondPrecision = 1e-20
	beyondPrecisionAverage := 0.0
	if decimal.MustFromFloat(beyondPrecision).IsPositive() {
		beyondPrecisionAverage = 1
	}
	for _, tc := range []struct {
		name            string
		quote, executed types.Number
		exp             float64
	}{
		{name: "quote over executed", quote: 21, executed: 2, exp: 10.5},
		{name: "decimal arithmetic", quote: 0.3, executed: 0.1, exp: 3},
		{name: "price below a billionth", quote: 0.652, executed: 3000000000, exp: 0.652 / 3000000000},
		{name: "nothing executed", quote: 21},
		{name: "negative executed quantity", quote: 21, executed: -2},
		{name: "executed quantity beyond the decimal backend's precision", quote: beyondPrecision, executed: beyondPrecision, exp: beyondPrecisionAverage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, averagePrice(tc.quote, tc.executed), "averagePrice should return the float nearest to the quote over the executed quantity as decimals, and 0 when that quantity is not positive")
		})
	}
}

func TestRemainingAmount(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 0.2, remainingAmount(0.3, 0.1), "remainingAmount should subtract in decimal arithmetic")
	assert.Equal(t, 4.8, remainingAmount(5.9, 1.1), "remainingAmount should subtract in decimal arithmetic")
	assert.Zero(t, remainingAmount(1, 2), "remainingAmount should not go below zero")
}

func TestParseLeverage(t *testing.T) {
	t.Parallel()
	for leverage, exp := range map[string]float64{"20X": 20, "15x": 15, "3": 3, "": 0} {
		t.Run(cmp.Or(leverage, "empty"), func(t *testing.T) {
			t.Parallel()
			got, err := parseLeverage(leverage)
			require.NoErrorf(t, err, "parseLeverage must not error for %q", leverage)
			assert.Equalf(t, exp, got, "parseLeverage should read %q", leverage)
		})
	}
	t.Run("not a number", func(t *testing.T) {
		t.Parallel()
		_, err := parseLeverage("highX")
		assert.ErrorIs(t, err, errInvalidOrderLeverage, "parseLeverage should reject text that is not a number")
	})
}

func TestLogOrderIssue(t *testing.T) {
	t.Parallel()
	assert.NotPanics(t, func() { e.logOrderIssue(asset.Spot, "1", errInvalidOrderID) }, "logOrderIssue should log the issue")
}

// setOtherSettings sets an order's other fields, beside which a setting SubmitOrder refuses still has to be refused
func setOtherSettings(s *order.Submit) {
	s.TimeInForce, s.Leverage, s.ClientOrderID, s.ClientID = order.GoodTillCancel, 1, "c1", "client"
	s.Amount, s.QuoteAmount, s.StopDirection = 1, 10, order.StopUp
	s.AutoBorrow, s.AutoRepay, s.RFQDisabled, s.RetrieveFees, s.RetrieveFeeDelay = true, true, true, true, time.Second
	s.TrackingMode, s.TrackingValue, s.LimitTrackingMode, s.LimitTrackingValue = order.Distance, 1, order.Distance, 1
	if s.AssetType == asset.Spot {
		s.MarginType = margin.NoMargin
	} else {
		s.ReduceOnly, s.TriggerPriceType = true, order.MarkPrice
	}
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	_, err := e.SubmitOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrSubmissionIsNil, "SubmitOrder must reject a nil submission")
	submission := &order.Submit{Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 1}
	_, err = e.SubmitOrder(t.Context(), submission)
	require.ErrorIs(t, err, order.ErrAmountMustBeSet, "SubmitOrder must take a spot market buy in the quote currency")
	submission = &order.Submit{Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 1, Leverage: 5}
	_, err = e.SubmitOrder(t.Context(), submission)
	require.ErrorIs(t, err, order.ErrSubmitLeverageNotSupported, "SubmitOrder must refuse a leverage")
	submission = &order.Submit{Exchange: e.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Futures, Side: order.Buy, Type: order.Market, Amount: 1}
	_, err = e.SubmitOrder(t.Context(), submission)
	require.ErrorIs(t, err, asset.ErrNotSupported, "SubmitOrder must reject an unsupported asset")

	t.Run("recorded", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		if !mockTests || ex.HTTPRecording {
			t.Skip("the recorded orders are documented examples, which are not placed live")
		}
		for _, tc := range []struct {
			submission *order.Submit
			orderID    string
			status     order.Status
			remaining  float64
		}{
			{&order.Submit{Pair: currency.NewPairWithDelimiter("NEMS", "USDT", currency.DashDelimiter), AssetType: asset.Spot, Side: order.Sell, Type: order.Limit, Price: 0.1557, Amount: 115, TimeInForce: order.GoodTillCancel}, "1735963671248581000", order.Pending, 115},
			{&order.Submit{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Limit, Price: 50000, Amount: 0.001, TimeInForce: order.GoodTillCancel}, "1735950529123455000", order.New, 0.001},
			// Coin-M placement replies report no execution
			{&order.Submit{Pair: currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter), AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Limit, Price: 10000, Amount: 1, TimeInForce: order.PostOnly}, "1802706634360750000", order.New, 0},
		} {
			// The cases share the exchange, so they run in order
			t.Run(tc.submission.AssetType.String(), func(t *testing.T) {
				tc.submission.Exchange = ex.Name
				resp, err := ex.SubmitOrder(t.Context(), tc.submission)
				require.NoErrorf(t, err, "SubmitOrder must not error for %s", tc.submission.AssetType)
				assert.Equalf(t, tc.orderID, resp.OrderID, "SubmitOrder should return the %s order's ID", tc.submission.AssetType)
				assert.Equalf(t, tc.status, resp.Status, "SubmitOrder should return the %s order's status", tc.submission.AssetType)
				assert.Equalf(t, tc.remaining, resp.RemainingAmount, "SubmitOrder should report the %s order's unfilled amount", tc.submission.AssetType)
				if tc.submission.AssetType == asset.Spot {
					assert.Equal(t, time.UnixMilli(1702720966528), resp.Date, "SubmitOrder should date the spot order by its placement")
				}
			})
		}
	})

	t.Run(asset.USDCMarginedFutures.String(), func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v1/positionSide/dual": {wrapperOneWayModeReply},
			"POST /openApi/swap/v2/trade/order":      {`{"code":0,"data":{"order":{"symbol":"BTC-USDC","orderId":9,"side":"BUY","positionSide":"BOTH","type":"MARKET"}}}`},
		})
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter), AssetType: asset.USDCMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 1})
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, "9", resp.OrderID, "SubmitOrder should return the USDC-M order's ID")
		assert.Equal(t, asset.USDCMarginedFutures, resp.AssetType, "SubmitOrder should return a USDC-M order as USDC-M")
		got := requests()
		require.Len(t, got, 2, "SubmitOrder must look the position mode up and place the order")
		assert.Equal(t, "/openApi/swap/v2/trade/order", got[1].path, "SubmitOrder should place a USDC-M order through the USDT-M Perp Futures API")
		assert.Equal(t, "BTC-USDC", got[1].params.Get("symbol"), "SubmitOrder should place the USDC-M order on its symbol")
		assert.Equal(t, "BOTH", got[1].params.Get("positionSide"), "SubmitOrder should place a USDC-M order in the position mode USDT-M shares")
	})

	t.Run("resolved type", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"POST /openApi/spot/v1/trade/order": {`{"code":0,"data":{"symbol":"BTC-USDT","orderId":1,"transactTime":1700000000000,"origQty":"1","executedQty":"0","status":"NEW","type":"TAKE_STOP_LIMIT","side":"BUY"}}`},
		})
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Stop, Price: 10, TriggerPrice: 9, Amount: 1})
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, order.StopLimit, resp.Type, "SubmitOrder should report a priced stop order as a stop limit order")
		assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "side": {"BUY"}, "type": {"TAKE_STOP_LIMIT"}, "price": {"10"}, "stopPrice": {"9"}, "quantity": {"1"}}, requests()[0].params, "SubmitOrder should place a priced stop order as a TAKE_STOP_LIMIT order")
	})

	t.Run("bare stops and take profits with an invalid price", func(t *testing.T) {
		t.Parallel()
		const refusal = `{"code":100400,"msg":"invalid parameter"}`
		for _, tc := range []struct {
			a         asset.Item
			pair      currency.Pair
			orderType order.Type
			placed    OrderType
		}{
			{asset.Spot, currency.NewBTCUSDT(), order.Stop, OrderTypeTakeStopLimit},
			{asset.USDTMarginedFutures, currency.NewBTCUSDT(), order.Stop, OrderTypeStop},
			{asset.USDTMarginedFutures, currency.NewBTCUSDT(), order.TakeProfit, OrderTypeTakeProfit},
			{asset.CoinMarginedFutures, currency.NewBTCUSD(), order.Stop, OrderTypeStop},
			{asset.CoinMarginedFutures, currency.NewBTCUSD(), order.TakeProfit, OrderTypeTakeProfit},
		} {
			t.Run(fmt.Sprintf("%s %s", tc.a, tc.orderType), func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{
					"POST /openApi/spot/v1/trade/order":      {refusal},
					"GET /openApi/swap/v1/positionSide/dual": {wrapperOneWayModeReply},
					"POST /openApi/swap/v2/trade/order":      {refusal},
					"POST /openApi/cswap/v2/trade/order":     {refusal},
				})
				s := &order.Submit{Exchange: ex.Name, Pair: tc.pair, AssetType: tc.a, Side: order.Sell, Type: tc.orderType, Price: -10, TriggerPrice: 9, Amount: 1}
				_, err := ex.SubmitOrder(t.Context(), s)
				require.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder, "SubmitOrder must refuse a negative price")
				require.Empty(t, requests(), "SubmitOrder must send nothing for a negative price")
				s.Price = math.NaN()
				_, err = ex.SubmitOrder(t.Context(), s)
				require.ErrorIs(t, err, errAPIResponse, "SubmitOrder must return BingX's refusal of a NaN price")
				got := requests()
				require.NotEmpty(t, got, "SubmitOrder must send a NaN price on")
				sent := got[len(got)-1].params
				assert.Equal(t, string(tc.placed), sent.Get("type"), "SubmitOrder should place the limit form of an order with a price")
				assert.Equal(t, "NaN", sent.Get("price"), "SubmitOrder should leave a NaN price for BingX to refuse")
			})
		}
	})

	t.Run("credentials changing during the submission", func(t *testing.T) {
		t.Parallel()
		const positionModeRefusal = `{"code":109400,"msg":"In the one-way mode, the 'PositionSide' field can only be set to BOTH."}`
		for _, tc := range []struct {
			name       string
			submission order.Submit
			routes     map[string][]string
			requests   int
		}{
			{
				name:       "USDT-M",
				submission: order.Submit{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 1},
				routes: map[string][]string{
					"GET /openApi/swap/v1/positionSide/dual": {wrapperCredentialsChange + wrapperHedgeModeReply, wrapperOneWayModeReply},
					"POST /openApi/swap/v2/trade/order":      {wrapperCredentialsChange + positionModeRefusal, `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":7,"side":"BUY","positionSide":"BOTH","type":"MARKET"}}}`},
				},
				requests: 4,
			},
			{
				name:       "coin-M",
				submission: order.Submit{Pair: currency.NewBTCUSD(), AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 1},
				routes: map[string][]string{
					"POST /openApi/cswap/v2/trade/order": {wrapperCredentialsChange + positionModeRefusal, `{"code":0,"data":{"order":{"orderId":"8","symbol":"BTC-USD","side":"BUY","type":"MARKET","quantity":1}}}`},
				},
				requests: 2,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, tc.routes)
				s := tc.submission
				s.Exchange = ex.Name
				_, err := ex.SubmitOrder(t.Context(), &s)
				require.NoError(t, err, "SubmitOrder must place the order once more after a refusal for its position mode")
				got := requests()
				require.Lenf(t, got, tc.requests, "SubmitOrder must send each %s request", tc.name)
				for _, r := range got {
					assert.Equalf(t, testAPIKey, r.apiKey, "SubmitOrder should send %s %s for the account it started with", r.method, r.path)
				}
			})
		}
	})

	t.Run("margin types and reduce only", func(t *testing.T) {
		t.Parallel()
		replies := map[asset.Item]map[string][]string{
			asset.Spot: {"POST /openApi/spot/v1/trade/order": {`{"code":0,"data":{"symbol":"BTC-USDT","orderId":1,"transactTime":1700000000000,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY"}}`}},
			asset.USDTMarginedFutures: {
				"GET /openApi/swap/v1/positionSide/dual": {wrapperHedgeModeReply},
				"POST /openApi/swap/v2/trade/order":      {`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":2,"side":"BUY","positionSide":"LONG","type":"LIMIT","status":"NEW"}}}`},
			},
			asset.CoinMarginedFutures: {"POST /openApi/cswap/v2/trade/order": {`{"code":0,"data":{"order":{"orderId":"3","symbol":"BTC-USD","side":"BUY","type":"LIMIT","quantity":1}}}`}},
		}
		pairs := map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSDT(), asset.USDTMarginedFutures: currency.NewBTCUSDT(), asset.CoinMarginedFutures: currency.NewBTCUSD()}
		for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
			for _, mt := range []margin.Type{margin.Unset, margin.Isolated, margin.Multi, margin.NoMargin, margin.SpotIsolated, margin.Unknown} {
				for _, reduceOnly := range []bool{false, true} {
					for _, orderType := range []order.Type{order.Limit, order.Market, order.StopLimit} {
						for _, side := range []order.Side{order.Buy, order.Sell} {
							t.Run(fmt.Sprintf("%s %s %s %s reduce only %t", a, side, orderType, mt, reduceOnly), func(t *testing.T) {
								t.Parallel()
								var exp error
								switch {
								case mt != margin.Unset && (a != asset.Spot || mt != margin.NoMargin):
									exp = margin.ErrMarginTypeUnsupported
								case reduceOnly && a == asset.Spot:
									exp = errSpotReduceOnly
								}
								routes := make(map[string][]string)
								if exp == nil {
									maps.Copy(routes, replies[a])
								}
								ex, requests := wrapperTestServer(t, routes)
								s := &order.Submit{Exchange: ex.Name, Pair: pairs[a], AssetType: a, Side: side, Type: orderType, Price: 10, Amount: 1, MarginType: mt, ReduceOnly: reduceOnly}
								switch orderType {
								case order.Market:
									s.Price = 0
									if a == asset.Spot && side == order.Buy {
										s.Amount, s.QuoteAmount = 0, 10
									}
								case order.StopLimit:
									s.TriggerPrice = 9
								}
								_, err := ex.SubmitOrder(t.Context(), s)
								if exp != nil {
									assert.ErrorIs(t, err, exp, "SubmitOrder should refuse what the order cannot carry")
									assert.Empty(t, requests(), "SubmitOrder should send nothing for an order it refuses")
									return
								}
								require.NoError(t, err, "SubmitOrder must place the order")
								assert.NotEmpty(t, requests(), "SubmitOrder should place the order")
							})
						}
					}
				}
			}
		}
	})

	t.Run("risk management modes and trigger price types", func(t *testing.T) {
		t.Parallel()
		replies := map[asset.Item]map[string][]string{
			asset.Spot: {"POST /openApi/spot/v1/trade/order": {`{"code":0,"data":{"symbol":"BTC-USDT","orderId":1,"transactTime":1700000000000,"origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY"}}`}},
			asset.USDTMarginedFutures: {
				"GET /openApi/swap/v1/positionSide/dual": {wrapperHedgeModeReply},
				"POST /openApi/swap/v2/trade/order":      {`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":2,"side":"BUY","positionSide":"LONG","type":"LIMIT","status":"NEW"}}}`},
			},
			asset.CoinMarginedFutures: {"POST /openApi/cswap/v2/trade/order": {`{"code":0,"data":{"order":{"orderId":"3","symbol":"BTC-USD","side":"BUY","type":"LIMIT","quantity":1}}}`}},
		}
		pairs := map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSDT(), asset.USDTMarginedFutures: currency.NewBTCUSDT(), asset.CoinMarginedFutures: currency.NewBTCUSD()}
		modes := map[string]order.RiskManagementModes{
			"none":                      {},
			"take profit":               {TakeProfit: order.RiskManagement{Enabled: true, TriggerPriceType: order.MarkPrice, Price: 120}},
			"stop loss price":           {StopLoss: order.RiskManagement{Price: 90}},
			"stop entry limit price":    {StopEntry: order.RiskManagement{LimitPrice: 91}},
			"stop loss order type":      {StopLoss: order.RiskManagement{OrderType: order.Limit}},
			"take profit price type":    {TakeProfit: order.RiskManagement{TriggerPriceType: order.IndexPrice}},
			"take profit and stop loss": {Mode: "full", TakeProfit: order.RiskManagement{Enabled: true, Price: 120}, StopLoss: order.RiskManagement{Enabled: true, Price: 90}},
			"mode alone":                {Mode: "partial"},
		}
		for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
			for name, modes := range modes {
				for _, priceType := range []order.PriceType{order.LastPrice, order.MarkPrice, order.IndexPrice, order.UnknownPriceType} {
					for _, orderType := range []order.Type{order.Limit, order.StopLimit} {
						t.Run(fmt.Sprintf("%s %s %s %s", a, orderType, name, priceType), func(t *testing.T) {
							t.Parallel()
							var exp error
							switch {
							case name != "none":
								exp = errRiskManagementUnsupported
							case a == asset.Spot && priceType != order.LastPrice:
								exp = errSpotTriggerPriceType
							case orderType == order.StopLimit && priceType == order.UnknownPriceType:
								exp = order.ErrUnknownPriceType
							}
							routes := make(map[string][]string)
							if exp == nil {
								maps.Copy(routes, replies[a])
							}
							ex, requests := wrapperTestServer(t, routes)
							s := &order.Submit{Exchange: ex.Name, Pair: pairs[a], AssetType: a, Side: order.Buy, Type: orderType, Price: 10, Amount: 1, TriggerPriceType: priceType, RiskManagementModes: modes}
							if orderType == order.StopLimit {
								s.TriggerPrice = 9
							}
							_, err := ex.SubmitOrder(t.Context(), s)
							if exp != nil {
								assert.ErrorIs(t, err, exp, "SubmitOrder should refuse what the order cannot carry")
								if exp != order.ErrUnknownPriceType {
									assert.Empty(t, requests(), "SubmitOrder should send nothing for an order it refuses")
								}
								return
							}
							require.NoError(t, err, "SubmitOrder must place the order")
							assert.NotEmpty(t, requests(), "SubmitOrder should place the order")
						})
					}
				}
			}
		}
	})

	t.Run("slippage tolerances, end times and trigger prices", func(t *testing.T) {
		t.Parallel()
		pairs := map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSDT(), asset.USDTMarginedFutures: currency.NewBTCUSDT(), asset.USDCMarginedFutures: testUSDCMarginedPair, asset.CoinMarginedFutures: currency.NewBTCUSD()}
		for a, pair := range pairs {
			for _, tc := range []struct {
				name string
				s    order.Submit
				err  error
			}{
				{"limit order's slippage tolerance", order.Submit{Type: order.Limit, Price: 10, SlippageTolerance: 0.005}, errSlippageToleranceUnsupported},
				{"market order's slippage tolerance", order.Submit{Type: order.Market, SlippageTolerance: 0.01}, errSlippageToleranceUnsupported},
				{"slippage tolerance of a market order by quote amount", order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 10, SlippageTolerance: 0.01}, errSlippageToleranceUnsupported},
				{"stop market order's slippage tolerance", order.Submit{Type: order.StopMarket, TriggerPrice: 9, SlippageTolerance: 0.01}, errSlippageToleranceUnsupported},
				{"trailing stop's slippage tolerance", order.Submit{Type: order.TrailingStop, TrackingMode: order.Distance, TrackingValue: 1, SlippageTolerance: 0.01}, errSlippageToleranceUnsupported},
				{"take profit's slippage tolerance", order.Submit{Type: order.TakeProfit, Price: 10, TriggerPrice: 9, SlippageTolerance: 0.01}, errSlippageToleranceUnsupported},
				{"limit order's end time", order.Submit{Type: order.Limit, Price: 10, EndTime: time.UnixMilli(1700000000000)}, errEndTimeUnsupported},
				{"stop limit order's end time", order.Submit{Type: order.StopLimit, Price: 10, TriggerPrice: 9, EndTime: time.UnixMilli(1700000000000)}, errEndTimeUnsupported},
				{"take profit's end time", order.Submit{Type: order.TakeProfit, Price: 10, TriggerPrice: 9, EndTime: time.UnixMilli(1700000000000)}, errEndTimeUnsupported},
				{"market order's end time an hour away", order.Submit{Type: order.Market, EndTime: time.Now().Add(time.Hour)}, errEndTimeUnsupported},
				{"end time of a market order by quote amount", order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 10, EndTime: time.UnixMilli(1700000000000)}, errEndTimeUnsupported},
				{"limit order's trigger price", order.Submit{Type: order.Limit, Price: 10, TriggerPrice: 9}, errOrderTriggerPrice},
				{"market order's trigger price", order.Submit{Type: order.Market, TriggerPrice: 9}, errOrderTriggerPrice},
				{"trigger price of a market order with a price", order.Submit{Type: order.Market, Price: 10, TriggerPrice: 9}, errOrderTriggerPrice},
				{"trigger price of a market order by quote amount", order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 10, TriggerPrice: 9}, errOrderTriggerPrice},
			} {
				for _, others := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s %s, other settings %t", a, tc.name, others), func(t *testing.T) {
						t.Parallel()
						ex, requests := wrapperTestServer(t, map[string][]string{})
						s := tc.s
						s.Exchange, s.Pair, s.AssetType, s.Side = ex.Name, pair, a, cmp.Or(s.Side, order.Sell)
						if s.QuoteAmount == 0 {
							s.Amount = 1
						}
						if others {
							setOtherSettings(&s)
						}
						_, err := ex.SubmitOrder(t.Context(), &s)
						assert.ErrorIs(t, err, tc.err, "SubmitOrder should refuse a setting the order does not take")
						assert.Empty(t, requests(), "SubmitOrder should send nothing for an order it refuses")
					})
				}
			}
		}
	})

	t.Run("stop directions", func(t *testing.T) {
		t.Parallel()
		replies := map[asset.Item]map[string][]string{
			asset.Spot: {"POST /openApi/spot/v1/trade/order": {wrapperSpotPlacedReply}},
			asset.USDTMarginedFutures: {
				"GET /openApi/swap/v1/positionSide/dual": {wrapperHedgeModeReply},
				"POST /openApi/swap/v2/trade/order":      {wrapperSwapPlacedReply("STOP_MARKET", "")},
			},
			asset.CoinMarginedFutures: {"POST /openApi/cswap/v2/trade/order": {`{"code":0,"data":{"order":{"orderId":"3","symbol":"BTC-USD","side":"SELL","type":"STOP_MARKET","quantity":1}}}`}},
		}
		replies[asset.USDCMarginedFutures] = replies[asset.USDTMarginedFutures]
		pairs := map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSDT(), asset.USDTMarginedFutures: currency.NewBTCUSDT(), asset.USDCMarginedFutures: testUSDCMarginedPair, asset.CoinMarginedFutures: currency.NewBTCUSD()}
		for a, pair := range pairs {
			for _, tc := range []struct {
				side      order.Side
				orderType order.Type
				price     float64
				direction order.StopDirection
				err       error // On a perpetual, as a spot stop takes either direction
			}{
				{order.Sell, order.Stop, 0, order.StopUp, errStopDirectionUnsupported},
				{order.Ask, order.StopLimit, 10, order.StopUp, errStopDirectionUnsupported},
				{order.Short, order.StopMarket, 0, order.StopUp, errStopDirectionUnsupported},
				{order.Sell, order.StopMarket, 10, order.StopUp, errStopDirectionUnsupported},
				{order.Buy, order.TakeProfit, 10, order.StopUp, errStopDirectionUnsupported},
				{order.Long, order.TakeProfitMarket, 0, order.StopUp, errStopDirectionUnsupported},
				{order.Buy, order.TakeProfitMarket, 10, order.StopUp, errStopDirectionUnsupported},
				{order.Bid, order.TakeProfit, 0, order.StopUp, errStopDirectionUnsupported},
				{order.Buy, order.TakeProfitLimit, 10, order.StopUp, order.ErrUnsupportedOrderType},
				{order.Sell, order.Bracket, 10, order.StopUp, order.ErrUnsupportedOrderType},
				{order.Buy, order.Stop, 0, order.StopUp, nil},
				{order.Sell, order.TakeProfit, 10, order.StopUp, nil},
				{order.Sell, order.TakeProfitMarket, 0, order.StopUp, nil},
				{order.Sell, order.Stop, 0, order.StopDown, nil},
				{order.Buy, order.TakeProfit, 10, order.StopDown, nil},
				{order.Sell, order.Limit, 10, order.StopUp, nil},
			} {
				if a == asset.Spot && tc.orderType.Is(order.TakeProfit) {
					continue // Refused for its type
				}
				for _, priceType := range []order.PriceType{order.UnknownPriceType, order.LastPrice, order.MarkPrice, order.IndexPrice} {
					name := fmt.Sprintf("%s %s %s at %v, up %t", a, tc.side, tc.orderType, tc.price, tc.direction)
					others := priceType != order.UnknownPriceType
					if others {
						if a == asset.Spot || tc.err == nil {
							continue // Only refusals are repeated beside other settings
						}
						name += " beside other settings and " + priceType.String()
					}
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						ex, requests := wrapperTestServer(t, maps.Clone(replies[a]))
						s := &order.Submit{Exchange: ex.Name, Pair: pair, AssetType: a, Side: tc.side, Type: tc.orderType, Price: tc.price, Amount: 1, StopDirection: tc.direction}
						if tc.orderType != order.Limit {
							s.TriggerPrice = 9
						}
						if others {
							setOtherSettings(s)
							s.TriggerPriceType = priceType
						}
						_, err := ex.SubmitOrder(t.Context(), s)
						if a != asset.Spot && tc.err != nil {
							assert.ErrorIs(t, err, tc.err, "SubmitOrder should refuse a rise for an order triggered as the price falls, and an unsupported type for its type")
							assert.Empty(t, requests(), "SubmitOrder should send nothing for an order it refuses")
							return
						}
						require.NoError(t, err, "SubmitOrder must place the order")
						assert.NotEmpty(t, requests(), "SubmitOrder should place the order")
					})
				}
			}
		}
	})

	t.Run("perpetual order without credentials", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{})
		ex.SetCredentials(&accounts.Credentials{})
		_, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 1})
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "SubmitOrder should return the credentials error")
		assert.Empty(t, requests(), "SubmitOrder should send nothing without credentials")
	})
}

func TestSpotOrderRequest(t *testing.T) {
	t.Parallel()
	pair := currency.NewBTCUSDT()
	for _, tc := range []struct {
		name string
		s    *order.Submit
		exp  *PlaceSpotOrderRequest
	}{
		{"market buy", &order.Submit{Pair: pair, Side: order.Buy, Type: order.Market, Amount: 1, QuoteAmount: 100}, &PlaceSpotOrderRequest{Symbol: pair, Side: SideBuy, Type: OrderTypeMarket, QuoteOrderQuantity: 100}},
		{"market sell", &order.Submit{Pair: pair, Side: order.Sell, Type: order.Market, Amount: 2}, &PlaceSpotOrderRequest{Symbol: pair, Side: SideSell, Type: OrderTypeMarket, Quantity: 2}},
		{"limit", &order.Submit{Pair: pair, Side: order.Buy, Type: order.Limit, Price: 10, Amount: 2, ClientOrderID: "c1", TimeInForce: order.ImmediateOrCancel}, &PlaceSpotOrderRequest{Symbol: pair, Side: SideBuy, Type: OrderTypeLimit, Price: 10, Quantity: 2, NewClientOrderID: "c1", TimeInForce: TimeInForceImmediateOrCancel}},
		{"limit in quote", &order.Submit{Pair: pair, Side: order.Buy, Type: order.Limit, Price: 10, QuoteAmount: 50}, &PlaceSpotOrderRequest{Symbol: pair, Side: SideBuy, Type: OrderTypeLimit, Price: 10, QuoteOrderQuantity: 50}},
		{"limit sell in quote", &order.Submit{Pair: pair, Side: order.Sell, Type: order.Limit, Price: 10, QuoteAmount: 50}, &PlaceSpotOrderRequest{Symbol: pair, Side: SideSell, Type: OrderTypeLimit, Price: 10, QuoteOrderQuantity: 50}},
		{"limit in both", &order.Submit{Pair: pair, Side: order.Buy, Type: order.Limit, Price: 10, Amount: 2, QuoteAmount: 50}, &PlaceSpotOrderRequest{Symbol: pair, Side: SideBuy, Type: OrderTypeLimit, Price: 10, Quantity: 2}},
		{"stop limit", &order.Submit{Pair: pair, Side: order.Sell, Type: order.StopLimit, Price: 8, TriggerPrice: 9, Amount: 1}, &PlaceSpotOrderRequest{Symbol: pair, Side: SideSell, Type: OrderTypeTakeStopLimit, Price: 8, StopPrice: 9, Quantity: 1}},
		{"stop market", &order.Submit{Pair: pair, Side: order.Sell, Type: order.StopMarket, Price: 8, TriggerPrice: 9, Amount: 1}, &PlaceSpotOrderRequest{Symbol: pair, Side: SideSell, Type: OrderTypeTakeStopMarket, StopPrice: 9, Quantity: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req, err := spotOrderRequest(tc.s)
			require.NoError(t, err, "spotOrderRequest must not error")
			assert.Equal(t, tc.exp, req, "spotOrderRequest should build the order BingX takes")
		})
	}
	for _, tc := range []struct {
		name string
		s    *order.Submit
		err  error
	}{
		{"side", &order.Submit{Pair: pair, Side: order.AnySide, Type: order.Limit, Price: 1, Amount: 1}, order.ErrSideIsInvalid},
		{"type", &order.Submit{Pair: pair, Side: order.Buy, Type: order.TakeProfit, Price: 1, Amount: 1}, order.ErrUnsupportedOrderType},
		{"time in force", &order.Submit{Pair: pair, Side: order.Buy, Type: order.Limit, Price: 1, Amount: 1, TimeInForce: order.GoodTillDay}, order.ErrUnsupportedTimeInForce},
		{"price", &order.Submit{Pair: pair, Side: order.Buy, Type: order.StopLimit, TriggerPrice: 1, Amount: 1}, order.ErrPriceMustBeSetIfLimitOrder},
		{"trigger", &order.Submit{Pair: pair, Side: order.Buy, Type: order.StopMarket, Amount: 1}, errTriggerPriceRequired},
		{"amount", &order.Submit{Pair: pair, Side: order.Buy, Type: order.StopMarket, TriggerPrice: 1, QuoteAmount: 1}, order.ErrAmountIsInvalid},
		{"amount beside a quote amount", &order.Submit{Pair: pair, Side: order.Buy, Type: order.Limit, Price: 1, Amount: math.NaN(), QuoteAmount: 1}, order.ErrAmountIsInvalid},
	} {
		// Serial, so the parallel cases above run after the refusals and show anything a refusal leaves behind
		t.Run("invalid "+tc.name, func(t *testing.T) {
			_, err := spotOrderRequest(tc.s)
			assert.ErrorIsf(t, err, tc.err, "spotOrderRequest should reject an order with an invalid %s", tc.name)
		})
	}
}

func TestSubmitSpotOrder(t *testing.T) {
	t.Parallel()
	ex, requests := wrapperTestServer(t, map[string][]string{
		"POST /openApi/spot/v1/trade/order": {
			`{"code":0,"data":{"symbol":"BTC-USDT","orderId":11,"transactTime":1700000000000,"origQty":"2","executedQty":"2","cummulativeQuoteQty":"5","status":"FILLED","type":"MARKET","side":"SELL","clientOrderID":"c11"}}`,
			`{"code":0,"data":{"symbol":"BTC-USDT","orderId":12,"transactTime":1700000000000,"origQty":"2","executedQty":"0","status":"ODD","type":"LIMIT","side":"BUY"}}`,
			`{"code":100500,"msg":"busy"}`,
		},
	})
	resp, err := ex.submitSpotOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Market, Amount: 2, ClientOrderID: "c11"})
	require.NoError(t, err, "submitSpotOrder must not error")
	assert.Equal(t, "11", resp.OrderID, "submitSpotOrder should return the order ID")
	assert.Equal(t, "c11", resp.ClientOrderID, "submitSpotOrder should return the client order ID")
	assert.Equal(t, order.New, resp.Status, "submitSpotOrder should report an order filled at placement as new")
	assert.Equal(t, time.UnixMilli(1700000000000), resp.Date, "submitSpotOrder should date the order by its placement")
	assert.Equal(t, resp.Date, resp.LastUpdated, "submitSpotOrder should report the order updated at its placement")
	assert.Equal(t, 5.0, resp.Cost, "submitSpotOrder should report the quote spent")
	assert.Equal(t, 2.5, resp.AverageExecutedPrice, "submitSpotOrder should report the average price")
	assert.Zero(t, resp.RemainingAmount, "submitSpotOrder should report nothing left of a filled order")
	assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"2"}, "newClientOrderId": {"c11"}}, requests()[0].params, "submitSpotOrder should place the order")

	resp, err = ex.submitSpotOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 1, Amount: 2})
	require.NoError(t, err, "submitSpotOrder must not error for a status it cannot convert")
	assert.Equal(t, order.New, resp.Status, "submitSpotOrder should keep the submission's status for one it cannot convert")
	assert.Equal(t, 2.0, resp.RemainingAmount, "submitSpotOrder should report the unfilled amount")

	_, err = ex.submitSpotOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 1, Amount: 2})
	assert.ErrorIs(t, err, errAPIResponse, "submitSpotOrder should return the request's error")
	_, err = ex.submitSpotOrder(t.Context(), &order.Submit{Pair: currency.NewBTCUSDT(), Side: order.AnySide, Type: order.Limit, Price: 1, Amount: 2})
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "submitSpotOrder should return the order's error")

	t.Run("market order statuses", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, fields string
			exp          order.Status
		}{
			{"no status", `,"executedQty":"0"`, order.New},
			{"an unrecognised status", `,"executedQty":"0","status":"WAITING"`, order.New},
			{"a partial fill", `,"executedQty":"1","status":"PARTIALLY_FILLED"`, order.PartiallyFilled},
			{"a cancellation", `,"executedQty":"0","status":"CANCELED"`, order.Cancelled},
		} {
			ex, _ := wrapperTestServer(t, map[string][]string{
				"POST /openApi/spot/v1/trade/order": {`{"code":0,"data":{"symbol":"BTC-USDT","orderId":13,"transactTime":1700000000000,"origQty":"2","type":"MARKET","side":"SELL"` + tc.fields + `}}`},
			})
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				resp, err := ex.submitSpotOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Market, Amount: 2})
				require.NoErrorf(t, err, "submitSpotOrder must not error for a reply with %s", tc.name)
				assert.Equalf(t, tc.exp, resp.Status, "submitSpotOrder should report a market order's status for a reply with %s", tc.name)
			})
		}
	})

	t.Run("sized in the quote currency", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			s         *order.Submit
			reply     string
			amount    float64
			remaining float64
			average   float64
			status    order.Status
		}{
			{
				name:   "filled market buy",
				s:      &order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100},
				reply:  `"origQty":"0.002","executedQty":"0.002","cummulativeQuoteQty":"100","status":"FILLED","type":"MARKET"`,
				amount: 0.002, average: 50000, status: order.New,
			},
			{
				name:   "market buy with an amount it does not trade",
				s:      &order.Submit{Side: order.Buy, Type: order.Market, Amount: 1, QuoteAmount: 100},
				reply:  `"origQty":"0.002","executedQty":"0.002","cummulativeQuoteQty":"100","status":"FILLED","type":"MARKET"`,
				amount: 0.002, average: 50000, status: order.New,
			},
			{
				name:   "reply without an original quantity",
				s:      &order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100},
				reply:  `"origQty":"0","executedQty":"0.002","cummulativeQuoteQty":"100","status":"FILLED","type":"MARKET"`,
				amount: 0.002, average: 50000, status: order.New,
			},
			{
				name:   "resting limit buy",
				s:      &order.Submit{Side: order.Buy, Type: order.Limit, Price: 10, QuoteAmount: 50},
				reply:  `"origQty":"5","executedQty":"0","status":"PENDING","type":"LIMIT"`,
				amount: 5, remaining: 5, status: order.Pending,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{
					"POST /openApi/spot/v1/trade/order": {`{"code":0,"data":{"symbol":"BTC-USDT","orderId":13,"transactTime":1700000000000,` + tc.reply + `,"side":"BUY"}}`},
				})
				tc.s.Exchange, tc.s.Pair, tc.s.AssetType = ex.Name, currency.NewBTCUSDT(), asset.Spot
				resp, err := ex.submitSpotOrder(t.Context(), tc.s)
				require.NoError(t, err, "submitSpotOrder must not error")
				assert.Empty(t, requests()[0].params.Get("quantity"), "submitSpotOrder should size the order in the quote currency")
				assert.Equal(t, tc.amount, resp.Amount, "submitSpotOrder should report the base amount the reply gives")
				assert.Equal(t, tc.remaining, resp.RemainingAmount, "submitSpotOrder should report the unfilled amount")
				assert.Equal(t, tc.average, resp.AverageExecutedPrice, "submitSpotOrder should report the average price")
				assert.Equal(t, tc.status, resp.Status, "submitSpotOrder should report an order filled at placement as new, for the order store to settle")
			})
		}
	})

	t.Run("executed quantity beyond the decimal backend's precision", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{
			"POST /openApi/spot/v1/trade/order": {`{"code":0,"data":{"symbol":"BTC-USDT","orderId":14,"transactTime":1700000000000,"origQty":"1","executedQty":"0.00000000000000000001","cummulativeQuoteQty":"0.00000000000000000001","status":"PARTIALLY_FILLED","type":"LIMIT","side":"BUY"}}`},
		})
		var resp *order.SubmitResponse
		assert.NotPanics(t, func() {
			var err error
			resp, err = ex.submitSpotOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 1, Amount: 1})
			assert.NoError(t, err, "submitSpotOrder should not error")
		}, "submitSpotOrder should not divide by an executed quantity the decimal backend holds as zero")
		require.NotNil(t, resp, "submitSpotOrder must return a response")
		assert.Equal(t, averagePrice(1e-20, 1e-20), resp.AverageExecutedPrice, "submitSpotOrder should take averagePrice's average")
	})

	t.Run("average in decimal arithmetic", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{
			"POST /openApi/spot/v1/trade/order": {`{"code":0,"data":{"symbol":"BTC-USDT","orderId":15,"transactTime":1700000000000,"origQty":"0.1","executedQty":"0.1","cummulativeQuoteQty":"0.3","status":"FILLED","type":"MARKET","side":"SELL"}}`},
		})
		resp, err := ex.submitSpotOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Sell, Type: order.Market, Amount: 0.1})
		require.NoError(t, err, "submitSpotOrder must not error")
		assert.Equal(t, 3.0, resp.AverageExecutedPrice, "submitSpotOrder should divide the quote spent by the executed quantity in decimal arithmetic")
	})

	t.Run("values more precise than the symbol takes", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                              string
			submission                        order.Submit
			reply                             string
			price, amount, trigger, remaining float64
		}{
			{
				name:       "limit order",
				submission: order.Submit{Type: order.Limit, Price: 68412.369, Amount: 0.01234567},
				reply:      `"price":"68412.36","stopPrice":"0","origQty":"0.012345","executedQty":"0.002345","cummulativeQuoteQty":"160.4","status":"PARTIALLY_FILLED","type":"LIMIT"`,
				price:      68412.36, amount: 0.012345, remaining: 0.01,
			},
			{
				name:       "stop limit order",
				submission: order.Submit{Type: order.StopLimit, Price: 68412.369, TriggerPrice: 68500.119, Amount: 0.01234567},
				reply:      `"price":"68412.36","stopPrice":"68500.11","origQty":"0.012345","executedQty":"0","status":"NEW","type":"TAKE_STOP_LIMIT"`,
				price:      68412.36, amount: 0.012345, trigger: 68500.11, remaining: 0.012345,
			},
			{
				name:       "market order whose reply gives its execution price",
				submission: order.Submit{Type: order.Market, Amount: 0.01234567},
				reply:      `"price":"68400","stopPrice":"0","origQty":"0.012345","executedQty":"0.012345","cummulativeQuoteQty":"844.398","status":"FILLED","type":"MARKET"`,
				amount:     0.012345,
			},
			{
				name:       "reply without them",
				submission: order.Submit{Type: order.StopLimit, Price: 68412.369, TriggerPrice: 68500.119, Amount: 0.01234567},
				reply:      `"status":"NEW","type":"TAKE_STOP_LIMIT"`,
				price:      68412.369, amount: 0.01234567, trigger: 68500.119, remaining: 0.01234567,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := wrapperTestServer(t, map[string][]string{
					"POST /openApi/spot/v1/trade/order": {`{"code":0,"data":{"symbol":"BTC-USDT","orderId":16,"transactTime":1700000000000,"side":"SELL",` + tc.reply + `}}`},
				})
				s := tc.submission
				s.Exchange, s.Pair, s.AssetType, s.Side = ex.Name, currency.NewBTCUSDT(), asset.Spot, order.Sell
				resp, err := ex.submitSpotOrder(t.Context(), &s)
				require.NoError(t, err, "submitSpotOrder must not error")
				assert.Equal(t, tc.price, resp.Price, "submitSpotOrder should report the price placed")
				assert.Equal(t, tc.amount, resp.Amount, "submitSpotOrder should report the amount placed")
				assert.Equal(t, tc.trigger, resp.TriggerPrice, "submitSpotOrder should report the trigger price placed")
				assert.Equal(t, tc.remaining, resp.RemainingAmount, "submitSpotOrder should report what is left of the amount placed")
			})
		}
	})
}

func TestReportPlacedValues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                   string
		orderType              OrderType
		price, amount, trigger float64
		exp                    order.SubmitResponse
	}{
		{name: "limit order", orderType: OrderTypeLimit, price: 9, amount: 1, trigger: 19, exp: order.SubmitResponse{Price: 9, Amount: 1, TriggerPrice: 20}},
		{name: "stop limit order", orderType: OrderTypeStop, price: 9, amount: 1, trigger: 19, exp: order.SubmitResponse{Price: 9, Amount: 1, TriggerPrice: 19}},
		{name: "stop market order", orderType: OrderTypeStopMarket, price: 9, amount: 1, trigger: 19, exp: order.SubmitResponse{Price: 10, Amount: 1, TriggerPrice: 19}},
		{name: "market order", orderType: OrderTypeMarket, price: 9, amount: 1, trigger: 19, exp: order.SubmitResponse{Price: 10, Amount: 1, TriggerPrice: 20}},
		{name: "trailing stop", orderType: OrderTypeTrailingStopMarket, price: 9, amount: 1, trigger: 19, exp: order.SubmitResponse{Price: 10, Amount: 1, TriggerPrice: 20}},
		{name: "take profit market order", orderType: OrderTypeTakeProfitMarket, price: 9, amount: 1, trigger: 19, exp: order.SubmitResponse{Price: 10, Amount: 1, TriggerPrice: 19}},
		{name: "values left out", orderType: OrderTypeStop, exp: order.SubmitResponse{Price: 10, Amount: 2, TriggerPrice: 20}},
		{name: "amount left out", orderType: OrderTypeStop, price: 9, trigger: 19, exp: order.SubmitResponse{Price: 9, Amount: 2, TriggerPrice: 19}},
		{name: "negative amount", orderType: OrderTypeLimit, price: 9, amount: -1, exp: order.SubmitResponse{Price: 9, Amount: 2, TriggerPrice: 20}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp := order.SubmitResponse{Price: 10, Amount: 2, TriggerPrice: 20}
			e.reportPlacedValues(&resp, tc.orderType, tc.price, tc.amount, tc.trigger)
			assert.Equal(t, tc.exp, resp, "reportPlacedValues should take the values the order's type takes and the reply gives")
		})
	}
}

func TestSetPlacedOrderStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reported string
		exp            order.Status
	}{
		{name: "no status kept", exp: order.New},
		{name: "reported status set", reported: "FILLED", exp: order.Filled},
		{name: "unconvertible status kept", reported: "ODD", exp: order.New},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status := order.New
			e.setPlacedOrderStatus(&status, asset.Spot, "1", tc.reported)
			assert.Equalf(t, tc.exp, status, "setPlacedOrderStatus should set status %q as %s", tc.reported, tc.exp)
		})
	}
}

func TestReportExecutedPlacementNew(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		status   order.Status
		amount   float64
		executed types.Number
		exp      order.Status
	}{
		{"filled at placement", order.Filled, 1, 1, order.New},
		{"cancelled after executing", order.Cancelled, 2, 1, order.New},
		{"finished without executing", order.Filled, 1, 0, order.Filled},
		{"still active", order.PartiallyFilled, 2, 1, order.PartiallyFilled},
		{"no amount", order.Filled, 0, 1, order.Filled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status := tc.status
			reportExecutedPlacementNew(&status, tc.amount, tc.executed)
			assert.Equalf(t, tc.exp, status, "reportExecutedPlacementNew should report a %s order of %v executing %v as %s", tc.status, tc.amount, tc.executed, tc.exp)
		})
	}
}

func TestPerpetualOrderValues(t *testing.T) {
	t.Parallel()
	pair := currency.NewBTCUSDT()
	side, orderType, timeInForce, err := perpetualOrderValues(&order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Long, Type: order.StopLimit, Price: 10, TriggerPrice: 9, Amount: 1, TimeInForce: order.PostOnly})
	require.NoError(t, err, "perpetualOrderValues must not error")
	assert.Equal(t, SideBuy, side, "perpetualOrderValues should format the side")
	assert.Equal(t, OrderTypeStop, orderType, "perpetualOrderValues should format the type")
	assert.Equal(t, TimeInForcePostOnly, timeInForce, "perpetualOrderValues should format the time in force")
	for _, tc := range []struct {
		name string
		s    *order.Submit
		err  error
	}{
		{"amount", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Market, QuoteAmount: 1}, order.ErrAmountIsInvalid},
		{"side", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.Market, Amount: 1}, order.ErrSideIsInvalid},
		{"type", &order.Submit{Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.TrailingStop, Amount: 1}, order.ErrUnsupportedOrderType},
		{"time in force", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 1, TimeInForce: order.GoodTillTime}, order.ErrUnsupportedTimeInForce},
		{"price", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.TakeProfit, TriggerPrice: 1, Amount: 1}, order.ErrPriceMustBeSetIfLimitOrder},
		{"trigger", &order.Submit{Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.TakeProfitMarket, Amount: 1}, errTriggerPriceRequired},
	} {
		t.Run("invalid "+tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, _, err := perpetualOrderValues(tc.s)
			assert.ErrorIsf(t, err, tc.err, "perpetualOrderValues should reject an order with an invalid %s", tc.name)
		})
	}
}

func TestSwapOrderRequest(t *testing.T) {
	t.Parallel()
	pair := currency.NewBTCUSDT()
	ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v1/positionSide/dual": {wrapperOneWayModeReply}})
	for _, tc := range []struct {
		name string
		s    *order.Submit
		exp  *SwapOrderRequest
	}{
		{"limit", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Limit, Price: 10, Amount: 2, ClientOrderID: "c1", TimeInForce: order.FillOrKill}, &SwapOrderRequest{Symbol: pair, Type: OrderTypeLimit, Side: SideBuy, PositionSide: PositionSideBoth, Price: 10, Quantity: 2, ClientOrderID: "c1", TimeInForce: TimeInForceFillOrKill}},
		{"reduce only", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Sell, Type: order.Market, Amount: 2, ReduceOnly: true}, &SwapOrderRequest{Symbol: pair, Type: OrderTypeMarket, Side: SideSell, PositionSide: PositionSideBoth, ReduceOnly: true, Quantity: 2}},
		{"stop market", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Sell, Type: order.StopMarket, Price: 8, TriggerPrice: 9, TriggerPriceType: order.MarkPrice, Amount: 2}, &SwapOrderRequest{Symbol: pair, Type: OrderTypeStopMarket, Side: SideSell, PositionSide: PositionSideBoth, StopPrice: 9, WorkingType: WorkingTypeMarkPrice, Quantity: 2}},
		{"trailing distance", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Sell, Type: order.TrailingStop, TrackingMode: order.Distance, TrackingValue: 5, TriggerPrice: 100, Amount: 2}, &SwapOrderRequest{Symbol: pair, Type: OrderTypeTrailingStopMarket, Side: SideSell, PositionSide: PositionSideBoth, Price: 5, ActivationPrice: 100, WorkingType: WorkingTypeContractPrice, Quantity: 2}},
		{"trailing percentage", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.TrailingStop, TrackingMode: order.Percentage, TrackingValue: 1.5, TriggerPriceType: order.IndexPrice, Amount: 2}, &SwapOrderRequest{Symbol: pair, Type: OrderTypeTrailingStopMarket, Side: SideBuy, PositionSide: PositionSideBoth, PriceRate: 0.015, WorkingType: WorkingTypeIndexPrice, Quantity: 2}},
	} {
		// The cases share the exchange's one position mode lookup, which the count below checks, so they run in order
		t.Run(tc.name, func(t *testing.T) {
			req, err := ex.swapOrderRequest(t.Context(), tc.s)
			require.NoErrorf(t, err, "swapOrderRequest must not error for a %s order", tc.name)
			assert.Equalf(t, tc.exp, req, "swapOrderRequest should build the %s order BingX takes", tc.name)
		})
	}
	assert.Len(t, requests(), 1, "swapOrderRequest should look the position mode up once")
	for _, tc := range []struct {
		name string
		s    *order.Submit
		err  error
	}{
		{"order", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Market}, order.ErrAmountIsInvalid},
		{"trailing value", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.TrailingStop, TrackingMode: order.Distance, Amount: 1}, errTrailingValueRequired},
		{"tracking mode", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.TrailingStop, TrackingValue: 1, Amount: 1}, order.ErrUnknownTrackingMode},
		{"price type", &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.StopMarket, TriggerPrice: 1, TriggerPriceType: order.PriceType(99), Amount: 1}, order.ErrUnknownPriceType},
	} {
		// The cases share the exchange, so they run in order
		t.Run("invalid "+tc.name, func(t *testing.T) {
			_, err := ex.swapOrderRequest(t.Context(), tc.s)
			assert.ErrorIsf(t, err, tc.err, "swapOrderRequest should reject an order with an invalid %s", tc.name)
		})
	}
	failing, _ := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v1/positionSide/dual": {`{"code":100500,"msg":"busy"}`}})
	_, err := failing.swapOrderRequest(t.Context(), &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 1})
	assert.ErrorIs(t, err, errAPIResponse, "swapOrderRequest should return the position mode lookup's error")

	t.Run("client order ID on a type other than LIMIT or MARKET", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, nil)
		_, err := ex.swapOrderRequest(t.Context(), &order.Submit{Pair: pair, AssetType: asset.USDTMarginedFutures, Side: order.Sell, Type: order.StopMarket, TriggerPrice: 9, Amount: 1, ClientOrderID: "c1"})
		assert.ErrorIs(t, err, errSwapClientOrderIDUnsupportedType, "swapOrderRequest should refuse a client order ID on a STOP_MARKET order")
		assert.Empty(t, requests(), "swapOrderRequest should refuse the order before looking the position mode up")
	})
}

func TestSubmitSwapOrder(t *testing.T) {
	t.Parallel()
	submission := &order.Submit{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Limit, Price: 10, Amount: 2}
	ex, requests := wrapperTestServer(t, map[string][]string{
		"GET /openApi/swap/v1/positionSide/dual": {wrapperHedgeModeReply, wrapperOneWayModeReply},
		"POST /openApi/swap/v2/trade/order": {
			`{"code":109400,"msg":"In the one-way mode, the 'PositionSide' field can only be set to BOTH."}`,
			`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":7,"side":"BUY","positionSide":"BOTH","type":"LIMIT","clientOrderId":"c7","status":"FILLED","avgPrice":"10.5","executedQty":"2"}}}`,
		},
	})
	submission.Exchange = ex.Name
	resp, err := ex.submitSwapOrder(t.Context(), submission)
	require.NoError(t, err, "submitSwapOrder must not error")
	got := requests()
	require.Len(t, got, 4, "submitSwapOrder must look the position mode up again and place the order once more")
	assert.Equal(t, "LONG", got[1].params.Get("positionSide"), "submitSwapOrder should first place the order for the cached hedge mode")
	assert.Equal(t, "BOTH", got[3].params.Get("positionSide"), "submitSwapOrder should place the order again for the mode looked up")
	assert.Equal(t, "7", resp.OrderID, "submitSwapOrder should return the order ID")
	assert.Equal(t, "c7", resp.ClientOrderID, "submitSwapOrder should return the client order ID")
	assert.Equal(t, order.New, resp.Status, "submitSwapOrder should report an order filled at placement as new")
	assert.Equal(t, 10.5, resp.AverageExecutedPrice, "submitSwapOrder should report the average price")
	assert.Equal(t, 21.0, resp.Cost, "submitSwapOrder should report the cost")
	assert.Zero(t, resp.RemainingAmount, "submitSwapOrder should report nothing left of a filled order")

	t.Run("reported price", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			submission order.Submit
			placedType string
			exp        url.Values // the price and rate placed
			price      float64
		}{
			{"trailing stop by distance", order.Submit{Type: order.TrailingStop, TrackingMode: order.Distance, TrackingValue: 5, Price: 80, TriggerPrice: 100}, "TRAILING_STOP_MARKET", url.Values{"price": {"5"}}, 0},
			{"trailing stop by a distance equal to its price", order.Submit{Type: order.TrailingStop, TrackingMode: order.Distance, TrackingValue: 5, Price: 5, TriggerPrice: 100}, "TRAILING_STOP_MARKET", url.Values{"price": {"5"}}, 0},
			{"trailing stop settled in USDC", order.Submit{Pair: currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter), Type: order.TrailingStop, TrackingMode: order.Distance, TrackingValue: 5, Price: 80, TriggerPrice: 100}, "TRAILING_STOP_MARKET", url.Values{"price": {"5"}}, 0},
			{"trailing stop by percentage", order.Submit{Type: order.TrailingStop, TrackingMode: order.Percentage, TrackingValue: 5, Price: 80, TriggerPrice: 100}, "TRAILING_STOP_MARKET", url.Values{"priceRate": {"0.05"}}, 0},
			{"trailing stop without an activation price", order.Submit{Type: order.TrailingStop, TrackingMode: order.Distance, TrackingValue: 5, Price: 80}, "TRAILING_STOP_MARKET", url.Values{"price": {"5"}}, 0},
			{"limit order", order.Submit{Type: order.Limit, Price: 80}, "LIMIT", url.Values{"price": {"80"}}, 80},
			{"stop limit order", order.Submit{Type: order.StopLimit, Price: 80, TriggerPrice: 100}, "STOP", url.Values{"price": {"80"}}, 80},
			{"limit order given a tracking value", order.Submit{Type: order.Limit, Price: 80, TrackingMode: order.Distance, TrackingValue: 5}, "LIMIT", url.Values{"price": {"80"}}, 80},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{
					"GET /openApi/swap/v1/positionSide/dual": {wrapperOneWayModeReply},
					"POST /openApi/swap/v2/trade/order":      {wrapperSwapPlacedReply(tc.placedType, "")},
				})
				s := tc.submission
				if s.Pair.IsEmpty() {
					s.Pair = currency.NewBTCUSDT()
				}
				s.Exchange, s.AssetType, s.Side, s.Amount = ex.Name, asset.USDTMarginedFutures, order.Sell, 2
				resp, err := ex.submitSwapOrder(t.Context(), &s)
				require.NoErrorf(t, err, "submitSwapOrder must not error for a %s", tc.name)
				got := requests()
				require.Lenf(t, got, 2, "submitSwapOrder must look the position mode up and place a %s", tc.name)
				placed := url.Values{}
				for _, k := range []string{"price", "priceRate"} {
					if v, ok := got[1].params[k]; ok {
						placed[k] = v
					}
				}
				assert.Equalf(t, tc.exp, placed, "submitSwapOrder should place a %s with only what it trails by or its price", tc.name)
				assert.Equalf(t, tc.price, resp.Price, "submitSwapOrder should report a %s's price as its reads do", tc.name)
				assert.Equalf(t, tc.submission.TriggerPrice, resp.TriggerPrice, "submitSwapOrder should report a %s's trigger price", tc.name)
				assert.Equalf(t, tc.submission.Price, s.Price, "submitSwapOrder should leave a %s's submission unchanged", tc.name)
			})
		}
	})

	t.Run("reply statuses", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, field string
			exp         order.Status
		}{
			{"no status", "", order.New},
			{"an unrecognised status", `,"status":"WAITING"`, order.New},
			{"a partial fill", `,"status":"PARTIALLY_FILLED","executedQty":"1"`, order.PartiallyFilled},
			{"a cancellation", `,"status":"CANCELED"`, order.Cancelled},
		} {
			ex, _ := wrapperTestServer(t, map[string][]string{
				"GET /openApi/swap/v1/positionSide/dual": {wrapperHedgeModeReply},
				"POST /openApi/swap/v2/trade/order":      {`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":8,"side":"BUY","positionSide":"LONG","type":"MARKET","clientOrderId":"","workingType":"MARK_PRICE"` + tc.field + `}}}`},
			})
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				resp, err := ex.submitSwapOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 2})
				require.NoErrorf(t, err, "submitSwapOrder must not error for a reply with %s", tc.name)
				assert.Equalf(t, tc.exp, resp.Status, "submitSwapOrder should report a market order's status for a reply with %s", tc.name)
			})
		}
	})

	t.Run("unfilled amount in decimal arithmetic", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v1/positionSide/dual": {wrapperHedgeModeReply},
			"POST /openApi/swap/v2/trade/order":      {`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":9,"side":"BUY","positionSide":"LONG","type":"LIMIT","status":"PARTIALLY_FILLED","avgPrice":"10","executedQty":"0.1"}}}`},
		})
		resp, err := ex.submitSwapOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Limit, Price: 10, Amount: 0.3})
		require.NoError(t, err, "submitSwapOrder must not error")
		assert.Equal(t, 0.2, resp.RemainingAmount, "submitSwapOrder should subtract the executed quantity in decimal arithmetic")
	})

	t.Run("values more precise than the contract takes", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                              string
			submission                        order.Submit
			placedType, reply                 string
			price, amount, trigger, remaining float64
		}{
			{
				name:       "limit order",
				submission: order.Submit{Type: order.Limit, Price: 68412.369, Amount: 0.01234567},
				placedType: "LIMIT", reply: `,"price":"68412.3","quantity":"0.0123","stopPrice":"0"`,
				price: 68412.3, amount: 0.0123, remaining: 0.0123,
			},
			{
				name:       "limit order partly filled, in numbers",
				submission: order.Submit{Type: order.Limit, Price: 68412.369, Amount: 0.01234567},
				placedType: "LIMIT", reply: `,"price":68412.3,"quantity":0.0123,"stopPrice":0,"status":"PARTIALLY_FILLED","avgPrice":"68412.3","executedQty":"0.0023"`,
				price: 68412.3, amount: 0.0123, remaining: 0.01,
			},
			{
				name:       "stop limit order",
				submission: order.Submit{Type: order.StopLimit, Price: 68412.369, TriggerPrice: 68500.119, Amount: 0.01234567},
				placedType: "STOP", reply: `,"price":"68412.3","quantity":"0.0123","stopPrice":"68500.1"`,
				price: 68412.3, amount: 0.0123, trigger: 68500.1, remaining: 0.0123,
			},
			{
				name:       "market order whose reply gives a price",
				submission: order.Submit{Type: order.Market, Amount: 0.01234567},
				placedType: "MARKET", reply: `,"price":"68400","quantity":"0.0123","stopPrice":"0","status":"FILLED","avgPrice":"68400","executedQty":"0.0123"`,
				amount: 0.0123,
			},
			{
				name:       "trailing stop whose reply gives its distance as its price",
				submission: order.Submit{Type: order.TrailingStop, TrackingMode: order.Distance, TrackingValue: 5, TriggerPrice: 68500.119, Amount: 0.01234567},
				placedType: "TRAILING_STOP_MARKET", reply: `,"price":"5","quantity":"0.0123","stopPrice":"0"`,
				amount: 0.0123, trigger: 68500.119, remaining: 0.0123,
			},
			{
				name:       "trailing stop whose reply gives its activation price",
				submission: order.Submit{Type: order.TrailingStop, TrackingMode: order.Distance, TrackingValue: 5, TriggerPrice: 68500.119, Amount: 0.01234567},
				placedType: "TRAILING_STOP_MARKET", reply: `,"price":"5","quantity":"0.0123","stopPrice":"0","activationPrice":"68500.1"`,
				amount: 0.0123, trigger: 68500.1, remaining: 0.0123,
			},
			{
				name:       "trailing stop by percentage without an activation price, whose reply gives one",
				submission: order.Submit{Type: order.TrailingStop, TrackingMode: order.Percentage, TrackingValue: 1, Amount: 0.01234567},
				placedType: "TRAILING_STOP_MARKET", reply: `,"price":"0","quantity":"0.0123","stopPrice":"0","activationPrice":"68500.1"`,
				amount: 0.0123, trigger: 68500.1, remaining: 0.0123,
			},
			{
				name:       "empty values",
				submission: order.Submit{Type: order.StopLimit, Price: 68412.369, TriggerPrice: 68500.119, Amount: 0.01234567},
				placedType: "STOP", reply: `,"price":"","quantity":"","stopPrice":""`,
				price: 68412.369, amount: 0.01234567, trigger: 68500.119, remaining: 0.01234567,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := wrapperTestServer(t, map[string][]string{
					"GET /openApi/swap/v1/positionSide/dual": {wrapperHedgeModeReply},
					"POST /openApi/swap/v2/trade/order":      {wrapperSwapPlacedReply(tc.placedType, tc.reply)},
				})
				s := tc.submission
				s.Exchange, s.Pair, s.AssetType, s.Side, s.TriggerPriceType = ex.Name, currency.NewBTCUSDT(), asset.USDTMarginedFutures, order.Buy, order.MarkPrice
				resp, err := ex.submitSwapOrder(t.Context(), &s)
				require.NoError(t, err, "submitSwapOrder must not error")
				assert.Equal(t, tc.price, resp.Price, "submitSwapOrder should report the price placed")
				assert.Equal(t, tc.amount, resp.Amount, "submitSwapOrder should report the amount placed")
				assert.Equal(t, tc.trigger, resp.TriggerPrice, "submitSwapOrder should report the trigger price placed")
				assert.Equal(t, tc.remaining, resp.RemainingAmount, "submitSwapOrder should report what is left of the amount placed")
			})
		}
	})

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v1/positionSide/dual": {wrapperHedgeModeReply, wrapperHedgeModeReply, `{"code":100500,"msg":"busy"}`},
			"POST /openApi/swap/v2/trade/order": {
				`{"code":109400,"msg":"positionSide is invalid"}`,
				`{"code":109400,"msg":"positionSide is invalid"}`,
				`{"code":101204,"msg":"Insufficient margin"}`,
				`{"code":109400,"msg":"positionSide is invalid"}`,
			},
		})
		s := *submission
		s.Exchange = ex.Name
		_, err := ex.submitSwapOrder(t.Context(), &s)
		assert.ErrorIs(t, err, errAPIResponse, "submitSwapOrder should return a second refusal")
		assert.Len(t, requests(), 4, "submitSwapOrder should place the order twice at most")
		_, err = ex.submitSwapOrder(t.Context(), &s)
		assert.ErrorIs(t, err, errAPIResponse, "submitSwapOrder should return another refusal without placing the order again")
		_, err = ex.submitSwapOrder(t.Context(), &s)
		assert.ErrorIs(t, err, errAPIResponse, "submitSwapOrder should return the position mode lookup's error")
		_, err = ex.submitSwapOrder(t.Context(), &order.Submit{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Market})
		assert.ErrorIs(t, err, order.ErrAmountIsInvalid, "submitSwapOrder should return the order's error")
		sent := len(requests())
		_, err = ex.submitSwapOrder(t.Context(), &order.Submit{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Side: order.Sell, Type: order.StopMarket, TriggerPrice: 9, Amount: 1, ClientOrderID: "c1"})
		assert.ErrorIs(t, err, errSwapClientOrderIDUnsupportedType, "submitSwapOrder should refuse a client order ID on a STOP_MARKET order")
		assert.Len(t, requests(), sent, "submitSwapOrder should send nothing for an order it refuses")
	})
}

func TestCoinMarginedOrderRequest(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter)
	// The position mode cache is keyed by the account, so the exchange needs credentials, which live tests may lack
	hedged, _ := wrapperTestServer(t, map[string][]string{})
	req, err := hedged.coinMarginedOrderRequest(t.Context(), &order.Submit{Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Sell, Type: order.StopMarket, Price: 8, TriggerPrice: 9, TriggerPriceType: order.IndexPrice, Amount: 3, ClientOrderID: "c1"})
	require.NoError(t, err, "coinMarginedOrderRequest must not error")
	assert.Equal(t, &PlaceCoinMarginedOrderRequest{Symbol: pair, Type: OrderTypeStopMarket, Side: SideSell, PositionSide: PositionSideShort, Quantity: 3, StopPrice: 9, WorkingType: WorkingTypeIndexPrice, ClientOrderID: "c1"}, req, "coinMarginedOrderRequest should build the order BingX takes")
	req, err = hedged.coinMarginedOrderRequest(t.Context(), &order.Submit{Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Limit, Price: 10, Amount: 1, ReduceOnly: true, TimeInForce: order.ImmediateOrCancel})
	require.NoError(t, err, "coinMarginedOrderRequest must not error")
	assert.Equal(t, &PlaceCoinMarginedOrderRequest{Symbol: pair, Type: OrderTypeLimit, Side: SideBuy, PositionSide: PositionSideShort, Price: 10, Quantity: 1, TimeInForce: TimeInForceImmediateOrCancel}, req, "coinMarginedOrderRequest should close the short position with a reduce only buy")
	_, err = hedged.coinMarginedOrderRequest(t.Context(), &order.Submit{Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.StopMarket, TriggerPrice: 1, TriggerPriceType: order.PriceType(99), Amount: 1})
	assert.ErrorIs(t, err, order.ErrUnknownPriceType, "coinMarginedOrderRequest should reject an unknown trigger price type")
	_, err = hedged.coinMarginedOrderRequest(t.Context(), &order.Submit{Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Market})
	assert.ErrorIs(t, err, order.ErrAmountIsInvalid, "coinMarginedOrderRequest should return the order's error")

	t.Run("one-way mode", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{})
		ex.recordCoinMarginedPositionMode(t.Context(), false)
		req, err := ex.coinMarginedOrderRequest(t.Context(), &order.Submit{Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Sell, Type: order.Market, Amount: 2})
		require.NoError(t, err, "coinMarginedOrderRequest must not error")
		assert.Equal(t, &PlaceCoinMarginedOrderRequest{Symbol: pair, Type: OrderTypeMarket, Side: SideSell, PositionSide: PositionSideBoth, Quantity: 2}, req, "coinMarginedOrderRequest should place a one-way order on BOTH")
		req, err = ex.coinMarginedOrderRequest(t.Context(), &order.Submit{Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Sell, Type: order.Market, Amount: 2, ReduceOnly: true})
		require.NoError(t, err, "coinMarginedOrderRequest must not error for a reduce only order")
		assert.Equal(t, &PlaceCoinMarginedOrderRequest{Symbol: pair, Type: OrderTypeMarket, Side: SideSell, PositionSide: PositionSideLong, Quantity: 2}, req, "coinMarginedOrderRequest should place a reduce only order on the hedge mode side it closes when one-way mode is cached")
		ex.SetCredentials(&accounts.Credentials{})
		_, err = ex.coinMarginedOrderRequest(t.Context(), &order.Submit{Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Sell, Type: order.Market, Amount: 2})
		assert.Error(t, err, "coinMarginedOrderRequest should return the position side's error")
	})
}

func TestSubmitCoinMarginedOrder(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter)
	ex, requests := wrapperTestServer(t, map[string][]string{
		"POST /openApi/cswap/v2/trade/order": {`{"code":0,"data":{"order":{"orderId":"5","symbol":"BTC-USD","positionSide":"LONG","side":"BUY","type":"MARKET","quantity":2,"clientOrderId":"c5"}}}`, `{"code":100500,"msg":"busy"}`},
	})
	resp, err := ex.submitCoinMarginedOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 2, ClientOrderID: "c5"})
	require.NoError(t, err, "submitCoinMarginedOrder must not error")
	assert.Equal(t, "5", resp.OrderID, "submitCoinMarginedOrder should return the order ID")
	assert.Equal(t, "c5", resp.ClientOrderID, "submitCoinMarginedOrder should return the client order ID")
	assert.Equal(t, order.New, resp.Status, "submitCoinMarginedOrder should report a market order as new, as the reply has no status")
	assert.Equal(t, url.Values{"symbol": {"BTC-USD"}, "type": {"MARKET"}, "side": {"BUY"}, "positionSide": {"LONG"}, "quantity": {"2"}, "clientOrderId": {"c5"}}, requests()[0].params, "submitCoinMarginedOrder should place the order on the hedge mode side")
	_, err = ex.submitCoinMarginedOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 2})
	assert.ErrorIs(t, err, errAPIResponse, "submitCoinMarginedOrder should return the request's error")
	_, err = ex.submitCoinMarginedOrder(t.Context(), &order.Submit{Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Market})
	assert.ErrorIs(t, err, order.ErrAmountIsInvalid, "submitCoinMarginedOrder should return the order's error")

	t.Run("position mode rejection", func(t *testing.T) {
		t.Parallel()
		hedgeRefusal := `{"code":109400,"msg":"In the one-way mode, the 'PositionSide' field can only be set to BOTH."}`
		oneWayRefusal := `{"code":109400,"msg":"In the hedge mode, the positionSide field can only be set to LONG or SHORT."}`
		placed := `{"code":0,"data":{"order":{"orderId":"6","symbol":"BTC-USD","side":"BUY","type":"MARKET","quantity":2}}}`
		ex, requests := wrapperTestServer(t, map[string][]string{
			"POST /openApi/cswap/v2/trade/order": {hedgeRefusal, placed, placed, oneWayRefusal, placed, hedgeRefusal, hedgeRefusal, `{"code":101204,"msg":"Insufficient margin"}`},
		})
		submission := order.Submit{Exchange: ex.Name, Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 2}
		positionSides := func() []string {
			got := requests()
			sides := make([]string, len(got))
			for i := range got {
				sides[i] = got[i].params.Get("positionSide")
			}
			return sides
		}
		resp, err := ex.submitCoinMarginedOrder(t.Context(), &submission)
		require.NoError(t, err, "submitCoinMarginedOrder must not error")
		assert.Equal(t, "6", resp.OrderID, "submitCoinMarginedOrder should return the order placed once more")
		assert.Equal(t, []string{"LONG", "BOTH"}, positionSides(), "submitCoinMarginedOrder should place an order refused for its hedge mode side once more on BOTH")
		_, err = ex.submitCoinMarginedOrder(t.Context(), &submission)
		require.NoError(t, err, "submitCoinMarginedOrder must not error")
		assert.Equal(t, "BOTH", positionSides()[2], "submitCoinMarginedOrder should place later orders in one-way mode")
		_, err = ex.submitCoinMarginedOrder(t.Context(), &submission)
		require.NoError(t, err, "submitCoinMarginedOrder must not error")
		assert.Equal(t, []string{"BOTH", "LONG"}, positionSides()[3:], "submitCoinMarginedOrder should place an order refused on BOTH once more on its hedge mode side")
		_, err = ex.submitCoinMarginedOrder(t.Context(), &submission)
		assert.ErrorIs(t, err, errAPIResponse, "submitCoinMarginedOrder should return a second refusal")
		assert.Equal(t, []string{"LONG", "BOTH"}, positionSides()[5:], "submitCoinMarginedOrder should place an order twice at most")
		_, err = ex.submitCoinMarginedOrder(t.Context(), &submission)
		assert.ErrorIs(t, err, errAPIResponse, "submitCoinMarginedOrder should return a refusal for another reason")
		assert.Len(t, requests(), 8, "submitCoinMarginedOrder should not place an order refused for another reason again")
	})

	t.Run("reduce only", func(t *testing.T) {
		t.Parallel()
		hedgeRefusal := `{"code":109400,"msg":"In the one-way mode, the 'PositionSide' field can only be set to BOTH."}`
		placed := `{"code":0,"data":{"order":{"orderId":"7","symbol":"BTC-USD","side":"BUY","type":"MARKET","quantity":2}}}`
		ex, requests := wrapperTestServer(t, map[string][]string{
			"POST /openApi/cswap/v2/trade/order": {hedgeRefusal, hedgeRefusal, placed, placed, `{"code":101204,"msg":"Insufficient margin"}`},
		})
		hedgeMode := func() bool {
			t.Helper()
			hedgeMode, err := ex.coinMarginedHedgeMode(t.Context())
			require.NoError(t, err, "coinMarginedHedgeMode must not error")
			return hedgeMode
		}
		reduceOnly := order.Submit{Exchange: ex.Name, Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 2, ReduceOnly: true}
		_, err := ex.submitCoinMarginedOrder(t.Context(), &reduceOnly)
		assert.ErrorIs(t, err, errCoinMarginedReduceOnlyOneWay, "submitCoinMarginedOrder should report a reduce only order refused for its position side")
		assert.ErrorIs(t, err, errAPIResponse, "submitCoinMarginedOrder should return the refusal")
		assert.False(t, hedgeMode(), "submitCoinMarginedOrder should record one-way mode once BingX refuses a reduce only order's position side")

		_, err = ex.submitCoinMarginedOrder(t.Context(), &reduceOnly)
		assert.ErrorIs(t, err, errCoinMarginedReduceOnlyOneWay, "submitCoinMarginedOrder should report a reduce only order refused for its position side")
		got := requests()
		require.Len(t, got, 2, "submitCoinMarginedOrder must place each refused reduce only order once")
		assert.Equal(t, "SHORT", got[1].params.Get("positionSide"), "submitCoinMarginedOrder should place a reduce only order on the hedge mode side it closes when one-way mode is cached")
		assert.False(t, hedgeMode(), "submitCoinMarginedOrder should keep one-way mode after BingX refuses a reduce only order's position side")

		resp, err := ex.submitCoinMarginedOrder(t.Context(), &reduceOnly)
		require.NoError(t, err, "submitCoinMarginedOrder must not error for a reduce only order BingX accepts")
		assert.Equal(t, "7", resp.OrderID, "submitCoinMarginedOrder should return the order ID")
		assert.Equal(t, "SHORT", requests()[2].params.Get("positionSide"), "submitCoinMarginedOrder should place a reduce only order on the hedge mode side it closes")
		assert.True(t, hedgeMode(), "submitCoinMarginedOrder should record hedge mode once BingX accepts a reduce only order")
		_, err = ex.submitCoinMarginedOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: pair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Market, Amount: 2})
		require.NoError(t, err, "submitCoinMarginedOrder must not error")
		assert.Equal(t, "LONG", requests()[3].params.Get("positionSide"), "submitCoinMarginedOrder should place later orders in hedge mode")

		ex.recordCoinMarginedPositionMode(t.Context(), false)
		_, err = ex.submitCoinMarginedOrder(t.Context(), &reduceOnly)
		assert.ErrorIs(t, err, errAPIResponse, "submitCoinMarginedOrder should return a refusal for another reason")
		assert.NotErrorIs(t, err, errCoinMarginedReduceOnlyOneWay, "submitCoinMarginedOrder should not report a refusal for another reason as one for the position mode")
		assert.False(t, hedgeMode(), "submitCoinMarginedOrder should record no mode for a reduce only order refused for another reason")
		assert.Len(t, requests(), 5, "submitCoinMarginedOrder should place a reduce only order once")
	})

	t.Run("values more precise than the contract takes", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                   string
			submission             order.Submit
			reply                  string
			price, amount, trigger float64
		}{
			{
				name:       "limit order",
				submission: order.Submit{Type: order.Limit, Price: 68412.369, Amount: 5.5},
				reply:      `"type":"LIMIT","price":68412.3,"quantity":5,"stopPrice":0`,
				price:      68412.3, amount: 5,
			},
			{
				name:       "stop limit order",
				submission: order.Submit{Type: order.StopLimit, Price: 68412.369, TriggerPrice: 68500.119, Amount: 5.5},
				reply:      `"type":"STOP","price":68412.3,"quantity":5,"stopPrice":68500.1`,
				price:      68412.3, amount: 5, trigger: 68500.1,
			},
			{
				name:       "reply without them",
				submission: order.Submit{Type: order.StopLimit, Price: 68412.369, TriggerPrice: 68500.119, Amount: 5.5},
				reply:      `"type":"STOP"`,
				price:      68412.369, amount: 5.5, trigger: 68500.119,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := wrapperTestServer(t, map[string][]string{
					"POST /openApi/cswap/v2/trade/order": {`{"code":0,"data":{"order":{"orderId":"8","symbol":"BTC-USD","side":"BUY",` + tc.reply + `}}}`},
				})
				s := tc.submission
				s.Exchange, s.Pair, s.AssetType, s.Side = ex.Name, pair, asset.CoinMarginedFutures, order.Buy
				resp, err := ex.submitCoinMarginedOrder(t.Context(), &s)
				require.NoError(t, err, "submitCoinMarginedOrder must not error")
				assert.Equal(t, tc.price, resp.Price, "submitCoinMarginedOrder should report the price placed")
				assert.Equal(t, tc.amount, resp.Amount, "submitCoinMarginedOrder should report the contracts placed")
				assert.Equal(t, tc.trigger, resp.TriggerPrice, "submitCoinMarginedOrder should report the trigger price placed")
			})
		}
	})
}

// wrapperSpotOrderReply is a spot order details reply for an open LIMIT buy of 2 at 10 with nothing executed, order 11
const wrapperSpotOrderReply = `{"code":0,"data":{"symbol":"BTC-USDT","orderId":11,"price":"10","stopPrice":"0","origQty":"2","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","time":1700000000000,"updateTime":1700000000001}}`

// wrapperSpotPartlyFilledOrderReply is a spot order details reply for a partly filled LIMIT buy of 3 at 10, order 11
const wrapperSpotPartlyFilledOrderReply = `{"code":0,"data":{"symbol":"BTC-USDT","orderId":11,"price":"10","stopPrice":"0","origQty":"3","executedQty":"1","status":"PARTIALLY_FILLED","type":"LIMIT","side":"BUY","time":1700000000000,"updateTime":1700000000001}}`

// wrapperSpotCancelledReply returns a spot cancellation reply for an order cancelled after executing the quantity given
func wrapperSpotCancelledReply(orderID int, executed string) string {
	return `{"code":0,"data":{"symbol":"BTC-USDT","orderId":` + strconv.Itoa(orderID) + `,"executedQty":"` + executed + `","status":"CANCELED"}}`
}

// wrapperSpotPlacedReply is a spot order placement reply for order 12, a LIMIT buy of 2 at 11
const wrapperSpotPlacedReply = `{"code":0,"data":{"symbol":"BTC-USDT","orderId":12,"transactTime":1700000000002,"price":"11","stopPrice":"0","origQty":"2","executedQty":"0","cummulativeQuoteQty":"0","status":"PENDING","type":"LIMIT","side":"BUY","clientOrderID":"n12"}}`

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.ModifyOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrModifyOrderIsNil, "ModifyOrder must reject a nil modification")
	_, err = e.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter), AssetType: asset.CoinMarginedFutures, OrderID: "1", Price: 1})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "ModifyOrder must report that BingX modifies no coin-M orders")
	_, err = e.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.Futures, OrderID: "1", Price: 1})
	require.ErrorIs(t, err, asset.ErrNotSupported, "ModifyOrder must reject an unsupported asset")

	ex, requests := wrapperTestServer(t, map[string][]string{
		"GET /openApi/spot/v1/trade/query":   {wrapperSpotOrderReply},
		"POST /openApi/spot/v1/trade/cancel": {wrapperSpotCancelledReply(11, "0")},
		"POST /openApi/spot/v1/trade/order":  {wrapperSpotPlacedReply},
		"GET /openApi/swap/v2/trade/order":   {`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":21,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"0","status":"PENDING"}}}`},
		"POST /openApi/swap/v1/trade/amend":  {`{"code":0,"data":{"orderId":21,"clientOrderId":"","symbol":"BTC-USDT","quantity":1}}`},
	})
	resp, err := ex.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, OrderID: "11", Price: 11})
	require.NoError(t, err, "ModifyOrder must not error")
	assert.Equal(t, "12", resp.OrderID, "ModifyOrder should return a spot replacement's order ID")
	resp, err = ex.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, OrderID: "21", Amount: 1})
	require.NoError(t, err, "ModifyOrder must not error")
	assert.Equal(t, 1.0, resp.Amount, "ModifyOrder should amend a USDT-M order's amount")
	assert.Len(t, requests(), 5, "ModifyOrder should fetch and then change each order")

	t.Run("USDC-M amendment", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/order":  {`{"code":0,"data":{"order":{"symbol":"BTC-USDC","orderId":31,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"0","status":"PENDING"}}}`},
			"POST /openApi/swap/v1/trade/amend": {`{"code":0,"data":{"orderId":31,"clientOrderId":"","symbol":"BTC-USDC","quantity":1}}`},
		})
		resp, err := ex.ModifyOrder(t.Context(), &order.Modify{Pair: testUSDCMarginedPair, AssetType: asset.USDCMarginedFutures, OrderID: "31", Amount: 1})
		require.NoError(t, err, "ModifyOrder must not error")
		assert.Equal(t, 1.0, resp.Amount, "ModifyOrder should amend a USDC-M order's amount")
		assert.Equal(t, order.UnknownStatus, resp.Status, "ModifyOrder should leave the status of an amended USDC-M order unset")
		got := requests()
		require.Len(t, got, 2, "ModifyOrder must fetch and then amend the order")
		assert.Equal(t, "/openApi/swap/v1/trade/amend", got[1].path, "ModifyOrder should amend a USDC-M order through the USDT-M Perp Futures API")
		assert.Equal(t, "BTC-USDC", got[1].params.Get("symbol"), "ModifyOrder should amend the USDC-M order on its symbol")
	})

	for _, tc := range []struct {
		symbol string
		pair   currency.Pair
	}{
		{symbol: "BTC-USDT", pair: currency.NewBTCUSDT()},
		{symbol: "BTC-USDC", pair: testUSDCMarginedPair},
	} {
		t.Run(tc.symbol+" raised amount", func(t *testing.T) {
			t.Parallel()
			symbol := strings.NewReplacer("BTC-USDT", tc.symbol)
			ex, requests := wrapperTestServer(t, map[string][]string{
				"GET /openApi/swap/v2/trade/order":    {symbol.Replace(`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":31,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"0","status":"PENDING"}}}`)},
				"DELETE /openApi/swap/v2/trade/order": {symbol.Replace(wrapperSwapCancelledReply(31, "0"))},
				"POST /openApi/swap/v2/trade/order":   {symbol.Replace(wrapperSwapPlacedReply("LIMIT", ""))},
			})
			resp, err := ex.ModifyOrder(t.Context(), &order.Modify{Pair: tc.pair, AssetType: swapCurrencyAsset(tc.pair.Quote.String()), OrderID: "31", Amount: 3})
			require.NoError(t, err, "ModifyOrder must not error")
			assert.Equal(t, "22", resp.OrderID, "ModifyOrder should return the replacement's order ID")
			assert.Equal(t, 3.0, resp.Amount, "ModifyOrder should return the raised amount")
			got := requests()
			require.Len(t, got, 3, "ModifyOrder must fetch the order, cancel it and then place its replacement")
			assert.Equal(t, http.MethodDelete, got[1].method, "ModifyOrder should cancel the order before placing its replacement")
			assert.Equal(t, url.Values{"symbol": {tc.symbol}, "orderId": {"31"}}, got[1].params, "ModifyOrder should cancel the order")
			assert.Equal(t, "/openApi/swap/v2/trade/order", got[2].path, "ModifyOrder should place the replacement through the USDT-M Perp Futures API")
			assert.Equal(t, url.Values{"symbol": {tc.symbol}, "type": {"LIMIT"}, "side": {"BUY"}, "positionSide": {"LONG"}, "price": {"10"}, "quantity": {"3"}, "timeInForce": {"GTC"}}, got[2].params, "ModifyOrder should place the raised amount at the order's own price")
		})
	}

	t.Run("invalid prices", func(t *testing.T) {
		t.Parallel()
		for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures} {
			for _, tc := range []struct {
				name                string
				price, triggerPrice float64
			}{
				{"negative price", -1, 0},
				{"NaN price", math.NaN(), 0},
				{"infinite price", math.Inf(1), 0},
				{"negative infinite price", math.Inf(-1), 0},
				{"negative trigger price", 10, -1},
				{"NaN trigger price", 10, math.NaN()},
				{"infinite trigger price", 10, math.Inf(1)},
				{"negative infinite trigger price", 10, math.Inf(-1)},
			} {
				t.Run(a.String()+" "+tc.name, func(t *testing.T) {
					t.Parallel()
					ex, requests := wrapperTestServer(t, map[string][]string{})
					_, err := ex.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: a, OrderID: "11", Amount: 2, Price: tc.price, TriggerPrice: tc.triggerPrice})
					assert.ErrorIs(t, err, errInvalidPrice, "ModifyOrder should refuse an invalid price")
					assert.Empty(t, requests(), "ModifyOrder should send nothing for a price it refuses")
				})
			}
		}
	})

	t.Run("what an order cannot carry", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			a      asset.Item
			modify order.Modify
			err    error
		}{
			{"spot take profit", asset.Spot, order.Modify{Price: 11, RiskManagementModes: order.RiskManagementModes{TakeProfit: order.RiskManagement{Enabled: true, Price: 12}}}, errRiskManagementUnsupported},
			{"spot mark price trigger of an order named by its client order ID", asset.Spot, order.Modify{ClientOrderID: "c11", TriggerPrice: 8, TriggerPriceType: order.MarkPrice}, errSpotTriggerPriceType},
			{"spot mark price trigger of an order named by both its IDs", asset.Spot, order.Modify{OrderID: "11", ClientOrderID: "c11", TriggerPrice: 8, TriggerPriceType: order.MarkPrice}, errSpotTriggerPriceType},
			{"USDT-M stop loss", asset.USDTMarginedFutures, order.Modify{Price: 11, RiskManagementModes: order.RiskManagementModes{StopLoss: order.RiskManagement{Price: 9}}}, errRiskManagementUnsupported},
			{"USDT-M stop entry", asset.USDTMarginedFutures, order.Modify{Price: 11, RiskManagementModes: order.RiskManagementModes{StopEntry: order.RiskManagement{Enabled: true}}}, errRiskManagementUnsupported},
			{"coin-M risk management mode", asset.CoinMarginedFutures, order.Modify{Price: 11, RiskManagementModes: order.RiskManagementModes{Mode: "full"}}, errRiskManagementUnsupported},
			{"spot stop entry limit price", asset.Spot, order.Modify{Price: 11, RiskManagementModes: order.RiskManagementModes{StopEntry: order.RiskManagement{LimitPrice: 10}}}, errRiskManagementUnsupported},
			{"USDT-M take profit order type", asset.USDTMarginedFutures, order.Modify{Price: 11, RiskManagementModes: order.RiskManagementModes{TakeProfit: order.RiskManagement{OrderType: order.Limit}}}, errRiskManagementUnsupported},
			{"spot mark price trigger", asset.Spot, order.Modify{TriggerPrice: 8, TriggerPriceType: order.MarkPrice}, errSpotTriggerPriceType},
			{"spot index price trigger", asset.Spot, order.Modify{Price: 11, TriggerPriceType: order.IndexPrice}, errSpotTriggerPriceType},
			{"spot unknown price type", asset.Spot, order.Modify{Price: 11, TriggerPriceType: order.UnknownPriceType}, errSpotTriggerPriceType},
			{"spot slippage tolerance", asset.Spot, order.Modify{Price: 11, SlippageTolerance: 0.005}, errSlippageToleranceUnsupported},
			{"spot slippage tolerance with a new client order ID", asset.Spot, order.Modify{NewClientOrderID: "n12", SlippageTolerance: 0.01}, errSlippageToleranceUnsupported},
			{"USDT-M slippage tolerance for an order named by its client order ID", asset.USDTMarginedFutures, order.Modify{ClientOrderID: "c21", Price: 11, SlippageTolerance: 0.01}, errSlippageToleranceUnsupported},
			{"USDT-M slippage tolerance", asset.USDTMarginedFutures, order.Modify{Amount: 2, SlippageTolerance: 0.01}, errSlippageToleranceUnsupported},
			{"USDC-M slippage tolerance", asset.USDCMarginedFutures, order.Modify{TriggerPrice: 8, SlippageTolerance: 0.01}, errSlippageToleranceUnsupported},
			{"USDT-M slippage tolerance beside other settings", asset.USDTMarginedFutures, order.Modify{ClientOrderID: "c21", NewClientOrderID: "n22", Type: order.Limit, Side: order.Sell, TimeInForce: order.GoodTillCancel, Price: 11, Amount: 2, TriggerPrice: 8, TriggerPriceType: order.MarkPrice, SlippageTolerance: 0.01}, errSlippageToleranceUnsupported},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{})
				modify := tc.modify
				modify.Exchange, modify.Pair, modify.AssetType = ex.Name, currency.NewBTCUSDT(), tc.a
				if modify.ClientOrderID == "" && modify.OrderID == "" {
					modify.OrderID = "11"
				}
				switch tc.a {
				case asset.USDCMarginedFutures:
					modify.Pair = testUSDCMarginedPair
				case asset.CoinMarginedFutures:
					modify.Pair = currency.NewBTCUSD()
				}
				_, err := ex.ModifyOrder(t.Context(), &modify)
				assert.ErrorIs(t, err, tc.err, "ModifyOrder should refuse what the order cannot carry")
				assert.Empty(t, requests(), "ModifyOrder should send nothing for a modification it refuses")
			})
		}
	})

	t.Run("every risk management value", func(t *testing.T) {
		t.Parallel()
		values := map[string]order.RiskManagement{
			"enabled":            {Enabled: true},
			"trigger price type": {TriggerPriceType: order.MarkPrice},
			"price":              {Price: 12},
			"limit price":        {LimitPrice: 11},
			"order type":         {OrderType: order.Limit},
		}
		modes := map[string]order.RiskManagementModes{"mode": {Mode: "full"}}
		for name, v := range values {
			modes["take profit "+name] = order.RiskManagementModes{TakeProfit: v}
			modes["stop loss "+name] = order.RiskManagementModes{StopLoss: v}
			modes["stop entry "+name] = order.RiskManagementModes{StopEntry: v}
		}
		for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures} {
			for name, rm := range modes {
				t.Run(a.String()+" "+name, func(t *testing.T) {
					t.Parallel()
					ex, requests := wrapperTestServer(t, map[string][]string{})
					_, err := ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: currency.NewBTCUSDT(), AssetType: a, OrderID: "11", Price: 11, RiskManagementModes: rm})
					assert.ErrorIs(t, err, errRiskManagementUnsupported, "ModifyOrder should refuse any risk management value")
					assert.Empty(t, requests(), "ModifyOrder should send nothing for a modification it refuses")
				})
			}
		}
	})

	t.Run("errors before the lookup", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{})
		account, err := ex.productAccount(t.Context(), exchange.RestSpot)
		require.NoError(t, err, "productAccount must not error")
		unlock, err := ex.orderModifications.lock(t.Context(), orderModificationKey{account: account, asset: asset.Spot, orderID: 11})
		require.NoError(t, err, "lock must not error")
		defer unlock()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		testWaitFor(t, "a modification whose context has ended", func() {
			_, err = ex.ModifyOrder(ctx, &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, OrderID: "11", Price: 11})
		})
		assert.ErrorIs(t, err, context.Canceled, "ModifyOrder should return the context's error when it ends while another modification of the order runs")
		_, err = ex.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, OrderID: "x", Price: 11})
		assert.ErrorIs(t, err, errInvalidOrderID, "ModifyOrder should reject an invalid order ID")
		ex.SetCredentials(&accounts.Credentials{})
		_, err = ex.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, OrderID: "21", Price: 11})
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "ModifyOrder should return the credentials error")
		assert.Empty(t, requests(), "ModifyOrder should send nothing when it cannot name the order's account or wait for its lock")
		withoutEndpoints, requests := wrapperTestServer(t, map[string][]string{})
		withoutEndpoints.API.Endpoints = withoutEndpoints.NewEndpoints()
		_, err = withoutEndpoints.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, OrderID: "11", Price: 11})
		assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "ModifyOrder should return the endpoint lookup's error")
		assert.Empty(t, requests(), "ModifyOrder should send nothing without the product's endpoint")
	})

	t.Run("partly executed orders", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			action order.Modify
			routes map[string][]string
			err    error
		}{
			{
				name:   "spot price change",
				action: order.Modify{AssetType: asset.Spot, OrderID: "11", Price: 11},
				routes: map[string][]string{"GET /openApi/spot/v1/trade/query": {wrapperSpotPartlyFilledOrderReply}},
				err:    errModifyPartlyExecuted,
			},
			{
				name:   "spot order named by its client order ID",
				action: order.Modify{AssetType: asset.Spot, ClientOrderID: "c11", Price: 11},
				routes: map[string][]string{"GET /openApi/spot/v1/trade/query": {wrapperSpotPartlyFilledOrderReply, wrapperSpotPartlyFilledOrderReply}},
				err:    errModifyPartlyExecuted,
			},
			{
				name:   "USDT-M price change",
				action: order.Modify{AssetType: asset.USDTMarginedFutures, OrderID: "21", Price: 11},
				routes: map[string][]string{"GET /openApi/swap/v2/trade/order": {wrapperSwapPartlyFilledOrderReply}},
				err:    errModifyPartlyExecuted,
			},
			{
				name:   "USDT-M order named by its client order ID",
				action: order.Modify{AssetType: asset.USDTMarginedFutures, ClientOrderID: "c21", Price: 11},
				routes: map[string][]string{"GET /openApi/swap/v2/trade/order": {wrapperSwapPartlyFilledOrderReply, wrapperSwapPartlyFilledOrderReply}},
				err:    errModifyPartlyExecuted,
			},
			{
				name:   "USDT-M amount change",
				action: order.Modify{AssetType: asset.USDTMarginedFutures, OrderID: "21", Amount: 1},
				routes: map[string][]string{
					"GET /openApi/swap/v2/trade/order":  {wrapperSwapPartlyFilledOrderReply},
					"POST /openApi/swap/v1/trade/amend": {`{"code":0,"data":{"orderId":21,"clientOrderId":"c21","symbol":"BTC-USDT","quantity":1}}`},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, tc.routes)
				action := tc.action
				action.Exchange, action.Pair = ex.Name, currency.NewBTCUSDT()
				resp, err := ex.ModifyOrder(t.Context(), &action)
				got := requests()
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, "ModifyOrder should refuse to replace a partly executed order")
					lookups := 1
					if tc.action.OrderID == "" {
						lookups = 2
					}
					assert.Len(t, got, lookups, "ModifyOrder should neither cancel nor replace a partly executed order")
					return
				}
				require.NoError(t, err, "ModifyOrder must amend a partly executed USDT-M LIMIT order's amount")
				assert.Equal(t, "21", resp.OrderID, "ModifyOrder should keep the order ID of an order it amends")
				assert.Len(t, got, 2, "ModifyOrder should look the order up and amend it")
			})
		}
	})

	t.Run("concurrent modifications of one order", func(t *testing.T) {
		t.Parallel()
		type product struct {
			a                                                   asset.Item
			pair                                                currency.Pair
			lookupRoute, cancelRoute, placeRoute                string
			openReply, closedReply, cancelledReply, placedReply string
		}
		spot := product{
			a:           asset.Spot,
			pair:        currency.NewBTCUSDT(),
			lookupRoute: "GET /openApi/spot/v1/trade/query", cancelRoute: "POST /openApi/spot/v1/trade/cancel", placeRoute: "POST /openApi/spot/v1/trade/order",
			openReply:      wrapperSpotOrderReply,
			closedReply:    `{"code":0,"data":{"symbol":"BTC-USDT","orderId":11,"price":"10","stopPrice":"0","origQty":"2","executedQty":"0","status":"CANCELED","type":"LIMIT","side":"BUY"}}`,
			cancelledReply: wrapperSpotCancelledReply(11, "0"),
			placedReply:    wrapperSpotPlacedReply,
		}
		usdtMargined := product{
			a:           asset.USDTMarginedFutures,
			pair:        currency.NewBTCUSDT(),
			lookupRoute: "GET /openApi/swap/v2/trade/order", cancelRoute: "DELETE /openApi/swap/v2/trade/order", placeRoute: "POST /openApi/swap/v2/trade/order",
			openReply:      wrapperSwapOrderReply(""),
			closedReply:    `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":21,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"0","status":"CANCELLED","clientOrderId":"c21"}}}`,
			cancelledReply: wrapperSwapCancelledReply(21, "0"),
			placedReply:    wrapperSwapPlacedReply("LIMIT", ""),
		}
		usdcSettled := usdtMargined
		usdcSettled.a, usdcSettled.pair = asset.USDCMarginedFutures, testUSDCMarginedPair
		for _, reply := range []*string{&usdcSettled.openReply, &usdcSettled.closedReply, &usdcSettled.cancelledReply, &usdcSettled.placedReply} {
			*reply = strings.ReplaceAll(*reply, "BTC-USDT", "BTC-USDC")
		}
		for _, tc := range []struct {
			name    string
			product product
			// names holds the ways the modifications name the order, taken in turn, each as the product's asset unless
			// it names another
			names []order.Modify
		}{
			{name: "spot order ID", product: spot, names: []order.Modify{{OrderID: "11"}}},
			{name: "spot client order ID", product: spot, names: []order.Modify{{ClientOrderID: "c11"}}},
			{name: "spot order ID with and without a client order ID", product: spot, names: []order.Modify{{OrderID: "11"}, {OrderID: "11", ClientOrderID: "c11"}}},
			{name: "spot order ID and client order ID", product: spot, names: []order.Modify{{OrderID: "11"}, {ClientOrderID: "c11"}}},
			{name: "USDT-M order ID", product: usdtMargined, names: []order.Modify{{OrderID: "21"}}},
			{name: "USDT-M order ID and client order ID", product: usdtMargined, names: []order.Modify{{OrderID: "21"}, {ClientOrderID: "c21"}}},
			{name: "USDC-settled order ID as USDC-M and USDT-M", product: usdcSettled, names: []order.Modify{{OrderID: "21"}, {OrderID: "21", AssetType: asset.USDTMarginedFutures}}},
			{name: "USDC-settled order ID as USDC-M and client order ID as USDT-M", product: usdcSettled, names: []order.Modify{{OrderID: "21"}, {ClientOrderID: "c21", AssetType: asset.USDTMarginedFutures}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				const modifications = 4
				var ex *Exchange
				var mu sync.Mutex
				var closed bool
				var lookups, cancellations, placements int
				// linedUp reports whether each modification waits for a lock another holds or has looked the order up
				linedUp := func() bool {
					var waiting int
					for _, holders := range testOrderModificationHolders(&ex.orderModifications) {
						waiting += holders - 1
					}
					mu.Lock()
					defer mu.Unlock()
					return waiting+lookups >= modifications
				}
				// The first lookup and cancellation are answered once the modifications line up, so any modification
				// not made to wait for the first looks the order up while it is open
				waitLinedUp := func() {
					deadline := time.Now().Add(5 * time.Second)
					for !linedUp() {
						if time.Now().After(deadline) {
							assert.Fail(t, "each modification should wait for the order's lock or look the order up")
							return
						}
						time.Sleep(time.Millisecond)
					}
				}
				ex = newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
					switch route := r.Method + " " + r.URL.Path; route {
					case tc.product.lookupRoute:
						mu.Lock()
						lookups++
						first, reply := lookups == 1, tc.product.openReply
						if closed {
							reply = tc.product.closedReply
						}
						mu.Unlock()
						if first {
							waitLinedUp()
						}
						_, err := io.WriteString(w, reply)
						assert.NoError(t, err, "WriteString should not error")
					case tc.product.cancelRoute:
						mu.Lock()
						cancellations++
						first := cancellations == 1
						mu.Unlock()
						if first {
							waitLinedUp()
						}
						mu.Lock()
						wasClosed := closed
						closed = true
						mu.Unlock()
						if wasClosed {
							// The reply to a cancellation of the order another cancelled is lost, which leaves the outcome
							// to the lookup that follows
							panic(http.ErrAbortHandler)
						}
						_, err := io.WriteString(w, tc.product.cancelledReply)
						assert.NoError(t, err, "WriteString should not error")
					case tc.product.placeRoute:
						mu.Lock()
						placements++
						mu.Unlock()
						_, err := io.WriteString(w, tc.product.placedReply)
						assert.NoError(t, err, "WriteString should not error")
					default:
						assert.Failf(t, "unexpected request", "%s should not be requested", route)
						w.WriteHeader(http.StatusNotFound)
					}
				})
				errs := make(chan error, modifications)
				for i := range modifications {
					action := tc.names[i%len(tc.names)]
					action.Exchange, action.Pair, action.Price = ex.Name, tc.product.pair, 11
					if action.AssetType == asset.Empty {
						action.AssetType = tc.product.a
					}
					go func() {
						_, err := ex.ModifyOrder(t.Context(), &action)
						errs <- err
					}()
				}
				var replaced, refused int
				for range modifications {
					select {
					case err := <-errs:
						switch {
						case err == nil:
							replaced++
						case errors.Is(err, errOrderNotOpen):
							refused++
						default:
							assert.Failf(t, "unexpected ModifyOrder error", "ModifyOrder should replace the order or refuse it as no longer open, not return %v", err)
						}
					case <-time.After(10 * time.Second):
						require.FailNow(t, "every ModifyOrder must return")
					}
				}
				assert.Equal(t, 1, replaced, "ModifyOrder should replace the order once")
				assert.Equal(t, modifications-1, refused, "ModifyOrder should refuse each other modification, which finds the order closed")
				mu.Lock()
				defer mu.Unlock()
				assert.Equal(t, 1, cancellations, "ModifyOrder should cancel the order once")
				assert.Equal(t, 1, placements, "ModifyOrder should place one replacement for the order")
			})
		}
	})

	t.Run("modifications of different orders", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name          string
			first, second order.Modify
			// secondCredentials, when set, are the second modification's context credentials
			secondCredentials *accounts.Credentials
		}{
			{name: "order IDs", first: order.Modify{OrderID: "11"}, second: order.Modify{OrderID: "13"}},
			{name: "client order IDs", first: order.Modify{ClientOrderID: "c11"}, second: order.Modify{ClientOrderID: "c13"}},
			{name: "one order ID on two accounts", first: order.Modify{OrderID: "11"}, second: order.Modify{OrderID: "11"}, secondCredentials: &accounts.Credentials{Key: "other-key", Secret: "other-secret"}},
			{name: "one order ID on spot and USDT-M", first: order.Modify{OrderID: "11"}, second: order.Modify{OrderID: "11", AssetType: asset.USDTMarginedFutures}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				firstArrived, secondArrived := make(chan struct{}), make(chan struct{})
				var lookups atomic.Int32
				var overlapped atomic.Bool
				ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
					var reply string
					switch route := r.Method + " " + r.URL.Path; route {
					case "GET /openApi/spot/v1/trade/query":
						query := r.URL.Query()
						orderID := query.Get("orderId")
						switch {
						case orderID == "":
							// A lookup by client order ID names the order whose lock the modification then waits for
							orderID = strings.TrimPrefix(query.Get("clientOrderID"), "c")
						case lookups.Add(1) == 1:
							close(firstArrived)
							// Answered once the second order's lookup arrives, which a modification waiting for the first's
							// lock cannot send
							select {
							case <-secondArrived:
								overlapped.Store(true)
							case <-time.After(5 * time.Second):
							}
						default:
							close(secondArrived)
						}
						reply = wrapperSpotOrderReply
						if orderID == "13" {
							reply = strings.Replace(wrapperSpotOrderReply, `"orderId":11`, `"orderId":13`, 1)
						}
					case "POST /openApi/spot/v1/trade/cancel":
						reply = wrapperSpotCancelledReply(11, "0")
					case "POST /openApi/spot/v1/trade/order":
						reply = wrapperSpotPlacedReply
					case "GET /openApi/swap/v2/trade/order":
						// The lookup of a USDT-M order whose ID the spot order shares
						close(secondArrived)
						reply = strings.Replace(wrapperSwapOrderReply(""), `"orderId":21`, `"orderId":11`, 1)
					case "DELETE /openApi/swap/v2/trade/order":
						reply = wrapperSwapCancelledReply(11, "0")
					case "POST /openApi/swap/v2/trade/order":
						reply = wrapperSwapPlacedReply("LIMIT", "")
					default:
						assert.Failf(t, "unexpected request", "%s should not be requested", route)
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_, err := io.WriteString(w, reply)
					assert.NoError(t, err, "WriteString should not error")
				})
				modify := func(ctx context.Context, action order.Modify) <-chan error {
					done := make(chan error, 1)
					action.Exchange, action.Pair, action.AssetType, action.Price = ex.Name, currency.NewBTCUSDT(), cmp.Or(action.AssetType, asset.Spot), 11
					go func() {
						_, err := ex.ModifyOrder(ctx, &action)
						done <- err
					}()
					return done
				}
				first := modify(t.Context(), tc.first)
				select {
				case <-firstArrived:
				case <-time.After(5 * time.Second):
					require.FailNow(t, "the first order's lookup must arrive")
				}
				secondCtx := t.Context()
				if tc.secondCredentials != nil {
					secondCtx = accounts.DeployCredentialsToContext(secondCtx, tc.secondCredentials)
				}
				second := modify(secondCtx, tc.second)
				for _, done := range []<-chan error{first, second} {
					select {
					case err := <-done:
						assert.NoError(t, err, "ModifyOrder should not error")
					case <-time.After(10 * time.Second):
						require.FailNow(t, "ModifyOrder must return")
					}
				}
				assert.True(t, overlapped.Load(), "ModifyOrder should look the second order up while a modification of the first holds its lock")
			})
		}
	})

	t.Run("client order ID", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/spot/v1/trade/query":    {wrapperSpotOrderReply, wrapperSpotOrderReply, `{"code":100404,"msg":"order not exist"}`},
			"POST /openApi/spot/v1/trade/cancel":  {wrapperSpotCancelledReply(11, "0")},
			"POST /openApi/spot/v1/trade/order":   {wrapperSpotPlacedReply},
			"GET /openApi/swap/v2/trade/order":    {wrapperSwapOrderReply(""), wrapperSwapOrderReply("")},
			"DELETE /openApi/swap/v2/trade/order": {wrapperSwapCancelledReply(21, "0")},
			"POST /openApi/swap/v2/trade/order":   {wrapperSwapPlacedReply("LIMIT", "")},
		})
		resp, err := ex.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, ClientOrderID: "c11", Price: 11})
		require.NoError(t, err, "ModifyOrder must not error for a spot order named by its client order ID")
		assert.Equal(t, "12", resp.OrderID, "ModifyOrder should return the spot replacement's order ID")
		resp, err = ex.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, ClientOrderID: "c21", Price: 11})
		require.NoError(t, err, "ModifyOrder must not error for a USDT-M order named by its client order ID")
		assert.Equal(t, "22", resp.OrderID, "ModifyOrder should return the USDT-M replacement's order ID")
		got := requests()
		require.Len(t, got, 8, "ModifyOrder must look each order up by its client order ID and again by its order ID, cancel it and place its replacement")
		for i, exp := range []url.Values{
			{"symbol": {"BTC-USDT"}, "clientOrderID": {"c11"}},
			{"symbol": {"BTC-USDT"}, "orderId": {"11"}},
			{"symbol": {"BTC-USDT"}, "orderId": {"11"}},
		} {
			t.Run("spot request "+strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				assert.Equalf(t, exp, got[i].params, "ModifyOrder should send spot request %d by the order ID the client order ID's lookup returned", i)
			})
		}
		for i, exp := range []url.Values{
			{"symbol": {"BTC-USDT"}, "clientOrderId": {"c21"}},
			{"symbol": {"BTC-USDT"}, "orderId": {"21"}},
			{"symbol": {"BTC-USDT"}, "orderId": {"21"}},
		} {
			t.Run("USDT-M request "+strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				assert.Equalf(t, exp, got[4+i].params, "ModifyOrder should send USDT-M request %d by the order ID the client order ID's lookup returned", i)
			})
		}
		_, err = ex.ModifyOrder(t.Context(), &order.Modify{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, ClientOrderID: "c19", Price: 11})
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "ModifyOrder should return the error of a lookup by client order ID")
		assert.Len(t, requests(), 9, "ModifyOrder should send nothing more once the lookup by client order ID fails")
		assert.Empty(t, testOrderModificationHolders(&ex.orderModifications), "ModifyOrder should take no lock for an order it could not look up")
	})

	t.Run("credentials changing during the modification", func(t *testing.T) {
		t.Parallel()
		const (
			spotClosed = `{"code":0,"data":{"symbol":"BTC-USDT","orderId":11,"price":"10","stopPrice":"0","origQty":"2","executedQty":"0","status":"CANCELED","type":"LIMIT","side":"BUY"}}`
			swapClosed = `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":21,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"0","status":"CANCELLED"}}}`
		)
		for _, tc := range []struct {
			name   string
			action order.Modify
			routes map[string][]string
		}{
			{
				name: "spot cancellation answered", action: order.Modify{AssetType: asset.Spot, OrderID: "11"},
				routes: map[string][]string{
					"GET /openApi/spot/v1/trade/query":   {wrapperSpotOrderReply},
					"POST /openApi/spot/v1/trade/cancel": {wrapperCredentialsChange + wrapperSpotCancelledReply(11, "0")},
					"POST /openApi/spot/v1/trade/order":  {wrapperSpotPlacedReply},
				},
			},
			{
				name: "spot cancellation unanswered", action: order.Modify{AssetType: asset.Spot, OrderID: "11"},
				routes: map[string][]string{
					"GET /openApi/spot/v1/trade/query":   {wrapperSpotOrderReply, spotClosed},
					"POST /openApi/spot/v1/trade/cancel": {wrapperCredentialsChange + wrapperNoReply},
					"POST /openApi/spot/v1/trade/order":  {wrapperSpotPlacedReply},
				},
			},
			{
				name: "spot order named by its client order ID", action: order.Modify{AssetType: asset.Spot, ClientOrderID: "c11"},
				routes: map[string][]string{
					"GET /openApi/spot/v1/trade/query":   {wrapperCredentialsChange + wrapperSpotOrderReply, wrapperSpotOrderReply},
					"POST /openApi/spot/v1/trade/cancel": {wrapperSpotCancelledReply(11, "0")},
					"POST /openApi/spot/v1/trade/order":  {wrapperSpotPlacedReply},
				},
			},
			{
				name: "USDT-M cancellation answered", action: order.Modify{AssetType: asset.USDTMarginedFutures, OrderID: "21"},
				routes: map[string][]string{
					"GET /openApi/swap/v2/trade/order":    {wrapperSwapOrderReply("")},
					"DELETE /openApi/swap/v2/trade/order": {wrapperCredentialsChange + wrapperSwapCancelledReply(21, "0")},
					"POST /openApi/swap/v2/trade/order":   {wrapperSwapPlacedReply("LIMIT", "")},
				},
			},
			{
				name: "USDT-M cancellation unanswered", action: order.Modify{AssetType: asset.USDTMarginedFutures, OrderID: "21"},
				routes: map[string][]string{
					"GET /openApi/swap/v2/trade/order":    {wrapperSwapOrderReply(""), swapClosed},
					"DELETE /openApi/swap/v2/trade/order": {wrapperCredentialsChange + wrapperNoReply},
					"POST /openApi/swap/v2/trade/order":   {wrapperSwapPlacedReply("LIMIT", "")},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, tc.routes)
				action := tc.action
				action.Exchange, action.Pair, action.Price = ex.Name, currency.NewBTCUSDT(), 11
				_, err := ex.ModifyOrder(t.Context(), &action)
				require.NoError(t, err, "ModifyOrder must replace the order")
				got := requests()
				require.NotEmpty(t, got, "ModifyOrder must send its requests")
				last := got[len(got)-1]
				assert.Equal(t, http.MethodPost, last.method, "ModifyOrder should place the replacement last")
				assert.True(t, strings.HasSuffix(last.path, "/trade/order"), "ModifyOrder should place the replacement last")
				for _, r := range got {
					assert.Equalf(t, testAPIKey, r.apiKey, "ModifyOrder should send %s %s for the account it started with", r.method, r.path)
				}
			})
		}
	})
}

func TestModifiedOrderID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		action order.Modify
		routes map[string][]string
		exp    uint64
		// lookup holds the parameters of the lookup by client order ID, or nil when nothing is looked up
		lookup url.Values
		err    error
	}{
		{name: "order ID", action: order.Modify{AssetType: asset.Spot, OrderID: "16", ClientOrderID: "c11"}, exp: 16},
		{name: "invalid order ID", action: order.Modify{AssetType: asset.Spot, OrderID: "x"}, err: errInvalidOrderID},
		{
			name: "spot client order ID", action: order.Modify{AssetType: asset.Spot, ClientOrderID: "c11"},
			routes: map[string][]string{"GET /openApi/spot/v1/trade/query": {wrapperSpotOrderReply}}, exp: 11,
			lookup: url.Values{"symbol": {"BTC-USDT"}, "clientOrderID": {"c11"}},
		},
		{
			name: "zero order ID with a client order ID", action: order.Modify{AssetType: asset.Spot, OrderID: "0", ClientOrderID: "c11"},
			routes: map[string][]string{"GET /openApi/spot/v1/trade/query": {wrapperSpotOrderReply}}, exp: 11,
			lookup: url.Values{"symbol": {"BTC-USDT"}, "clientOrderID": {"c11"}},
		},
		{
			name: "USDT-M client order ID", action: order.Modify{AssetType: asset.USDTMarginedFutures, ClientOrderID: "c21"},
			routes: map[string][]string{"GET /openApi/swap/v2/trade/order": {wrapperSwapOrderReply("")}}, exp: 21,
			lookup: url.Values{"symbol": {"BTC-USDT"}, "clientOrderId": {"c21"}},
		},
		{
			name: "spot lookup error", action: order.Modify{AssetType: asset.Spot, ClientOrderID: "c11"},
			routes: map[string][]string{"GET /openApi/spot/v1/trade/query": {`{"code":100404,"msg":"order not exist"}`}},
			lookup: url.Values{"symbol": {"BTC-USDT"}, "clientOrderID": {"c11"}}, err: order.ErrOrderNotFound,
		},
		{
			name: "USDT-M lookup error", action: order.Modify{AssetType: asset.USDTMarginedFutures, ClientOrderID: "c21"},
			routes: map[string][]string{"GET /openApi/swap/v2/trade/order": {`{"code":109421,"msg":"order not exist"}`}},
			lookup: url.Values{"symbol": {"BTC-USDT"}, "clientOrderId": {"c21"}}, err: order.ErrOrderNotFound,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, requests := wrapperTestServer(t, tc.routes)
			action := tc.action
			action.Pair = currency.NewBTCUSDT()
			orderID, err := ex.modifiedOrderID(t.Context(), &action)
			require.ErrorIs(t, err, tc.err, "modifiedOrderID must return the expected error")
			assert.Equal(t, tc.exp, orderID, "modifiedOrderID should return the order ID of the order the modification names")
			got := requests()
			if tc.lookup == nil {
				assert.Empty(t, got, "modifiedOrderID should look nothing up for a modification naming an order ID")
				return
			}
			require.Len(t, got, 1, "modifiedOrderID must look the order up once")
			assert.Equal(t, tc.lookup, got[0].params, "modifiedOrderID should look the order up by its client order ID")
			if tc.err != nil {
				assert.ErrorContains(t, err, "error fetching order to modify", "modifiedOrderID should say which lookup failed")
			}
		})
	}
}

func TestReplacementQuantity(t *testing.T) {
	t.Parallel()
	// A total below the udecimal_on backend's 19 decimal places is zero there, and refused
	tiny, tinyErr := decimal.MustFromFloat(1e-20).InexactFloat64(), error(nil)
	if tiny == 0 {
		tinyErr = order.ErrAmountIsInvalid
	}
	for _, tc := range []struct {
		name               string
		amount             float64
		original, executed types.Number
		exp                float64
		err                error
	}{
		{name: "existing total", original: 3, exp: 3},
		{name: "desired total", amount: 10, original: 3, exp: 10},
		{name: "smaller desired total", amount: 2, original: 3, exp: 2},
		{name: "desired total in the decimal backend's precision", amount: 1.2345678901234567e-6, original: 1, exp: decimal.MustFromFloat(1.2345678901234567e-6).InexactFloat64()},
		{name: "existing total in the decimal backend's precision", original: 1.2345678901234567e-6, exp: decimal.MustFromFloat(1.2345678901234567e-6).InexactFloat64()},
		{name: "desired total below the decimal backend's precision", amount: 1e-20, original: 1, exp: tiny, err: tinyErr},
		{name: "existing total below the decimal backend's precision", original: 1e-20, exp: tiny, err: tinyErr},
		{name: "desired total with a NaN existing total", amount: 2, original: types.Number(math.NaN()), exp: 2},
		{name: "desired total with an infinite existing total", amount: 2, original: types.Number(math.Inf(-1)), exp: 2},
		{name: "NaN executed quantity", amount: 2, original: 1, executed: types.Number(math.NaN()), err: errModifyPartlyExecuted},
		{name: "existing total less the executed quantity", original: 3, executed: 1, err: errModifyPartlyExecuted},
		{name: "desired total less the executed quantity", amount: 10, original: 10, executed: 4, err: errModifyPartlyExecuted},
		{name: "larger desired total", amount: 12, original: 10, executed: 4, err: errModifyPartlyExecuted},
		{name: "decimal arithmetic", amount: 0.3, original: 0.5, executed: 0.1, err: errModifyPartlyExecuted},
		{name: "desired total executed", amount: 4, original: 10, executed: 4, err: errModifyPartlyExecuted},
		{name: "desired total below the executed quantity", amount: 3, original: 10, executed: 4, err: errModifyPartlyExecuted},
		{name: "existing total executed", original: 1, executed: 1, err: errModifyPartlyExecuted},
		{name: "smallest executed quantity", amount: 2, original: 1, executed: 0.0001, err: errModifyPartlyExecuted},
		{name: "existing total of zero", err: order.ErrAmountIsInvalid},
		{name: "negative amount", amount: -1, original: 1, err: order.ErrAmountIsInvalid},
		{name: "NaN amount", amount: math.NaN(), original: 1, err: order.ErrAmountIsInvalid},
		{name: "infinite amount", amount: math.Inf(1), original: 1, err: order.ErrAmountIsInvalid},
		{name: "invalid amount of a partly executed order", amount: -1, original: 1, executed: 0.5, err: order.ErrAmountIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			quantity, err := replacementQuantity("16", tc.amount, tc.original, tc.executed)
			require.ErrorIs(t, err, tc.err, "replacementQuantity must return the expected error")
			assert.Equal(t, tc.exp, quantity, "replacementQuantity should return the desired total, or else the existing order's")
		})
	}
	_, err := replacementQuantity("16", 10, 10, 0.0001)
	assert.ErrorContains(t, err, "order 16 has executed 0.0001", "replacementQuantity should name the order and its executed quantity")
}

func TestCancelledReplacementQuantity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		amount              float64
		original, cancelled types.Number
		exp                 float64
		err                 error
	}{
		{name: "nothing executed by the cancellation", amount: 10, original: 10, exp: 10},
		{name: "existing total", original: 3, exp: 3},
		{name: "part executed by the cancellation", amount: 10, original: 10, cancelled: 4, err: errCancelledOrderExecuted},
		{name: "smallest quantity executed by the cancellation", amount: 10, original: 10, cancelled: 0.0001, err: errCancelledOrderExecuted},
		{name: "NaN quantity executed by the cancellation", amount: 10, original: 10, cancelled: types.Number(math.NaN()), err: errCancelledOrderExecuted},
		{name: "existing total less the cancellation's execution", original: 3, cancelled: 2, err: errCancelledOrderExecuted},
		{name: "desired total executed by the cancellation", amount: 10, original: 10, cancelled: 10, err: errCancelledOrderExecuted},
		{name: "more than the desired total executed by the cancellation", amount: 8, original: 10, cancelled: 9, err: errCancelledOrderExecuted},
		{name: "invalid amount", amount: math.NaN(), original: 10, err: order.ErrAmountIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			quantity, err := cancelledReplacementQuantity("16", tc.amount, tc.original, tc.cancelled)
			require.ErrorIs(t, err, tc.err, "cancelledReplacementQuantity must return the expected error")
			assert.Equal(t, tc.exp, quantity, "cancelledReplacementQuantity should return the desired total of an order the cancellation reports unexecuted")
		})
	}
	_, err := cancelledReplacementQuantity("16", 10, 10, 0.0001)
	assert.ErrorContains(t, err, "order 16 had executed 0.0001 when cancelled, and no replacement was placed", "cancelledReplacementQuantity should name the order and its final executed quantity")
	_, err = cancelledReplacementQuantity("16", math.NaN(), 10, 0)
	assert.NotErrorIs(t, err, errCancelledOrderExecuted, "cancelledReplacementQuantity should not report an invalid amount as an order cancelled without a replacement")
}

func TestCancellationRefused(t *testing.T) {
	t.Parallel()
	// badStatus returns the error the requester returns for a reply with an HTTP status other than 2xx
	badStatus := func(status int) error {
		return fmt.Errorf("BingX %w: %d raw response: <html></html>", request.ErrBadStatus, status)
	}
	for _, tc := range []struct {
		name    string
		err     error
		refused bool
	}{
		{name: "rate limit wait past the deadline", err: fmt.Errorf("%w: %w", errRequestNotSent, fmt.Errorf("rate limit delay of 1h0m0s will exceed deadline: %w", context.DeadlineExceeded)), refused: true},
		{name: "400 page", err: badStatus(http.StatusBadRequest), refused: true},
		{name: "403 page", err: badStatus(http.StatusForbidden), refused: true},
		{name: "418 page", err: badStatus(http.StatusTeapot), refused: true},
		{name: "429 page", err: badStatus(http.StatusTooManyRequests), refused: true},
		{name: "500 page", err: badStatus(http.StatusInternalServerError)},
		{name: "502 page", err: badStatus(http.StatusBadGateway)},
		{name: "504 page", err: badStatus(http.StatusGatewayTimeout)},
		{name: "spot order not found", err: fmt.Errorf("%w: %w", order.ErrOrderNotFound, &APIError{Code: 100404, Message: "order not exist"}), refused: true},
		{name: "USDT-M order not found", err: &APIError{Code: 109421, Message: "order not exist"}, refused: true},
		{name: "parameter error on an error status", err: fmt.Errorf("%w: %w", &APIError{Code: 109400, Message: "Invalid parameters"}, request.ErrBadStatus), refused: true},
		{name: "system busy", err: &APIError{Code: 100500, Message: "System busy"}},
		{name: "internal server error", err: &APIError{Code: 109500, Message: "Internal server error"}},
		{name: "network request exception", err: &APIError{Code: 109701, Message: "Network request exception"}},
		{name: "order system busy", err: &APIError{Code: 110500, Message: "Order system busy"}},
		{name: "service busy on the code of a parameter error", err: &APIError{Code: 109400, Message: "Internal service busy, please retry later"}},
		{name: "internal server error on an error status", err: fmt.Errorf("%w: %w", &APIError{Code: 109500, Message: "Internal server error"}, request.ErrBadStatus)},
		{name: "connection reset", err: errors.New("connection reset")},
		{name: "timeout", err: fmt.Errorf("request timed out: %w", context.DeadlineExceeded)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.refused, cancellationRefused(tc.err), "cancellationRefused should report only an answer showing the cancellation did nothing")
		})
	}
}

func TestFailedCancellationExecuted(t *testing.T) {
	t.Parallel()
	// Spot wraps the API error BingX refuses a cancellation with, as for an order not found
	refusal := fmt.Errorf("%w: %w", order.ErrOrderNotFound, &APIError{Code: 100404, Message: "order not exist"})
	noAnswer, lookupErr := errors.New("connection reset"), errors.New("lookup refused")
	type testCase struct {
		name, status  string
		cancelErr     error
		lookupErr     error
		exp           types.Number
		errs, notErrs []error
	}
	cases := []testCase{
		{name: "no answer, spot order cancelled", status: "CANCELED", cancelErr: noAnswer, exp: 2},
		{name: "no answer, USDT-M order cancelled", status: "CANCELLED", cancelErr: noAnswer, exp: 2},
		{name: "no answer, order expired", status: "EXPIRED", cancelErr: noAnswer, exp: 2},
		{name: "no answer, order filled", status: "FILLED", cancelErr: noAnswer, errs: []error{errCancelledOrderExecuted, noAnswer}, notErrs: []error{errCancelOutcomeUnknown}},
		{name: "no answer, new order", status: "NEW", cancelErr: noAnswer, errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown, noAnswer}},
		{name: "no answer, pending order", status: "PENDING", cancelErr: noAnswer, errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown, noAnswer}},
		{name: "no answer, partially filled order", status: "PARTIALLY_FILLED", cancelErr: noAnswer, errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown, noAnswer}},
		{name: "no answer, unknown status", status: "Unknown", cancelErr: noAnswer, errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown, noAnswer}},
		{name: "no answer, status that cannot be converted", status: "ODD", cancelErr: noAnswer, errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown, noAnswer}},
		{name: "no answer, failed lookup", cancelErr: noAnswer, lookupErr: lookupErr, errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown, noAnswer, lookupErr}},
		{name: "refusal, spot order cancelled", status: "CANCELED", cancelErr: refusal, errs: []error{errOrderNotOpen, errAPIResponse, order.ErrOrderNotFound}, notErrs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown}},
		{name: "refusal, USDT-M order cancelled", status: "CANCELLED", cancelErr: refusal, errs: []error{errOrderNotOpen, errAPIResponse}, notErrs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown}},
		{name: "refusal, order expired", status: "EXPIRED", cancelErr: refusal, errs: []error{errOrderNotOpen, errAPIResponse}, notErrs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown}},
		{name: "refusal, order filled", status: "FILLED", cancelErr: refusal, errs: []error{errCancelledOrderExecuted, errAPIResponse}, notErrs: []error{errOrderNotOpen, errCancelOutcomeUnknown}},
		{name: "refusal, new order", status: "NEW", cancelErr: refusal, errs: []error{errCancelReplaceFailed, errAPIResponse}, notErrs: []error{errCancelOutcomeUnknown}},
		{name: "refusal, pending order", status: "PENDING", cancelErr: refusal, errs: []error{errCancelReplaceFailed, errAPIResponse}, notErrs: []error{errCancelOutcomeUnknown}},
		{name: "refusal, partially filled order", status: "PARTIALLY_FILLED", cancelErr: refusal, errs: []error{errCancelReplaceFailed, errAPIResponse}, notErrs: []error{errCancelOutcomeUnknown}},
		{name: "refusal, unknown status", status: "Unknown", cancelErr: refusal, errs: []error{errCancelReplaceFailed, errAPIResponse}, notErrs: []error{errCancelOutcomeUnknown}},
		{name: "refusal, status that cannot be converted", status: "ODD", cancelErr: refusal, errs: []error{errCancelReplaceFailed, errAPIResponse}, notErrs: []error{errCancelOutcomeUnknown}},
		{name: "refusal, failed lookup", cancelErr: refusal, lookupErr: lookupErr, errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown, errAPIResponse, lookupErr}},
	}
	codes := []int64{100500, 109500, 109701, 110500}
	busy := make([]testCase, 0, 4*len(codes))
	for _, code := range codes {
		failure := &APIError{Code: code, Message: "busy"}
		name := "code " + strconv.FormatInt(code, 10)
		busy = append(busy,
			testCase{name: name + ", order cancelled", status: "CANCELLED", cancelErr: failure, exp: 2},
			testCase{name: name + ", order filled", status: "FILLED", cancelErr: failure, errs: []error{errCancelledOrderExecuted, failure}, notErrs: []error{errOrderNotOpen, errCancelOutcomeUnknown}},
			testCase{name: name + ", order still open", status: "NEW", cancelErr: failure, errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown, failure}},
			testCase{name: name + ", status that cannot be converted", status: "ODD", cancelErr: failure, errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown, failure}},
		)
	}
	for _, tc := range append(cases, busy...) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			executed, err := failedCancellationExecuted("16", tc.status, 2, tc.cancelErr, tc.lookupErr)
			assert.Equal(t, tc.exp, executed, "failedCancellationExecuted should return the executed quantity of an order a cancellation without an answer may have cancelled")
			if len(tc.errs) == 0 {
				assert.NoError(t, err, "failedCancellationExecuted should not error for an order a cancellation without an answer may have cancelled")
				return
			}
			for _, target := range tc.errs {
				assert.ErrorIs(t, err, target, "failedCancellationExecuted should return the outcome the cancellation's answer and the order's status show")
			}
			for _, target := range tc.notErrs {
				assert.NotErrorIs(t, err, target, "failedCancellationExecuted should not report another outcome")
			}
		})
	}

	for _, tc := range []struct {
		name, status string
		cancelErr    error
		lookupErr    error
		exp          string
	}{
		{name: "no answer, order still open", status: "NEW", cancelErr: noAnswer, exp: "cancelling order 16 got no answer showing its outcome, and the order is NEW, so no replacement was placed, although the cancellation may still land"},
		{name: "no answer, pending order", status: "PENDING", cancelErr: noAnswer, exp: "cancelling order 16 got no answer showing its outcome, and the order is PENDING, so no replacement was placed, although the cancellation may still land"},
		{name: "no answer, partly filled order", status: "PARTIALLYFILLED", cancelErr: noAnswer, exp: "cancelling order 16 got no answer showing its outcome, and the order is PARTIALLY_FILLED, so no replacement was placed, although the cancellation may still land"},
		{name: "no answer, unreadable status", status: "ODD", cancelErr: noAnswer, exp: `cancelling order 16 got no answer showing its outcome, and its status "ODD" does not show whether it was cancelled`},
		{name: "busy code, order still open", status: "NEW", cancelErr: &APIError{Code: 109500, Message: "Internal server error"}, exp: "cancelling order 16 got no answer showing its outcome, and the order is NEW, so no replacement was placed, although the cancellation may still land: BingX API error: code 109500 msg Internal server error"},
		{name: "refusal, order closed", status: "CANCELED", cancelErr: refusal, exp: "cancelling order 16 was refused, and the order is CANCELLED, so no replacement was placed"},
		{name: "refusal, order still open", status: "NEW", cancelErr: refusal, exp: "cancelling order 16 was refused, so no replacement was placed"},
		{name: "refusal, unreadable status", status: "ODD", cancelErr: refusal, exp: `cancelling order 16 was refused, and its status "ODD" does not show whether it is still open`},
		{name: "failed lookup", cancelErr: refusal, lookupErr: lookupErr, exp: "cancelling order 16 failed, and so did looking it up again"},
	} {
		t.Run(tc.name+" message", func(t *testing.T) {
			t.Parallel()
			_, err := failedCancellationExecuted("16", tc.status, 2, tc.cancelErr, tc.lookupErr)
			assert.ErrorContains(t, err, tc.exp, "failedCancellationExecuted should name the order and its outcome")
		})
	}
}

func TestOrderOpenToModify(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status string
		orderType    OrderType // LIMIT when unset
		err          error
	}{
		{name: "new order", status: "NEW"},
		{name: "pending order", status: "PENDING"},
		{name: "partially filled spot order", status: "PARTIALLY_FILLED"},
		{name: "partially filled USDT-M order", status: "PARTIALLYFILLED"},
		{name: "unknown status", status: "Unknown"},
		{name: "status that cannot be converted", status: "ODD"},
		{name: "spot order cancelled", status: "CANCELED", err: errOrderNotOpen},
		{name: "USDT-M order cancelled", status: "CANCELLED", err: errOrderNotOpen},
		{name: "order filled", status: "FILLED", err: errOrderNotOpen},
		{name: "order expired", status: "EXPIRED", err: errOrderNotOpen},
		{name: "order failed", status: "FAILED", err: errOrderNotOpen},
		{name: "open planned reverse", status: "NEW", orderType: "TRIGGER_REVERSE_MARKET", err: order.ErrUnrecognisedOrderType},
		{name: "planned reverse of an unknown status", status: "Unknown", orderType: "TRIGGER_REVERSE_MARKET", err: order.ErrUnrecognisedOrderType},
		{name: "planned reverse of a status that cannot be converted", status: "ODD", orderType: "TRIGGER_REVERSE_MARKET", err: order.ErrUnrecognisedOrderType},
		{name: "planned reverse cancelled", status: "CANCELLED", orderType: "TRIGGER_REVERSE_MARKET", err: errOrderNotOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := orderOpenToModify("16", cmp.Or(tc.orderType, OrderTypeLimit), tc.status)
			if tc.err == nil {
				assert.NoError(t, err, "orderOpenToModify should not error for an order its lookup shows neither closed nor of an unknown type")
				return
			}
			assert.ErrorIs(t, err, tc.err, "orderOpenToModify should refuse an order its lookup shows closed or of an unknown type")
			assert.ErrorContains(t, err, "order 16", "orderOpenToModify should name the order")
		})
	}
}

func TestCancelSpotOrderForReplacement(t *testing.T) {
	t.Parallel()
	cancelledLookup := `{"code":0,"data":{"symbol":"BTC-USDT","orderId":11,"price":"10","origQty":"3","executedQty":"2","status":"CANCELED","type":"LIMIT","side":"BUY"}}`
	notFound := `{"code":100404,"msg":"order not exist"}`
	ex, requests := wrapperTestServer(t, map[string][]string{
		"POST /openApi/spot/v1/trade/cancel": {wrapperSpotCancelledReply(11, "1"), wrapperNoReply, notFound, notFound},
		"GET /openApi/spot/v1/trade/query":   {cancelledLookup, cancelledLookup, `{"code":100001,"msg":"signature"}`},
	})
	executed, err := ex.cancelSpotOrderForReplacement(t.Context(), currency.NewBTCUSDT(), 11)
	require.NoError(t, err, "cancelSpotOrderForReplacement must not error")
	assert.Equal(t, types.Number(1), executed, "cancelSpotOrderForReplacement should return the quantity the cancellation reports executed")
	assert.Len(t, requests(), 1, "cancelSpotOrderForReplacement should not look up an order its cancellation cancelled")

	executed, err = ex.cancelSpotOrderForReplacement(t.Context(), currency.NewBTCUSDT(), 11)
	require.NoError(t, err, "cancelSpotOrderForReplacement must not error for an order its lookup shows cancelled after a cancellation BingX did not answer")
	assert.Equal(t, types.Number(2), executed, "cancelSpotOrderForReplacement should return the quantity the lookup after a cancellation without an answer reports executed")
	got := requests()
	require.Len(t, got, 3, "cancelSpotOrderForReplacement must look the order up again after a cancellation without an answer")
	assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "orderId": {"11"}}, got[2].params, "cancelSpotOrderForReplacement should look the order up by its order ID")

	_, err = ex.cancelSpotOrderForReplacement(t.Context(), currency.NewBTCUSDT(), 11)
	assert.ErrorIs(t, err, errOrderNotOpen, "cancelSpotOrderForReplacement should report an order its lookup shows cancelled after BingX refused the cancellation as no longer open")
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "cancelSpotOrderForReplacement should return the cancellation's error")

	_, err = ex.cancelSpotOrderForReplacement(t.Context(), currency.NewBTCUSDT(), 11)
	assert.ErrorIs(t, err, errCancelOutcomeUnknown, "cancelSpotOrderForReplacement should report the outcome as unknown when the lookup fails")
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "cancelSpotOrderForReplacement should return the cancellation's error")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "cancelSpotOrderForReplacement should return the lookup's error")

	t.Run("lookup of another pair", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{
			"POST /openApi/spot/v1/trade/cancel": {wrapperNoReply},
			"GET /openApi/spot/v1/trade/query":   {strings.Replace(cancelledLookup, "BTC-USDT", "BTC-USDC", 1)},
		})
		_, err := ex.cancelSpotOrderForReplacement(t.Context(), currency.NewBTCUSDT(), 11)
		assert.ErrorIs(t, err, errCancelOutcomeUnknown, "cancelSpotOrderForReplacement should report the outcome as unknown when the lookup names another pair")
		assert.ErrorIs(t, err, errModifyPairMismatch, "cancelSpotOrderForReplacement should say the lookup names another pair")
	})

	t.Run("cancellation that times out", func(t *testing.T) {
		t.Parallel()
		var cancellations atomic.Int32
		ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
			// The server notices the client giving up, which ends the request's context, only once the body is read
			_, err := io.Copy(io.Discard, r.Body)
			assert.NoError(t, err, "reading the request body should not error")
			var reply string
			switch route := r.Method + " " + r.URL.Path; route {
			case "POST /openApi/spot/v1/trade/cancel":
				if cancellations.Add(1) == 1 {
					select {
					case <-r.Context().Done():
					case <-time.After(5 * time.Second):
					}
					return
				}
				// A cancellation sent again finds the order its first cancelled gone
				reply = notFound
			case "GET /openApi/spot/v1/trade/query":
				reply = cancelledLookup
			default:
				assert.Failf(t, "unexpected request", "%s should not be requested", route)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, err = io.WriteString(w, reply)
			assert.NoError(t, err, "WriteString should not error")
		})
		// Long enough for a request to arrive while the package's parallel tests load the machine
		require.NoError(t, ex.SetHTTPClientTimeout(time.Second), "SetHTTPClientTimeout must not error")
		executed, err := ex.cancelSpotOrderForReplacement(t.Context(), currency.NewBTCUSDT(), 11)
		require.NoError(t, err, "cancelSpotOrderForReplacement must not error for an order its lookup shows cancelled after the cancellation timed out")
		assert.Equal(t, types.Number(2), executed, "cancelSpotOrderForReplacement should return the quantity the lookup reports executed")
		assert.Equal(t, int32(1), cancellations.Load(), "cancelSpotOrderForReplacement should send a cancellation that timed out once")
	})
}

// wrapperFailedCancellationCase is a cancel-replace whose cancellation fails: the cancellation's reply, the reply to the
// lookup that follows it, and the quantity the replacement places, or else the errors the cancel-replace returns
type wrapperFailedCancellationCase struct {
	name, cancel, lookup, quantity string
	errs, notErrs                  []error
}

// wrapperRateLimited stands for a cancellation the rate limiter refuses before sending it, which
// wrapperRefuseByRateLimit sets up
const wrapperRateLimited = "rate limited"

// wrapperRefuseByRateLimit turns the exchange's rate limiter on with the budget of endpoint f, one request a minute,
// spent, and returns a context whose deadline the endpoint's next request cannot meet, so the limiter refuses that
// request without sending it while other requests go through. One sent without the context goes out once the minute is
// over, so its test fails rather than hangs
func wrapperRefuseByRateLimit(t *testing.T, ex *Exchange, f request.EndpointLimit) context.Context {
	t.Helper()
	ex.Requester.GetRateLimiterDefinitions()[f] = request.NewRateLimitWithWeight(time.Minute, 1, 1)
	require.NoError(t, ex.EnableRateLimiter(), "EnableRateLimiter must not error")
	require.NoError(t, ex.Requester.InitiateRateLimit(t.Context(), f), "InitiateRateLimit must spend the endpoint's budget")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// wrapperSendFailureCases returns cases of cancellations that fail before reaching BingX's order system, made from the
// refusal and no answer cases given with each lookup outcome. A rate limit wait past the deadline, which sends nothing,
// and a 403 page, which turns the cancellation away, end as a refusal does, while a 504 page leaves the outcome
// unknown, as no answer does
func wrapperSendFailureCases(cases []wrapperFailedCancellationCase) []wrapperFailedCancellationCase {
	var derived []wrapperFailedCancellationCase
	for _, failure := range []struct {
		name, cancel, like string
		err                error
	}{
		{name: "rate limit wait past the deadline", cancel: wrapperRateLimited, like: "refusal", err: errRequestNotSent},
		{name: "403 page", cancel: wrapperStatusReply(http.StatusForbidden, "<html><title>403 Forbidden</title></html>"), like: "refusal", err: request.ErrBadStatus},
		{name: "504 page", cancel: wrapperStatusReply(http.StatusGatewayTimeout, "<html><title>504 Gateway Time-out</title></html>"), like: "no answer", err: request.ErrBadStatus},
	} {
		for _, tc := range cases {
			outcome, ok := strings.CutPrefix(tc.name, failure.like+", ")
			if !ok {
				continue
			}
			tc.name, tc.cancel = failure.name+", "+outcome, failure.cancel
			errs := make([]error, len(tc.errs))
			for i, err := range tc.errs {
				// The refusal cases' order not found error is the code BingX refused them with, in whose place these
				// failures return their own
				if errors.Is(err, order.ErrOrderNotFound) {
					err = failure.err
				}
				errs[i] = err
			}
			tc.errs = errs
			derived = append(derived, tc)
		}
	}
	return derived
}

func TestCheckReplacementClientOrderID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		a                       asset.Item
		clientOrderID, replaced string
		err                     error
	}{
		{name: "spot without one", a: asset.Spot},
		{name: "spot letters, digits and an underscore", a: asset.Spot, clientOrderID: "Az_09"},
		{name: "spot underscore alone", a: asset.Spot, clientOrderID: "_"},
		{name: "spot 40 characters", a: asset.Spot, clientOrderID: strings.Repeat("a", 40)},
		{name: "spot 41 characters", a: asset.Spot, clientOrderID: strings.Repeat("a", 41), err: errInvalidClientOrderID},
		{name: "spot hyphen", a: asset.Spot, clientOrderID: "a-b", err: errInvalidClientOrderID},
		{name: "spot bracket", a: asset.Spot, clientOrderID: "a[b", err: errInvalidClientOrderID},
		{name: "spot replaced order's own", a: asset.Spot, clientOrderID: "c11", replaced: "c11", err: errClientOrderIDReused},
		{name: "spot replaced order's own in upper case", a: asset.Spot, clientOrderID: "C11", replaced: "c11"},
		{name: "USDT-M without one", a: asset.USDTMarginedFutures},
		{name: "USDT-M letters, digits, an underscore and a hyphen", a: asset.USDTMarginedFutures, clientOrderID: "Az_0-9"},
		{name: "USDT-M hyphen alone", a: asset.USDTMarginedFutures, clientOrderID: "-"},
		{name: "USDT-M 40 characters", a: asset.USDTMarginedFutures, clientOrderID: strings.Repeat("a", 40)},
		{name: "USDT-M 41 characters", a: asset.USDTMarginedFutures, clientOrderID: strings.Repeat("a", 41), err: errInvalidClientOrderID},
		{name: "USDT-M comma", a: asset.USDTMarginedFutures, clientOrderID: "a,b", err: errInvalidClientOrderID},
		{name: "USDT-M bracket", a: asset.USDTMarginedFutures, clientOrderID: "a[b", err: errInvalidClientOrderID},
		{name: "USDT-M replaced order's own", a: asset.USDTMarginedFutures, clientOrderID: "c11", replaced: "c11", err: errClientOrderIDReused},
		{name: "USDC-M replaced order's own in upper case", a: asset.USDCMarginedFutures, clientOrderID: "C11", replaced: "c11", err: errClientOrderIDReused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, checkReplacementClientOrderID(tc.a, tc.clientOrderID, tc.replaced), tc.err, "checkReplacementClientOrderID should refuse only the replaced order's ID and a format BingX does not take")
		})
	}
}

func TestCheckReplacementSize(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.Name = t.Name()
	pair, other := currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)
	require.NoError(t, limits.Load([]limits.MinMaxLevel{
		{Key: key.NewExchangeAssetPair(ex.Name, asset.Spot, pair), MinNotional: 0.1, MaximumQuoteAmount: 7, PriceStepIncrementSize: 0.01, AmountStepIncrementSize: 0.000001},
		{Key: key.NewExchangeAssetPair(ex.Name, asset.Spot, other), MinNotional: 6},
		{Key: key.NewExchangeAssetPair(ex.Name, asset.USDTMarginedFutures, pair), MinNotional: 2, MinimumBaseAmount: 0.0002, PriceStepIncrementSize: 0.1, AmountStepIncrementSize: 0.0001},
	}), "Load must not error")
	for _, tc := range []struct {
		name            string
		a               asset.Item
		quantity, price float64
		unlimited       bool
		err             error
		message         string
	}{
		{name: "spot at the minimum value", a: asset.Spot, quantity: 0.000001, price: 100000},
		{name: "spot below the minimum value", a: asset.Spot, quantity: 0.000001, price: 99999.99, err: limits.ErrNotionalValue},
		{name: "spot below the minimum value once its quantity is truncated", a: asset.Spot, quantity: 0.0000019, price: 60000, err: limits.ErrNotionalValue},
		{name: "spot below the minimum value once its price is truncated", a: asset.Spot, quantity: 3, price: 0.0399, err: limits.ErrNotionalValue},
		{name: "spot at the maximum value", a: asset.Spot, quantity: 100, price: 0.07},
		{name: "spot above the maximum value", a: asset.Spot, quantity: 100.000001, price: 0.07, err: errReplacementAboveMaximum},
		{name: "spot at the maximum value once its quantity is truncated", a: asset.Spot, quantity: 100.0000009, price: 0.07},
		{name: "spot at the maximum value once its price is truncated", a: asset.Spot, quantity: 100, price: 0.079},
		{name: "spot without a price", a: asset.Spot, quantity: 100},
		{name: "spot without a price or a quantity once truncated", a: asset.Spot, quantity: 0.0000009, err: limits.ErrAmountBelowMin, message: "9e-07 truncates to zero"},
		{name: "spot without a price once truncated", a: asset.Spot, quantity: 100, price: 0.0099, err: limits.ErrPriceBelowMin, message: "0.0099 truncates to zero"},
		{name: "USDT-M at both minimums", a: asset.USDTMarginedFutures, quantity: 0.0002, price: 10000},
		{name: "USDT-M without a maximum value", a: asset.USDTMarginedFutures, quantity: 100, price: 90000},
		{name: "USDT-M below the minimum value", a: asset.USDTMarginedFutures, quantity: 0.0002, price: 9999.9, err: limits.ErrNotionalValue},
		{name: "USDT-M below the minimum quantity", a: asset.USDTMarginedFutures, quantity: 0.0001, price: 90000, err: limits.ErrAmountBelowMin},
		{name: "USDT-M below the minimum quantity once truncated", a: asset.USDTMarginedFutures, quantity: 0.00019, price: 90000, err: limits.ErrAmountBelowMin},
		{name: "USDT-M without a price", a: asset.USDTMarginedFutures, quantity: 0.0002},
		{name: "USDT-M without a price below the minimum quantity", a: asset.USDTMarginedFutures, quantity: 0.0001, err: limits.ErrAmountBelowMin},
		{name: "USDT-M at both minimums once truncated", a: asset.USDTMarginedFutures, quantity: 0.00025, price: 10000.05},
		{name: "USDT-M below the minimum value once its quantity is truncated", a: asset.USDTMarginedFutures, quantity: 0.00029, price: 9000, err: limits.ErrNotionalValue},
		{name: "USDT-M below the minimum value once its price is truncated", a: asset.USDTMarginedFutures, quantity: 0.0003, price: 6666.67, err: limits.ErrNotionalValue},
		{name: "asset without loaded limits", a: asset.USDCMarginedFutures, quantity: 0.00001, price: 1},
		{name: "unlimited order of one step at a price of one step", a: asset.USDTMarginedFutures, quantity: 0.0001, price: 0.1, unlimited: true},
		{name: "unlimited order without a quantity once truncated", a: asset.USDTMarginedFutures, quantity: 0.00009, price: 90000, unlimited: true, err: limits.ErrAmountBelowMin, message: "9e-05 truncates to zero"},
		{name: "unlimited order without a price once truncated", a: asset.USDTMarginedFutures, quantity: 0.0001, price: 0.09, unlimited: true, err: limits.ErrPriceBelowMin, message: "0.09 truncates to zero"},
		{name: "unlimited order without a price", a: asset.USDTMarginedFutures, quantity: 0.0001, unlimited: true},
		{name: "unlimited order without a quantity", a: asset.USDTMarginedFutures, price: 0.1, unlimited: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ex.checkReplacementSize(tc.a, pair, tc.quantity, tc.price, !tc.unlimited)
			assert.ErrorIs(t, err, tc.err, "checkReplacementSize should refuse only a replacement outside the loaded limits or with a value that truncates to zero")
			if tc.message != "" {
				assert.ErrorContains(t, err, tc.message, "checkReplacementSize should name the value that truncates to zero")
			}
		})
	}
	t.Run("another pair's limits", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, ex.checkReplacementSize(asset.Spot, pair, 1, 5, true), "checkReplacementSize should not check a pair against another's limits")
		assert.ErrorIs(t, ex.checkReplacementSize(asset.Spot, other, 1, 5, true), limits.ErrNotionalValue, "checkReplacementSize should check a pair against its own limits")
	})
}

func TestTruncatedModification(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.Name = t.Name()
	pair, other := currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)
	require.NoError(t, limits.Load([]limits.MinMaxLevel{
		{Key: key.NewExchangeAssetPair(ex.Name, asset.Spot, pair), PriceStepIncrementSize: 0.01, AmountStepIncrementSize: 0.001},
		{Key: key.NewExchangeAssetPair(ex.Name, asset.Spot, other), PriceStepIncrementSize: 1, AmountStepIncrementSize: 0.1},
		{Key: key.NewExchangeAssetPair(ex.Name, asset.USDTMarginedFutures, pair), PriceStepIncrementSize: 0.1, AmountStepIncrementSize: 0.0001},
	}), "Load must not error")
	for _, tc := range []struct {
		name                string
		a                   asset.Item
		orderType           OrderType
		ownAmount, ownPrice types.Number
		amount, price       float64
		expAmount, expPrice float64
	}{
		{name: "spot", a: asset.Spot, orderType: OrderTypeLimit, amount: 3.0019, price: 11.019, expAmount: 3.001, expPrice: 11.01},
		{name: "USDT-M", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit, amount: 3.00019, price: 11.19, expAmount: 3.0001, expPrice: 11.1},
		{name: "stop limit order", a: asset.USDTMarginedFutures, orderType: OrderTypeStop, amount: 3.00019, price: 11.19, expAmount: 3.0001, expPrice: 11.1},
		{name: "take profit limit order", a: asset.USDTMarginedFutures, orderType: OrderTypeTakeProfit, amount: 3.00019, price: 11.19, expAmount: 3.0001, expPrice: 11.1},
		{name: "conditional limit order", a: asset.USDTMarginedFutures, orderType: OrderTypeTriggerLimit, amount: 3.00019, price: 11.19, expAmount: 3.0001, expPrice: 11.1},
		{name: "spot stop limit order", a: asset.Spot, orderType: OrderTypeTakeStopLimit, amount: 3.0019, price: 11.019, expAmount: 3.001, expPrice: 11.01},
		{name: "values on their steps", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit, amount: 3.0001, price: 11.1, expAmount: 3.0001, expPrice: 11.1},
		{name: "values of one step", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit, amount: 0.0001, price: 0.1, expAmount: 0.0001, expPrice: 0.1},
		{name: "rounding errors", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit, amount: 0.30000000000000004, price: 11.100000000000001, expAmount: 0.3, expPrice: 11.1},
		{name: "values left out", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit},
		{name: "order's own values past the steps", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit, ownAmount: 3.00019, ownPrice: 11.19, amount: 3.00019, price: 11.19, expAmount: 3.00019, expPrice: 11.19},
		{name: "raises by less than a step from between two steps", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit, ownAmount: 3.00013, ownPrice: 11.13, amount: 3.00019, price: 11.19, expAmount: 3.00013, expPrice: 11.13},
		{name: "raises to the next step from between two steps", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit, ownAmount: 3.00013, ownPrice: 11.13, amount: 3.00021, price: 11.21, expAmount: 3.0002, expPrice: 11.2},
		{name: "reductions by less than a step from between two steps", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit, ownAmount: 3.00019, ownPrice: 11.19, amount: 3.00013, price: 11.13, expAmount: 3.0001, expPrice: 11.1},
		{name: "reductions by less than a step from a step", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit, ownAmount: 3.0001, ownPrice: 11.1, amount: 3.00009, price: 11.09, expAmount: 3, expPrice: 11},
		{name: "values below a step", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit, ownAmount: 3, ownPrice: 11, amount: 0.00009, price: 0.09, expAmount: 0.00009, expPrice: 0.09},
		{name: "price a stop market order does not take", a: asset.USDTMarginedFutures, orderType: OrderTypeStopMarket, amount: 3.00019, price: 11.19, expAmount: 3.0001, expPrice: 11.19},
		{name: "trailing distance", a: asset.USDTMarginedFutures, orderType: OrderTypeTrailingStopMarket, amount: 3.00019, price: 11.19, expAmount: 3.0001, expPrice: 11.19},
		{name: "infinite amount", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit, amount: math.Inf(1), expAmount: math.Inf(1)},
		{name: "negative amount", a: asset.USDTMarginedFutures, orderType: OrderTypeLimit, amount: -1, expAmount: -1},
		{name: "asset without loaded limits", a: asset.USDCMarginedFutures, orderType: OrderTypeLimit, amount: 0.00009, price: 0.09, expAmount: 0.00009, expPrice: 0.09},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			action := order.Modify{Exchange: ex.Name, Pair: pair, AssetType: tc.a, OrderID: "21", Amount: tc.amount, Price: tc.price, TriggerPrice: 0.09, NewClientOrderID: "n22", TimeInForce: order.PostOnly}
			given := action
			truncated := ex.truncatedModification(tc.a, &given, tc.orderType, tc.ownAmount, tc.ownPrice)
			assert.Equal(t, action, given, "truncatedModification should leave the modification it is given as it is")
			action.Amount, action.Price = tc.expAmount, tc.expPrice
			assert.Equal(t, &action, truncated, "truncatedModification should truncate the amount and price the modification changes, and nothing else")
		})
	}
	t.Run("another pair's steps", func(t *testing.T) {
		t.Parallel()
		truncated := ex.truncatedModification(asset.Spot, &order.Modify{Pair: other, Amount: 3.0019, Price: 11.019}, OrderTypeLimit, 2, 10)
		assert.Equal(t, &order.Modify{Pair: other, Amount: 3, Price: 11}, truncated, "truncatedModification should truncate to the pair's own steps")
	})
}

func TestReplaceSpotOrder(t *testing.T) {
	t.Parallel()
	pair := currency.NewBTCUSDT()
	ex, requests := wrapperTestServer(t, map[string][]string{
		"GET /openApi/spot/v1/trade/query": {
			wrapperSpotOrderReply,
			`{"code":0,"data":{"symbol":"BTC-USDT","orderId":13,"price":"0","stopPrice":"9","origQty":"1","executedQty":"0","status":"NEW","type":"TAKE_STOP_MARKET","side":"SELL"}}`,
		},
		"POST /openApi/spot/v1/trade/cancel": {wrapperSpotCancelledReply(11, "0"), wrapperSpotCancelledReply(13, "0")},
		"POST /openApi/spot/v1/trade/order": {
			wrapperSpotPlacedReply,
			`{"code":0,"data":{"symbol":"BTC-USDT","orderId":14,"transactTime":1700000000003,"stopPrice":"8","origQty":"1","executedQty":"0","status":"NEW","type":"TAKE_STOP_MARKET","side":"SELL"}}`,
		},
	})
	// What the first replacement is worth, while the second has no price to value it at
	require.NoError(t, limits.Load([]limits.MinMaxLevel{{Key: key.NewExchangeAssetPair(ex.Name, asset.Spot, pair), MinNotional: 22, MaximumQuoteAmount: 22}}), "Load must not error")
	resp, err := ex.replaceSpotOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.Spot, OrderID: "11", Price: 11, NewClientOrderID: "n12"}, 11)
	require.NoError(t, err, "replaceSpotOrder must not error")
	got := requests()
	require.Len(t, got, 3, "replaceSpotOrder must fetch the order, cancel it and then place its replacement")
	assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "orderId": {"11"}}, got[0].params, "replaceSpotOrder should fetch the order")
	assert.Equal(t, "/openApi/spot/v1/trade/cancel", got[1].path, "replaceSpotOrder should cancel the order before placing its replacement")
	assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "orderId": {"11"}}, got[1].params, "replaceSpotOrder should cancel the order by its order ID")
	assert.Equal(t, url.Values{
		"symbol":           {"BTC-USDT"},
		"side":             {"BUY"},
		"type":             {"LIMIT"},
		"price":            {"11"},
		"quantity":         {"2"},
		"newClientOrderId": {"n12"},
	}, got[2].params, "replaceSpotOrder should place the order's total, keeping what the modification leaves unchanged")
	assert.Equal(t, "12", resp.OrderID, "replaceSpotOrder should return the replacement's order ID")
	assert.Equal(t, "n12", resp.ClientOrderID, "replaceSpotOrder should return the replacement's client order ID")
	assert.Equal(t, 11.0, resp.Price, "replaceSpotOrder should return the replacement's price")
	assert.Equal(t, 2.0, resp.Amount, "replaceSpotOrder should return the replacement's amount")
	assert.Equal(t, 2.0, resp.RemainingAmount, "replaceSpotOrder should return the replacement's unfilled amount")
	assert.Equal(t, order.Pending, resp.Status, "replaceSpotOrder should return the replacement's status")
	assert.Equal(t, order.Limit, resp.Type, "replaceSpotOrder should return the replacement's type")
	assert.Equal(t, order.Buy, resp.Side, "replaceSpotOrder should return the replacement's side")
	assert.Equal(t, order.UnknownTIF, resp.TimeInForce, "replaceSpotOrder should report no time in force for a modification without one, as spot orders report none")
	assert.Equal(t, time.UnixMilli(1700000000002), resp.LastUpdated, "replaceSpotOrder should date the replacement by its placement")

	resp, err = ex.replaceSpotOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.Spot, OrderID: "13", TriggerPrice: 8}, 13)
	require.NoError(t, err, "replaceSpotOrder must not error")
	assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "side": {"SELL"}, "type": {"TAKE_STOP_MARKET"}, "stopPrice": {"8"}, "quantity": {"1"}}, requests()[5].params, "replaceSpotOrder should replace a stop market order without a price")
	assert.Equal(t, 8.0, resp.TriggerPrice, "replaceSpotOrder should return the replacement's trigger price")

	for name, tc := range map[string]struct {
		orderType, side, lookup string
		action                  order.Modify
		minimum, maximum, step  float64
		err                     error
	}{
		"client order ID of the order to replace":                  {action: order.Modify{Price: 11, NewClientOrderID: "c11"}, err: errClientOrderIDReused},
		"client order ID with a hyphen":                            {action: order.Modify{Price: 11, NewClientOrderID: "c-12"}, err: errInvalidClientOrderID},
		"client order ID with a hyphen and no other change":        {action: order.Modify{NewClientOrderID: "c-12"}, err: errInvalidClientOrderID},
		"price below the pair's minimum value":                     {action: order.Modify{Price: 11}, minimum: 23, err: limits.ErrNotionalValue},
		"amount below the pair's minimum value":                    {action: order.Modify{Amount: 1}, minimum: 15, err: limits.ErrNotionalValue},
		"price above the pair's maximum value":                     {action: order.Modify{Price: 12}, maximum: 23, err: errReplacementAboveMaximum},
		"sell order's price above the maximum value":               {side: "SELL", action: order.Modify{Price: 12}, maximum: 23, err: errReplacementAboveMaximum},
		"amount above the pair's maximum value":                    {action: order.Modify{Amount: 3}, maximum: 23, err: errReplacementAboveMaximum},
		"stop limit order's price below the minimum value":         {orderType: "TAKE_STOP_LIMIT", action: order.Modify{Price: 11}, minimum: 23, err: limits.ErrNotionalValue},
		"trigger order's amount above the maximum value":           {orderType: "TRIGGER_LIMIT", action: order.Modify{Amount: 3}, maximum: 23, err: errReplacementAboveMaximum},
		"own client order ID beside other settings":                {action: order.Modify{ClientOrderID: "c11", NewClientOrderID: "c11", Type: order.Limit, Side: order.Buy, TimeInForce: order.GoodTillCancel, Price: 11, Amount: 3, TriggerPrice: 9}, err: errClientOrderIDReused},
		"value below the minimum beside other settings":            {action: order.Modify{ClientOrderID: "c11", NewClientOrderID: "n12", Type: order.Limit, Side: order.Buy, TimeInForce: order.GoodTillCancel, Price: 11, Amount: 1, TriggerPrice: 9}, minimum: 15, err: limits.ErrNotionalValue},
		"amount below a step":                                      {action: order.Modify{Price: 11, Amount: 0.4}, err: limits.ErrAmountBelowMin},
		"price below a step":                                       {action: order.Modify{Price: 0.4}, err: limits.ErrPriceBelowMin},
		"amount changed by less than a step":                       {action: order.Modify{Amount: 2.4}, err: errModifyNoChange},
		"price changed by less than a step":                        {action: order.Modify{Price: 10.4}, err: errModifyNoChange},
		"stop limit order's price raised by less than a step":      {orderType: "TAKE_STOP_LIMIT", action: order.Modify{Price: 10.4}, err: errModifyNoChange},
		"trigger order's price raised by less than a step":         {orderType: "TRIGGER_LIMIT", action: order.Modify{Price: 10.4}, err: errModifyNoChange},
		"own amount and price between two steps":                   {action: order.Modify{Price: 10, Amount: 2}, step: 4, err: errModifyNoChange},
		"own amount of a partly filled order between two steps":    {lookup: strings.Replace(wrapperSpotPartlyFilledOrderReply, `"origQty":"3"`, `"origQty":"3.5"`, 1), action: order.Modify{Amount: 3.5}, step: 1, err: errModifyNoChange},
		"amount raised by less than a step from between two steps": {action: order.Modify{Amount: 3}, step: 4, err: errModifyNoChange},
		"own amount below a step beside a new price":               {action: order.Modify{Price: 12}, step: 4, err: limits.ErrAmountBelowMin},
		"own price below a step beside a new amount":               {action: order.Modify{Amount: 32}, step: 16, err: limits.ErrPriceBelowMin},
		"NaN amount":                                                              {action: order.Modify{Price: 11, Amount: math.NaN()}, err: order.ErrAmountIsInvalid},
		"price of an order of another base":                                       {lookup: strings.Replace(wrapperSpotOrderReply, "BTC-USDT", "ETH-USDT", 1), action: order.Modify{Price: 11}, err: errModifyPairMismatch},
		"amount of an order of another base":                                      {lookup: strings.Replace(wrapperSpotOrderReply, "BTC-USDT", "ETH-USDT", 1), action: order.Modify{Amount: 3}, err: errModifyPairMismatch},
		"price of an order of another quote":                                      {lookup: strings.Replace(wrapperSpotOrderReply, "BTC-USDT", "BTC-USDC", 1), action: order.Modify{Price: 11}, err: errModifyPairMismatch},
		"amount of an order of another quote":                                     {lookup: strings.Replace(wrapperSpotOrderReply, "BTC-USDT", "BTC-USDC", 1), action: order.Modify{Amount: 3}, err: errModifyPairMismatch},
		"price of an order without a symbol":                                      {lookup: strings.Replace(wrapperSpotOrderReply, "BTC-USDT", "", 1), action: order.Modify{Price: 11}, err: errModifyPairMismatch},
		"amount of an order without a symbol":                                     {lookup: strings.Replace(wrapperSpotOrderReply, "BTC-USDT", "", 1), action: order.Modify{Amount: 3}, err: errModifyPairMismatch},
		"amount of an order of an unknown type":                                   {orderType: "ICEBERG", action: order.Modify{Amount: 3}, err: order.ErrUnrecognisedOrderType},
		"reduced amount of an order of an unknown type modified as a limit order": {orderType: "ICEBERG", action: order.Modify{Type: order.Limit, Amount: 1}, err: order.ErrUnrecognisedOrderType},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, requests := wrapperTestServer(t, map[string][]string{
				"GET /openApi/spot/v1/trade/query": {strings.NewReplacer(`"orderId":11`, `"orderId":11,"clientOrderID":"c11"`, "LIMIT", cmp.Or(tc.orderType, "LIMIT"), "BUY", cmp.Or(tc.side, "BUY")).Replace(cmp.Or(tc.lookup, wrapperSpotOrderReply))},
			})
			require.NoError(t, limits.Load([]limits.MinMaxLevel{{Key: key.NewExchangeAssetPair(ex.Name, asset.Spot, pair), MinNotional: tc.minimum, MaximumQuoteAmount: tc.maximum, PriceStepIncrementSize: cmp.Or(tc.step, 0.5), AmountStepIncrementSize: cmp.Or(tc.step, 0.5)}}), "Load must not error")
			action := tc.action
			action.Exchange, action.Pair, action.AssetType = ex.Name, pair, asset.Spot
			if action.ClientOrderID == "" {
				action.OrderID = "11"
			}
			_, err := ex.replaceSpotOrder(t.Context(), &action, 11)
			assert.ErrorIs(t, err, tc.err, "replaceSpotOrder should refuse the modification with the expected error")
			assert.Len(t, requests(), 1, "replaceSpotOrder should refuse the modification before cancelling the order")
		})
	}

	t.Run("carried values", func(t *testing.T) {
		t.Parallel()
		existing := `{"code":0,"data":{"symbol":"BTC-USDT","orderId":15,"price":"12","stopPrice":"11","origQty":"3","executedQty":"0","status":"NEW","type":"TRIGGER_LIMIT","side":"SELL"}}`
		placed := `{"code":0,"data":{"symbol":"BTC-USDT","orderId":16,"price":"13","stopPrice":"12","origQty":"3","executedQty":"0","status":"NEW","type":"TRIGGER_LIMIT","side":"SELL"}}`
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/spot/v1/trade/query":   slices.Repeat([]string{existing}, 5),
			"POST /openApi/spot/v1/trade/cancel": slices.Repeat([]string{wrapperSpotCancelledReply(15, "0")}, 5),
			"POST /openApi/spot/v1/trade/order":  slices.Repeat([]string{placed}, 5),
		})
		require.NoError(t, limits.Load([]limits.MinMaxLevel{{Key: key.NewExchangeAssetPair(ex.Name, asset.Spot, pair), PriceStepIncrementSize: 0.1, AmountStepIncrementSize: 0.5}}), "Load must not error")
		for _, tc := range []struct {
			name   string
			action order.Modify
			exp    url.Values
		}{
			{
				name:   "changed values",
				action: order.Modify{Price: 13, TriggerPrice: 12, NewClientOrderID: "n16", TimeInForce: order.ImmediateOrCancel},
				exp:    url.Values{"symbol": {"BTC-USDT"}, "side": {"SELL"}, "type": {"TRIGGER_LIMIT"}, "price": {"13"}, "stopPrice": {"12"}, "quantity": {"3"}, "newClientOrderId": {"n16"}, "timeInForce": {"IOC"}},
			},
			{
				name:   "values the modification leaves unchanged",
				action: order.Modify{Amount: 4, TimeInForce: order.PostOnly},
				exp:    url.Values{"symbol": {"BTC-USDT"}, "side": {"SELL"}, "type": {"TRIGGER_LIMIT"}, "price": {"12"}, "stopPrice": {"11"}, "quantity": {"4"}, "timeInForce": {"PostOnly"}},
			},
			{
				name:   "values given past their steps",
				action: order.Modify{Amount: 4.7, Price: 12.76, TriggerPrice: 11.87},
				exp:    url.Values{"symbol": {"BTC-USDT"}, "side": {"SELL"}, "type": {"TRIGGER_LIMIT"}, "price": {"12.76"}, "stopPrice": {"11.87"}, "quantity": {"4.7"}},
			},
			{
				name:   "price raised by less than a step beside a new amount",
				action: order.Modify{Amount: 4, Price: 12.04},
				exp:    url.Values{"symbol": {"BTC-USDT"}, "side": {"SELL"}, "type": {"TRIGGER_LIMIT"}, "price": {"12.04"}, "stopPrice": {"11"}, "quantity": {"4"}},
			},
			{
				name:   "amount raised by less than a step beside a new price",
				action: order.Modify{Amount: 3.4, Price: 13},
				exp:    url.Values{"symbol": {"BTC-USDT"}, "side": {"SELL"}, "type": {"TRIGGER_LIMIT"}, "price": {"13"}, "stopPrice": {"11"}, "quantity": {"3.4"}},
			},
		} {
			// The rows share the server's queued replies, so they run one at a time in order
			t.Run(tc.name, func(t *testing.T) {
				action := tc.action
				action.Exchange, action.Pair, action.AssetType, action.OrderID = ex.Name, pair, asset.Spot, "15"
				resp, err := ex.replaceSpotOrder(t.Context(), &action, 15)
				require.NoErrorf(t, err, "replaceSpotOrder must not error for %s", tc.name)
				got := requests()
				assert.Equalf(t, tc.exp, got[len(got)-1].params, "replaceSpotOrder should place a replacement carrying the %s", tc.name)
				assert.Equalf(t, tc.action.TimeInForce, resp.TimeInForce, "replaceSpotOrder should return the time in force it sent for %s", tc.name)
			})
		}
	})

	t.Run("desired total", func(t *testing.T) {
		t.Parallel()
		existing := `{"code":0,"data":{"symbol":"BTC-USDT","orderId":16,"price":"10","stopPrice":"0","origQty":"10","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY"}}`
		placed := func(quantity string) string {
			return `{"code":0,"data":{"symbol":"BTC-USDT","orderId":17,"price":"11","origQty":"` + quantity + `","executedQty":"0","status":"PENDING","type":"LIMIT","side":"BUY"}}`
		}
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/spot/v1/trade/query":   {existing, existing},
			"POST /openApi/spot/v1/trade/cancel": {wrapperSpotCancelledReply(16, "0"), wrapperSpotCancelledReply(16, "0")},
			"POST /openApi/spot/v1/trade/order":  {placed("12"), placed("10")},
		})
		modify := order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.Spot, OrderID: "16", Price: 11, Amount: 12}
		resp, err := ex.replaceSpotOrder(t.Context(), &modify, 16)
		require.NoError(t, err, "replaceSpotOrder must not error")
		got := requests()
		require.Len(t, got, 3, "replaceSpotOrder must fetch the order, cancel it and then place its replacement")
		assert.Equal(t, "12", got[2].params.Get("quantity"), "replaceSpotOrder should place the desired total")
		assert.Equal(t, 12.0, resp.Amount, "replaceSpotOrder should return the replacement's amount")
		assert.Equal(t, 12.0, resp.RemainingAmount, "replaceSpotOrder should return the replacement's unfilled amount")

		modify.Amount = 0
		resp, err = ex.replaceSpotOrder(t.Context(), &modify, 16)
		require.NoError(t, err, "replaceSpotOrder must not error for a modification without a desired total")
		got = requests()
		require.Len(t, got, 6, "replaceSpotOrder must fetch the order, cancel it and then place its replacement")
		assert.Equal(t, "10", got[5].params.Get("quantity"), "replaceSpotOrder should place the existing order's total without a desired total")
		assert.Equal(t, 10.0, resp.Amount, "replaceSpotOrder should return the replacement's amount")
		assert.Equal(t, 10.0, resp.RemainingAmount, "replaceSpotOrder should return the replacement's unfilled amount")
	})

	t.Run("partly executed order", func(t *testing.T) {
		t.Parallel()
		existing := `{"code":0,"data":{"symbol":"BTC-USDT","orderId":16,"price":"10","stopPrice":"0","origQty":"10","executedQty":"4","status":"PARTIALLY_FILLED","type":"LIMIT","side":"BUY"}}`
		unexecuted := strings.Replace(strings.Replace(existing, `"executedQty":"4"`, `"executedQty":"0"`, 1), "PARTIALLY_FILLED", "NEW", 1)
		for _, tc := range []struct {
			name, lookup, cancel string
			amount               float64
			err                  error
			message              string
		}{
			{name: "desired total above the executed quantity", lookup: existing, amount: 10, err: errModifyPartlyExecuted, message: "order 16 has executed 4"},
			{name: "desired total executed", lookup: existing, amount: 4, err: errModifyPartlyExecuted, message: "order 16 has executed 4"},
			{name: "existing total", lookup: existing, err: errModifyPartlyExecuted, message: "order 16 has executed 4"},
			{name: "part executed by the cancellation", lookup: unexecuted, cancel: wrapperSpotCancelledReply(16, "4"), amount: 10, err: errCancelledOrderExecuted, message: "order 16 had executed 4 when cancelled, and no replacement was placed"},
			{name: "desired total executed by the cancellation", lookup: unexecuted, cancel: wrapperSpotCancelledReply(16, "10"), amount: 10, err: errCancelledOrderExecuted, message: "order 16 had executed 10 when cancelled, and no replacement was placed"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				routes := map[string][]string{"GET /openApi/spot/v1/trade/query": {tc.lookup}}
				sent := 1
				if tc.cancel != "" {
					routes["POST /openApi/spot/v1/trade/cancel"] = []string{tc.cancel}
					sent = 2
				}
				ex, requests := wrapperTestServer(t, routes)
				_, err := ex.replaceSpotOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.Spot, OrderID: "16", Price: 11, Amount: tc.amount}, 16)
				require.ErrorIs(t, err, tc.err, "replaceSpotOrder must refuse to replace an order that executed any of its quantity")
				assert.ErrorContains(t, err, tc.message, "replaceSpotOrder should name the order and the quantity it executed")
				assert.Len(t, requests(), sent, "replaceSpotOrder should place nothing, cancelling an order only when its lookup shows nothing executed")
			})
		}
	})

	t.Run("changes the order's type cannot take", func(t *testing.T) {
		t.Parallel()
		stopMarket := `{"code":0,"data":{"symbol":"BTC-USDT","orderId":7,"price":"0","stopPrice":"90","origQty":"2","executedQty":"0","status":"NEW","type":"TAKE_STOP_MARKET","side":"SELL","clientOrderID":"c7"}}`
		limit := `{"code":0,"data":{"symbol":"BTC-USDT","orderId":7,"price":"100","stopPrice":"0","origQty":"2","executedQty":"0","status":"NEW","type":"LIMIT","side":"SELL","clientOrderID":"c7"}}`
		for _, tc := range []struct {
			name, existing string
			action         order.Modify
			exp            url.Values
		}{
			{name: "price of a stop market order", existing: stopMarket, action: order.Modify{Price: 95}},
			{name: "trigger price of a limit order", existing: limit, action: order.Modify{TriggerPrice: 105}},
			{name: "price of a FOK stop market order as the order manager hands it", existing: stopMarket, action: order.Modify{Price: 80, Amount: 2, TimeInForce: order.FillOrKill}},
			{name: "time in force alone of a limit order", existing: limit, action: order.Modify{TimeInForce: order.ImmediateOrCancel}},
			{name: "client order ID a limit order already has", existing: limit, action: order.Modify{NewClientOrderID: "c7"}},
			{
				name: "amount of a stop market order with a price it does not take", existing: stopMarket, action: order.Modify{Price: 80, Amount: 3},
				exp: url.Values{"symbol": {"BTC-USDT"}, "side": {"SELL"}, "type": {"TAKE_STOP_MARKET"}, "stopPrice": {"90"}, "quantity": {"3"}},
			},
			{
				name: "client order ID alone of a limit order", existing: limit, action: order.Modify{NewClientOrderID: "n7"},
				exp: url.Values{"symbol": {"BTC-USDT"}, "side": {"SELL"}, "type": {"LIMIT"}, "price": {"100"}, "quantity": {"2"}, "newClientOrderId": {"n7"}},
			},
			{
				name: "time in force alongside a limit order's price", existing: limit, action: order.Modify{Price: 101, TimeInForce: order.ImmediateOrCancel},
				exp: url.Values{"symbol": {"BTC-USDT"}, "side": {"SELL"}, "type": {"LIMIT"}, "price": {"101"}, "quantity": {"2"}, "timeInForce": {"IOC"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				routes := map[string][]string{"GET /openApi/spot/v1/trade/query": {tc.existing}}
				if tc.exp != nil {
					routes["POST /openApi/spot/v1/trade/cancel"] = []string{wrapperSpotCancelledReply(7, "0")}
					routes["POST /openApi/spot/v1/trade/order"] = []string{wrapperSpotPlacedReply}
				}
				ex, requests := wrapperTestServer(t, routes)
				action := tc.action
				action.Exchange, action.Pair, action.AssetType, action.OrderID = ex.Name, pair, asset.Spot, "7"
				_, err := ex.replaceSpotOrder(t.Context(), &action, 7)
				got := requests()
				if tc.exp == nil {
					require.ErrorIs(t, err, errModifyNoChange, "replaceSpotOrder must refuse a modification changing nothing the order's type takes")
					assert.ErrorContains(t, err, "order 7", "replaceSpotOrder should name the order")
					assert.Len(t, got, 1, "replaceSpotOrder should only look the order up")
					return
				}
				require.NoError(t, err, "replaceSpotOrder must not error")
				require.Len(t, got, 3, "replaceSpotOrder must fetch the order, cancel it and then place its replacement")
				assert.Equal(t, tc.exp, got[2].params, "replaceSpotOrder should place what the order's type takes")
			})
		}
	})

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			// The third lookup follows the failed cancellation, and shows the order still open
			"GET /openApi/spot/v1/trade/query":   {`{"code":100500,"msg":"busy"}`, wrapperSpotOrderReply, wrapperSpotOrderReply, wrapperSpotOrderReply},
			"POST /openApi/spot/v1/trade/cancel": {`{"code":100500,"msg":"busy"}`, wrapperSpotCancelledReply(11, "0")},
			"POST /openApi/spot/v1/trade/order":  {`{"code":100500,"msg":"busy"}`},
		})
		action := &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.Spot, OrderID: "11", Price: 11}
		_, err := ex.replaceSpotOrder(t.Context(), &order.Modify{Pair: pair, AssetType: asset.Spot, OrderID: "11", TimeInForce: order.GoodTillDay}, 11)
		assert.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "replaceSpotOrder should reject a time in force BingX does not take")
		assert.Empty(t, requests(), "replaceSpotOrder should send nothing for a modification it rejects")
		_, err = ex.replaceSpotOrder(t.Context(), action, 11)
		assert.ErrorIs(t, err, errAPIResponse, "replaceSpotOrder should return the order request's error")
		_, err = ex.replaceSpotOrder(t.Context(), action, 11)
		assert.ErrorIs(t, err, errAPIResponse, "replaceSpotOrder should return the cancellation's error")
		assert.ErrorIs(t, err, errCancelReplaceFailed, "replaceSpotOrder should report a failed cancellation")
		assert.ErrorIs(t, err, errCancelOutcomeUnknown, "replaceSpotOrder should report a cancellation BingX found busy as one whose outcome is unknown")
		assert.ErrorContains(t, err, "cancelling order 11 got no answer showing its outcome, and the order is NEW, so no replacement was placed", "replaceSpotOrder should report that nothing was placed")
		_, err = ex.replaceSpotOrder(t.Context(), action, 11)
		assert.ErrorIs(t, err, errAPIResponse, "replaceSpotOrder should return the placement's error")
		assert.ErrorIs(t, err, errCancelReplaceFailed, "replaceSpotOrder should report a failed replacement")
		assert.ErrorContains(t, err, "order 11 was cancelled, but placing its replacement failed", "replaceSpotOrder should report the order cancelled without its replacement")
		var placements int
		for _, r := range requests() {
			if r.path == "/openApi/spot/v1/trade/order" {
				placements++
			}
		}
		assert.Equal(t, 1, placements, "replaceSpotOrder should place a replacement only after cancelling the order")
	})

	t.Run("order no longer open", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/spot/v1/trade/query": {`{"code":0,"data":{"symbol":"BTC-USDT","orderId":11,"price":"10","origQty":"3","executedQty":"1","status":"CANCELED","type":"LIMIT","side":"BUY"}}`},
		})
		_, err := ex.replaceSpotOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.Spot, OrderID: "11", Price: 11}, 11)
		assert.ErrorIs(t, err, errOrderNotOpen, "replaceSpotOrder should refuse an order its lookup shows cancelled")
		assert.NotErrorIs(t, err, errModifyPartlyExecuted, "replaceSpotOrder should refuse a cancelled order as no longer open, whatever it executed")
		assert.Len(t, requests(), 1, "replaceSpotOrder should neither cancel nor replace an order no longer open")
	})

	t.Run("failed cancellation", func(t *testing.T) {
		t.Parallel()
		lookedUp := func(status, executed string) string {
			return `{"code":0,"data":{"symbol":"BTC-USDT","orderId":11,"price":"10","stopPrice":"0","origQty":"3","executedQty":"` + executed + `","status":"` + status + `","type":"LIMIT","side":"BUY"}}`
		}
		refusal, failedLookup := `{"code":100404,"msg":"order not exist"}`, `{"code":100001,"msg":"signature"}`
		cases := []wrapperFailedCancellationCase{
			{name: "refusal, order cancelled", cancel: refusal, lookup: lookedUp("CANCELED", "2"), errs: []error{errOrderNotOpen, order.ErrOrderNotFound}},
			{name: "refusal, order cancelled after executing the desired total", cancel: refusal, lookup: lookedUp("CANCELED", "3"), errs: []error{errOrderNotOpen, order.ErrOrderNotFound}},
			{name: "refusal, order filled", cancel: refusal, lookup: lookedUp("FILLED", "3"), errs: []error{errCancelledOrderExecuted, order.ErrOrderNotFound}},
			{name: "refusal, order still open", cancel: refusal, lookup: lookedUp("PARTIALLY_FILLED", "1"), errs: []error{errCancelReplaceFailed, order.ErrOrderNotFound}, notErrs: []error{errCancelOutcomeUnknown}},
			{name: "refusal, status that does not show whether the order is open", cancel: refusal, lookup: lookedUp("ODD", "1"), errs: []error{errCancelReplaceFailed, order.ErrOrderNotFound}, notErrs: []error{errCancelOutcomeUnknown}},
			{name: "refusal, failed lookup", cancel: refusal, lookup: failedLookup, errs: []error{errCancelOutcomeUnknown, order.ErrOrderNotFound, request.ErrAuthRequestFailed}},
			{name: "no answer, order cancelled", cancel: wrapperNoReply, lookup: lookedUp("CANCELED", "0"), quantity: "2"},
			{name: "no answer, order cancelled after executing part of it", cancel: wrapperNoReply, lookup: lookedUp("CANCELED", "1"), errs: []error{errCancelledOrderExecuted}, notErrs: []error{errCancelOutcomeUnknown}},
			{name: "no answer, order cancelled after executing the desired total", cancel: wrapperNoReply, lookup: lookedUp("CANCELED", "3"), errs: []error{errCancelledOrderExecuted}},
			{name: "no answer, order filled", cancel: wrapperNoReply, lookup: lookedUp("FILLED", "3"), errs: []error{errCancelledOrderExecuted}},
			{name: "no answer, order still open", cancel: wrapperNoReply, lookup: lookedUp("PARTIALLY_FILLED", "1"), errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown}},
			{name: "no answer, status that does not show whether the order is open", cancel: wrapperNoReply, lookup: lookedUp("ODD", "1"), errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown}},
			{name: "no answer, failed lookup", cancel: wrapperNoReply, lookup: failedLookup, errs: []error{errCancelOutcomeUnknown, request.ErrAuthRequestFailed}},
			{name: "no answer, lookup of another pair", cancel: wrapperNoReply, lookup: strings.Replace(lookedUp("CANCELED", "0"), "BTC-USDT", "ETH-USDT", 1), errs: []error{errCancelOutcomeUnknown, errModifyPairMismatch}},
		}
		codes := []string{"100500", "109500", "109701", "110500"}
		busy := make([]wrapperFailedCancellationCase, 0, 3*len(codes))
		for _, code := range codes {
			failure := `{"code":` + code + `,"msg":"busy"}`
			busy = append(busy,
				wrapperFailedCancellationCase{name: "code " + code + ", order cancelled", cancel: failure, lookup: lookedUp("CANCELED", "0"), quantity: "2"},
				wrapperFailedCancellationCase{name: "code " + code + ", order cancelled after executing part of it", cancel: failure, lookup: lookedUp("CANCELED", "1"), errs: []error{errCancelledOrderExecuted}, notErrs: []error{errCancelOutcomeUnknown}},
				wrapperFailedCancellationCase{name: "code " + code + ", order still open", cancel: failure, lookup: lookedUp("PARTIALLY_FILLED", "1"), errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown, errAPIResponse}},
			)
		}
		for _, tc := range append(append(cases, busy...), wrapperSendFailureCases(cases)...) {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				routes := map[string][]string{"GET /openApi/spot/v1/trade/query": {wrapperSpotOrderReply, tc.lookup}}
				// The order is looked up, cancelled and looked up again, unless the rate limiter refuses the cancellation
				sent := 3
				if tc.cancel == wrapperRateLimited {
					sent = 2
				} else {
					routes["POST /openApi/spot/v1/trade/cancel"] = []string{tc.cancel}
				}
				if tc.quantity != "" {
					routes["POST /openApi/spot/v1/trade/order"] = []string{wrapperSpotPlacedReply}
				}
				ex, requests := wrapperTestServer(t, routes)
				ctx := t.Context()
				if tc.cancel == wrapperRateLimited {
					ctx = wrapperRefuseByRateLimit(t, ex, spotCancelOrderRate)
				}
				resp, err := ex.replaceSpotOrder(ctx, &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.Spot, OrderID: "11", Price: 11}, 11)
				got := requests()
				if tc.quantity == "" {
					require.Error(t, err, "replaceSpotOrder must place nothing for this outcome")
					for _, target := range tc.errs {
						assert.ErrorIs(t, err, target, "replaceSpotOrder should return the outcome the cancellation's answer and the lookup after it show")
					}
					for _, target := range tc.notErrs {
						assert.NotErrorIs(t, err, target, "replaceSpotOrder should not report another outcome")
					}
					assert.Len(t, got, sent, "replaceSpotOrder should look the order up again after a failed cancellation and place nothing")
					return
				}
				require.NoError(t, err, "replaceSpotOrder must replace an order its lookup shows cancelled after a cancellation without an answer showing its outcome")
				require.Len(t, got, sent+1, "replaceSpotOrder must fetch the order, cancel it, look it up again and then place its replacement")
				assert.Equal(t, "/openApi/spot/v1/trade/query", got[sent-1].path, "replaceSpotOrder should look the order up again after a failed cancellation")
				assert.Equal(t, tc.quantity, got[sent].params.Get("quantity"), "replaceSpotOrder should place the order's total for an order the lookup shows cancelled without executing")
				assert.Equal(t, "12", resp.OrderID, "replaceSpotOrder should return the replacement's order ID")
			})
		}
	})

	t.Run("values it cannot convert", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{
			"GET /openApi/spot/v1/trade/query":   {wrapperSpotOrderReply},
			"POST /openApi/spot/v1/trade/cancel": {wrapperSpotCancelledReply(11, "0")},
			"POST /openApi/spot/v1/trade/order":  {`{"code":0,"data":{"symbol":"BTC-USDT","orderId":15,"origQty":"2","status":"ODD","type":"ODD","side":"ODD"}}`},
		})
		resp, err := ex.replaceSpotOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.Spot, OrderID: "11", Price: 11}, 11)
		require.NoError(t, err, "replaceSpotOrder must not error for a replacement BingX placed")
		assert.Equal(t, "15", resp.OrderID, "replaceSpotOrder should return the replacement's order ID")
		assert.Equal(t, order.UnknownType, resp.Type, "replaceSpotOrder should leave a type it cannot convert unset")
		assert.Equal(t, order.UnknownSide, resp.Side, "replaceSpotOrder should leave a side it cannot convert unset")
		assert.Equal(t, order.New, resp.Status, "replaceSpotOrder should report a replacement whose status it cannot convert as new, as a submission is")
	})

	t.Run("executed at placement", func(t *testing.T) {
		t.Parallel()
		placed := func(executed, cost, status string) string {
			return `{"code":0,"data":{"symbol":"BTC-USDT","orderId":12,"transactTime":1700000000002,"price":"11","origQty":"2","executedQty":"` + executed + `","cummulativeQuoteQty":"` + cost + `","status":"` + status + `","type":"LIMIT","side":"BUY"}}`
		}
		for _, tc := range []struct {
			name, placed string
			exp          order.Status
			remaining    float64
		}{
			{name: "filled replacement", placed: placed("2", "22", "FILLED"), exp: order.New},
			{name: "replacement cancelled after executing", placed: placed("1", "11", "CANCELED"), exp: order.New, remaining: 1},
			{name: "replacement cancelled without executing", placed: placed("0", "0", "CANCELED"), exp: order.Cancelled, remaining: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := wrapperTestServer(t, map[string][]string{
					"GET /openApi/spot/v1/trade/query":   {wrapperSpotOrderReply},
					"POST /openApi/spot/v1/trade/cancel": {wrapperSpotCancelledReply(11, "0")},
					"POST /openApi/spot/v1/trade/order":  {tc.placed},
				})
				resp, err := ex.replaceSpotOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.Spot, OrderID: "11", Price: 11}, 11)
				require.NoError(t, err, "replaceSpotOrder must not error")
				assert.Equal(t, tc.exp, resp.Status, "replaceSpotOrder should report a replacement finished after executing as new, for the order manager to settle it from a later query")
				assert.Equal(t, tc.remaining, resp.RemainingAmount, "replaceSpotOrder should return the replacement's unfilled amount")
			})
		}
	})
}

func TestSwapModificationChanges(t *testing.T) {
	t.Parallel()
	limit := SwapOrderResponse{Type: OrderTypeLimit, Status: "NEW", OriginalQuantity: 2, Price: 10, ClientOrderID: "c21", WorkingType: WorkingTypeMarkPrice}
	postOnly := limit
	postOnly.PostOnly = true
	stopMarket := SwapOrderResponse{Type: OrderTypeStopMarket, Status: "NEW", OriginalQuantity: 2, StopPrice: 90, WorkingType: WorkingTypeContractPrice}
	guaranteed := stopMarket
	guaranteed.StopGuaranteed = StopGuaranteedTrue
	cutFee := stopMarket
	cutFee.StopGuaranteed = StopGuaranteedCutFee
	notGuaranteed := stopMarket
	notGuaranteed.StopGuaranteed = StopGuaranteedFalse
	limitGuaranteed := limit
	limitGuaranteed.StopGuaranteed = StopGuaranteedTrue
	stopLimit := SwapOrderResponse{Type: OrderTypeStop, Status: "NEW", OriginalQuantity: 2, Price: 9, StopPrice: 9.5, WorkingType: WorkingTypeMarkPrice}
	trailing := SwapOrderResponse{Type: OrderTypeTrailingStopMarket, Status: "NEW", OriginalQuantity: 2, Price: 5, ActivationPrice: 100, WorkingType: WorkingTypeMarkPrice}
	rateTrailing := SwapOrderResponse{Type: OrderTypeTrailingStopMarket, Status: "NEW", OriginalQuantity: 2, Price: 1.1, PriceRate: 0.01, ActivationPrice: 100, WorkingType: WorkingTypeMarkPrice}
	rateTakeProfitOrStopLoss := rateTrailing
	rateTakeProfitOrStopLoss.Type = OrderTypeTrailingTakeProfitOrStopLoss
	rateTrailingWithoutActivation := rateTrailing
	rateTrailingWithoutActivation.ActivationPrice = 0
	takeProfitOrStopLoss := trailing
	takeProfitOrStopLoss.Type = OrderTypeTrailingTakeProfitOrStopLoss
	trailingWithoutActivation := trailing
	trailingWithoutActivation.ActivationPrice = 0
	trailingWithoutPrice := trailing
	trailingWithoutPrice.Price, trailingWithoutPrice.TrailingStopDistance = 0, 5
	takeProfitOrStopLossWithoutPrice := trailingWithoutPrice
	takeProfitOrStopLossWithoutPrice.Type = OrderTypeTrailingTakeProfitOrStopLoss
	pendingRateTrailing := rateTrailing
	pendingRateTrailing.Status = "PENDING"
	maximumRateTrailing := rateTrailing
	maximumRateTrailing.PriceRate = 1
	takeProfit := SwapOrderResponse{Type: OrderTypeTakeProfit, Status: "NEW", OriginalQuantity: 2, Price: 11, StopPrice: 10.5, WorkingType: WorkingTypeMarkPrice}
	triggerLimit := SwapOrderResponse{Type: OrderTypeTriggerLimit, Status: "NEW", OriginalQuantity: 2, Price: 11, StopPrice: 10.5, WorkingType: WorkingTypeMarkPrice}
	for _, tc := range []struct {
		name         string
		existing     SwapOrderResponse
		action       order.Modify
		timeInForce  TimeInForce
		workingType  WorkingType
		amount, more bool
	}{
		{name: "limit order's amount", existing: limit, action: order.Modify{Amount: 3}, timeInForce: TimeInForceGoodTillCancel, amount: true},
		{name: "limit order's own amount", existing: limit, action: order.Modify{Amount: 2}, timeInForce: TimeInForceGoodTillCancel},
		{name: "limit order's price", existing: limit, action: order.Modify{Price: 11}, timeInForce: TimeInForceGoodTillCancel, more: true},
		{name: "limit order's own price", existing: limit, action: order.Modify{Price: 10}, timeInForce: TimeInForceGoodTillCancel},
		{name: "limit order's amount and a trigger price it does not take", existing: limit, action: order.Modify{Amount: 3, TriggerPrice: 9}, timeInForce: TimeInForceGoodTillCancel, amount: true},
		{name: "limit order given a trigger price alone", existing: limit, action: order.Modify{TriggerPrice: 9}, timeInForce: TimeInForceGoodTillCancel},
		{name: "limit order given a price type alone", existing: limit, timeInForce: TimeInForceGoodTillCancel, workingType: WorkingTypeIndexPrice},
		{name: "limit order's time in force", existing: limit, timeInForce: TimeInForceImmediateOrCancel, more: true},
		{name: "limit order made post-only", existing: limit, timeInForce: TimeInForcePostOnly, more: true},
		{name: "limit order's own time in force", existing: limit, action: order.Modify{TimeInForce: order.GoodTillCancel}, timeInForce: TimeInForceGoodTillCancel},
		{name: "limit order's client order ID", existing: limit, action: order.Modify{NewClientOrderID: "n22"}, timeInForce: TimeInForceGoodTillCancel, more: true},
		{name: "limit order's own client order ID", existing: limit, action: order.Modify{NewClientOrderID: "c21"}, timeInForce: TimeInForceGoodTillCancel},
		{name: "limit order's own client order ID in upper case", existing: limit, action: order.Modify{NewClientOrderID: "C21"}, timeInForce: TimeInForceGoodTillCancel},
		{name: "limit order's amount with its own client order ID in upper case", existing: limit, action: order.Modify{Amount: 3, NewClientOrderID: "C21"}, timeInForce: TimeInForceGoodTillCancel, amount: true},
		{name: "limit order reporting a guaranteed stop", existing: limitGuaranteed, action: order.Modify{Amount: 3}, timeInForce: TimeInForceGoodTillCancel, amount: true},
		{name: "post-only order kept post-only", existing: postOnly, timeInForce: TimeInForcePostOnly},
		{name: "post-only order made GTC", existing: postOnly, timeInForce: TimeInForceGoodTillCancel, more: true},
		{name: "stop market order given a price", existing: stopMarket, action: order.Modify{Price: 95}},
		{name: "stop market order's trigger price", existing: stopMarket, action: order.Modify{TriggerPrice: 91}, more: true},
		{name: "stop market order's own trigger price", existing: stopMarket, action: order.Modify{TriggerPrice: 90}},
		{name: "stop market order's price type", existing: stopMarket, workingType: WorkingTypeMarkPrice, more: true},
		{name: "stop market order's own price type", existing: stopMarket, workingType: WorkingTypeContractPrice},
		{name: "stop market order given a time in force", existing: stopMarket, timeInForce: TimeInForceFillOrKill},
		{name: "stop market order's amount", existing: stopMarket, action: order.Modify{Amount: 3}, amount: true},
		{name: "guaranteed stop's amount", existing: guaranteed, action: order.Modify{Amount: 3}, workingType: WorkingTypeContractPrice},
		{name: "guaranteed stop with the fee cut's amount", existing: cutFee, action: order.Modify{Amount: 3}, workingType: WorkingTypeContractPrice},
		{name: "guaranteed stop's trigger price", existing: guaranteed, action: order.Modify{Amount: 3, TriggerPrice: 91}, workingType: WorkingTypeContractPrice, more: true},
		{name: "stop without a guarantee's amount", existing: notGuaranteed, action: order.Modify{Amount: 3}, workingType: WorkingTypeContractPrice, amount: true},
		{name: "stop limit order's price", existing: stopLimit, action: order.Modify{Price: 9.1}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "stop limit order's trigger price", existing: stopLimit, action: order.Modify{TriggerPrice: 9.6}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "stop limit order given a time in force alone", existing: stopLimit, timeInForce: TimeInForceImmediateOrCancel, workingType: WorkingTypeMarkPrice},
		{name: "trailing order's distance", existing: trailing, action: order.Modify{Price: 6}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "trailing order's shorter distance", existing: trailing, action: order.Modify{Price: 4}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "trailing order's own distance", existing: trailing, action: order.Modify{Price: 5}, workingType: WorkingTypeMarkPrice},
		{name: "trailing order's distance reported without a price", existing: trailingWithoutPrice, action: order.Modify{Price: 6}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "trailing order's own distance reported without a price", existing: trailingWithoutPrice, action: order.Modify{Price: 5}, workingType: WorkingTypeMarkPrice},
		{name: "trailing order with a price rate given the price its lookup reports", existing: rateTrailing, action: order.Modify{Price: 1.1}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "trailing order with a price rate given a distance equal to its rate", existing: rateTrailing, action: order.Modify{Price: 0.01}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "trailing order with a price rate given nothing", existing: rateTrailing, workingType: WorkingTypeMarkPrice},
		{name: "take profit or stop loss trailing order with a price rate given the price its lookup reports", existing: rateTakeProfitOrStopLoss, action: order.Modify{Price: 1.1}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "take profit or stop loss trailing order's own distance", existing: takeProfitOrStopLoss, action: order.Modify{Price: 5}, workingType: WorkingTypeMarkPrice},
		{name: "take profit or stop loss trailing order's own distance reported without a price", existing: takeProfitOrStopLossWithoutPrice, action: order.Modify{Price: 5}, workingType: WorkingTypeMarkPrice},
		{name: "trailing order with a price rate given a distance equal to its activation price", existing: rateTrailing, action: order.Modify{Price: 100}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "trailing order with a price rate and no activation price given the price its lookup reports", existing: rateTrailingWithoutActivation, action: order.Modify{Price: 1.1}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "trailing order with a price rate given a distance equal to its rate times its activation price", existing: rateTrailing, action: order.Modify{Price: 1}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "pending trailing order with a price rate given the price its lookup reports", existing: pendingRateTrailing, action: order.Modify{Price: 1.1}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "trailing order at the maximum price rate given the price its lookup reports", existing: maximumRateTrailing, action: order.Modify{Price: 1.1}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "trailing order without an activation price given a price type", existing: trailingWithoutActivation, workingType: WorkingTypeIndexPrice, more: true},
		{name: "take profit limit order's price", existing: takeProfit, action: order.Modify{Price: 12}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "trigger limit order's price", existing: triggerLimit, action: order.Modify{Price: 12}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "trailing order's activation price", existing: trailing, action: order.Modify{TriggerPrice: 110}, workingType: WorkingTypeMarkPrice, more: true},
		{name: "trailing order's own activation price", existing: trailing, action: order.Modify{TriggerPrice: 100}, workingType: WorkingTypeMarkPrice},
		{name: "trailing order's price type", existing: trailing, workingType: WorkingTypeIndexPrice, more: true},
		{name: "trailing order given nothing", existing: trailing, workingType: WorkingTypeMarkPrice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			workingType := cmp.Or(tc.workingType, tc.existing.WorkingType)
			amount, more := swapModificationChanges(&tc.existing, &tc.action, tc.timeInForce, workingType)
			assert.Equal(t, tc.amount, amount, "swapModificationChanges should report whether the amount changes")
			assert.Equal(t, tc.more, more, "swapModificationChanges should report whether anything else the order's type takes changes")
		})
	}
}

func TestSwapTrailingValues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		o              SwapOrderResponse
		distance, rate float64
	}{
		{name: "price rate", o: SwapOrderResponse{PriceRate: 0.01}, rate: 0.01},
		{name: "price rate beside a price and a distance", o: SwapOrderResponse{PriceRate: 0.01, Price: 1.1, TrailingStopDistance: 1.2, TrailingStopRate: 0.02}, rate: 0.01},
		{name: "price", o: SwapOrderResponse{Price: 5.5}, distance: 5.5},
		{name: "price beside a rounded distance", o: SwapOrderResponse{Price: 5.5, TrailingStopDistance: 5}, distance: 5.5},
		{name: "distance alone", o: SwapOrderResponse{TrailingStopDistance: 5.5}, distance: 5.5},
		{name: "trailing stop rate alone", o: SwapOrderResponse{TrailingStopRate: 0.02}},
		{name: "neither", o: SwapOrderResponse{ActivationPrice: 100, StopPrice: 90}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			distance, rate := swapTrailingValues(&tc.o)
			assert.Equal(t, tc.distance, distance, "swapTrailingValues should return the distance the order trails by")
			assert.Equal(t, tc.rate, rate, "swapTrailingValues should return the rate the order trails by")
		})
	}
}

func TestSwapGuaranteedStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderType  OrderType
		guaranteed StopGuaranteed
		exp        bool
	}{
		{OrderTypeStopMarket, StopGuaranteedTrue, true},
		{OrderTypeTakeProfit, StopGuaranteedCutFee, true},
		{OrderTypeStopMarket, StopGuaranteedFalse, false},
		{OrderTypeStopMarket, "", false},
		{OrderTypeLimit, StopGuaranteedTrue, false},
		{OrderTypeTrailingStopMarket, StopGuaranteedTrue, false},
	} {
		t.Run(string(tc.orderType)+" "+string(tc.guaranteed), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, swapGuaranteedStop(&SwapOrderResponse{Type: tc.orderType, StopGuaranteed: tc.guaranteed}), "swapGuaranteedStop should report a conditional order with a guaranteed stop")
		})
	}
}

func TestSpotModificationChanges(t *testing.T) {
	t.Parallel()
	limit := SpotOrderDetailResponse{Type: OrderTypeLimit, Status: "NEW", OriginalQuantity: 2, Price: 10, ClientOrderID: "c11"}
	stopMarket := SpotOrderDetailResponse{Type: OrderTypeTakeStopMarket, Status: "NEW", OriginalQuantity: 2, StopPrice: 90}
	stopLimit := SpotOrderDetailResponse{Type: OrderTypeTakeStopLimit, Status: "NEW", OriginalQuantity: 2, Price: 10, StopPrice: 9}
	for _, tc := range []struct {
		name     string
		existing SpotOrderDetailResponse
		action   order.Modify
		exp      bool
	}{
		{name: "limit order's price", existing: limit, action: order.Modify{Price: 11}, exp: true},
		{name: "limit order's own price", existing: limit, action: order.Modify{Price: 10}},
		{name: "limit order given a trigger price", existing: limit, action: order.Modify{TriggerPrice: 105}},
		{name: "limit order's amount", existing: limit, action: order.Modify{Amount: 3}, exp: true},
		{name: "limit order's own amount", existing: limit, action: order.Modify{Amount: 2}},
		{name: "limit order's client order ID", existing: limit, action: order.Modify{NewClientOrderID: "n12"}, exp: true},
		{name: "limit order's own client order ID", existing: limit, action: order.Modify{NewClientOrderID: "c11"}},
		{name: "limit order given a time in force alone", existing: limit, action: order.Modify{TimeInForce: order.FillOrKill}},
		{name: "stop market order given a price", existing: stopMarket, action: order.Modify{Price: 95}},
		{name: "stop market order given a price and its own time in force", existing: stopMarket, action: order.Modify{Price: 95, TimeInForce: order.FillOrKill}},
		{name: "stop market order's trigger price", existing: stopMarket, action: order.Modify{TriggerPrice: 91}, exp: true},
		{name: "stop market order's own trigger price", existing: stopMarket, action: order.Modify{TriggerPrice: 90}},
		{name: "stop market order's amount, with a price it does not take", existing: stopMarket, action: order.Modify{Price: 80, Amount: 3}, exp: true},
		{name: "stop limit order's price", existing: stopLimit, action: order.Modify{Price: 11}, exp: true},
		{name: "stop limit order's trigger price", existing: stopLimit, action: order.Modify{TriggerPrice: 8}, exp: true},
		{name: "stop limit order given nothing", existing: stopLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, spotModificationChanges(&tc.existing, &tc.action), "spotModificationChanges should report whether the modification changes anything the order's type takes")
		})
	}
}

func TestSwapOrderTimeInForce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		orderType OrderType
		status    string
		postOnly  bool
		exp       order.TimeInForce
	}{
		{"open post-only limit order", OrderTypeLimit, "NEW", true, order.PostOnly},
		{"closed post-only limit order", OrderTypeLimit, "CANCELLED", true, order.PostOnly},
		{"new limit order", OrderTypeLimit, "NEW", false, order.GoodTillCancel},
		{"pending limit order", OrderTypeLimit, "PENDING", false, order.GoodTillCancel},
		{"partly filled limit order", OrderTypeLimit, "PARTIALLY_FILLED", false, order.GoodTillCancel},
		{"partly filled limit order, as queries spell it", OrderTypeLimit, "PARTIALLYFILLED", false, order.GoodTillCancel},
		{"filled limit order", OrderTypeLimit, "FILLED", false, order.UnknownTIF},
		{"cancelled limit order", OrderTypeLimit, "CANCELLED", false, order.UnknownTIF},
		{"expired limit order", OrderTypeLimit, "EXPIRED", false, order.UnknownTIF},
		{"limit order of unknown status", OrderTypeLimit, "Unknown", false, order.UnknownTIF},
		{"limit order of a status that cannot be converted", OrderTypeLimit, "ODD", false, order.UnknownTIF},
		{"untriggered stop limit order", OrderTypeStop, "NEW", false, order.UnknownTIF},
		{"untriggered take profit order", OrderTypeTakeProfit, "PENDING", false, order.UnknownTIF},
		{"untriggered stop market order", OrderTypeStopMarket, "NEW", false, order.UnknownTIF},
		{"open trailing order", OrderTypeTrailingStopMarket, "NEW", false, order.UnknownTIF},
		{"open market order", OrderTypeMarket, "NEW", false, order.UnknownTIF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, swapOrderTimeInForce(&SwapOrderResponse{Type: tc.orderType, Status: tc.status, PostOnly: tc.postOnly}), "swapOrderTimeInForce should read the time in force the order's query shows")
		})
	}
}

func TestSwapAttachedOrder(t *testing.T) {
	t.Parallel()
	assert.Nil(t, swapAttachedOrder(&SwapTakeProfitStopLossResponse{}), "swapAttachedOrder should return nothing without an attached order")
	assert.Equal(t, &SwapTakeProfitStopLossRequest{Type: OrderTypeStopMarket, StopPrice: 9, Price: 8, WorkingType: WorkingTypeMarkPrice, Quantity: 1, StopGuaranteed: "true"},
		swapAttachedOrder(&SwapTakeProfitStopLossResponse{Type: OrderTypeStopMarket, Quantity: 1, StopPrice: 9, Price: 8, WorkingType: WorkingTypeMarkPrice, StopGuaranteed: "true"}),
		"swapAttachedOrder should copy every value of the attached order")
}

func TestSwapOrderCloses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		o    *SwapOrderResponse
		exp  bool
	}{
		{"one-way reduce only", &SwapOrderResponse{Side: SideSell, PositionSide: PositionSideBoth, ReduceOnly: true}, true},
		{"close position", &SwapOrderResponse{Side: SideSell, PositionSide: PositionSideLong, ClosePosition: true}, true},
		{"one-way close position", &SwapOrderResponse{Side: SideBuy, PositionSide: PositionSideBoth, ClosePosition: true}, true},
		{"hedge mode sell on LONG", &SwapOrderResponse{Side: SideSell, PositionSide: PositionSideLong}, true},
		{"hedge mode buy on SHORT", &SwapOrderResponse{Side: SideBuy, PositionSide: PositionSideShort}, true},
		{"hedge mode buy on LONG", &SwapOrderResponse{Side: SideBuy, PositionSide: PositionSideLong}, false},
		{"hedge mode sell on SHORT", &SwapOrderResponse{Side: SideSell, PositionSide: PositionSideShort}, false},
		{"one-way order", &SwapOrderResponse{Side: SideSell, PositionSide: PositionSideBoth}, false},
		{"planned reverse", &SwapOrderResponse{Type: "TRIGGER_REVERSE_MARKET", Side: SideSell, PositionSide: PositionSideLong}, false},
		{"planned reverse marked reduce only", &SwapOrderResponse{Type: "TRIGGER_REVERSE_MARKET", Side: SideSell, PositionSide: PositionSideLong, ReduceOnly: true}, true},
		{"planned reverse marked close position", &SwapOrderResponse{Type: "TRIGGER_REVERSE_MARKET", Side: SideSell, PositionSide: PositionSideLong, ClosePosition: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, swapOrderCloses(tc.o), "swapOrderCloses should report whether a %s closes a position", tc.name)
		})
	}
}

// hedgeOrderTests holds the sides an order can trade in each position mode, in the cases BingX spells them, and whether
// they alone show it closes a position, as they do in hedge mode
var hedgeOrderTests = []struct {
	name         string
	side         Side
	positionSide PositionSide
	closes       bool
}{
	{"sell on LONG", SideSell, PositionSideLong, true},
	{"buy on SHORT", SideBuy, PositionSideShort, true},
	{"buy on LONG", SideBuy, PositionSideLong, false},
	{"sell on SHORT", SideSell, PositionSideShort, false},
	{"sell on Long", SideSell, "Long", true},
	{"buy on Short", SideBuy, "Short", true},
	{"buy on Long", SideBuy, "Long", false},
	{"sell on Short", SideSell, "Short", false},
	{"buy on BOTH", SideBuy, PositionSideBoth, false},
	{"sell on BOTH", SideSell, PositionSideBoth, false},
	{"buy without a position side", SideBuy, "", false},
	{"sell without a position side", SideSell, "", false},
}

func TestHedgeOrderCloses(t *testing.T) {
	t.Parallel()
	for _, tc := range hedgeOrderTests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.closes, hedgeOrderCloses(OrderTypeLimit, tc.side, tc.positionSide), "hedgeOrderCloses should tell whether a %s closes a position", tc.name)
			assert.Falsef(t, hedgeOrderCloses("TRIGGER_REVERSE_MARKET", tc.side, tc.positionSide), "hedgeOrderCloses should not take a planned reverse, which opens the other side too, for a closing order as a %s", tc.name)
		})
	}
}

// wrapperSwapOrderReply returns a USDT-M order details reply for order 21, an open BTC-USDT LIMIT buy of 2 at 10 with
// nothing executed, with extra JSON members
func wrapperSwapOrderReply(extra string) string {
	return `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":21,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"0","status":"NEW","clientOrderId":"c21"` + extra + `}}}`
}

// wrapperSwapPartlyFilledOrderReply is a USDT-M order details reply for order 21, a BTC-USDT LIMIT buy of 2 at 10 with
// 0.5 filled
const wrapperSwapPartlyFilledOrderReply = `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":21,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"0.5","status":"PARTIALLY_FILLED","clientOrderId":"c21"}}}`

// wrapperSwapCancelledReply returns a USDT-M cancellation reply for an order cancelled after executing the quantity given
func wrapperSwapCancelledReply(orderID int, executed string) string {
	return `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":` + strconv.Itoa(orderID) + `,"executedQty":"` + executed + `","status":"CANCELLED"}}}`
}

// wrapperSwapPlacedReply returns a USDT-M order placement reply for order 22 of type orderType, which gives no price,
// quantity, trigger price, time in force or status other than in the extra JSON members
func wrapperSwapPlacedReply(orderType, extra string) string {
	return `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":22,"side":"BUY","positionSide":"LONG","type":"` + orderType + `","clientOrderId":"n22","workingType":"MARK_PRICE"` + extra + `}}}`
}

func TestCancelSwapOrderForReplacement(t *testing.T) {
	t.Parallel()
	cancelledLookup := `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":21,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"1","status":"CANCELLED"}}}`
	notFound := `{"code":109421,"msg":"order not exist"}`
	ex, requests := wrapperTestServer(t, map[string][]string{
		"DELETE /openApi/swap/v2/trade/order": {wrapperSwapCancelledReply(21, "0.5"), wrapperNoReply, notFound, notFound},
		"GET /openApi/swap/v2/trade/order":    {cancelledLookup, cancelledLookup, `{"code":100001,"msg":"signature"}`},
	})
	executed, err := ex.cancelSwapOrderForReplacement(t.Context(), currency.NewBTCUSDT(), 21)
	require.NoError(t, err, "cancelSwapOrderForReplacement must not error")
	assert.Equal(t, types.Number(0.5), executed, "cancelSwapOrderForReplacement should return the quantity the cancellation reports executed")
	assert.Len(t, requests(), 1, "cancelSwapOrderForReplacement should not look up an order its cancellation cancelled")

	executed, err = ex.cancelSwapOrderForReplacement(t.Context(), currency.NewBTCUSDT(), 21)
	require.NoError(t, err, "cancelSwapOrderForReplacement must not error for an order its lookup shows cancelled after a cancellation BingX did not answer")
	assert.Equal(t, types.Number(1), executed, "cancelSwapOrderForReplacement should return the quantity the lookup after a cancellation without an answer reports executed")
	got := requests()
	require.Len(t, got, 3, "cancelSwapOrderForReplacement must look the order up again after a cancellation without an answer")
	assert.Equal(t, http.MethodGet, got[2].method, "cancelSwapOrderForReplacement should look the order up again")
	assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "orderId": {"21"}}, got[2].params, "cancelSwapOrderForReplacement should look the order up by its order ID")

	_, err = ex.cancelSwapOrderForReplacement(t.Context(), currency.NewBTCUSDT(), 21)
	assert.ErrorIs(t, err, errOrderNotOpen, "cancelSwapOrderForReplacement should report an order its lookup shows cancelled after BingX refused the cancellation as no longer open")
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "cancelSwapOrderForReplacement should return the cancellation's error")

	_, err = ex.cancelSwapOrderForReplacement(t.Context(), currency.NewBTCUSDT(), 21)
	assert.ErrorIs(t, err, errCancelOutcomeUnknown, "cancelSwapOrderForReplacement should report the outcome as unknown when the lookup fails")
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "cancelSwapOrderForReplacement should return the cancellation's error")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "cancelSwapOrderForReplacement should return the lookup's error")

	t.Run("lookup of another pair", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{
			"DELETE /openApi/swap/v2/trade/order": {wrapperNoReply},
			"GET /openApi/swap/v2/trade/order":    {strings.Replace(cancelledLookup, "BTC-USDT", "BTC-USDC", 1)},
		})
		_, err := ex.cancelSwapOrderForReplacement(t.Context(), currency.NewBTCUSDT(), 21)
		assert.ErrorIs(t, err, errCancelOutcomeUnknown, "cancelSwapOrderForReplacement should report the outcome as unknown when the lookup names another pair")
		assert.ErrorIs(t, err, errModifyPairMismatch, "cancelSwapOrderForReplacement should say the lookup names another pair")
	})
}

func TestAmendOrReplaceSwapOrder(t *testing.T) {
	t.Parallel()
	pair := currency.NewBTCUSDT()
	t.Run("amend", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/order":  {wrapperSwapPartlyFilledOrderReply},
			"POST /openApi/swap/v1/trade/amend": {`{"code":0,"data":{"orderId":21,"clientOrderId":"c21","symbol":"BTC-USDT","quantity":1}}`},
		})
		resp, err := ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "21", Amount: 1}, 21)
		require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
		got := requests()
		require.Len(t, got, 2, "amendOrReplaceSwapOrder must fetch the order and then amend it")
		assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "orderId": {"21"}}, got[0].params, "amendOrReplaceSwapOrder should fetch the order")
		assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "orderId": {"21"}, "quantity": {"1"}}, got[1].params, "amendOrReplaceSwapOrder should amend the order's amount")
		assert.Equal(t, "21", resp.OrderID, "amendOrReplaceSwapOrder should keep the order ID")
		assert.Equal(t, "c21", resp.ClientOrderID, "amendOrReplaceSwapOrder should keep the client order ID")
		assert.Equal(t, 1.0, resp.Amount, "amendOrReplaceSwapOrder should return the new amount")
		assert.Equal(t, 10.0, resp.Price, "amendOrReplaceSwapOrder should keep the price")
		assert.Equal(t, 0.5, resp.RemainingAmount, "amendOrReplaceSwapOrder should return the unfilled amount")
		assert.Equal(t, order.GoodTillCancel, resp.TimeInForce, "amendOrReplaceSwapOrder should keep the time in force")
		assert.Equal(t, order.Limit, resp.Type, "amendOrReplaceSwapOrder should keep the type")
		assert.Equal(t, order.Buy, resp.Side, "amendOrReplaceSwapOrder should keep the side")
		assert.Equal(t, order.UnknownStatus, resp.Status, "amendOrReplaceSwapOrder should leave the status unset")
	})

	t.Run("reduced amount past the steps", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, lookup, quantity string
			action                 order.Modify
			amended                float64
		}{
			{"between two steps", wrapperSwapPartlyFilledOrderReply, "1.4", order.Modify{Amount: 1.4}, 1},
			{"reduced by less than a step", wrapperSwapPartlyFilledOrderReply, "1.9", order.Modify{Amount: 1.9}, 1.5},
			{"below a step, as BingX documents", wrapperSwapOrderReply(""), "0.00009", order.Modify{Amount: 0.00009}, 0.00009},
			{"beside a price changed by less than a step", wrapperSwapPartlyFilledOrderReply, "1.4", order.Modify{Amount: 1.4, Price: 10.4}, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{
					"GET /openApi/swap/v2/trade/order":  {tc.lookup},
					"POST /openApi/swap/v1/trade/amend": {`{"code":0,"data":{"orderId":21,"clientOrderId":"c21","symbol":"BTC-USDT","quantity":` + strconv.FormatFloat(tc.amended, 'f', -1, 64) + `}}`},
				})
				require.NoError(t, limits.Load([]limits.MinMaxLevel{{Key: key.NewExchangeAssetPair(ex.Name, asset.USDTMarginedFutures, pair), PriceStepIncrementSize: 0.5, AmountStepIncrementSize: 0.5}}), "Load must not error")
				action := tc.action
				action.Exchange, action.Pair, action.AssetType, action.OrderID = ex.Name, pair, asset.USDTMarginedFutures, "21"
				resp, err := ex.amendOrReplaceSwapOrder(t.Context(), &action, 21)
				require.NoError(t, err, "amendOrReplaceSwapOrder must leave a reduction past the steps to BingX")
				got := requests()
				require.Len(t, got, 2, "amendOrReplaceSwapOrder must fetch the order and then amend it")
				assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "orderId": {"21"}, "quantity": {tc.quantity}}, got[1].params, "amendOrReplaceSwapOrder should amend the order to the amount given")
				assert.Equal(t, tc.amended, resp.Amount, "amendOrReplaceSwapOrder should return the amount BingX amended the order to")
				assert.Equal(t, 10.0, resp.Price, "amendOrReplaceSwapOrder should keep the price")
			})
		}
	})

	t.Run("order changed while it is amended", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, lookup string
			status       order.Status
		}{
			{"filled", wrapperSwapOrderReply(""), order.Filled},
			{"cancelled after a part fill", wrapperSwapPartlyFilledOrderReply, order.Cancelled},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := wrapperTestServer(t, map[string][]string{
					"GET /openApi/swap/v2/trade/order":  {tc.lookup},
					"POST /openApi/swap/v1/trade/amend": {`{"code":0,"data":{"orderId":21,"clientOrderId":"c21","symbol":"BTC-USDT","quantity":1}}`},
				})
				resp, err := ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "21", Amount: 1}, 21)
				require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
				// The order as its websocket events left it in the order store before the amendment's reply arrived
				stored := &order.Detail{Exchange: ex.Name, OrderID: "21", Amount: 1, Status: tc.status}
				stored.UpdateOrderFromModifyResponse(resp)
				assert.Equal(t, tc.status, stored.Status, "an amendment should leave the status the order's events gave it")
			})
		}
	})

	t.Run("trigger price type", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                             string
			orderType, existing, workingType string
			priceType                        order.PriceType
			triggerPrice                     float64
			err                              error
		}{
			{"unset keeps the order's", "STOP", "INDEX_PRICE", "INDEX_PRICE", order.LastPrice, 8, nil},
			{"mark price", "STOP", "INDEX_PRICE", "MARK_PRICE", order.MarkPrice, 8, nil},
			{"index price", "STOP", "MARK_PRICE", "INDEX_PRICE", order.IndexPrice, 8, nil},
			{"price type alone", "STOP", "INDEX_PRICE", "MARK_PRICE", order.MarkPrice, 0, nil},
			{"price type with the same trigger price", "STOP", "INDEX_PRICE", "MARK_PRICE", order.MarkPrice, 9, nil},
			{"unknown", "STOP", "MARK_PRICE", "", order.UnknownPriceType, 8, order.ErrUnknownPriceType},
			{"trailing stop", "TRAILING_STOP_MARKET", "INDEX_PRICE", "MARK_PRICE", order.MarkPrice, 8, nil},
			{"stop market", "STOP_MARKET", "INDEX_PRICE", "MARK_PRICE", order.MarkPrice, 8, nil},
			{"take profit", "TAKE_PROFIT", "INDEX_PRICE", "MARK_PRICE", order.MarkPrice, 8, nil},
			{"take profit market", "TAKE_PROFIT_MARKET", "INDEX_PRICE", "MARK_PRICE", order.MarkPrice, 8, nil},
			{"trigger limit", "TRIGGER_LIMIT", "INDEX_PRICE", "MARK_PRICE", order.MarkPrice, 8, nil},
			{"trigger market", "TRIGGER_MARKET", "INDEX_PRICE", "MARK_PRICE", order.MarkPrice, 8, nil},
			{"trailing take profit or stop loss", "TRAILING_TP_SL", "INDEX_PRICE", "MARK_PRICE", order.MarkPrice, 8, nil},
			{"limit order given a price type and trigger price it does not take", "LIMIT", "INDEX_PRICE", "", order.MarkPrice, 8, errModifyNoChange},
			{"limit order given an unknown price type it does not take", "LIMIT", "INDEX_PRICE", "", order.UnknownPriceType, 8, errModifyNoChange},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				existing := `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":21,"side":"BUY","positionSide":"LONG","type":"` + tc.orderType + `","origQty":"2","price":"10","stopPrice":"9","executedQty":"0","status":"NEW","workingType":"` + tc.existing + `"}}}`
				routes := map[string][]string{"GET /openApi/swap/v2/trade/order": {existing}}
				if tc.err == nil {
					routes["DELETE /openApi/swap/v2/trade/order"] = []string{wrapperSwapCancelledReply(21, "0")}
					routes["POST /openApi/swap/v2/trade/order"] = []string{wrapperSwapPlacedReply(tc.orderType, "")}
				}
				ex, requests := wrapperTestServer(t, routes)
				_, err := ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "21", TriggerPrice: tc.triggerPrice, TriggerPriceType: tc.priceType}, 21)
				got := requests()
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, "amendOrReplaceSwapOrder should refuse a price type BingX does not take, or a modification changing nothing the order's type takes")
					assert.Len(t, got, 1, "amendOrReplaceSwapOrder should cancel nothing for a modification it refuses")
					return
				}
				require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
				require.Len(t, got, 3, "amendOrReplaceSwapOrder must fetch the order, cancel it and place its replacement")
				assert.Equal(t, tc.workingType, got[2].params.Get("workingType"), "amendOrReplaceSwapOrder should trigger the replacement on the price type asked for")
				if tc.triggerPrice == 0 {
					assert.Equal(t, "9", got[2].params.Get("stopPrice"), "amendOrReplaceSwapOrder should keep the order's trigger price when the modification sets none")
				}
			})
		}
	})

	t.Run("replace", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/order": {
				wrapperSwapOrderReply(`,"workingType":"MARK_PRICE","stopLoss":{"type":"STOP_MARKET","stopPrice":8,"price":0,"quantity":0,"workingType":"MARK_PRICE"}`),
				wrapperSwapOrderReply(""),
			},
			"DELETE /openApi/swap/v2/trade/order": {wrapperSwapCancelledReply(21, "0"), wrapperSwapCancelledReply(21, "0")},
			"POST /openApi/swap/v2/trade/order":   {wrapperSwapPlacedReply("LIMIT", ""), wrapperSwapPlacedReply("LIMIT", `,"status":"PARTIALLY_FILLED","executedQty":"0.5"`)},
		})
		resp, err := ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "21", Price: 11, NewClientOrderID: "n22"}, 21)
		require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
		got := requests()
		require.Len(t, got, 3, "amendOrReplaceSwapOrder must fetch the order, cancel it and then place its replacement")
		assert.Equal(t, http.MethodDelete, got[1].method, "amendOrReplaceSwapOrder should cancel the order before placing its replacement")
		assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "orderId": {"21"}}, got[1].params, "amendOrReplaceSwapOrder should cancel the order by its order ID")
		assert.Equal(t, url.Values{
			"symbol":        {"BTC-USDT"},
			"type":          {"LIMIT"},
			"side":          {"BUY"},
			"positionSide":  {"LONG"},
			"price":         {"11"},
			"quantity":      {"2"},
			"workingType":   {"MARK_PRICE"},
			"stopLoss":      {`{"type":"STOP_MARKET","stopPrice":8,"workingType":"MARK_PRICE"}`},
			"clientOrderId": {"n22"},
			"timeInForce":   {"GTC"},
		}, got[2].params, "amendOrReplaceSwapOrder should place the order's total, keeping what the modification leaves unchanged")
		assert.Equal(t, "22", resp.OrderID, "amendOrReplaceSwapOrder should return the replacement's order ID")
		assert.Equal(t, "n22", resp.ClientOrderID, "amendOrReplaceSwapOrder should return the replacement's client order ID")
		assert.Equal(t, 11.0, resp.Price, "amendOrReplaceSwapOrder should return the replacement's price")
		assert.Equal(t, 2.0, resp.Amount, "amendOrReplaceSwapOrder should return the replacement's amount")
		assert.Equal(t, 2.0, resp.RemainingAmount, "amendOrReplaceSwapOrder should return the replacement's unfilled amount")
		assert.Equal(t, order.New, resp.Status, "amendOrReplaceSwapOrder should report a replacement without a status new")
		assert.Equal(t, order.GoodTillCancel, resp.TimeInForce, "amendOrReplaceSwapOrder should return the replacement's time in force")
		assert.Equal(t, order.Limit, resp.Type, "amendOrReplaceSwapOrder should return the replacement's type")
		assert.Equal(t, order.Buy, resp.Side, "amendOrReplaceSwapOrder should return the replacement's side")

		resp, err = ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "21", Price: 11}, 21)
		require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
		assert.Equal(t, order.PartiallyFilled, resp.Status, "amendOrReplaceSwapOrder should return the status the placement reports")
		assert.Equal(t, 1.5, resp.RemainingAmount, "amendOrReplaceSwapOrder should return the replacement's unfilled amount less what its placement executed")
	})

	t.Run("carried values", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			existing string
			action   order.Modify
			exp      url.Values
			pair     currency.Pair // BTC-USDT when unset
		}{
			{
				name:     "one-way reduce only stop limit order",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"BOTH","type":"STOP","origQty":"1","price":"9","stopPrice":"9.5","executedQty":"0","status":"NEW","reduceOnly":true,"workingType":"CONTRACT_PRICE","stopGuaranteed":"true","positionID":77,"takeProfit":{"type":"TAKE_PROFIT_MARKET","stopPrice":12,"price":0,"quantity":0,"workingType":"MARK_PRICE"},"stopLoss":{"type":"STOP_MARKET","stopPrice":8,"price":0,"quantity":0,"workingType":"CONTRACT_PRICE"}}`,
				action:   order.Modify{TriggerPrice: 9.6, TimeInForce: order.ImmediateOrCancel},
				exp: url.Values{
					"symbol": {"BTC-USDT"}, "type": {"STOP"}, "side": {"SELL"}, "positionSide": {"BOTH"}, "reduceOnly": {"true"}, "price": {"9"}, "quantity": {"1"},
					"stopPrice": {"9.6"}, "workingType": {"CONTRACT_PRICE"}, "takeProfit": {`{"type":"TAKE_PROFIT_MARKET","stopPrice":12,"workingType":"MARK_PRICE"}`},
					"stopLoss": {`{"type":"STOP_MARKET","stopPrice":8,"workingType":"CONTRACT_PRICE"}`}, "timeInForce": {"IOC"}, "stopGuaranteed": {"true"}, "positionId": {"77"},
				},
			},
			{
				name:     "close position order",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"STOP_MARKET","origQty":"1","stopPrice":"9","executedQty":"0","status":"NEW","closePosition":"true","positionID":78}`,
				action:   order.Modify{TriggerPrice: 8},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "stopPrice": {"8"}, "closePosition": {"true"}, "positionId": {"78"}},
			},
			{
				name:     "trailing order with a price rate",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{TriggerPrice: 110},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "priceRate": {"0.01"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"110"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order with a price rate given a trailing distance",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 6},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"6"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order with a price rate given a trailing distance and an amount",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 6, Amount: 3},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"3"}, "price": {"6"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "take profit or stop loss trailing order with a price rate given a trailing distance",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_TP_SL","origQty":"1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 6},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_TP_SL"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"6"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order with a price rate whose lookup reports a price",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"1.1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{TriggerPrice: 110},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "priceRate": {"0.01"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"110"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order with a price rate whose lookup reports a price, given a trailing distance",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"1.1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 6},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"6"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order with a price rate given the price its lookup reports as a trailing distance",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"1.1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 1.1},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"1.1"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "take profit or stop loss trailing order with a price rate whose lookup reports a price, given an amount",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_TP_SL","origQty":"1","price":"1.1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Amount: 3},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_TP_SL"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"3"}, "priceRate": {"0.01"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "take profit or stop loss trailing order with a price rate given the price its lookup reports as a trailing distance",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_TP_SL","origQty":"1","price":"1.1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 1.1},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_TP_SL"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"1.1"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "take profit or stop loss trailing order with a distance given an amount",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_TP_SL","origQty":"1","price":"5","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","actPrice":"100","positionID":79}`,
				action:   order.Modify{Amount: 3},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_TP_SL"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"3"}, "price": {"5"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order with a distance given its first activation price",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"5","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","positionID":79}`,
				action:   order.Modify{TriggerPrice: 110},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"5"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"110"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order with a price rate given a trailing distance and an activation price",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"1.1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 6, TriggerPrice: 110},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"6"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"110"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order with a price rate given a trailing distance equal to its rate",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"1.1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 0.01},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"0.01"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order at the maximum price rate whose lookup reports a price, given an amount",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"1.1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"1","actPrice":"100","positionID":79}`,
				action:   order.Modify{Amount: 3},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"3"}, "priceRate": {"1"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order with a price rate given a trailing distance below its rate",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"1.1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 0.005},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"0.005"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order with a price rate given a trailing distance equal to its rate times its activation price",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"1.1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 1},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"1"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order given a lower activation price",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"5","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","actPrice":"100","positionID":79}`,
				action:   order.Modify{TriggerPrice: 90},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"5"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"90"}, "positionId": {"79"}},
			},
			{
				name:     "pending trailing order with a price rate whose lookup reports a price, given an amount",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"1.1","executedQty":"0","status":"PENDING","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Amount: 3},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"3"}, "priceRate": {"0.01"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order settled in USDC with a price rate given a trailing distance",
				existing: `{"symbol":"BTC-USDC","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"1.1","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"0.01","actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 6},
				exp:      url.Values{"symbol": {"BTC-USDC"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"6"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
				pair:     currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter),
			},
			{
				name:     "trailing order with a distance given an amount",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"5","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","actPrice":"100","positionID":79}`,
				action:   order.Modify{Amount: 3},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"3"}, "price": {"5"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order whose lookup reports neither a distance nor a rate, given a trailing distance",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"0","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"","actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 6},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"6"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order whose lookup reports its distance without a price, given an activation price",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"0","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"","trailingStopDistance":5.5,"actPrice":"100","positionID":79}`,
				action:   order.Modify{TriggerPrice: 110},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"5.5"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"110"}, "positionId": {"79"}},
			},
			{
				name:     "take profit or stop loss trailing order whose lookup reports its distance without a price, given an activation price past its step",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_TP_SL","origQty":"1","price":"0","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"","trailingStopDistance":5.5,"actPrice":"100","positionID":79}`,
				action:   order.Modify{TriggerPrice: 110.07},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_TP_SL"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"5.5"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"110.07"}, "positionId": {"79"}},
			},
			{
				name:     "trailing order whose lookup reports its distance without a price, given another",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"TRAILING_TP_SL","origQty":"1","price":"0","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"","trailingStopDistance":5.5,"actPrice":"100","positionID":79}`,
				action:   order.Modify{Price: 6.25},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"TRAILING_TP_SL"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"1"}, "price": {"6.25"}, "workingType": {"MARK_PRICE"}, "activationPrice": {"100"}, "positionId": {"79"}},
			},
			{
				name:     "stop limit order given an amount and prices past their steps",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"SELL","positionSide":"LONG","type":"STOP","origQty":"1","price":"9","stopPrice":"10","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","positionID":79}`,
				action:   order.Modify{Price: 8.76, Amount: 2.7, TriggerPrice: 9.87},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"STOP"}, "side": {"SELL"}, "positionSide": {"LONG"}, "quantity": {"2.7"}, "price": {"8.76"}, "stopPrice": {"9.87"}, "workingType": {"MARK_PRICE"}, "positionId": {"79"}},
			},
			{
				name:     "limit order that opens a position given an amount and a price past their steps",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"0","status":"NEW"}`,
				action:   order.Modify{Amount: 3.4, Price: 11.07},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"LIMIT"}, "side": {"BUY"}, "positionSide": {"LONG"}, "quantity": {"3.4"}, "price": {"11.07"}, "timeInForce": {"GTC"}},
			},
			{
				name:     "limit order given a new amount and a price raised by less than a step",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"0","status":"NEW"}`,
				action:   order.Modify{Amount: 3, Price: 10.04},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"LIMIT"}, "side": {"BUY"}, "positionSide": {"LONG"}, "quantity": {"3"}, "price": {"10.04"}, "timeInForce": {"GTC"}},
			},
			{
				name:     "limit order given a new price and an amount raised by less than a step",
				existing: `{"symbol":"BTC-USDT","orderId":23,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"0","status":"NEW"}`,
				action:   order.Modify{Amount: 2.4, Price: 11},
				exp:      url.Values{"symbol": {"BTC-USDT"}, "type": {"LIMIT"}, "side": {"BUY"}, "positionSide": {"LONG"}, "quantity": {"2.4"}, "price": {"11"}, "timeInForce": {"GTC"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{
					"GET /openApi/swap/v2/trade/order":    {`{"code":0,"data":{"order":` + tc.existing + `}}`},
					"DELETE /openApi/swap/v2/trade/order": {wrapperSwapCancelledReply(23, "0")},
					"POST /openApi/swap/v2/trade/order":   {wrapperSwapPlacedReply("LIMIT", "")},
				})
				action := tc.action
				action.Exchange, action.Pair, action.AssetType, action.OrderID = ex.Name, pair, asset.USDTMarginedFutures, "23"
				if !tc.pair.IsEmpty() {
					action.Pair = tc.pair
				}
				require.NoError(t, limits.Load([]limits.MinMaxLevel{{Key: key.NewExchangeAssetPair(ex.Name, action.AssetType, action.Pair), PriceStepIncrementSize: 0.1, AmountStepIncrementSize: 0.5}}), "Load must not error")
				_, err := ex.amendOrReplaceSwapOrder(t.Context(), &action, 23)
				require.NoErrorf(t, err, "amendOrReplaceSwapOrder must not error for a %s", tc.name)
				got := requests()
				require.Lenf(t, got, 3, "amendOrReplaceSwapOrder must fetch, cancel and then replace a %s", tc.name)
				assert.Equalf(t, tc.exp, got[2].params, "amendOrReplaceSwapOrder should place a replacement carrying every value of a %s", tc.name)
			})
		}
	})

	t.Run("desired total", func(t *testing.T) {
		t.Parallel()
		existing := `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":27,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"10","price":"10","executedQty":"0","status":"NEW"}}}`
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/order":    {existing, existing},
			"DELETE /openApi/swap/v2/trade/order": {wrapperSwapCancelledReply(27, "0"), wrapperSwapCancelledReply(27, "0")},
			"POST /openApi/swap/v2/trade/order":   {wrapperSwapPlacedReply("LIMIT", ""), wrapperSwapPlacedReply("LIMIT", "")},
		})
		modify := order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "27", Price: 11, Amount: 12}
		resp, err := ex.amendOrReplaceSwapOrder(t.Context(), &modify, 27)
		require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
		got := requests()
		require.Len(t, got, 3, "amendOrReplaceSwapOrder must fetch the order, cancel it and then place its replacement")
		assert.Equal(t, "12", got[2].params.Get("quantity"), "amendOrReplaceSwapOrder should place the desired total")
		assert.Equal(t, 12.0, resp.Amount, "amendOrReplaceSwapOrder should return the replacement's amount")
		assert.Equal(t, 12.0, resp.RemainingAmount, "amendOrReplaceSwapOrder should return the replacement's unfilled amount")

		modify.Amount = 0
		resp, err = ex.amendOrReplaceSwapOrder(t.Context(), &modify, 27)
		require.NoError(t, err, "amendOrReplaceSwapOrder must not error for a modification without a desired total")
		got = requests()
		require.Len(t, got, 6, "amendOrReplaceSwapOrder must fetch the order, cancel it and then place its replacement")
		assert.Equal(t, "10", got[5].params.Get("quantity"), "amendOrReplaceSwapOrder should place the existing order's total without a desired total")
		assert.Equal(t, 10.0, resp.Amount, "amendOrReplaceSwapOrder should return the replacement's amount")
		assert.Equal(t, 10.0, resp.RemainingAmount, "amendOrReplaceSwapOrder should return the replacement's unfilled amount")
	})

	t.Run("partly executed order", func(t *testing.T) {
		t.Parallel()
		existing := `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":27,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"10","price":"10","executedQty":"4","status":"PARTIALLY_FILLED"}}}`
		unexecuted := strings.Replace(strings.Replace(existing, `"executedQty":"4"`, `"executedQty":"0"`, 1), "PARTIALLY_FILLED", "NEW", 1)
		for _, tc := range []struct {
			name, lookup, cancel string
			price, amount        float64
			err                  error
			message              string
		}{
			{name: "desired total above the executed quantity", lookup: existing, price: 11, amount: 10, err: errModifyPartlyExecuted, message: "order 27 has executed 4"},
			{name: "desired total executed", lookup: existing, price: 11, amount: 4, err: errModifyPartlyExecuted, message: "order 27 has executed 4"},
			{name: "existing total", lookup: existing, price: 11, err: errModifyPartlyExecuted, message: "order 27 has executed 4"},
			{name: "documented status spelling", lookup: strings.Replace(strings.Replace(existing, `"executedQty":"4"`, `"executedQty":"0.0001"`, 1), "PARTIALLY_FILLED", "PARTIALLYFILLED", 1), price: 11, amount: 10, err: errModifyPartlyExecuted, message: "order 27 has executed 0.0001"},
			{name: "part executed by the cancellation", lookup: unexecuted, cancel: wrapperSwapCancelledReply(27, "4"), price: 11, amount: 10, err: errCancelledOrderExecuted, message: "order 27 had executed 4 when cancelled, and no replacement was placed"},
			{name: "desired total executed by the cancellation", lookup: unexecuted, cancel: wrapperSwapCancelledReply(27, "10"), price: 11, amount: 10, err: errCancelledOrderExecuted, message: "order 27 had executed 10 when cancelled, and no replacement was placed"},
			{name: "amount alone raised", lookup: existing, amount: 12, err: errModifyPartlyExecuted, message: "order 27 has executed 4"},
			{name: "amount alone reduced in place", lookup: existing, amount: 9},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				routes := map[string][]string{"GET /openApi/swap/v2/trade/order": {tc.lookup}}
				sent := 1
				switch {
				case tc.cancel != "":
					routes["DELETE /openApi/swap/v2/trade/order"] = []string{tc.cancel}
					sent = 2
				case tc.err == nil:
					routes["POST /openApi/swap/v1/trade/amend"] = []string{`{"code":0,"data":{"orderId":27,"symbol":"BTC-USDT","quantity":9}}`}
					sent = 2
				}
				ex, requests := wrapperTestServer(t, routes)
				resp, err := ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "27", Price: tc.price, Amount: tc.amount}, 27)
				got := requests()
				require.Len(t, got, sent, "amendOrReplaceSwapOrder must place nothing, cancelling an order only when its lookup shows nothing executed")
				if tc.err == nil {
					require.NoError(t, err, "amendOrReplaceSwapOrder must amend a partly executed LIMIT order whose amount alone is reduced")
					assert.Equal(t, "/openApi/swap/v1/trade/amend", got[1].path, "amendOrReplaceSwapOrder should amend the order in place")
					assert.Equal(t, "27", resp.OrderID, "amendOrReplaceSwapOrder should keep the order ID of an order it amends")
					assert.Equal(t, 5.0, resp.RemainingAmount, "amendOrReplaceSwapOrder should return the amended order's unfilled amount")
					return
				}
				require.ErrorIs(t, err, tc.err, "amendOrReplaceSwapOrder must refuse to replace an order that executed any of its quantity")
				assert.ErrorContains(t, err, tc.message, "amendOrReplaceSwapOrder should name the order and the quantity it executed")
			})
		}
	})

	t.Run("values more precise than the contract takes", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, orderType, reply            string
			action                            order.Modify
			price, amount, trigger, remaining float64
		}{
			{
				name: "limit order", orderType: "LIMIT",
				reply:  `,"price":"68412.3","quantity":"0.0123","stopPrice":"0","status":"PARTIALLY_FILLED","executedQty":"0.0023"`,
				action: order.Modify{Price: 68412.369, Amount: 0.01234567},
				price:  68412.3, amount: 0.0123, remaining: 0.01,
			},
			{
				name: "stop limit order", orderType: "STOP",
				reply:  `,"price":"68412.3","quantity":"0.0123","stopPrice":"68500.1"`,
				action: order.Modify{Price: 68412.369, TriggerPrice: 68500.119, Amount: 0.01234567},
				price:  68412.3, amount: 0.0123, trigger: 68500.1, remaining: 0.0123,
			},
			{
				name: "limit order whose reply gives a trigger price", orderType: "LIMIT",
				reply:  `,"price":"68412.3","quantity":"0.0123","stopPrice":"68500.1"`,
				action: order.Modify{Price: 68412.369, Amount: 0.01234567},
				price:  68412.3, amount: 0.0123, remaining: 0.0123,
			},
			{
				name: "stop market order whose reply gives a price", orderType: "STOP_MARKET",
				reply:  `,"price":"68400","quantity":"0.0123","stopPrice":"68500.1"`,
				action: order.Modify{TriggerPrice: 68500.119, Amount: 0.01234567},
				amount: 0.0123, trigger: 68500.1, remaining: 0.0123,
			},
			{
				name: "trailing stop whose reply gives its distance as its price", orderType: "TRAILING_STOP_MARKET",
				reply:  `,"price":"5","quantity":"0.0123","stopPrice":"0"`,
				action: order.Modify{Price: 5, TriggerPrice: 68500.119, Amount: 0.01234567},
				amount: 0.0123, trigger: 68500.119, remaining: 0.0123,
			},
			{
				name: "trailing stop whose reply gives its activation price", orderType: "TRAILING_STOP_MARKET",
				reply:  `,"price":"5","quantity":"0.0123","stopPrice":"0","activationPrice":"68500.1"`,
				action: order.Modify{Price: 5, TriggerPrice: 68500.119, Amount: 0.01234567},
				amount: 0.0123, trigger: 68500.1, remaining: 0.0123,
			},
			{
				name: "trailing stop without an activation price, whose reply gives one", orderType: "TRAILING_STOP_MARKET",
				reply:  `,"price":"5","quantity":"0.0123","stopPrice":"0","activationPrice":"68500.1"`,
				action: order.Modify{Price: 5, Amount: 0.01234567},
				amount: 0.0123, trigger: 68500.1, remaining: 0.0123,
			},
			{
				name: "stop market order whose reply gives a zero amount", orderType: "STOP_MARKET",
				reply:  `,"price":"0","quantity":"0","stopPrice":"68500.1"`,
				action: order.Modify{TriggerPrice: 68500.119, Amount: 0.01234567},
				amount: 0.01234567, trigger: 68500.1, remaining: 0.01234567,
			},
			{
				name: "reply without them", orderType: "STOP",
				action: order.Modify{Price: 68412.369, TriggerPrice: 68500.119, Amount: 0.01234567},
				price:  68412.369, amount: 0.01234567, trigger: 68500.119, remaining: 0.01234567,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := wrapperTestServer(t, map[string][]string{
					"GET /openApi/swap/v2/trade/order":    {`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":28,"side":"BUY","positionSide":"LONG","type":"` + tc.orderType + `","origQty":"0.5","price":"10","stopPrice":"9","executedQty":"0","status":"NEW","workingType":"MARK_PRICE"}}}`},
					"DELETE /openApi/swap/v2/trade/order": {wrapperSwapCancelledReply(28, "0")},
					"POST /openApi/swap/v2/trade/order":   {wrapperSwapPlacedReply(tc.orderType, tc.reply)},
				})
				action := tc.action
				action.Exchange, action.Pair, action.AssetType, action.OrderID = ex.Name, pair, asset.USDTMarginedFutures, "28"
				resp, err := ex.amendOrReplaceSwapOrder(t.Context(), &action, 28)
				require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
				assert.Equal(t, tc.price, resp.Price, "amendOrReplaceSwapOrder should report the price placed")
				assert.Equal(t, tc.amount, resp.Amount, "amendOrReplaceSwapOrder should report the amount placed")
				assert.Equal(t, tc.trigger, resp.TriggerPrice, "amendOrReplaceSwapOrder should report the trigger price placed")
				assert.Equal(t, tc.remaining, resp.RemainingAmount, "amendOrReplaceSwapOrder should report what is left of the amount placed")
			})
		}
	})

	t.Run("unfilled amounts in decimal arithmetic", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			action order.Modify
			routes map[string][]string
			exp    float64
		}{
			{
				name:   "amended in place",
				action: order.Modify{Amount: 0.3},
				routes: map[string][]string{
					"GET /openApi/swap/v2/trade/order":  {`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":28,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"0.4","price":"10","executedQty":"0.1","status":"PARTIALLY_FILLED"}}}`},
					"POST /openApi/swap/v1/trade/amend": {`{"code":0,"data":{"orderId":28,"symbol":"BTC-USDT","quantity":0.3}}`},
				},
				exp: 0.2,
			},
			{
				name:   "replaced",
				action: order.Modify{Price: 11, Amount: 0.3},
				routes: map[string][]string{
					"GET /openApi/swap/v2/trade/order":    {`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":28,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"0.5","price":"10","executedQty":"0","status":"NEW"}}}`},
					"DELETE /openApi/swap/v2/trade/order": {wrapperSwapCancelledReply(28, "0")},
					"POST /openApi/swap/v2/trade/order":   {wrapperSwapPlacedReply("LIMIT", `,"status":"PARTIALLY_FILLED","executedQty":"0.1"`)},
				},
				exp: 0.2,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := wrapperTestServer(t, tc.routes)
				action := tc.action
				action.Exchange, action.Pair, action.AssetType, action.OrderID = ex.Name, pair, asset.USDTMarginedFutures, "28"
				resp, err := ex.amendOrReplaceSwapOrder(t.Context(), &action, 28)
				require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
				assert.Equal(t, tc.exp, resp.RemainingAmount, "amendOrReplaceSwapOrder should subtract the executed quantity in decimal arithmetic")
			})
		}
	})

	t.Run("position ID", func(t *testing.T) {
		t.Parallel()
		lookup := func(side, positionID string) string {
			return `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":26,"side":"` + side + `","positionSide":"LONG","type":"LIMIT","origQty":"1","price":"12","executedQty":"0","status":"NEW","positionID":` + positionID + `}}}`
		}
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/order":      {lookup("SELL", "2085388523545022500"), lookup("BUY", "2085388523545022500"), lookup("SELL", "0"), lookup("SELL", "0")},
			"GET /openApi/swap/v2/trade/marginType": {`{"code":0,"data":{"marginType":"SEPARATE_ISOLATED"}}`, `{"code":100500,"msg":"busy"}`},
			"DELETE /openApi/swap/v2/trade/order":   {wrapperSwapCancelledReply(26, "0"), wrapperSwapCancelledReply(26, "0")},
			"POST /openApi/swap/v2/trade/order":     {wrapperSwapPlacedReply("LIMIT", ""), wrapperSwapPlacedReply("LIMIT", "")},
		})
		modify := &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "26", Price: 13}
		_, err := ex.amendOrReplaceSwapOrder(t.Context(), modify, 26)
		require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
		got := requests()
		require.Len(t, got, 3, "amendOrReplaceSwapOrder must replace a closing order whose position ID its lookup returned without checking the margin type")
		assert.Equal(t, "2085388523545022500", got[2].params.Get("positionId"), "amendOrReplaceSwapOrder should keep a closing order's position ID")

		_, err = ex.amendOrReplaceSwapOrder(t.Context(), modify, 26)
		require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
		got = requests()
		require.Len(t, got, 6, "amendOrReplaceSwapOrder must fetch, cancel and then replace an opening order")
		assert.False(t, got[5].params.Has("positionId"), "amendOrReplaceSwapOrder should not send the position ID of an order that closes no position")

		_, err = ex.amendOrReplaceSwapOrder(t.Context(), modify, 26)
		assert.ErrorIs(t, err, errSwapPositionIDRequired, "amendOrReplaceSwapOrder should refuse to replace a separate isolated closing order without its position ID")
		_, err = ex.amendOrReplaceSwapOrder(t.Context(), modify, 26)
		assert.ErrorIs(t, err, errAPIResponse, "amendOrReplaceSwapOrder should return the margin type lookup's error")
		for _, r := range requests()[6:] {
			assert.NotEqual(t, http.MethodDelete, r.method, "amendOrReplaceSwapOrder should not cancel an order it refuses to replace")
		}
	})

	t.Run("client order ID", func(t *testing.T) {
		t.Parallel()
		stop := `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":28,"side":"SELL","positionSide":"BOTH","type":"STOP","origQty":"1","price":"9","stopPrice":"9.5","executedQty":"0","status":"NEW","reduceOnly":true}}}`
		ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v2/trade/order": {stop}})
		_, err := ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "28", Price: 8, NewClientOrderID: "n28"}, 28)
		assert.ErrorIs(t, err, errSwapClientOrderIDUnsupportedType, "amendOrReplaceSwapOrder should refuse a new client order ID for a STOP order")
		assert.Len(t, requests(), 1, "amendOrReplaceSwapOrder should refuse the modification before cancelling the order or looking its margin type up")
	})

	t.Run("replacement checks", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, orderType, workingType, guaranteed, sides, position, quantity, executed string
			minimum, minimumQuantity, step                                                float64
			action                                                                        order.Modify
			err                                                                           error
		}{
			{name: "own client order ID", orderType: "LIMIT", action: order.Modify{Price: 11, NewClientOrderID: "c30"}, err: errClientOrderIDReused},
			{name: "own client order ID in upper case", orderType: "LIMIT", action: order.Modify{Price: 11, NewClientOrderID: "C30"}, err: errClientOrderIDReused},
			{name: "raised amount with its own client order ID in upper case", orderType: "LIMIT", action: order.Modify{Amount: 3, NewClientOrderID: "C30"}, err: errClientOrderIDReused},
			{name: "client order ID with a comma", orderType: "LIMIT", action: order.Modify{Price: 11, NewClientOrderID: "c,30"}, err: errInvalidClientOrderID},
			{name: "client order ID with a comma and no other change", orderType: "LIMIT", action: order.Modify{NewClientOrderID: "c,30"}, err: errInvalidClientOrderID},
			{name: "mark price of a guaranteed stop market order", orderType: "STOP_MARKET", workingType: "CONTRACT_PRICE", guaranteed: "true", action: order.Modify{TriggerPriceType: order.MarkPrice}, err: errGuaranteedStopPriceType},
			{name: "index price of a guaranteed stop limit order with the fee cut", orderType: "STOP", workingType: "CONTRACT_PRICE", guaranteed: "cutfee", action: order.Modify{TriggerPrice: 8, TriggerPriceType: order.IndexPrice}, err: errGuaranteedStopPriceType},
			{name: "trigger price of a guaranteed stop market order on the mark price", orderType: "STOP_MARKET", workingType: "MARK_PRICE", guaranteed: "true", action: order.Modify{TriggerPrice: 8}, err: errGuaranteedStopPriceType},
			{name: "price of a guaranteed stop limit order on the index price with the fee cut", orderType: "STOP", workingType: "INDEX_PRICE", guaranteed: "cutfee", action: order.Modify{Price: 9}, err: errGuaranteedStopPriceType},
			{name: "own mark price and a new trigger price of a guaranteed stop market order", orderType: "STOP_MARKET", workingType: "MARK_PRICE", guaranteed: "true", action: order.Modify{TriggerPrice: 8, TriggerPriceType: order.MarkPrice}, err: errGuaranteedStopPriceType},
			{name: "last price of a guaranteed stop market order", orderType: "STOP_MARKET", workingType: "CONTRACT_PRICE", guaranteed: "true", action: order.Modify{TriggerPrice: 8, TriggerPriceType: order.LastPrice}},
			{name: "trigger price of a guaranteed stop market order", orderType: "STOP_MARKET", workingType: "CONTRACT_PRICE", guaranteed: "true", action: order.Modify{TriggerPrice: 8}},
			{name: "mark price of a guaranteed take profit", orderType: "TAKE_PROFIT_MARKET", workingType: "CONTRACT_PRICE", guaranteed: "true", action: order.Modify{TriggerPriceType: order.MarkPrice}},
			{name: "mark price of an ordinary stop", orderType: "STOP_MARKET", workingType: "CONTRACT_PRICE", guaranteed: "false", action: order.Modify{TriggerPriceType: order.MarkPrice}},
			{name: "trigger price of a guaranteed take profit on the mark price", orderType: "TAKE_PROFIT_MARKET", workingType: "MARK_PRICE", guaranteed: "true", action: order.Modify{TriggerPrice: 8}},
			{name: "trigger price of an ordinary stop on the mark price", orderType: "STOP_MARKET", workingType: "MARK_PRICE", guaranteed: "false", action: order.Modify{TriggerPrice: 8}},
			{name: "price at the minimum value", orderType: "LIMIT", minimum: 19, action: order.Modify{Price: 9.5}},
			{name: "price below the minimum value", orderType: "LIMIT", minimum: 19, action: order.Modify{Price: 9}, err: limits.ErrNotionalValue},
			{name: "price and amount below the minimum value", orderType: "LIMIT", minimum: 19, action: order.Modify{Price: 11, Amount: 1}, err: limits.ErrNotionalValue},
			{name: "price below the minimum value of a long order with a position ID", orderType: "LIMIT", sides: "BUY/LONG", position: `,"positionID":5`, minimum: 19, action: order.Modify{Price: 9}, err: limits.ErrNotionalValue},
			{name: "price below the minimum value of a short order", orderType: "LIMIT", sides: "SELL/SHORT", minimum: 19, action: order.Modify{Price: 9}, err: limits.ErrNotionalValue},
			{name: "price below the minimum value of a stop limit order", orderType: "STOP", minimum: 19, action: order.Modify{Price: 9}, err: limits.ErrNotionalValue},
			{name: "price below the minimum value of a take profit limit order", orderType: "TAKE_PROFIT", minimum: 19, action: order.Modify{Price: 9}, err: limits.ErrNotionalValue},
			{name: "price below the minimum value of an order that closes a position", orderType: "LIMIT", position: `,"reduceOnly":true,"positionID":5`, minimum: 19, action: order.Modify{Price: 9}},
			{name: "price below the minimum value of an order that closes a long position", orderType: "LIMIT", sides: "SELL/LONG", position: `,"positionID":5`, minimum: 19, action: order.Modify{Price: 9}},
			{name: "price below the minimum value of an order that closes a short position", orderType: "LIMIT", sides: "BUY/SHORT", position: `,"positionID":5`, minimum: 19, action: order.Modify{Price: 9}},
			{name: "price below the minimum value of a guaranteed stop", orderType: "STOP", workingType: "CONTRACT_PRICE", guaranteed: "true", minimum: 19, action: order.Modify{Price: 9}},
			{name: "conditional order's amount below the minimum value", orderType: "TRIGGER_LIMIT", minimum: 19, action: order.Modify{Amount: 1}, err: limits.ErrNotionalValue},
			{name: "amount below the minimum quantity of a conditional market order", orderType: "TRIGGER_MARKET", minimumQuantity: 2, action: order.Modify{Amount: 1}, err: limits.ErrAmountBelowMin},
			{name: "trigger price below the minimum value of a conditional market order", orderType: "TRIGGER_MARKET", minimum: 19, action: order.Modify{TriggerPrice: 8}},
			{name: "amount below the minimum quantity of a trailing order", orderType: "TRAILING_STOP_MARKET", minimumQuantity: 2, action: order.Modify{Amount: 1}, err: limits.ErrAmountBelowMin},
			{name: "trailing distance below the minimum value", orderType: "TRAILING_STOP_MARKET", minimum: 19, action: order.Modify{Price: 1}},
			{name: "amount below a step", orderType: "LIMIT", action: order.Modify{Price: 11, Amount: 0.4}, err: limits.ErrAmountBelowMin},
			{name: "amount below a step of an order that closes a position", orderType: "LIMIT", position: `,"reduceOnly":true,"positionID":5`, action: order.Modify{Price: 11, Amount: 0.4}, err: limits.ErrAmountBelowMin},
			{name: "amount below a step of a stop market order that closes a long position", orderType: "STOP_MARKET", sides: "SELL/LONG", position: `,"positionID":5`, action: order.Modify{Amount: 0.4}, err: limits.ErrAmountBelowMin},
			{name: "price below a step of an order that closes a position", orderType: "LIMIT", position: `,"reduceOnly":true,"positionID":5`, action: order.Modify{Price: 0.4}, err: limits.ErrPriceBelowMin},
			{name: "price below a step of a guaranteed stop", orderType: "STOP", workingType: "CONTRACT_PRICE", guaranteed: "true", action: order.Modify{Price: 0.4}, err: limits.ErrPriceBelowMin},
			{name: "amount raised by less than a step", orderType: "LIMIT", action: order.Modify{Amount: 2.4}, err: errModifyNoChange},
			{name: "amount raised by a rounding error", orderType: "LIMIT", action: order.Modify{Amount: 2.0000000000000004}, err: errModifyNoChange},
			{name: "amount of a conditional order raised by less than a step", orderType: "TRIGGER_MARKET", action: order.Modify{Amount: 2.4}, err: errModifyNoChange},
			{name: "price changed by less than a step", orderType: "LIMIT", action: order.Modify{Price: 10.4}, err: errModifyNoChange},
			{name: "price of a conditional limit order raised by less than a step", orderType: "TRIGGER_LIMIT", action: order.Modify{Price: 10.4}, err: errModifyNoChange},
			{name: "amount and price of an order that closes a position raised by less than a step", orderType: "LIMIT", position: `,"reduceOnly":true,"positionID":5`, action: order.Modify{Amount: 2.4, Price: 10.4}, err: errModifyNoChange},
			{name: "price of a guaranteed stop raised by less than a step", orderType: "STOP", workingType: "CONTRACT_PRICE", guaranteed: "true", action: order.Modify{Price: 10.4}, err: errModifyNoChange},
			{name: "own amount and price between two steps", orderType: "LIMIT", action: order.Modify{Price: 10, Amount: 2}, step: 4, err: errModifyNoChange},
			{name: "own amount of a partly filled order between two steps", orderType: "LIMIT", quantity: "2.5", executed: "0.5", action: order.Modify{Amount: 2.5}, step: 1, err: errModifyNoChange},
			{name: "amount and price raised by less than a step from between two steps", orderType: "LIMIT", quantity: "6", action: order.Modify{Amount: 7, Price: 11}, step: 4, err: errModifyNoChange},
			{name: "own amount below a step beside a new price of an order that closes a position", orderType: "LIMIT", position: `,"reduceOnly":true,"positionID":5`, action: order.Modify{Price: 12}, step: 4, err: limits.ErrAmountBelowMin},
			{name: "own price below a step beside a new amount of an order that closes a position", orderType: "LIMIT", position: `,"reduceOnly":true,"positionID":5`, action: order.Modify{Amount: 32}, step: 16, err: limits.ErrPriceBelowMin},
			{name: "own price below a step beside a new trigger price of a guaranteed stop", orderType: "STOP", workingType: "CONTRACT_PRICE", guaranteed: "true", action: order.Modify{TriggerPrice: 8}, step: 16, err: limits.ErrPriceBelowMin},
			{name: "amount below a step beside a new trigger price of a guaranteed stop", orderType: "STOP_MARKET", workingType: "CONTRACT_PRICE", guaranteed: "true", action: order.Modify{Amount: 0.4, TriggerPrice: 8}},
			{name: "own amount below a step beside a new trigger price of a guaranteed stop", orderType: "STOP_MARKET", workingType: "CONTRACT_PRICE", guaranteed: "cutfee", action: order.Modify{TriggerPrice: 8}, step: 4},
			{name: "own amount below a step beside a new distance of a trailing order", orderType: "TRAILING_STOP_MARKET", action: order.Modify{Price: 12}, step: 4, err: limits.ErrAmountBelowMin},
			{name: "NaN amount", orderType: "LIMIT", action: order.Modify{Price: 11, Amount: math.NaN()}, err: order.ErrAmountIsInvalid},
			{name: "amount of a planned reverse", orderType: "TRIGGER_REVERSE_MARKET", workingType: "MARK_PRICE", action: order.Modify{Amount: 3}, err: order.ErrUnrecognisedOrderType},
			{name: "reduced amount of a planned reverse modified as a limit order", orderType: "TRIGGER_REVERSE_MARKET", workingType: "MARK_PRICE", action: order.Modify{Type: order.Limit, Amount: 1}, err: order.ErrUnrecognisedOrderType},
			{name: "trigger price of a planned reverse", orderType: "TRIGGER_REVERSE_MARKET", workingType: "MARK_PRICE", action: order.Modify{TriggerPrice: 8}, err: order.ErrUnrecognisedOrderType},
			{name: "trailing distance below a price step", orderType: "TRAILING_STOP_MARKET", action: order.Modify{Price: 0.4}},
			{name: "trailing distance changed by less than a price step", orderType: "TRAILING_STOP_MARKET", action: order.Modify{Price: 10.4}},
			{name: "own client order ID beside other settings", orderType: "LIMIT", action: order.Modify{ClientOrderID: "c30", NewClientOrderID: "c30", Type: order.Limit, Side: order.Sell, TimeInForce: order.GoodTillCancel, Price: 11, Amount: 3, TriggerPrice: 8, TriggerPriceType: order.MarkPrice}, err: errClientOrderIDReused},
			{name: "mark price of a guaranteed stop beside other settings", orderType: "STOP_MARKET", workingType: "CONTRACT_PRICE", guaranteed: "true", action: order.Modify{ClientOrderID: "c30", Type: order.StopMarket, Side: order.Sell, TimeInForce: order.GoodTillCancel, Price: 9, Amount: 1, TriggerPrice: 8, TriggerPriceType: order.MarkPrice}, err: errGuaranteedStopPriceType},
			{name: "amount below the minimum value beside other settings", orderType: "LIMIT", minimum: 19, action: order.Modify{ClientOrderID: "c30", NewClientOrderID: "n31", Type: order.Limit, Side: order.Sell, TimeInForce: order.GoodTillCancel, Price: 11, Amount: 1, TriggerPrice: 8, TriggerPriceType: order.MarkPrice}, err: limits.ErrNotionalValue},
		} {
			for _, contract := range []struct {
				name       string
				a, settles asset.Item
				pair       currency.Pair
			}{
				{"USDT-M", asset.USDTMarginedFutures, asset.USDTMarginedFutures, testSwapPair},
				{"USDC-M", asset.USDCMarginedFutures, asset.USDCMarginedFutures, testUSDCMarginedPair},
				{"USDC-M as USDT-M", asset.USDTMarginedFutures, asset.USDCMarginedFutures, testUSDCMarginedPair},
			} {
				t.Run(tc.name+" "+contract.name, func(t *testing.T) {
					t.Parallel()
					side, positionSide, _ := strings.Cut(cmp.Or(tc.sides, "SELL/BOTH"), "/")
					status := "NEW"
					if tc.executed != "" {
						status = "PARTIALLYFILLED"
					}
					symbol := strings.NewReplacer("BTC-USDT", contract.pair.String())
					ex, requests := wrapperTestServer(t, map[string][]string{
						"GET /openApi/swap/v2/trade/order": {symbol.Replace(`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":30,"clientOrderId":"c30","side":"` + side + `","positionSide":"` + positionSide + `","type":"` + tc.orderType +
							`","origQty":"` + cmp.Or(tc.quantity, "2") + `","price":"10","stopPrice":"9","executedQty":"` + cmp.Or(tc.executed, "0") + `","status":"` + status + `","workingType":"` + tc.workingType + `","stopGuaranteed":"` + tc.guaranteed + `"` + tc.position + `}}}`)},
						"DELETE /openApi/swap/v2/trade/order": {symbol.Replace(wrapperSwapCancelledReply(30, "0"))},
						"POST /openApi/swap/v2/trade/order":   {symbol.Replace(wrapperSwapPlacedReply(tc.orderType, ""))},
					})
					require.NoError(t, limits.Load([]limits.MinMaxLevel{{Key: key.NewExchangeAssetPair(ex.Name, contract.settles, contract.pair), MinNotional: tc.minimum, MinimumBaseAmount: tc.minimumQuantity, PriceStepIncrementSize: cmp.Or(tc.step, 0.5), AmountStepIncrementSize: cmp.Or(tc.step, 0.5)}}), "Load must not error")
					action := tc.action
					action.Exchange, action.Pair, action.AssetType = ex.Name, contract.pair, contract.a
					if action.ClientOrderID == "" {
						action.OrderID = "30"
					}
					_, err := ex.amendOrReplaceSwapOrder(t.Context(), &action, 30)
					if tc.err != nil {
						assert.ErrorIs(t, err, tc.err, "amendOrReplaceSwapOrder should refuse the modification with the expected error")
						assert.Len(t, requests(), 1, "amendOrReplaceSwapOrder should refuse the modification before cancelling the order")
						return
					}
					require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
					got := requests()
					require.Len(t, got, 3, "amendOrReplaceSwapOrder must replace the order")
					workingType := tc.workingType
					if tc.action.TriggerPriceType == order.MarkPrice {
						workingType = "MARK_PRICE"
					}
					assert.Equal(t, workingType, got[2].params.Get("workingType"), "amendOrReplaceSwapOrder should place the replacement with the trigger price type requested, or else the order's own")
					if tc.action.TriggerPrice != 0 {
						assert.Equal(t, strconv.FormatFloat(tc.action.TriggerPrice, 'f', -1, 64), got[2].params.Get("stopPrice"), "amendOrReplaceSwapOrder should place the replacement with the trigger price requested")
					}
					if tc.action.Price != 0 {
						assert.Equal(t, strconv.FormatFloat(tc.action.Price, 'f', -1, 64), got[2].params.Get("price"), "amendOrReplaceSwapOrder should place the replacement with the price or distance requested")
					}
				})
			}
		}
	})

	t.Run("trailing stop", func(t *testing.T) {
		t.Parallel()
		trailing := `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":24,"side":"SELL","positionSide":"LONG","type":"TRAILING_STOP_MARKET","origQty":"1","price":"5","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","actPrice":"100"}}}`
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/order":      {trailing, trailing, trailing},
			"GET /openApi/swap/v2/trade/marginType": {`{"code":0,"data":{"marginType":"ISOLATED"}}`, `{"code":0,"data":{"marginType":"ISOLATED"}}`},
			"DELETE /openApi/swap/v2/trade/order":   {wrapperSwapCancelledReply(24, "0"), wrapperSwapCancelledReply(24, "0")},
			"POST /openApi/swap/v2/trade/order":     {wrapperSwapPlacedReply("TRAILING_STOP_MARKET", ""), wrapperSwapPlacedReply("TRAILING_STOP_MARKET", "")},
		})
		for _, tc := range []struct {
			name           string
			price, trigger float64
			distance       string
			activation     float64
			err            error
		}{
			{name: "activation price changes", trigger: 110, distance: "5", activation: 110},
			{name: "activation price is kept", err: errModifyNoChange},
			{name: "trailing distance changes", price: 6, distance: "6", activation: 100},
		} {
			// The rows share the server's queued replies, so they run one at a time in order
			t.Run(tc.name, func(t *testing.T) {
				before := len(requests())
				resp, err := ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "24", Price: tc.price, TriggerPrice: tc.trigger}, 24)
				got := requests()
				if tc.err != nil {
					require.ErrorIsf(t, err, tc.err, "amendOrReplaceSwapOrder must refuse a modification of a trailing stop when the %s", tc.name)
					assert.Lenf(t, got, before+1, "amendOrReplaceSwapOrder should only look the order up when the %s", tc.name)
					return
				}
				require.NoErrorf(t, err, "amendOrReplaceSwapOrder must not error when the %s", tc.name)
				assert.Equalf(t, url.Values{
					"symbol":          {"BTC-USDT"},
					"type":            {"TRAILING_STOP_MARKET"},
					"side":            {"SELL"},
					"positionSide":    {"LONG"},
					"price":           {tc.distance},
					"quantity":        {"1"},
					"workingType":     {"MARK_PRICE"},
					"activationPrice": {strconv.FormatFloat(tc.activation, 'f', -1, 64)},
				}, got[len(got)-1].params, "amendOrReplaceSwapOrder should take a trailing stop's price as its trailing distance and its trigger price as its activation price when the %s", tc.name)
				assert.Zerof(t, resp.Price, "amendOrReplaceSwapOrder should not report a trailing distance as the price when the %s", tc.name)
				assert.Equalf(t, tc.activation, resp.TriggerPrice, "amendOrReplaceSwapOrder should report the activation price as the trigger price when the %s", tc.name)
			})
		}
	})

	t.Run("trailing stop without a distance or a rate", func(t *testing.T) {
		t.Parallel()
		for _, orderType := range []OrderType{OrderTypeTrailingStopMarket, OrderTypeTrailingTakeProfitOrStopLoss} {
			t.Run(string(orderType), func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{
					"GET /openApi/swap/v2/trade/order": {`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":24,"side":"BUY","positionSide":"LONG","type":"` + string(orderType) + `","origQty":"1","price":"0","executedQty":"0","status":"NEW","workingType":"MARK_PRICE","priceRate":"","actPrice":"100"}}}`},
				})
				_, err := ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, ClientOrderID: "c24", TriggerPrice: 110}, 24)
				require.ErrorIs(t, err, errTrailingValueRequired, "amendOrReplaceSwapOrder must refuse to replace a trailing stop with nothing to trail by")
				assert.ErrorContains(t, err, "order 24 ", "amendOrReplaceSwapOrder should name the order")
				assert.Len(t, requests(), 1, "amendOrReplaceSwapOrder should refuse the modification before cancelling the order")
			})
		}
	})

	t.Run("changes the order's type cannot take", func(t *testing.T) {
		t.Parallel()
		order29 := func(fields string) string {
			return `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":29,"positionSide":"BOTH","origQty":"2","executedQty":"0","status":"NEW",` + fields + `}}}`
		}
		stopMarket := order29(`"side":"SELL","type":"STOP_MARKET","price":"0","stopPrice":"90","workingType":"MARK_PRICE"`)
		stopLimit := order29(`"side":"SELL","type":"STOP","price":"99","stopPrice":"100","workingType":"MARK_PRICE"`)
		limit := order29(`"side":"BUY","type":"LIMIT","price":"100","clientOrderId":"c29"`)
		for _, tc := range []struct {
			name, existing string
			action         order.Modify
			path           string
			exp            url.Values
		}{
			{name: "price of a stop market order", existing: stopMarket, action: order.Modify{Price: 95}},
			{name: "trigger price of a limit order", existing: limit, action: order.Modify{TriggerPrice: 105}},
			{name: "price of a FOK stop market order as the order manager hands it", existing: stopMarket, action: order.Modify{Price: 80, Amount: 2, TimeInForce: order.FillOrKill}},
			{name: "amount of a guaranteed stop", existing: order29(`"side":"SELL","type":"STOP_MARKET","stopPrice":"90","workingType":"MARK_PRICE","stopGuaranteed":"true"`), action: order.Modify{Amount: 3}},
			{name: "amount of a guaranteed stop with the fee cut", existing: order29(`"side":"SELL","type":"STOP_MARKET","stopPrice":"90","workingType":"MARK_PRICE","stopGuaranteed":"cutfee"`), action: order.Modify{Amount: 3}},
			{name: "time in force alone of a stop limit order", existing: `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":29,"side":"SELL","positionSide":"BOTH","type":"STOP","origQty":"1","price":"9","stopPrice":"9.5","executedQty":"0","status":"NEW","reduceOnly":true,"workingType":"MARK_PRICE","stopGuaranteed":"true","positionID":77}}}`, action: order.Modify{TimeInForce: order.ImmediateOrCancel}},
			{
				name: "amount of a stop market order with a price it does not take", existing: stopMarket, action: order.Modify{Price: 80, Amount: 3, TimeInForce: order.FillOrKill}, path: "/openApi/swap/v2/trade/order",
				exp: url.Values{"symbol": {"BTC-USDT"}, "type": {"STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"BOTH"}, "quantity": {"3"}, "stopPrice": {"90"}, "workingType": {"MARK_PRICE"}, "timeInForce": {"FOK"}},
			},
			{
				name: "reduced amount of a stop market order", existing: stopMarket, action: order.Modify{Amount: 1}, path: "/openApi/swap/v2/trade/order",
				exp: url.Values{"symbol": {"BTC-USDT"}, "type": {"STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"BOTH"}, "quantity": {"1"}, "stopPrice": {"90"}, "workingType": {"MARK_PRICE"}},
			},
			{
				name: "trigger price of a FOK stop limit order as the order manager hands it", existing: stopLimit, action: order.Modify{Price: 99, Amount: 2, TriggerPrice: 101, TimeInForce: order.FillOrKill}, path: "/openApi/swap/v2/trade/order",
				exp: url.Values{"symbol": {"BTC-USDT"}, "type": {"STOP"}, "side": {"SELL"}, "positionSide": {"BOTH"}, "price": {"99"}, "quantity": {"2"}, "stopPrice": {"101"}, "workingType": {"MARK_PRICE"}, "timeInForce": {"FOK"}},
			},
			{
				name: "price type alone of a stop market order", existing: stopMarket, action: order.Modify{TriggerPriceType: order.IndexPrice}, path: "/openApi/swap/v2/trade/order",
				exp: url.Values{"symbol": {"BTC-USDT"}, "type": {"STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"BOTH"}, "quantity": {"2"}, "stopPrice": {"90"}, "workingType": {"INDEX_PRICE"}},
			},
			{
				name: "price of a limit order with a trigger price it does not take", existing: limit, action: order.Modify{Price: 101, TriggerPrice: 105}, path: "/openApi/swap/v2/trade/order",
				exp: url.Values{"symbol": {"BTC-USDT"}, "type": {"LIMIT"}, "side": {"BUY"}, "positionSide": {"BOTH"}, "price": {"101"}, "quantity": {"2"}, "timeInForce": {"GTC"}},
			},
			{
				name: "trigger price of a guaranteed stop with an amount BingX ignores", existing: order29(`"side":"SELL","type":"STOP_MARKET","stopPrice":"90","workingType":"CONTRACT_PRICE","stopGuaranteed":"true"`), action: order.Modify{Amount: 3, TriggerPrice: 91}, path: "/openApi/swap/v2/trade/order",
				exp: url.Values{"symbol": {"BTC-USDT"}, "type": {"STOP_MARKET"}, "side": {"SELL"}, "positionSide": {"BOTH"}, "quantity": {"2"}, "stopPrice": {"91"}, "workingType": {"CONTRACT_PRICE"}, "stopGuaranteed": {"true"}},
			},
			{name: "client order ID a limit order already has in upper case", existing: limit, action: order.Modify{NewClientOrderID: "C29"}},
			{
				name: "amount of a partly executed limit order with its client order ID in upper case", existing: strings.Replace(strings.Replace(limit, `"executedQty":"0"`, `"executedQty":"0.5"`, 1), `"NEW"`, `"PARTIALLY_FILLED"`, 1),
				action: order.Modify{Amount: 1, NewClientOrderID: "C29"}, path: "/openApi/swap/v1/trade/amend", exp: url.Values{"symbol": {"BTC-USDT"}, "orderId": {"29"}, "quantity": {"1"}},
			},
			{
				name: "client order ID alone of a limit order", existing: limit, action: order.Modify{NewClientOrderID: "n29"}, path: "/openApi/swap/v2/trade/order",
				exp: url.Values{"symbol": {"BTC-USDT"}, "type": {"LIMIT"}, "side": {"BUY"}, "positionSide": {"BOTH"}, "price": {"100"}, "quantity": {"2"}, "timeInForce": {"GTC"}, "clientOrderId": {"n29"}},
			},
			{
				name: "reduced amount of a limit order as the order manager hands it", existing: limit, action: order.Modify{Price: 100, Amount: 1, TimeInForce: order.GoodTillCancel},
				path: "/openApi/swap/v1/trade/amend", exp: url.Values{"symbol": {"BTC-USDT"}, "orderId": {"29"}, "quantity": {"1"}},
			},
			{
				name: "reduced amount of a post-only limit order as the order manager hands it", existing: order29(`"side":"BUY","type":"LIMIT","price":"100","postOnly":true`),
				action: order.Modify{Price: 100, Amount: 1, TimeInForce: order.PostOnly | order.GoodTillCancel}, path: "/openApi/swap/v1/trade/amend", exp: url.Values{"symbol": {"BTC-USDT"}, "orderId": {"29"}, "quantity": {"1"}},
			},
			{
				name: "reduced amount of a limit order that closes a position", existing: order29(`"side":"SELL","type":"LIMIT","price":"100","reduceOnly":true`),
				action: order.Modify{Amount: 1}, path: "/openApi/swap/v1/trade/amend", exp: url.Values{"symbol": {"BTC-USDT"}, "orderId": {"29"}, "quantity": {"1"}},
			},
			{
				name: "raised amount alone of a limit order", existing: limit, action: order.Modify{Amount: 3}, path: "/openApi/swap/v2/trade/order",
				exp: url.Values{"symbol": {"BTC-USDT"}, "type": {"LIMIT"}, "side": {"BUY"}, "positionSide": {"BOTH"}, "price": {"100"}, "quantity": {"3"}, "timeInForce": {"GTC"}},
			},
			{
				name: "raised amount alone of a post-only limit order", existing: order29(`"side":"BUY","type":"LIMIT","price":"100","postOnly":true`), action: order.Modify{Amount: 3}, path: "/openApi/swap/v2/trade/order",
				exp: url.Values{"symbol": {"BTC-USDT"}, "type": {"LIMIT"}, "side": {"BUY"}, "positionSide": {"BOTH"}, "price": {"100"}, "quantity": {"3"}, "timeInForce": {"PostOnly"}},
			},
			{
				name: "time in force alone of a limit order", existing: limit, action: order.Modify{TimeInForce: order.ImmediateOrCancel}, path: "/openApi/swap/v2/trade/order",
				exp: url.Values{"symbol": {"BTC-USDT"}, "type": {"LIMIT"}, "side": {"BUY"}, "positionSide": {"BOTH"}, "price": {"100"}, "quantity": {"2"}, "timeInForce": {"IOC"}},
			},
			{
				name: "amount of a partly executed limit order with a trigger price it does not take", existing: strings.Replace(strings.Replace(limit, `"executedQty":"0"`, `"executedQty":"0.5"`, 1), `"NEW"`, `"PARTIALLY_FILLED"`, 1),
				action: order.Modify{Amount: 1, TriggerPrice: 9}, path: "/openApi/swap/v1/trade/amend", exp: url.Values{"symbol": {"BTC-USDT"}, "orderId": {"29"}, "quantity": {"1"}},
			},
			{name: "post-only time in force of a post-only limit order", existing: order29(`"side":"BUY","type":"LIMIT","price":"100","postOnly":true`), action: order.Modify{TimeInForce: order.PostOnly | order.GoodTillCancel}},
			{
				name: "amount of a limit order with a trigger price it does not take", existing: limit,
				action: order.Modify{Amount: 1, TriggerPrice: 9}, path: "/openApi/swap/v1/trade/amend", exp: url.Values{"symbol": {"BTC-USDT"}, "orderId": {"29"}, "quantity": {"1"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				routes := map[string][]string{"GET /openApi/swap/v2/trade/order": {tc.existing}}
				switch tc.path {
				case "/openApi/swap/v2/trade/order":
					routes["DELETE /openApi/swap/v2/trade/order"] = []string{wrapperSwapCancelledReply(29, "0")}
					routes["POST /openApi/swap/v2/trade/order"] = []string{wrapperSwapPlacedReply("LIMIT", "")}
				case "/openApi/swap/v1/trade/amend":
					routes["POST /openApi/swap/v1/trade/amend"] = []string{`{"code":0,"data":{"orderId":29,"symbol":"BTC-USDT","quantity":1}}`}
				}
				ex, requests := wrapperTestServer(t, routes)
				action := tc.action
				action.Exchange, action.Pair, action.AssetType, action.OrderID = ex.Name, pair, asset.USDTMarginedFutures, "29"
				resp, err := ex.amendOrReplaceSwapOrder(t.Context(), &action, 29)
				got := requests()
				if tc.path == "" {
					require.ErrorIs(t, err, errModifyNoChange, "amendOrReplaceSwapOrder must refuse a modification changing nothing the order's type takes")
					assert.ErrorContains(t, err, "order 29", "amendOrReplaceSwapOrder should name the order")
					assert.Len(t, got, 1, "amendOrReplaceSwapOrder should only look the order up")
					return
				}
				require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
				require.NotEmpty(t, got, "amendOrReplaceSwapOrder must send requests")
				last := got[len(got)-1]
				assert.Equal(t, tc.path, last.path, "amendOrReplaceSwapOrder should amend or replace the order")
				assert.Equal(t, tc.exp, last.params, "amendOrReplaceSwapOrder should send what the order's type takes")
				if tc.path == "/openApi/swap/v1/trade/amend" {
					assert.Zero(t, resp.TriggerPrice, "amendOrReplaceSwapOrder should report no trigger price for a limit order it amends")
				}
			})
		}
	})

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/order":    {`{"code":100500,"msg":"busy"}`, wrapperSwapPartlyFilledOrderReply, wrapperSwapPartlyFilledOrderReply, wrapperSwapOrderReply(""), wrapperSwapOrderReply(""), wrapperSwapOrderReply("")},
			"POST /openApi/swap/v1/trade/amend":   {`{"code":100500,"msg":"busy"}`},
			"DELETE /openApi/swap/v2/trade/order": {`{"code":100500,"msg":"busy"}`, wrapperSwapCancelledReply(21, "0")},
			"POST /openApi/swap/v2/trade/order":   {`{"code":101204,"msg":"insufficient margin"}`},
		})
		modify := func(action order.Modify) error {
			action.Exchange, action.Pair, action.AssetType, action.OrderID = ex.Name, pair, asset.USDTMarginedFutures, "21"
			_, err := ex.amendOrReplaceSwapOrder(t.Context(), &action, 21)
			return err
		}
		assert.ErrorIs(t, modify(order.Modify{Amount: 3}), errAPIResponse, "amendOrReplaceSwapOrder should return the order request's error")
		assert.ErrorIs(t, modify(order.Modify{Amount: 1}), errAPIResponse, "amendOrReplaceSwapOrder should return the amendment's error")
		assert.ErrorIs(t, modify(order.Modify{Price: 11, TimeInForce: order.GoodTillDay}), order.ErrUnsupportedTimeInForce, "amendOrReplaceSwapOrder should reject a time in force BingX does not take")
		err := modify(order.Modify{Price: 11})
		assert.ErrorIs(t, err, errAPIResponse, "amendOrReplaceSwapOrder should return the cancellation's error")
		assert.ErrorIs(t, err, errCancelReplaceFailed, "amendOrReplaceSwapOrder should report a failed cancellation")
		assert.ErrorIs(t, err, errCancelOutcomeUnknown, "amendOrReplaceSwapOrder should report a cancellation BingX found busy as one whose outcome is unknown")
		assert.ErrorContains(t, err, "cancelling order 21 got no answer showing its outcome, and the order is NEW, so no replacement was placed", "amendOrReplaceSwapOrder should report that nothing was placed")
		err = modify(order.Modify{Price: 11})
		assert.ErrorIs(t, err, errAPIResponse, "amendOrReplaceSwapOrder should return the placement's error")
		assert.ErrorIs(t, err, errCancelReplaceFailed, "amendOrReplaceSwapOrder should report a failed replacement")
		assert.ErrorContains(t, err, "order 21 was cancelled, but placing its replacement failed", "amendOrReplaceSwapOrder should report the order cancelled without its replacement")
		var placements int
		for _, r := range requests() {
			if r.method == http.MethodPost && r.path == "/openApi/swap/v2/trade/order" {
				placements++
			}
		}
		assert.Equal(t, 1, placements, "amendOrReplaceSwapOrder should place a replacement only after cancelling the order")
	})

	t.Run("order no longer open", func(t *testing.T) {
		t.Parallel()
		for _, executed := range []string{"0", "0.5"} {
			t.Run("executed "+executed, func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{
					"GET /openApi/swap/v2/trade/order": {`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":21,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"` + executed + `","status":"CANCELLED"}}}`},
				})
				_, err := ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "21", Price: 11}, 21)
				assert.ErrorIs(t, err, errOrderNotOpen, "amendOrReplaceSwapOrder should refuse an order its lookup shows cancelled")
				assert.NotErrorIs(t, err, errModifyPartlyExecuted, "amendOrReplaceSwapOrder should refuse a cancelled order as no longer open, whatever it executed")
				assert.Len(t, requests(), 1, "amendOrReplaceSwapOrder should neither cancel nor replace an order no longer open")
			})
		}
	})

	t.Run("order of another pair", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, symbol string
			pair         currency.Pair
			a            asset.Item
		}{
			{"USDT-M order of another base", "ETH-USDT", pair, asset.USDTMarginedFutures},
			{"USDC-M order as USDT-M", "BTC-USDC", pair, asset.USDTMarginedFutures},
			{"USDT-M order without a symbol", "", pair, asset.USDTMarginedFutures},
			{"USDC-M order of another base", "ETH-USDC", testUSDCMarginedPair, asset.USDCMarginedFutures},
			{"USDT-M order as USDC-M", "BTC-USDT", testUSDCMarginedPair, asset.USDCMarginedFutures},
			{"USDC-M order without a symbol", "", testUSDCMarginedPair, asset.USDCMarginedFutures},
		} {
			for change, action := range map[string]order.Modify{"price": {Price: 11}, "amount": {Amount: 1}} {
				t.Run(tc.name+", "+change, func(t *testing.T) {
					t.Parallel()
					ex, requests := wrapperTestServer(t, map[string][]string{
						"GET /openApi/swap/v2/trade/order": {strings.Replace(wrapperSwapPartlyFilledOrderReply, "BTC-USDT", tc.symbol, 1)},
					})
					action.Exchange, action.Pair, action.AssetType, action.OrderID = ex.Name, tc.pair, tc.a, "21"
					_, err := ex.amendOrReplaceSwapOrder(t.Context(), &action, 21)
					assert.ErrorIs(t, err, errModifyPairMismatch, "amendOrReplaceSwapOrder should refuse an order its lookup doesn't show to be of the pair named")
					assert.Len(t, requests(), 1, "amendOrReplaceSwapOrder should neither amend nor cancel an order of another pair")
				})
			}
		}
	})

	t.Run("failed cancellation", func(t *testing.T) {
		t.Parallel()
		lookedUp := func(status, executed string) string {
			return `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":21,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"` + executed + `","status":"` + status + `"}}}`
		}
		refusal, failedLookup := `{"code":109421,"msg":"order not exist"}`, `{"code":100001,"msg":"signature"}`
		cases := []wrapperFailedCancellationCase{
			{name: "refusal, order cancelled", cancel: refusal, lookup: lookedUp("CANCELLED", "1"), errs: []error{errOrderNotOpen, order.ErrOrderNotFound}},
			{name: "refusal, order cancelled after executing the desired total", cancel: refusal, lookup: lookedUp("CANCELLED", "2"), errs: []error{errOrderNotOpen, order.ErrOrderNotFound}},
			{name: "refusal, order filled", cancel: refusal, lookup: lookedUp("FILLED", "2"), errs: []error{errCancelledOrderExecuted, order.ErrOrderNotFound}},
			{name: "refusal, order still open", cancel: refusal, lookup: lookedUp("PARTIALLY_FILLED", "0.5"), errs: []error{errCancelReplaceFailed, order.ErrOrderNotFound}, notErrs: []error{errCancelOutcomeUnknown}},
			{name: "refusal, status that does not show whether the order is open", cancel: refusal, lookup: lookedUp("ODD", "0.5"), errs: []error{errCancelReplaceFailed, order.ErrOrderNotFound}, notErrs: []error{errCancelOutcomeUnknown}},
			{name: "refusal, failed lookup", cancel: refusal, lookup: failedLookup, errs: []error{errCancelOutcomeUnknown, order.ErrOrderNotFound, request.ErrAuthRequestFailed}},
			{name: "no answer, order cancelled", cancel: wrapperNoReply, lookup: lookedUp("CANCELLED", "0"), quantity: "2"},
			{name: "no answer, order cancelled after executing part of it", cancel: wrapperNoReply, lookup: lookedUp("CANCELLED", "0.5"), errs: []error{errCancelledOrderExecuted}, notErrs: []error{errCancelOutcomeUnknown}},
			{name: "no answer, order cancelled after executing the desired total", cancel: wrapperNoReply, lookup: lookedUp("CANCELLED", "2"), errs: []error{errCancelledOrderExecuted}},
			{name: "no answer, order filled", cancel: wrapperNoReply, lookup: lookedUp("FILLED", "2"), errs: []error{errCancelledOrderExecuted}},
			{name: "no answer, order still open", cancel: wrapperNoReply, lookup: lookedUp("PARTIALLY_FILLED", "0.5"), errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown}},
			{name: "no answer, status that does not show whether the order is open", cancel: wrapperNoReply, lookup: lookedUp("ODD", "0.5"), errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown}},
			{name: "no answer, failed lookup", cancel: wrapperNoReply, lookup: failedLookup, errs: []error{errCancelOutcomeUnknown, request.ErrAuthRequestFailed}},
			{name: "no answer, lookup of another pair", cancel: wrapperNoReply, lookup: strings.Replace(lookedUp("CANCELLED", "0"), "BTC-USDT", "ETH-USDT", 1), errs: []error{errCancelOutcomeUnknown, errModifyPairMismatch}},
		}
		codes := []string{"100500", "109400", "109500", "109701", "110500"}
		busy := make([]wrapperFailedCancellationCase, 0, 3*len(codes))
		for _, code := range codes {
			failure := `{"code":` + code + `,"msg":"busy"}`
			busy = append(busy,
				wrapperFailedCancellationCase{name: "code " + code + ", order cancelled", cancel: failure, lookup: lookedUp("CANCELLED", "0"), quantity: "2"},
				wrapperFailedCancellationCase{name: "code " + code + ", order cancelled after executing part of it", cancel: failure, lookup: lookedUp("CANCELLED", "0.5"), errs: []error{errCancelledOrderExecuted}, notErrs: []error{errCancelOutcomeUnknown}},
				wrapperFailedCancellationCase{name: "code " + code + ", order still open", cancel: failure, lookup: lookedUp("PARTIALLY_FILLED", "0.5"), errs: []error{errCancelReplaceFailed, errCancelOutcomeUnknown, errAPIResponse}},
			)
		}
		for _, tc := range append(append(cases, busy...), wrapperSendFailureCases(cases)...) {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				routes := map[string][]string{"GET /openApi/swap/v2/trade/order": {wrapperSwapOrderReply(""), tc.lookup}}
				// The order is looked up, cancelled and looked up again, unless the rate limiter refuses the cancellation
				sent := 3
				if tc.cancel == wrapperRateLimited {
					sent = 2
				} else {
					routes["DELETE /openApi/swap/v2/trade/order"] = []string{tc.cancel}
				}
				if tc.quantity != "" {
					routes["POST /openApi/swap/v2/trade/order"] = []string{wrapperSwapPlacedReply("LIMIT", "")}
				}
				ex, requests := wrapperTestServer(t, routes)
				ctx := t.Context()
				if tc.cancel == wrapperRateLimited {
					ctx = wrapperRefuseByRateLimit(t, ex, swapCancelOrderRate)
				}
				resp, err := ex.amendOrReplaceSwapOrder(ctx, &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "21", Price: 11}, 21)
				got := requests()
				if tc.quantity == "" {
					require.Error(t, err, "amendOrReplaceSwapOrder must place nothing for this outcome")
					for _, target := range tc.errs {
						assert.ErrorIs(t, err, target, "amendOrReplaceSwapOrder should return the outcome the cancellation's answer and the lookup after it show")
					}
					for _, target := range tc.notErrs {
						assert.NotErrorIs(t, err, target, "amendOrReplaceSwapOrder should not report another outcome")
					}
					assert.Len(t, got, sent, "amendOrReplaceSwapOrder should look the order up again after a failed cancellation and place nothing")
					return
				}
				require.NoError(t, err, "amendOrReplaceSwapOrder must replace an order its lookup shows cancelled after a cancellation without an answer showing its outcome")
				require.Len(t, got, sent+1, "amendOrReplaceSwapOrder must fetch the order, cancel it, look it up again and then place its replacement")
				assert.Equal(t, http.MethodGet, got[sent-1].method, "amendOrReplaceSwapOrder should look the order up again after a failed cancellation")
				assert.Equal(t, tc.quantity, got[sent].params.Get("quantity"), "amendOrReplaceSwapOrder should place the order's total for an order the lookup shows cancelled without executing")
				assert.Equal(t, "22", resp.OrderID, "amendOrReplaceSwapOrder should return the replacement's order ID")
			})
		}
	})

	t.Run("values it cannot convert", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/order": {
				`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":21,"side":"ODD","positionSide":"LONG","type":"LIMIT","origQty":"2","price":"10","executedQty":"0","status":"ODD"}}}`,
				wrapperSwapOrderReply(""),
			},
			"POST /openApi/swap/v1/trade/amend":   {`{"code":0,"data":{"orderId":21,"symbol":"BTC-USDT","quantity":1}}`},
			"DELETE /openApi/swap/v2/trade/order": {wrapperSwapCancelledReply(21, "0")},
			"POST /openApi/swap/v2/trade/order":   {`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":22,"side":"ODD","positionSide":"LONG","type":"ODD","status":"ODD"}}}`},
		})
		resp, err := ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "21", Amount: 1}, 21)
		require.NoError(t, err, "amendOrReplaceSwapOrder must not error for an amendment BingX made")
		assert.Equal(t, order.UnknownSide, resp.Side, "amendOrReplaceSwapOrder should leave a side it cannot convert unset")
		assert.Equal(t, order.UnknownStatus, resp.Status, "amendOrReplaceSwapOrder should leave a status it cannot convert unset")
		resp, err = ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "21", Price: 11}, 21)
		require.NoError(t, err, "amendOrReplaceSwapOrder must not error for a replacement BingX placed")
		assert.Equal(t, "22", resp.OrderID, "amendOrReplaceSwapOrder should return the replacement's order ID")
		assert.Equal(t, order.New, resp.Status, "amendOrReplaceSwapOrder should report a replacement whose status it cannot convert as new, as a submission is")
		assert.Equal(t, order.UnknownType, resp.Type, "amendOrReplaceSwapOrder should leave a type it cannot convert unset")
		assert.Equal(t, order.UnknownSide, resp.Side, "amendOrReplaceSwapOrder should leave a side it cannot convert unset")
	})

	t.Run("executed at placement", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, placed string
			exp          order.Status
			remaining    float64
		}{
			{name: "filled replacement", placed: `,"status":"FILLED","executedQty":"2","avgPrice":"11"`, exp: order.New},
			{name: "replacement cancelled after executing", placed: `,"status":"CANCELLED","executedQty":"0.5","avgPrice":"11"`, exp: order.New, remaining: 1.5},
			{name: "replacement cancelled without executing", placed: `,"status":"CANCELLED","executedQty":"0"`, exp: order.Cancelled, remaining: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := wrapperTestServer(t, map[string][]string{
					"GET /openApi/swap/v2/trade/order":    {wrapperSwapOrderReply("")},
					"DELETE /openApi/swap/v2/trade/order": {wrapperSwapCancelledReply(21, "0")},
					"POST /openApi/swap/v2/trade/order":   {wrapperSwapPlacedReply("LIMIT", tc.placed)},
				})
				resp, err := ex.amendOrReplaceSwapOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: pair, AssetType: asset.USDTMarginedFutures, OrderID: "21", Price: 11}, 21)
				require.NoError(t, err, "amendOrReplaceSwapOrder must not error")
				assert.Equal(t, tc.exp, resp.Status, "amendOrReplaceSwapOrder should report a replacement finished after executing as new, for the order manager to settle it from a later query")
				assert.Equal(t, tc.remaining, resp.RemainingAmount, "amendOrReplaceSwapOrder should return the replacement's unfilled amount")
			})
		}
	})
}

func TestCancelOrder(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.CancelOrder(t.Context(), nil), order.ErrCancelOrderIsNil, "CancelOrder must reject a nil cancellation")
	require.ErrorIs(t, e.CancelOrder(t.Context(), &order.Cancel{AssetType: asset.Spot, OrderID: "1"}), order.ErrPairIsEmpty, "CancelOrder must require a pair")
	require.ErrorIs(t, e.CancelOrder(t.Context(), &order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, OrderID: "x"}), errInvalidOrderID, "CancelOrder must reject an invalid order ID")
	require.ErrorIs(t, e.CancelOrder(t.Context(), &order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot}), order.ErrOrderIDNotSet, "CancelOrder must require an order ID or client order ID")
	require.ErrorIs(t, e.CancelOrder(t.Context(), &order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.Futures, OrderID: "1"}), asset.ErrNotSupported, "CancelOrder must reject an unsupported asset")

	t.Run("recorded", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		if !mockTests || ex.HTTPRecording {
			t.Skip("the recorded cancellations are documented examples, which do not name live orders")
		}
		for _, c := range []*order.Cancel{
			{Pair: currency.NewPairWithDelimiter("NEMS", "USDT", currency.DashDelimiter), AssetType: asset.Spot, OrderID: "1735964079647111280"},
			{Pair: currency.NewPairWithDelimiter("RNDR", "USDT", currency.DashDelimiter), AssetType: asset.USDTMarginedFutures, OrderID: "1736011869418901234", ClientOrderID: "ignored"},
			{Pair: currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter), AssetType: asset.CoinMarginedFutures, OrderID: "1736011869418901234"},
		} {
			// The cases share the exchange, so they run in order
			t.Run(c.AssetType.String(), func(t *testing.T) {
				assert.NoErrorf(t, ex.CancelOrder(t.Context(), c), "CancelOrder should not error for %s", c.AssetType)
			})
		}
	})

	t.Run("client order ID", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"POST /openApi/spot/v1/trade/cancel":         {`{"code":0,"data":{"symbol":"BTC-USDT","orderId":1,"status":"CANCELED"}}`},
			"DELETE /openApi/swap/v2/trade/order":        {`{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":2,"status":"CANCELLED"}}}`},
			"DELETE /openApi/cswap/v1/trade/cancelOrder": {`{"code":100500,"msg":"busy"}`},
		})
		require.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, ClientOrderID: "c1"}), "CancelOrder must not error")
		require.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, ClientOrderID: "c2"}), "CancelOrder must not error")
		assert.ErrorIs(t, ex.CancelOrder(t.Context(), &order.Cancel{Pair: currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter), AssetType: asset.CoinMarginedFutures, OrderID: "3"}), errAPIResponse, "CancelOrder should return the request's error")
		got := requests()
		require.Len(t, got, 3, "CancelOrder must make a request for each cancellation")
		assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "clientOrderID": {"c1"}}, got[0].params, "CancelOrder should cancel a spot order by its client order ID")
		assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "clientOrderId": {"c2"}}, got[1].params, "CancelOrder should cancel a USDT-M order by its client order ID")
		assert.Equal(t, url.Values{"symbol": {"BTC-USD"}, "orderId": {"3"}}, got[2].params, "CancelOrder should cancel a coin-M order by its order ID")
	})

	t.Run("USDC-M", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			cancel order.Cancel
			exp    url.Values
		}{
			{"order ID", order.Cancel{Pair: testUSDCMarginedPair, AssetType: asset.USDCMarginedFutures, OrderID: "4"}, url.Values{"symbol": {"BTC-USDC"}, "orderId": {"4"}}},
			{"client order ID", order.Cancel{Pair: testUSDCMarginedPair, AssetType: asset.USDCMarginedFutures, ClientOrderID: "c4"}, url.Values{"symbol": {"BTC-USDC"}, "clientOrderId": {"c4"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{"DELETE /openApi/swap/v2/trade/order": {`{"code":0,"data":{"order":{"symbol":"BTC-USDC","orderId":4,"status":"CANCELLED"}}}`}})
				require.NoError(t, ex.CancelOrder(t.Context(), &tc.cancel), "CancelOrder must not error")
				got := requests()
				require.Len(t, got, 1, "CancelOrder must make one request")
				assert.Equal(t, tc.exp, got[0].params, "CancelOrder should cancel a USDC-M order through the USDT-M Perp Futures API")
			})
		}
	})
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelBatchOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelBatchOrders must reject an empty batch")
	spot := currency.NewPairWithDelimiter("GM", "USDT", currency.DashDelimiter)
	swapCancels := func(orderIDs []string, clientOrderIDs ...string) []order.Cancel {
		cancels := make([]order.Cancel, 0, len(orderIDs)+len(clientOrderIDs))
		for _, id := range orderIDs {
			cancels = append(cancels, order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, OrderID: id})
		}
		for _, id := range clientOrderIDs {
			cancels = append(cancels, order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, ClientOrderID: id})
		}
		return cancels
	}
	ids := func(prefix string, n int) []string {
		s := make([]string, n)
		for i := range s {
			s[i] = prefix + strconv.Itoa(i+1)
		}
		return s
	}
	usdcCancels := func(orderIDs []string) []order.Cancel {
		cancels := swapCancels(orderIDs)
		for i := range cancels {
			cancels[i].Pair, cancels[i].AssetType = currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter), asset.USDCMarginedFutures
		}
		return cancels
	}
	typedCancel := func(a asset.Item, orderType order.Type, orderID string) order.Cancel {
		return order.Cancel{Pair: spot, AssetType: a, Type: orderType, OrderID: orderID}
	}
	typedClientCancel := func(a asset.Item, orderType order.Type, clientOrderID string) order.Cancel {
		return order.Cancel{Pair: spot, AssetType: a, Type: orderType, ClientOrderID: clientOrderID}
	}
	typedCancels := func(newCancel func(asset.Item, order.Type, string) order.Cancel, a asset.Item, orderType order.Type, identifiers ...string) []order.Cancel {
		cancels := make([]order.Cancel, len(identifiers))
		for i, id := range identifiers {
			cancels[i] = newCancel(a, orderType, id)
		}
		return cancels
	}
	for _, tc := range []struct {
		name    string
		cancels []order.Cancel
		err     error
	}{
		{"unsupported asset", []order.Cancel{{Pair: spot, AssetType: asset.Futures, OrderID: "1"}}, asset.ErrNotSupported},
		{"coin-M orders", []order.Cancel{{Pair: currency.NewBTCUSD(), AssetType: asset.CoinMarginedFutures, OrderID: "1"}}, common.ErrFunctionNotSupported},
		{"mixed assets", []order.Cancel{{Pair: spot, AssetType: asset.Spot, OrderID: "1"}, {Pair: spot, AssetType: asset.USDTMarginedFutures, OrderID: "2"}}, errBatchCancelMixedAssets},
		{"mixed pairs", []order.Cancel{{Pair: spot, AssetType: asset.Spot, OrderID: "1"}, {Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, OrderID: "2"}}, errBatchCancelMixedPairs},
		{"mixed pairs sharing a client order ID", []order.Cancel{{Pair: spot, AssetType: asset.Spot, ClientOrderID: "c1"}, {Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, ClientOrderID: "c1"}}, errBatchCancelMixedPairs},
		{"mixed USDT-M pairs", append(swapCancels([]string{"1"}), order.Cancel{Pair: currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter), AssetType: asset.USDTMarginedFutures, OrderID: "2"}), errBatchCancelMixedPairs},
		{"empty pair", []order.Cancel{{AssetType: asset.Spot, OrderID: "1"}}, currency.ErrCurrencyPairEmpty},
		{"invalid order ID", []order.Cancel{{Pair: spot, AssetType: asset.Spot, OrderID: "x"}}, errInvalidOrderID},
		{"no order ID", []order.Cancel{{Pair: spot, AssetType: asset.Spot}}, order.ErrOrderIDNotSet},
		{"eleven USDT-M order IDs", swapCancels(ids("", 11)), errSwapTooManyItems},
		{"eleven USDC-M order IDs", usdcCancels(ids("", 11)), errSwapTooManyItems},
		{"eleven USDT-M client order IDs", swapCancels(nil, ids("c", 11)...), errSwapTooManyItems},
		{"ten USDT-M order IDs and eleven client order IDs", swapCancels(ids("", 10), ids("c", 11)...), errSwapTooManyItems},
		{"eleven USDT-M order IDs and ten client order IDs", swapCancels(ids("", 11), ids("c", 10)...), errSwapTooManyItems},
		{"TWAP order", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.TWAP, "1")}, common.ErrFunctionNotSupported},
		{"TWAP order by client order ID", []order.Cancel{typedClientCancel(asset.USDTMarginedFutures, order.TWAP, "c1")}, common.ErrFunctionNotSupported},
		{"TWAP order before a limit order", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.TWAP, "1"), typedCancel(asset.USDTMarginedFutures, order.Limit, "2")}, common.ErrFunctionNotSupported},
		{"TWAP order after a limit order", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.Limit, "1"), typedCancel(asset.USDTMarginedFutures, order.TWAP, "2")}, common.ErrFunctionNotSupported},
		{"TWAP order after an untyped order", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.UnknownType, "1"), typedCancel(asset.USDTMarginedFutures, order.TWAP, "2")}, common.ErrFunctionNotSupported},
		{"TWAP order after a limit order with another spelling of their pair", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.Limit, "1"), {Pair: currency.NewPair(currency.NewCode("gm"), currency.NewCode("usdt")), AssetType: asset.USDTMarginedFutures, Type: order.TWAP, OrderID: "2"}}, common.ErrFunctionNotSupported},
		{"TWAP order between a trailing stop and a limit order", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.TrailingStop, "1"), typedCancel(asset.USDTMarginedFutures, order.TWAP, "2"), typedCancel(asset.USDTMarginedFutures, order.Limit, "3")}, common.ErrFunctionNotSupported},
		{"TWAP order after nine orders", append(swapCancels(ids("", 9)), order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Type: order.TWAP, OrderID: "10"}), common.ErrFunctionNotSupported},
		{"TWAP order after ten orders", append(swapCancels(ids("", 10)), order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Type: order.TWAP, ClientOrderID: "c1"}), common.ErrFunctionNotSupported},
		{"TWAP order after eleven orders", append(swapCancels(ids("", 1), ids("c", 10)...), order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, Type: order.TWAP, OrderID: "2"}), common.ErrFunctionNotSupported},
		{"TWAP order sharing a limit order's ID", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.Limit, "1"), typedCancel(asset.USDTMarginedFutures, order.TWAP, "1")}, common.ErrFunctionNotSupported},
		{"TWAP order before an untyped order sharing its ID", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.TWAP, "1"), typedCancel(asset.USDTMarginedFutures, order.UnknownType, "1")}, common.ErrFunctionNotSupported},
		{"TWAP order beside a market order named by client order ID", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.TWAP, "1"), typedClientCancel(asset.USDTMarginedFutures, order.Market, "c1")}, common.ErrFunctionNotSupported},
		{"two TWAP orders", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.TWAP, "1"), typedCancel(asset.USDTMarginedFutures, order.TWAP, "2")}, common.ErrFunctionNotSupported},
		{"TWAP order with every other field set", []order.Cancel{{Exchange: "BingX", OrderID: "1", ClientOrderID: "c1", AccountID: "a1", ClientID: "u1", Type: order.TWAP, Side: order.Buy, AssetType: asset.USDTMarginedFutures, Pair: spot, MarginType: margin.Isolated, TimeInForce: order.GoodTillCancel}}, common.ErrFunctionNotSupported},
		{"spot TWAP order", []order.Cancel{typedCancel(asset.Spot, order.TWAP, "1")}, common.ErrFunctionNotSupported},
		{"spot TWAP order by client order ID", []order.Cancel{typedClientCancel(asset.Spot, order.TWAP, "c1")}, common.ErrFunctionNotSupported},
		{"OCO order", []order.Cancel{typedCancel(asset.Spot, order.OCO, "1")}, common.ErrFunctionNotSupported},
		{"OCO order by client order ID", []order.Cancel{typedClientCancel(asset.Spot, order.OCO, "123456")}, common.ErrFunctionNotSupported},
		{"OCO order by a 20-digit client order ID", []order.Cancel{typedClientCancel(asset.Spot, order.OCO, "18446744073709551616")}, common.ErrFunctionNotSupported},
		{"OCO order by a client order ID with a leading zero", []order.Cancel{typedClientCancel(asset.Spot, order.OCO, "0123456789")}, common.ErrFunctionNotSupported},
		{"OCO order by a client order ID of zeros", []order.Cancel{typedClientCancel(asset.Spot, order.OCO, "0000")}, common.ErrFunctionNotSupported},
		{"OCO order by client order ID after a limit order", []order.Cancel{typedCancel(asset.Spot, order.Limit, "1"), typedClientCancel(asset.Spot, order.OCO, "123456")}, common.ErrFunctionNotSupported},
		{"OCO order after a limit order named by client order ID", []order.Cancel{typedClientCancel(asset.Spot, order.Limit, "c1"), typedCancel(asset.Spot, order.OCO, "1")}, common.ErrFunctionNotSupported},
		{"OCO order before a limit order, both by client order ID", []order.Cancel{typedClientCancel(asset.Spot, order.OCO, "123456"), typedClientCancel(asset.Spot, order.Limit, "123457")}, common.ErrFunctionNotSupported},
		{"OCO order before a limit order", []order.Cancel{typedCancel(asset.Spot, order.OCO, "1"), typedCancel(asset.Spot, order.Limit, "2")}, common.ErrFunctionNotSupported},
		{"OCO order before a limit order sharing its ID", []order.Cancel{typedCancel(asset.Spot, order.OCO, "1"), typedCancel(asset.Spot, order.Limit, "1")}, common.ErrFunctionNotSupported},
		{"OCO order between two limit orders", []order.Cancel{typedCancel(asset.Spot, order.Limit, "1"), typedCancel(asset.Spot, order.OCO, "2"), typedCancel(asset.Spot, order.Limit, "3")}, common.ErrFunctionNotSupported},
		{"OCO order after an untyped order", []order.Cancel{typedCancel(asset.Spot, order.UnknownType, "1"), typedCancel(asset.Spot, order.OCO, "2")}, common.ErrFunctionNotSupported},
		{"both orders of an OCO list", []order.Cancel{typedCancel(asset.Spot, order.OCO, "1"), typedCancel(asset.Spot, order.OCO, "2")}, common.ErrFunctionNotSupported},
		{"OCO order after five orders of other types", []order.Cancel{typedCancel(asset.Spot, order.Limit, "1"), typedCancel(asset.Spot, order.Market, "2"), typedCancel(asset.Spot, order.Stop, "3"), typedCancel(asset.Spot, order.StopLimit, "4"), typedCancel(asset.Spot, order.StopMarket, "5"), typedCancel(asset.Spot, order.OCO, "6")}, common.ErrFunctionNotSupported},
		{"OCO order after ten limit orders", append(typedCancels(typedCancel, asset.Spot, order.Limit, ids("", 10)...), typedCancel(asset.Spot, order.OCO, "11")), common.ErrFunctionNotSupported},
		{"OCO order after ten limit orders, all by client order ID", append(typedCancels(typedClientCancel, asset.Spot, order.Limit, ids("c", 10)...), typedClientCancel(asset.Spot, order.OCO, "123456")), common.ErrFunctionNotSupported},
		{"OCO order after a hundred limit orders", append(typedCancels(typedCancel, asset.Spot, order.Limit, ids("", 100)...), typedCancel(asset.Spot, order.OCO, "101")), common.ErrFunctionNotSupported},
		{"OCO order sharing a limit order's client order ID", []order.Cancel{typedClientCancel(asset.Spot, order.Limit, "123456"), typedClientCancel(asset.Spot, order.OCO, "123456")}, common.ErrFunctionNotSupported},
		{"OCO and TWAP orders", []order.Cancel{typedCancel(asset.Spot, order.OCO, "1"), typedCancel(asset.Spot, order.TWAP, "2")}, common.ErrFunctionNotSupported},
		{"OCO order after a limit order with another spelling of their pair", []order.Cancel{typedCancel(asset.Spot, order.Limit, "1"), {Pair: currency.NewPair(currency.NewCode("gm"), currency.NewCode("usdt")), AssetType: asset.Spot, Type: order.OCO, OrderID: "2"}}, common.ErrFunctionNotSupported},
		{"OCO order before a limit order with another spelling of their pair", []order.Cancel{{Pair: currency.NewPair(currency.NewCode("gm"), currency.NewCode("usdt")), AssetType: asset.Spot, Type: order.OCO, OrderID: "1"}, typedCancel(asset.Spot, order.Limit, "2")}, common.ErrFunctionNotSupported},
		{"OCO order with every other field set", []order.Cancel{{Exchange: "BingX", OrderID: "1", ClientOrderID: "123456", AccountID: "a1", ClientID: "u1", Type: order.OCO, Side: order.Buy, AssetType: asset.Spot, Pair: spot, MarginType: margin.NoMargin, TimeInForce: order.GoodTillCancel}}, common.ErrFunctionNotSupported},
		{"USDT-M OCO order", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.OCO, "1")}, common.ErrFunctionNotSupported},
		{"USDT-M OCO order by client order ID", []order.Cancel{typedClientCancel(asset.USDTMarginedFutures, order.OCO, "123456")}, common.ErrFunctionNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, requests := wrapperTestServer(t, nil)
			resp, err := ex.CancelBatchOrders(t.Context(), tc.cancels)
			require.ErrorIsf(t, err, tc.err, "CancelBatchOrders must refuse a batch: %s", tc.name)
			assert.Nil(t, resp, "CancelBatchOrders should return no response for a refused batch")
			assert.Empty(t, requests(), "CancelBatchOrders should send nothing for a refused batch")
		})
	}

	t.Run("recorded", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		if !mockTests || ex.HTTPRecording {
			t.Skip("the recorded cancellations are documented examples, which do not name live orders")
		}
		missing := errBatchCancelResultMissing.Error()
		for _, tc := range []struct {
			cancels []order.Cancel
			exp     map[string]string
		}{
			{
				[]order.Cancel{{Pair: spot, AssetType: asset.Spot, OrderID: "1735964997957275648"}, {Pair: spot, AssetType: asset.Spot, OrderID: "1735965127519326208"}},
				// The documented reply names other orders than its request
				map[string]string{
					"1735964997957275600": "CANCELED",
					"1735965127519326200": "CANCELED",
					"1874730962584076288": "the  orderId:1874730962584076288 order status :CANCELED,can not delete, please verify and retry later",
					"1735964997957275648": missing,
					"1735965127519326208": missing,
				},
			},
			{
				[]order.Cancel{{Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, OrderID: "1735924831603391122"}, {Pair: currency.NewBTCUSDT(), AssetType: asset.USDTMarginedFutures, OrderID: "1735924833239172233"}},
				map[string]string{
					"1735924831603391200": "CANCELLED",
					"1735924833239172400": "CANCELLED",
					"1735924831603391122": missing,
					"1735924833239172233": missing,
				},
			},
		} {
			// The cases share the exchange, so they run in order
			t.Run(tc.cancels[0].AssetType.String(), func(t *testing.T) {
				resp, err := ex.CancelBatchOrders(t.Context(), tc.cancels)
				require.NoErrorf(t, err, "CancelBatchOrders must not error for %s", tc.cancels[0].AssetType)
				assert.Equalf(t, tc.exp, resp.Status, "CancelBatchOrders should report each %s order's outcome", tc.cancels[0].AssetType)
			})
		}
	})

	t.Run("one request", func(t *testing.T) {
		t.Parallel()
		success := func(ids ...int) string {
			orders := make([]string, len(ids))
			for i, id := range ids {
				orders[i] = `{"orderId":` + strconv.Itoa(id) + `,"status":"CANCELLED"}`
			}
			return `{"code":0,"data":{"success":[` + strings.Join(orders, ",") + `],"failed":null}}`
		}
		ex, requests := wrapperTestServer(t, map[string][]string{
			"DELETE /openApi/swap/v2/trade/batchOrders": {
				// BingX reports client order IDs in lower case
				strings.Replace(success(1, 2, 3, 4, 5, 6, 7, 8, 9, 10), `],"failed":null`, `,{"orderId":13,"clientOrderId":"abc","status":"CANCELLED"}],"failed":[{"orderId":0,"clientOrderId":"def","errorCode":80012,"errorMessage":"cancel order failed"}]`, 1),
				`{"code":100500,"msg":"busy"}`,
			},
			"POST /openApi/spot/v1/trade/cancelOrders": {`{"code":0,"data":{"fails":[],"orders":[{"orderId":1,"status":"CANCELED"},{"orderId":101,"status":"CANCELED"}]}}`},
		})
		clientOrderIDs := append([]string{"ABC", "DEF"}, ids("c", 10)[2:]...)
		resp, err := ex.CancelBatchOrders(t.Context(), swapCancels(ids("", 10), clientOrderIDs...))
		require.NoError(t, err, "CancelBatchOrders must not error")
		got := requests()
		require.Len(t, got, 1, "CancelBatchOrders must send ten order IDs and ten client order IDs in one request")
		assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "orderIdList": {"[1,2,3,4,5,6,7,8,9,10]"}, "clientOrderIdList": {`["ABC","DEF","c3","c4","c5","c6","c7","c8","c9","c10"]`}}, got[0].params, "CancelBatchOrders should send every order of the batch")
		require.Len(t, resp.Status, 20, "CancelBatchOrders must report every order")
		assert.Equal(t, "CANCELLED", resp.Status["10"], "CancelBatchOrders should report a cancelled order's status")
		assert.Equal(t, "CANCELLED", resp.Status["ABC"], "CancelBatchOrders should match a client order ID BingX lowered to the ID requested")
		assert.Equal(t, (&APIError{Code: 80012, Message: "cancel order failed"}).Error(), resp.Status["DEF"], "CancelBatchOrders should report why an order was not cancelled")
		assert.Equal(t, errBatchCancelResultMissing.Error(), resp.Status["c10"], "CancelBatchOrders should report an order the reply left out")

		resp, err = ex.CancelBatchOrders(t.Context(), []order.Cancel{{Pair: currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter), AssetType: asset.USDTMarginedFutures, OrderID: "12"}})
		require.ErrorIs(t, err, errAPIResponse, "CancelBatchOrders must return a failed request's error")
		assert.ErrorContains(t, err, "[12]", "CancelBatchOrders should name the orders a failed request covered")
		assert.Equal(t, url.Values{"symbol": {"ETH-USDT"}, "orderIdList": {"[12]"}}, requests()[1].params, "CancelBatchOrders should cancel a single order in its own request")
		assert.Contains(t, resp.Status["12"], "code 100500", "CancelBatchOrders should report a failed request against each of its orders")

		// BingX documents no maximum for spot batches, and one pair written in other forms is still one symbol
		spotCancels := make([]order.Cancel, 101)
		for i := range spotCancels {
			spotCancels[i] = order.Cancel{Pair: spot, AssetType: asset.Spot, OrderID: strconv.Itoa(i + 1)}
		}
		spotCancels[1].Pair = currency.NewPair(currency.NewCode("gm"), currency.NewCode("usdt"))
		resp, err = ex.CancelBatchOrders(t.Context(), spotCancels)
		require.NoError(t, err, "CancelBatchOrders must not error for a spot batch")
		got = requests()
		require.Len(t, got, 3, "CancelBatchOrders must send a spot batch in one request")
		assert.Equal(t, url.Values{"symbol": {"GM-USDT"}, "process": {"1"}, "orderIds": {strings.Join(ids("", 101), ",")}}, got[2].params, "CancelBatchOrders should send every spot order of the batch")
		require.Len(t, resp.Status, 101, "CancelBatchOrders must report every spot order")
		assert.Equal(t, "CANCELED", resp.Status["101"], "CancelBatchOrders should report the last spot order's outcome")
	})

	t.Run(asset.USDCMarginedFutures.String(), func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"DELETE /openApi/swap/v2/trade/batchOrders": {`{"code":0,"data":{"success":[{"orderId":1,"status":"CANCELLED"},{"orderId":2,"status":"CANCELLED"}],"failed":null}}`},
		})
		resp, err := ex.CancelBatchOrders(t.Context(), usdcCancels(ids("", 2)))
		require.NoError(t, err, "CancelBatchOrders must not error")
		assert.Equal(t, map[string]string{"1": "CANCELLED", "2": "CANCELLED"}, resp.Status, "CancelBatchOrders should report each USDC-M order's outcome")
		got := requests()
		require.Len(t, got, 1, "CancelBatchOrders must cancel the USDC-M orders in one request")
		assert.Equal(t, url.Values{"symbol": {"BTC-USDC"}, "orderIdList": {"[1,2]"}}, got[0].params, "CancelBatchOrders should cancel USDC-M orders through the USDT-M Perp Futures API")
	})

	t.Run("order types", func(t *testing.T) {
		t.Parallel()
		// The types SubmitOrder takes on each asset, and none, as the RPC and a narrowed CancelAllOrders send. For USDT-M
		// order placement, BingX accepts a client order ID only for limit and market orders
		for _, tc := range []struct {
			assetType          asset.Item
			types              []order.Type
			clientOrderIDTypes []order.Type
			route              string
			replyFormat        string
			clientOrderIDField string
			sent               url.Values
			status             string
		}{
			{
				asset.Spot,
				[]order.Type{order.Limit, order.Market, order.Stop, order.StopLimit, order.StopMarket, order.UnknownType},
				[]order.Type{order.Limit, order.Market, order.Stop, order.StopLimit, order.StopMarket, order.UnknownType},
				"POST /openApi/spot/v1/trade/cancelOrders",
				`{"code":0,"data":{"fails":[],"orders":[%s]}}`,
				"clientOrderID",
				url.Values{"symbol": {"GM-USDT"}, "process": {"1"}, "orderIds": {"1,2,3,4,5,6,100"}, "clientOrderIDs": {"1001,1002,1003,1004,1005,1006"}},
				"CANCELED",
			},
			{
				asset.USDTMarginedFutures,
				[]order.Type{order.Limit, order.Market, order.Stop, order.StopLimit, order.StopMarket, order.TakeProfit, order.TakeProfitMarket, order.TrailingStop, order.UnknownType},
				[]order.Type{order.Limit, order.Market, order.UnknownType},
				"DELETE /openApi/swap/v2/trade/batchOrders",
				`{"code":0,"data":{"success":[%s],"failed":null}}`,
				"clientOrderId",
				url.Values{"symbol": {"GM-USDT"}, "orderIdList": {"[1,2,3,4,5,6,7,8,9,100]"}, "clientOrderIdList": {`["1001","1002","1003"]`}},
				"CANCELLED",
			},
		} {
			t.Run(tc.assetType.String(), func(t *testing.T) {
				t.Parallel()
				n := len(tc.types) + len(tc.clientOrderIDTypes) + 1
				cancels := make([]order.Cancel, 0, n)
				orders := make([]string, 0, n)
				exp := make(map[string]string, n)
				for i, orderType := range tc.types {
					orderID := strconv.Itoa(i + 1)
					cancels = append(cancels, typedCancel(tc.assetType, orderType, orderID))
					orders = append(orders, `{"orderId":`+orderID+`,"status":"`+tc.status+`"}`)
					exp[orderID] = tc.status
				}
				for i, orderType := range tc.clientOrderIDTypes {
					// All digits, as an OCO leg's client order ID must be and an ordinary order's may be
					clientOrderID := strconv.Itoa(i + 1001)
					cancels = append(cancels, typedClientCancel(tc.assetType, orderType, clientOrderID))
					orders = append(orders, `{"orderId":`+strconv.Itoa(i+101)+`,"`+tc.clientOrderIDField+`":"`+clientOrderID+`","status":"`+tc.status+`"}`)
					exp[clientOrderID] = tc.status
				}
				// An order named by both IDs is sent by its order ID
				cancels = append(cancels, order.Cancel{Exchange: "BingX", OrderID: "100", ClientOrderID: "c100", AccountID: "a1", ClientID: "u1", Type: order.StopLimit, Side: order.Buy, AssetType: tc.assetType, Pair: spot, MarginType: margin.Isolated, TimeInForce: order.GoodTillCancel})
				orders = append(orders, `{"orderId":100,"status":"`+tc.status+`"}`)
				exp["100"] = tc.status
				ex, requests := wrapperTestServer(t, map[string][]string{tc.route: {fmt.Sprintf(tc.replyFormat, strings.Join(orders, ","))}})
				resp, err := ex.CancelBatchOrders(t.Context(), cancels)
				require.NoErrorf(t, err, "CancelBatchOrders must cancel %s orders of every type SubmitOrder takes", tc.assetType)
				require.NotNilf(t, resp, "CancelBatchOrders must return a response for %s orders", tc.assetType)
				got := requests()
				require.Lenf(t, got, 1, "CancelBatchOrders must send %s orders of every type in one request", tc.assetType)
				assert.Equalf(t, tc.sent, got[0].params, "CancelBatchOrders should send every %s order whatever its type", tc.assetType)
				assert.Equalf(t, exp, resp.Status, "CancelBatchOrders should report each %s order's outcome", tc.assetType)
			})
		}
	})

	t.Run("typed orders sent", func(t *testing.T) {
		t.Parallel()
		// The wrapper reports BingX's LIQUIDATION orders as order.Liquidation, and BingX returns take profit orders'
		// client order IDs
		for _, tc := range []struct {
			name    string
			cancels []order.Cancel
			sent    url.Values
		}{
			{"liquidation order before a limit order", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.Liquidation, "1"), typedCancel(asset.USDTMarginedFutures, order.Limit, "2")}, url.Values{"symbol": {"GM-USDT"}, "orderIdList": {"[1,2]"}}},
			{"take profit order by client order ID after a limit order", []order.Cancel{typedCancel(asset.USDTMarginedFutures, order.Limit, "1"), typedClientCancel(asset.USDTMarginedFutures, order.TakeProfit, "tp2")}, url.Values{"symbol": {"GM-USDT"}, "orderIdList": {"[1]"}, "clientOrderIdList": {`["tp2"]`}}},
			{"spot limit and stop limit orders", []order.Cancel{typedCancel(asset.Spot, order.Limit, "1"), typedCancel(asset.Spot, order.StopLimit, "2")}, url.Values{"symbol": {"GM-USDT"}, "process": {"1"}, "orderIds": {"1,2"}}},
			{"spot stop limit order by a client order ID of letters", []order.Cancel{typedClientCancel(asset.Spot, order.StopLimit, "maker")}, url.Values{"symbol": {"GM-USDT"}, "process": {"1"}, "clientOrderIDs": {"maker"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{
					"POST /openApi/spot/v1/trade/cancelOrders":  {`{"code":0,"data":{"fails":[],"orders":[]}}`},
					"DELETE /openApi/swap/v2/trade/batchOrders": {`{"code":0,"data":{"success":[],"failed":null}}`},
				})
				_, err := ex.CancelBatchOrders(t.Context(), tc.cancels)
				require.NoErrorf(t, err, "CancelBatchOrders must send a batch: %s", tc.name)
				got := requests()
				require.Len(t, got, 1, "CancelBatchOrders must send the batch in one request")
				assert.Equal(t, tc.sent, got[0].params, "CancelBatchOrders should send every order of the batch")
			})
		}
	})
}

func TestRecordBatchRequestError(t *testing.T) {
	t.Parallel()
	resp := &order.CancelBatchResponse{Status: map[string]string{}}
	err := recordBatchRequestError(resp, []string{"1", "c2"}, errAPIResponse)
	assert.ErrorIs(t, err, errAPIResponse, "recordBatchRequestError should return the request's error")
	assert.ErrorContains(t, err, "[1 c2]", "recordBatchRequestError should name the orders")
	assert.Equal(t, map[string]string{"1": errAPIResponse.Error(), "c2": errAPIResponse.Error()}, resp.Status, "recordBatchRequestError should record the error against each order")
}

func TestRecordMissingBatchResults(t *testing.T) {
	t.Parallel()
	resp := &order.CancelBatchResponse{Status: map[string]string{"1": "CANCELLED"}}
	recordMissingBatchResults(resp, []string{"1", "2"})
	assert.Equal(t, map[string]string{"1": "CANCELLED", "2": errBatchCancelResultMissing.Error()}, resp.Status, "recordMissingBatchResults should record the orders a reply left out")
}

func TestBatchKeys(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"1", "2", "a"}, batchKeys([]uint64{1, 2}, []string{"a"}), "batchKeys should list the order IDs then the client order IDs")
	assert.Empty(t, batchKeys(nil, nil), "batchKeys should list nothing for an empty batch")
}

func TestCancelSpotBatch(t *testing.T) {
	t.Parallel()
	ex, requests := wrapperTestServer(t, map[string][]string{
		"POST /openApi/spot/v1/trade/cancelOrders": {
			`{"code":0,"data":{"fails":[{"orderId":"2","error":"order status :CANCELED"},{"orderId":0,"error":"unknown order"}],"orders":[{"orderId":1,"status":"CANCELED"},{"orderId":3,"status":"CANCELED","clientOrderID":"c3"}]}}`,
			`{"code":100500,"msg":"busy"}`,
		},
	})
	group := &batchCancelGroup{pair: currency.NewBTCUSDT(), orderIDs: []uint64{1, 2}, clientOrderIDs: []string{"c3", "c4"}}
	resp := &order.CancelBatchResponse{Status: map[string]string{}}
	require.NoError(t, ex.cancelSpotBatch(t.Context(), group, resp), "cancelSpotBatch must not error")
	assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "process": {"1"}, "orderIds": {"1,2"}, "clientOrderIDs": {"c3,c4"}}, requests()[0].params, "cancelSpotBatch should cancel what can be cancelled and report the rest")
	assert.Equal(t, map[string]string{
		"1":  "CANCELED",
		"2":  "order status :CANCELED",
		"c3": "CANCELED",
		"c4": errBatchCancelResultMissing.Error(),
	}, resp.Status, "cancelSpotBatch should report each order's outcome by the ID it was requested with")
	resp = &order.CancelBatchResponse{Status: map[string]string{}}
	assert.ErrorIs(t, ex.cancelSpotBatch(t.Context(), group, resp), errAPIResponse, "cancelSpotBatch should return the request's error")
	assert.Len(t, resp.Status, 4, "cancelSpotBatch should report the request's error against each order")
}

func TestCancelSwapBatch(t *testing.T) {
	t.Parallel()
	ex, _ := wrapperTestServer(t, map[string][]string{
		"DELETE /openApi/swap/v2/trade/batchOrders": {
			`{"code":0,"data":{"success":[{"orderId":1,"status":"CANCELLED"},{"orderId":5,"clientOrderId":"mixedcase","status":"CANCELLED"}],"failed":[{"orderId":2,"errorCode":80012,"errorMessage":"cancel order failed"}]}}`,
			`{"code":100500,"msg":"busy"}`,
		},
	})
	resp := &order.CancelBatchResponse{Status: map[string]string{}}
	require.NoError(t, ex.cancelSwapBatch(t.Context(), currency.NewBTCUSDT(), []uint64{1, 2, 3}, []string{"MixedCase"}, resp), "cancelSwapBatch must not error")
	assert.Equal(t, map[string]string{
		"1":         "CANCELLED",
		"2":         (&APIError{Code: 80012, Message: "cancel order failed"}).Error(),
		"3":         errBatchCancelResultMissing.Error(),
		"MixedCase": "CANCELLED",
	}, resp.Status, "cancelSwapBatch should report each order's outcome by the ID it was requested with")
	resp = &order.CancelBatchResponse{Status: map[string]string{}}
	assert.ErrorIs(t, ex.cancelSwapBatch(t.Context(), currency.NewBTCUSDT(), []uint64{1}, nil, resp), errAPIResponse, "cancelSwapBatch should return the request's error")
	assert.Contains(t, resp.Status["1"], "code 100500", "cancelSwapBatch should report the request's error against each order")
}

func TestCancelMatchedOrders(t *testing.T) {
	t.Parallel()
	btc, eth := currency.NewBTCUSDT(), currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)
	btcUSD, ethUSD := currency.NewBTCUSD(), currency.NewPairWithDelimiter("ETH", "USD", currency.DashDelimiter)
	btcUSDC := currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter)
	// pairs lays out the orders matched, numbered from 1: the given pair at each position in at, and other at the rest
	pairs := func(n int, other, p currency.Pair, at ...int) []currency.Pair {
		s := make([]currency.Pair, n)
		for i := range s {
			s[i] = other
			if slices.Contains(at, i+1) {
				s[i] = p
			}
		}
		return s
	}
	span := func(from, to int) string {
		s := make([]string, 0, to-from+1)
		for i := from; i <= to; i++ {
			s = append(s, strconv.Itoa(i))
		}
		return strings.Join(s, ",")
	}
	for _, tc := range []struct {
		name  string
		a     asset.Item
		pairs []currency.Pair
		// failures holds the code BingX refuses each failing request with, by the request's number
		failures map[int]int64
		exp      []string
	}{
		{name: "nothing matched", a: asset.USDTMarginedFutures},
		{name: "one USDT-M order", a: asset.USDTMarginedFutures, pairs: pairs(1, btc, btc), exp: []string{"BTC-USDT 1"}},
		{name: "ten USDT-M orders", a: asset.USDTMarginedFutures, pairs: pairs(10, btc, btc), exp: []string{"BTC-USDT " + span(1, 10)}},
		{name: "eleven USDT-M orders", a: asset.USDTMarginedFutures, pairs: pairs(11, btc, btc), exp: []string{"BTC-USDT " + span(1, 10), "BTC-USDT 11"}},
		{name: "eleven USDC-M orders", a: asset.USDCMarginedFutures, pairs: pairs(11, btcUSDC, btcUSDC), exp: []string{"BTC-USDC " + span(1, 10), "BTC-USDC 11"}},
		{
			name:  "USDT-M orders of two pairs",
			a:     asset.USDTMarginedFutures,
			pairs: pairs(23, btc, eth, 1, 23),
			exp:   []string{"ETH-USDT 1,23", "BTC-USDT " + span(2, 11), "BTC-USDT " + span(12, 21), "BTC-USDT 22"},
		},
		{name: "spot orders of two pairs", a: asset.Spot, pairs: pairs(103, btc, eth, 1, 103), exp: []string{"ETH-USDT 1,103", "BTC-USDT " + span(2, 102)}},
		{name: "coin-M orders", a: asset.CoinMarginedFutures, pairs: pairs(3, btcUSD, ethUSD, 2), exp: []string{"BTC-USD 1", "ETH-USD 2", "BTC-USD 3"}},
		{
			name:     "failed USDT-M requests",
			a:        asset.USDTMarginedFutures,
			pairs:    pairs(21, btc, btc),
			failures: map[int]int64{1: 109425, 2: 109421},
			exp:      []string{"BTC-USDT " + span(1, 10), "BTC-USDT " + span(11, 20), "BTC-USDT 21"},
		},
		{name: "failed spot requests", a: asset.Spot, pairs: pairs(3, btc, eth, 2), failures: map[int]int64{1: 109425, 2: 109421}, exp: []string{"BTC-USDT 1,3", "ETH-USDT 2"}},
		{
			name:     "failed coin-M cancellations",
			a:        asset.CoinMarginedFutures,
			pairs:    pairs(3, btcUSD, btcUSD),
			failures: map[int]int64{1: 109421, 3: 109425},
			exp:      []string{"BTC-USD 1", "BTC-USD 2", "BTC-USD 3"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sent []string
			refused := make(map[string]int64)
			ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
				params := swapTradeBusinessParams(r)
				var ids []string
				switch r.Method + " " + r.URL.Path {
				case "POST /openApi/spot/v1/trade/cancelOrders":
					ids = strings.Split(params.Get("orderIds"), ",")
				case "DELETE /openApi/swap/v2/trade/batchOrders":
					ids = strings.Split(strings.Trim(params.Get("orderIdList"), "[]"), ",")
				case "DELETE /openApi/cswap/v1/trade/cancelOrder":
					ids = []string{params.Get("orderId")}
				default:
					assert.Failf(t, "unexpected request", "%s %s should not be requested", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				mu.Lock()
				sent = append(sent, params.Get("symbol")+" "+strings.Join(ids, ","))
				code, failing := tc.failures[len(sent)]
				if failing {
					for _, id := range ids {
						refused[id] = code
					}
				}
				mu.Unlock()
				if failing {
					_, _ = io.WriteString(w, `{"code":`+strconv.FormatInt(code, 10)+`,"msg":"refused"}`)
					return
				}
				replies := make([]string, len(ids))
				for i, id := range ids {
					replies[i] = `{"orderId":` + id + `,"status":"CANCELLED"}`
				}
				switch tc.a {
				case asset.Spot:
					_, _ = io.WriteString(w, `{"code":0,"data":{"fails":[],"orders":[`+strings.Join(replies, ",")+`]}}`)
				case asset.USDTMarginedFutures, asset.USDCMarginedFutures:
					_, _ = io.WriteString(w, `{"code":0,"data":{"success":[`+strings.Join(replies, ",")+`],"failed":null}}`)
				default:
					_, _ = io.WriteString(w, `{"code":0,"data":{"order":`+replies[0]+`}}`)
				}
			})
			matched := make([]order.Cancel, len(tc.pairs))
			for i, p := range tc.pairs {
				matched[i] = order.Cancel{Exchange: ex.Name, OrderID: strconv.Itoa(i + 1), Pair: p, AssetType: tc.a}
			}
			status := make(map[string]string)
			err := ex.cancelMatchedOrders(t.Context(), tc.a, matched, status)
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, tc.exp, sent, "cancelMatchedOrders should send each pair's orders in the batches the product takes")
			if len(tc.failures) == 0 {
				require.NoError(t, err, "cancelMatchedOrders must not error")
			} else {
				require.ErrorIs(t, err, currency.ErrPairNotFound, "cancelMatchedOrders must return each failed request's error")
				require.ErrorIs(t, err, order.ErrOrderNotFound, "cancelMatchedOrders must return each failed request's error")
			}
			// A failed request's orders carry its error, which names the code BingX refused that request with
			outcomes := make(map[string]string, len(status))
			for id, s := range status {
				outcomes[id] = s
				if m := regexp.MustCompile(`code \d+`).FindString(s); m != "" {
					outcomes[id] = m
				}
			}
			exp := make(map[string]string, len(matched))
			for _, c := range matched {
				exp[c.OrderID] = "CANCELLED"
				if code, ok := refused[c.OrderID]; ok {
					exp[c.OrderID] = "code " + strconv.FormatInt(code, 10)
				}
			}
			assert.Equal(t, exp, outcomes, "cancelMatchedOrders should report every order's outcome")
		})
	}
}

func TestOrdersByPair(t *testing.T) {
	t.Parallel()
	assert.Empty(t, ordersByPair(nil), "ordersByPair should group nothing without orders")
	eth := currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)
	// One pair written in another form is still one symbol
	btcLower := currency.NewPair(currency.NewCode("btc"), currency.NewCode("usdt"))
	cancels := []order.Cancel{{OrderID: "1", Pair: eth}, {OrderID: "2", Pair: currency.NewBTCUSDT()}, {OrderID: "3", Pair: eth}, {OrderID: "4", Pair: btcLower}}
	assert.Equal(t, [][]order.Cancel{{cancels[0], cancels[2]}, {cancels[1], cancels[3]}}, ordersByPair(cancels), "ordersByPair should group each pair's orders, in the order each pair first appears")
}

func TestCancelCoinMarginedOpenOrder(t *testing.T) {
	t.Parallel()
	ex, requests := wrapperTestServer(t, map[string][]string{
		"DELETE /openApi/cswap/v1/trade/cancelOrder": {`{"code":0,"data":{"order":{"orderId":1,"status":"CANCELLED"}}}`, `{"code":100500,"msg":"busy"}`},
	})
	status := make(map[string]string)
	require.NoError(t, ex.cancelCoinMarginedOpenOrder(t.Context(), &order.Cancel{OrderID: "1", Pair: currency.NewBTCUSD()}, status), "cancelCoinMarginedOpenOrder must not error")
	assert.Equal(t, url.Values{"symbol": {"BTC-USD"}, "orderId": {"1"}}, requests()[0].params, "cancelCoinMarginedOpenOrder should cancel the order by its order ID")
	err := ex.cancelCoinMarginedOpenOrder(t.Context(), &order.Cancel{OrderID: "2", Pair: currency.NewBTCUSD()}, status)
	assert.ErrorIs(t, err, errAPIResponse, "cancelCoinMarginedOpenOrder should return the cancellation's error")
	assert.ErrorContains(t, err, "order 2", "cancelCoinMarginedOpenOrder should name the order")
	err = ex.cancelCoinMarginedOpenOrder(t.Context(), &order.Cancel{OrderID: "x", Pair: currency.NewBTCUSD()}, status)
	assert.ErrorIs(t, err, errInvalidOrderID, "cancelCoinMarginedOpenOrder should refuse an invalid order ID")
	assert.Len(t, requests(), 2, "cancelCoinMarginedOpenOrder should send nothing for an invalid order ID")
	require.Len(t, status, 3, "cancelCoinMarginedOpenOrder must record every order's outcome")
	assert.Equal(t, "CANCELLED", status["1"], "cancelCoinMarginedOpenOrder should record the cancelled status")
	assert.Contains(t, status["2"], "code 100500", "cancelCoinMarginedOpenOrder should record why the order was not cancelled")
	assert.Contains(t, status["x"], errInvalidOrderID.Error(), "cancelCoinMarginedOpenOrder should record an invalid order ID")
}

func TestCancelAllOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelAllOrders must reject a nil cancellation")

	t.Run("unsupported asset without credentials", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			cancel order.Cancel
		}{
			{"every order", order.Cancel{AssetType: asset.Futures}},
			{"a side", order.Cancel{AssetType: asset.Futures, Side: order.Buy}},
			{"a type", order.Cancel{AssetType: asset.Futures, Type: order.Limit}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := new(Exchange).CancelAllOrders(t.Context(), &tc.cancel)
				assert.ErrorIs(t, err, asset.ErrNotSupported, "CancelAllOrders should reject an unsupported asset before checking credentials")
			})
		}
	})

	t.Run("time in force and margin type", func(t *testing.T) {
		t.Parallel()
		pairs := map[asset.Item]currency.Pair{asset.Spot: currency.NewBTCUSDT(), asset.USDTMarginedFutures: currency.NewBTCUSDT(), asset.USDCMarginedFutures: testUSDCMarginedPair, asset.CoinMarginedFutures: currency.NewBTCUSD()}
		for a, pair := range pairs {
			for _, tc := range []struct {
				name   string
				cancel order.Cancel
			}{
				{"time in force", order.Cancel{TimeInForce: order.PostOnly}},
				{"time in force of a side", order.Cancel{Side: order.Buy, TimeInForce: order.GoodTillCancel}},
				{"immediate or cancel", order.Cancel{TimeInForce: order.ImmediateOrCancel}},
				{"fill or kill", order.Cancel{TimeInForce: order.FillOrKill}},
				{"time in force and no margin", order.Cancel{TimeInForce: order.PostOnly, MarginType: margin.NoMargin}},
				{"margin type", order.Cancel{MarginType: margin.Isolated}},
				{"margin type of a side", order.Cancel{Side: order.Buy, MarginType: margin.Isolated}},
				{"margin type of a type", order.Cancel{Type: order.Limit, MarginType: margin.Multi}},
				{"time in force beside other settings", order.Cancel{Exchange: "BingX", OrderID: "1", ClientOrderID: "c1", AccountID: "a1", ClientID: "client", Type: order.Limit, Side: order.Buy, TimeInForce: order.PostOnly}},
				{"margin type beside other settings", order.Cancel{Exchange: "BingX", OrderID: "1", ClientOrderID: "c1", AccountID: "a1", ClientID: "client", Type: order.Limit, Side: order.Buy, MarginType: margin.Isolated}},
				{"no margin", order.Cancel{MarginType: margin.NoMargin}},
			} {
				for _, everyPair := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s %s, every pair %t", a, tc.name, everyPair), func(t *testing.T) {
						t.Parallel()
						routes := make(map[string][]string)
						accepted := a == asset.Spot && tc.cancel == order.Cancel{MarginType: margin.NoMargin}
						if accepted {
							routes["POST /openApi/spot/v1/trade/cancelOpenOrders"] = []string{`{"code":0,"data":{"orders":[{"symbol":"BTC-USDT","orderId":1,"status":"CANCELED"}]}}`}
						}
						ex, requests := wrapperTestServer(t, routes)
						cancel := tc.cancel
						cancel.AssetType = a
						if !everyPair {
							cancel.Pair = pair
						}
						resp, err := ex.CancelAllOrders(t.Context(), &cancel)
						if accepted {
							require.NoError(t, err, "CancelAllOrders must take the margin type every spot order has")
							assert.Equal(t, map[string]string{"1": "CANCELED"}, resp.Status, "CancelAllOrders should report the cancelled order")
							return
						}
						assert.ErrorIs(t, err, errCancelAllNarrowing, "CancelAllOrders should refuse what it cannot narrow a cancellation by")
						assert.Empty(t, requests(), "CancelAllOrders should send nothing for a cancellation it refuses")
					})
				}
			}
		}
	})

	t.Run("recorded", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests, canManipulateRealOrders)
		if !mockTests || ex.HTTPRecording {
			t.Skip("the recorded cancellations are documented examples, which do not name live orders")
		}
		for _, tc := range []struct {
			c   *order.Cancel
			exp map[string]string
		}{
			{&order.Cancel{Pair: currency.NewPairWithDelimiter("GM", "USDT", currency.DashDelimiter), AssetType: asset.Spot}, map[string]string{"1735964997957275600": "CANCELED", "1735965127519326200": "CANCELED"}},
			{&order.Cancel{Pair: currency.NewPairWithDelimiter("ATOM", "USDT", currency.DashDelimiter), AssetType: asset.USDTMarginedFutures}, map[string]string{
				"1736013373487123500": "CANCELLED",
				"111111":              (&APIError{Code: 80012, Message: "cancel order failed"}).Error(),
				"222222":              (&APIError{Code: 80012, Message: "cancel order failed"}).Error(),
			}},
			// The documented reply lists its one order as both cancelled and failed
			{&order.Cancel{Pair: currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter), AssetType: asset.CoinMarginedFutures}, map[string]string{"1801610628516806656": (&APIError{Code: 123}).Error()}},
		} {
			// The cases share the exchange, so they run in order
			t.Run(tc.c.AssetType.String(), func(t *testing.T) {
				resp, err := ex.CancelAllOrders(t.Context(), tc.c)
				require.NoErrorf(t, err, "CancelAllOrders must not error for %s", tc.c.AssetType)
				assert.Equalf(t, tc.exp, resp.Status, "CancelAllOrders should report each %s order's outcome", tc.c.AssetType)
			})
		}
	})

	t.Run("side and type", func(t *testing.T) {
		t.Parallel()
		for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures} {
			for _, tc := range []struct {
				name       string
				side       order.Side
				orderType  order.Type
				everyPair  bool
				listFails  bool
				cancelFail string
				exp        []string
			}{
				{name: "buy limit", side: order.Buy, orderType: order.Limit, exp: []string{"1"}},
				{name: "sell", side: order.Sell, exp: []string{"2"}},
				{name: "sell of any type", side: order.Sell, orderType: order.AnyType, exp: []string{"2"}},
				{name: "limit", orderType: order.Limit, exp: []string{"1", "2", "5"}},
				{name: "limit of any side", side: order.AnySide, orderType: order.Limit, exp: []string{"1", "2", "5"}},
				{name: "buy", side: order.Buy, exp: []string{"1", "3", "4"}},
				{name: "stop limit", orderType: order.StopLimit, exp: []string{"3"}},
				{name: "bid", side: order.Bid, exp: []string{"1", "3", "4"}},
				{name: "bid limit", side: order.Bid, orderType: order.Limit, exp: []string{"1"}},
				{name: "short", side: order.Short, exp: []string{"2"}},
				{name: "stop", orderType: order.Stop, exp: []string{"3"}},
				{name: "stop on every symbol", orderType: order.Stop, everyPair: true, exp: []string{"3", "7"}},
				{name: "bid stop on every symbol", side: order.Bid, orderType: order.Stop, everyPair: true, exp: []string{"3"}},
				{name: "take profit on every symbol", orderType: order.TakeProfit, everyPair: true, exp: []string{"8", "9"}},
				{name: "buy limit on every symbol", side: order.Buy, orderType: order.Limit, everyPair: true, exp: []string{"1", "6"}},
				{name: "nothing matching", orderType: order.Market},
				{name: "listing error", side: order.Buy, listFails: true},
				{name: "cancellation failure", side: order.Sell, cancelFail: "2", exp: []string{"2"}},
			} {
				t.Run(a.String()+" "+tc.name, func(t *testing.T) {
					t.Parallel()
					symbols := [2]string{"BTC-USDT", "ETH-USDT"}
					listRoute, cancelRoute := "/openApi/spot/v1/trade/openOrders", "/openApi/spot/v1/trade/cancelOrders"
					switch a {
					case asset.USDTMarginedFutures:
						listRoute, cancelRoute = "/openApi/swap/v2/trade/openOrders", "/openApi/swap/v2/trade/batchOrders"
					case asset.USDCMarginedFutures:
						symbols = [2]string{"BTC-USDC", "ETH-USDC"}
						listRoute, cancelRoute = "/openApi/swap/v2/trade/openOrders", "/openApi/swap/v2/trade/batchOrders"
					case asset.CoinMarginedFutures:
						symbols = [2]string{"BTC-USD", "ETH-USD"}
						listRoute, cancelRoute = "/openApi/cswap/v1/trade/openOrders", "/openApi/cswap/v1/trade/cancelOrder"
					}
					var mu sync.Mutex
					var listed []url.Values
					cancelled := make(map[string]string)
					ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
						params := swapTradeBusinessParams(r)
						mu.Lock()
						defer mu.Unlock()
						switch r.URL.Path {
						case listRoute:
							listed = append(listed, params)
							if tc.listFails {
								_, _ = io.WriteString(w, `{"code":100500,"msg":"busy"}`)
								return
							}
							orders := []string{
								`{"symbol":"` + symbols[0] + `","orderId":1,"side":"BUY","type":"LIMIT","status":"NEW"}`,
								`{"symbol":"` + symbols[0] + `","orderId":2,"side":"SELL","type":"LIMIT","status":"NEW"}`,
								`{"symbol":"` + symbols[0] + `","orderId":3,"side":"BUY","type":"TRIGGER_LIMIT","status":"NEW"}`,
								`{"symbol":"` + symbols[0] + `","orderId":4,"side":"BUY","type":"NEW_TYPE","status":"NEW"}`,
								`{"symbol":"` + symbols[0] + `","orderId":5,"side":"NEW_SIDE","type":"LIMIT","status":"NEW"}`,
							}
							if !params.Has("symbol") {
								orders = append(orders, `{"symbol":"`+symbols[1]+`","orderId":6,"side":"BUY","type":"LIMIT","status":"NEW"}`,
									`{"symbol":"`+symbols[1]+`","orderId":7,"side":"SELL","type":"TRIGGER_MARKET","status":"NEW"}`,
									`{"symbol":"`+symbols[1]+`","orderId":8,"side":"SELL","type":"TAKE_PROFIT","status":"NEW"}`,
									`{"symbol":"`+symbols[1]+`","orderId":9,"side":"SELL","type":"TAKE_PROFIT_MARKET","status":"NEW"}`)
							}
							_, _ = io.WriteString(w, `{"code":0,"data":{"orders":[`+strings.Join(orders, ",")+`]}}`)
						case cancelRoute:
							var ids []string
							switch a {
							case asset.Spot:
								ids = strings.Split(params.Get("orderIds"), ",")
							case asset.USDTMarginedFutures, asset.USDCMarginedFutures:
								ids = strings.Split(strings.Trim(params.Get("orderIdList"), "[]"), ",")
							default:
								ids = []string{params.Get("orderId")}
							}
							for _, id := range ids {
								cancelled[id] = params.Get("symbol")
							}
							var replies []string
							for _, id := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"} {
								if slices.Contains(ids, id) {
									replies = append(replies, `{"orderId":`+id+`,"status":"CANCELED"}`)
								}
							}
							switch {
							case len(ids) == 1 && ids[0] == tc.cancelFail:
								_, _ = io.WriteString(w, `{"code":100500,"msg":"busy"}`)
							case a == asset.Spot:
								_, _ = io.WriteString(w, `{"code":0,"data":{"fails":[],"orders":[`+strings.Join(replies, ",")+`]}}`)
							case isSwapAsset(a):
								_, _ = io.WriteString(w, `{"code":0,"data":{"success":[`+strings.Join(replies, ",")+`],"failed":null}}`)
							default:
								_, _ = io.WriteString(w, `{"code":0,"data":{"order":`+replies[0]+`}}`)
							}
						default:
							assert.Failf(t, "unexpected request", "%s %s should not be requested", r.Method, r.URL.Path)
							w.WriteHeader(http.StatusNotFound)
						}
					})
					req := &order.Cancel{AssetType: a, Side: tc.side, Type: tc.orderType}
					if !tc.everyPair {
						req.Pair = currency.NewPairWithDelimiter(strings.Split(symbols[0], "-")[0], strings.Split(symbols[0], "-")[1], currency.DashDelimiter)
					}
					resp, err := ex.CancelAllOrders(t.Context(), req)
					mu.Lock()
					defer mu.Unlock()
					require.Len(t, listed, 1, "CancelAllOrders must list the open orders once")
					if tc.everyPair {
						assert.Empty(t, listed[0], "CancelAllOrders should list every symbol's open orders without a pair")
					} else {
						assert.Equal(t, url.Values{"symbol": {symbols[0]}}, listed[0], "CancelAllOrders should list the pair's open orders")
					}
					if tc.listFails {
						assert.ErrorIs(t, err, errAPIResponse, "CancelAllOrders should return the listing's error")
						assert.Empty(t, cancelled, "CancelAllOrders should cancel nothing when the listing fails")
						return
					}
					expCancelled := make(map[string]string, len(tc.exp))
					expStatus := make(map[string]string, len(tc.exp))
					for _, id := range tc.exp {
						expCancelled[id] = symbols[0]
						if id > "5" {
							expCancelled[id] = symbols[1]
						}
						expStatus[id] = "CANCELED"
					}
					assert.Equal(t, expCancelled, cancelled, "CancelAllOrders should cancel the matching orders alone, each on its own symbol")
					if tc.cancelFail != "" {
						require.ErrorIs(t, err, errAPIResponse, "CancelAllOrders must return a failed cancellation's error")
						assert.Contains(t, resp.Status[tc.cancelFail], "code 100500", "CancelAllOrders should report why an order was not cancelled")
						return
					}
					require.NoError(t, err, "CancelAllOrders must not error")
					assert.Equal(t, expStatus, resp.Status, "CancelAllOrders should report each matching order's outcome")
				})
			}
		}
	})

	for _, orderType := range []order.Type{order.TWAP, order.OCO} {
		t.Run(orderType.String()+" orders", func(t *testing.T) {
			t.Parallel()
			ex, requests := wrapperTestServer(t, nil)
			_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.USDTMarginedFutures, Pair: currency.NewBTCUSDT(), Type: orderType})
			assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelAllOrders should refuse a type it does not cancel rather than report nothing to cancel")
			assert.Empty(t, requests(), "CancelAllOrders should send nothing for a type it refuses")
		})
	}

	t.Run("credentials changing during a narrowed cancellation", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			a      asset.Item
			pair   currency.Pair
			routes map[string][]string
		}{
			{asset.Spot, currency.NewBTCUSDT(), map[string][]string{
				"GET /openApi/spot/v1/trade/openOrders":    {wrapperCredentialsChange + `{"code":0,"data":{"orders":[{"symbol":"BTC-USDT","orderId":1,"side":"BUY","type":"LIMIT","status":"NEW"}]}}`},
				"POST /openApi/spot/v1/trade/cancelOrders": {`{"code":0,"data":{"fails":[],"orders":[{"orderId":1,"status":"CANCELED"}]}}`},
			}},
			{asset.USDTMarginedFutures, currency.NewBTCUSDT(), map[string][]string{
				"GET /openApi/swap/v2/trade/openOrders":     {wrapperCredentialsChange + `{"code":0,"data":{"orders":[{"symbol":"BTC-USDT","orderId":1,"side":"BUY","type":"LIMIT","status":"NEW"}]}}`},
				"DELETE /openApi/swap/v2/trade/batchOrders": {`{"code":0,"data":{"success":[{"orderId":1,"status":"CANCELLED"}],"failed":null}}`},
			}},
			{asset.USDTMarginedFutures, currency.EMPTYPAIR, map[string][]string{
				"GET /openApi/swap/v2/trade/openOrders":     {wrapperCredentialsChange + `{"code":0,"data":{"orders":[{"symbol":"BTC-USDT","orderId":1,"side":"BUY","type":"LIMIT","status":"NEW"}]}}`},
				"DELETE /openApi/swap/v2/trade/batchOrders": {`{"code":0,"data":{"success":[{"orderId":1,"status":"CANCELLED"}],"failed":null}}`},
			}},
			{asset.CoinMarginedFutures, currency.NewBTCUSD(), map[string][]string{
				"GET /openApi/cswap/v1/trade/openOrders":     {wrapperCredentialsChange + `{"code":0,"data":{"orders":[{"symbol":"BTC-USD","orderId":1,"side":"BUY","type":"LIMIT","status":"NEW"}]}}`},
				"DELETE /openApi/cswap/v1/trade/cancelOrder": {`{"code":0,"data":{"order":{"orderId":1,"status":"CANCELLED"}}}`},
			}},
		} {
			for _, c := range []order.Cancel{{Side: order.Buy}, {Type: order.Limit}} {
				t.Run(tc.a.String()+" "+tc.pair.String()+" side "+c.Side.String()+" type "+c.Type.String(), func(t *testing.T) {
					t.Parallel()
					ex, requests := wrapperTestServer(t, maps.Clone(tc.routes))
					c.Pair, c.AssetType = tc.pair, tc.a
					_, err := ex.CancelAllOrders(t.Context(), &c)
					require.NoError(t, err, "CancelAllOrders must not error")
					got := requests()
					require.Len(t, got, 2, "CancelAllOrders must list the open orders and cancel the matching one")
					for _, r := range got {
						assert.Equalf(t, testAPIKey, r.apiKey, "CancelAllOrders should send %s %s for the account it started with", r.method, r.path)
					}
				})
			}
		}
		_, err := new(Exchange).CancelAllOrders(t.Context(), &order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy})
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "CancelAllOrders should return the credentials error")
	})

	t.Run("context credentials replaced during a narrowed cancellation", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var keys []string
		var store *accounts.ContextCredentialsStore
		ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			keys = append(keys, r.Header.Get(keyHeader))
			if r.URL.Path == "/openApi/spot/v1/trade/openOrders" {
				store.Load(&accounts.Credentials{Key: wrapperOtherAPIKey, Secret: "other-secret"})
				_, _ = io.WriteString(w, `{"code":0,"data":{"orders":[{"symbol":"BTC-USDT","orderId":1,"side":"BUY","type":"LIMIT","status":"NEW"}]}}`)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"fails":[],"orders":[{"orderId":1,"status":"CANCELED"}]}}`)
		})
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "context-key", Secret: "context-secret"})
		mu.Lock()
		store, _ = ctx.Value(accounts.ContextCredentialsFlag).(*accounts.ContextCredentialsStore)
		mu.Unlock()
		require.NotNil(t, store, "the context must hold a credentials store")
		_, err := ex.CancelAllOrders(ctx, &order.Cancel{Pair: currency.NewBTCUSDT(), AssetType: asset.Spot, Side: order.Buy})
		require.NoError(t, err, "CancelAllOrders must not error")
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"context-key", "context-key"}, keys, "CancelAllOrders should list and cancel for the account the context named when it started")
	})

	t.Run("any side and type", func(t *testing.T) {
		t.Parallel()
		busy := []string{`{"code":100500,"msg":"busy"}`, `{"code":100500,"msg":"busy"}`, `{"code":100500,"msg":"busy"}`}
		ex, requests := wrapperTestServer(t, map[string][]string{
			"POST /openApi/spot/v1/trade/cancelOpenOrders": slices.Clone(busy),
			"DELETE /openApi/swap/v2/trade/allOpenOrders":  slices.Concat(busy, busy),
			"GET /openApi/swap/v2/trade/openOrders":        slices.Concat(busy, busy),
			"DELETE /openApi/cswap/v1/trade/allOpenOrders": slices.Clone(busy),
		})
		cases := []struct {
			a    asset.Item
			pair currency.Pair
			sent wrapperRequest
		}{
			{asset.Spot, currency.EMPTYPAIR, wrapperRequest{method: http.MethodPost, path: "/openApi/spot/v1/trade/cancelOpenOrders", params: url.Values{}}},
			// USDT-M and USDC-M cancel a pair's orders alone through the cancel-all endpoint
			{asset.USDTMarginedFutures, currency.NewBTCUSDT(), wrapperRequest{method: http.MethodDelete, path: "/openApi/swap/v2/trade/allOpenOrders", params: url.Values{"symbol": {"BTC-USDT"}}}},
			{asset.USDCMarginedFutures, testUSDCMarginedPair, wrapperRequest{method: http.MethodDelete, path: "/openApi/swap/v2/trade/allOpenOrders", params: url.Values{"symbol": {"BTC-USDC"}}}},
			// and every symbol's by listing them first, as the cancel-all endpoint takes no settlement currency
			{asset.USDTMarginedFutures, currency.EMPTYPAIR, wrapperRequest{method: http.MethodGet, path: "/openApi/swap/v2/trade/openOrders", params: url.Values{}}},
			{asset.USDCMarginedFutures, currency.EMPTYPAIR, wrapperRequest{method: http.MethodGet, path: "/openApi/swap/v2/trade/openOrders", params: url.Values{}}},
			{asset.CoinMarginedFutures, currency.EMPTYPAIR, wrapperRequest{method: http.MethodDelete, path: "/openApi/cswap/v1/trade/allOpenOrders", params: url.Values{}}},
		}
		cancels := []order.Cancel{{Side: order.AnySide, Type: order.AnyType}, {Side: order.AnySide}, {Type: order.AnyType}}
		exp := make([]wrapperRequest, 0, len(cases)*len(cancels))
		for _, tc := range cases {
			tc.sent.apiKey = testAPIKey
			name := tc.a.String() + " without a pair"
			if !tc.pair.IsEmpty() {
				name = tc.a.String() + " " + tc.pair.String()
			}
			for _, c := range cancels {
				// The cases share the exchange and its server, whose requests are compared below, so they run in order
				t.Run(name+" side "+c.Side.String()+" type "+c.Type.String(), func(t *testing.T) {
					c.AssetType, c.Pair = tc.a, tc.pair
					_, err := ex.CancelAllOrders(t.Context(), &c)
					assert.ErrorIsf(t, err, errAPIResponse, "CancelAllOrders should return the request's error for %s orders with side %s and type %s", tc.a, c.Side, c.Type)
					exp = append(exp, tc.sent)
				})
			}
		}
		assert.Equal(t, exp, requests(), "CancelAllOrders should send a cancel-all request for each pair and spot or coin-M asset, and list a USDT-M or USDC-M asset's open orders without a pair")
	})

	t.Run("USDT- and USDC-settled orders of every symbol", func(t *testing.T) {
		t.Parallel()
		open := `{"code":0,"data":{"orders":[` +
			`{"symbol":"BTC-USDT","orderId":1,"status":"NEW","type":"LIMIT","side":"BUY"},` +
			`{"symbol":"BTC-USDC","orderId":2,"status":"NEW","type":"LIMIT","side":"BUY"},` +
			`{"symbol":"ETH-USDT","orderId":3,"status":"NEW","type":"LIMIT","side":"SELL"}]}}`
		for _, tc := range []struct {
			a         asset.Item
			cancelled []string
			batches   []url.Values
		}{
			{
				a: asset.USDTMarginedFutures, cancelled: []string{"1", "3"},
				batches: []url.Values{{"symbol": {"BTC-USDT"}, "orderIdList": {"[1]"}}, {"symbol": {"ETH-USDT"}, "orderIdList": {"[3]"}}},
			},
			{a: asset.USDCMarginedFutures, cancelled: []string{"2"}, batches: []url.Values{{"symbol": {"BTC-USDC"}, "orderIdList": {"[2]"}}}},
		} {
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				replies := make([]string, len(tc.cancelled))
				exp := make(map[string]string, len(tc.cancelled))
				for i, id := range tc.cancelled {
					replies[i] = `{"code":0,"data":{"success":[{"orderId":` + id + `,"status":"CANCELLED"}],"failed":null}}`
					exp[id] = "CANCELLED"
				}
				ex, requests := wrapperTestServer(t, map[string][]string{
					"GET /openApi/swap/v2/trade/openOrders":     {open},
					"DELETE /openApi/swap/v2/trade/batchOrders": replies,
				})
				resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: tc.a})
				require.NoErrorf(t, err, "CancelAllOrders must not error for %s", tc.a)
				assert.Equalf(t, exp, resp.Status, "CancelAllOrders should cancel the open orders settled in the %s currency alone", tc.a)
				got := requests()
				require.Lenf(t, got, 1+len(tc.batches), "CancelAllOrders must list the open orders and cancel each %s symbol's orders in one batch", tc.a)
				assert.Empty(t, got[0].params, "CancelAllOrders should list the open orders of every symbol")
				for i, batch := range tc.batches {
					assert.Equalf(t, batch, got[1+i].params, "CancelAllOrders should cancel %s batch %d by order ID", tc.a, i)
				}
			})
		}
	})

	t.Run("request errors", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"POST /openApi/spot/v1/trade/cancelOpenOrders": {`{"code":100500,"msg":"busy"}`},
			"GET /openApi/swap/v2/trade/openOrders":        {`{"code":100500,"msg":"busy"}`, `{"code":100500,"msg":"busy"}`},
			"DELETE /openApi/cswap/v1/trade/allOpenOrders": {`{"code":100500,"msg":"busy"}`},
		})
		for _, a := range ex.GetAssetTypes(false) {
			// The cases share the exchange and its server, whose requests are checked below, so they run in order
			t.Run(a.String(), func(t *testing.T) {
				_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: a})
				assert.ErrorIsf(t, err, errAPIResponse, "CancelAllOrders should return the %s request's error", a)
			})
		}
		for _, r := range requests() {
			assert.Emptyf(t, r.params, "CancelAllOrders should list or cancel every symbol's orders without a pair on %s", r.path)
		}
	})
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderInfo(t.Context(), "1", currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetOrderInfo must reject an empty pair")
	_, err = e.GetOrderInfo(t.Context(), "", currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetOrderInfo must reject an empty order ID")
	_, err = e.GetOrderInfo(t.Context(), "x", currency.NewBTCUSDT(), asset.Spot)
	require.ErrorIs(t, err, errInvalidOrderID, "GetOrderInfo must reject an invalid order ID")
	_, err = e.GetOrderInfo(t.Context(), "1", currency.NewBTCUSDT(), asset.Futures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderInfo must reject an unsupported asset")

	t.Run("recorded", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipTestIfCredentialsUnset(t, ex)
		if !mockTests {
			t.Skip("the recorded orders are documented examples, which do not name live orders")
		}
		brg := currency.NewPairWithDelimiter("BRG", "USDT", currency.DashDelimiter)
		opUSDT := currency.NewPairWithDelimiter("OP", "USDT", currency.DashDelimiter)
		opUSD := currency.NewPairWithDelimiter("OP", "USD", currency.DashDelimiter)
		for _, tc := range []struct {
			a       asset.Item
			pair    currency.Pair
			orderID string
			exp     order.Detail
		}{
			{asset.Spot, brg, "1735965009395131234", order.Detail{
				Price: 0.0005027, Amount: 4038, RemainingAmount: 4038, CostAsset: currency.USDT,
				FeeAsset: currency.NewCode("BRG"), OrderID: "1735965009395131100", Type: order.Limit, Side: order.Buy, Status: order.Pending,
				Date: time.UnixMilli(1702721285567), LastUpdated: time.UnixMilli(1702721285567),
			}},
			{asset.USDTMarginedFutures, opUSDT, "1736012449498123456", order.Detail{
				TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 2.171, Amount: 1, RemainingAmount: 1, CostAsset: currency.USDT, FeeAsset: currency.USDT,
				OrderID: "1736012449498123500", ClientOrderID: "l*****e", Type: order.Limit, Side: order.Sell, Status: order.Pending,
				Date: time.UnixMilli(1702732596168), LastUpdated: time.UnixMilli(1702732596188), SettlementCurrency: currency.USDT,
			}},
			{asset.CoinMarginedFutures, opUSD, "1736012449498123456", order.Detail{
				ReduceOnly: true, Price: 2.171, Amount: 1, RemainingAmount: 1, FeeAsset: currency.NewCode("OP"), OrderID: "1736012449498123500", Type: order.Limit,
				Side: order.Sell, Status: order.Pending, Date: time.UnixMilli(1702732596168), LastUpdated: time.UnixMilli(1702732596188),
				SettlementCurrency: currency.NewCode("OP"),
			}},
		} {
			// The cases share the exchange, so they run in order
			t.Run(tc.a.String(), func(t *testing.T) {
				result, err := ex.GetOrderInfo(t.Context(), tc.orderID, tc.pair, tc.a)
				require.NoErrorf(t, err, "GetOrderInfo must not error for %s", tc.a)
				if ex.HTTPRecording {
					return
				}
				tc.exp.Exchange, tc.exp.AssetType, tc.exp.Pair = ex.Name, tc.a, tc.pair
				assert.Equalf(t, &tc.exp, result, "GetOrderInfo should convert the %s order", tc.a)
			})
		}
	})

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{
			"GET /openApi/spot/v1/trade/query": {`{"code":100404,"msg":"order not exist"}`, `{"code":0,"data":{"symbol":"BTC-USDT","orderId":1,"status":"ODD","type":"LIMIT","side":"BUY"}}`},
			"GET /openApi/swap/v2/trade/order": {
				`{"code":100500,"msg":"busy"}`, `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":1,"status":"NEW","type":"ODD","side":"BUY"}}}`,
				`{"code":100500,"msg":"busy"}`, `{"code":0,"data":{"order":{"symbol":"BTC-USDT","orderId":1,"status":"NEW","type":"ODD","side":"BUY"}}}`,
			},
			"GET /openApi/cswap/v1/trade/orderDetail": {`{"code":100500,"msg":"busy"}`, `{"code":0,"data":{"order":{"symbol":"BTC-USD","orderId":1,"status":"Pending","type":"LIMIT","side":"ODD"}}}`},
		})
		_, err := ex.GetOrderInfo(t.Context(), "1", currency.NewBTCUSDT(), asset.Spot)
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should report a spot order BingX does not hold")
		for _, a := range ex.GetAssetTypes(false) {
			// The cases share the exchange and its server, so they run in order
			t.Run(a.String(), func(t *testing.T) {
				if a != asset.Spot {
					_, err := ex.GetOrderInfo(t.Context(), "1", currency.NewBTCUSDT(), a)
					assert.ErrorIsf(t, err, errAPIResponse, "GetOrderInfo should return the %s request's error", a)
				}
				_, err := ex.GetOrderInfo(t.Context(), "1", currency.NewBTCUSDT(), a)
				assert.ErrorContainsf(t, err, "error converting", "GetOrderInfo should report a %s order it cannot convert", a)
			})
		}
	})

	t.Run(asset.USDCMarginedFutures.String(), func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/order":      {`{"code":0,"data":{"order":{"symbol":"BTC-USDC","orderId":7,"status":"PARTIALLY_FILLED","type":"LIMIT","side":"BUY","price":"10","origQty":"1","executedQty":"0.5","commission":"-0.01"}}}`},
			"GET /openApi/swap/v2/trade/openOrders": {`{"code":0,"data":{"orders":[{"symbol":"BTC-USDC","orderId":7}]}}`},
		})
		pair := currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter)
		result, err := ex.GetOrderInfo(t.Context(), "7", pair, asset.USDCMarginedFutures)
		require.NoError(t, err, "GetOrderInfo must not error")
		assert.Equal(t, asset.USDCMarginedFutures, result.AssetType, "GetOrderInfo should return a USDC-M order as USDC-M")
		assert.Equal(t, currency.USDC, result.SettlementCurrency, "GetOrderInfo should settle a USDC-M order in USDC")
		got := requests()
		require.Len(t, got, 2, "GetOrderInfo must look the order up once and list the open orders")
		assert.Equal(t, url.Values{"symbol": {"BTC-USDC"}, "orderId": {"7"}}, got[0].params, "GetOrderInfo should look the USDC-M order up by its symbol and order ID")
	})

	for a, pair := range map[asset.Item]currency.Pair{asset.USDTMarginedFutures: testSwapPair, asset.USDCMarginedFutures: testUSDCMarginedPair} {
		t.Run(a.String()+" order whose remainder was cancelled", func(t *testing.T) {
			t.Parallel()
			reply := `{"code":0,"data":{"order":{"symbol":"` + pair.String() + `","orderId":7,"status":"PARTIALLYFILLED","type":"LIMIT","side":"BUY","price":"10","origQty":"1","executedQty":"0.5"}}}`
			ex, _ := wrapperTestServer(t, map[string][]string{
				"GET /openApi/swap/v2/trade/order":      {reply, reply},
				"GET /openApi/swap/v2/trade/openOrders": {`{"code":0,"data":{"orders":[]}}`},
			})
			result, err := ex.GetOrderInfo(t.Context(), "7", pair, a)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Equal(t, order.Cancelled, result.Status, "GetOrderInfo should report an order BingX still calls partly filled, but no longer lists as open, as cancelled")
			assert.Equal(t, 0.5, result.ExecutedAmount, "GetOrderInfo should keep the amount the order executed")
		})
	}

	t.Run("credentials in the context", func(t *testing.T) {
		t.Parallel()
		for a, pair := range map[asset.Item]currency.Pair{asset.Spot: testSpotPair, asset.USDTMarginedFutures: testSwapPair, asset.USDCMarginedFutures: testUSDCMarginedPair, asset.CoinMarginedFutures: testCoinMarginedPair} {
			t.Run(a.String(), func(t *testing.T) {
				t.Parallel()
				partlyFilled := `{"symbol":"` + pair.String() + `","orderId":7,"status":"PARTIALLY_FILLED","type":"LIMIT","side":"BUY"}`
				reply := `{"code":0,"data":{"order":` + partlyFilled + `}}`
				ex, requests := wrapperTestServer(t, map[string][]string{
					"GET /openApi/spot/v1/trade/query":        {`{"code":0,"data":` + partlyFilled + `}`},
					"GET /openApi/swap/v2/trade/order":        {reply, reply},
					"GET /openApi/swap/v2/trade/openOrders":   {`{"code":0,"data":{"orders":[]}}`},
					"GET /openApi/cswap/v1/trade/orderDetail": {reply},
				})
				ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "context-key", Secret: testAPISecret})
				_, err := ex.GetOrderInfo(ctx, "7", pair, a)
				require.NoErrorf(t, err, "GetOrderInfo must not error for %s", a)
				got := requests()
				require.NotEmptyf(t, got, "GetOrderInfo must request the %s order", a)
				for _, r := range got {
					assert.Equalf(t, "context-key", r.apiKey, "GetOrderInfo should send %s for the account of the context's credentials", r.path)
				}
			})
		}
	})

	for _, tc := range []struct {
		name, symbol       string
		pair               currency.Pair
		a, exp             asset.Item
		fee, cost, settles currency.Code
		err                error
	}{
		{name: "USDC-settled pair as USDT-M", symbol: "BTC-USDC", pair: testUSDCMarginedPair, a: asset.USDTMarginedFutures, exp: asset.USDTMarginedFutures, fee: currency.USDC, cost: currency.USDC, settles: currency.USDC},
		{name: "USDT-settled pair as USDC-M", symbol: "BTC-USDT", pair: testSwapPair, a: asset.USDCMarginedFutures, exp: asset.USDCMarginedFutures, fee: currency.USDT, cost: currency.USDT, settles: currency.USDT},
		{name: "USDC-M order for a USDT-M pair", symbol: "ETH-USDC", pair: testSwapPair, a: asset.USDTMarginedFutures, exp: asset.USDCMarginedFutures, fee: currency.USDC, cost: currency.USDC, settles: currency.USDC},
		{name: "USDT-M order for a USDC-M pair", symbol: "ETH-USDT", pair: testUSDCMarginedPair, a: asset.USDCMarginedFutures, exp: asset.USDTMarginedFutures, fee: currency.USDT, cost: currency.USDT, settles: currency.USDT},
		{name: "USDC-M order of another pair", symbol: "ETH-USDC", pair: testUSDCMarginedPair, a: asset.USDCMarginedFutures, exp: asset.USDCMarginedFutures, fee: currency.USDC, cost: currency.USDC, settles: currency.USDC},
		{name: "spot order of another pair", symbol: "ETH-USDT", pair: testSpotPair, a: asset.Spot, exp: asset.Spot, cost: currency.USDT},
		{name: "spot order of a pair split at the dash in its base", symbol: "GPT-OLD-USDT", pair: currency.NewPairWithDelimiter("GPT", "OLD-USDT", currency.DashDelimiter), a: asset.Spot, exp: asset.Spot, cost: currency.USDT},
		{name: "coin-M order of another pair", symbol: "ETH-USD", pair: testCoinMarginedPair, a: asset.CoinMarginedFutures, exp: asset.CoinMarginedFutures, fee: currency.ETH, settles: currency.ETH},
		{name: "spot order of a symbol no longer listed", symbol: "GONE-USDT", pair: testSpotPair, a: asset.Spot, exp: asset.Spot, cost: currency.USDT},
		{name: "spot order without a symbol", pair: testSpotPair, a: asset.Spot, err: errWebsocketInvalidSymbol},
		{name: "USDT-M order without a symbol", pair: testSwapPair, a: asset.USDTMarginedFutures, err: errWebsocketInvalidSymbol},
		{name: "USDC-M order without a symbol", pair: testUSDCMarginedPair, a: asset.USDCMarginedFutures, err: errWebsocketInvalidSymbol},
		{name: "coin-M order without a symbol", pair: testCoinMarginedPair, a: asset.CoinMarginedFutures, err: errWebsocketInvalidSymbol},
		{name: "spot order of a symbol without a dash", symbol: "BTCUSDT", pair: testSpotPair, a: asset.Spot, err: errWebsocketInvalidSymbol},
		{name: "USDT-M order of a symbol without a dash", symbol: "BTCUSDT", pair: testSwapPair, a: asset.USDTMarginedFutures, err: errWebsocketInvalidSymbol},
		{name: "USDC-M order of a symbol without a dash", symbol: "BTCUSDC", pair: testUSDCMarginedPair, a: asset.USDCMarginedFutures, err: errWebsocketInvalidSymbol},
		{name: "coin-M order of a symbol without a dash", symbol: "BTCUSD", pair: testCoinMarginedPair, a: asset.CoinMarginedFutures, err: errWebsocketInvalidSymbol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := `{"symbol":"` + tc.symbol + `","orderId":7,"status":"NEW","type":"LIMIT","side":"BUY","price":"10","origQty":"1","executedQty":"0","time":1702732596168}`
			ex, requests := wrapperTestServer(t, map[string][]string{
				"GET /openApi/spot/v1/trade/query":        {`{"code":0,"data":` + o + `}`},
				"GET /openApi/swap/v2/trade/order":        {`{"code":0,"data":{"order":` + o + `}}`},
				"GET /openApi/cswap/v1/trade/orderDetail": {`{"code":0,"data":{"order":` + o + `}}`},
			})
			result, err := ex.GetOrderInfo(t.Context(), "7", tc.pair, tc.a)
			require.ErrorIs(t, err, tc.err, "GetOrderInfo must return the expected error")
			got := requests()
			require.Len(t, got, 1, "GetOrderInfo must look the order up once")
			assert.Equal(t, url.Values{"symbol": {tc.pair.String()}, "orderId": {"7"}}, got[0].params, "GetOrderInfo should look the order up by the pair and order ID asked for")
			if tc.err != nil {
				assert.ErrorContains(t, err, tc.a.String(), "GetOrderInfo should name the asset asked for in its error")
				assert.Nil(t, result, "GetOrderInfo should not take the pair asked for as the order's")
				return
			}
			assert.Equal(t, tc.exp, result.AssetType, "GetOrderInfo should return the asset asked for with the pair asked for, and otherwise the one holding the order's pair")
			assert.Equal(t, tc.symbol, result.Pair.String(), "GetOrderInfo should return the pair of the order's symbol")
			assert.Equal(t, []currency.Code{tc.fee, tc.cost, tc.settles}, []currency.Code{result.FeeAsset, result.CostAsset, result.SettlementCurrency}, "GetOrderInfo should give the order's fee, cost and settlement in its own pair's currencies")
			assert.Equal(t, time.UnixMilli(1702732596168), result.Date, "GetOrderInfo should return the time the order was placed")
		})
	}
}

func TestLookedUpMarket(t *testing.T) {
	t.Parallel()
	ex := newWrapperTestExchange(t)
	asked := currency.NewPairWithDelimiter("btc", "usdt", "/")
	dashed := currency.NewPairWithDelimiter("GPT-OLD", "USDT", currency.DashDelimiter)
	for _, tc := range []struct {
		name, symbol string
		pair         currency.Pair
		a, exp       asset.Item
		expPair      currency.Pair
		err          error
	}{
		{name: "pair asked for, as the caller spells it", symbol: "BTC-USDT", pair: asked, a: asset.Spot, exp: asset.Spot, expPair: asked},
		{name: "USDC-settled pair asked for as USDT-M", symbol: "BTC-USDC", pair: testUSDCMarginedPair, a: asset.USDTMarginedFutures, exp: asset.USDTMarginedFutures, expPair: testUSDCMarginedPair},
		{name: "base with a dash", symbol: "GPT-OLD-USDT", pair: dashed, a: asset.Spot, exp: asset.Spot, expPair: dashed},
		{name: "pair split at the dash in its base", symbol: "GPT-OLD-USDT", pair: currency.NewPairWithDelimiter("GPT", "OLD-USDT", currency.DashDelimiter), a: asset.Spot, exp: asset.Spot, expPair: dashed},
		{name: "another spot pair", symbol: "ETH-USDC", pair: testSpotPair, a: asset.Spot, exp: asset.Spot, expPair: currency.NewPairWithDelimiter("ETH", "USDC", currency.DashDelimiter)},
		{name: "USDC-settled pair of the base asked for", symbol: "BTC-USDC", pair: testSwapPair, a: asset.USDTMarginedFutures, exp: asset.USDCMarginedFutures, expPair: testUSDCMarginedPair},
		{name: "USDT-settled pair of the base asked for", symbol: "BTC-USDT", pair: testUSDCMarginedPair, a: asset.USDCMarginedFutures, exp: asset.USDTMarginedFutures, expPair: testSwapPair},
		{name: "another USDC-settled pair asked for as USDT-M", symbol: "ETH-USDC", pair: testUSDCMarginedPair, a: asset.USDTMarginedFutures, exp: asset.USDCMarginedFutures, expPair: currency.NewPairWithDelimiter("ETH", "USDC", currency.DashDelimiter)},
		{name: "another coin-M pair", symbol: "ETH-USD", pair: testCoinMarginedPair, a: asset.CoinMarginedFutures, exp: asset.CoinMarginedFutures, expPair: currency.NewPairWithDelimiter("ETH", "USD", currency.DashDelimiter)},
		{name: "no symbol", pair: testSwapPair, a: asset.USDTMarginedFutures, err: errWebsocketInvalidSymbol},
		{name: "symbol without a dash", symbol: "BTCUSDT", pair: testSwapPair, a: asset.USDTMarginedFutures, err: errWebsocketInvalidSymbol},
		{name: "symbol without a quote", symbol: "BTC-", pair: currency.NewPairWithDelimiter("BTC", "", currency.DashDelimiter), a: asset.Spot, err: errWebsocketInvalidSymbol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pair, a, err := ex.lookedUpMarket(tc.symbol, tc.pair, tc.a)
			require.ErrorIs(t, err, tc.err, "lookedUpMarket must return the expected error")
			if tc.err != nil {
				return
			}
			assert.Equal(t, tc.expPair, pair, "lookedUpMarket should return the pair the symbol names")
			assert.Equal(t, tc.exp, a, "lookedUpMarket should return the asset asked for with the pair asked for, and otherwise the one holding the pair")
		})
	}
}

func TestCheckOrderPair(t *testing.T) {
	t.Parallel()
	dashed := currency.NewPairWithDelimiter("GPT-OLD", "USDT", currency.DashDelimiter)
	for _, tc := range []struct {
		name, symbol string
		pair         currency.Pair
		err          error
	}{
		{"own symbol", "BTC-USDT", testSpotPair, nil},
		{"pair in another format", "BTC-USDT", currency.NewPairWithDelimiter("btc", "usdt", "/"), nil},
		{"base with a dash", "GPT-OLD-USDT", dashed, nil},
		{"pair split at the dash in its base", "GPT-OLD-USDT", currency.NewPairWithDelimiter("GPT", "OLD-USDT", currency.DashDelimiter), nil},
		{"another base", "ETH-USDT", testSpotPair, errModifyPairMismatch},
		{"another quote", "BTC-USDC", testSpotPair, errModifyPairMismatch},
		{"base cut at its dash", "GPT-USDT", dashed, errModifyPairMismatch},
		{"base without its dash", "GPTOLD-USDT", dashed, errModifyPairMismatch},
		{"no dash", "BTCUSDT", testSpotPair, errModifyPairMismatch},
		{"no symbol", "", testSpotPair, errModifyPairMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, checkOrderPair(11, tc.symbol, tc.pair), tc.err, "checkOrderPair should return the expected error")
		})
	}
}

func TestCurrentSwapOrder(t *testing.T) {
	t.Parallel()
	const look, list, busy = "GET /openApi/swap/v2/trade/order", "GET /openApi/swap/v2/trade/openOrders", `{"code":100500,"msg":"busy"}`
	// The order's average price, value and fee at each executed quantity, which tell the lookups apart
	fills := map[float64][3]float64{0: {}, 1: {9, 9, -0.009}, 2: {8.5, 17, -0.017}, 3: {8, 24, -0.024}}
	read := func(status string, executed float64) string {
		fill := fills[executed]
		return fmt.Sprintf(`{"code":0,"data":{"order":{"symbol":"BTC-USDC","orderId":7,"status":%q,"type":"LIMIT","side":"BUY","price":"10","origQty":"3","executedQty":"%v","avgPrice":"%v","cumQuote":"%v","commission":"%v"}}}`, status, executed, fill[0], fill[1], fill[2])
	}
	open := func(orderIDs ...string) string {
		listed := make([]string, len(orderIDs))
		for i, id := range orderIDs {
			listed[i] = `{"symbol":"BTC-USDC","orderId":` + id + `}`
		}
		return `{"code":0,"data":{"orders":[` + strings.Join(listed, ",") + `]}}`
	}
	anotherBase, anotherPair := currency.NewPairWithDelimiter("ETH", "USDC", currency.DashDelimiter), currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)
	for _, tc := range []struct {
		name           string
		pair           currency.Pair // BTC-USDC when unset
		lookups, lists []string
		status         string
		executed       float64
		err            error
	}{
		{name: "resting", lookups: []string{read("NEW", 0)}, status: "NEW"},
		{name: "partly filled and resting", lookups: []string{read("PARTIALLYFILLED", 1)}, lists: []string{open("8", "7")}, status: "PARTIALLYFILLED", executed: 1},
		{name: "remainder cancelled", lookups: []string{read("PARTIALLYFILLED", 1), read("PARTIALLYFILLED", 1)}, lists: []string{open()}, status: "CANCELLED", executed: 1},
		{name: "remainder cancelled after another fill, with another order open", lookups: []string{read("PARTIALLY_FILLED", 1), read("PARTIALLY_FILLED", 2)}, lists: []string{open("8")}, status: "CANCELLED", executed: 2},
		{name: "remainder filled before the open orders are listed", lookups: []string{read("PARTIALLYFILLED", 1), read("FILLED", 3)}, lists: []string{open("8")}, status: "FILLED", executed: 3},
		{name: "credentials changed after the first lookup", lookups: []string{wrapperCredentialsChange + read("PARTIALLYFILLED", 1)}, lists: []string{open("7")}, status: "PARTIALLYFILLED", executed: 1},
		{name: "credentials changed after the first lookup of an order whose remainder is cancelled", lookups: []string{wrapperCredentialsChange + read("PARTIALLYFILLED", 1), read("PARTIALLYFILLED", 1)}, lists: []string{open()}, status: "CANCELLED", executed: 1},
		{name: "failed lookup", lookups: []string{busy}, err: errAPIResponse},
		{name: "failed listing", lookups: []string{read("PARTIALLYFILLED", 1)}, lists: []string{busy}, err: errAPIResponse},
		{name: "failed second lookup", lookups: []string{read("PARTIALLYFILLED", 1), busy}, lists: []string{open("8")}, err: errAPIResponse},
		{name: "partly filled and resting, looked up by another base", pair: anotherBase, lookups: []string{read("PARTIALLYFILLED", 1)}, lists: []string{open("7")}, status: "PARTIALLYFILLED", executed: 1},
		{name: "partly filled and resting, looked up by another quote", pair: testSwapPair, lookups: []string{read("PARTIALLYFILLED", 1)}, lists: []string{open("7")}, status: "PARTIALLYFILLED", executed: 1},
		{name: "partly filled and resting, looked up by another pair", pair: anotherPair, lookups: []string{read("PARTIALLYFILLED", 1)}, lists: []string{open("7")}, status: "PARTIALLYFILLED", executed: 1},
		{name: "remainder cancelled, looked up by another base", pair: anotherBase, lookups: []string{read("PARTIALLYFILLED", 1), read("PARTIALLYFILLED", 1)}, lists: []string{open()}, status: "CANCELLED", executed: 1},
		{name: "remainder cancelled, looked up by another quote", pair: testSwapPair, lookups: []string{read("PARTIALLYFILLED", 1), read("PARTIALLYFILLED", 1)}, lists: []string{open()}, status: "CANCELLED", executed: 1},
		{name: "remainder cancelled, looked up by another pair", pair: anotherPair, lookups: []string{read("PARTIALLYFILLED", 1), read("PARTIALLYFILLED", 1)}, lists: []string{open()}, status: "CANCELLED", executed: 1},
		{name: "partly filled without a symbol", lookups: []string{strings.Replace(read("PARTIALLYFILLED", 1), "BTC-USDC", "", 1)}, err: errWebsocketInvalidSymbol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, requests := wrapperTestServer(t, map[string][]string{look: tc.lookups, list: tc.lists})
			pair := tc.pair
			if pair.IsEmpty() {
				pair = testUSDCMarginedPair
			}
			o, err := ex.currentSwapOrder(t.Context(), pair, 7)
			got := requests()
			assert.Len(t, got, len(tc.lookups)+len(tc.lists), "currentSwapOrder should send no other request")
			for i, r := range got {
				params := url.Values{"symbol": {"BTC-USDC"}}
				if i == 0 {
					params.Set("symbol", pair.String())
				}
				if r.method+" "+r.path == look {
					params.Set("orderId", "7")
				}
				assert.Equalf(t, params, r.params, "currentSwapOrder should ask %s for the order or its pair alone, by the pair its lookup names once it has one", r.path)
				assert.Equalf(t, testAPIKey, r.apiKey, "currentSwapOrder should send %s for the account it started with", r.path)
			}
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "currentSwapOrder must return a request's error, or that of a symbol it cannot read")
				return
			}
			require.NoError(t, err, "currentSwapOrder must not error")
			assert.Equal(t, tc.status, o.Status, "currentSwapOrder should tell a cancelled remainder from one still resting or filled")
			assert.Equal(t, tc.executed, o.ExecutedQuantity.Float64(), "currentSwapOrder should return the executed quantity of its last lookup")
			fill := [3]float64{o.AveragePrice.Float64(), o.CumulativeQuote.Float64(), o.Commission.Float64()}
			assert.Equal(t, fills[tc.executed], fill, "currentSwapOrder should return the average price, value and fee of its last lookup")
		})
	}

	t.Run("recorded", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		o, err := e.currentSwapOrder(t.Context(), currency.NewPair(currency.OP, currency.USDT), 1736012449498123456)
		if !mockTests {
			assert.ErrorIs(t, err, errAPIResponse, "currentSwapOrder should return BingX's error for the recorded order, which the account does not hold")
			return
		}
		require.NoError(t, err, "currentSwapOrder must not error")
		assert.Equal(t, "PENDING", o.Status, "currentSwapOrder should return the recorded order")
	})

	t.Run("cancelled during the second lookup", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		replies := make(chan string, 2)
		replies <- read("PARTIALLYFILLED", 1)
		replies <- open("8")
		ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case reply := <-replies:
				_, _ = io.WriteString(w, reply)
			default:
				cancel()
				select {
				case <-r.Context().Done():
				case <-time.After(time.Second):
					_, _ = io.WriteString(w, read("FILLED", 3))
				}
			}
		})
		_, err := ex.currentSwapOrder(ctx, testUSDCMarginedPair, 7)
		assert.ErrorIs(t, err, context.Canceled, "currentSwapOrder should stop once its caller cancels")
		assert.Empty(t, replies, "currentSwapOrder should look for the order among the open orders before the second lookup")
	})

	t.Run("another open order whose ID a float64 cannot tell apart", func(t *testing.T) {
		t.Parallel()
		reply := strings.Replace(read("PARTIALLYFILLED", 1), `"orderId":7`, `"orderId":1970374651259388001`, 1)
		ex, _ := wrapperTestServer(t, map[string][]string{look: {reply, reply}, list: {open("1970374651259388002")}})
		o, err := ex.currentSwapOrder(t.Context(), testUSDCMarginedPair, 1970374651259388001)
		require.NoError(t, err, "currentSwapOrder must not error")
		assert.Equal(t, "CANCELLED", o.Status, "currentSwapOrder should look for the order's exact ID among the open orders")
	})

	t.Run("no credentials", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, nil)
		ex.SetCredentials(&accounts.Credentials{})
		_, err := ex.currentSwapOrder(t.Context(), testUSDCMarginedPair, 7)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "currentSwapOrder should return the credentials error")
		assert.Empty(t, requests(), "currentSwapOrder should send nothing without credentials")
	})
}

func TestSpotOrderDetail(t *testing.T) {
	t.Parallel()
	pair := currency.NewBTCUSDT()
	o := &SpotOrderDetailResponse{
		Symbol: "BTC-USDT", OrderID: 5, Price: 10, StopPrice: 9, OriginalQuantity: 3, ExecutedQuantity: 1, CumulativeQuoteQuantity: 10.5,
		Status: "PARTIALLY_FILLED", Type: OrderTypeTakeStopLimit, Side: SideSell, Time: types.Time(time.UnixMilli(1)), UpdateTime: types.Time(time.UnixMilli(2)),
		OriginalQuoteOrderQuantity: 30, Fee: -0.01, FeeAsset: currency.USDT, ClientOrderID: "c5", AveragePrice: 10.5,
	}
	d, err := e.spotOrderDetail(o, pair)
	require.NoError(t, err, "spotOrderDetail must not error")
	assert.Equal(t, order.Detail{
		Price: 10, Amount: 3, TriggerPrice: 9, AverageExecutedPrice: 10.5, QuoteAmount: 30, ExecutedAmount: 1, RemainingAmount: 2, Cost: 10.5,
		CostAsset: currency.USDT, Fee: 0.01, FeeAsset: currency.USDT, Exchange: e.Name, OrderID: "5", ClientOrderID: "c5", Type: order.StopLimit,
		Side: order.Sell, Status: order.PartiallyFilled, AssetType: asset.Spot, Date: time.UnixMilli(1), LastUpdated: time.UnixMilli(2), Pair: pair,
	}, d, "spotOrderDetail should convert every value")
	o.Status, o.Type, o.Side = "ODD", "ODD", "ODD"
	d, err = e.spotOrderDetail(o, pair)
	assert.ErrorIs(t, err, order.ErrUnsupportedStatusType, "spotOrderDetail should report a status it cannot convert")
	assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "spotOrderDetail should report a type it cannot convert")
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "spotOrderDetail should report a side it cannot convert")
	assert.Equal(t, "5", d.OrderID, "spotOrderDetail should convert the other values")

	for _, tc := range []struct {
		name     string
		fee      types.Number
		expected float64
	}{
		{"fee paid", -0.01, 0.01},
		{"rebate", 0.01, -0.01},
		{"no fee", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, err := e.spotOrderDetail(&SpotOrderDetailResponse{OrderID: 5, Status: SpotOrderStatusFilled, Type: OrderTypeLimit, Side: SideBuy, Fee: tc.fee}, pair)
			require.NoError(t, err, "spotOrderDetail must not error")
			assert.Equal(t, tc.expected, d.Fee, "spotOrderDetail should report a fee paid as positive and a rebate as negative")
			assert.Equal(t, tc.expected < 0, math.Signbit(d.Fee), "spotOrderDetail should not report a negative zero")
		})
	}

	t.Run("average price", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                           string
			status                         SpotOrderStatus
			average, executed, quoteAmount types.Number
			exp                            float64
		}{
			{name: "reported", average: 10.5, executed: 2, quoteAmount: 22, exp: 10.5},
			{name: "left out of a partly executed order", executed: 2, quoteAmount: 21, exp: 10.5},
			{name: "left out, in decimal arithmetic", executed: 0.1, quoteAmount: 0.3, exp: 3},
			{name: "left out, below a billionth", executed: 3, quoteAmount: 6.52e-10, exp: 6.52e-10 / 3},
			{name: "left out of a filled order", status: "FILLED", executed: 3, quoteAmount: 30, exp: 10},
			{name: "left out of an order cancelled part executed", status: "CANCELED", executed: 2, quoteAmount: 21, exp: 10.5},
			{name: "left out, without a cumulative quote", executed: 2},
			{name: "left out of an order with nothing executed"},
			{name: "reported for a pending order with nothing executed", status: "PENDING", average: 0.0005028, quoteAmount: 2.03},
			{name: "reported for an order cancelled with nothing executed", status: "CANCELED", average: 13},
			{name: "reported without a cumulative quote", average: 13, executed: 2, exp: 13},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				d, err := e.spotOrderDetail(&SpotOrderDetailResponse{OrderID: 5, Status: cmp.Or(tc.status, "PARTIALLY_FILLED"), Type: OrderTypeLimit, Side: SideBuy, Price: 9, OriginalQuantity: 3, ExecutedQuantity: tc.executed, CumulativeQuoteQuantity: tc.quoteAmount, AveragePrice: tc.average}, pair)
				require.NoError(t, err, "spotOrderDetail must not error")
				assert.Equal(t, tc.exp, d.AverageExecutedPrice, "spotOrderDetail should take the reported average price, or else the quote quantity over the executed quantity")
			})
		}
		t.Run("executed quantity beyond the decimal backend's precision", func(t *testing.T) {
			t.Parallel()
			var d order.Detail
			assert.NotPanics(t, func() {
				var err error
				d, err = e.spotOrderDetail(&SpotOrderDetailResponse{OrderID: 5, Status: "PARTIALLY_FILLED", Type: OrderTypeLimit, Side: SideBuy, OriginalQuantity: 3, ExecutedQuantity: 1e-20, CumulativeQuoteQuantity: 1e-20}, pair)
				assert.NoError(t, err, "spotOrderDetail should not error")
			}, "spotOrderDetail should not divide by an executed quantity the decimal backend holds as zero")
			assert.Equal(t, averagePrice(1e-20, 1e-20), d.AverageExecutedPrice, "spotOrderDetail should take averagePrice's average")
		})
	})
}

func TestSwapOrderDetail(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter)
	// USDT-M takes a USDC-settled pair too, whose values stay in its own settlement currency
	for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.USDCMarginedFutures} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			o := &SwapOrderResponse{
				Symbol: "BTC-USDC", OrderID: 6, Side: SideBuy, PositionSide: PositionSideLong, Type: OrderTypeLimit, OriginalQuantity: 2, Price: 10,
				ExecutedQuantity: 0.5, AveragePrice: 10, CumulativeQuote: 5, StopPrice: 0, Commission: -0.003779, Status: "PARTIALLY_FILLED",
				Time: types.Time(time.UnixMilli(1)), UpdateTime: types.Time(time.UnixMilli(2)), ClientOrderID: "c6", Leverage: "20X", PostOnly: true,
				ClosePosition: true,
			}
			d, err := e.swapOrderDetail(o, pair, a)
			require.NoError(t, err, "swapOrderDetail must not error")
			assert.Equal(t, order.Detail{
				TimeInForce: order.PostOnly, ReduceOnly: true, Leverage: 20, Price: 10, Amount: 2, AverageExecutedPrice: 10, ExecutedAmount: 0.5,
				RemainingAmount: 1.5, Cost: 5, CostAsset: currency.USDC, Fee: 0.003779, FeeAsset: currency.USDC, Exchange: e.Name, OrderID: "6",
				ClientOrderID: "c6", Type: order.Limit, Side: order.Buy, Status: order.PartiallyFilled, AssetType: a,
				Date: time.UnixMilli(1), LastUpdated: time.UnixMilli(2), Pair: pair, SettlementCurrency: currency.USDC,
			}, d, "swapOrderDetail should convert every value, in the settlement currency and the asset given")
			trailing := &SwapOrderResponse{OrderID: 7, Type: OrderTypeTrailingStopMarket, Side: SideSell, Status: "NEW", Price: 5, ActivationPrice: 100}
			d, err = e.swapOrderDetail(trailing, pair, a)
			require.NoError(t, err, "swapOrderDetail must not error")
			assert.Zero(t, d.Price, "swapOrderDetail should leave a trailing stop's distance out of its price")
			assert.Equal(t, 100.0, d.TriggerPrice, "swapOrderDetail should trigger a trailing stop at its activation price")
			assert.Equal(t, order.TrailingStop, d.Type, "swapOrderDetail should convert a trailing stop")
			o.Status, o.Type, o.Side, o.Leverage = "ODD", "ODD", "ODD", "highX"
			_, err = e.swapOrderDetail(o, pair, a)
			assert.ErrorIs(t, err, order.ErrUnsupportedStatusType, "swapOrderDetail should report a status it cannot convert")
			assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "swapOrderDetail should report a type it cannot convert")
			assert.ErrorIs(t, err, order.ErrSideIsInvalid, "swapOrderDetail should report a side it cannot convert")
			assert.ErrorIs(t, err, errInvalidOrderLeverage, "swapOrderDetail should report a leverage it cannot read")

			for _, tc := range hedgeOrderTests {
				for status, orderType := range map[string]OrderType{"NEW": OrderTypeLimit, "CANCELLED": OrderTypeStopMarket} {
					t.Run("reduce only "+tc.name+" "+status, func(t *testing.T) {
						t.Parallel()
						d, err := e.swapOrderDetail(&SwapOrderResponse{OrderID: 13, Type: orderType, Side: tc.side, PositionSide: tc.positionSide, Status: status}, pair, a)
						require.NoError(t, err, "swapOrderDetail must not error")
						assert.Equalf(t, tc.closes, d.ReduceOnly, "swapOrderDetail should report whether a %s closes a position", tc.name)
					})
				}
			}

			for name, positionSide := range map[string]PositionSide{"in one-way mode": PositionSideBoth, "without a position side": ""} {
				t.Run("marked reduce only "+name, func(t *testing.T) {
					t.Parallel()
					d, err := e.swapOrderDetail(&SwapOrderResponse{OrderID: 14, Type: OrderTypeLimit, Side: SideBuy, PositionSide: positionSide, ReduceOnly: true, Status: "NEW"}, pair, a)
					require.NoError(t, err, "swapOrderDetail must not error")
					assert.True(t, d.ReduceOnly, "swapOrderDetail should report an order marked reduce only")
				})
			}

			for name, marked := range map[string]types.Boolean{"planned reverse": false, "planned reverse marked reduce only": true} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					d, err := e.swapOrderDetail(&SwapOrderResponse{OrderID: 15, Type: "TRIGGER_REVERSE_MARKET", Side: SideSell, PositionSide: PositionSideLong, ReduceOnly: marked, Status: "NEW"}, pair, a)
					require.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "swapOrderDetail must report a type it cannot convert")
					assert.Equal(t, marked.Bool(), d.ReduceOnly, "swapOrderDetail should report an order that opens the other side too as reduce only when BingX marks it, and not otherwise")
				})
			}

			for _, tc := range []struct {
				name string
				read *SwapOrderResponse
				exp  float64
			}{
				// BingX's open orders example
				{"average price with nothing executed", &SwapOrderResponse{OrderID: 9, Type: OrderTypeTakeProfit, Side: SideSell, Status: "NEW", OriginalQuantity: 1098.7, Price: 0.030385, AveragePrice: 0.0295}, 0},
				{"average price once cancelled with nothing executed", &SwapOrderResponse{OrderID: 10, Type: OrderTypeStopMarket, Side: SideSell, Status: "CANCELLED", AveragePrice: 0.0295}, 0},
				{"average price once cancelled after a partial fill", &SwapOrderResponse{OrderID: 12, Type: OrderTypeLimit, Side: SideBuy, Status: "CANCELLED", OriginalQuantity: 3, ExecutedQuantity: 1, AveragePrice: 98}, 98},
				{"average price without a quote total", &SwapOrderResponse{OrderID: 11, Type: OrderTypeLimit, Side: SideBuy, Status: "FILLED", OriginalQuantity: 2, ExecutedQuantity: 2, AveragePrice: 10}, 10},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					d, err := e.swapOrderDetail(tc.read, pair, a)
					require.NoError(t, err, "swapOrderDetail must not error")
					assert.Equal(t, tc.exp, d.AverageExecutedPrice, "swapOrderDetail should give an average price only to an order with something executed")
				})
			}

			for _, tc := range []struct {
				name       string
				commission types.Number
				exp        float64
			}{
				{"fee paid", -0.003779, 0.003779},
				{"rebate", 0.003779, -0.003779},
				{"no fee", 0, 0},
			} {
				for status, executed := range map[string]types.Number{"FILLED": 2, "PARTIALLYFILLED": 1} {
					t.Run(tc.name+" "+status, func(t *testing.T) {
						t.Parallel()
						d, err := e.swapOrderDetail(&SwapOrderResponse{OrderID: 13, Type: OrderTypeLimit, Side: SideBuy, Status: status, OriginalQuantity: 2, ExecutedQuantity: executed, Commission: tc.commission}, pair, a)
						require.NoError(t, err, "swapOrderDetail must not error")
						assert.Equal(t, tc.exp, d.Fee, "swapOrderDetail should report a fee paid as positive and a rebate as negative")
						assert.Equal(t, tc.exp < 0, math.Signbit(d.Fee), "swapOrderDetail should not report a negative zero")
					})
				}
			}

			t.Run("time in force in the order store", func(t *testing.T) {
				t.Parallel()
				for _, tc := range []struct {
					name        string
					stored, exp order.TimeInForce
					read        *SwapOrderResponse
				}{
					{"FOK stop limit order read back untriggered", order.FillOrKill, order.FillOrKill, &SwapOrderResponse{OrderID: 8, Type: OrderTypeStop, Side: SideSell, Status: "PENDING", OriginalQuantity: 2, Price: 99, StopPrice: 100}},
					{"IOC limit order read back cancelled", order.ImmediateOrCancel, order.ImmediateOrCancel, &SwapOrderResponse{OrderID: 8, Type: OrderTypeLimit, Side: SideBuy, Status: "CANCELLED", OriginalQuantity: 2, Price: 10}},
					{"FOK limit order read back filled", order.FillOrKill, order.FillOrKill, &SwapOrderResponse{OrderID: 8, Type: OrderTypeLimit, Side: SideBuy, Status: "FILLED", OriginalQuantity: 2, ExecutedQuantity: 2, Price: 10}},
					{"open limit order read back", order.UnknownTIF, order.GoodTillCancel, &SwapOrderResponse{OrderID: 8, Type: OrderTypeLimit, Side: SideBuy, Status: "NEW", OriginalQuantity: 2, Price: 10}},
				} {
					t.Run(tc.name, func(t *testing.T) {
						t.Parallel()
						read, err := e.swapOrderDetail(tc.read, pair, a)
						require.NoError(t, err, "swapOrderDetail must not error")
						stored := &order.Detail{Exchange: e.Name, OrderID: "8", AssetType: a, Pair: pair, TimeInForce: tc.stored}
						require.NoError(t, stored.UpdateOrderFromDetail(&read), "the order store must take the read")
						assert.Equal(t, tc.exp, stored.TimeInForce, "the order store should keep a time in force the query cannot tell")
					})
				}
			})
		})
	}
}

func TestCoinMarginedOrderDetail(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter)
	o := &CoinMarginedOrderResponse{
		Symbol: "BTC-USD", OrderID: 8, Side: SideSell, PositionSide: "Short", Type: OrderTypeLimit, Quantity: 4, Price: 70000, ExecutedQuantity: 1,
		AveragePrice: 70000, Commission: -0.000002, Status: "Pending", Time: types.Time(time.UnixMilli(1)), UpdateTime: types.Time(time.UnixMilli(2)),
		ClientOrderID: "c8", Leverage: "15X", ReduceOnly: true, TimeInForce: TimeInForceImmediateOrCancel,
	}
	d, err := e.coinMarginedOrderDetail(o, pair)
	require.NoError(t, err, "coinMarginedOrderDetail must not error")
	assert.Equal(t, order.Detail{
		TimeInForce: order.ImmediateOrCancel, ReduceOnly: true, Leverage: 15, Price: 70000, Amount: 4, AverageExecutedPrice: 70000,
		ExecutedAmount: 1, RemainingAmount: 3, Fee: 0.000002, FeeAsset: currency.BTC, Exchange: e.Name, OrderID: "8", ClientOrderID: "c8",
		Type: order.Limit, Side: order.Sell, Status: order.Pending, AssetType: asset.CoinMarginedFutures, Date: time.UnixMilli(1),
		LastUpdated: time.UnixMilli(2), Pair: pair, SettlementCurrency: currency.BTC,
	}, d, "coinMarginedOrderDetail should convert every value, taking the contracts from quantity without origQty")
	o.Quantity, o.OriginalQuantity, o.PostOnly = 0, 5, true
	d, err = e.coinMarginedOrderDetail(o, pair)
	require.NoError(t, err, "coinMarginedOrderDetail must not error")
	assert.Equal(t, 5.0, d.Amount, "coinMarginedOrderDetail should take the contracts from origQty without quantity")
	assert.Equal(t, order.PostOnly, d.TimeInForce, "coinMarginedOrderDetail should read a post only order")
	o.Status, o.Type, o.Side, o.TimeInForce, o.Leverage = "ODD", "ODD", "ODD", "GTX", "highX"
	_, err = e.coinMarginedOrderDetail(o, pair)
	assert.ErrorIs(t, err, order.ErrUnsupportedStatusType, "coinMarginedOrderDetail should report a status it cannot convert")
	assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "coinMarginedOrderDetail should report a type it cannot convert")
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "coinMarginedOrderDetail should report a side it cannot convert")
	assert.ErrorIs(t, err, order.ErrInvalidTimeInForce, "coinMarginedOrderDetail should report a time in force it cannot convert")
	assert.ErrorIs(t, err, errInvalidOrderLeverage, "coinMarginedOrderDetail should report a leverage it cannot read")

	for _, tc := range hedgeOrderTests {
		for status, orderType := range map[string]OrderType{"NEW": OrderTypeLimit, "Filled": OrderTypeMarket} {
			t.Run("reduce only "+tc.name+" "+status, func(t *testing.T) {
				t.Parallel()
				d, err := e.coinMarginedOrderDetail(&CoinMarginedOrderResponse{OrderID: 9, Type: orderType, Side: tc.side, PositionSide: string(tc.positionSide), Status: status}, pair)
				require.NoError(t, err, "coinMarginedOrderDetail must not error")
				assert.Equalf(t, tc.closes, d.ReduceOnly, "coinMarginedOrderDetail should report whether a %s closes a position", tc.name)
			})
		}
	}

	for name, positionSide := range map[string]string{"in one-way mode": "BOTH", "without a position side": ""} {
		t.Run("marked reduce only "+name, func(t *testing.T) {
			t.Parallel()
			d, err := e.coinMarginedOrderDetail(&CoinMarginedOrderResponse{OrderID: 9, Type: OrderTypeLimit, Side: SideBuy, PositionSide: positionSide, ReduceOnly: true, Status: "NEW"}, pair)
			require.NoError(t, err, "coinMarginedOrderDetail must not error")
			assert.True(t, d.ReduceOnly, "coinMarginedOrderDetail should report an order marked reduce only")
		})
	}

	for name, marked := range map[string]types.Boolean{"planned reverse": false, "planned reverse marked reduce only": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, err := e.coinMarginedOrderDetail(&CoinMarginedOrderResponse{OrderID: 9, Type: "TRIGGER_REVERSE_MARKET", Side: SideSell, PositionSide: "LONG", ReduceOnly: marked, Status: "NEW"}, pair)
			require.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "coinMarginedOrderDetail must report a type it cannot convert")
			assert.Equal(t, marked.Bool(), d.ReduceOnly, "coinMarginedOrderDetail should report an order that opens the other side too as reduce only when BingX marks it, and not otherwise")
		})
	}

	t.Run("contracts", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                        string
			orderType                   OrderType
			status                      string
			quantity                    float64
			original, executed          types.Number
			amount, filled, outstanding float64
		}{
			// BingX's order history example, read as 46 contracts of 100 USD
			{name: "value filled", orderType: OrderTypeMarket, status: "Filled", quantity: 46, original: 4600, executed: 4600, amount: 46, filled: 46},
			{name: "value partly filled", orderType: OrderTypeLimit, status: "Cancelled", quantity: 25, original: 2500, executed: 700, amount: 25, filled: 7, outstanding: 18},
			{name: "value partly filled and still open", orderType: OrderTypeLimit, status: "PARTIALLY_FILLED", quantity: 200, original: 20000, executed: 100, amount: 200, filled: 1, outstanding: 199},
			{name: "value a float64 cannot scale exactly", orderType: OrderTypeLimit, status: "PARTIALLY_FILLED", quantity: 3, original: 2.1, executed: 0.7, amount: 3, filled: 1, outstanding: 2},
			{name: "origQty in contracts", orderType: OrderTypeLimit, status: "PARTIALLY_FILLED", quantity: 46, original: 46, executed: 15, amount: 46, filled: 15, outstanding: 31},
			{name: "no origQty", orderType: OrderTypeLimit, status: "PARTIALLY_FILLED", quantity: 46, executed: 15, amount: 46, filled: 15, outstanding: 31},
			{name: "no quantity", orderType: OrderTypeLimit, status: "PARTIALLY_FILLED", original: 46, executed: 15, amount: 46, filled: 15, outstanding: 31},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				d, err := e.coinMarginedOrderDetail(&CoinMarginedOrderResponse{
					OrderID: 9, Side: SideSell, Type: tc.orderType, Status: tc.status, Quantity: tc.quantity, OriginalQuantity: tc.original, ExecutedQuantity: tc.executed,
				}, pair)
				require.NoError(t, err, "coinMarginedOrderDetail must not error")
				assert.Equal(t, tc.amount, d.Amount, "coinMarginedOrderDetail should count the order's contracts")
				assert.Equal(t, tc.filled, d.ExecutedAmount, "coinMarginedOrderDetail should count the contracts filled")
				assert.Equal(t, tc.outstanding, d.RemainingAmount, "coinMarginedOrderDetail should count the contracts left")
			})
		}
		t.Run("origQty beyond the decimal backend's precision", func(t *testing.T) {
			t.Parallel()
			assert.NotPanics(t, func() {
				d, err := e.coinMarginedOrderDetail(&CoinMarginedOrderResponse{OrderID: 9, Side: SideSell, Type: OrderTypeLimit, Status: "PENDING", Quantity: 46, OriginalQuantity: 1e-20}, pair)
				assert.NoError(t, err, "coinMarginedOrderDetail should not error")
				assert.Equal(t, 46.0, d.Amount, "coinMarginedOrderDetail should count the order's contracts")
				assert.Zero(t, d.ExecutedAmount, "coinMarginedOrderDetail should count no contracts filled")
			}, "coinMarginedOrderDetail should not divide by an origQty the decimal backend holds as zero")
		})
	})

	t.Run("fee and average price", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                                    string
			original, executed, average, commission types.Number
			fee, averagePrice                       float64
		}{
			{name: "fee paid", executed: 2, average: 70000, commission: -0.000002, fee: 0.000002, averagePrice: 70000},
			{name: "rebate", executed: 2, average: 70000, commission: 0.000002, fee: -0.000002, averagePrice: 70000},
			{name: "average price with nothing executed", average: 70000},
			{name: "average price with nothing executed of an origQty", original: 400, average: 70000},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				d, err := e.coinMarginedOrderDetail(&CoinMarginedOrderResponse{
					OrderID: 9, Side: SideSell, Type: OrderTypeLimit, Status: "PARTIALLY_FILLED", Quantity: 4, OriginalQuantity: tc.original, ExecutedQuantity: tc.executed, AveragePrice: tc.average, Commission: tc.commission,
				}, pair)
				require.NoError(t, err, "coinMarginedOrderDetail must not error")
				assert.Equal(t, tc.fee, d.Fee, "coinMarginedOrderDetail should report a fee paid as positive and a rebate as negative")
				assert.Equal(t, tc.fee < 0, math.Signbit(d.Fee), "coinMarginedOrderDetail should not report a negative zero")
				assert.Equal(t, tc.averagePrice, d.AverageExecutedPrice, "coinMarginedOrderDetail should give an average price only to an order with something executed")
			})
		}
	})
}

func TestAppendListedOrder(t *testing.T) {
	t.Parallel()
	ex, _ := wrapperTestServer(t, map[string][]string{})
	convert := func(pair currency.Pair) (order.Detail, error) {
		return order.Detail{OrderID: "1", Pair: pair}, nil
	}
	requested := currency.NewPairWithDelimiter("XRP", "USDT", currency.DashDelimiter)
	orders := ex.appendListedOrder(nil, asset.Spot, "1", requested, "ETH-USDT", convert)
	require.Len(t, orders, 1, "appendListedOrder must add the order")
	assert.Equal(t, requested, orders[0].Pair, "appendListedOrder should keep the pair requested")
	orders = ex.appendListedOrder(orders, asset.Spot, "2", currency.EMPTYPAIR, "GPT-OLD-USDT", convert)
	require.Len(t, orders, 2, "appendListedOrder must add the order")
	assert.Equal(t, "GPT-OLD-USDT", orders[1].Pair.String(), "appendListedOrder should take the pair the symbol names")
	orders = ex.appendListedOrder(orders, asset.Spot, "3", currency.EMPTYPAIR, "NODASH", convert)
	assert.Len(t, orders, 2, "appendListedOrder should leave out an order whose symbol cannot be read")
	orders = ex.appendListedOrder(orders, asset.Spot, "4", requested, "XRP-USDT", func(pair currency.Pair) (order.Detail, error) {
		return order.Detail{OrderID: "4", Pair: pair}, order.ErrUnsupportedStatusType
	})
	require.Len(t, orders, 3, "appendListedOrder must keep an order with a value it cannot convert")
	assert.Equal(t, "4", orders[2].OrderID, "appendListedOrder should keep the order's other values")
}

func TestListingPairs(t *testing.T) {
	t.Parallel()
	pair := currency.NewBTCUSDT()
	assert.Equal(t, currency.Pairs{pair}, listingPairs(currency.Pairs{pair}), "listingPairs should request the one pair asked for")
	assert.Equal(t, currency.Pairs{currency.EMPTYPAIR}, listingPairs(nil), "listingPairs should request every symbol when no pair is asked for")
	assert.Equal(t, currency.Pairs{currency.EMPTYPAIR}, listingPairs(currency.Pairs{pair, currency.NewPair(currency.ETH, currency.USDT)}), "listingPairs should request every symbol in one request for several pairs")
}

func TestFilterOrders(t *testing.T) {
	t.Parallel()
	orders := []order.Detail{
		{OrderID: "1", Side: order.Buy, Type: order.Limit},
		{OrderID: "2", Side: order.Sell, Type: order.StopLimit},
		{OrderID: "3", Side: order.Buy, Type: order.StopMarket},
		{OrderID: "4", Side: order.Sell, Type: order.TakeProfit},
		{OrderID: "5", Side: order.Buy, Type: order.TakeProfitMarket},
		{OrderID: "6", Side: order.Sell, Type: order.TrailingStop},
		{OrderID: "7"},
	}
	for _, tc := range []struct {
		name      string
		side      order.Side
		orderType order.Type
		exp       []string
	}{
		{"any", order.AnySide, order.AnyType, []string{"1", "2", "3", "4", "5", "6", "7"}},
		{"buy", order.Buy, order.AnyType, []string{"1", "3", "5", "7"}},
		{"bid", order.Bid, order.AnyType, []string{"1", "3", "5", "7"}},
		{"long", order.Long, order.AnyType, []string{"1", "3", "5", "7"}},
		{"sell", order.Sell, order.AnyType, []string{"2", "4", "6", "7"}},
		{"ask", order.Ask, order.AnyType, []string{"2", "4", "6", "7"}},
		{"short", order.Short, order.AnyType, []string{"2", "4", "6", "7"}},
		{"close position", order.ClosePosition, order.AnyType, []string{"7"}},
		{"limit", order.AnySide, order.Limit, []string{"1", "7"}},
		{"market", order.AnySide, order.Market, []string{"7"}},
		{"stop", order.AnySide, order.Stop, []string{"2", "3", "7"}},
		{"stop limit", order.AnySide, order.StopLimit, []string{"2", "7"}},
		{"stop market", order.AnySide, order.StopMarket, []string{"3", "7"}},
		{"take profit", order.AnySide, order.TakeProfit, []string{"4", "5", "7"}},
		{"take profit market", order.AnySide, order.TakeProfitMarket, []string{"5", "7"}},
		{"ask stop", order.Ask, order.Stop, []string{"2", "7"}},
		{"bid take profit", order.Bid, order.TakeProfit, []string{"5", "7"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := []string{}
			req := &order.MultiOrderRequest{Side: tc.side, Type: tc.orderType}
			for _, d := range e.filterOrders(req, orders) {
				got = append(got, d.OrderID)
			}
			assert.Equal(t, tc.exp, got, "filterOrders should match the direction and type requested, and keep orders whose own are unknown")
			assert.Equal(t, &order.MultiOrderRequest{Side: tc.side, Type: tc.orderType}, req, "filterOrders should leave the request as it was")
		})
	}

	t.Run("ask stops of a time range", func(t *testing.T) {
		t.Parallel()
		start := time.UnixMilli(1794000000000)
		inside := order.Detail{OrderID: "9", Side: order.Sell, Type: order.StopLimit, Date: start.Add(time.Minute)}
		dated := []order.Detail{{OrderID: "8", Side: order.Sell, Type: order.StopMarket, Date: start.Add(-time.Minute)}, inside}
		got := e.filterOrders(&order.MultiOrderRequest{Side: order.Ask, Type: order.Stop, StartTime: start, EndTime: start.Add(time.Hour)}, dated)
		assert.Equal(t, order.FilteredOrders{inside}, got, "filterOrders should keep the range's orders with their own side and type")
	})
}

func TestCheckListedOrderType(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[order.Type]error{
		order.AnyType:      nil,
		order.Limit:        nil,
		order.Market:       nil,
		order.Stop:         nil,
		order.TakeProfit:   nil,
		order.TrailingStop: nil,
		order.TWAP:         common.ErrFunctionNotSupported,
		order.OCO:          common.ErrFunctionNotSupported,
	} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, checkListedOrderType(orderType), exp, "checkListedOrderType should refuse only the types BingX lists on endpoints of their own")
		})
	}
}

// testListedSidesAndTypes checks that list, which requests route, takes sides and types as SubmitOrder does for the
// pairs requested, and refuses the types BingX lists on endpoints of their own
func testListedSidesAndTypes(t *testing.T, route string, list func(*Exchange, context.Context, *order.MultiOrderRequest) (order.FilteredOrders, error)) {
	t.Helper()
	listing := `{"code":0,"data":{"orders":[` +
		`{"symbol":"BTC-USDT","orderId":1,"status":"NEW","type":"TAKE_PROFIT","side":"BUY"},` +
		`{"symbol":"ETH-USDT","orderId":2,"status":"NEW","type":"TAKE_PROFIT_MARKET","side":"BUY"},` +
		`{"symbol":"SOL-USDT","orderId":3,"status":"NEW","type":"TAKE_PROFIT","side":"BUY"},` +
		`{"symbol":"BTC-USDT","orderId":4,"status":"NEW","type":"STOP","side":"SELL"},` +
		`{"symbol":"ETH-USDT","orderId":5,"status":"NEW","type":"STOP_MARKET","side":"SELL"},` +
		`{"symbol":"SOL-USDT","orderId":6,"status":"NEW","type":"STOP","side":"SELL"}]}}`
	for _, tc := range []struct {
		side      order.Side
		orderType order.Type
		exp       []string
		err       error
	}{
		{side: order.Long, orderType: order.TakeProfit, exp: []string{"1", "2"}},
		{side: order.Ask, orderType: order.Stop, exp: []string{"4", "5"}},
		{side: order.AnySide, orderType: order.TWAP, err: common.ErrFunctionNotSupported},
		{side: order.AnySide, orderType: order.OCO, err: common.ErrFunctionNotSupported},
	} {
		t.Run(tc.side.String()+" "+tc.orderType.String(), func(t *testing.T) {
			t.Parallel()
			ex, requests := wrapperTestServer(t, map[string][]string{route: {listing}})
			pairs := currency.Pairs{currency.NewBTCUSDT(), currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)}
			orders, err := list(ex, t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Pairs: pairs, Side: tc.side, Type: tc.orderType})
			require.ErrorIs(t, err, tc.err, "the listing must refuse only the types BingX lists on endpoints of their own")
			if tc.err != nil {
				assert.Empty(t, requests(), "the listing should send nothing for a type it refuses")
				return
			}
			got := make([]string, len(orders))
			for i := range orders {
				got[i] = orders[i].OrderID
			}
			assert.Equal(t, tc.exp, got, "the listing should return the requested pairs' orders in the direction and of the type requested")
		})
	}
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetActiveOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetActiveOrders must reject a nil request")
	_, err = e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetActiveOrders must reject an unsupported asset")

	t.Run("recorded", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipTestIfCredentialsUnset(t, ex)
		if !mockTests {
			t.Skip("the recorded orders are documented examples on other pairs")
		}
		for _, tc := range []struct {
			a      asset.Item
			pair   currency.Pair
			prices []float64
		}{
			{asset.Spot, currency.NewPairWithDelimiter("BNB", "USDC", currency.DashDelimiter), []float64{255.27}},
			{asset.USDTMarginedFutures, currency.NewBTCUSDT(), []float64{44459.6, 44454.6}},
			{asset.CoinMarginedFutures, currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter), []float64{44459.6, 44454.6}},
		} {
			// The cases share the exchange, so they run in order
			t.Run(tc.a.String(), func(t *testing.T) {
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Pairs: currency.Pairs{tc.pair}, Side: order.AnySide, Type: order.AnyType})
				require.NoErrorf(t, err, "GetActiveOrders must not error for %s", tc.a)
				if ex.HTTPRecording {
					return
				}
				require.Lenf(t, orders, len(tc.prices), "GetActiveOrders must return every open %s order", tc.a)
				for i, price := range tc.prices {
					assert.Equalf(t, price, orders[i].Price, "GetActiveOrders should convert the %s order", tc.a)
					assert.Equalf(t, tc.pair, orders[i].Pair, "GetActiveOrders should list the %s order under the pair requested", tc.a)
					assert.Equalf(t, order.Pending, orders[i].Status, "GetActiveOrders should convert the %s order's status", tc.a)
				}
			})
		}
	})

	t.Run("every symbol", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/spot/v1/trade/openOrders":  {`{"code":0,"data":{"orders":[{"symbol":"ETH-USDT","orderId":1,"price":"2","origQty":"1","status":"NEW","type":"LIMIT","side":"BUY"},{"symbol":"NODASH","orderId":2,"status":"NEW","type":"LIMIT","side":"BUY"}]}}`, `{"code":100500,"msg":"busy"}`},
			"GET /openApi/swap/v2/trade/openOrders":  {`{"code":100500,"msg":"busy"}`, `{"code":100500,"msg":"busy"}`},
			"GET /openApi/cswap/v1/trade/openOrders": {`{"code":100500,"msg":"busy"}`},
		})
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT(), currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 1, "GetActiveOrders must return the requested pairs' orders")
		assert.Equal(t, "ETH-USDT", orders[0].Pair.String(), "GetActiveOrders should take each order's pair from its symbol")
		assert.Empty(t, requests()[0].params, "GetActiveOrders should list several pairs' orders in one request for every symbol")
		for _, a := range ex.GetAssetTypes(false) {
			// The cases share the exchange and its server, so they run in order
			t.Run(a.String(), func(t *testing.T) {
				_, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
				assert.ErrorIsf(t, err, errAPIResponse, "GetActiveOrders should return the %s request's error", a)
			})
		}
	})

	t.Run("USDT- and USDC-settled orders of every symbol", func(t *testing.T) {
		t.Parallel()
		open := `{"code":0,"data":{"orders":[` +
			`{"symbol":"BTC-USDT","orderId":1,"status":"NEW","type":"LIMIT","side":"BUY"},` +
			`{"symbol":"BTC-USDC","orderId":2,"status":"NEW","type":"LIMIT","side":"BUY"},` +
			`{"symbol":"ETH-USDT","orderId":3,"status":"NEW","type":"LIMIT","side":"SELL"}]}}`
		ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v2/trade/openOrders": {open, open}})
		for _, tc := range []struct {
			a   asset.Item
			exp []string
		}{
			{asset.USDTMarginedFutures, []string{"1 BTC-USDT", "3 ETH-USDT"}},
			{asset.USDCMarginedFutures, []string{"2 BTC-USDC"}},
		} {
			// The cases share the exchange and its server, whose requests are checked below, so they run in order
			t.Run(tc.a.String(), func(t *testing.T) {
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Side: order.AnySide, Type: order.AnyType})
				require.NoErrorf(t, err, "GetActiveOrders must not error for %s", tc.a)
				got := make([]string, len(orders))
				for i := range orders {
					got[i] = orders[i].OrderID + " " + orders[i].Pair.String()
					assert.Equalf(t, tc.a, orders[i].AssetType, "GetActiveOrders should return order %s as %s", orders[i].OrderID, tc.a)
				}
				assert.Equalf(t, tc.exp, got, "GetActiveOrders should return the open orders settled in the %s currency alone", tc.a)
			})
		}
		for _, r := range requests() {
			assert.Empty(t, r.params, "GetActiveOrders should list the open orders of every symbol in one request for any settlement currency")
		}
	})

	t.Run("sides and types", func(t *testing.T) {
		t.Parallel()
		testListedSidesAndTypes(t, "GET /openApi/swap/v2/trade/openOrders", (*Exchange).GetActiveOrders)
	})

	t.Run("request forms", func(t *testing.T) {
		t.Parallel()
		every := `{"code":0,"data":{"orders":[` +
			`{"symbol":"BTC-USDT","orderId":1,"status":"NEW","type":"LIMIT","side":"BUY"},` +
			`{"symbol":"BTC-USDC","orderId":2,"status":"NEW","type":"LIMIT","side":"BUY"},` +
			`{"symbol":"ETH-USDT","orderId":3,"status":"NEW","type":"LIMIT","side":"SELL"},` +
			`{"symbol":"SOL-USDC","orderId":4,"status":"NEW","type":"LIMIT","side":"SELL"}]}}`
		for _, tc := range []struct {
			name  string
			a     asset.Item
			pairs currency.Pairs
			side  order.Side
			reply string
			exp   []string
		}{
			{"USDT-M pair", asset.USDTMarginedFutures, currency.Pairs{testSwapPair}, order.AnySide, `{"code":0,"data":{"orders":[{"symbol":"BTC-USDT","orderId":1,"status":"NEW","type":"LIMIT","side":"BUY"}]}}`, []string{"1 BTC-USDT usdtmarginedfutures"}},
			{"USDC-M pair", asset.USDCMarginedFutures, currency.Pairs{testUSDCMarginedPair}, order.AnySide, `{"code":0,"data":{"orders":[{"symbol":"BTC-USDC","orderId":2,"status":"NEW","type":"LIMIT","side":"BUY"}]}}`, []string{"2 BTC-USDC usdcmarginedfutures"}},
			{"USDC-settled pair as USDT-M", asset.USDTMarginedFutures, currency.Pairs{testUSDCMarginedPair}, order.AnySide, `{"code":0,"data":{"orders":[{"symbol":"BTC-USDC","orderId":2,"status":"NEW","type":"LIMIT","side":"BUY"}]}}`, []string{"2 BTC-USDC usdtmarginedfutures"}},
			{"USDC-M empty pair", asset.USDCMarginedFutures, currency.Pairs{currency.EMPTYPAIR}, order.AnySide, every, []string{"2 BTC-USDC usdcmarginedfutures", "4 SOL-USDC usdcmarginedfutures"}},
			{"USDC-M empty pair list", asset.USDCMarginedFutures, currency.Pairs{}, order.AnySide, every, []string{"2 BTC-USDC usdcmarginedfutures", "4 SOL-USDC usdcmarginedfutures"}},
			{"USDC-M pairs", asset.USDCMarginedFutures, currency.Pairs{testUSDCMarginedPair, currency.NewPairWithDelimiter("ETH", "USDC", currency.DashDelimiter)}, order.AnySide, every, []string{"2 BTC-USDC usdcmarginedfutures"}},
			{"USDC-M sells", asset.USDCMarginedFutures, nil, order.Sell, every, []string{"4 SOL-USDC usdcmarginedfutures"}},
			{"USDT- and USDC-settled pairs as USDT-M", asset.USDTMarginedFutures, currency.Pairs{testSwapPair, testUSDCMarginedPair}, order.AnySide, every, []string{"1 BTC-USDT usdtmarginedfutures", "2 BTC-USDC usdtmarginedfutures"}},
			{"USDC-settled pair twice as USDT-M", asset.USDTMarginedFutures, currency.Pairs{testUSDCMarginedPair, testUSDCMarginedPair}, order.AnySide, every, []string{"2 BTC-USDC usdtmarginedfutures"}},
			{"USDT-settled pairs as USDC-M", asset.USDCMarginedFutures, currency.Pairs{testSwapPair, currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)}, order.AnySide, every, []string{"1 BTC-USDT usdcmarginedfutures", "3 ETH-USDT usdcmarginedfutures"}},
			{"an empty pair before a USDC-settled pair as USDT-M", asset.USDTMarginedFutures, currency.Pairs{currency.EMPTYPAIR, testUSDCMarginedPair}, order.AnySide, every, []string{"2 BTC-USDC usdtmarginedfutures"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v2/trade/openOrders": {tc.reply}})
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Pairs: tc.pairs, Side: tc.side, Type: order.AnyType})
				require.NoError(t, err, "GetActiveOrders must not error")
				got := make([]string, len(orders))
				for i := range orders {
					got[i] = orders[i].OrderID + " " + orders[i].Pair.String() + " " + orders[i].AssetType.String()
				}
				assert.Equal(t, tc.exp, got, "GetActiveOrders should return the open orders of the requested asset, pairs and side, as the requested asset")
			})
		}
	})

	t.Run("pairs in each asset's stored format", func(t *testing.T) {
		t.Parallel()
		slash := func(base, quote currency.Code) currency.Pair {
			return currency.NewPairWithDelimiter(base.String(), quote.String(), "/")
		}
		for _, tc := range []struct {
			a      asset.Item
			route  string
			symbol string
			pair   currency.Pair
		}{
			{asset.Spot, "GET /openApi/spot/v1/trade/openOrders", "ETH-USDT", slash(currency.ETH, currency.USDT)},
			{asset.USDTMarginedFutures, "GET /openApi/swap/v2/trade/openOrders", "ETH-USDT", slash(currency.ETH, currency.USDT)},
			{asset.USDCMarginedFutures, "GET /openApi/swap/v2/trade/openOrders", "BTC-USDC", slash(currency.BTC, currency.USDC)},
			{asset.CoinMarginedFutures, "GET /openApi/cswap/v1/trade/openOrders", "BTC-USD", slash(currency.BTC, currency.USD)},
		} {
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				ex, _ := wrapperTestServer(t, map[string][]string{tc.route: {`{"code":0,"data":{"orders":[{"symbol":"` + tc.symbol + `","orderId":1,"status":"NEW","type":"LIMIT","side":"BUY"}]}}`}})
				storeSlashFormat(t, ex, tc.a, tc.pair)
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Side: order.AnySide, Type: order.AnyType})
				require.NoErrorf(t, err, "GetActiveOrders must not error for %s", tc.a)
				require.Lenf(t, orders, 1, "GetActiveOrders must return the %s order", tc.a)
				assert.Equalf(t, tc.pair.String(), orders[0].Pair.String(), "GetActiveOrders should return the %s order under the pair %s stores", tc.a, tc.a)
			})
		}
	})

	t.Run("USDC-settled pairs as USDT-M in USDT-M's format", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v2/trade/openOrders": {`{"code":0,"data":{"orders":[{"symbol":"BTC-USDC","orderId":2,"status":"NEW","type":"LIMIT","side":"BUY"}]}}`}})
		storeSlashFormat(t, ex, asset.USDCMarginedFutures, currency.NewPairWithDelimiter("BTC", "USDC", "/"))
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDCMarginedPair, currency.NewPairWithDelimiter("ETH", "USDC", currency.DashDelimiter)}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 1, "GetActiveOrders must return the requested pair's open order")
		assert.Equal(t, "BTC-USDC", orders[0].Pair.String(), "GetActiveOrders should return a pair requested as USDT-M in USDT-M's format, not in the format USDC-M stores")
	})

	t.Run("spot order without an average price", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{
			"GET /openApi/spot/v1/trade/openOrders": {`{"code":0,"data":{"orders":[{"symbol":"BNB-USDC","orderId":1735930294290081280,"price":"255.27","StopPrice":"0","origQty":"0.16261","executedQty":"0.1","cummulativeQuoteQty":"25.53","status":"PARTIALLY_FILLED","type":"LIMIT","side":"SELL","time":1702713008841,"updateTime":1702713008841,"origQuoteOrderQty":"0","fee":0}]}}`},
		})
		pair := currency.NewPairWithDelimiter("BNB", "USDC", currency.DashDelimiter)
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{pair}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error")
		require.Len(t, orders, 1, "GetActiveOrders must return the open order")
		assert.Equal(t, 255.3, orders[0].AverageExecutedPrice, "GetActiveOrders should average a partly executed spot order listed without an average price over its executed quantity")
	})
}

func TestActiveOrders(t *testing.T) {
	t.Parallel()
	open := `{"code":0,"data":{"orders":[` +
		`{"symbol":"BTC-USDT","orderId":1,"status":"NEW","type":"LIMIT","side":"BUY"},` +
		`{"symbol":"BTC-USDC","orderId":2,"status":"NEW","type":"LIMIT","side":"BUY"}]}}`
	for a, orderID := range map[asset.Item]string{asset.USDTMarginedFutures: "1", asset.USDCMarginedFutures: "2"} {
		t.Run("every "+a.String()+" symbol", func(t *testing.T) {
			t.Parallel()
			ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v2/trade/openOrders": {open}})
			orders, err := ex.activeOrders(t.Context(), a, nil)
			require.NoError(t, err, "activeOrders must not error")
			require.Len(t, orders, 1, "activeOrders must keep the orders of the asset's symbols alone")
			assert.Equal(t, orderID, orders[0].OrderID, "activeOrders should keep the order of the asset's symbol")
			assert.Equal(t, a, orders[0].AssetType, "activeOrders should return the order as the asset")
			assert.Empty(t, requests()[0].params, "activeOrders should list the open orders of every symbol in one request")
		})
	}
	t.Run("credentials in the context", func(t *testing.T) {
		t.Parallel()
		for a, pair := range map[asset.Item]currency.Pair{asset.Spot: testSpotPair, asset.USDTMarginedFutures: testSwapPair, asset.USDCMarginedFutures: testUSDCMarginedPair, asset.CoinMarginedFutures: testCoinMarginedPair} {
			for name, pairs := range map[string]currency.Pairs{"every symbol": nil, "one pair": {pair}, "several pairs": {pair, currency.NewPair(currency.ETH, pair.Quote)}} {
				t.Run(a.String()+" "+name, func(t *testing.T) {
					t.Parallel()
					none := `{"code":0,"data":{"orders":[]}}`
					ex, requests := wrapperTestServer(t, map[string][]string{
						"GET /openApi/spot/v1/trade/openOrders":  {none},
						"GET /openApi/swap/v2/trade/openOrders":  {none},
						"GET /openApi/cswap/v1/trade/openOrders": {none},
					})
					_, err := ex.activeOrders(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "context-key", Secret: testAPISecret}), a, pairs)
					require.NoErrorf(t, err, "activeOrders must not error for %s", a)
					got := requests()
					require.Lenf(t, got, 1, "activeOrders must list the %s orders in one request", a)
					assert.Equalf(t, "context-key", got[0].apiKey, "activeOrders should list the %s orders of the account of the context's credentials", a)
				})
			}
		}
	})

	t.Run("several pairs", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v2/trade/openOrders": {open}})
		orders, err := ex.activeOrders(t.Context(), asset.USDCMarginedFutures, currency.Pairs{testUSDCMarginedPair, currency.NewPairWithDelimiter("ETH", "USDC", currency.DashDelimiter)})
		require.NoError(t, err, "activeOrders must not error")
		assert.Len(t, orders, 2, "activeOrders should leave the caller to narrow several pairs' orders")
		got := requests()
		require.Len(t, got, 1, "activeOrders must list several pairs' open orders in one request")
		assert.Empty(t, got[0].params, "activeOrders should list the open orders of every symbol for several pairs")
	})

	for _, tc := range []struct {
		name string
		// usdtMarginedDisabled disables USDT-M, whose product's connection streams USDC-M's account events either way
		usdtMarginedDisabled bool
	}{
		{"requested pair", false},
		{"requested pair with USDC-M enabled alone", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, requests := wrapperTestServer(t, map[string][]string{
				"GET /openApi/swap/v2/trade/openOrders": {`{"code":0,"data":{"orders":[{"symbol":"BTC-USDC","orderId":2,"status":"PARTIALLY_FILLED","type":"LIMIT","side":"BUY","origQty":"1","executedQty":"0.5","commission":"-0.01"}]}}`},
			})
			if tc.usdtMarginedDisabled {
				require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDTMarginedFutures, false), "SetAssetEnabled must not error")
			}
			orders, err := ex.activeOrders(t.Context(), asset.USDCMarginedFutures, currency.Pairs{currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter)})
			require.NoError(t, err, "activeOrders must not error")
			require.Len(t, orders, 1, "activeOrders must return the pair's open order")
			assert.Equal(t, asset.USDCMarginedFutures, orders[0].AssetType, "activeOrders should return a requested pair's orders as the requested asset")
			assert.Equal(t, url.Values{"symbol": {"BTC-USDC"}}, requests()[0].params, "activeOrders should list the requested pair's open orders")
		})
	}

	for name, pairs := range map[string]currency.Pairs{
		"coin-M order waiting for its trigger":                  nil,
		"requested pair's coin-M order waiting for its trigger": {currency.NewPairWithDelimiter("SOL", "USD", currency.DashDelimiter)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// BingX's open orders example, beside two limit orders
			ex, _ := wrapperTestServer(t, map[string][]string{
				"GET /openApi/cswap/v1/trade/openOrders": {`{"code":0,"data":{"orders":[
					{"symbol":"SOL-USD","orderId":"1800000000000000001","side":"BUY","type":"STOP_MARKET","quantity":20,"origQty":"","price":"0","executedQty":"","stopPrice":"55.8","status":"","time":1797411019448,"updateTime":0,"leverage":"4","timeInForce":"Unknown"},
					{"symbol":"SOL-USD","orderId":"1800000000000000002","side":"BUY","type":"LIMIT","quantity":20,"origQty":"20","price":"55","executedQty":"5","status":"PARTIALLY_FILLED","timeInForce":"GTC"},
					{"symbol":"SOL-USD","orderId":"1800000000000000003","side":"BUY","type":"LIMIT","quantity":20,"origQty":"20","price":"54","executedQty":"0","status":"NEW","timeInForce":"GTC"}]}}`},
			})
			orders, err := ex.activeOrders(t.Context(), asset.CoinMarginedFutures, pairs)
			require.NoError(t, err, "activeOrders must not error")
			require.Len(t, orders, 3, "activeOrders must return every order")
			assert.Equal(t, []order.Status{order.Pending, order.PartiallyFilled, order.New}, []order.Status{orders[0].Status, orders[1].Status, orders[2].Status}, "activeOrders should return a listed order without a status as open, and any other with its own")
			assert.True(t, orders[0].IsActive(), "the order waiting for its trigger should be active")
			assert.Equal(t, order.UnknownTIF, orders[0].TimeInForce, "the time in force of the order waiting for its trigger should be unknown")
		})
	}

	t.Run("coin-M orders of other types without a status", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{
			"GET /openApi/cswap/v1/trade/openOrders": {`{"code":0,"data":{"orders":[{"symbol":"SOL-USD","orderId":4,"side":"BUY","type":"STOP","quantity":20,"price":"55","stopPrice":"55.8","status":""},{"symbol":"SOL-USD","orderId":5,"side":"SELL","type":"TAKE_PROFIT_MARKET","quantity":20,"stopPrice":"60"}]}}`},
		})
		orders, err := ex.activeOrders(t.Context(), asset.CoinMarginedFutures, nil)
		require.NoError(t, err, "activeOrders must not error")
		require.Len(t, orders, 2, "activeOrders must return every order")
		assert.Equal(t, []order.Status{order.Pending, order.Pending}, []order.Status{orders[0].Status, orders[1].Status}, "activeOrders should return a listed order without a status as open, whatever its type")
	})
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderHistory(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetOrderHistory must reject a nil request")
	now := time.Now()
	_, err = e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, StartTime: now, EndTime: now.Add(-time.Hour)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetOrderHistory must reject a start after its end")
	_, err = e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, FromOrderID: "x"})
	require.ErrorIs(t, err, errInvalidOrderID, "GetOrderHistory must reject an invalid order ID")
	_, err = e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderHistory must reject an unsupported asset")

	t.Run("recorded", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperTestExchange(t)
		sharedtestvalues.SkipTestIfCredentialsUnset(t, ex)
		if !mockTests {
			t.Skip("the recorded orders are documented examples in past windows")
		}
		swch := currency.NewPairWithDelimiter("SWCH", "USDT", currency.DashDelimiter)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{swch}, Side: order.AnySide, Type: order.AnyType, StartTime: time.UnixMilli(1702720925417), EndTime: time.UnixMilli(1702721825418)})
		require.NoError(t, err, "GetOrderHistory must not error")
		if !ex.HTTPRecording {
			require.Len(t, orders, 1, "GetOrderHistory must return the spot order")
			assert.Equal(t, order.Detail{
				Price: 0.8548, Amount: 5.9, AverageExecutedPrice: 0.8881, ExecutedAmount: 1.1, RemainingAmount: 4.8, Cost: 0.9402800000000001,
				CostAsset: currency.USDT, Exchange: ex.Name, OrderID: "1735966927102231300", Type: order.Limit, Side: order.Sell, Status: order.Cancelled,
				AssetType: asset.Spot, Date: time.UnixMilli(1702721743000), LastUpdated: time.UnixMilli(1702721743000), Pair: swch,
			}, orders[0], "GetOrderHistory should convert the spot order")
		}
		// The recorded perpetual orders fall outside the documented windows, so they are filtered out
		for _, tc := range []struct {
			a    asset.Item
			pair currency.Pair
		}{
			{asset.USDCMarginedFutures, currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter)},
			{asset.USDTMarginedFutures, currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter)},
			{asset.CoinMarginedFutures, currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter)},
		} {
			// The cases share the exchange, so they run in order
			t.Run(tc.a.String()+" "+tc.pair.String(), func(t *testing.T) {
				orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Pairs: currency.Pairs{tc.pair}, Side: order.AnySide, Type: order.AnyType, StartTime: time.UnixMilli(1785503625603), EndTime: time.UnixMilli(1786021625603)})
				require.NoErrorf(t, err, "GetOrderHistory must not error for %s", tc.a)
				if !ex.HTTPRecording {
					assert.Emptyf(t, orders, "GetOrderHistory should filter out %s orders outside the window", tc.a)
				}
			})
		}
	})

	t.Run("windows", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/spot/v1/trade/historyOrders": {`{"code":0,"data":{"orders":[{"symbol":"BTC-USDT","orderId":3,"status":"FILLED","type":"LIMIT","side":"BUY","time":1700000000000}]}}`, `{"code":0,"data":{"orders":[]}}`},
			"GET /openApi/swap/v2/trade/allOrders":     {`{"code":100500,"msg":"busy"}`},
		})
		start := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSDT()}, Side: order.AnySide, Type: order.AnyType, StartTime: start})
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.Empty(t, orders, "GetOrderHistory should filter out orders before the window")
		got := requests()
		require.Len(t, got, 1, "GetOrderHistory must request the window")
		assert.Equal(t, wrapperMilliseconds(start), got[0].params.Get("startTime"), "GetOrderHistory should start the window at the request's start")
		assert.NotEmpty(t, got[0].params.Get("endTime"), "GetOrderHistory should end a window without an end now")
		_, err = ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, FromOrderID: "3"})
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.Equal(t, url.Values{"orderId": {"3"}, "pageIndex": {"1"}, "pageSize": {"100"}}, requests()[1].params, "GetOrderHistory should page every symbol's orders from the order ID")
		_, err = ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType})
		assert.ErrorIs(t, err, errAPIResponse, "GetOrderHistory should return a request's error")
	})

	t.Run("sides and types", func(t *testing.T) {
		t.Parallel()
		testListedSidesAndTypes(t, "GET /openApi/swap/v2/trade/allOrders", (*Exchange).GetOrderHistory)
	})

	t.Run("coin-M from an order ID", func(t *testing.T) {
		t.Parallel()
		// BingX holds 2500 orders, one a minute, numbered with IDs a float64 cannot tell apart
		const held, baseID int64 = 2500, 1970374651259388000
		first := time.Now().Add(-48 * time.Hour).Truncate(time.Millisecond)
		dated := func(n int64) time.Time { return first.Add(time.Duration(n) * time.Minute) }
		for _, tc := range []struct {
			name                 string
			from                 int64 // the order FromOrderID names
			start, end           time.Time
			everySymbol          bool
			expFirst, expLast    int64
			windowed, incomplete bool
		}{
			{name: "less than a page", from: 1501, start: dated(1), expFirst: 1502, expLast: held},
			{name: "a page", from: 1500, start: dated(1), expFirst: 1501, expLast: held, windowed: true},
			{name: "more than a page", from: 100, start: dated(50), expFirst: 101, expLast: held, windowed: true},
			{name: "more than a page of every symbol", from: 100, start: dated(50), everySymbol: true, expFirst: 101, expLast: held, windowed: true},
			{name: "more than a page, up to an end", from: 100, start: dated(50), end: dated(2400), expFirst: 101, expLast: 2400, windowed: true},
			{name: "more than a page, from a start after the order", from: 100, start: dated(300), expFirst: 300, expLast: held, windowed: true},
			{name: "more than a page without a start", from: 100, incomplete: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var queries []url.Values
				// As BingX documents it: up to 1000 orders after an ID, newest first, or in a time range, listed likewise here
				ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
					query := r.URL.Query()
					mu.Lock()
					queries = append(queries, query)
					received := len(queries)
					mu.Unlock()
					if !assert.LessOrEqual(t, received, 20, "GetOrderHistory should stop requesting orders") {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					bound := func(key string, unset int64) int64 {
						if !query.Has(key) {
							return unset
						}
						v, err := strconv.ParseInt(query.Get(key), 10, 64)
						assert.NoErrorf(t, err, "%s should be an integer", key)
						return v
					}
					afterID, from, to := bound("orderId", 0), bound("startTime", 0), bound("endTime", math.MaxInt64)
					var listed []string
					for n := held; n > 0 && len(listed) < perpetualOrderHistoryLimit; n-- {
						if at := dated(n).UnixMilli(); baseID+n > afterID && at >= from && at <= to {
							listed = append(listed, fmt.Sprintf(`{"symbol":"BTC-USD","orderId":%d,"status":"FILLED","type":"LIMIT","side":"BUY","time":%d}`, baseID+n, at))
						}
					}
					_, _ = io.WriteString(w, `{"code":0,"data":{"orders":[`+strings.Join(listed, ",")+`]}}`)
				})
				req := &order.MultiOrderRequest{AssetType: asset.CoinMarginedFutures, Side: order.AnySide, Type: order.AnyType, FromOrderID: strconv.FormatInt(baseID+tc.from, 10), StartTime: tc.start, EndTime: tc.end}
				var symbol []string
				if !tc.everySymbol {
					req.Pairs, symbol = currency.Pairs{currency.NewBTCUSD()}, []string{"BTC-USD"}
				}
				orders, err := ex.GetOrderHistory(t.Context(), req)
				mu.Lock()
				defer mu.Unlock()
				require.NotEmpty(t, queries, "GetOrderHistory must ask for the orders")
				for _, query := range queries {
					assert.Equal(t, symbol, query["symbol"], "GetOrderHistory should name the requested pair's symbol, or none for every symbol")
				}
				assert.Equal(t, req.FromOrderID, queries[0].Get("orderId"), "GetOrderHistory should ask for the orders after the ID first")
				if assert.Equal(t, tc.windowed, len(queries) > 1, "GetOrderHistory should read the window only once the orders after the ID fill a page") && tc.windowed {
					assert.Equal(t, wrapperMilliseconds(tc.start), queries[1].Get("startTime"), "GetOrderHistory should start the window at the request's start")
				}
				if tc.incomplete {
					require.ErrorIs(t, err, errOrderHistoryTruncated, "GetOrderHistory must report the history truncated without a start")
					return
				}
				require.NoError(t, err, "GetOrderHistory must not error")
				got := make([]string, len(orders))
				for i := range orders {
					got[i] = orders[i].OrderID
				}
				slices.Sort(got)
				exp := make([]string, 0, tc.expLast-tc.expFirst+1)
				for n := tc.expFirst; n <= tc.expLast; n++ {
					exp = append(exp, strconv.FormatInt(baseID+n, 10))
				}
				assert.Equal(t, exp, got, "GetOrderHistory should return each of the window's orders after the ID once")
			})
		}
	})

	for _, tc := range []struct {
		name, fromID string
		pairs        currency.Pairs
		exp          []string
	}{
		{"one pair", "2", currency.Pairs{currency.NewBTCUSD()}, []string{"3", "4"}},
		{"every symbol", "2", nil, []string{"3", "4"}},
		{"before the window", "1", currency.Pairs{currency.NewBTCUSD()}, []string{"2", "3", "4"}},
	} {
		t.Run("coin-M from an order ID over a week old, "+tc.name, func(t *testing.T) {
			t.Parallel()
			const day = 24 * time.Hour
			now := time.Now().Truncate(time.Millisecond)
			// The server applies BingX's default of the last seven days to every request without times, as its page may mean
			ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				from, to := wrapperMilliseconds(now.Add(-7*day)), wrapperMilliseconds(now)
				if query.Has("startTime") {
					from, to = query.Get("startTime"), query.Get("endTime")
				}
				var listed []string
				for i, at := range []time.Time{now.Add(-day), now.Add(-9 * day), now.Add(-10 * day), now.Add(-12 * day)} {
					id, placed := strconv.Itoa(4-i), wrapperMilliseconds(at)
					if id > query.Get("orderId") && placed >= from && placed <= to {
						listed = append(listed, `{"symbol":"BTC-USD","orderId":`+id+`,"status":"FILLED","type":"LIMIT","side":"BUY","time":`+placed+`}`)
					}
				}
				_, _ = io.WriteString(w, `{"code":0,"data":{"orders":[`+strings.Join(listed, ",")+`]}}`)
			})
			orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.CoinMarginedFutures, Pairs: tc.pairs, Side: order.AnySide, Type: order.AnyType, FromOrderID: tc.fromID, StartTime: now.Add(-11 * day)})
			require.NoError(t, err, "GetOrderHistory must not error")
			ids := make([]string, len(orders))
			for i := range orders {
				ids[i] = orders[i].OrderID
			}
			assert.ElementsMatch(t, tc.exp, ids, "GetOrderHistory should return only the orders after the ID in the window, those over seven days old included")
		})
	}

	t.Run("USDC-settled error after an empty USDT-settled listing", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/allOrders": {`{"code":0,"data":{"orders":[]}}`, `{"code":100500,"msg":"busy"}`},
		})
		_, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Pairs: currency.Pairs{testSwapPair, testUSDCMarginedPair}, Side: order.AnySide, Type: order.AnyType})
		assert.ErrorIs(t, err, errAPIResponse, "GetOrderHistory should return a later settlement currency's error after an empty listing")
		got := requests()
		require.Len(t, got, 2, "GetOrderHistory must list each settlement currency after an empty listing")
		assert.Equal(t, url.Values{"currency": {"USDT"}, "limit": {"1000"}}, got[0].params, "GetOrderHistory should list USDT-settled orders first")
		assert.Equal(t, url.Values{"currency": {"USDC"}, "limit": {"1000"}}, got[1].params, "GetOrderHistory should list USDC-settled orders after an empty USDT-settled listing")
	})

	t.Run("every symbol's perpetual orders", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			a          asset.Item
			settlement string
		}{
			{asset.USDTMarginedFutures, "USDT"},
			{asset.USDCMarginedFutures, "USDC"},
		} {
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v2/trade/allOrders": {`{"code":0,"data":{"orders":[]}}`, `{"code":100500,"msg":"busy"}`}})
				_, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Side: order.AnySide, Type: order.AnyType})
				require.NoErrorf(t, err, "GetOrderHistory must not error for %s", tc.a)
				got := requests()
				require.Lenf(t, got, 1, "GetOrderHistory must request the %s orders once", tc.a)
				assert.Equalf(t, url.Values{"currency": {tc.settlement}, "limit": {"1000"}}, got[0].params, "GetOrderHistory should list the %s-settled orders of every symbol for %s", tc.settlement, tc.a)
				_, err = ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Side: order.AnySide, Type: order.AnyType})
				assert.ErrorIsf(t, err, errAPIResponse, "GetOrderHistory should return the %s request's error", tc.a)
			})
		}
	})

	t.Run("several pairs", func(t *testing.T) {
		t.Parallel()
		ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)
		ethUSDC := currency.NewPairWithDelimiter("ETH", "USDC", currency.DashDelimiter)
		start := time.UnixMilli(1700000000000)
		end := start.Add(time.Hour)
		// listing returns a listing of every symbol's orders in one settlement currency, an order of each symbol, numbered
		// from first and created within the hour from start
		listing := func(first int, symbols ...string) string {
			orders := make([]string, len(symbols))
			for i, symbol := range symbols {
				orders[i] = `{"symbol":"` + symbol + `","orderId":` + strconv.Itoa(first+i) + `,"status":"FILLED","type":"LIMIT","side":"BUY","time":` + wrapperMilliseconds(start.Add(time.Minute)) + `}`
			}
			return `{"code":0,"data":{"orders":[` + strings.Join(orders, ",") + `]}}`
		}
		listings := map[string]string{"USDT": listing(1, "BTC-USDT", "ETH-USDT", "SOL-USDT"), "USDC": listing(4, "BTC-USDC", "ETH-USDC")}
		for _, tc := range []struct {
			name        string
			a           asset.Item
			pairs       currency.Pairs
			fromOrderID string
			window      bool
			settlements []string
			exp         []string
		}{
			{name: "USDT- and USDC-settled pairs as USDT-M", a: asset.USDTMarginedFutures, pairs: currency.Pairs{testSwapPair, testUSDCMarginedPair}, settlements: []string{"USDT", "USDC"}, exp: []string{"1 BTC-USDT usdtmarginedfutures", "4 BTC-USDC usdtmarginedfutures"}},
			{name: "USDC-settled pairs as USDC-M", a: asset.USDCMarginedFutures, pairs: currency.Pairs{testUSDCMarginedPair, ethUSDC}, settlements: []string{"USDC"}, exp: []string{"4 BTC-USDC usdcmarginedfutures", "5 ETH-USDC usdcmarginedfutures"}},
			{name: "a USDC-settled pair twice as USDT-M", a: asset.USDTMarginedFutures, pairs: currency.Pairs{testUSDCMarginedPair, testUSDCMarginedPair}, settlements: []string{"USDC"}, exp: []string{"4 BTC-USDC usdtmarginedfutures"}},
			{name: "USDC-settled pairs in upper and lower case as USDT-M", a: asset.USDTMarginedFutures, pairs: currency.Pairs{ethUSDC, currency.NewPairWithDelimiter("btc", "usdc", currency.DashDelimiter)}, settlements: []string{"USDC"}, exp: []string{"4 BTC-USDC usdtmarginedfutures", "5 ETH-USDC usdtmarginedfutures"}},
			{name: "USDC-settled pairs in lower and upper case as USDT-M", a: asset.USDTMarginedFutures, pairs: currency.Pairs{currency.NewPairWithDelimiter("btc", "usdc", currency.DashDelimiter), ethUSDC}, settlements: []string{"USDC"}, exp: []string{"4 BTC-USDC usdtmarginedfutures", "5 ETH-USDC usdtmarginedfutures"}},
			{name: "USDT-, USDC- and again USDT-settled pairs", a: asset.USDTMarginedFutures, pairs: currency.Pairs{testSwapPair, testUSDCMarginedPair, ethUSDT}, settlements: []string{"USDT", "USDC"}, exp: []string{"1 BTC-USDT usdtmarginedfutures", "2 ETH-USDT usdtmarginedfutures", "4 BTC-USDC usdtmarginedfutures"}},
			{name: "a USDT-settled pair twice before a USDC-settled pair", a: asset.USDTMarginedFutures, pairs: currency.Pairs{testSwapPair, testSwapPair, testUSDCMarginedPair}, settlements: []string{"USDT", "USDC"}, exp: []string{"1 BTC-USDT usdtmarginedfutures", "4 BTC-USDC usdtmarginedfutures"}},
			{name: "a USDT-settled pair and a pair without a quote", a: asset.USDTMarginedFutures, pairs: currency.Pairs{testSwapPair, {Base: currency.BTC}}, settlements: []string{"USDT"}, exp: []string{"1 BTC-USDT usdtmarginedfutures"}},
			{name: "USDT- and USDC-settled pairs from an order ID", a: asset.USDTMarginedFutures, pairs: currency.Pairs{testSwapPair, testUSDCMarginedPair}, fromOrderID: "1", settlements: []string{"USDT", "USDC"}, exp: []string{"1 BTC-USDT usdtmarginedfutures", "4 BTC-USDC usdtmarginedfutures"}},
			{name: "USDT- and USDC-settled pairs in a window", a: asset.USDTMarginedFutures, pairs: currency.Pairs{testSwapPair, testUSDCMarginedPair}, window: true, settlements: []string{"USDT", "USDC"}, exp: []string{"1 BTC-USDT usdtmarginedfutures", "4 BTC-USDC usdtmarginedfutures"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				replies := make([]string, len(tc.settlements))
				for i, settlement := range tc.settlements {
					replies[i] = listings[settlement]
				}
				ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v2/trade/allOrders": replies})
				req := &order.MultiOrderRequest{AssetType: tc.a, Pairs: slices.Clone(tc.pairs), Side: order.AnySide, Type: order.AnyType, FromOrderID: tc.fromOrderID}
				if tc.window {
					req.StartTime, req.EndTime = start, end
				}
				orders, err := ex.GetOrderHistory(t.Context(), req)
				require.NoError(t, err, "GetOrderHistory must not error")
				got := make([]string, len(orders))
				for i := range orders {
					got[i] = orders[i].OrderID + " " + orders[i].Pair.String() + " " + orders[i].AssetType.String()
				}
				assert.Equal(t, tc.exp, got, "GetOrderHistory should return each requested pair's orders once, as the requested asset")
				for i := range orders {
					assert.Equalf(t, ex.Name, orders[i].Exchange, "GetOrderHistory should return order %s as the exchange's", orders[i].OrderID)
					assert.Equalf(t, order.Filled, orders[i].Status, "GetOrderHistory should keep order %s's status", orders[i].OrderID)
					assert.Equalf(t, order.Buy, orders[i].Side, "GetOrderHistory should keep order %s's side", orders[i].OrderID)
					assert.Equalf(t, order.Limit, orders[i].Type, "GetOrderHistory should keep order %s's type", orders[i].OrderID)
					assert.Equalf(t, start.Add(time.Minute).UnixMilli(), orders[i].Date.UnixMilli(), "GetOrderHistory should keep order %s's creation time", orders[i].OrderID)
				}
				assert.Equal(t, tc.pairs, req.Pairs, "GetOrderHistory should leave the requested pairs as given")
				requested := requests()
				require.Len(t, requested, len(tc.settlements), "GetOrderHistory must list every symbol's orders once for each requested pair's settlement currency")
				for i, settlement := range tc.settlements {
					exp := url.Values{"currency": {settlement}, "limit": {"1000"}}
					switch {
					case tc.fromOrderID != "":
						exp.Set("orderId", tc.fromOrderID)
					case tc.window:
						exp.Set("startTime", wrapperMilliseconds(start))
						exp.Set("endTime", wrapperMilliseconds(end))
					}
					assert.Equalf(t, exp, requested[i].params, "GetOrderHistory should list the %s-settled orders of every symbol", settlement)
				}
			})
		}
	})

	t.Run("orders outside the window", func(t *testing.T) {
		t.Parallel()
		// An end past its millisecond, as time.Now gives, where BingX dates orders to the millisecond, and recent enough
		// for coin-M orders after an ID to be read by the ID alone
		end := time.Now().Add(-2 * time.Hour).Truncate(time.Second).Add(400*time.Millisecond + 500*time.Microsecond)
		// listedTimes returns an order's creation and update times, the update half an hour later
		listedTimes := func(at time.Time) (created, updated string) {
			return strconv.FormatInt(at.UnixMilli(), 10), strconv.FormatInt(at.Add(30*time.Minute).UnixMilli(), 10)
		}
		perpetual := func(symbol string) func(id string, at time.Time) string {
			return func(id string, at time.Time) string {
				created, updated := listedTimes(at)
				return `{"symbol":"` + symbol + `","orderId":` + id + `,"side":"BUY","positionSide":"LONG","type":"LIMIT","origQty":"1","price":"10","executedQty":"1","avgPrice":"10","cumQuote":"10","status":"FILLED","time":` + created + `,"updateTime":` + updated + `}`
			}
		}
		for _, product := range []struct {
			a      asset.Item
			pair   currency.Pair
			route  string
			listed func(id string, at time.Time) string
		}{
			{
				a: asset.Spot, pair: currency.NewBTCUSDT(), route: "GET /openApi/spot/v1/trade/historyOrders",
				listed: func(id string, at time.Time) string {
					created, updated := listedTimes(at)
					return `{"symbol":"BTC-USDT","orderId":` + id + `,"price":"10","origQty":"1","executedQty":"1","cummulativeQuoteQty":"10","status":"FILLED","type":"LIMIT","side":"BUY","time":` + created + `,"updateTime":` + updated + `}`
				},
			},
			{a: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), route: "GET /openApi/swap/v2/trade/allOrders", listed: perpetual("BTC-USDT")},
			{a: asset.USDCMarginedFutures, pair: currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter), route: "GET /openApi/swap/v2/trade/allOrders", listed: perpetual("BTC-USDC")},
			{a: asset.CoinMarginedFutures, pair: currency.NewBTCUSD(), route: "GET /openApi/cswap/v1/trade/orderHistory", listed: perpetual("BTC-USD")},
		} {
			for _, tc := range []struct {
				name        string
				start, end  time.Time
				fromOrderID string
				exp         []string
				ranged      bool // whether the request sends the range
			}{
				{name: "end alone", end: end, exp: []string{"1", "2"}},
				{name: "end alone, on a millisecond", end: end.Truncate(time.Millisecond), exp: []string{"1", "2"}},
				{name: "Unix epoch start, from an order ID", start: time.Unix(0, 0), end: end, fromOrderID: "1", exp: []string{"1", "2"}},
				{name: "full range, from an order ID", start: end.Add(-2 * time.Hour), end: end, fromOrderID: "1", exp: []string{"1", "2"}},
				{name: "Unix epoch end alone", end: time.Unix(0, 0), exp: []string{"1", "2", "3", "4", "5"}},
				{name: "Unix epoch end alone, in UTC", end: time.Unix(0, 0).UTC(), exp: []string{"1", "2", "3", "4", "5"}},
				{name: "end alone, a nanosecond after the Unix epoch", end: time.Unix(0, 1), exp: []string{}},
				{name: "Unix epoch start alone", start: time.Unix(0, 0), exp: []string{"1", "2", "3", "4", "5"}},
				{name: "Unix epoch start alone, in UTC", start: time.Unix(0, 0).UTC(), exp: []string{"1", "2", "3", "4", "5"}},
				{name: "Unix epoch start and an end", start: time.Unix(0, 0), end: end, exp: []string{"1", "2"}},
				{name: "Unix epoch start and end", start: time.Unix(0, 0), end: time.Unix(0, 0), exp: []string{"1", "2", "3", "4", "5"}},
				{name: "start and a Unix epoch end, from an order ID", start: end.Add(-30 * time.Minute), end: time.Unix(0, 0), fromOrderID: "1", exp: []string{"2", "3", "4", "5"}},
				{name: "start on an order's millisecond, from an order ID", start: end.Truncate(time.Millisecond), fromOrderID: "1", exp: []string{"2", "3", "4", "5"}},
				{name: "start later in an order's millisecond, from an order ID", start: end, fromOrderID: "1", exp: []string{"2", "3", "4", "5"}},
				{name: "start a millisecond after an order, from an order ID", start: end.Add(time.Millisecond), fromOrderID: "1", exp: []string{"3", "4", "5"}},
				{name: "start and end within a second, from an order ID", start: end.Add(time.Millisecond), end: end.Add(time.Second - time.Millisecond), fromOrderID: "1", exp: []string{"3"}},
				{name: "start a millisecond after an order, and an end", start: end.Add(time.Millisecond), end: end.Add(time.Second), exp: []string{"3", "4"}, ranged: true},
			} {
				t.Run(product.a.String()+" "+tc.name, func(t *testing.T) {
					t.Parallel()
					var listed []string
					exp := []string{}
					for i, at := range []time.Time{end.Add(-time.Hour), end, end.Add(time.Millisecond), end.Add(time.Second), end.Add(time.Hour)} {
						id := strconv.Itoa(i + 1)
						if id == tc.fromOrderID && product.a != asset.Spot {
							// BingX lists an order ID's own order for spot alone
							continue
						}
						listed = append(listed, product.listed(id, at))
						if slices.Contains(tc.exp, id) {
							exp = append(exp, id)
						}
					}
					if product.a == asset.Spot || product.a == asset.CoinMarginedFutures && tc.fromOrderID != "" {
						// BingX lists these newest first
						slices.Reverse(listed)
					}
					ex, requests := wrapperTestServer(t, map[string][]string{product.route: {`{"code":0,"data":{"orders":[` + strings.Join(listed, ",") + `]}}`}})
					req := &order.MultiOrderRequest{AssetType: product.a, Pairs: currency.Pairs{product.pair}, Side: order.AnySide, Type: order.AnyType, StartTime: tc.start, EndTime: tc.end, FromOrderID: tc.fromOrderID}
					orders, err := ex.GetOrderHistory(t.Context(), req)
					require.NoError(t, err, "GetOrderHistory must not error")
					assert.Equal(t, tc.start, req.StartTime, "GetOrderHistory should leave the request's start as given")
					assert.Equal(t, tc.end, req.EndTime, "GetOrderHistory should leave the request's end as given")
					ids := make([]string, len(orders))
					for i := range orders {
						ids[i] = orders[i].OrderID
					}
					slices.Sort(ids)
					assert.Equal(t, exp, ids, "GetOrderHistory should leave out the orders dated outside the window")
					got := requests()
					require.Len(t, got, 1, "GetOrderHistory must request the orders once")
					assert.Equal(t, tc.ranged, got[0].params.Has("startTime"), "GetOrderHistory should send a start only with an end and without an order ID")
					assert.Equal(t, tc.ranged, got[0].params.Has("endTime"), "GetOrderHistory should send an end only with a start and without an order ID")
					assert.Equal(t, tc.fromOrderID, got[0].params.Get("orderId"), "GetOrderHistory should page from the order ID requested")
				})
			}
		}
	})

	t.Run("order without a date", func(t *testing.T) {
		t.Parallel()
		start := time.UnixMilli(1700000000000)
		ex, _ := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/allOrders": {`{"code":0,"data":{"orders":[{"symbol":"BTC-USDT","orderId":2,"status":"FILLED","type":"LIMIT","side":"BUY","time":0}]}}`},
		})
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Pairs: currency.Pairs{testSwapPair}, Side: order.AnySide, Type: order.AnyType, FromOrderID: "1", StartTime: start, EndTime: start.Add(time.Hour)})
		require.NoError(t, err, "GetOrderHistory must not error")
		assert.Len(t, orders, 1, "GetOrderHistory should keep an order whose date does not show that it is outside the window")
	})

	t.Run("start and a Unix epoch end", func(t *testing.T) {
		t.Parallel()
		start := time.Now().Add(-8 * 24 * time.Hour).Truncate(time.Millisecond)
		for _, product := range []struct {
			a       asset.Item
			pair    currency.Pair
			route   string
			windows int
		}{
			{a: asset.Spot, pair: currency.NewBTCUSDT(), route: "GET /openApi/spot/v1/trade/historyOrders", windows: 1},
			{a: asset.USDTMarginedFutures, pair: currency.NewBTCUSDT(), route: "GET /openApi/swap/v2/trade/allOrders", windows: 2},
			{a: asset.CoinMarginedFutures, pair: currency.NewBTCUSD(), route: "GET /openApi/cswap/v1/trade/orderHistory", windows: 2},
		} {
			t.Run(product.a.String(), func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{product.route: slices.Repeat([]string{`{"code":0,"data":{"orders":[]}}`}, product.windows)})
				before := time.Now().UnixMilli()
				_, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: product.a, Pairs: currency.Pairs{product.pair}, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: time.Unix(0, 0)})
				after := time.Now().UnixMilli()
				require.NoError(t, err, "GetOrderHistory must take an end at the Unix epoch as unset")
				got := requests()
				require.Len(t, got, product.windows, "GetOrderHistory must request every window from the start to now")
				assert.Equal(t, wrapperMilliseconds(start), got[0].params.Get("startTime"), "GetOrderHistory should start the first window at the request's start")
				windowEnd, err := strconv.ParseInt(got[len(got)-1].params.Get("endTime"), 10, 64)
				require.NoError(t, err, "the last window's end must be a Unix millisecond time")
				assert.True(t, windowEnd >= before && windowEnd <= after, "GetOrderHistory should end the last window now")
			})
		}
	})
}

func TestWindowedOrders(t *testing.T) {
	t.Parallel()
	start := time.UnixMilli(1700000000000)
	// fetched holds the windows fetched, as milliseconds from start
	var fetched [][2]int64
	offset := func(t time.Time) int64 { return t.Sub(start).Milliseconds() }
	// Each window holds the orders opened in it, one a millisecond up to the sixth, and is cut short beyond three
	fetch := func(from, to time.Time) ([]int, bool, error) {
		fetched = append(fetched, [2]int64{offset(from), offset(to)})
		require.Less(t, len(fetched), 10, "windowedOrders must stop fetching")
		var orders []int
		for ms := offset(from); ms <= offset(to) && ms < 6; ms++ {
			orders = append(orders, int(ms))
		}
		return orders, len(orders) > 3, nil
	}
	idOf := func(o *int) string { return strconv.Itoa(*o) }
	orders, err := windowedOrders(start, start.Add(5*time.Millisecond), 0, fetch, idOf)
	require.NoError(t, err, "windowedOrders must not error")
	assert.ElementsMatch(t, []int{0, 1, 2, 3, 4, 5}, orders, "windowedOrders should collect each order once from halved windows")
	assert.Equal(t, [][2]int64{{0, 5}, {0, 2}, {2, 5}, {2, 3}, {3, 5}}, fetched, "windowedOrders should halve each window that was cut short, sharing the boundary millisecond")

	fetched = nil
	_, err = windowedOrders(start, start.Add(25*time.Hour), 10*time.Hour, func(from, to time.Time) ([]int, bool, error) {
		fetched = append(fetched, [2]int64{offset(from), offset(to)})
		require.Less(t, len(fetched), 10, "windowedOrders must stop fetching")
		return nil, false, nil
	}, idOf)
	require.NoError(t, err, "windowedOrders must not error")
	hour := time.Hour.Milliseconds()
	assert.Equal(t, [][2]int64{{0, 10 * hour}, {10 * hour, 20 * hour}, {20 * hour, 25 * hour}}, fetched, "windowedOrders should split a range into the spans the endpoint takes")

	var calls int
	_, err = windowedOrders(start, start.Add(time.Millisecond), 0, func(time.Time, time.Time) ([]int, bool, error) {
		calls++
		require.Equal(t, 1, calls, "windowedOrders must not split a millisecond")
		return nil, true, nil
	}, idOf)
	assert.ErrorIs(t, err, errOrderHistoryLimit, "windowedOrders should report a millisecond holding more orders than the endpoint returns")
	_, err = windowedOrders(start, start.Add(time.Hour), 0, func(time.Time, time.Time) ([]int, bool, error) { return nil, false, errAPIResponse }, idOf)
	assert.ErrorIs(t, err, errAPIResponse, "windowedOrders should return a window's error")
	_, err = windowedOrders(start, start.Add(25*time.Hour), 10*time.Hour, func(time.Time, time.Time) ([]int, bool, error) { return nil, false, errAPIResponse }, idOf)
	assert.ErrorIs(t, err, errAPIResponse, "windowedOrders should return a span's error")
	calls = 0
	_, err = windowedOrders(start, start.Add(time.Hour), 0, func(time.Time, time.Time) ([]int, bool, error) {
		calls++
		if calls == 1 {
			return nil, true, nil
		}
		return nil, false, errAPIResponse
	}, idOf)
	assert.ErrorIs(t, err, errAPIResponse, "windowedOrders should return a halved window's error")
	calls = 0
	_, err = windowedOrders(start, start.Add(time.Hour), 0, func(time.Time, time.Time) ([]int, bool, error) {
		calls++
		if calls < 3 {
			return nil, calls == 1, nil
		}
		return nil, false, errAPIResponse
	}, idOf)
	assert.ErrorIs(t, err, errAPIResponse, "windowedOrders should return the second half's error")
}

func TestCursorOrders(t *testing.T) {
	t.Parallel()
	idOf := func(o *uint64) uint64 { return *o }
	ids := func(first, last uint64) []uint64 {
		var held []uint64
		for id := first; id <= last; id++ {
			held = append(held, id)
		}
		return held
	}
	for _, tc := range []struct {
		name      string
		inclusive bool
		limit     int
		held      []uint64
		from      uint64
		exp       []uint64
		cursors   []uint64
	}{
		{name: "inclusive cursor", inclusive: true, limit: 3, held: ids(10, 17), from: 10, exp: ids(10, 17), cursors: []uint64{10, 12, 14, 16}},
		{name: "exclusive cursor", limit: 3, held: ids(10, 17), from: 10, exp: ids(11, 17), cursors: []uint64{10, 13, 16}},
		{name: "single remaining order", inclusive: true, limit: 3, held: ids(10, 15), from: 10, exp: ids(10, 15), cursors: []uint64{10, 12, 14}},
		{name: "whole pages", limit: 2, held: ids(1, 5), from: 1, exp: ids(2, 5), cursors: []uint64{1, 3, 5}},
		{name: "no orders", inclusive: true, limit: 3, held: ids(10, 17), from: 20, cursors: []uint64{20}},
		{name: "IDs a float64 cannot tell apart", inclusive: true, limit: 3, held: ids(1970374651259388001, 1970374651259388004), from: 1970374651259388001, exp: ids(1970374651259388001, 1970374651259388004), cursors: []uint64{1970374651259388001, 1970374651259388003}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var cursors []uint64
			orders, err := cursorOrders(tc.from, tc.limit, func(cursor uint64) ([]uint64, error) {
				cursors = append(cursors, cursor)
				require.LessOrEqual(t, len(cursors), 10, "cursorOrders must stop paging")
				var page []uint64
				for _, id := range tc.held {
					if (id > cursor || tc.inclusive && id == cursor) && len(page) < tc.limit {
						page = append(page, id)
					}
				}
				return page, nil
			}, idOf)
			require.NoError(t, err, "cursorOrders must not error")
			assert.Equal(t, tc.exp, orders, "cursorOrders should collect every order from the cursor once, in the order fetched")
			assert.Equal(t, tc.cursors, cursors, "cursorOrders should continue from the highest order ID until a page comes back short")
		})
	}

	t.Run("page leaving the cursor in place", func(t *testing.T) {
		t.Parallel()
		var requests int
		orders, err := cursorOrders(12, 3, func(cursor uint64) ([]uint64, error) {
			requests++
			require.LessOrEqual(t, requests, 10, "cursorOrders must stop paging")
			return []uint64{cursor, cursor - 1, cursor - 2}, nil
		}, idOf)
		require.NoError(t, err, "cursorOrders must not error")
		assert.Equal(t, []uint64{12, 11, 10}, orders, "cursorOrders should keep a page's orders before stopping on its lack of progress")
		assert.Equal(t, 1, requests, "cursorOrders should stop at a page that leaves the cursor where it was")
	})

	t.Run("newest first", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			pages [][]uint64
			exp   []uint64
			err   error
		}{
			{name: "short page", pages: [][]uint64{{14, 13}}, exp: []uint64{14, 13}},
			{name: "full page", pages: [][]uint64{{15, 14, 13}}, err: errOrderHistoryTruncated},
			{name: "short page after a full one oldest first", pages: [][]uint64{{11, 12, 13}, {15, 14}}, exp: []uint64{11, 12, 13, 15, 14}},
			{name: "full page after one oldest first", pages: [][]uint64{{11, 12, 13}, {16, 15, 14}}, err: errOrderHistoryTruncated},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var requests int
				orders, err := cursorOrders(10, 3, func(uint64) ([]uint64, error) {
					require.Less(t, requests, len(tc.pages), "cursorOrders must stop paging")
					requests++
					return tc.pages[requests-1], nil
				}, idOf)
				require.ErrorIs(t, err, tc.err, "cursorOrders must report a full page of the newest orders as truncated, and no other")
				assert.Equal(t, tc.exp, orders, "cursorOrders should collect every page's orders, or none of a truncated history")
				assert.Equal(t, len(tc.pages), requests, "cursorOrders should fetch each page")
			})
		}
	})

	t.Run("error", func(t *testing.T) {
		t.Parallel()
		var requests int
		orders, err := cursorOrders(1, 2, func(cursor uint64) ([]uint64, error) {
			requests++
			require.LessOrEqual(t, requests, 2, "cursorOrders must stop paging")
			if requests == 2 {
				return nil, errAPIResponse
			}
			return []uint64{cursor + 1, cursor + 2}, nil
		}, idOf)
		assert.ErrorIs(t, err, errAPIResponse, "cursorOrders should return a page's error")
		assert.Nil(t, orders, "cursorOrders should return no partial history with an error")
	})
}

func TestEarlierTime(t *testing.T) {
	t.Parallel()
	a, b := time.UnixMilli(1), time.UnixMilli(2)
	assert.Equal(t, a, earlierTime(a, b), "earlierTime should return the first time when it is earlier")
	assert.Equal(t, a, earlierTime(b, a), "earlierTime should return the second time when it is earlier")
}

// wrapperSpotHistoryPage returns a spot order history reply of n orders, numbered from first
func wrapperSpotHistoryPage(first, n int) string {
	return `{"code":0,"data":{"orders":` + wrapperRecordsPage(first, n, func(i int) string {
		return `{"symbol":"BTC-USDT","orderId":` + strconv.Itoa(i+1) + `,"status":"FILLED","type":"LIMIT","side":"BUY"}`
	}) + `}}`
}

func TestSpotOrderPages(t *testing.T) {
	t.Parallel()
	ex, requests := wrapperTestServer(t, map[string][]string{
		"GET /openApi/spot/v1/trade/historyOrders": {wrapperSpotHistoryPage(0, spotOrderHistoryPageSize), wrapperSpotHistoryPage(spotOrderHistoryPageSize, 5), `{"code":100500,"msg":"busy"}`},
	})
	orders, cutShort, err := ex.spotOrderPages(t.Context(), &SpotOrderHistoryRequest{Symbol: currency.NewBTCUSDT()})
	require.NoError(t, err, "spotOrderPages must not error")
	assert.False(t, cutShort, "spotOrderPages should report a query whose last page was not full as whole")
	assert.Len(t, orders, spotOrderHistoryPageSize+5, "spotOrderPages should return every page's orders")
	got := requests()
	require.Len(t, got, 2, "spotOrderPages must request pages until one is not full")
	assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "pageIndex": {"2"}, "pageSize": {"100"}}, got[1].params, "spotOrderPages should request the next page")
	_, _, err = ex.spotOrderPages(t.Context(), &SpotOrderHistoryRequest{})
	assert.ErrorIs(t, err, errAPIResponse, "spotOrderPages should return a page's error")

	t.Run("furthest page", func(t *testing.T) {
		t.Parallel()
		pages := make([]string, spotOrderHistoryPagesPerSpan)
		for i := range pages {
			pages[i] = wrapperSpotHistoryPage(i*spotOrderHistoryPageSize, spotOrderHistoryPageSize)
		}
		ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/spot/v1/trade/historyOrders": pages})
		orders, cutShort, err := ex.spotOrderPages(t.Context(), &SpotOrderHistoryRequest{})
		require.NoError(t, err, "spotOrderPages must not error")
		assert.True(t, cutShort, "spotOrderPages should report a full furthest page as cut short")
		assert.Len(t, orders, spotOrderHistoryMaxPageWindow, "spotOrderPages should return every page's orders")
		assert.Len(t, requests(), spotOrderHistoryPagesPerSpan, "spotOrderPages should stop at the furthest page BingX serves")
	})

	for _, tc := range []struct {
		name          string
		orders, ended int
		// unread counts the orders the others move beyond the furthest page
		unread int
	}{
		{"orders ending between pages", 199, 2, 0},
		{"order ending before a short last page", 150, 1, 0},
		{"page of orders ending between pages", 150, spotOrderHistoryPageSize, 0},
		{"order ending before a full furthest page", spotOrderHistoryMaxPageWindow, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pages, exp := wrapperSpotHistoryShifted(tc.orders, tc.ended)
			exp = exp[:tc.orders-tc.unread]
			ex, _ := wrapperTestServer(t, map[string][]string{"GET /openApi/spot/v1/trade/historyOrders": pages})
			orders, cutShort, err := ex.spotOrderPages(t.Context(), &SpotOrderHistoryRequest{})
			require.NoError(t, err, "spotOrderPages must not error")
			assert.Equal(t, tc.unread > 0, cutShort, "spotOrderPages should report a full furthest page as cut short, whatever it repeats")
			got := make([]string, len(orders))
			for i := range orders {
				got[i] = fmt.Sprintf("%s on page %g", orders[i].OrderID, -orders[i].Fee)
			}
			assert.Equal(t, exp, got, "spotOrderPages should return each order once, as first read")
		})
	}
}

// wrapperSpotHistoryShifted returns the pages BingX sends of a number of spot orders, the last updated first, when
// others end after the first page is read, which moves as many of that page's orders onto the second, and the ID and
// first page of each order. A copy of an order has its page's number, negated, as its fee, to tell the copies apart
func wrapperSpotHistoryShifted(orders, ended int) (pages, firstRead []string) {
	page := func(first int) {
		number := len(pages) + 1
		pages = append(pages, `{"code":0,"data":{"orders":`+wrapperRecordsPage(first, min(spotOrderHistoryPageSize, orders-first), func(i int) string {
			id := 1736012449498000001 - int64(i)
			if i == len(firstRead) {
				firstRead = append(firstRead, fmt.Sprintf("%d on page %d", id, number))
			}
			return fmt.Sprintf(`{"symbol":"BTC-USDT","orderId":%d,"status":"FILLED","type":"LIMIT","side":"BUY","fee":-%d}`, id, number)
		})+`}}`)
	}
	page(0)
	for first := spotOrderHistoryPageSize - ended; first <= orders; first += spotOrderHistoryPageSize {
		page(first)
	}
	return pages, firstRead
}

func TestSpotOrderHistory(t *testing.T) {
	t.Parallel()
	ex, requests := wrapperTestServer(t, map[string][]string{
		"GET /openApi/spot/v1/trade/historyOrders": {wrapperSpotHistoryPage(0, 1), wrapperSpotHistoryPage(1, 1), `{"code":100500,"msg":"busy"}`},
	})
	start := time.UnixMilli(1700000000000)
	orders, err := ex.spotOrderHistory(t.Context(), &order.MultiOrderRequest{StartTime: start, EndTime: start.Add(time.Hour)}, currency.EMPTYPAIR, 0)
	require.NoError(t, err, "spotOrderHistory must not error")
	require.Len(t, orders, 1, "spotOrderHistory must return the order")
	assert.Equal(t, "BTC-USDT", orders[0].Pair.String(), "spotOrderHistory should take the pair from the symbol")
	assert.Equal(t, url.Values{"startTime": {"1700000000000"}, "endTime": {"1700003600000"}, "pageIndex": {"1"}, "pageSize": {"100"}}, requests()[0].params, "spotOrderHistory should request the window")
	_, err = ex.spotOrderHistory(t.Context(), &order.MultiOrderRequest{StartTime: start, EndTime: start.Add(time.Hour)}, currency.NewBTCUSDT(), 7)
	require.NoError(t, err, "spotOrderHistory must not error")
	assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "orderId": {"7"}, "pageIndex": {"1"}, "pageSize": {"100"}}, requests()[1].params, "spotOrderHistory should page from the order ID without the window, which the filter applies")
	_, err = ex.spotOrderHistory(t.Context(), &order.MultiOrderRequest{}, currency.NewBTCUSDT(), 0)
	assert.ErrorIs(t, err, errAPIResponse, "spotOrderHistory should return the request's error")

	t.Run("credentials changed meanwhile", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			req    order.MultiOrderRequest
			pair   currency.Pair
			fromID uint64
		}{
			{name: "most recent orders", pair: currency.NewBTCUSDT()},
			{name: "most recent orders of every symbol"},
			{name: "orders from an order ID", pair: currency.NewBTCUSDT(), fromID: 7},
			{name: "time range", req: order.MultiOrderRequest{StartTime: start, EndTime: start.Add(time.Hour)}, pair: currency.NewBTCUSDT()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testKeepsAccount(t, map[string][]string{
					"GET /openApi/spot/v1/trade/historyOrders": {wrapperCredentialsChange + wrapperSpotHistoryPage(0, spotOrderHistoryPageSize), wrapperSpotHistoryPage(spotOrderHistoryPageSize, 1)},
				}, func(ctx context.Context, ex *Exchange) error {
					_, err := ex.spotOrderHistory(ctx, &tc.req, tc.pair, tc.fromID)
					return err
				})
			})
		}
	})

	t.Run("furthest page", func(t *testing.T) {
		t.Parallel()
		pages := make([]string, 0, 2*spotOrderHistoryPagesPerSpan)
		for range 2 {
			for i := range spotOrderHistoryPagesPerSpan {
				pages = append(pages, wrapperSpotHistoryPage(i*spotOrderHistoryPageSize, spotOrderHistoryPageSize))
			}
		}
		ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/spot/v1/trade/historyOrders": pages})
		orders, err := ex.spotOrderHistory(t.Context(), &order.MultiOrderRequest{}, currency.NewBTCUSDT(), 0)
		require.NoError(t, err, "spotOrderHistory must not error")
		assert.Len(t, orders, spotOrderHistoryMaxPageWindow, "spotOrderHistory should return BingX's most recent orders without an order ID")
		_, err = ex.spotOrderHistory(t.Context(), &order.MultiOrderRequest{}, currency.NewBTCUSDT(), 7)
		assert.ErrorIs(t, err, errOrderHistoryTruncated, "spotOrderHistory should report orders from an order ID beyond the furthest page as truncated")
		assert.Len(t, requests(), 2*spotOrderHistoryPagesPerSpan, "spotOrderHistory should stop at the furthest page BingX serves")
	})

	for name, fromID := range map[string]uint64{"most recent orders": 0, "orders from an order ID": 7} {
		t.Run(name+", others ending between pages", func(t *testing.T) {
			t.Parallel()
			pages, exp := wrapperSpotHistoryShifted(199, 2)
			ex, _ := wrapperTestServer(t, map[string][]string{"GET /openApi/spot/v1/trade/historyOrders": pages})
			orders, err := ex.spotOrderHistory(t.Context(), &order.MultiOrderRequest{}, currency.NewBTCUSDT(), fromID)
			require.NoError(t, err, "spotOrderHistory must not error")
			got := make([]string, len(orders))
			for i := range orders {
				got[i] = fmt.Sprintf("%s on page %g", orders[i].OrderID, orders[i].Fee)
			}
			assert.Equal(t, exp, got, "spotOrderHistory should return each order once, as first read")
		})
	}

	t.Run("orders from an order ID up to a full furthest page, another ending between pages", func(t *testing.T) {
		t.Parallel()
		pages, _ := wrapperSpotHistoryShifted(spotOrderHistoryMaxPageWindow, 1)
		ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/spot/v1/trade/historyOrders": pages})
		orders, err := ex.spotOrderHistory(t.Context(), &order.MultiOrderRequest{}, currency.NewBTCUSDT(), 7)
		require.ErrorIs(t, err, errOrderHistoryTruncated, "spotOrderHistory must report the orders beyond the furthest page, whatever that page repeats")
		assert.Empty(t, orders, "spotOrderHistory should return no part of a truncated history")
		assert.Len(t, requests(), spotOrderHistoryPagesPerSpan, "spotOrderHistory should stop at the furthest page BingX serves")
	})
}

// wrapperPerpetualHistoryPage returns a perpetual order history reply of n orders, numbered from first
func wrapperPerpetualHistoryPage(first, n int, symbol string) string {
	return `{"code":0,"data":{"orders":` + wrapperRecordsPage(first, n, func(i int) string {
		return `{"symbol":"` + symbol + `","orderId":` + strconv.Itoa(i+1) + `,"status":"FILLED","type":"LIMIT","side":"BUY"}`
	}) + `}}`
}

func TestSwapHistorySettlements(t *testing.T) {
	t.Parallel()
	ethUSDC := currency.NewPairWithDelimiter("ETH", "USDC", currency.DashDelimiter)
	for _, tc := range []struct {
		name      string
		a         asset.Item
		pair      currency.Pair
		requested currency.Pairs
		exp       []currency.Code
	}{
		{"pair", asset.USDTMarginedFutures, testUSDCMarginedPair, currency.Pairs{testUSDCMarginedPair}, []currency.Code{currency.USDC}},
		{"pair without a delimiter", asset.USDTMarginedFutures, currency.NewPair(currency.BTC, currency.USDC), nil, []currency.Code{currency.USDC}},
		{"USDT-M without a pair", asset.USDTMarginedFutures, currency.EMPTYPAIR, nil, []currency.Code{currency.USDT}},
		{"USDC-M without a pair", asset.USDCMarginedFutures, currency.EMPTYPAIR, nil, []currency.Code{currency.USDC}},
		{"USDT-M with an empty pair", asset.USDTMarginedFutures, currency.EMPTYPAIR, currency.Pairs{currency.EMPTYPAIR}, []currency.Code{currency.USDT}},
		{"USDT-M with USDT- and USDC-settled pairs", asset.USDTMarginedFutures, currency.EMPTYPAIR, currency.Pairs{testSwapPair, testUSDCMarginedPair, ethUSDC}, []currency.Code{currency.USDT, currency.USDC}},
		{"USDT-M with a USDC-settled pair twice", asset.USDTMarginedFutures, currency.EMPTYPAIR, currency.Pairs{testUSDCMarginedPair, testUSDCMarginedPair}, []currency.Code{currency.USDC}},
		{"USDT-M with USDC-settled pairs in upper and lower case", asset.USDTMarginedFutures, currency.EMPTYPAIR, currency.Pairs{ethUSDC, currency.NewPairWithDelimiter("btc", "usdc", currency.DashDelimiter)}, []currency.Code{currency.USDC}},
		{"USDT-M with USDC-settled pairs in lower and upper case", asset.USDTMarginedFutures, currency.EMPTYPAIR, currency.Pairs{currency.NewPairWithDelimiter("btc", "usdc", currency.DashDelimiter), ethUSDC}, []currency.Code{currency.NewCode("usdc")}},
		{"USDT-M with USDT-, USDC- and again USDT-settled pairs", asset.USDTMarginedFutures, currency.EMPTYPAIR, currency.Pairs{testSwapPair, testUSDCMarginedPair, currency.NewPair(currency.ETH, currency.USDT)}, []currency.Code{currency.USDT, currency.USDC}},
		{"USDT-M with a USDT-settled pair and a pair without a quote", asset.USDTMarginedFutures, currency.EMPTYPAIR, currency.Pairs{testSwapPair, {Base: currency.BTC}}, []currency.Code{currency.USDT}},
		{"USDC-M with pairs without a quote", asset.USDCMarginedFutures, currency.EMPTYPAIR, currency.Pairs{{Base: currency.BTC}, {Base: currency.ETH}}, []currency.Code{currency.USDC}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, swapHistorySettlements(tc.a, tc.pair, tc.requested), "swapHistorySettlements should return each settlement currency the listing asks for once")
		})
	}
}

func TestSwapOrderHistory(t *testing.T) {
	t.Parallel()
	ex, requests := wrapperTestServer(t, map[string][]string{
		"GET /openApi/swap/v2/trade/allOrders": {
			wrapperPerpetualHistoryPage(0, perpetualOrderHistoryLimit, "BTC-USDT"),
			wrapperPerpetualHistoryPage(0, 2, "BTC-USDT"),
			wrapperPerpetualHistoryPage(2, 2, "BTC-USDT"),
			wrapperPerpetualHistoryPage(4, 1, "BTC-USDT"),
			`{"code":100500,"msg":"busy"}`,
		},
	})
	start := time.UnixMilli(1700000000000)
	end := start.Add(perpetualOrderHistorySpan + time.Hour)
	orders, err := ex.swapOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, StartTime: start, EndTime: end}, currency.NewBTCUSDT(), 0)
	require.NoError(t, err, "swapOrderHistory must not error")
	assert.Len(t, orders, 5, "swapOrderHistory should collect each order once from every window")
	got := requests()
	require.Len(t, got, 4, "swapOrderHistory must request each span and halve a full one")
	middle := start.Add(perpetualOrderHistorySpan / 2).Truncate(time.Millisecond)
	assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}, "currency": {"USDT"}, "startTime": {wrapperMilliseconds(start)}, "endTime": {wrapperMilliseconds(start.Add(perpetualOrderHistorySpan))}, "limit": {"1000"}}, got[0].params, "swapOrderHistory should request the first span")
	assert.Equal(t, wrapperMilliseconds(middle), got[1].params.Get("endTime"), "swapOrderHistory should halve a span holding the most orders a request returns")
	assert.Equal(t, wrapperMilliseconds(end), got[3].params.Get("endTime"), "swapOrderHistory should end the last span at the range's end")
	_, err = ex.swapOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures}, currency.NewBTCUSDT(), 0)
	assert.ErrorIs(t, err, errAPIResponse, "swapOrderHistory should return the request's error")

	t.Run("credentials changed meanwhile", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			req     order.MultiOrderRequest
			pair    currency.Pair
			fromID  uint64
			replies []string
		}{
			{name: "USDT-M time range of two windows", req: order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, StartTime: start, EndTime: end}, pair: testSwapPair, replies: []string{wrapperPerpetualHistoryPage(0, 1, "BTC-USDT"), wrapperPerpetualHistoryPage(1, 1, "BTC-USDT")}},
			{name: "USDC-M time range of two windows", req: order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures, StartTime: start, EndTime: end}, pair: testUSDCMarginedPair, replies: []string{wrapperPerpetualHistoryPage(0, 1, "BTC-USDC"), wrapperPerpetualHistoryPage(1, 1, "BTC-USDC")}},
			{name: "time range of two windows for every symbol", req: order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, StartTime: start, EndTime: end}, replies: []string{wrapperPerpetualHistoryPage(0, 1, "BTC-USDT"), wrapperPerpetualHistoryPage(1, 1, "BTC-USDT")}},
			{name: "orders from an order ID", req: order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures}, pair: testUSDCMarginedPair, fromID: 1, replies: []string{wrapperPerpetualHistoryPage(0, perpetualOrderHistoryLimit, "BTC-USDC"), wrapperPerpetualHistoryPage(perpetualOrderHistoryLimit, 1, "BTC-USDC")}},
			{name: "every symbol of two settlements", req: order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Pairs: currency.Pairs{testSwapPair, testUSDCMarginedPair}}, replies: []string{wrapperPerpetualHistoryPage(0, 1, "BTC-USDT"), wrapperPerpetualHistoryPage(1, 1, "BTC-USDC")}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tc.replies[0] = wrapperCredentialsChange + tc.replies[0]
				testKeepsAccount(t, map[string][]string{"GET /openApi/swap/v2/trade/allOrders": tc.replies}, func(ctx context.Context, ex *Exchange) error {
					_, err := ex.swapOrderHistory(ctx, &tc.req, tc.pair, tc.fromID)
					return err
				})
			})
		}
	})

	t.Run("every symbol from an order ID", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			a          asset.Item
			symbol     string
			settlement string
			first      int
			orderID    string
		}{
			{asset.USDTMarginedFutures, "BTC-USDT", "USDT", 0, "1"},
			{asset.USDCMarginedFutures, "BTC-USDC", "USDC", 1, "2"},
		} {
			t.Run(tc.a.String(), func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v2/trade/allOrders": {wrapperPerpetualHistoryPage(tc.first, 1, tc.symbol)}})
				orders, err := ex.swapOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: tc.a}, currency.EMPTYPAIR, 9)
				require.NoErrorf(t, err, "swapOrderHistory must not error for %s", tc.a)
				require.Lenf(t, orders, 1, "swapOrderHistory must return the %s-settled order", tc.settlement)
				assert.Equal(t, tc.orderID, orders[0].OrderID, "swapOrderHistory should return the listed order")
				assert.Equal(t, tc.symbol, orders[0].Pair.String(), "swapOrderHistory should take the pair from the symbol")
				assert.Equalf(t, tc.a, orders[0].AssetType, "swapOrderHistory should return a %s listing's orders as %s", tc.a, tc.a)
				got := requests()
				require.Lenf(t, got, 1, "swapOrderHistory must list the %s orders in one request", tc.a)
				assert.Equalf(t, url.Values{"currency": {tc.settlement}, "orderId": {"9"}, "limit": {"1000"}}, got[0].params, "swapOrderHistory should list %s's %s-settled orders from the order ID", tc.a, tc.settlement)
			})
		}
	})

	t.Run("USDC-settled pair as USDT-M", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v2/trade/allOrders": {wrapperPerpetualHistoryPage(0, 1, "BTC-USDC")}})
		orders, err := ex.swapOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures}, testUSDCMarginedPair, 9)
		require.NoError(t, err, "swapOrderHistory must not error")
		require.Len(t, orders, 1, "swapOrderHistory must return the pair's order")
		assert.Equal(t, asset.USDTMarginedFutures, orders[0].AssetType, "swapOrderHistory should return a requested pair's orders as the requested asset")
		got := requests()
		require.Len(t, got, 1, "swapOrderHistory must list the pair's orders in one request")
		assert.Equal(t, url.Values{"symbol": {"BTC-USDC"}, "currency": {"USDC"}, "orderId": {"9"}, "limit": {"1000"}}, got[0].params, "swapOrderHistory should list a pair's orders in its own settlement currency")
	})

	t.Run("pair in USDC-M's stored format", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v2/trade/allOrders": {wrapperPerpetualHistoryPage(0, 1, "BTC-USDC")}})
		stored := currency.NewPairWithDelimiter("BTC", "USDC", "/")
		storeSlashFormat(t, ex, asset.USDCMarginedFutures, stored)
		orders, err := ex.swapOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures}, currency.EMPTYPAIR, 9)
		require.NoError(t, err, "swapOrderHistory must not error")
		require.Len(t, orders, 1, "swapOrderHistory must return the USDC-settled order")
		assert.Equal(t, stored.String(), orders[0].Pair.String(), "swapOrderHistory should return a USDC-M order under the pair USDC-M stores")
	})

	t.Run("USDC-settled pairs as USDT-M in USDT-M's format", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{"GET /openApi/swap/v2/trade/allOrders": {wrapperPerpetualHistoryPage(0, 1, "BTC-USDC")}})
		storeSlashFormat(t, ex, asset.USDCMarginedFutures, currency.NewPairWithDelimiter("BTC", "USDC", "/"))
		req := &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Pairs: currency.Pairs{testUSDCMarginedPair, currency.NewPairWithDelimiter("ETH", "USDC", currency.DashDelimiter)}}
		orders, err := ex.swapOrderHistory(t.Context(), req, currency.EMPTYPAIR, 9)
		require.NoError(t, err, "swapOrderHistory must not error")
		require.Len(t, orders, 1, "swapOrderHistory must return the USDC-settled order")
		assert.Equal(t, "BTC-USDC", orders[0].Pair.String(), "swapOrderHistory should return a pair requested as USDT-M in USDT-M's format, not in the format USDC-M stores")
	})

	t.Run("from an order ID", func(t *testing.T) {
		t.Parallel()
		// Orders 9 to 1008 fill the first page, and the next, from 1008, repeats it before the last order, 1009
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/allOrders": {
				wrapperPerpetualHistoryPage(8, perpetualOrderHistoryLimit, "BTC-USDT"),
				wrapperPerpetualHistoryPage(1007, 2, "BTC-USDT"),
				wrapperPerpetualHistoryPage(2000, 1, "BTC-USDC"),
				`{"code":100500,"msg":"busy"}`,
			},
		})
		orders, err := ex.swapOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures}, currency.EMPTYPAIR, 9)
		require.NoError(t, err, "swapOrderHistory must not error")
		orderIDs := make([]string, len(orders))
		for i := range orders {
			orderIDs[i] = orders[i].OrderID
		}
		exp := make([]string, 0, perpetualOrderHistoryLimit+1)
		for id := 9; id <= 1009; id++ {
			exp = append(exp, strconv.Itoa(id))
		}
		assert.Equal(t, exp, orderIDs, "swapOrderHistory should collect every order from the order ID once")
		orders, err = ex.swapOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDCMarginedFutures}, currency.EMPTYPAIR, 9)
		require.NoError(t, err, "swapOrderHistory must not error for USDC-M")
		require.Len(t, orders, 1, "swapOrderHistory must return the USDC-settled order")
		assert.Equal(t, "2001", orders[0].OrderID, "swapOrderHistory should collect the USDC-settled order from the order ID")
		got := requests()
		require.Len(t, got, 3, "swapOrderHistory must page each asset's settlement currency until a page comes back short")
		assert.Equal(t, url.Values{"currency": {"USDT"}, "orderId": {"1008"}, "limit": {"1000"}}, got[1].params, "swapOrderHistory should continue from the highest order ID returned")
		assert.Equal(t, url.Values{"currency": {"USDC"}, "orderId": {"9"}, "limit": {"1000"}}, got[2].params, "swapOrderHistory should page USDC-M's USDC-settled orders from the order ID")
		_, err = ex.swapOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures}, currency.NewBTCUSDT(), 9)
		assert.ErrorIs(t, err, errAPIResponse, "swapOrderHistory should return a page's error")
	})

	t.Run("from an order ID in USDT- and USDC-settled pairs", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/swap/v2/trade/allOrders": {
				wrapperPerpetualHistoryPage(8, perpetualOrderHistoryLimit, "BTC-USDT"),
				wrapperPerpetualHistoryPage(1007, 2, "BTC-USDT"),
				wrapperPerpetualHistoryPage(2000, 1, "BTC-USDC"),
			},
		})
		req := &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Pairs: currency.Pairs{testSwapPair, testUSDCMarginedPair}}
		orders, err := ex.swapOrderHistory(t.Context(), req, currency.EMPTYPAIR, 9)
		require.NoError(t, err, "swapOrderHistory must not error")
		orderIDs := make([]string, len(orders))
		for i := range orders {
			orderIDs[i] = orders[i].OrderID
		}
		exp := make([]string, 0, perpetualOrderHistoryLimit+2)
		for id := 9; id <= 1009; id++ {
			exp = append(exp, strconv.Itoa(id))
		}
		exp = append(exp, "2001")
		assert.Equal(t, exp, orderIDs, "swapOrderHistory should collect every order of each settlement currency from the order ID once")
		got := requests()
		require.Len(t, got, 3, "swapOrderHistory must page each settlement currency until a page comes back short")
		for i, params := range []url.Values{
			{"currency": {"USDT"}, "orderId": {"9"}, "limit": {"1000"}},
			{"currency": {"USDT"}, "orderId": {"1008"}, "limit": {"1000"}},
			{"currency": {"USDC"}, "orderId": {"9"}, "limit": {"1000"}},
		} {
			assert.Equalf(t, params, got[i].params, "swapOrderHistory should page each settlement currency from the order ID in request %d", i)
		}
	})
}

func TestCoinMarginedOrderHistory(t *testing.T) {
	t.Parallel()
	ex, requests := wrapperTestServer(t, map[string][]string{
		"GET /openApi/cswap/v1/trade/orderHistory": {wrapperPerpetualHistoryPage(0, 1, "ETH-USD"), wrapperPerpetualHistoryPage(1, 2, "BTC-USD"), `{"code":100500,"msg":"busy"}`},
	})
	orders, err := ex.coinMarginedOrderHistory(t.Context(), &order.MultiOrderRequest{}, currency.EMPTYPAIR, 9)
	require.NoError(t, err, "coinMarginedOrderHistory must not error")
	require.Len(t, orders, 1, "coinMarginedOrderHistory must return the order")
	assert.Equal(t, "ETH-USD", orders[0].Pair.String(), "coinMarginedOrderHistory should take the pair from the symbol")
	assert.Equal(t, url.Values{"orderId": {"9"}, "limit": {"1000"}}, requests()[0].params, "coinMarginedOrderHistory should list every symbol's orders from the order ID")
	start := time.UnixMilli(1700000000000)
	pair := currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter)
	orders, err = ex.coinMarginedOrderHistory(t.Context(), &order.MultiOrderRequest{StartTime: start, EndTime: start.Add(time.Hour)}, pair, 0)
	require.NoError(t, err, "coinMarginedOrderHistory must not error")
	assert.Len(t, orders, 2, "coinMarginedOrderHistory should return the window's orders")
	assert.Equal(t, url.Values{"symbol": {"BTC-USD"}, "startTime": {"1700000000000"}, "endTime": {"1700003600000"}, "limit": {"1000"}}, requests()[1].params, "coinMarginedOrderHistory should request the window")
	_, err = ex.coinMarginedOrderHistory(t.Context(), &order.MultiOrderRequest{}, pair, 0)
	assert.ErrorIs(t, err, errAPIResponse, "coinMarginedOrderHistory should return the request's error")

	t.Run("from an order ID, oldest first", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/cswap/v1/trade/orderHistory": {
				wrapperPerpetualHistoryPage(9, perpetualOrderHistoryLimit, "BTC-USD"),
				wrapperPerpetualHistoryPage(1009, 2, "BTC-USD"),
				`{"code":100500,"msg":"busy"}`,
			},
		})
		orders, err := ex.coinMarginedOrderHistory(t.Context(), &order.MultiOrderRequest{}, pair, 9)
		require.NoError(t, err, "coinMarginedOrderHistory must not error")
		orderIDs := make([]string, len(orders))
		for i := range orders {
			orderIDs[i] = orders[i].OrderID
		}
		exp := make([]string, 0, perpetualOrderHistoryLimit+2)
		for id := 10; id <= 1011; id++ {
			exp = append(exp, strconv.Itoa(id))
		}
		assert.Equal(t, exp, orderIDs, "coinMarginedOrderHistory should collect every order after the order ID once")
		got := requests()
		require.Len(t, got, 2, "coinMarginedOrderHistory must page until a page comes back short")
		assert.Equal(t, url.Values{"symbol": {"BTC-USD"}, "orderId": {"1009"}, "limit": {"1000"}}, got[1].params, "coinMarginedOrderHistory should continue from the highest order ID returned")
		_, err = ex.coinMarginedOrderHistory(t.Context(), &order.MultiOrderRequest{}, pair, 9)
		assert.ErrorIs(t, err, errAPIResponse, "coinMarginedOrderHistory should return a page's error")
	})

	t.Run("from an order ID, newest first", func(t *testing.T) {
		t.Parallel()
		// Orders 11 to 1010 fill the page, leaving out order 10
		newest := `{"code":0,"data":{"orders":` + wrapperRecordsPage(0, perpetualOrderHistoryLimit, func(i int) string {
			return `{"symbol":"BTC-USD","orderId":` + strconv.Itoa(1010-i) + `,"status":"FILLED","type":"LIMIT","side":"BUY"}`
		}) + `}}`
		two := `{"code":0,"data":{"orders":[{"symbol":"BTC-USD","orderId":11,"status":"FILLED","type":"LIMIT","side":"BUY"},{"symbol":"BTC-USD","orderId":10,"status":"FILLED","type":"LIMIT","side":"BUY"}]}}`
		byID := url.Values{"symbol": {"BTC-USD"}, "orderId": {"9"}, "limit": {"1000"}}
		byTime := func(r *order.MultiOrderRequest) url.Values {
			return url.Values{"symbol": {"BTC-USD"}, "startTime": {wrapperMilliseconds(r.StartTime)}, "endTime": {wrapperMilliseconds(r.EndTime)}, "limit": {"1000"}}
		}
		from := func(ago time.Duration) *order.MultiOrderRequest {
			from := time.Now().Add(-ago)
			return &order.MultiOrderRequest{StartTime: from, EndTime: from.Add(time.Hour)}
		}
		ranged, withinAWeek, aWeekAgo := from(2*time.Hour), from(7*24*time.Hour-time.Hour), from(7*24*time.Hour)
		for _, tc := range []struct {
			name     string
			req      *order.MultiOrderRequest
			replies  []string
			requests []url.Values
			exp      []string
			err      error
		}{
			{name: "fewer than a page", req: ranged, replies: []string{two}, requests: []url.Values{byID}, exp: []string{"11", "10"}},
			{name: "a page, with a time range", req: ranged, replies: []string{newest, wrapperPerpetualHistoryPage(0, 12, "BTC-USD")}, requests: []url.Values{byID, byTime(ranged)}, exp: []string{"10", "11", "12"}},
			{name: "a page, with a time range, and the credentials changed meanwhile", req: ranged, replies: []string{wrapperCredentialsChange + newest, wrapperPerpetualHistoryPage(0, 12, "BTC-USD")}, requests: []url.Values{byID, byTime(ranged)}, exp: []string{"10", "11", "12"}},
			{name: "a page, with a time range that fails", req: ranged, replies: []string{newest, `{"code":100500,"msg":"busy"}`}, requests: []url.Values{byID, byTime(ranged)}, err: errAPIResponse},
			{name: "a page, without a time range", req: &order.MultiOrderRequest{}, replies: []string{newest}, requests: []url.Values{byID}, err: errOrderHistoryTruncated},
			{name: "a page, with a start time alone", req: &order.MultiOrderRequest{StartTime: start}, replies: []string{newest}, requests: []url.Values{byID}, err: errOrderHistoryTruncated},
			{name: "a page, with an end time alone", req: &order.MultiOrderRequest{EndTime: start}, replies: []string{newest}, requests: []url.Values{byID}, err: errOrderHistoryTruncated},
			{name: "failed request, with a time range", req: ranged, replies: []string{`{"code":100500,"msg":"busy"}`}, requests: []url.Values{byID}, err: errAPIResponse},
			{name: "time range from less than seven days ago", req: withinAWeek, replies: []string{two}, requests: []url.Values{byID}, exp: []string{"11", "10"}},
			{name: "time range from seven days ago", req: aWeekAgo, replies: []string{wrapperPerpetualHistoryPage(0, 11, "BTC-USD")}, requests: []url.Values{byTime(aWeekAgo)}, exp: []string{"10", "11"}},
			{name: "time range from seven days ago that fails", req: aWeekAgo, replies: []string{`{"code":100500,"msg":"busy"}`}, requests: []url.Values{byTime(aWeekAgo)}, err: errAPIResponse},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, requests := wrapperTestServer(t, map[string][]string{"GET /openApi/cswap/v1/trade/orderHistory": tc.replies})
				orders, err := ex.coinMarginedOrderHistory(t.Context(), tc.req, pair, 9)
				require.ErrorIs(t, err, tc.err, "coinMarginedOrderHistory must return only the errors it cannot read around")
				var orderIDs []string
				for i := range orders {
					orderIDs = append(orderIDs, orders[i].OrderID)
				}
				assert.Equal(t, tc.exp, orderIDs, "coinMarginedOrderHistory should return every order after the order ID")
				var params []url.Values
				for _, r := range requests() {
					params = append(params, r.params)
					assert.Equal(t, testAPIKey, r.apiKey, "coinMarginedOrderHistory should read the orders of the account it started with")
				}
				assert.Equal(t, tc.requests, params, "coinMarginedOrderHistory should read the time range only when it starts seven days ago or earlier, or the orders after the ID fill a page newest first")
			})
		}
	})

	t.Run("time range of two requests, with the credentials changed meanwhile", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, map[string][]string{
			"GET /openApi/cswap/v1/trade/orderHistory": {wrapperCredentialsChange + wrapperPerpetualHistoryPage(0, 1, "BTC-USD"), wrapperPerpetualHistoryPage(1, 1, "BTC-USD")},
		})
		middle, end := start.Add(perpetualOrderHistorySpan), start.Add(8*24*time.Hour)
		orders, err := ex.coinMarginedOrderHistory(t.Context(), &order.MultiOrderRequest{StartTime: start, EndTime: end}, pair, 0)
		require.NoError(t, err, "coinMarginedOrderHistory must not error")
		orderIDs := make([]string, len(orders))
		for i := range orders {
			orderIDs[i] = orders[i].OrderID
		}
		assert.Equal(t, []string{"1", "2"}, orderIDs, "coinMarginedOrderHistory should return both windows' orders")
		got := requests()
		params := make([]url.Values, len(got))
		for i := range got {
			params[i] = got[i].params
			assert.Equal(t, testAPIKey, got[i].apiKey, "coinMarginedOrderHistory should read the orders of the account it started with")
		}
		assert.Equal(t, []url.Values{
			{"symbol": {"BTC-USD"}, "startTime": {wrapperMilliseconds(start)}, "endTime": {wrapperMilliseconds(middle)}, "limit": {"1000"}},
			{"symbol": {"BTC-USD"}, "startTime": {wrapperMilliseconds(middle)}, "endTime": {wrapperMilliseconds(end)}, "limit": {"1000"}},
		}, params, "coinMarginedOrderHistory should read a range over seven days in two windows that meet")
	})

	t.Run("no credentials", func(t *testing.T) {
		t.Parallel()
		ex, requests := wrapperTestServer(t, nil)
		ex.SetCredentials(&accounts.Credentials{})
		_, err := ex.coinMarginedOrderHistory(t.Context(), &order.MultiOrderRequest{}, pair, 9)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "coinMarginedOrderHistory should return the credentials error")
		assert.Empty(t, requests(), "coinMarginedOrderHistory should send nothing without credentials")
	})
}
