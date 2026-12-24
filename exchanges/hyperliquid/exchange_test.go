package hyperliquid

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

const (
	// testBuilderAddress and testValidatorAddress are the placeholder builder and validator of the mock responses
	testBuilderAddress   = "0x0000000000000000000000000000000000000015"
	testValidatorAddress = "0x0000000000000000000000000000000000000016"
	// testPriorityClientOrderID is the client order ID of the mock responses' priority order
	testPriorityClientOrderID = "0x000000000000000000065d27f23d74a0"
	defaultActionResponse     = `{"status":"ok","response":{"type":"default"}}`
	rejectedActionResponse    = `{"status":"err","response":"Insufficient margin to place order."}`
	// unknownOrderRefusal is the refusal Hyperliquid's error responses table gives a cancel of an order the account does
	// not hold (MissingOrder), which the tests look for within a status, as the mock responses end it with the order's
	// asset, and unknownTWAPRefusal the one its docs give a cancel of such a TWAP order
	unknownOrderRefusal = "Order was never placed, already canceled, or filled."
	unknownTWAPRefusal  = "TWAP was never placed, already canceled, or filled."
	// finishedOrderAmendRefusal is the amendment refusal TestModifyOrder's stand-ins answer with, as Hyperliquid's docs
	// give none for an amendment. None of these refusals has been checked live against the IDs the tests name
	finishedOrderAmendRefusal = "Cannot modify canceled or filled order"
	// unusedClientOrderID and secondUnusedClientOrderID are the client order IDs the live amend and cancel tests name,
	// assumed unused
	unusedClientOrderID       = "0x00000000000000000000000000000001"
	secondUnusedClientOrderID = "0x00000000000000000000000000000002"
)

// amendRefusals are the refusals the amend tests accept for an order the account does not hold: the refusal of the
// cancel an amendment starts with, or that of an amendment of a finished order, as Hyperliquid documents none of its own
var amendRefusals = []string{unknownOrderRefusal, finishedOrderAmendRefusal}

// assertRefusedFor checks that each of answers, the status error of each order a method named or the error of a method
// that returns no statuses, holds one of refusals, so that an accepted order or a refusal for another reason fails
func assertRefusedFor(t *testing.T, answers, refusals []string, method string) {
	t.Helper()
	for i, answer := range answers {
		assert.Truef(t, slices.ContainsFunc(refusals, func(refusal string) bool { return strings.Contains(answer, refusal) }), "%s should refuse order %d as one the account does not hold, not accept it or refuse the request: %q", method, i, answer)
	}
}

// unknownOrderReplacement returns the replacement the amend tests send for an order Hyperliquid does not know: a minimal
// BTC buy at half the live mid price, ALO, which Hyperliquid accepts without always place, or a fixed price in the mock
// build, as Hyperliquid refuses a whole amendment priced too far from the market before it looks for the order
func unknownOrderReplacement(t *testing.T) OrderRequest {
	t.Helper()
	replacement := OrderRequest{Asset: 0, IsBuy: true, Price: 42000, Size: 0.001, Limit: &LimitOrderType{TimeInForce: TimeInForceALO}}
	if !mockTests {
		// Hyperliquid's minimum order value is $10
		replacement.Price = livePrice(liveBTCMidPrice(t), 0.5)
		replacement.Size = liveSize(replacement.Price, 11)
	}
	return replacement
}

// newActionServerExchange returns an exchange with the given credentials whose exchange requests are decoded into
// captured and answered with response; info requests receive a user role, or an owned subaccount role for
// testSubAccountAddress, the xyz DEX registry, USDC collateral metadata and the USDC and HYPE spot tokens
func newActionServerExchange(t *testing.T, credentials *accounts.Credentials, captured *SignedActionRequest, response string) *Exchange {
	t.Helper()
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := response
		switch r.URL.Path {
		case "/info":
			var infoRequest InfoRequest
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&infoRequest), "Decoding the info request should not error") {
				return
			}
			switch infoRequest.Type {
			case "userRole":
				body = `{"role":"user"}`
				if infoRequest.User == testSubAccountAddress {
					body = `{"role":"subAccount","data":{"master":"` + testAccountAddress + `"}}`
				}
			case "perpDexs":
				body = `[null,{"name":"xyz"}]`
			case "meta":
				body = `{"universe":[],"collateralToken":0}`
			case "spotMeta":
				body = `{"universe":[],"tokens":[{"name":"USDC","index":0,"tokenId":"0x6d1e7cde53ba9467b783cb7c530ce054"},{"name":"HYPE","index":150,"tokenId":"0x0d01dc56dcaaca66ad901c959b4011ec"}]}`
			default:
				http.Error(w, "unexpected info request "+infoRequest.Type, http.StatusBadRequest)
				return
			}
		case "/exchange":
			// capturedAction clears each action a test reads, so one still here means a second arrived before the test read the first
			assert.Nil(t, captured.Action, "The exchange should receive each action once")
			*captured = SignedActionRequest{}
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(captured), "Decoding the exchange request should not error") {
				return
			}
		default:
			http.Error(w, "unexpected path", http.StatusNotFound)
			return
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	ex.Name = t.Name()
	sharedtestvalues.SetTestCredentials(ex, credentials)
	return ex
}

// signingCredentials returns credentials holding the mock signing account's own key
func signingCredentials() *accounts.Credentials {
	return &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey}
}

// subAccountCredentials returns signing credentials that act for testSubAccountAddress
func subAccountCredentials() *accounts.Credentials {
	return &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey, SubAccount: testSubAccountAddress}
}

// unownedSubAccountCredentials returns signing credentials that act for a subaccount the account does not own, which
// newActionServerExchange reports as a user
func unownedSubAccountCredentials() *accounts.Credentials {
	return &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey, SubAccount: testVaultAddress}
}

// agentCredentials returns credentials holding an API wallet's key, which cannot sign user-signed actions
func agentCredentials() *accounts.Credentials {
	return &accounts.Credentials{Key: testAccountAddress, Secret: testAgentPrivateKey}
}

// capturedAction returns a captured request's action as JSON, and clears it for the next one
func capturedAction(t *testing.T, captured *SignedActionRequest) string {
	t.Helper()
	encoded, err := json.Marshal(captured.Action)
	require.NoError(t, err, "Marshal must not error")
	captured.Action = nil
	return string(encoded)
}

func testRefusedAction(t *testing.T, send func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error) {
	t.Helper()
	t.Run("an expiring action refused", func(t *testing.T) {
		t.Parallel()
		var captured SignedActionRequest
		ex := newActionServerExchange(t, signingCredentials(), &captured, rejectedActionResponse)
		expiresAfter := time.Now().Add(time.Hour)
		assert.ErrorIs(t, send(t.Context(), ex, expiresAfter), errActionResponse, "The action should return Hyperliquid's refusal")
		assert.Equal(t, new(uint64(expiresAfter.UnixMilli())), captured.ExpiresAfter, "The action should send its expiry")
	})
}

// useFixtureNonce makes ex's next nonce mockUserSignedNonce, the one the user-signed action fixtures carry, when ex
// replays fixtures
func useFixtureNonce(ex *Exchange) {
	if mockTests && !ex.HTTPRecording {
		ex.lastNonce.Store(mockUserSignedNonce - 1)
	}
}

// assertUserSignedNonce checks the nonce a user-signed action through ex returned: the recorded one when ex replays
// fixtures
func assertUserSignedNonce(t *testing.T, ex *Exchange, nonce uint64) {
	t.Helper()
	if mockTests && !ex.HTTPRecording {
		assert.Equal(t, uint64(mockUserSignedNonce), nonce, "The action should return the recorded nonce")
		return
	}
	assert.NotZero(t, nonce, "The action should return its nonce")
}

// skipLiveWithoutPrivateKey skips a live test of a signed action when ex's credentials hold no private key, which
// signing needs
func skipLiveWithoutPrivateKey(t *testing.T, ex *Exchange) {
	t.Helper()
	if _, _, err := ex.getSigningCredentials(t.Context()); errors.Is(err, errPrivateKeyRequired) {
		t.Skip("Live signed action tests need a private key in apiCredentials")
	}
}

// skipLiveUnlessAccountSigner skips a live test of a user-signed action unless ex's credentials hold the account's own
// private key and configure no subaccount or vault, as the live tests move the account's own funds and change its own
// settings
func skipLiveUnlessAccountSigner(t *testing.T, ex *Exchange) {
	t.Helper()
	_, err := ex.getAccountSigningCredentials(t.Context())
	if errors.Is(err, errPrivateKeyRequired) || errors.Is(err, errUserSignedMasterRequired) || errors.Is(err, errSubAccountUnsupported) {
		t.Skip("Live user-signed action tests need the account's own private key in apiCredentials, and no subaccount or vault")
	}
	require.NoError(t, err, "getAccountSigningCredentials must not error")
}

// skipLiveWithoutTransferDestination skips a live transfer test unless liveTransferDestination is set, as live
// transfers must reach an address the tester controls
func skipLiveWithoutTransferDestination(t *testing.T) {
	t.Helper()
	if liveTransferDestination == "" {
		t.Skip("Set liveTransferDestination to an address you control to run live transfer tests")
	}
}

// liveAccountAddress returns the account address of ex's credentials
func liveAccountAddress(t *testing.T, ex *Exchange) string {
	t.Helper()
	credentials, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	address, _, err := normaliseAddress(credentials.Key)
	require.NoError(t, err, "normaliseAddress must not error for the live account")
	return address
}

// liveBTCPosition returns the BTC position of the account live trading tests act for, or nil when it has none
func liveBTCPosition(t *testing.T) *Position {
	t.Helper()
	address, err := e.getWatchAddress(t.Context())
	require.NoError(t, err, "getWatchAddress must not error")
	state, err := e.GetClearinghouseState(t.Context(), address, "")
	require.NoError(t, err, "GetClearinghouseState must not error")
	for i := range state.AssetPositions {
		if state.AssetPositions[i].Position.Coin == "BTC" {
			return &state.AssetPositions[i].Position
		}
	}
	return nil
}

// liveBTCMidPrice returns the live BTC mid price, which live order tests price their orders well away from
func liveBTCMidPrice(t *testing.T) float64 {
	t.Helper()
	mids, err := e.GetAllMids(t.Context(), "")
	require.NoError(t, err, "GetAllMids must not error")
	mid := mids["BTC"].Float64()
	require.Positive(t, mid, "The BTC mid price must be positive")
	return mid
}

// livePrice returns a fraction of a BTC price as a whole number of at most five significant figures, which Hyperliquid
// accepts as a BTC price
func livePrice(price, fraction float64) float64 {
	price *= fraction
	step := max(1, math.Pow(10, math.Floor(math.Log10(price))-4))
	return math.Round(price/step) * step
}

// liveSize returns the smallest BTC size, in its five size decimals, worth at least a notional value at a price
func liveSize(price, notional float64) float64 {
	return math.Ceil(notional/price*1e5) / 1e5
}

// newClientOrderID returns a random client order ID, as live orders must not reuse one
func newClientOrderID(t *testing.T) string {
	t.Helper()
	var id [16]byte
	_, err := rand.Read(id[:])
	require.NoError(t, err, "rand.Read must not error")
	return "0x" + hex.EncodeToString(id[:])
}

// newAgentAddress returns the address of a freshly generated private key, which nobody holds once it is discarded
func newAgentAddress(t *testing.T) string {
	t.Helper()
	key, err := secp256k1.GeneratePrivateKey()
	require.NoError(t, err, "GeneratePrivateKey must not error")
	defer key.Zero()
	return privateKeyAddress(key)
}

// liveRestingOrder returns a minimal BTC buy at half the live mid price, which rests without matching, under a fresh
// client order ID that is cancelled when the test ends
func liveRestingOrder(t *testing.T) OrderRequest {
	t.Helper()
	price := livePrice(liveBTCMidPrice(t), 0.5)
	clientOrderID := newClientOrderID(t)
	ctx := context.WithoutCancel(t.Context())
	t.Cleanup(func() {
		// Cancelling an order that has already gone reports a status rather than an error
		_, err := e.CancelOrdersByClientOrderID(ctx, &CancelOrdersByClientOrderIDRequest{Cancels: []CancelByClientOrderIDRequest{{Asset: 0, ClientOrderID: clientOrderID}}})
		assert.NoError(t, err, "CancelOrdersByClientOrderID should cancel the live test order")
	})
	// Hyperliquid's minimum order value is $10
	return OrderRequest{Asset: 0, IsBuy: true, Price: price, Size: liveSize(price, 11), Limit: &LimitOrderType{TimeInForce: TimeInForceALO}, ClientOrderID: clientOrderID}
}

// liveIsolatedOnlyTopUp returns a top-up of the live account's first position on an isolated-only market to its
// current leverage, which leaves its margin as it is, skipping the test when the account has no such position
func liveIsolatedOnlyTopUp(t *testing.T) *TopUpIsolatedOnlyMarginRequest {
	t.Helper()
	address, err := e.getWatchAddress(t.Context())
	require.NoError(t, err, "getWatchAddress must not error")
	state, err := e.GetClearinghouseState(t.Context(), address, "")
	require.NoError(t, err, "GetClearinghouseState must not error")
	metadata, err := e.GetPerpetualMetadata(t.Context(), "")
	require.NoError(t, err, "GetPerpetualMetadata must not error")
	for i := range state.AssetPositions {
		position := &state.AssetPositions[i].Position
		index := slices.IndexFunc(metadata.Universe, func(asset PerpetualAssetMetadata) bool { return asset.Name == position.Coin })
		if index < 0 || position.MarginUsed <= 0 {
			continue
		}
		if asset := &metadata.Universe[index]; asset.MarginMode == "strictIsolated" || asset.MarginMode == "noCross" {
			return &TopUpIsolatedOnlyMarginRequest{Asset: uint64(index), Leverage: math.Round(position.PositionValue.Float64()/position.MarginUsed.Float64()*100) / 100}
		}
	}
	t.Skip("Live TopUpIsolatedOnlyMargin needs a position on an isolated-only market")
	return nil
}

// liveTWAPOrderRequest returns a reduce-only BTC TWAP order worth just over the $100 minimum, on the side that cannot
// reduce the live account's position, so none of its suborders can fill
func liveTWAPOrderRequest(t *testing.T) *TWAPOrderRequest {
	t.Helper()
	var signedSize float64
	if position := liveBTCPosition(t); position != nil {
		signedSize = position.SignedSize.Float64()
	}
	// A reduce-only buy can only reduce a short position, and a reduce-only sell only a long one
	return &TWAPOrderRequest{Asset: 0, IsBuy: signedSize >= 0, Size: liveSize(liveBTCMidPrice(t), 110), ReduceOnly: true, Minutes: 30}
}

// liveApprovedBuilderFee returns an approval of ex's account's first approved builder at its current maximum fee,
// skipping the test when the account has approved none
func liveApprovedBuilderFee(t *testing.T, ex *Exchange) *ApproveBuilderFeeRequest {
	t.Helper()
	account := liveAccountAddress(t, ex)
	builders, err := ex.GetApprovedBuilders(t.Context(), account)
	require.NoError(t, err, "GetApprovedBuilders must not error")
	if len(builders) == 0 {
		t.Skip("Live ApproveBuilderFee approves an approved builder's current maximum fee again, and the live account has approved none")
	}
	maximumFee, err := ex.GetMaxBuilderFee(t.Context(), account, builders[0])
	require.NoError(t, err, "GetMaxBuilderFee must not error")
	return &ApproveBuilderFeeRequest{Builder: builders[0], MaxFee: maximumFee}
}

// liveSettableAbstraction returns ex's account's abstraction mode, skipping the test unless an abstraction action can
// set that mode back
func liveSettableAbstraction(t *testing.T, ex *Exchange) AccountAbstraction {
	t.Helper()
	abstraction, err := ex.GetUserAbstraction(t.Context(), liveAccountAddress(t, ex))
	require.NoError(t, err, "GetUserAbstraction must not error")
	switch abstraction {
	case AccountAbstractionDisabled, AccountAbstractionUnifiedAccount, AccountAbstractionPortfolioMargin:
		return abstraction
	default:
		t.Skipf("Live abstraction tests set the account's current mode back, which an abstraction action cannot set to %s", abstraction)
		return ""
	}
}

// liveOutcomeQuestion returns an active question without settled outcomes, and its first named outcome
func liveOutcomeQuestion(t *testing.T) (question, outcome uint64) {
	t.Helper()
	metadata, err := e.GetOutcomeMetadata(t.Context())
	require.NoError(t, err, "GetOutcomeMetadata must not error")
	for i := range metadata.Questions {
		if q := &metadata.Questions[i]; len(q.NamedOutcomes) != 0 && len(q.SettledNamedOutcomes) == 0 {
			return q.Question, q.NamedOutcomes[0]
		}
	}
	t.Skip("Live outcome tests need an active outcome question")
	return 0, 0
}

//nolint:tparallel // The cases must run in order, before the later PlaceOrders calls
func TestPlaceOrders(t *testing.T) {
	t.Parallel()
	limit := OrderRequest{Asset: 0, IsBuy: true, Price: 85000, Size: 0.001, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}, ClientOrderID: testClientOrderID}
	immediate := OrderRequest{Asset: 0, IsBuy: true, Price: 86000, Size: 0.002, Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}}
	addLiquidity := OrderRequest{Asset: 0, IsBuy: true, Price: 84000, Size: 0.002, Limit: &LimitOrderType{TimeInForce: TimeInForceALO}}
	// Serial, as parallel cases would start only after the PlaceOrders calls below
	for _, tc := range []struct {
		name string
		arg  *PlaceOrdersRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no orders", arg: &PlaceOrdersRequest{}, err: errNoActionItems},
		{name: "unknown grouping", arg: &PlaceOrdersRequest{Orders: []OrderRequest{limit}, Grouping: "other"}, err: errInvalidGrouping},
		{name: "invalid order", arg: &PlaceOrdersRequest{Orders: []OrderRequest{{Price: 1}}}, err: order.ErrAmountIsInvalid},
		{name: "priority rate above the maximum", arg: &PlaceOrdersRequest{Orders: []OrderRequest{immediate}, PriorityRate: maximumPriorityRate + 1}, err: errPriorityRateInvalid},
		{name: "priority with TP/SL grouping", arg: &PlaceOrdersRequest{Orders: []OrderRequest{immediate}, Grouping: GroupingNormalTPSL, PriorityRate: 1}, err: errPriorityGroupingInvalid},
		{name: "priority on an outcome", arg: &PlaceOrdersRequest{Orders: []OrderRequest{{Asset: outcomeAssetIDBase, Price: 0.5, Size: 1, Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}}}, PriorityRate: 1}, err: errPriorityGroupingInvalid},
		{name: "priority on a trigger order", arg: &PlaceOrdersRequest{Orders: []OrderRequest{{Price: 1, Size: 1, Trigger: &TriggerOrderType{TriggerPrice: 1, TakeProfitStopLoss: TriggerStopLoss}}}, PriorityRate: 1}, err: errPriorityGroupingInvalid},
		{name: "priority on a GTC order", arg: &PlaceOrdersRequest{Orders: []OrderRequest{limit}, PriorityRate: 1}, err: errPriorityGroupingInvalid},
		{name: "priority on a reduce-only ALO order", arg: &PlaceOrdersRequest{Orders: []OrderRequest{{Price: 1, Size: 1, ReduceOnly: true, Limit: &LimitOrderType{TimeInForce: TimeInForceALO}}}, PriorityRate: 1}, err: errPriorityGroupingInvalid},
		{name: "priority on mixed IOC and ALO orders", arg: &PlaceOrdersRequest{Orders: []OrderRequest{immediate, addLiquidity}, PriorityRate: 1}, err: errPriorityGroupingInvalid},
		{name: "invalid builder", arg: &PlaceOrdersRequest{Orders: []OrderRequest{limit}, Builder: &BuilderFee{Builder: "invalid"}}, err: errInvalidAddress},
		{name: "the zero address as builder", arg: &PlaceOrdersRequest{Orders: []OrderRequest{limit}, Builder: &BuilderFee{Builder: testZeroAddress}}, err: errInvalidAddress},
		{name: "perpetual builder fee above the maximum", arg: &PlaceOrdersRequest{Orders: []OrderRequest{limit}, Builder: &BuilderFee{Builder: testBuilderAddress, Fee: maximumPerpetualBuilderFee + 1}}, err: errBuilderFeeInvalid},
		{name: "expired action", arg: &PlaceOrdersRequest{Orders: []OrderRequest{limit}, ExpiresAfter: time.Now().Add(-time.Second)}, err: errExpiresAfterPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.PlaceOrders(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "PlaceOrders should reject a request with %s", tc.name)
		})
	}

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, statusesResponse("order", `{"resting":{"oid":1}}`))
	expiresAfter := time.Now().Add(time.Minute)
	spot := OrderRequest{Asset: 10107, Price: 95.5, Size: 1.5, Limit: &LimitOrderType{TimeInForce: TimeInForceALO}}
	_, err := ex.PlaceOrders(t.Context(), &PlaceOrdersRequest{Orders: []OrderRequest{spot}, PriorityRate: 5, Builder: &BuilderFee{Builder: strings.ToUpper(testBuilderAddress[2:]), Fee: maximumSpotBuilderFee}, ExpiresAfter: expiresAfter})
	require.ErrorIs(t, err, errInvalidAddress, "PlaceOrders must reject a builder address without the 0x prefix")
	statuses, err := ex.PlaceOrders(t.Context(), &PlaceOrdersRequest{Orders: []OrderRequest{spot}, PriorityRate: 5, Builder: &BuilderFee{Builder: "0X" + strings.ToUpper(testBuilderAddress[2:]), Fee: maximumSpotBuilderFee}, ExpiresAfter: expiresAfter})
	require.NoError(t, err, "PlaceOrders must not error for a spot order with the spot builder fee maximum")
	assert.Equal(t, []OrderActionStatusResponse{{Resting: &RestingOrderStatus{OrderID: 1}}}, statuses, "PlaceOrders should return the order's status")
	assert.JSONEq(t, `{"type":"order","orders":[{"a":10107,"b":false,"p":"95.5","s":"1.5","r":false,"t":{"limit":{"tif":"Alo"}}}],"grouping":{"p":5},"builder":{"b":"`+testBuilderAddress+`","f":1000}}`, capturedAction(t, &captured), "PlaceOrders should send a priority grouping and the lower-case builder")
	assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "PlaceOrders should act for the configured subaccount")
	require.NotNil(t, captured.ExpiresAfter, "PlaceOrders must send the expiry")
	assert.Equal(t, uint64(expiresAfter.UnixMilli()), *captured.ExpiresAfter, "PlaceOrders should send the expiry")

	bracket := []OrderRequest{
		limit,
		{Asset: 0, Price: 81000, Size: 0.001, ReduceOnly: true, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 90000, TakeProfitStopLoss: TriggerTakeProfit}},
		{Asset: 0, Price: 79000, Size: 0.001, ReduceOnly: true, Trigger: &TriggerOrderType{TriggerPrice: 80000, TakeProfitStopLoss: TriggerStopLoss}},
	}
	priority := []OrderRequest{
		{Asset: 0, IsBuy: true, Price: 86000, Size: 0.002, Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}, ClientOrderID: testPriorityClientOrderID},
		{Asset: 1, Price: 2700, Size: 0.05, Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}},
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		// The parent rests far below the market, and cancelling it unfilled when the test ends also cancels its children;
		// the take profit triggers above the mid price and the stop loss below the parent, as Hyperliquid requires
		parent := liveRestingOrder(t)
		bracket = []OrderRequest{
			parent,
			{Asset: 0, Price: livePrice(parent.Price, 2), Size: parent.Size, ReduceOnly: true, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: livePrice(parent.Price, 2.2), TakeProfitStopLoss: TriggerTakeProfit}},
			{Asset: 0, Price: livePrice(parent.Price, 0.88), Size: parent.Size, ReduceOnly: true, Trigger: &TriggerOrderType{TriggerPrice: livePrice(parent.Price, 0.9), TakeProfitStopLoss: TriggerStopLoss}},
		}
		// An IOC buy at half the mid price cannot fill, so it pays no priority fee
		priority = []OrderRequest{{Asset: 0, IsBuy: true, Price: parent.Price, Size: parent.Size, Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}, ClientOrderID: newClientOrderID(t)}}
	}
	statuses, err = e.PlaceOrders(t.Context(), &PlaceOrdersRequest{Orders: bracket, Grouping: GroupingNormalTPSL})
	require.NoError(t, err, "PlaceOrders must not error for a bracket order")
	if mockTests && !e.HTTPRecording {
		exp := []OrderActionStatusResponse{
			{Resting: &RestingOrderStatus{OrderID: testOrderID, ClientOrderID: testClientOrderID}},
			{Waiting: orderStatusWaitingForFill},
			{Waiting: orderStatusWaitingForFill},
		}
		assert.Equal(t, exp, statuses, "PlaceOrders should return the parent's resting status and its children's waiting statuses")
	} else {
		require.Len(t, statuses, len(bracket), "PlaceOrders must return a status for each bracket order")
		assert.NotNilf(t, statuses[0].Resting, "PlaceOrders should rest the live parent order, got %+v", statuses[0])
	}

	if !mockTests || e.HTTPRecording {
		// Hyperliquid charges priority fees to the undelegated staking balance, and rejects priority orders without one
		summary, summaryErr := e.GetDelegatorSummary(t.Context(), liveAccountAddress(t, e))
		require.NoError(t, summaryErr, "GetDelegatorSummary must not error")
		if summary.Undelegated <= 0 {
			t.Skip("Live priority orders need an undelegated staking balance")
		}
	}
	statuses, err = e.PlaceOrders(t.Context(), &PlaceOrdersRequest{Orders: priority, PriorityRate: 1000})
	require.NoError(t, err, "PlaceOrders must not error for priority orders")
	if mockTests && !e.HTTPRecording {
		exp := []OrderActionStatusResponse{
			{Filled: &FilledOrderStatus{TotalSize: 0.002, AveragePrice: 85813.5, OrderID: 566563303545, ClientOrderID: testPriorityClientOrderID}},
			{Error: "Order could not immediately match against any resting orders. asset=1"},
		}
		assert.Equal(t, exp, statuses, "PlaceOrders should return each priority order's status")
	} else {
		assert.Len(t, statuses, len(priority), "PlaceOrders should return a status for each priority order")
	}
}

func TestCancelOrders(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the CancelOrders calls below
	for _, tc := range []struct {
		name string
		arg  *CancelOrdersRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no cancels", arg: &CancelOrdersRequest{}, err: errNoActionItems},
		{name: "a zero order ID", arg: &CancelOrdersRequest{Cancels: []CancelRequest{{Asset: 1}}}, err: order.ErrOrderIDNotSet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.CancelOrders(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "CancelOrders should reject a request with %s", tc.name)
		})
	}

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, statusesResponse("cancel", `"success"`))
	_, err := ex.CancelOrders(t.Context(), &CancelOrdersRequest{Cancels: []CancelRequest{{Asset: 1, OrderID: 2}}})
	require.NoError(t, err, "CancelOrders must not error")
	assert.JSONEq(t, `{"type":"cancel","cancels":[{"a":1,"o":2}]}`, capturedAction(t, &captured), "CancelOrders should omit the fast flag unless it is set")
	assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "CancelOrders should act for the configured subaccount")
	_, err = newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), rejectedActionResponse).CancelOrders(t.Context(), &CancelOrdersRequest{Cancels: []CancelRequest{{Asset: 1, OrderID: 2}}})
	assert.ErrorIs(t, err, errActionResponse, "CancelOrders should return a rejected action")

	t.Run("an order cancelled and one refused", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded orders are not the account's, so Hyperliquid would refuse to cancel them")
		}
		statuses, err := e.CancelOrders(t.Context(), &CancelOrdersRequest{Cancels: []CancelRequest{{Asset: 0, OrderID: testOrderID}, {Asset: 1, OrderID: 566563303543}}, Fast: true})
		require.NoError(t, err, "CancelOrders must not error")
		assert.Equal(t, []CancelActionStatusResponse{{}, {Error: "Order was never placed, already canceled, or filled. asset=1"}}, statuses, "CancelOrders should return each cancel's status")
	})
	t.Run("orders Hyperliquid does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, captured := e, new(SignedActionRequest)
		if mockTests {
			ex = newActionServerExchange(t, signingCredentials(), captured, statusesResponse("cancel", `{"error":"`+unknownOrderRefusal+` asset=0"}`, `{"error":"`+unknownOrderRefusal+` asset=1"}`))
		} else {
			skipLiveWithoutPrivateKey(t, e)
		}
		statuses, err := ex.CancelOrders(t.Context(), &CancelOrdersRequest{Cancels: []CancelRequest{{Asset: 0, OrderID: 1}, {Asset: 1, OrderID: 2}}, Fast: true})
		require.NoError(t, err, "CancelOrders must not error")
		require.Len(t, statuses, 2, "CancelOrders must return each cancel's status")
		assertRefusedFor(t, []string{statuses[0].Error, statuses[1].Error}, []string{unknownOrderRefusal}, "CancelOrders")
		if mockTests {
			assert.Equal(t, []CancelActionStatusResponse{{Error: unknownOrderRefusal + " asset=0"}, {Error: unknownOrderRefusal + " asset=1"}}, statuses, "CancelOrders should return each order's refusal in order")
			assert.JSONEq(t, `{"type":"cancel","cancels":[{"a":0,"o":1},{"a":1,"o":2}],"f":true}`, capturedAction(t, captured), "CancelOrders should send each order ID")
		}
	})
	t.Run("an order of an asset cancelled and two refused alike", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("The case checks the answers of a stand-in, which only the mock build uses")
		}
		refusal := `{"error":"` + unknownOrderRefusal + ` asset=0"}`
		captured := new(SignedActionRequest)
		ex := newActionServerExchange(t, signingCredentials(), captured, statusesResponse("cancel", `"success"`, refusal, refusal))
		statuses, err := ex.CancelOrders(t.Context(), &CancelOrdersRequest{Cancels: []CancelRequest{{Asset: 0, OrderID: testOrderID}, {Asset: 0, OrderID: 1}, {Asset: 0, OrderID: 2}}, Fast: true})
		require.NoError(t, err, "CancelOrders must not error")
		assert.Equal(t, []CancelActionStatusResponse{{}, {Error: unknownOrderRefusal + " asset=0"}, {Error: unknownOrderRefusal + " asset=0"}}, statuses, "CancelOrders should return each order's status")
		assert.JSONEq(t, `{"type":"cancel","cancels":[{"a":0,"o":`+strconv.FormatUint(testOrderID, 10)+`},{"a":0,"o":1},{"a":0,"o":2}],"f":true}`, capturedAction(t, captured), "CancelOrders should send each order of the asset")
	})
}

func TestCancelOrdersByClientOrderID(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the CancelOrdersByClientOrderID calls below
	for _, tc := range []struct {
		name string
		arg  *CancelOrdersByClientOrderIDRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no cancels", arg: &CancelOrdersByClientOrderIDRequest{}, err: errNoActionItems},
		{name: "an invalid client order ID", arg: &CancelOrdersByClientOrderIDRequest{Cancels: []CancelByClientOrderIDRequest{{ClientOrderID: "0x1"}}}, err: errClientOrderIDInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.CancelOrdersByClientOrderID(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "CancelOrdersByClientOrderID should reject a request with %s", tc.name)
		})
	}

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, statusesResponse("cancel", `"success"`))
	_, err := ex.CancelOrdersByClientOrderID(t.Context(), &CancelOrdersByClientOrderIDRequest{Cancels: []CancelByClientOrderIDRequest{{Asset: 1, ClientOrderID: strings.ToUpper(testClientOrderID)}}, Fast: true})
	require.NoError(t, err, "CancelOrdersByClientOrderID must not error")
	assert.JSONEq(t, `{"type":"cancelByCloid","cancels":[{"asset":1,"cloid":"`+testClientOrderID+`"}],"f":true}`, capturedAction(t, &captured), "CancelOrdersByClientOrderID should send lower-case client order IDs and the fast flag")
	assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "CancelOrdersByClientOrderID should act for the configured subaccount")
	cancelAction := CancelByClientOrderIDAction{Type: "cancelByCloid", Cancels: []CancelByClientOrderIDRequest{{Asset: 1, ClientOrderID: testClientOrderID}}, Fast: true}
	exp, err := signL1Action(testPrivateKey, cancelAction, testSubAccountAddress, captured.Nonce, nil, true)
	require.NoError(t, err, "signL1Action must not error")
	assert.Equal(t, exp, captured.Signature, "CancelOrdersByClientOrderID should sign for the configured subaccount")
	_, err = newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), rejectedActionResponse).CancelOrdersByClientOrderID(t.Context(), &CancelOrdersByClientOrderIDRequest{Cancels: []CancelByClientOrderIDRequest{{ClientOrderID: testClientOrderID}}})
	assert.ErrorIs(t, err, errActionResponse, "CancelOrdersByClientOrderID should return a rejected action")

	t.Run("an order cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded order is not the account's, so Hyperliquid would refuse to cancel it")
		}
		statuses, err := e.CancelOrdersByClientOrderID(t.Context(), &CancelOrdersByClientOrderIDRequest{Cancels: []CancelByClientOrderIDRequest{{Asset: 0, ClientOrderID: testClientOrderID}}, Fast: true})
		require.NoError(t, err, "CancelOrdersByClientOrderID must not error")
		assert.Equal(t, []CancelActionStatusResponse{{}}, statuses, "CancelOrdersByClientOrderID should return the cancel's status")
	})
	t.Run("orders Hyperliquid does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, captured := e, new(SignedActionRequest)
		if mockTests {
			ex = newActionServerExchange(t, signingCredentials(), captured, statusesResponse("cancel", `{"error":"`+unknownOrderRefusal+` asset=0"}`, `{"error":"`+unknownOrderRefusal+` asset=1"}`))
		} else {
			skipLiveWithoutPrivateKey(t, e)
		}
		statuses, err := ex.CancelOrdersByClientOrderID(t.Context(), &CancelOrdersByClientOrderIDRequest{Cancels: []CancelByClientOrderIDRequest{{Asset: 0, ClientOrderID: unusedClientOrderID}, {Asset: 1, ClientOrderID: secondUnusedClientOrderID}}, Fast: true})
		require.NoError(t, err, "CancelOrdersByClientOrderID must not error")
		require.Len(t, statuses, 2, "CancelOrdersByClientOrderID must return each cancel's status")
		assertRefusedFor(t, []string{statuses[0].Error, statuses[1].Error}, []string{unknownOrderRefusal}, "CancelOrdersByClientOrderID")
		if mockTests {
			assert.Equal(t, []CancelActionStatusResponse{{Error: unknownOrderRefusal + " asset=0"}, {Error: unknownOrderRefusal + " asset=1"}}, statuses, "CancelOrdersByClientOrderID should return each order's refusal in order")
			assert.JSONEq(t, `{"type":"cancelByCloid","cancels":[{"asset":0,"cloid":"`+unusedClientOrderID+`"},{"asset":1,"cloid":"`+secondUnusedClientOrderID+`"}],"f":true}`, capturedAction(t, captured), "CancelOrdersByClientOrderID should send each client order ID")
		}
	})
	t.Run("an order of an asset cancelled and two refused alike", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("The case checks the answers of a stand-in, which only the mock build uses")
		}
		refusal := `{"error":"` + unknownOrderRefusal + ` asset=0"}`
		captured := new(SignedActionRequest)
		ex := newActionServerExchange(t, signingCredentials(), captured, statusesResponse("cancel", `"success"`, refusal, refusal))
		statuses, err := ex.CancelOrdersByClientOrderID(t.Context(), &CancelOrdersByClientOrderIDRequest{Cancels: []CancelByClientOrderIDRequest{{Asset: 0, ClientOrderID: testClientOrderID}, {Asset: 0, ClientOrderID: unusedClientOrderID}, {Asset: 0, ClientOrderID: secondUnusedClientOrderID}}, Fast: true})
		require.NoError(t, err, "CancelOrdersByClientOrderID must not error")
		assert.Equal(t, []CancelActionStatusResponse{{}, {Error: unknownOrderRefusal + " asset=0"}, {Error: unknownOrderRefusal + " asset=0"}}, statuses, "CancelOrdersByClientOrderID should return each order's status")
		assert.JSONEq(t, `{"type":"cancelByCloid","cancels":[{"asset":0,"cloid":"`+testClientOrderID+`"},{"asset":0,"cloid":"`+unusedClientOrderID+`"},{"asset":0,"cloid":"`+secondUnusedClientOrderID+`"}],"f":true}`, capturedAction(t, captured), "CancelOrdersByClientOrderID should send each client order ID of the asset")
	})
}

func TestScheduleCancel(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.ScheduleCancel(t.Context(), nil), common.ErrNilPointer, "ScheduleCancel must reject a nil request")
	require.ErrorIs(t, e.ScheduleCancel(t.Context(), &ScheduleCancelRequest{Time: time.Now().Add(time.Second)}), errScheduleCancelTimeInvalid, "ScheduleCancel must reject a time less than 5 seconds ahead")

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
	cancelTime := time.Now().Add(time.Minute)
	require.NoError(t, ex.ScheduleCancel(t.Context(), &ScheduleCancelRequest{Time: cancelTime}), "ScheduleCancel must not error")
	assert.JSONEq(t, `{"type":"scheduleCancel","time":`+strconv.FormatInt(cancelTime.UnixMilli(), 10)+`}`, capturedAction(t, &captured), "ScheduleCancel should send the cancel time")
	assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "ScheduleCancel should act for the configured subaccount")
	for _, tc := range []struct {
		name  string
		delay time.Duration
		err   error
	}{
		{name: "a past time", delay: -time.Minute, err: errScheduleCancelTimeInvalid},
		{name: "a time just under 5 seconds ahead", delay: 5*time.Second - time.Nanosecond, err: errScheduleCancelTimeInvalid},
		{name: "a time 5 seconds ahead", delay: 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var captured SignedActionRequest
				ex := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse)
				// Off the millisecond the simulated clock starts on, so a limit compared in whole milliseconds fails
				time.Sleep(700 * time.Microsecond)
				cancelTime := time.Now().Add(tc.delay)
				err := ex.ScheduleCancel(t.Context(), &ScheduleCancelRequest{Time: cancelTime})
				require.ErrorIs(t, err, tc.err, "ScheduleCancel must reject only a time less than 5 seconds ahead")
				if tc.err != nil {
					assert.Empty(t, captured, "ScheduleCancel should send nothing for a time it rejects")
					return
				}
				assert.JSONEq(t, `{"type":"scheduleCancel","time":`+strconv.FormatInt(cancelTime.UnixMilli(), 10)+`}`, capturedAction(t, &captured), "ScheduleCancel should send the cancel time")
			})
		})
	}
	t.Run("the last time the request can hold and the one after it", func(t *testing.T) {
		t.Parallel()
		// Decoded as its own type, as decoding the action into an any would round the time to a float64
		var sent struct {
			Action ScheduleCancelAction `json:"action"`
		}
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body := `{"role":"user"}`
			if r.URL.Path == "/exchange" {
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&sent), "Decoding the exchange request should not error")
				body = defaultActionResponse
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		ex.Name = t.Name()
		sharedtestvalues.SetTestCredentials(ex, signingCredentials())
		last := time.UnixMilli(math.MaxInt64)
		err := ex.ScheduleCancel(t.Context(), &ScheduleCancelRequest{Time: last.Add(time.Millisecond)})
		require.ErrorIs(t, err, common.ErrTimeTooLate, "ScheduleCancel must reject a time the request cannot hold")
		assert.Empty(t, sent, "ScheduleCancel should send nothing for a time the request cannot hold")
		require.NoError(t, ex.ScheduleCancel(t.Context(), &ScheduleCancelRequest{Time: last}), "ScheduleCancel must not error for the last time the request can hold")
		assert.Equal(t, ScheduleCancelAction{Type: "scheduleCancel", Time: new(uint64(math.MaxInt64))}, sent.Action, "ScheduleCancel should send the last time the request can hold")
	})
	t.Run("a cleared schedule", func(t *testing.T) {
		t.Parallel()
		var captured SignedActionRequest
		ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
		expiresAfter := time.Now().Add(time.Minute)
		require.NoError(t, ex.ScheduleCancel(t.Context(), &ScheduleCancelRequest{ExpiresAfter: expiresAfter}), "ScheduleCancel must not error")
		assert.JSONEq(t, `{"type":"scheduleCancel"}`, capturedAction(t, &captured), "ScheduleCancel should send a clear without a time")
		assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "ScheduleCancel should clear the configured subaccount's schedule")
		require.NotNil(t, captured.ExpiresAfter, "ScheduleCancel must send the action's expiry")
		assert.Equal(t, uint64(expiresAfter.UnixMilli()), *captured.ExpiresAfter, "ScheduleCancel should send the action's expiry")
	})
	for _, tc := range []struct {
		name     string
		schedule bool
	}{
		{name: "a refused schedule", schedule: true},
		{name: "a refused clear"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), rejectedActionResponse)
			arg := new(ScheduleCancelRequest)
			if tc.schedule {
				arg.Time = time.Now().Add(time.Minute)
			}
			err := ex.ScheduleCancel(t.Context(), arg)
			require.ErrorIs(t, err, errActionResponse, "ScheduleCancel must return Hyperliquid's refusal")
			assert.ErrorContains(t, err, "Insufficient margin to place order.", "ScheduleCancel should return the refusal's reason")
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
	}
	assert.NoError(t, e.ScheduleCancel(t.Context(), &ScheduleCancelRequest{}), "ScheduleCancel should not error when clearing the schedule")
}

func TestModifySingleOrder(t *testing.T) {
	t.Parallel()
	replacement := OrderRequest{Asset: 0, IsBuy: true, Price: 84500, Size: 0.001, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}, ClientOrderID: testClientOrderID}
	// Serial, as parallel cases would start only after the ModifySingleOrder calls below
	for _, tc := range []struct {
		name string
		arg  *ModifyOrderRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no identifier", arg: &ModifyOrderRequest{Order: replacement}, err: order.ErrOrderIDNotSet},
		{name: "both identifiers", arg: &ModifyOrderRequest{OrderID: 1, ClientOrderID: testClientOrderID, Order: replacement}, err: errOrderIdentifiersConflict},
		{name: "an invalid client order ID", arg: &ModifyOrderRequest{ClientOrderID: "0x1", Order: replacement}, err: errClientOrderIDInvalid},
		{name: "an invalid replacement", arg: &ModifyOrderRequest{OrderID: 1, Order: OrderRequest{Price: 1, Size: 1}}, err: errOrderTypeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, e.ModifySingleOrder(t.Context(), tc.arg), tc.err, "ModifySingleOrder should reject a request with %s", tc.name)
		})
	}

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
	require.NoError(t, ex.ModifySingleOrder(t.Context(), &ModifyOrderRequest{ClientOrderID: strings.ToUpper(testClientOrderID), Order: replacement}), "ModifySingleOrder must not error")
	assert.JSONEq(t, `{"type":"modify","oid":"`+testClientOrderID+`","order":{"a":0,"b":true,"p":"84500","s":"0.001","r":false,"t":{"limit":{"tif":"Gtc"}},"c":"`+testClientOrderID+`"}}`, capturedAction(t, &captured), "ModifySingleOrder should omit always place unless it is set")
	assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "ModifySingleOrder should act for the configured subaccount")
	modifyAction := ModifyAction{Type: "modify", OrderID: testClientOrderID, Order: OrderWire{Asset: 0, IsBuy: true, Price: "84500", Size: "0.001", Type: OrderTypeWire{Limit: &LimitOrderTypeWire{TimeInForce: TimeInForceGTC}}, ClientOrderID: testClientOrderID}}
	exp, err := signL1Action(testPrivateKey, modifyAction, testSubAccountAddress, captured.Nonce, nil, true)
	require.NoError(t, err, "signL1Action must not error")
	assert.Equal(t, exp, captured.Signature, "ModifySingleOrder should sign for the configured subaccount")

	t.Run("an order amended", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded order is not the account's, so Hyperliquid would refuse to amend it")
		}
		// The mock responses answer only the recorded amendment, so the answer also checks the amendment sent
		assert.NoError(t, e.ModifySingleOrder(t.Context(), &ModifyOrderRequest{OrderID: testOrderID, Order: replacement, AlwaysPlace: true}), "ModifySingleOrder should not error")
	})
	t.Run("an order Hyperliquid does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, captured := e, new(SignedActionRequest)
		if mockTests {
			ex = newActionServerExchange(t, signingCredentials(), captured, `{"status":"err","response":"`+finishedOrderAmendRefusal+`"}`)
		} else {
			skipLiveWithoutPrivateKey(t, e)
		}
		// Without always place, Hyperliquid places the replacement only once it has cancelled the order
		err := ex.ModifySingleOrder(t.Context(), &ModifyOrderRequest{OrderID: 1, Order: unknownOrderReplacement(t)})
		require.ErrorIs(t, err, errActionResponse, "ModifySingleOrder must return Hyperliquid's refusal")
		assertRefusedFor(t, []string{err.Error()}, amendRefusals, "ModifySingleOrder")
		if mockTests {
			assert.JSONEq(t, `{"type":"modify","oid":1,"order":{"a":0,"b":true,"p":"42000","s":"0.001","r":false,"t":{"limit":{"tif":"Alo"}}}}`, capturedAction(t, captured), "ModifySingleOrder should send the order ID and replacement without always place")
		}
	})
}

func TestModifyOrders(t *testing.T) {
	t.Parallel()
	replacement := OrderRequest{Asset: 0, Price: 79500, Size: 0.001, ReduceOnly: true, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 80500, TakeProfitStopLoss: TriggerStopLoss}}
	// Serial, as parallel cases would start only after the ModifyOrders calls below
	for _, tc := range []struct {
		name string
		arg  *ModifyOrdersRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no modifies", arg: &ModifyOrdersRequest{}, err: errNoActionItems},
		{name: "both identifiers", arg: &ModifyOrdersRequest{Modifies: []OrderModification{{OrderID: 1, ClientOrderID: testClientOrderID, Order: replacement}}}, err: errOrderIdentifiersConflict},
		{name: "an invalid replacement", arg: &ModifyOrdersRequest{Modifies: []OrderModification{{OrderID: 1}}}, err: order.ErrAmountIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.ModifyOrders(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "ModifyOrders should reject a request with %s", tc.name)
		})
	}

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, statusesResponse("order", `{"resting":{"oid":2}}`))
	_, err := ex.ModifyOrders(t.Context(), &ModifyOrdersRequest{Modifies: []OrderModification{{OrderID: 1, Order: replacement}}, AlwaysPlace: true})
	require.NoError(t, err, "ModifyOrders must not error")
	assert.JSONEq(t, `{"type":"batchModify","modifies":[{"oid":1,"order":{"a":0,"b":false,"p":"79500","s":"0.001","r":true,"t":{"trigger":{"isMarket":true,"triggerPx":"80500","tpsl":"sl"}}}}],"a":true}`, capturedAction(t, &captured), "ModifyOrders should send always place")
	assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "ModifyOrders should act for the configured subaccount")
	_, err = newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), rejectedActionResponse).ModifyOrders(t.Context(), &ModifyOrdersRequest{Modifies: []OrderModification{{OrderID: 1, Order: replacement}}})
	assert.ErrorIs(t, err, errActionResponse, "ModifyOrders should return a rejected action")

	t.Run("an order amended", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded order is not the account's, so Hyperliquid would refuse to amend it")
		}
		// The mock responses answer only the recorded amendment, so the answer also checks the amendment sent
		statuses, err := e.ModifyOrders(t.Context(), &ModifyOrdersRequest{Modifies: []OrderModification{{ClientOrderID: testClientOrderID, Order: replacement}}, AlwaysPlace: true})
		require.NoError(t, err, "ModifyOrders must not error")
		assert.Equal(t, []OrderActionStatusResponse{{Resting: &RestingOrderStatus{OrderID: 566563303546}}}, statuses, "ModifyOrders should return the replacement's status")
	})
	t.Run("orders Hyperliquid does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, captured := e, new(SignedActionRequest)
		if mockTests {
			ex = newActionServerExchange(t, signingCredentials(), captured, statusesResponse("order", `{"error":"`+finishedOrderAmendRefusal+`"}`, `{"error":"`+unknownOrderRefusal+`"}`))
		} else {
			skipLiveWithoutPrivateKey(t, e)
		}
		// Without always place, Hyperliquid places a replacement only once it has cancelled the order
		unknown := unknownOrderReplacement(t)
		statuses, err := ex.ModifyOrders(t.Context(), &ModifyOrdersRequest{Modifies: []OrderModification{{OrderID: 1, Order: unknown}, {ClientOrderID: unusedClientOrderID, Order: unknown}}})
		require.NoError(t, err, "ModifyOrders must not error")
		require.Len(t, statuses, 2, "ModifyOrders must return each replacement's status")
		assertRefusedFor(t, []string{statuses[0].Error, statuses[1].Error}, amendRefusals, "ModifyOrders")
		if mockTests {
			assert.Equal(t, []OrderActionStatusResponse{{Error: finishedOrderAmendRefusal}, {Error: unknownOrderRefusal}}, statuses, "ModifyOrders should return each order's refusal in order")
			replacementWire := `{"a":0,"b":true,"p":"42000","s":"0.001","r":false,"t":{"limit":{"tif":"Alo"}}}`
			assert.JSONEq(t, `{"type":"batchModify","modifies":[{"oid":1,"order":`+replacementWire+`},{"oid":"`+unusedClientOrderID+`","order":`+replacementWire+`}]}`, capturedAction(t, captured), "ModifyOrders should send each identifier and replacement without always place")
		}
	})
	t.Run("two orders of each kind of ID refused alike", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("The case checks the answers of a stand-in, which only the mock build uses")
		}
		refusal := `{"error":"` + unknownOrderRefusal + `"}`
		captured := new(SignedActionRequest)
		ex := newActionServerExchange(t, signingCredentials(), captured, statusesResponse("order", refusal, refusal, refusal, refusal))
		unknown := unknownOrderReplacement(t)
		statuses, err := ex.ModifyOrders(t.Context(), &ModifyOrdersRequest{Modifies: []OrderModification{{OrderID: 1, Order: unknown}, {OrderID: 2, Order: unknown}, {ClientOrderID: unusedClientOrderID, Order: unknown}, {ClientOrderID: secondUnusedClientOrderID, Order: unknown}}})
		require.NoError(t, err, "ModifyOrders must not error")
		assert.Equal(t, slices.Repeat([]OrderActionStatusResponse{{Error: unknownOrderRefusal}}, 4), statuses, "ModifyOrders should return each order's refusal")
		replacementWire := `{"a":0,"b":true,"p":"42000","s":"0.001","r":false,"t":{"limit":{"tif":"Alo"}}}`
		assert.JSONEq(t, `{"type":"batchModify","modifies":[{"oid":1,"order":`+replacementWire+`},{"oid":2,"order":`+replacementWire+`},{"oid":"`+unusedClientOrderID+`","order":`+replacementWire+`},{"oid":"`+secondUnusedClientOrderID+`","order":`+replacementWire+`}]}`, capturedAction(t, captured), "ModifyOrders should send each identifier and replacement")
	})
}

func TestCancelOrdersInternal(t *testing.T) {
	t.Parallel()
	for _, overWebsocket := range []bool{false, true} {
		for _, tc := range []struct {
			name string
			arg  *CancelOrdersRequest
			err  error
		}{
			{name: "nil request", err: common.ErrNilPointer},
			{name: "empty batch", arg: &CancelOrdersRequest{}, err: errNoActionItems},
			{name: "more cancels than one action takes", arg: &CancelOrdersRequest{Cancels: slices.Repeat([]CancelRequest{{OrderID: 1}}, maximumActionBatchSize+1)}, err: errActionBatchTooLarge},
			{name: "invalid second order", arg: &CancelOrdersRequest{Cancels: []CancelRequest{{OrderID: 1}, {Asset: 1}}}, err: order.ErrOrderIDNotSet},
			{name: "expired action", arg: &CancelOrdersRequest{Cancels: []CancelRequest{{OrderID: 1}}, ExpiresAfter: time.Unix(1, 0)}, err: errExpiresAfterPassed},
		} {
			t.Run(tc.name+"/websocket="+strconv.FormatBool(overWebsocket), func(t *testing.T) {
				t.Parallel()
				statuses, err := new(Exchange).cancelOrders(t.Context(), tc.arg, overWebsocket)
				assert.ErrorIs(t, err, tc.err, "cancelOrders should reject invalid requests before sending")
				assert.Nil(t, statuses, "cancelOrders should return no statuses for invalid requests")
			})
		}
		for _, tc := range []struct {
			name     string
			response string
			expected []CancelActionStatusResponse
			err      error
		}{
			{name: "mixed statuses", response: statusesResponse("cancel", `"success"`, `{"error":"Order not found"}`), expected: []CancelActionStatusResponse{{}, {Error: "Order not found"}}},
			{name: "rejected action", response: rejectedActionResponse, err: errActionResponse},
			{name: "missing statuses", response: statusesResponse("cancel"), err: errActionStatusCount},
		} {
			t.Run(tc.name+"/websocket="+strconv.FormatBool(overWebsocket), func(t *testing.T) {
				t.Parallel()
				var captured SignedActionRequest
				ex := newActionServerExchange(t, subAccountCredentials(), &captured, tc.response)
				connection := &websocketConnectionFixture{exchange: ex, reply: replyToPost(`{"type":"action","payload":` + tc.response + `}`)}
				ex.websocketPostConnection = connection
				expires := time.Now().Add(time.Hour)
				statuses, err := ex.cancelOrders(t.Context(), &CancelOrdersRequest{Cancels: []CancelRequest{{Asset: 0, OrderID: 1}, {Asset: 1, OrderID: 2}}, Fast: true, ExpiresAfter: expires}, overWebsocket)
				require.ErrorIs(t, err, tc.err, "cancelOrders must return the action result")
				assert.Equal(t, tc.expected, statuses, "cancelOrders should preserve status order")
				if overWebsocket {
					assert.Nil(t, captured.Action, "cancelOrders should leave the REST endpoint unused for websocket actions")
					sent := connection.sentRequests()
					require.Len(t, sent, 1, "cancelOrders must post one websocket action")
					var post websocketVenueRequest
					require.NoError(t, json.Unmarshal([]byte(sent[0]), &post), "Unmarshal must decode the websocket post")
					require.NoError(t, json.Unmarshal(post.Request.Payload, &captured), "Unmarshal must decode the signed action")
				} else {
					assert.Empty(t, connection.sentRequests(), "cancelOrders should leave the websocket unused for REST actions")
				}
				assert.JSONEq(t, `{"type":"cancel","cancels":[{"a":0,"o":1},{"a":1,"o":2}],"f":true}`, capturedAction(t, &captured), "cancelOrders should send every order and the fast flag")
				assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "cancelOrders should act for the configured subaccount")
				assert.Equal(t, new(uint64(expires.UnixMilli())), captured.ExpiresAfter, "cancelOrders should preserve the expiry")
			})
		}
	}
}

func TestCancelOrdersByClientOrderIDInternal(t *testing.T) {
	t.Parallel()
	for _, overWebsocket := range []bool{false, true} {
		for _, tc := range []struct {
			name string
			arg  *CancelOrdersByClientOrderIDRequest
			err  error
		}{
			{name: "nil request", err: common.ErrNilPointer},
			{name: "empty batch", arg: &CancelOrdersByClientOrderIDRequest{}, err: errNoActionItems},
			{name: "more cancels than one action takes", arg: &CancelOrdersByClientOrderIDRequest{Cancels: slices.Repeat([]CancelByClientOrderIDRequest{{ClientOrderID: testClientOrderID}}, maximumActionBatchSize+1)}, err: errActionBatchTooLarge},
			{name: "invalid second identifier", arg: &CancelOrdersByClientOrderIDRequest{Cancels: []CancelByClientOrderIDRequest{{ClientOrderID: testClientOrderID}, {ClientOrderID: "0x1"}}}, err: errClientOrderIDInvalid},
			{name: "expired action", arg: &CancelOrdersByClientOrderIDRequest{Cancels: []CancelByClientOrderIDRequest{{ClientOrderID: testClientOrderID}}, ExpiresAfter: time.Unix(1, 0)}, err: errExpiresAfterPassed},
		} {
			t.Run(tc.name+"/websocket="+strconv.FormatBool(overWebsocket), func(t *testing.T) {
				t.Parallel()
				statuses, err := new(Exchange).cancelOrdersByClientOrderID(t.Context(), tc.arg, overWebsocket)
				assert.ErrorIs(t, err, tc.err, "cancelOrdersByClientOrderID should reject invalid requests before sending")
				assert.Nil(t, statuses, "cancelOrdersByClientOrderID should return no statuses for invalid requests")
			})
		}
		for _, tc := range []struct {
			name     string
			response string
			expected []CancelActionStatusResponse
			err      error
		}{
			{name: "mixed statuses", response: statusesResponse("cancel", `"success"`, `{"error":"Order not found"}`), expected: []CancelActionStatusResponse{{}, {Error: "Order not found"}}},
			{name: "rejected action", response: rejectedActionResponse, err: errActionResponse},
			{name: "missing statuses", response: statusesResponse("cancel"), err: errActionStatusCount},
		} {
			t.Run(tc.name+"/websocket="+strconv.FormatBool(overWebsocket), func(t *testing.T) {
				t.Parallel()
				var captured SignedActionRequest
				ex := newActionServerExchange(t, subAccountCredentials(), &captured, tc.response)
				connection := &websocketConnectionFixture{exchange: ex, reply: replyToPost(`{"type":"action","payload":` + tc.response + `}`)}
				ex.websocketPostConnection = connection
				expires := time.Now().Add(time.Hour)
				arg := &CancelOrdersByClientOrderIDRequest{Cancels: []CancelByClientOrderIDRequest{{Asset: 0, ClientOrderID: strings.ToUpper(testClientOrderID)}, {Asset: 1, ClientOrderID: testPriorityClientOrderID}}, Fast: true, ExpiresAfter: expires}
				statuses, err := ex.cancelOrdersByClientOrderID(t.Context(), arg, overWebsocket)
				require.ErrorIs(t, err, tc.err, "cancelOrdersByClientOrderID must return the action result")
				assert.Equal(t, tc.expected, statuses, "cancelOrdersByClientOrderID should preserve status order")
				assert.Equal(t, strings.ToUpper(testClientOrderID), arg.Cancels[0].ClientOrderID, "cancelOrdersByClientOrderID should preserve the caller's identifier")
				if overWebsocket {
					assert.Nil(t, captured.Action, "cancelOrdersByClientOrderID should leave the REST endpoint unused for websocket actions")
					sent := connection.sentRequests()
					require.Len(t, sent, 1, "cancelOrdersByClientOrderID must post one websocket action")
					var post websocketVenueRequest
					require.NoError(t, json.Unmarshal([]byte(sent[0]), &post), "Unmarshal must decode the websocket post")
					require.NoError(t, json.Unmarshal(post.Request.Payload, &captured), "Unmarshal must decode the signed action")
				} else {
					assert.Empty(t, connection.sentRequests(), "cancelOrdersByClientOrderID should leave the websocket unused for REST actions")
				}
				assert.JSONEq(t, `{"type":"cancelByCloid","cancels":[{"asset":0,"cloid":"`+testClientOrderID+`"},{"asset":1,"cloid":"`+testPriorityClientOrderID+`"}],"f":true}`, capturedAction(t, &captured), "cancelOrdersByClientOrderID should normalise identifiers and send the fast flag")
				assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "cancelOrdersByClientOrderID should act for the configured subaccount")
				assert.Equal(t, new(uint64(expires.UnixMilli())), captured.ExpiresAfter, "cancelOrdersByClientOrderID should preserve the expiry")
			})
		}
	}
}

func TestModifySingleOrderInternal(t *testing.T) {
	t.Parallel()
	replacement := OrderRequest{Asset: 0, IsBuy: true, Price: 84500, Size: 0.001, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}}
	for _, overWebsocket := range []bool{false, true} {
		for _, tc := range []struct {
			name string
			arg  *ModifyOrderRequest
			err  error
		}{
			{name: "nil request", err: common.ErrNilPointer},
			{name: "missing identifier", arg: &ModifyOrderRequest{Order: replacement}, err: order.ErrOrderIDNotSet},
			{name: "conflicting identifiers", arg: &ModifyOrderRequest{OrderID: 1, ClientOrderID: testClientOrderID, Order: replacement}, err: errOrderIdentifiersConflict},
			{name: "invalid client identifier", arg: &ModifyOrderRequest{ClientOrderID: "0x1", Order: replacement}, err: errClientOrderIDInvalid},
			{name: "invalid replacement", arg: &ModifyOrderRequest{OrderID: 1}, err: order.ErrAmountIsInvalid},
			{name: "a limit replacement without a size", arg: &ModifyOrderRequest{OrderID: 1, AlwaysPlace: true, Order: OrderRequest{Price: 84500, ReduceOnly: true, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}}}, err: order.ErrAmountIsInvalid},
			{name: "a trigger replacement without a size that can open a position", arg: &ModifyOrderRequest{OrderID: 1, AlwaysPlace: true, Order: OrderRequest{Price: 84500, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 84000, TakeProfitStopLoss: TriggerStopLoss}}}, err: order.ErrAmountIsInvalid},
			{name: "a reduce-only trigger replacement with a negative size", arg: &ModifyOrderRequest{OrderID: 1, Order: OrderRequest{Price: 84500, Size: -1, ReduceOnly: true, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 84000, TakeProfitStopLoss: TriggerStopLoss}}}, err: order.ErrAmountIsInvalid},
			{name: "expired action", arg: &ModifyOrderRequest{OrderID: 1, Order: replacement, ExpiresAfter: time.Unix(1, 0)}, err: errExpiresAfterPassed},
		} {
			t.Run(tc.name+"/websocket="+strconv.FormatBool(overWebsocket), func(t *testing.T) {
				t.Parallel()
				assert.ErrorIs(t, new(Exchange).modifySingleOrder(t.Context(), tc.arg, overWebsocket), tc.err, "modifySingleOrder should reject invalid requests before sending")
			})
		}
		for _, tc := range []struct {
			name          string
			orderID       uint64
			clientOrderID string
			alwaysPlace   bool
			response      string
			err           error
			action        string
		}{
			{name: "order identifier", orderID: 1, alwaysPlace: true, response: defaultActionResponse, action: `{"type":"modify","oid":1,"order":{"a":0,"b":true,"p":"84500","s":"0.001","r":false,"t":{"limit":{"tif":"Gtc"}}},"a":true}`},
			{name: "client identifier", clientOrderID: strings.ToUpper(testClientOrderID), response: defaultActionResponse, action: `{"type":"modify","oid":"` + testClientOrderID + `","order":{"a":0,"b":true,"p":"84500","s":"0.001","r":false,"t":{"limit":{"tif":"Gtc"}}}}`},
			{name: "rejected action", orderID: 1, response: rejectedActionResponse, err: errActionResponse, action: `{"type":"modify","oid":1,"order":{"a":0,"b":true,"p":"84500","s":"0.001","r":false,"t":{"limit":{"tif":"Gtc"}}}}`},
		} {
			t.Run(tc.name+"/websocket="+strconv.FormatBool(overWebsocket), func(t *testing.T) {
				t.Parallel()
				var captured SignedActionRequest
				ex := newActionServerExchange(t, subAccountCredentials(), &captured, tc.response)
				connection := &websocketConnectionFixture{exchange: ex, reply: replyToPost(`{"type":"action","payload":` + tc.response + `}`)}
				ex.websocketPostConnection = connection
				expires := time.Now().Add(time.Hour)
				err := ex.modifySingleOrder(t.Context(), &ModifyOrderRequest{OrderID: tc.orderID, ClientOrderID: tc.clientOrderID, Order: replacement, AlwaysPlace: tc.alwaysPlace, ExpiresAfter: expires}, overWebsocket)
				require.ErrorIs(t, err, tc.err, "modifySingleOrder must return the action result")
				if overWebsocket {
					assert.Nil(t, captured.Action, "modifySingleOrder should leave the REST endpoint unused for websocket actions")
					sent := connection.sentRequests()
					require.Len(t, sent, 1, "modifySingleOrder must post one websocket action")
					var post websocketVenueRequest
					require.NoError(t, json.Unmarshal([]byte(sent[0]), &post), "Unmarshal must decode the websocket post")
					require.NoError(t, json.Unmarshal(post.Request.Payload, &captured), "Unmarshal must decode the signed action")
				} else {
					assert.Empty(t, connection.sentRequests(), "modifySingleOrder should leave the websocket unused for REST actions")
				}
				assert.JSONEq(t, tc.action, capturedAction(t, &captured), "modifySingleOrder should serialise the identifier and replacement")
				assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "modifySingleOrder should act for the configured subaccount")
				assert.Equal(t, new(uint64(expires.UnixMilli())), captured.ExpiresAfter, "modifySingleOrder should preserve the expiry")
			})
		}
	}
}

func TestModifyOrdersInternal(t *testing.T) {
	t.Parallel()
	replacement := OrderRequest{Asset: 0, Price: 79500, Size: 0.001, ReduceOnly: true, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 80500, TakeProfitStopLoss: TriggerStopLoss}}
	for _, overWebsocket := range []bool{false, true} {
		for _, tc := range []struct {
			name string
			arg  *ModifyOrdersRequest
			err  error
		}{
			{name: "nil request", err: common.ErrNilPointer},
			{name: "empty batch", arg: &ModifyOrdersRequest{}, err: errNoActionItems},
			{name: "more replacements than one action takes", arg: &ModifyOrdersRequest{Modifies: slices.Repeat([]OrderModification{{OrderID: 1, Order: replacement}}, maximumActionBatchSize+1)}, err: errActionBatchTooLarge},
			{name: "invalid second identifier", arg: &ModifyOrdersRequest{Modifies: []OrderModification{{OrderID: 1, Order: replacement}, {Order: replacement}}}, err: order.ErrOrderIDNotSet},
			{name: "invalid second replacement", arg: &ModifyOrdersRequest{Modifies: []OrderModification{{OrderID: 1, Order: replacement}, {OrderID: 2}}}, err: order.ErrAmountIsInvalid},
			{name: "a limit replacement without a size", arg: &ModifyOrdersRequest{AlwaysPlace: true, Modifies: []OrderModification{{OrderID: 1, Order: OrderRequest{Price: 79500, ReduceOnly: true, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}}}}}, err: order.ErrAmountIsInvalid},
			{name: "a trigger replacement without a size that can open a position", arg: &ModifyOrdersRequest{AlwaysPlace: true, Modifies: []OrderModification{{OrderID: 1, Order: OrderRequest{Price: 79500, Trigger: replacement.Trigger}}}}, err: order.ErrAmountIsInvalid},
			{name: "a reduce-only trigger replacement with a negative size", arg: &ModifyOrdersRequest{Modifies: []OrderModification{{OrderID: 1, Order: OrderRequest{Price: 79500, Size: -1, ReduceOnly: true, Trigger: replacement.Trigger}}}}, err: order.ErrAmountIsInvalid},
			{name: "a second trigger replacement without a size that can open a position", arg: &ModifyOrdersRequest{AlwaysPlace: true, Modifies: []OrderModification{{OrderID: 1, Order: replacement}, {OrderID: 2, Order: OrderRequest{Price: 79500, Trigger: replacement.Trigger}}}}, err: order.ErrAmountIsInvalid},
			{name: "expired action", arg: &ModifyOrdersRequest{Modifies: []OrderModification{{OrderID: 1, Order: replacement}}, ExpiresAfter: time.Unix(1, 0)}, err: errExpiresAfterPassed},
		} {
			t.Run(tc.name+"/websocket="+strconv.FormatBool(overWebsocket), func(t *testing.T) {
				t.Parallel()
				statuses, err := new(Exchange).modifyOrders(t.Context(), tc.arg, overWebsocket)
				assert.ErrorIs(t, err, tc.err, "modifyOrders should reject invalid requests before sending")
				assert.Nil(t, statuses, "modifyOrders should return no statuses for invalid requests")
			})
		}
		for _, tc := range []struct {
			name     string
			response string
			expected []OrderActionStatusResponse
			err      error
		}{
			{name: "mixed statuses", response: statusesResponse("order", `{"resting":{"oid":3}}`, `{"error":"Order not found"}`), expected: []OrderActionStatusResponse{{Resting: &RestingOrderStatus{OrderID: 3}}, {Error: "Order not found"}}},
			{name: "rejected action", response: rejectedActionResponse, err: errActionResponse},
			{name: "missing statuses", response: statusesResponse("order"), err: errActionStatusCount},
		} {
			t.Run(tc.name+"/websocket="+strconv.FormatBool(overWebsocket), func(t *testing.T) {
				t.Parallel()
				var captured SignedActionRequest
				ex := newActionServerExchange(t, subAccountCredentials(), &captured, tc.response)
				connection := &websocketConnectionFixture{exchange: ex, reply: replyToPost(`{"type":"action","payload":` + tc.response + `}`)}
				ex.websocketPostConnection = connection
				expires := time.Now().Add(time.Hour)
				statuses, err := ex.modifyOrders(t.Context(), &ModifyOrdersRequest{Modifies: []OrderModification{{OrderID: 1, Order: replacement}, {ClientOrderID: strings.ToUpper(testClientOrderID), Order: replacement}}, AlwaysPlace: true, ExpiresAfter: expires}, overWebsocket)
				require.ErrorIs(t, err, tc.err, "modifyOrders must return the action result")
				assert.Equal(t, tc.expected, statuses, "modifyOrders should preserve replacement status order")
				if overWebsocket {
					assert.Nil(t, captured.Action, "modifyOrders should leave the REST endpoint unused for websocket actions")
					sent := connection.sentRequests()
					require.Len(t, sent, 1, "modifyOrders must post one websocket action")
					var post websocketVenueRequest
					require.NoError(t, json.Unmarshal([]byte(sent[0]), &post), "Unmarshal must decode the websocket post")
					require.NoError(t, json.Unmarshal(post.Request.Payload, &captured), "Unmarshal must decode the signed action")
				} else {
					assert.Empty(t, connection.sentRequests(), "modifyOrders should leave the websocket unused for REST actions")
				}
				assert.JSONEq(t, `{"type":"batchModify","modifies":[{"oid":1,"order":{"a":0,"b":false,"p":"79500","s":"0.001","r":true,"t":{"trigger":{"isMarket":true,"triggerPx":"80500","tpsl":"sl"}}}},{"oid":"`+testClientOrderID+`","order":{"a":0,"b":false,"p":"79500","s":"0.001","r":true,"t":{"trigger":{"isMarket":true,"triggerPx":"80500","tpsl":"sl"}}}}],"a":true}`, capturedAction(t, &captured), "modifyOrders should serialise every identifier and replacement")
				assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "modifyOrders should act for the configured subaccount")
				assert.Equal(t, new(uint64(expires.UnixMilli())), captured.ExpiresAfter, "modifyOrders should preserve the expiry")
			})
		}
	}
}

// A replaced position TP/SL order keeps the zero size with which it covers the whole position: as a market stop loss,
// this replacement is the wire order of a modify Hyperliquid accepted live
func TestModifyWholePositionInternal(t *testing.T) {
	t.Parallel()
	for _, trigger := range []TriggerOrderType{
		{IsMarket: true, TriggerPrice: 0.004603, TakeProfitStopLoss: TriggerStopLoss},
		{TriggerPrice: 0.004603, TakeProfitStopLoss: TriggerStopLoss},
		{IsMarket: true, TriggerPrice: 0.004603, TakeProfitStopLoss: TriggerTakeProfit},
		{TriggerPrice: 0.004603, TakeProfitStopLoss: TriggerTakeProfit},
	} {
		replacement := OrderRequest{Asset: 15, Price: 0.004142, ReduceOnly: true, Trigger: &trigger}
		wire := `{"a":15,"b":false,"p":"0.004142","s":"0","r":true,"t":{"trigger":{"isMarket":` + strconv.FormatBool(trigger.IsMarket) + `,"triggerPx":"0.004603","tpsl":"` + trigger.TakeProfitStopLoss + `"}}}`
		for _, tc := range []struct {
			name, response, action string
			send                   func(ctx context.Context, ex *Exchange, overWebsocket bool) error
		}{
			{
				name:     "single",
				response: defaultActionResponse,
				action:   `{"type":"modify","oid":590614445410,"order":` + wire + `,"a":true}`,
				send: func(ctx context.Context, ex *Exchange, overWebsocket bool) error {
					return ex.modifySingleOrder(ctx, &ModifyOrderRequest{OrderID: 590614445410, Order: replacement, AlwaysPlace: true}, overWebsocket)
				},
			},
			{
				name:     "batch",
				response: statusesResponse("order", `{"resting":{"oid":8}}`, `{"resting":{"oid":590614517098}}`),
				action:   `{"type":"batchModify","modifies":[{"oid":7,"order":{"a":0,"b":true,"p":"84500","s":"0.001","r":false,"t":{"limit":{"tif":"Gtc"}}}},{"oid":590614445410,"order":` + wire + `}],"a":true}`,
				send: func(ctx context.Context, ex *Exchange, overWebsocket bool) error {
					limit := OrderRequest{Asset: 0, IsBuy: true, Price: 84500, Size: 0.001, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}}
					_, err := ex.modifyOrders(ctx, &ModifyOrdersRequest{Modifies: []OrderModification{{OrderID: 7, Order: limit}, {OrderID: 590614445410, Order: replacement}}, AlwaysPlace: true}, overWebsocket)
					return err
				},
			},
		} {
			for _, overWebsocket := range []bool{false, true} {
				t.Run(tc.name+"/market="+strconv.FormatBool(trigger.IsMarket)+"/"+trigger.TakeProfitStopLoss+"/websocket="+strconv.FormatBool(overWebsocket), func(t *testing.T) {
					t.Parallel()
					var captured SignedActionRequest
					ex := newActionServerExchange(t, subAccountCredentials(), &captured, tc.response)
					connection := &websocketConnectionFixture{exchange: ex, reply: replyToPost(`{"type":"action","payload":` + tc.response + `}`)}
					ex.websocketPostConnection = connection
					require.NoError(t, tc.send(t.Context(), ex, overWebsocket), "the modify must send a whole-position replacement")
					if overWebsocket {
						sent := connection.sentRequests()
						require.Len(t, sent, 1, "the modify must post one websocket action")
						var post websocketVenueRequest
						require.NoError(t, json.Unmarshal([]byte(sent[0]), &post), "Unmarshal must decode the websocket post")
						require.NoError(t, json.Unmarshal(post.Request.Payload, &captured), "Unmarshal must decode the signed action")
					}
					assert.JSONEq(t, tc.action, capturedAction(t, &captured), "the modify should keep the replacement's zero size")
				})
			}
		}
	}
}

func TestPlaceOrdersInternal(t *testing.T) {
	t.Parallel()
	limit := OrderRequest{Asset: 0, IsBuy: true, Price: 85000, Size: 0.001, Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}}
	// A position TP/SL order without a size covers the whole position, as Hyperliquid's app places one
	wholePosition := OrderRequest{Asset: 0, Price: 73800, ReduceOnly: true, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 82000, TakeProfitStopLoss: TriggerTakeProfit}}
	for _, overWebsocket := range []bool{false, true} {
		for _, tc := range []struct {
			name string
			arg  *PlaceOrdersRequest
			err  error
		}{
			{name: "nil request", err: common.ErrNilPointer},
			{name: "empty batch", arg: &PlaceOrdersRequest{}, err: errNoActionItems},
			{name: "unknown grouping", arg: &PlaceOrdersRequest{Orders: []OrderRequest{limit}, Grouping: "unknown"}, err: errInvalidGrouping},
			{name: "invalid priority", arg: &PlaceOrdersRequest{Orders: []OrderRequest{limit}, PriorityRate: maximumPriorityRate + 1}, err: errPriorityRateInvalid},
			{name: "invalid second order", arg: &PlaceOrdersRequest{Orders: []OrderRequest{limit, {Price: 1}}}, err: order.ErrAmountIsInvalid},
			{name: "more orders than one action takes", arg: &PlaceOrdersRequest{Orders: slices.Repeat([]OrderRequest{limit}, maximumActionBatchSize+1)}, err: errActionBatchTooLarge},
			{name: "invalid builder", arg: &PlaceOrdersRequest{Orders: []OrderRequest{limit}, Builder: &BuilderFee{Builder: "invalid"}}, err: errInvalidAddress},
			{name: "excessive builder fee", arg: &PlaceOrdersRequest{Orders: []OrderRequest{limit}, Builder: &BuilderFee{Builder: testBuilderAddress, Fee: maximumPerpetualBuilderFee + 1}}, err: errBuilderFeeInvalid},
			{name: "expired action", arg: &PlaceOrdersRequest{Orders: []OrderRequest{limit}, ExpiresAfter: time.Unix(1, 0)}, err: errExpiresAfterPassed},
			{name: "a whole-position trigger order outside a position grouping", arg: &PlaceOrdersRequest{Orders: []OrderRequest{wholePosition}, Grouping: GroupingNormalTPSL}, err: order.ErrAmountIsInvalid},
			{name: "a limit order without a size in a position grouping", arg: &PlaceOrdersRequest{Orders: []OrderRequest{{Price: 85000, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}}}, Grouping: GroupingPositionTPSL}, err: order.ErrAmountIsInvalid},
			{name: "a negative size in a position grouping", arg: &PlaceOrdersRequest{Orders: []OrderRequest{{Price: 73800, Size: -1, ReduceOnly: true, Trigger: wholePosition.Trigger}}, Grouping: GroupingPositionTPSL}, err: order.ErrAmountIsInvalid},
		} {
			t.Run(tc.name+"/websocket="+strconv.FormatBool(overWebsocket), func(t *testing.T) {
				t.Parallel()
				statuses, err := new(Exchange).placeOrders(t.Context(), tc.arg, overWebsocket)
				assert.ErrorIs(t, err, tc.err, "placeOrders should reject invalid requests before sending")
				assert.Nil(t, statuses, "placeOrders should return no statuses for invalid requests")
			})
		}
		for _, tc := range []struct {
			name         string
			grouping     string
			priorityRate uint64
			builder      *BuilderFee
			wireGrouping string
			response     string
			err          error
		}{
			{name: "default grouping", wireGrouping: `"na"`},
			{name: "explicit grouping", grouping: GroupingNone, wireGrouping: `"na"`},
			{name: "normal TP SL", grouping: GroupingNormalTPSL, wireGrouping: `"normalTpsl"`},
			{name: "position TP SL", grouping: GroupingPositionTPSL, wireGrouping: `"positionTpsl"`},
			{name: "priority and builder", priorityRate: maximumPriorityRate, builder: &BuilderFee{Builder: strings.ToUpper(testBuilderAddress), Fee: maximumPerpetualBuilderFee}, wireGrouping: `{"p":100000000}`},
			{name: "rejected action", wireGrouping: `"na"`, response: rejectedActionResponse, err: errActionResponse},
			{name: "missing statuses", wireGrouping: `"na"`, response: statusesResponse("order"), err: errActionStatusCount},
		} {
			t.Run(tc.name+"/websocket="+strconv.FormatBool(overWebsocket), func(t *testing.T) {
				t.Parallel()
				response := tc.response
				if response == "" {
					response = statusesResponse("order", `{"filled":{"totalSz":"0.001","avgPx":"85000","oid":1}}`, `{"error":"Insufficient margin"}`)
				}
				var captured SignedActionRequest
				ex := newActionServerExchange(t, subAccountCredentials(), &captured, response)
				connection := &websocketConnectionFixture{exchange: ex, reply: replyToPost(`{"type":"action","payload":` + response + `}`)}
				ex.websocketPostConnection = connection
				expires := time.Now().Add(time.Hour)
				statuses, err := ex.placeOrders(t.Context(), &PlaceOrdersRequest{Orders: []OrderRequest{limit, limit}, Grouping: tc.grouping, PriorityRate: tc.priorityRate, Builder: tc.builder, ExpiresAfter: expires}, overWebsocket)
				require.ErrorIs(t, err, tc.err, "placeOrders must return the action result")
				if tc.err == nil {
					assert.Equal(t, []OrderActionStatusResponse{{Filled: &FilledOrderStatus{TotalSize: 0.001, AveragePrice: 85000, OrderID: 1}}, {Error: "Insufficient margin"}}, statuses, "placeOrders should preserve each order's status")
				} else {
					assert.Nil(t, statuses, "placeOrders should return no statuses for an invalid response")
				}
				if overWebsocket {
					assert.Nil(t, captured.Action, "placeOrders should leave the REST endpoint unused for websocket actions")
					sent := connection.sentRequests()
					require.Len(t, sent, 1, "placeOrders must post one websocket action")
					var post websocketVenueRequest
					require.NoError(t, json.Unmarshal([]byte(sent[0]), &post), "Unmarshal must decode the websocket post")
					require.NoError(t, json.Unmarshal(post.Request.Payload, &captured), "Unmarshal must decode the signed action")
				} else {
					assert.Empty(t, connection.sentRequests(), "placeOrders should leave the websocket unused for REST actions")
				}
				expected := `{"type":"order","orders":[{"a":0,"b":true,"p":"85000","s":"0.001","r":false,"t":{"limit":{"tif":"Ioc"}}},{"a":0,"b":true,"p":"85000","s":"0.001","r":false,"t":{"limit":{"tif":"Ioc"}}}],"grouping":` + tc.wireGrouping
				if tc.builder != nil {
					expected += `,"builder":{"b":"` + testBuilderAddress + `","f":100}`
				}
				assert.JSONEq(t, expected+`}`, capturedAction(t, &captured), "placeOrders should serialise every order and its grouping and builder")
				assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "placeOrders should act for the configured subaccount")
				assert.Equal(t, new(uint64(expires.UnixMilli())), captured.ExpiresAfter, "placeOrders should preserve the expiry")
			})
		}
		t.Run("whole position TP SL/websocket="+strconv.FormatBool(overWebsocket), func(t *testing.T) {
			t.Parallel()
			response := statusesResponse("order", `"waitingForTrigger"`)
			var captured SignedActionRequest
			ex := newActionServerExchange(t, subAccountCredentials(), &captured, response)
			connection := &websocketConnectionFixture{exchange: ex, reply: replyToPost(`{"type":"action","payload":` + response + `}`)}
			ex.websocketPostConnection = connection
			_, err := ex.placeOrders(t.Context(), &PlaceOrdersRequest{Orders: []OrderRequest{wholePosition}, Grouping: GroupingPositionTPSL}, overWebsocket)
			require.NoError(t, err, "placeOrders must place a whole-position TP/SL order")
			if overWebsocket {
				sent := connection.sentRequests()
				require.Len(t, sent, 1, "placeOrders must post one websocket action")
				var post websocketVenueRequest
				require.NoError(t, json.Unmarshal([]byte(sent[0]), &post), "Unmarshal must decode the websocket post")
				require.NoError(t, json.Unmarshal(post.Request.Payload, &captured), "Unmarshal must decode the signed action")
			}
			assert.JSONEq(t, `{"type":"order","orders":[{"a":0,"b":false,"p":"73800","s":"0","r":true,"t":{"trigger":{"isMarket":true,"triggerPx":"82000","tpsl":"tp"}}}],"grouping":"positionTpsl"}`, capturedAction(t, &captured), "placeOrders should send a whole-position TP/SL order with a zero size")
		})
	}
}

func TestUpdateLeverage(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.UpdateLeverage(t.Context(), nil), common.ErrNilPointer, "UpdateLeverage must reject a nil request")
	require.ErrorIs(t, e.UpdateLeverage(t.Context(), &UpdateLeverageRequest{}), errInvalidLeverage, "UpdateLeverage must reject zero leverage")

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
	require.NoError(t, ex.UpdateLeverage(t.Context(), &UpdateLeverageRequest{Asset: 1, Leverage: 5, ExpiresAfter: time.Now().Add(time.Minute)}), "UpdateLeverage must not error")
	assert.JSONEq(t, `{"type":"updateLeverage","asset":1,"isCross":false,"leverage":5}`, capturedAction(t, &captured), "UpdateLeverage should send the leverage")
	assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "UpdateLeverage should act for the configured subaccount")
	assert.NotNil(t, captured.ExpiresAfter, "UpdateLeverage should send the expiry")

	arg := &UpdateLeverageRequest{Asset: 0, IsCross: true, Leverage: 20}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		// Setting BTC's current margin mode and leverage leaves the account as it was
		address, err := e.getWatchAddress(t.Context())
		require.NoError(t, err, "getWatchAddress must not error")
		data, err := e.GetActiveAssetData(t.Context(), address, "BTC")
		require.NoError(t, err, "GetActiveAssetData must not error")
		arg = &UpdateLeverageRequest{Asset: 0, IsCross: data.Leverage.Type == "cross", Leverage: data.Leverage.Value}
	}
	assert.NoError(t, e.UpdateLeverage(t.Context(), arg), "UpdateLeverage should not error")
}

func TestUpdateIsolatedMargin(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.UpdateIsolatedMargin(t.Context(), nil), common.ErrNilPointer, "UpdateIsolatedMargin must reject a nil request")
	require.ErrorIs(t, e.UpdateIsolatedMargin(t.Context(), &UpdateIsolatedMarginRequest{}), errMarginChangeInvalid, "UpdateIsolatedMargin must reject a zero margin change")

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
	require.NoError(t, ex.UpdateIsolatedMargin(t.Context(), &UpdateIsolatedMarginRequest{Asset: 1, SignedNotional: -1000000}), "UpdateIsolatedMargin must not error")
	assert.JSONEq(t, `{"type":"updateIsolatedMargin","asset":1,"isBuy":true,"ntli":-1000000}`, capturedAction(t, &captured), "UpdateIsolatedMargin should send a signed margin change")
	assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "UpdateIsolatedMargin should act for the configured subaccount")
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		return ex.UpdateIsolatedMargin(ctx, &UpdateIsolatedMarginRequest{Asset: 1, SignedNotional: 1000000, ExpiresAfter: expiresAfter})
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		if position := liveBTCPosition(t); position == nil || position.Leverage.Type != "isolated" {
			t.Skip("Live UpdateIsolatedMargin needs an isolated BTC position")
		}
	}
	require.NoError(t, e.UpdateIsolatedMargin(t.Context(), &UpdateIsolatedMarginRequest{Asset: 0, SignedNotional: 2000000}), "UpdateIsolatedMargin must not error")
	if !mockTests || e.HTTPRecording {
		assert.NoError(t, e.UpdateIsolatedMargin(t.Context(), &UpdateIsolatedMarginRequest{Asset: 0, SignedNotional: -2000000}), "UpdateIsolatedMargin should remove the margin the live test added")
	}
}

func TestTopUpIsolatedOnlyMargin(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.TopUpIsolatedOnlyMargin(t.Context(), nil), common.ErrNilPointer, "TopUpIsolatedOnlyMargin must reject a nil request")
	// Serial, as parallel cases would start only after the TopUpIsolatedOnlyMargin calls below
	for _, leverage := range []float64{0, -1, math.NaN()} {
		t.Run(strconv.FormatFloat(leverage, 'g', -1, 64), func(t *testing.T) {
			assert.ErrorIsf(t, e.TopUpIsolatedOnlyMargin(t.Context(), &TopUpIsolatedOnlyMarginRequest{Leverage: leverage}), errTargetLeverageInvalid, "TopUpIsolatedOnlyMargin should reject leverage %v", leverage)
		})
	}

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
	require.NoError(t, ex.TopUpIsolatedOnlyMargin(t.Context(), &TopUpIsolatedOnlyMarginRequest{Asset: 3, Leverage: 0.5}), "TopUpIsolatedOnlyMargin must not error")
	assert.JSONEq(t, `{"type":"topUpIsolatedOnlyMargin","asset":3,"leverage":"0.5"}`, capturedAction(t, &captured), "TopUpIsolatedOnlyMargin should send the target leverage as a decimal string")
	assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "TopUpIsolatedOnlyMargin should act for the configured subaccount")
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		return ex.TopUpIsolatedOnlyMargin(ctx, &TopUpIsolatedOnlyMarginRequest{Asset: 3, Leverage: 0.5, ExpiresAfter: expiresAfter})
	})

	arg := &TopUpIsolatedOnlyMarginRequest{Asset: 3, Leverage: 1.5}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		arg = liveIsolatedOnlyTopUp(t)
	}
	assert.NoError(t, e.TopUpIsolatedOnlyMargin(t.Context(), arg), "TopUpIsolatedOnlyMargin should not error")
}

//nolint:tparallel // The cases must run in order, before the later SendAsset calls
func TestSendAsset(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the SendAsset calls below
	for _, tc := range []struct {
		name string
		arg  *SendAssetRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "an invalid destination", arg: &SendAssetRequest{Destination: "invalid", Amount: 1}, err: errInvalidAddress},
		{name: "the zero address as destination", arg: &SendAssetRequest{Destination: testZeroAddress, Amount: 1}, err: errInvalidAddress},
		{name: "no amount", arg: &SendAssetRequest{Destination: testWithdrawalAddress}, err: errTransferAmountInvalid},
		{name: "no token", arg: &SendAssetRequest{Destination: testWithdrawalAddress, Amount: 1}, err: errTransferTokenInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.SendAsset(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "SendAsset should reject a request with %s", tc.name)
		})
	}
	valid := &SendAssetRequest{Destination: testWithdrawalAddress, Token: currency.USDC, Amount: 1}
	_, err := newActionServerExchange(t, agentCredentials(), new(SignedActionRequest), defaultActionResponse).SendAsset(t.Context(), valid)
	assert.ErrorIs(t, err, errUserSignedMasterRequired, "SendAsset should require the account's own key")
	_, err = newActionServerExchange(t, unownedSubAccountCredentials(), new(SignedActionRequest), defaultActionResponse).SendAsset(t.Context(), valid)
	assert.ErrorIs(t, err, errOwnedSubAccountRequired, "SendAsset should reject a configured subaccount the account does not own")

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
	// The cases share ex and its recording server in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name string
		arg  *SendAssetRequest
		err  error
	}{
		{name: "an unregistered DEX", arg: &SendAssetRequest{Destination: testWithdrawalAddress, SourceDEX: "abc", Token: currency.USDC, Amount: 1}, err: errTransferDEXInvalid},
		{name: "a token that is not the DEX's collateral", arg: &SendAssetRequest{Destination: testWithdrawalAddress, DestinationDEX: "xyz", Token: currency.HYPE, Amount: 1}, err: errTransferTokenInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ex.SendAsset(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "SendAsset should reject a request with %s", tc.name)
		})
	}
	nonce, err := ex.SendAsset(t.Context(), &SendAssetRequest{Destination: testWithdrawalAddress, SourceDEX: "SPOT", DestinationDEX: "xyz", Token: currency.USDC, Amount: 1.5})
	require.NoError(t, err, "SendAsset must not error")
	exp := `{"type":"sendAsset","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","destination":"` + testWithdrawalAddress + `","sourceDex":"spot","destinationDex":"xyz","token":"USDC","amount":"1.5","fromSubAccount":"` + testSubAccountAddress + `","nonce":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "SendAsset should send from the configured subaccount")
	assert.Empty(t, captured.VaultAddress, "SendAsset should not send a vault address")

	arg := &SendAssetRequest{Destination: testWithdrawalAddress, DestinationDEX: "spot", Token: currency.USDC, Amount: 10}
	userSigned := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, userSigned, mockTests, canManipulateRealOrders)
	useFixtureNonce(userSigned)
	if !mockTests || userSigned.HTTPRecording {
		skipLiveUnlessAccountSigner(t, userSigned)
		// Funds sent to the mock responses' placeholder would be lost, so the live test moves 1 USDC between the account's
		// own perpetual and spot balances
		arg.Destination, arg.Amount = liveAccountAddress(t, userSigned), 1
	}
	nonce, err = userSigned.SendAsset(t.Context(), arg)
	require.NoError(t, err, "SendAsset must not error")
	assertUserSignedNonce(t, userSigned, nonce)
}

//nolint:tparallel // The cases must run in order, before the later AgentSendAsset calls
func TestAgentSendAsset(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the AgentSendAsset calls below
	for _, tc := range []struct {
		name string
		arg  *AgentSendAssetRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "an invalid destination", arg: &AgentSendAssetRequest{Destination: "invalid", Amount: 1}, err: errInvalidAddress},
		{name: "the zero address as destination", arg: &AgentSendAssetRequest{Destination: testZeroAddress, Amount: 1}, err: errInvalidAddress},
		{name: "no amount", arg: &AgentSendAssetRequest{Destination: testWithdrawalAddress}, err: errTransferAmountInvalid},
		{name: "no token", arg: &AgentSendAssetRequest{Destination: testWithdrawalAddress, Amount: 1}, err: errTransferTokenInvalid},
		{name: "a passed expiry", arg: &AgentSendAssetRequest{Destination: testWithdrawalAddress, Token: currency.USDC, Amount: 1, ExpiresAfter: time.Now().Add(-time.Second)}, err: errExpiresAfterPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.AgentSendAsset(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "AgentSendAsset should reject a request with %s", tc.name)
		})
	}
	valid := &AgentSendAssetRequest{Destination: testWithdrawalAddress, Token: currency.USDC, Amount: 1}
	_, err := newActionServerExchange(t, &accounts.Credentials{Key: testAccountAddress}, new(SignedActionRequest), defaultActionResponse).AgentSendAsset(t.Context(), valid)
	assert.ErrorIs(t, err, errPrivateKeyRequired, "AgentSendAsset should require a private key")
	_, err = newActionServerExchange(t, unownedSubAccountCredentials(), new(SignedActionRequest), defaultActionResponse).AgentSendAsset(t.Context(), valid)
	assert.ErrorIs(t, err, errOwnedSubAccountRequired, "AgentSendAsset should reject a configured subaccount the account does not own")
	_, err = newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), rejectedActionResponse).AgentSendAsset(t.Context(), valid)
	assert.ErrorIs(t, err, errActionResponse, "AgentSendAsset should return a rejected action")

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
	_, err = ex.AgentSendAsset(t.Context(), &AgentSendAssetRequest{Destination: testWithdrawalAddress, SourceDEX: "xyz", Token: currency.HYPE, Amount: 1})
	assert.ErrorIs(t, err, errTransferTokenInvalid, "AgentSendAsset should reject a token that is not the DEX's collateral")
	expiresAfter := time.Now().Add(time.Hour)
	nonce, err := ex.AgentSendAsset(t.Context(), &AgentSendAssetRequest{Destination: testWithdrawalAddress, SourceDEX: "xyz", DestinationDEX: "spot", Token: currency.USDC, Amount: 2, ExpiresAfter: expiresAfter})
	require.NoError(t, err, "AgentSendAsset must not error")
	exp := `{"type":"agentSendAsset","destination":"` + testWithdrawalAddress + `","sourceDex":"xyz","destinationDex":"spot","token":"USDC","amount":"2","fromSubAccount":"` + testSubAccountAddress + `","nonce":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "AgentSendAsset should sign the request nonce inside the action")
	assert.Equal(t, nonce, captured.Nonce, "AgentSendAsset should send the action's nonce as the request nonce")
	assert.Empty(t, captured.VaultAddress, "AgentSendAsset should not act for the vault")
	assert.Equal(t, new(uint64(expiresAfter.UnixMilli())), captured.ExpiresAfter, "AgentSendAsset should send the expiry")
	action := AgentSendAssetAction{Type: "agentSendAsset", Destination: testWithdrawalAddress, SourceDEX: "xyz", DestinationDEX: "spot", Token: "USDC", Amount: "2", FromSubAccount: testSubAccountAddress, Nonce: nonce}
	signature, err := signL1Action(testPrivateKey, action, "", nonce, new(uint64(expiresAfter.UnixMilli())), true)
	require.NoError(t, err, "signL1Action must not error")
	assert.Equal(t, signature, captured.Signature, "AgentSendAsset should sign the action holding its nonce, with the expiry and without the vault")

	arg := &AgentSendAssetRequest{Destination: testWithdrawalAddress, SourceDEX: "spot", Token: currency.USDC, Amount: 10}
	userSigned := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, userSigned, mockTests, canManipulateRealOrders)
	useFixtureNonce(userSigned)
	if !mockTests || userSigned.HTTPRecording {
		skipLiveWithoutPrivateKey(t, userSigned)
		credentials, credentialsErr := userSigned.GetCredentials(t.Context())
		require.NoError(t, credentialsErr, "GetCredentials must not error")
		if credentials.SubAccount != "" {
			t.Skip("Live AgentSendAsset moves the account's own funds, so it needs apiCredentials without a subaccount or vault")
		}
		// Hyperliquid requires the destination to be the sending account, so the live test moves 1 USDC between the
		// account's own spot and perpetual balances
		arg.Destination, arg.Amount = liveAccountAddress(t, userSigned), 1
	}
	nonce, err = userSigned.AgentSendAsset(t.Context(), arg)
	require.NoError(t, err, "AgentSendAsset must not error")
	assertUserSignedNonce(t, userSigned, nonce)
}

//nolint:tparallel // The cases must run in order, before the later SendToEVMWithData calls
func TestSendToEVMWithData(t *testing.T) {
	t.Parallel()
	valid := SendToEVMWithDataRequest{Token: currency.USDC, Amount: 5, SourceDEX: "spot", DestinationRecipient: testWithdrawalAddress, AddressEncoding: AddressEncodingHex, DestinationChainID: 999, GasLimit: 200000}
	// Serial, as parallel cases would start only after the SendToEVMWithData calls below
	for _, tc := range []struct {
		name   string
		mutate func(*SendToEVMWithDataRequest)
		err    error
	}{
		{name: "no amount", mutate: func(r *SendToEVMWithDataRequest) { r.Amount = 0 }, err: errTransferAmountInvalid},
		{name: "no token", mutate: func(r *SendToEVMWithDataRequest) { r.Token = currency.EMPTYCODE }, err: errTransferTokenInvalid},
		{name: "an unknown address encoding", mutate: func(r *SendToEVMWithDataRequest) { r.AddressEncoding = "bech32" }, err: errAddressEncodingInvalid},
		{name: "an unprefixed hex recipient", mutate: func(r *SendToEVMWithDataRequest) { r.DestinationRecipient = testWithdrawalAddress[2:] }, err: errDestinationRecipientInvalid},
		{name: "an invalid hex recipient", mutate: func(r *SendToEVMWithDataRequest) { r.DestinationRecipient = "0xzz" }, err: errDestinationRecipientInvalid},
		{name: "an empty hex recipient", mutate: func(r *SendToEVMWithDataRequest) { r.DestinationRecipient = "0x" }, err: errDestinationRecipientInvalid},
		{name: "a hex recipient shorter than its prefix", mutate: func(r *SendToEVMWithDataRequest) { r.DestinationRecipient = "0" }, err: errDestinationRecipientInvalid},
		{name: "an empty hex recipient with surrounding whitespace", mutate: func(r *SendToEVMWithDataRequest) { r.DestinationRecipient = " 0x\t" }, err: errDestinationRecipientInvalid},
		{name: "a hex recipient shorter than its prefix with surrounding whitespace", mutate: func(r *SendToEVMWithDataRequest) { r.DestinationRecipient = " 0 " }, err: errDestinationRecipientInvalid},
		{name: "no base58 recipient", mutate: func(r *SendToEVMWithDataRequest) {
			r.AddressEncoding = AddressEncodingBase58
			r.DestinationRecipient = " "
		}, err: errDestinationRecipientInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arg := valid
			tc.mutate(&arg)
			_, err := e.SendToEVMWithData(t.Context(), &arg)
			assert.ErrorIsf(t, err, tc.err, "SendToEVMWithData should reject a request with %s", tc.name)
		})
	}
	_, err := e.SendToEVMWithData(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SendToEVMWithData must reject a nil request")
	_, err = newActionServerExchange(t, subAccountCredentials(), new(SignedActionRequest), defaultActionResponse).SendToEVMWithData(t.Context(), &valid)
	require.ErrorIs(t, err, errSubAccountUnsupported, "SendToEVMWithData must reject a configured subaccount")

	var captured SignedActionRequest
	ex := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse)
	// The cases share ex and its recording server in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name   string
		mutate func(*SendToEVMWithDataRequest)
		err    error
	}{
		{name: "an unregistered DEX", mutate: func(r *SendToEVMWithDataRequest) { r.SourceDEX = "abc" }, err: errTransferDEXInvalid},
		{name: "an unknown token", mutate: func(r *SendToEVMWithDataRequest) { r.Token = currency.BTC }, err: errTransferTokenInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arg := valid
			tc.mutate(&arg)
			_, err := ex.SendToEVMWithData(t.Context(), &arg)
			assert.ErrorIsf(t, err, tc.err, "SendToEVMWithData should reject a request with %s", tc.name)
		})
	}
	base58 := valid
	base58.AddressEncoding = AddressEncodingBase58
	base58.DestinationRecipient = "GCTRecipient11111111111111111111111111111111"
	nonce, err := ex.SendToEVMWithData(t.Context(), &base58)
	require.NoError(t, err, "SendToEVMWithData must not error for a base58 recipient")
	exp := `{"type":"sendToEvmWithData","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","token":"USDC:0x6d1e7cde53ba9467b783cb7c530ce054","amount":"5","sourceDex":"spot","destinationRecipient":"GCTRecipient11111111111111111111111111111111","addressEncoding":"base58","destinationChainId":999,"gasLimit":200000,"data":"0x","nonce":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "SendToEVMWithData should send empty data as 0x and keep a base58 recipient")

	upperHex := valid
	upperHex.DestinationRecipient = "0X" + strings.ToUpper(testAccountAddress[2:])
	nonce, err = ex.SendToEVMWithData(t.Context(), &upperHex)
	require.NoError(t, err, "SendToEVMWithData must not error for an upper-case hex recipient")
	exp = `{"type":"sendToEvmWithData","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","token":"USDC:0x6d1e7cde53ba9467b783cb7c530ce054","amount":"5","sourceDex":"spot","destinationRecipient":"` + testAccountAddress + `","addressEncoding":"hex","destinationChainId":999,"gasLimit":200000,"data":"0x","nonce":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "SendToEVMWithData should send a hex recipient in lower case")
	// Serial, as it shares ex and its recording server with the checks around it
	t.Run("a hex recipient with surrounding whitespace", func(t *testing.T) {
		padded := valid
		padded.DestinationRecipient = " " + testWithdrawalAddress + "\t"
		_, err := ex.SendToEVMWithData(t.Context(), &padded)
		require.NoError(t, err, "SendToEVMWithData must accept a hex recipient with surrounding whitespace")
		assert.Contains(t, capturedAction(t, &captured), `"destinationRecipient":"`+testWithdrawalAddress+`"`, "SendToEVMWithData should send the hex recipient without its whitespace")
	})

	arg := valid
	arg.Data = []byte{0xde, 0xad, 0xbe, 0xef}
	userSigned := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, userSigned, mockTests, canManipulateRealOrders)
	useFixtureNonce(userSigned)
	if !mockTests || userSigned.HTTPRecording {
		skipLiveUnlessAccountSigner(t, userSigned)
		// Hyperliquid passes the recipient to coreReceiveWithData on the token's linked contract, so only the tester can
		// choose a recipient that is safe to receive the funds
		if liveEVMDataRecipient == "" {
			t.Skip("Set liveEVMDataRecipient to a HyperEVM address you control to run live sendToEvmWithData tests")
		}
		arg.DestinationRecipient, arg.Amount = liveEVMDataRecipient, 1
	}
	nonce, err = userSigned.SendToEVMWithData(t.Context(), &arg)
	require.NoError(t, err, "SendToEVMWithData must not error")
	assertUserSignedNonce(t, userSigned, nonce)
}

//nolint:tparallel // The cases must run in order, before the later SendCoreUSDC calls
func TestSendCoreUSDC(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the SendCoreUSDC calls below
	for _, tc := range []struct {
		name string
		arg  *SendCoreUSDCRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "an invalid destination", arg: &SendCoreUSDCRequest{Destination: "invalid", Amount: 1}, err: errInvalidAddress},
		{name: "the zero address as destination", arg: &SendCoreUSDCRequest{Destination: testZeroAddress, Amount: 1}, err: errInvalidAddress},
		{name: "no amount", arg: &SendCoreUSDCRequest{Destination: testWithdrawalAddress}, err: errTransferAmountInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.SendCoreUSDC(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "SendCoreUSDC should reject a request with %s", tc.name)
		})
	}
	// Summed at run time, as constants would sum exactly, so the sum carries its binary residue
	tenth, fifth := 0.1, 0.2
	for _, tc := range []struct {
		name   string
		amount float64
		exp    string
		err    string
	}{
		// Eight places of this amount would end in its binary residue, 0.00000001 short of the amount written
		{name: "amount with its binary residue in eight places", amount: 100000000.1, exp: "100000000.1"},
		{name: "amount with nine decimals", amount: 0.123456789, err: "invalid transfer amount: amount is not divisible by its step: 0.123456789 has more than 8 decimal places"},
		{name: "sum with more than eight decimals", amount: tenth + fifth, err: "invalid transfer amount: amount is not divisible by its step: 0.30000000000000004 has more than 8 decimal places"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var captured SignedActionRequest
			_, err := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse).SendCoreUSDC(t.Context(), &SendCoreUSDCRequest{Destination: testWithdrawalAddress, Amount: tc.amount})
			if tc.err != "" {
				require.ErrorIsf(t, err, limits.ErrAmountExceedsStep, "SendCoreUSDC must refuse %v", tc.amount)
				assert.EqualErrorf(t, err, tc.err, "SendCoreUSDC should say why it refuses %v", tc.amount)
				assert.Zerof(t, captured, "SendCoreUSDC should send nothing for %v", tc.amount)
				return
			}
			require.NoErrorf(t, err, "SendCoreUSDC must not error for %v", tc.amount)
			action, ok := captured.Action.(map[string]any)
			require.Truef(t, ok, "SendCoreUSDC must send an action object for %v", tc.amount)
			assert.Equalf(t, tc.exp, action["amount"], "SendCoreUSDC should send %v as written", tc.amount)
		})
	}
	_, err := newActionServerExchange(t, subAccountCredentials(), new(SignedActionRequest), defaultActionResponse).SendCoreUSDC(t.Context(), &SendCoreUSDCRequest{Destination: testWithdrawalAddress, Amount: 1})
	require.ErrorIs(t, err, errSubAccountUnsupported, "SendCoreUSDC must reject a configured subaccount")

	var captured SignedActionRequest
	nonce, err := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse).SendCoreUSDC(t.Context(), &SendCoreUSDCRequest{Destination: testWithdrawalAddress, Amount: 1.5})
	require.NoError(t, err, "SendCoreUSDC must not error")
	exp := `{"type":"usdSend","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","destination":"` + testWithdrawalAddress + `","amount":"1.5","time":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "SendCoreUSDC should send the transfer with a time nonce")

	arg := &SendCoreUSDCRequest{Destination: testWithdrawalAddress, Amount: 25}
	userSigned := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, userSigned, mockTests, canManipulateRealOrders)
	useFixtureNonce(userSigned)
	if !mockTests || userSigned.HTTPRecording {
		skipLiveUnlessAccountSigner(t, userSigned)
		skipLiveWithoutTransferDestination(t)
		arg = &SendCoreUSDCRequest{Destination: liveTransferDestination, Amount: 1}
	}
	nonce, err = userSigned.SendCoreUSDC(t.Context(), arg)
	require.NoError(t, err, "SendCoreUSDC must not error")
	assertUserSignedNonce(t, userSigned, nonce)
}

//nolint:tparallel // The cases must run in order, before the later SendCoreSpot calls
func TestSendCoreSpot(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the SendCoreSpot calls below
	for _, tc := range []struct {
		name string
		arg  *SendCoreSpotRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "an invalid destination", arg: &SendCoreSpotRequest{Destination: "invalid", Token: currency.HYPE, Amount: 1}, err: errInvalidAddress},
		{name: "the zero address as destination", arg: &SendCoreSpotRequest{Destination: testZeroAddress, Token: currency.HYPE, Amount: 1}, err: errInvalidAddress},
		{name: "no amount", arg: &SendCoreSpotRequest{Destination: testWithdrawalAddress, Token: currency.HYPE}, err: errTransferAmountInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.SendCoreSpot(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "SendCoreSpot should reject a request with %s", tc.name)
		})
	}
	_, err := e.SendCoreSpot(t.Context(), &SendCoreSpotRequest{Destination: testWithdrawalAddress, Amount: 1})
	require.ErrorIs(t, err, errTransferTokenInvalid, "SendCoreSpot must reject an empty token")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "SendCoreSpot must report the empty token")
	_, err = newActionServerExchange(t, subAccountCredentials(), new(SignedActionRequest), defaultActionResponse).SendCoreSpot(t.Context(), &SendCoreSpotRequest{Destination: testWithdrawalAddress, Token: currency.HYPE, Amount: 1})
	require.ErrorIs(t, err, errSubAccountUnsupported, "SendCoreSpot must reject a configured subaccount")
	_, err = newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), defaultActionResponse).SendCoreSpot(t.Context(), &SendCoreSpotRequest{Destination: testWithdrawalAddress, Token: currency.BTC, Amount: 1})
	require.ErrorIs(t, err, errTransferTokenInvalid, "SendCoreSpot must reject an unknown token")

	var captured SignedActionRequest
	nonce, err := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse).SendCoreSpot(t.Context(), &SendCoreSpotRequest{Destination: testWithdrawalAddress, Token: currency.HYPE, Amount: 1.5})
	require.NoError(t, err, "SendCoreSpot must not error")
	exp := `{"type":"spotSend","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","destination":"` + testWithdrawalAddress + `","token":"HYPE:0x0d01dc56dcaaca66ad901c959b4011ec","amount":"1.5","time":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "SendCoreSpot should send the token by its NAME:TOKEN_ID identifier with a time nonce")

	arg := &SendCoreSpotRequest{Destination: testWithdrawalAddress, Token: currency.HYPE, Amount: 2.5}
	userSigned := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, userSigned, mockTests, canManipulateRealOrders)
	useFixtureNonce(userSigned)
	if !mockTests || userSigned.HTTPRecording {
		skipLiveUnlessAccountSigner(t, userSigned)
		skipLiveWithoutTransferDestination(t)
		arg = &SendCoreSpotRequest{Destination: liveTransferDestination, Token: currency.HYPE, Amount: 0.01}
	}
	nonce, err = userSigned.SendCoreSpot(t.Context(), arg)
	require.NoError(t, err, "SendCoreSpot must not error")
	assertUserSignedNonce(t, userSigned, nonce)
}

//nolint:tparallel // The cases must run in order, before the later TransferUSDCBetweenSpotAndPerp calls
func TestTransferUSDCBetweenSpotAndPerp(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the TransferUSDCBetweenSpotAndPerp calls below
	for _, tc := range []struct {
		name string
		arg  *TransferUSDCBetweenSpotAndPerpRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no amount", arg: &TransferUSDCBetweenSpotAndPerpRequest{ToPerpetual: true}, err: errTransferAmountInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.TransferUSDCBetweenSpotAndPerp(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "TransferUSDCBetweenSpotAndPerp should reject a request with %s", tc.name)
		})
	}
	// Summed at run time, as constants would sum exactly, so the sum carries its binary residue
	tenth, fifth := 0.1, 0.2
	for _, tc := range []struct {
		name        string
		credentials *accounts.Credentials
		amount      float64
		exp         string
		err         string
	}{
		// Eight places of this amount would end in its binary residue, 0.00000001 short of the amount written
		{name: "amount with its binary residue in eight places", credentials: signingCredentials(), amount: 100000000.1, exp: "100000000.1"},
		{name: "subaccount amount with its binary residue in eight places", credentials: subAccountCredentials(), amount: 100000000.1, exp: "100000000.1 subaccount:" + testSubAccountAddress},
		{name: "amount with nine decimals", credentials: signingCredentials(), amount: 0.123456789, err: "invalid transfer amount: amount is not divisible by its step: 0.123456789 has more than 8 decimal places"},
		{name: "sum with more than eight decimals", credentials: signingCredentials(), amount: tenth + fifth, err: "invalid transfer amount: amount is not divisible by its step: 0.30000000000000004 has more than 8 decimal places"},
		{name: "subaccount sum with more than eight decimals", credentials: subAccountCredentials(), amount: tenth + fifth, err: "invalid transfer amount: amount is not divisible by its step: 0.30000000000000004 has more than 8 decimal places"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var captured SignedActionRequest
			_, err := newActionServerExchange(t, tc.credentials, &captured, defaultActionResponse).TransferUSDCBetweenSpotAndPerp(t.Context(), &TransferUSDCBetweenSpotAndPerpRequest{Amount: tc.amount, ToPerpetual: true})
			if tc.err != "" {
				require.ErrorIsf(t, err, limits.ErrAmountExceedsStep, "TransferUSDCBetweenSpotAndPerp must refuse %v", tc.amount)
				assert.EqualErrorf(t, err, tc.err, "TransferUSDCBetweenSpotAndPerp should say why it refuses %v", tc.amount)
				assert.Zerof(t, captured, "TransferUSDCBetweenSpotAndPerp should send nothing for %v", tc.amount)
				return
			}
			require.NoErrorf(t, err, "TransferUSDCBetweenSpotAndPerp must not error for %v", tc.amount)
			action, ok := captured.Action.(map[string]any)
			require.Truef(t, ok, "TransferUSDCBetweenSpotAndPerp must send an action object for %v", tc.amount)
			assert.Equalf(t, tc.exp, action["amount"], "TransferUSDCBetweenSpotAndPerp should send %v as written", tc.amount)
		})
	}
	valid := &TransferUSDCBetweenSpotAndPerpRequest{Amount: 1}
	_, err := newActionServerExchange(t, agentCredentials(), new(SignedActionRequest), defaultActionResponse).TransferUSDCBetweenSpotAndPerp(t.Context(), valid)
	assert.ErrorIs(t, err, errUserSignedMasterRequired, "TransferUSDCBetweenSpotAndPerp should require the account's own key")
	_, err = newActionServerExchange(t, unownedSubAccountCredentials(), new(SignedActionRequest), defaultActionResponse).TransferUSDCBetweenSpotAndPerp(t.Context(), valid)
	assert.ErrorIs(t, err, errOwnedSubAccountRequired, "TransferUSDCBetweenSpotAndPerp should reject a configured subaccount the account does not own")

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
	nonce, err := ex.TransferUSDCBetweenSpotAndPerp(t.Context(), &TransferUSDCBetweenSpotAndPerpRequest{Amount: 1, ToPerpetual: false})
	require.NoError(t, err, "TransferUSDCBetweenSpotAndPerp must not error for a subaccount")
	exp := `{"type":"usdClassTransfer","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","amount":"1 subaccount:` + testSubAccountAddress + `","toPerp":false,"nonce":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "TransferUSDCBetweenSpotAndPerp should name the subaccount in the amount")

	arg := &TransferUSDCBetweenSpotAndPerpRequest{Amount: 100, ToPerpetual: true}
	userSigned := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, userSigned, mockTests, canManipulateRealOrders)
	useFixtureNonce(userSigned)
	if !mockTests || userSigned.HTTPRecording {
		skipLiveUnlessAccountSigner(t, userSigned)
		// The live test moves 1 USDC between the account's own perpetual and spot balances
		arg = &TransferUSDCBetweenSpotAndPerpRequest{Amount: 1}
	}
	nonce, err = userSigned.TransferUSDCBetweenSpotAndPerp(t.Context(), arg)
	require.NoError(t, err, "TransferUSDCBetweenSpotAndPerp must not error")
	assertUserSignedNonce(t, userSigned, nonce)
}

func TestDepositIntoStaking(t *testing.T) {
	t.Parallel()
	_, err := e.DepositIntoStaking(t.Context(), 0)
	require.ErrorIs(t, err, errStakeAmountInvalid, "DepositIntoStaking must reject a zero amount")
	_, err = newActionServerExchange(t, subAccountCredentials(), new(SignedActionRequest), defaultActionResponse).DepositIntoStaking(t.Context(), 1)
	require.ErrorIs(t, err, errSubAccountUnsupported, "DepositIntoStaking must reject a configured subaccount")

	var captured SignedActionRequest
	nonce, err := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse).DepositIntoStaking(t.Context(), 1)
	require.NoError(t, err, "DepositIntoStaking must not error")
	assert.JSONEq(t, `{"type":"cDeposit","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","wei":1,"nonce":`+strconv.FormatUint(nonce, 10)+`}`, capturedAction(t, &captured), "DepositIntoStaking should send the amount in wei")

	wei := uint64(100000000)
	userSigned := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, userSigned, mockTests, canManipulateRealOrders)
	useFixtureNonce(userSigned)
	if !mockTests || userSigned.HTTPRecording {
		skipLiveUnlessAccountSigner(t, userSigned)
		wei = 1000000
	}
	nonce, err = userSigned.DepositIntoStaking(t.Context(), wei)
	require.NoError(t, err, "DepositIntoStaking must not error")
	assertUserSignedNonce(t, userSigned, nonce)
}

func TestWithdrawFromStaking(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawFromStaking(t.Context(), 0)
	require.ErrorIs(t, err, errStakeAmountInvalid, "WithdrawFromStaking must reject a zero amount")

	wei := uint64(50000000)
	userSigned := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, userSigned, mockTests, canManipulateRealOrders)
	useFixtureNonce(userSigned)
	if !mockTests || userSigned.HTTPRecording {
		skipLiveUnlessAccountSigner(t, userSigned)
		// Withdrawn HYPE passes through a 7 day unstaking queue before it reaches spot
		wei = 1000000
	}
	nonce, err := userSigned.WithdrawFromStaking(t.Context(), wei)
	require.NoError(t, err, "WithdrawFromStaking must not error")
	assertUserSignedNonce(t, userSigned, nonce)
}

//nolint:tparallel // The cases must run in order, before the later DelegateStake calls
func TestDelegateStake(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the DelegateStake calls below
	for _, tc := range []struct {
		name string
		arg  *DelegateStakeRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "an invalid validator", arg: &DelegateStakeRequest{Validator: "invalid", AmountInWei: 1}, err: errInvalidAddress},
		{name: "the zero address as validator", arg: &DelegateStakeRequest{Validator: testZeroAddress, AmountInWei: 1}, err: errInvalidAddress},
		{name: "no amount", arg: &DelegateStakeRequest{Validator: testValidatorAddress}, err: errStakeAmountInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.DelegateStake(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "DelegateStake should reject a request with %s", tc.name)
		})
	}
	_, err := newActionServerExchange(t, subAccountCredentials(), new(SignedActionRequest), defaultActionResponse).DelegateStake(t.Context(), &DelegateStakeRequest{Validator: testValidatorAddress, AmountInWei: 1})
	require.ErrorIs(t, err, errSubAccountUnsupported, "DelegateStake must reject a configured subaccount")

	var captured SignedActionRequest
	nonce, err := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse).DelegateStake(t.Context(), &DelegateStakeRequest{Validator: "0X" + strings.ToUpper(testValidatorAddress[2:]), AmountInWei: 2, IsUndelegate: true})
	require.NoError(t, err, "DelegateStake must not error")
	exp := `{"type":"tokenDelegate","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","validator":"` + testValidatorAddress + `","wei":2,"isUndelegate":true,"nonce":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "DelegateStake should send the lower-case validator")

	arg := &DelegateStakeRequest{Validator: testValidatorAddress, AmountInWei: 100000000}
	userSigned := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, userSigned, mockTests, canManipulateRealOrders)
	useFixtureNonce(userSigned)
	if !mockTests || userSigned.HTTPRecording {
		skipLiveUnlessAccountSigner(t, userSigned)
		// The mock validator is a placeholder, so the live test delegates a little HYPE to a real validator, where it stays
		// the account's own stake, locked for a day
		arg = &DelegateStakeRequest{Validator: testFoundationValidatorAddress, AmountInWei: 1000000}
	}
	nonce, err = userSigned.DelegateStake(t.Context(), arg)
	require.NoError(t, err, "DelegateStake must not error")
	assertUserSignedNonce(t, userSigned, nonce)
}

func TestTransferVaultUSDC(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the TransferVaultUSDC calls below
	for _, tc := range []struct {
		name string
		arg  *VaultTransferRequest
		err  error
		text string
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "an invalid vault", arg: &VaultTransferRequest{VaultAddress: "invalid", AmountInMicroUSDC: 1}, err: errInvalidAddress},
		{name: "the zero address as vault", arg: &VaultTransferRequest{VaultAddress: testZeroAddress, AmountInMicroUSDC: 1}, err: errInvalidAddress},
		{name: "no amount", arg: &VaultTransferRequest{VaultAddress: testVaultAddress}, err: errTransferAmountInvalid, text: "invalid transfer amount: must be greater than zero"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := e.TransferVaultUSDC(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "TransferVaultUSDC should reject a request with %s", tc.name)
			if tc.text != "" {
				assert.EqualErrorf(t, err, tc.text, "TransferVaultUSDC should say why it rejects a request with %s", tc.name)
			}
		})
	}

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
	require.NoError(t, ex.TransferVaultUSDC(t.Context(), &VaultTransferRequest{VaultAddress: testVaultAddress, AmountInMicroUSDC: 1000000}), "TransferVaultUSDC must not error")
	assert.JSONEq(t, `{"type":"vaultTransfer","vaultAddress":"`+testVaultAddress+`","isDeposit":false,"usd":1000000}`, capturedAction(t, &captured), "TransferVaultUSDC should send the vault inside the action")
	assert.Empty(t, captured.VaultAddress, "TransferVaultUSDC should not act for the configured subaccount")
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		return ex.TransferVaultUSDC(ctx, &VaultTransferRequest{VaultAddress: testVaultAddress, AmountInMicroUSDC: 1000000, ExpiresAfter: expiresAfter})
	})

	arg := &VaultTransferRequest{VaultAddress: testVaultAddress, IsDeposit: true, AmountInMicroUSDC: 5000000}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		if liveVaultDepositAddress == "" {
			t.Skip("Set liveVaultDepositAddress to a vault you accept leaving 5 USDC in to run live vault transfer tests")
		}
		arg.VaultAddress = liveVaultDepositAddress
	}
	assert.NoError(t, e.TransferVaultUSDC(t.Context(), arg), "TransferVaultUSDC should not error")
}

func TestTransferHIP3BackstopLiquidator(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the TransferHIP3BackstopLiquidator calls below
	for _, tc := range []struct {
		name string
		arg  *HIP3LiquidatorTransferRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no amount", arg: &HIP3LiquidatorTransferRequest{DEX: "xyz"}, err: errLiquidatorTransferInvalid},
		{name: "a part of 1000 quote tokens", arg: &HIP3LiquidatorTransferRequest{DEX: "xyz", NotionalInMicroQuoteTokens: liquidatorTransferStep + 1}, err: errLiquidatorTransferInvalid},
		{name: "the default DEX", arg: &HIP3LiquidatorTransferRequest{NotionalInMicroQuoteTokens: liquidatorTransferStep}, err: errTransferDEXInvalid},
		{name: "spot", arg: &HIP3LiquidatorTransferRequest{DEX: "Spot", NotionalInMicroQuoteTokens: liquidatorTransferStep}, err: errTransferDEXInvalid},
		{name: "a passed expiry", arg: &HIP3LiquidatorTransferRequest{DEX: "xyz", NotionalInMicroQuoteTokens: liquidatorTransferStep, ExpiresAfter: time.Now().Add(-time.Second)}, err: errExpiresAfterPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, e.TransferHIP3BackstopLiquidator(t.Context(), tc.arg), tc.err, "TransferHIP3BackstopLiquidator should reject a request with %s", tc.name)
		})
	}

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
	require.ErrorIs(t, ex.TransferHIP3BackstopLiquidator(t.Context(), &HIP3LiquidatorTransferRequest{DEX: "abc", NotionalInMicroQuoteTokens: liquidatorTransferStep}), errTransferDEXInvalid, "TransferHIP3BackstopLiquidator must reject an unregistered DEX")
	require.NoError(t, ex.TransferHIP3BackstopLiquidator(t.Context(), &HIP3LiquidatorTransferRequest{DEX: "xyz", NotionalInMicroQuoteTokens: 2 * liquidatorTransferStep}), "TransferHIP3BackstopLiquidator must not error")
	assert.JSONEq(t, `{"type":"hip3LiquidatorTransfer","dex":"xyz","ntl":2000000000,"isDeposit":false}`, capturedAction(t, &captured), "TransferHIP3BackstopLiquidator should send the transfer")
	assert.Empty(t, captured.VaultAddress, "TransferHIP3BackstopLiquidator should not act for the configured subaccount")
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		return ex.TransferHIP3BackstopLiquidator(ctx, &HIP3LiquidatorTransferRequest{DEX: "xyz", NotionalInMicroQuoteTokens: liquidatorTransferStep, ExpiresAfter: expiresAfter})
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
	}
	require.NoError(t, e.TransferHIP3BackstopLiquidator(t.Context(), &HIP3LiquidatorTransferRequest{DEX: "xyz", NotionalInMicroQuoteTokens: liquidatorTransferStep, IsDeposit: true}), "TransferHIP3BackstopLiquidator must not error")
	if !mockTests || e.HTTPRecording {
		// Only the deposited principal can be withdrawn, so the live test takes back exactly what it deposited
		assert.NoError(t, e.TransferHIP3BackstopLiquidator(t.Context(), &HIP3LiquidatorTransferRequest{DEX: "xyz", NotionalInMicroQuoteTokens: liquidatorTransferStep}), "TransferHIP3BackstopLiquidator should withdraw the live test's deposit")
	}
}

//nolint:tparallel // The cases must run in order, before the later ApproveAgent calls
func TestApproveAgent(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the ApproveAgent calls below
	for _, tc := range []struct {
		name string
		arg  *ApproveAgentRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "an invalid agent", arg: &ApproveAgentRequest{AgentAddress: "invalid"}, err: errInvalidAddress},
		{name: "the zero address as agent", arg: &ApproveAgentRequest{AgentAddress: testZeroAddress}, err: errInvalidAddress},
		{name: "a long name", arg: &ApproveAgentRequest{AgentAddress: testAgentAddress, AgentName: strings.Repeat("a", maximumAgentNameLength+1)}, err: errAgentNameInvalid},
		{name: "an expiry without a name", arg: &ApproveAgentRequest{AgentAddress: testAgentAddress, ValidUntil: time.Now().Add(time.Hour)}, err: errAgentNameInvalid},
		{name: "a passed expiry", arg: &ApproveAgentRequest{AgentAddress: testAgentAddress, AgentName: "gct", ValidUntil: time.Now().Add(-time.Hour)}, err: errAgentValidUntilInvalid},
		{name: "an expiry beyond 180 days", arg: &ApproveAgentRequest{AgentAddress: testAgentAddress, AgentName: "gct", ValidUntil: time.Now().Add(maximumAgentValidity + time.Hour)}, err: errAgentValidUntilInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.ApproveAgent(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "ApproveAgent should reject a request with %s", tc.name)
		})
	}
	_, err := newActionServerExchange(t, subAccountCredentials(), new(SignedActionRequest), defaultActionResponse).ApproveAgent(t.Context(), &ApproveAgentRequest{AgentAddress: testAgentAddress})
	require.ErrorIs(t, err, errSubAccountUnsupported, "ApproveAgent must reject a configured subaccount")

	var captured SignedActionRequest
	validUntil := time.Now().Add(time.Hour)
	nonce, err := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse).ApproveAgent(t.Context(), &ApproveAgentRequest{AgentAddress: testAgentAddress, AgentName: strings.Repeat("é", maximumAgentNameLength), ValidUntil: validUntil})
	require.NoError(t, err, "ApproveAgent must not error for an expiring agent")
	exp := `{"type":"approveAgent","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","agentAddress":"` + testAgentAddress + `","agentName":"` + strings.Repeat("é", maximumAgentNameLength) + ` valid_until ` + strconv.FormatInt(validUntil.UnixMilli(), 10) + `","nonce":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "ApproveAgent should append the expiry to the agent name")

	arg := &ApproveAgentRequest{AgentAddress: testAgentAddress, AgentName: "gct"}
	userSigned := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, userSigned, mockTests, canManipulateRealOrders)
	useFixtureNonce(userSigned)
	if !mockTests || userSigned.HTTPRecording {
		skipLiveUnlessAccountSigner(t, userSigned)
		// testAgentAddress's private key is published, so the live test approves a fresh key nobody holds, under a fresh
		// name and with a short expiry, which leaves the account's own API wallets in place
		agent := newAgentAddress(t)
		arg = &ApproveAgentRequest{AgentAddress: agent, AgentName: "gct" + agent[2:10], ValidUntil: time.Now().Add(time.Hour)}
	}
	nonce, err = userSigned.ApproveAgent(t.Context(), arg)
	require.NoError(t, err, "ApproveAgent must not error")
	assertUserSignedNonce(t, userSigned, nonce)
}

//nolint:tparallel // The cases must run in order, before the later ApproveBuilderFee calls
func TestApproveBuilderFee(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the ApproveBuilderFee calls below
	for _, tc := range []struct {
		name string
		arg  *ApproveBuilderFeeRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "an invalid builder", arg: &ApproveBuilderFeeRequest{Builder: "invalid"}, err: errInvalidAddress},
		{name: "the zero address as builder", arg: &ApproveBuilderFeeRequest{Builder: testZeroAddress}, err: errInvalidAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.ApproveBuilderFee(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "ApproveBuilderFee should reject a request with %s", tc.name)
		})
	}
	_, err := newActionServerExchange(t, subAccountCredentials(), new(SignedActionRequest), defaultActionResponse).ApproveBuilderFee(t.Context(), &ApproveBuilderFeeRequest{Builder: testBuilderAddress})
	require.ErrorIs(t, err, errSubAccountUnsupported, "ApproveBuilderFee must reject a configured subaccount")

	var captured SignedActionRequest
	nonce, err := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse).ApproveBuilderFee(t.Context(), &ApproveBuilderFeeRequest{Builder: testBuilderAddress, MaxFee: 1})
	require.NoError(t, err, "ApproveBuilderFee must not error")
	exp := `{"type":"approveBuilderFee","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","maxFeeRate":"0.001%","builder":"` + testBuilderAddress + `","nonce":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "ApproveBuilderFee should send the rate as a percentage")

	arg := &ApproveBuilderFeeRequest{Builder: testBuilderAddress, MaxFee: 10}
	userSigned := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, userSigned, mockTests, canManipulateRealOrders)
	useFixtureNonce(userSigned)
	if !mockTests || userSigned.HTTPRecording {
		skipLiveUnlessAccountSigner(t, userSigned)
		arg = liveApprovedBuilderFee(t, userSigned)
	}
	nonce, err = userSigned.ApproveBuilderFee(t.Context(), arg)
	require.NoError(t, err, "ApproveBuilderFee must not error")
	assertUserSignedNonce(t, userSigned, nonce)
}

func TestPlaceTWAPOrder(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the PlaceTWAPOrder calls below
	for _, tc := range []struct {
		name string
		arg  *TWAPOrderRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "too few minutes", arg: &TWAPOrderRequest{Size: 1, Minutes: minimumTWAPMinutes - 1}, err: errTWAPMinutesInvalid},
		{name: "too many minutes", arg: &TWAPOrderRequest{Size: 1, Minutes: maximumTWAPMinutes + 1}, err: errTWAPMinutesInvalid},
		{name: "four minutes", arg: &TWAPOrderRequest{Size: 1, Minutes: 4}, err: errTWAPMinutesInvalid},
		{name: "a minute past seven days", arg: &TWAPOrderRequest{Size: 1, Minutes: 10081}, err: errTWAPMinutesInvalid},
		{name: "the most minutes a uint64 holds", arg: &TWAPOrderRequest{Size: 1, Minutes: math.MaxUint64}, err: errTWAPMinutesInvalid},
		{name: "no size", arg: &TWAPOrderRequest{Minutes: 30}, err: order.ErrAmountIsInvalid},
		{name: "a size beyond 8 decimals", arg: &TWAPOrderRequest{Size: 0.000000001, Minutes: 30}, err: errWireNumberRounding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.PlaceTWAPOrder(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "PlaceTWAPOrder should reject a request with %s", tc.name)
		})
	}
	// Serial, as parallel cases would start only after the PlaceTWAPOrder calls below
	for response, exp := range map[string]error{
		rejectedActionResponse: errActionResponse,
		`{"status":"ok","response":{"type":"twapOrder","data":{"status":{"error":"Invalid TWAP duration: 1 min(s)"}}}}`: errActionResponse,
		`{"status":"ok","response":{"type":"twapOrder","data":{"status":{}}}}`:                                          errActionStatusMalformed,
		`{"status":"ok","response":{"type":"twapOrder","data":{}}}`:                                                     errActionStatusMalformed,
	} {
		t.Run(subtestName(response), func(t *testing.T) {
			_, err := newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), response).PlaceTWAPOrder(t.Context(), &TWAPOrderRequest{Size: 1, Minutes: 30})
			assert.ErrorIsf(t, err, exp, "PlaceTWAPOrder should reject the response %s", response)
		})
	}

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, `{"status":"ok","response":{"type":"twapOrder","data":{"status":{"running":{"twapId":1}}}}}`)
	ctx := t.Context()
	// Hyperliquid runs a TWAP order for 5 minutes to 7 days. The cases share ex, captured and ctx in turn, so each also
	// checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name   string
		arg    *TWAPOrderRequest
		action string
	}{
		{name: "five minutes and reduce only", arg: &TWAPOrderRequest{Asset: 1, Size: 2, ReduceOnly: true, Minutes: 5}, action: `{"type":"twapOrder","twap":{"a":1,"b":false,"s":"2","r":true,"m":5,"t":false}}`},
		{name: "seven days", arg: &TWAPOrderRequest{Asset: 1, Size: 2, Minutes: 10080}, action: `{"type":"twapOrder","twap":{"a":1,"b":false,"s":"2","r":false,"m":10080,"t":false}}`},
		{name: "any whole number of minutes", arg: &TWAPOrderRequest{Asset: 1, Size: 2, Minutes: 4067}, action: `{"type":"twapOrder","twap":{"a":1,"b":false,"s":"2","r":false,"m":4067,"t":false}}`},
		{name: "a buy that is not randomised", arg: &TWAPOrderRequest{Asset: 1, IsBuy: true, Size: 2, Minutes: 30}, action: `{"type":"twapOrder","twap":{"a":1,"b":true,"s":"2","r":false,"m":30,"t":false}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, err := ex.PlaceTWAPOrder(ctx, tc.arg)
			require.NoErrorf(t, err, "PlaceTWAPOrder must accept a TWAP order of %d minutes", tc.arg.Minutes)
			assert.Equalf(t, &TWAPOrderStatusResponse{Running: &TWAPRunningStatus{TWAPID: 1}}, status, "PlaceTWAPOrder should return the running TWAP order of %d minutes", tc.arg.Minutes)
			assert.JSONEqf(t, tc.action, capturedAction(t, &captured), "PlaceTWAPOrder should send the TWAP order of %d minutes unchanged", tc.arg.Minutes)
			assert.Equalf(t, testSubAccountAddress, captured.VaultAddress, "PlaceTWAPOrder should act for the configured subaccount with %d minutes", tc.arg.Minutes)
		})
	}
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		_, err := ex.PlaceTWAPOrder(ctx, &TWAPOrderRequest{Size: 1, Minutes: 30, ExpiresAfter: expiresAfter})
		return err
	})

	arg := &TWAPOrderRequest{Asset: 0, IsBuy: true, Size: 0.01, Minutes: 30, Randomise: true}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		arg = liveTWAPOrderRequest(t)
	}
	status, err := e.PlaceTWAPOrder(t.Context(), arg)
	require.NoError(t, err, "PlaceTWAPOrder must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, &TWAPOrderStatusResponse{Running: &TWAPRunningStatus{TWAPID: 77738308}}, status, "PlaceTWAPOrder should return the running TWAP order")
		return
	}
	require.NotNil(t, status.Running, "PlaceTWAPOrder must return the running TWAP order")
	assert.NoError(t, e.CancelTWAPOrder(t.Context(), &TWAPCancelRequest{Asset: 0, TWAPID: status.Running.TWAPID}), "CancelTWAPOrder should cancel the live test's TWAP order")
}

func TestCancelTWAPOrder(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.CancelTWAPOrder(t.Context(), nil), common.ErrNilPointer, "CancelTWAPOrder must reject a nil request")
	require.ErrorIs(t, e.CancelTWAPOrder(t.Context(), &TWAPCancelRequest{}), errTWAPIDRequired, "CancelTWAPOrder must require a TWAP order ID")
	// Serial, as parallel cases would start only after the CancelTWAPOrder calls below
	for response, exp := range map[string]error{
		rejectedActionResponse: errActionResponse,
		`{"status":"ok","response":{"type":"twapCancel","data":{"status":{"error":"` + unknownTWAPRefusal + `"}}}}`: errActionResponse,
		`{"status":"ok","response":{"type":"twapCancel","data":{"status":"unknown"}}}`:                              errUnknownCancelStatus,
	} {
		t.Run(subtestName(response), func(t *testing.T) {
			ex := newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), response)
			assert.ErrorIsf(t, ex.CancelTWAPOrder(t.Context(), &TWAPCancelRequest{TWAPID: 1}), exp, "CancelTWAPOrder should reject the response %s", response)
		})
	}

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, `{"status":"ok","response":{"type":"twapCancel","data":{"status":"success"}}}`)
	require.NoError(t, ex.CancelTWAPOrder(t.Context(), &TWAPCancelRequest{Asset: 1, TWAPID: 2}), "CancelTWAPOrder must not error")
	assert.JSONEq(t, `{"type":"twapCancel","a":1,"t":2}`, capturedAction(t, &captured), "CancelTWAPOrder should send the asset and TWAP order ID")
	assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "CancelTWAPOrder should act for the configured subaccount")
	exp, err := signL1Action(testPrivateKey, TWAPCancelAction{Type: "twapCancel", Asset: 1, TWAPID: 2}, testSubAccountAddress, captured.Nonce, nil, true)
	require.NoError(t, err, "signL1Action must not error")
	assert.Equal(t, exp, captured.Signature, "CancelTWAPOrder should sign for the configured subaccount")
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		return ex.CancelTWAPOrder(ctx, &TWAPCancelRequest{TWAPID: 1, ExpiresAfter: expiresAfter})
	})

	t.Run("a TWAP order cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded TWAP order is not the account's, so Hyperliquid would refuse to cancel it")
		}
		// The mock responses answer only the recorded cancel, so the answer also checks the cancel sent
		assert.NoError(t, e.CancelTWAPOrder(t.Context(), &TWAPCancelRequest{Asset: 0, TWAPID: 77738308}), "CancelTWAPOrder should not error")
	})
	t.Run("a TWAP order Hyperliquid does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, captured := e, new(SignedActionRequest)
		if mockTests {
			ex = newActionServerExchange(t, signingCredentials(), captured, `{"status":"ok","response":{"type":"twapCancel","data":{"status":{"error":"`+unknownTWAPRefusal+`"}}}}`)
		} else {
			skipLiveWithoutPrivateKey(t, e)
		}
		err := ex.CancelTWAPOrder(t.Context(), &TWAPCancelRequest{Asset: 0, TWAPID: 1})
		require.ErrorIs(t, err, errActionResponse, "CancelTWAPOrder must return Hyperliquid's refusal")
		assertRefusedFor(t, []string{err.Error()}, []string{unknownTWAPRefusal}, "CancelTWAPOrder")
		if mockTests {
			assert.JSONEq(t, `{"type":"twapCancel","a":0,"t":1}`, capturedAction(t, captured), "CancelTWAPOrder should send the TWAP order ID")
		}
	})
}

func TestPlaceTrailingStopOrder(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the PlaceTrailingStopOrder calls below
	for _, tc := range []struct {
		name string
		arg  *TrailingStopRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no size", arg: &TrailingStopRequest{RetracementPercent: 1}, err: order.ErrAmountIsInvalid},
		{name: "a size beyond 8 decimals", arg: &TrailingStopRequest{Size: 0.000000001, RetracementPercent: 1}, err: errWireNumberRounding},
		{name: "no retracement", arg: &TrailingStopRequest{Size: 1}, err: errRetracementInvalid},
		{name: "both retracements", arg: &TrailingStopRequest{Size: 1, RetracementPercent: 1, RetracementPrice: 1}, err: errRetracementInvalid},
		{name: "a retracement percentage beyond 8 decimals", arg: &TrailingStopRequest{Size: 1, RetracementPercent: 0.000000001}, err: errRetracementInvalid},
		{name: "a retracement price beyond 8 decimals", arg: &TrailingStopRequest{Size: 1, RetracementPrice: 0.000000001}, err: errRetracementInvalid},
		{name: "a negative activation price", arg: &TrailingStopRequest{Size: 1, RetracementPrice: 1, ActivationPrice: -1}, err: errActivationPriceInvalid},
		{name: "an activation price that is not a number", arg: &TrailingStopRequest{Size: 1, RetracementPrice: 1, ActivationPrice: math.NaN()}, err: errActivationPriceInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.PlaceTrailingStopOrder(t.Context(), tc.arg)
			assert.ErrorIsf(t, err, tc.err, "PlaceTrailingStopOrder should reject a request with %s", tc.name)
		})
	}
	// Serial, as parallel cases would start only after the PlaceTrailingStopOrder calls below
	for response, exp := range map[string]error{
		rejectedActionResponse:                                         errActionResponse,
		`{"status":"ok","response":null}`:                              errActionStatusMalformed,
		`{"status":"ok","response":{"type":"trailingStop","data":{}}}`: errActionStatusMalformed,
	} {
		t.Run(subtestName(response), func(t *testing.T) {
			_, err := newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), response).PlaceTrailingStopOrder(t.Context(), &TrailingStopRequest{Size: 1, RetracementPrice: 1})
			assert.ErrorIsf(t, err, exp, "PlaceTrailingStopOrder should reject the response %s", response)
		})
	}
	_, err := newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), `{"status":"ok","response":[]}`).PlaceTrailingStopOrder(t.Context(), &TrailingStopRequest{Size: 1, RetracementPrice: 1})
	assert.ErrorContains(t, err, "decoding trailing stop response", "PlaceTrailingStopOrder should report an undecodable response")

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, `{"status":"ok","response":{"type":"trailingStop","data":{"oid":1}}}`)
	orderID, err := ex.PlaceTrailingStopOrder(t.Context(), &TrailingStopRequest{Asset: 1, IsBuy: true, Size: 2, RetracementPrice: 500})
	require.NoError(t, err, "PlaceTrailingStopOrder must not error")
	assert.Equal(t, uint64(1), orderID, "PlaceTrailingStopOrder should return the order ID")
	assert.JSONEq(t, `{"type":"trailingStop","asset":1,"isBuy":true,"sz":"2","reduceOnly":false,"retracement":{"px":"500"},"activationPx":null}`, capturedAction(t, &captured), "PlaceTrailingStopOrder should send a null activation price when tracking starts immediately")
	assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "PlaceTrailingStopOrder should act for the configured subaccount")
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		_, err := ex.PlaceTrailingStopOrder(ctx, &TrailingStopRequest{Size: 1, RetracementPrice: 1, ExpiresAfter: expiresAfter})
		return err
	})
	t.Run("a percentage tracked immediately", func(t *testing.T) {
		t.Parallel()
		var captured SignedActionRequest
		ex := newActionServerExchange(t, signingCredentials(), &captured, `{"status":"ok","response":{"type":"trailingStop","data":{"oid":1}}}`)
		_, err := ex.PlaceTrailingStopOrder(t.Context(), &TrailingStopRequest{Asset: 1, Size: 2, RetracementPercent: 0.5})
		require.NoError(t, err, "PlaceTrailingStopOrder must not error")
		exp := `{"type":"trailingStop","asset":1,"isBuy":false,"sz":"2","reduceOnly":false,"retracement":{"pct":"0.5%"},"activationPx":null}`
		assert.JSONEq(t, exp, capturedAction(t, &captured), "PlaceTrailingStopOrder should send a retracement percentage without an activation price")
	})

	arg := &TrailingStopRequest{Asset: 0, Size: 0.001, ReduceOnly: true, RetracementPercent: 1.5, ActivationPrice: 90000}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		// A sell only starts tracking once the mark price rises to its activation price, so activating at one and a half
		// times the mid price keeps the reduce-only order from triggering before the test cancels it
		mid := liveBTCMidPrice(t)
		arg.Size, arg.ActivationPrice = liveSize(mid, 11), livePrice(mid, 1.5)
	}
	orderID, err = e.PlaceTrailingStopOrder(t.Context(), arg)
	require.NoError(t, err, "PlaceTrailingStopOrder must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, uint64(566563303544), orderID, "PlaceTrailingStopOrder should return the order ID")
		return
	}
	statuses, err := e.CancelOrders(t.Context(), &CancelOrdersRequest{Cancels: []CancelRequest{{Asset: 0, OrderID: orderID}}})
	require.NoError(t, err, "CancelOrders must not error")
	require.Len(t, statuses, 1, "CancelOrders must return the cancel's status")
	assert.Empty(t, statuses[0].Error, "CancelOrders should cancel the live test's trailing stop order")
}

func TestReserveRequestWeight(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the ReserveRequestWeight calls below
	for _, tc := range []struct {
		name string
		arg  *ReserveRequestWeightRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no weight", arg: &ReserveRequestWeightRequest{}, err: errRequestWeightInvalid},
		{name: "an invalid destination", arg: &ReserveRequestWeightRequest{Weight: 1, Destination: "invalid"}, err: errInvalidAddress},
		{name: "the zero address as destination", arg: &ReserveRequestWeightRequest{Weight: 1, Destination: testZeroAddress}, err: errInvalidAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, e.ReserveRequestWeight(t.Context(), tc.arg), tc.err, "ReserveRequestWeight should reject a request with %s", tc.name)
		})
	}

	var captured SignedActionRequest
	require.NoError(t, newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse).ReserveRequestWeight(t.Context(), &ReserveRequestWeightRequest{Weight: 10}), "ReserveRequestWeight must not error")
	assert.JSONEq(t, `{"type":"reserveRequestWeight","weight":10}`, capturedAction(t, &captured), "ReserveRequestWeight should omit an unset destination")
	assert.Empty(t, captured.VaultAddress, "ReserveRequestWeight should not act for the configured subaccount")
	t.Run("weight for another user", func(t *testing.T) {
		t.Parallel()
		var captured SignedActionRequest
		ex := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse)
		require.NoError(t, ex.ReserveRequestWeight(t.Context(), &ReserveRequestWeightRequest{Weight: 10, Destination: testWithdrawalAddress}), "ReserveRequestWeight must not error")
		assert.JSONEq(t, `{"type":"reserveRequestWeight","weight":10,"destination":"`+testWithdrawalAddress+`"}`, capturedAction(t, &captured), "ReserveRequestWeight should send the user it pays for")
	})
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		return ex.ReserveRequestWeight(ctx, &ReserveRequestWeightRequest{Weight: 10, ExpiresAfter: expiresAfter})
	})

	arg := &ReserveRequestWeightRequest{Weight: 1000, Destination: testWithdrawalAddress}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		// A destination must be an existing user, so the live test reserves one request, costing 0.0005 USDC, for the
		// signer itself
		arg = &ReserveRequestWeightRequest{Weight: 1}
	}
	assert.NoError(t, e.ReserveRequestWeight(t.Context(), arg), "ReserveRequestWeight should not error")
}

//nolint:tparallel // The cases must run in order, before the later InvalidatePendingNonce calls
func TestInvalidatePendingNonce(t *testing.T) {
	t.Parallel()
	// Serial, as parallel cases would start only after the InvalidatePendingNonce calls below
	for _, tc := range []struct {
		name string
		arg  *InvalidatePendingNonceRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no nonce", arg: &InvalidatePendingNonceRequest{}, err: errNonceRequired},
		{name: "a passed expiry", arg: &InvalidatePendingNonceRequest{Nonce: vectorNonce, ExpiresAfter: time.Now().Add(-time.Second)}, err: errExpiresAfterPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, e.InvalidatePendingNonce(t.Context(), tc.arg), tc.err, "InvalidatePendingNonce should reject a request with %s", tc.name)
		})
	}

	var captured SignedActionRequest
	expiresAfter := time.Now().Add(time.Hour)
	require.NoError(t, newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse).InvalidatePendingNonce(t.Context(), &InvalidatePendingNonceRequest{Nonce: vectorNonce, ExpiresAfter: expiresAfter}), "InvalidatePendingNonce must not error")
	assert.JSONEq(t, `{"type":"noop"}`, capturedAction(t, &captured), "InvalidatePendingNonce should send a noop")
	assert.Equal(t, uint64(vectorNonce), captured.Nonce, "InvalidatePendingNonce should sign the pending nonce")
	assert.Empty(t, captured.VaultAddress, "InvalidatePendingNonce should not act for the configured subaccount")
	assert.Equal(t, new(uint64(expiresAfter.UnixMilli())), captured.ExpiresAfter, "InvalidatePendingNonce should send the expiry")
	signature, err := signL1Action(testPrivateKey, EmptyAction{Type: "noop"}, "", vectorNonce, new(uint64(expiresAfter.UnixMilli())), true)
	require.NoError(t, err, "signL1Action must not error")
	assert.Equal(t, signature, captured.Signature, "InvalidatePendingNonce should sign the noop with the pending nonce and the expiry")

	nonce := uint64(vectorNonce)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		// Hyperliquid only accepts nonces within a day or two of its block time, so the live test invalidates the next
		// nonce, which no other action can then take
		nonce = e.nextNonce()
	}
	assert.NoError(t, e.InvalidatePendingNonce(t.Context(), &InvalidatePendingNonceRequest{Nonce: nonce}), "InvalidatePendingNonce should not error")
}

//nolint:tparallel // The cases must run in order, before the later SetUserAbstraction calls
func TestSetUserAbstraction(t *testing.T) {
	t.Parallel()
	_, err := e.SetUserAbstraction(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SetUserAbstraction must reject a nil request")
	// Serial, as parallel cases would start only after the SetUserAbstraction calls below
	for _, abstraction := range []AccountAbstraction{"", AccountAbstractionDefault, AccountAbstractionDEXAbstraction} {
		t.Run(subtestName(string(abstraction)), func(t *testing.T) {
			_, err := e.SetUserAbstraction(t.Context(), &SetUserAbstractionRequest{Abstraction: abstraction})
			assert.ErrorIsf(t, err, errAccountAbstractionInvalid, "SetUserAbstraction should reject abstraction %q", abstraction)
		})
	}
	_, err = newActionServerExchange(t, agentCredentials(), new(SignedActionRequest), defaultActionResponse).SetUserAbstraction(t.Context(), &SetUserAbstractionRequest{Abstraction: AccountAbstractionDisabled})
	require.ErrorIs(t, err, errUserSignedMasterRequired, "SetUserAbstraction must require the account's own key")

	// Serial, as parallel cases would start only after the SetUserAbstraction calls below
	for _, tc := range []struct{ name, subAccount string }{
		{name: "no configured subaccount"},
		{name: "a configured subaccount", subAccount: testSubAccountAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rejected, lookups := newRoleServerExchange(t, map[string]string{testTraderAddress: `{"role":"user"}`}, nil, nil)
			credentials := signingCredentials()
			credentials.SubAccount = tc.subAccount
			sharedtestvalues.SetTestCredentials(rejected, credentials)
			_, err := rejected.SetUserAbstraction(t.Context(), &SetUserAbstractionRequest{User: testTraderAddress, Abstraction: AccountAbstractionDisabled})
			assert.ErrorIs(t, err, errOwnedSubAccountRequired, "SetUserAbstraction should reject an unowned target before signing")
			assert.Equal(t, int32(1), lookups.Load(), "SetUserAbstraction should validate the target irrespective of configuration")
			assert.Zero(t, rejected.lastNonce.Load(), "SetUserAbstraction should not sign an unowned target")
		})
	}

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
	_, err = ex.SetUserAbstraction(t.Context(), &SetUserAbstractionRequest{User: "invalid", Abstraction: AccountAbstractionDisabled})
	require.ErrorIs(t, err, errInvalidAddress, "SetUserAbstraction must reject an invalid user")
	nonce, err := ex.SetUserAbstraction(t.Context(), &SetUserAbstractionRequest{User: testAccountAddress, Abstraction: AccountAbstractionPortfolioMargin})
	require.NoError(t, err, "SetUserAbstraction must not error")
	exp := `{"type":"userSetAbstraction","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","user":"` + testAccountAddress + `","abstraction":"portfolioMargin","nonce":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "SetUserAbstraction should apply to the requested user")
	nonce, err = ex.SetUserAbstraction(t.Context(), &SetUserAbstractionRequest{Abstraction: AccountAbstractionDisabled})
	require.NoError(t, err, "SetUserAbstraction must not error for the configured subaccount")
	exp = `{"type":"userSetAbstraction","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","user":"` + testSubAccountAddress + `","abstraction":"disabled","nonce":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "SetUserAbstraction should default to the configured subaccount")

	arg := &SetUserAbstractionRequest{Abstraction: AccountAbstractionUnifiedAccount}
	userSigned := newUserSignedTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, userSigned, mockTests, canManipulateRealOrders)
	useFixtureNonce(userSigned)
	if !mockTests || userSigned.HTTPRecording {
		skipLiveUnlessAccountSigner(t, userSigned)
		// Setting the account's current mode leaves it as it was
		arg.Abstraction = liveSettableAbstraction(t, userSigned)
	}
	nonce, err = userSigned.SetUserAbstraction(t.Context(), arg)
	require.NoError(t, err, "SetUserAbstraction must not error")
	assertUserSignedNonce(t, userSigned, nonce)
}

func TestAgentSetUserAbstraction(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.AgentSetUserAbstraction(t.Context(), AccountAbstractionDEXAbstraction), errAccountAbstractionInvalid, "AgentSetUserAbstraction must reject an abstraction it cannot set")

	var captured SignedActionRequest
	ex := newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse)
	// The cases share ex and captured in turn, so each also checks that a call keeps nothing from the last
	for abstraction, code := range map[AccountAbstraction]string{AccountAbstractionDisabled: "i", AccountAbstractionUnifiedAccount: "u", AccountAbstractionPortfolioMargin: "p"} {
		t.Run(string(abstraction), func(t *testing.T) {
			require.NoErrorf(t, ex.AgentSetUserAbstraction(t.Context(), abstraction), "AgentSetUserAbstraction must not error for %s", abstraction)
			assert.JSONEqf(t, `{"type":"agentSetAbstraction","abstraction":"`+code+`"}`, capturedAction(t, &captured), "AgentSetUserAbstraction should send %s as %s", abstraction, code)
			assert.Emptyf(t, captured.VaultAddress, "AgentSetUserAbstraction should not act for the configured subaccount for %s", abstraction)
		})
	}
	t.Run("a refused action", func(t *testing.T) {
		t.Parallel()
		ex := newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), rejectedActionResponse)
		assert.ErrorIs(t, ex.AgentSetUserAbstraction(t.Context(), AccountAbstractionDisabled), errActionResponse, "AgentSetUserAbstraction should return Hyperliquid's refusal")
	})

	abstraction := AccountAbstractionPortfolioMargin
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		// Setting the account's current mode leaves it as it was; portfolio margin also needs a large account
		abstraction = liveSettableAbstraction(t, e)
	}
	assert.NoError(t, e.AgentSetUserAbstraction(t.Context(), abstraction), "AgentSetUserAbstraction should not error")
}

func TestSplitOutcome(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.SplitOutcome(t.Context(), nil), common.ErrNilPointer, "SplitOutcome must reject a nil request")
	// Serial, as parallel cases would start only after the SplitOutcome calls below
	for _, amount := range []float64{0, -1, math.Inf(1)} {
		t.Run(strconv.FormatFloat(amount, 'g', -1, 64), func(t *testing.T) {
			assert.ErrorIsf(t, e.SplitOutcome(t.Context(), &SplitOutcomeRequest{Amount: amount}), errOutcomeAmountInvalid, "SplitOutcome should reject amount %v", amount)
		})
	}

	var captured SignedActionRequest
	expiresAfter := time.Now().Add(time.Hour)
	require.NoError(t, newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse).SplitOutcome(t.Context(), &SplitOutcomeRequest{Outcome: 3, Amount: 4, ExpiresAfter: expiresAfter}), "SplitOutcome must not error")
	assert.JSONEq(t, `{"type":"userOutcome","splitOutcome":{"outcome":3,"amount":"4"}}`, capturedAction(t, &captured), "SplitOutcome should send the split")
	assert.Empty(t, captured.VaultAddress, "SplitOutcome should not act for the configured subaccount")
	assert.Equal(t, new(uint64(expiresAfter.UnixMilli())), captured.ExpiresAfter, "SplitOutcome should send the expiry")
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		return ex.SplitOutcome(ctx, &SplitOutcomeRequest{Outcome: 3, Amount: 4, ExpiresAfter: expiresAfter})
	})

	outcome := uint64(9015)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		// The recorded outcome may no longer be active
		_, outcome = liveOutcomeQuestion(t)
	}
	require.NoError(t, e.SplitOutcome(t.Context(), &SplitOutcomeRequest{Outcome: outcome, Amount: 10}), "SplitOutcome must not error")
	if !mockTests || e.HTTPRecording {
		assert.NoError(t, e.MergeOutcome(t.Context(), &MergeOutcomeRequest{Outcome: outcome, Amount: 10}), "MergeOutcome should merge the live test's split back into quote tokens")
	}
}

func TestMergeOutcome(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.MergeOutcome(t.Context(), nil), common.ErrNilPointer, "MergeOutcome must reject a nil request")
	assert.ErrorIs(t, e.MergeOutcome(t.Context(), &MergeOutcomeRequest{Amount: -1}), errOutcomeAmountInvalid, "MergeOutcome should reject a negative amount")

	var captured SignedActionRequest
	expiresAfter := time.Now().Add(time.Hour)
	require.NoError(t, newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse).MergeOutcome(t.Context(), &MergeOutcomeRequest{Outcome: 1, ExpiresAfter: expiresAfter}), "MergeOutcome must not error")
	assert.JSONEq(t, `{"type":"userOutcome","mergeOutcome":{"outcome":1,"amount":null}}`, capturedAction(t, &captured), "MergeOutcome should send a null amount to merge the maximum")
	assert.Empty(t, captured.VaultAddress, "MergeOutcome should not act for the configured subaccount")
	assert.Equal(t, new(uint64(expiresAfter.UnixMilli())), captured.ExpiresAfter, "MergeOutcome should send the expiry")
	t.Run("a set amount", func(t *testing.T) {
		t.Parallel()
		var captured SignedActionRequest
		ex := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse)
		require.NoError(t, ex.MergeOutcome(t.Context(), &MergeOutcomeRequest{Outcome: 1, Amount: 4}), "MergeOutcome must not error")
		assert.JSONEq(t, `{"type":"userOutcome","mergeOutcome":{"outcome":1,"amount":"4"}}`, capturedAction(t, &captured), "MergeOutcome should send the amount to merge")
	})
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		return ex.MergeOutcome(ctx, &MergeOutcomeRequest{Outcome: 1, ExpiresAfter: expiresAfter})
	})

	arg := &MergeOutcomeRequest{Outcome: 9015}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		// Merging takes both sides, so the live test first splits the quote tokens it merges back
		_, outcome := liveOutcomeQuestion(t)
		require.NoError(t, e.SplitOutcome(t.Context(), &SplitOutcomeRequest{Outcome: outcome, Amount: 10}), "SplitOutcome must not error")
		arg = &MergeOutcomeRequest{Outcome: outcome, Amount: 10}
	}
	assert.NoError(t, e.MergeOutcome(t.Context(), arg), "MergeOutcome should not error")
}

func TestMergeQuestion(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.MergeQuestion(t.Context(), nil), common.ErrNilPointer, "MergeQuestion must reject a nil request")
	assert.ErrorIs(t, e.MergeQuestion(t.Context(), &MergeQuestionRequest{Amount: -1}), errOutcomeAmountInvalid, "MergeQuestion should reject a negative amount")

	var captured SignedActionRequest
	expiresAfter := time.Now().Add(time.Hour)
	require.NoError(t, newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse).MergeQuestion(t.Context(), &MergeQuestionRequest{Question: 2, Amount: 3, ExpiresAfter: expiresAfter}), "MergeQuestion must not error")
	assert.JSONEq(t, `{"type":"userOutcome","mergeQuestion":{"question":2,"amount":"3"}}`, capturedAction(t, &captured), "MergeQuestion should send the merge")
	assert.Empty(t, captured.VaultAddress, "MergeQuestion should not act for the configured subaccount")
	assert.Equal(t, new(uint64(expiresAfter.UnixMilli())), captured.ExpiresAfter, "MergeQuestion should send the expiry")
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		return ex.MergeQuestion(ctx, &MergeQuestionRequest{Question: 2, Amount: 3, ExpiresAfter: expiresAfter})
	})

	arg := &MergeQuestionRequest{Question: 198, Amount: 5}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		// Splitting one outcome and negating its side 1 tokens yields side 0 tokens of every outcome of the question,
		// which the merge turns back into the quote tokens split
		question, outcome := liveOutcomeQuestion(t)
		require.NoError(t, e.SplitOutcome(t.Context(), &SplitOutcomeRequest{Outcome: outcome, Amount: 5}), "SplitOutcome must not error")
		require.NoError(t, e.NegateOutcome(t.Context(), &NegateOutcomeRequest{Question: question, Outcome: outcome, Amount: 5}), "NegateOutcome must not error")
		arg.Question = question
	}
	assert.NoError(t, e.MergeQuestion(t.Context(), arg), "MergeQuestion should not error")
}

func TestNegateOutcome(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.NegateOutcome(t.Context(), nil), common.ErrNilPointer, "NegateOutcome must reject a nil request")
	// Serial, as parallel cases would start only after the NegateOutcome calls below
	for _, amount := range []float64{0, -1, math.Inf(1)} {
		t.Run(strconv.FormatFloat(amount, 'g', -1, 64), func(t *testing.T) {
			assert.ErrorIsf(t, e.NegateOutcome(t.Context(), &NegateOutcomeRequest{Amount: amount}), errOutcomeAmountInvalid, "NegateOutcome should reject amount %v", amount)
		})
	}

	var captured SignedActionRequest
	expiresAfter := time.Now().Add(time.Hour)
	require.NoError(t, newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse).NegateOutcome(t.Context(), &NegateOutcomeRequest{Question: 5, Outcome: 6, Amount: 7, ExpiresAfter: expiresAfter}), "NegateOutcome must not error")
	assert.JSONEq(t, `{"type":"userOutcome","negateOutcome":{"question":5,"outcome":6,"amount":"7"}}`, capturedAction(t, &captured), "NegateOutcome should send the negation")
	assert.Empty(t, captured.VaultAddress, "NegateOutcome should not act for the configured subaccount")
	assert.Equal(t, new(uint64(expiresAfter.UnixMilli())), captured.ExpiresAfter, "NegateOutcome should send the expiry")
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		return ex.NegateOutcome(ctx, &NegateOutcomeRequest{Question: 5, Outcome: 6, Amount: 7, ExpiresAfter: expiresAfter})
	})

	arg := &NegateOutcomeRequest{Question: 198, Outcome: 1473, Amount: 2}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		// Negating takes side 1 tokens, which a split provides; merging the question afterwards returns the quote tokens
		question, outcome := liveOutcomeQuestion(t)
		require.NoError(t, e.SplitOutcome(t.Context(), &SplitOutcomeRequest{Outcome: outcome, Amount: 2}), "SplitOutcome must not error")
		arg.Question, arg.Outcome = question, outcome
	}
	require.NoError(t, e.NegateOutcome(t.Context(), arg), "NegateOutcome must not error")
	if !mockTests || e.HTTPRecording {
		assert.NoError(t, e.MergeQuestion(t.Context(), &MergeQuestionRequest{Question: arg.Question, Amount: 2}), "MergeQuestion should merge the live test's tokens back into quote tokens")
	}
}

func TestClaimRewards(t *testing.T) {
	t.Parallel()
	var captured SignedActionRequest
	require.NoError(t, newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse).ClaimRewards(t.Context()), "ClaimRewards must not error")
	assert.JSONEq(t, `{"type":"claimRewards"}`, capturedAction(t, &captured), "ClaimRewards should send the action")
	assert.Empty(t, captured.VaultAddress, "ClaimRewards should not act for the configured subaccount")
	t.Run("a refused action", func(t *testing.T) {
		t.Parallel()
		ex := newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), rejectedActionResponse)
		assert.ErrorIs(t, ex.ClaimRewards(t.Context()), errActionResponse, "ClaimRewards should return Hyperliquid's refusal")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		referral, err := e.GetReferral(t.Context(), liveAccountAddress(t, e))
		require.NoError(t, err, "GetReferral must not error")
		if referral.UnclaimedRewards <= 0 {
			t.Skip("Live ClaimRewards needs unclaimed rewards, as Hyperliquid rejects a claim without any")
		}
	}
	assert.NoError(t, e.ClaimRewards(t.Context()), "ClaimRewards should not error")
}

func TestBidGossipPriority(t *testing.T) {
	t.Parallel()
	ip := netip.MustParseAddr("203.0.113.7")
	// Serial, as parallel cases would start only after the BidGossipPriority calls below
	for _, tc := range []struct {
		name string
		arg  *GossipPriorityBidRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "an unknown slot", arg: &GossipPriorityBidRequest{SlotID: 3, IP: ip, MaxGasInWei: 1}, err: errGossipSlotInvalid},
		{name: "no IP address", arg: &GossipPriorityBidRequest{MaxGasInWei: 1}, err: errGossipIPInvalid},
		{name: "no maximum gas", arg: &GossipPriorityBidRequest{IP: ip}, err: errMaxGasInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, e.BidGossipPriority(t.Context(), tc.arg), tc.err, "BidGossipPriority should reject a request with %s", tc.name)
		})
	}

	var captured SignedActionRequest
	require.NoError(t, newActionServerExchange(t, subAccountCredentials(), &captured, defaultActionResponse).BidGossipPriority(t.Context(), &GossipPriorityBidRequest{IP: netip.MustParseAddr("::ffff:1.2.3.4"), MaxGasInWei: 100000000}), "BidGossipPriority must not error")
	assert.JSONEq(t, `{"type":"gossipPriorityBid","slotId":0,"ip":"1.2.3.4","maxGas":100000000}`, capturedAction(t, &captured), "BidGossipPriority should send an IPv4-mapped address as IPv4")
	assert.Empty(t, captured.VaultAddress, "BidGossipPriority should not act for the configured subaccount")
	t.Run("the third slot", func(t *testing.T) {
		t.Parallel()
		var thirdSlot SignedActionRequest
		require.NoError(t, newActionServerExchange(t, subAccountCredentials(), &thirdSlot, defaultActionResponse).BidGossipPriority(t.Context(), &GossipPriorityBidRequest{SlotID: 2, IP: ip, MaxGasInWei: 10000000}), "BidGossipPriority must accept slot 2")
		assert.JSONEq(t, `{"type":"gossipPriorityBid","slotId":2,"ip":"203.0.113.7","maxGas":10000000}`, capturedAction(t, &thirdSlot), "BidGossipPriority should send slot 2")
	})
	testRefusedAction(t, func(ctx context.Context, ex *Exchange, expiresAfter time.Time) error {
		return ex.BidGossipPriority(ctx, &GossipPriorityBidRequest{IP: ip, MaxGasInWei: 10000000, ExpiresAfter: expiresAfter})
	})

	// 10000000 wei is the auction's 0.1 HYPE minimum price
	arg := &GossipPriorityBidRequest{SlotID: 1, IP: ip, MaxGasInWei: 10000000}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if !mockTests || e.HTTPRecording {
		skipLiveWithoutPrivateKey(t, e)
		// The mock IP address is a documentation address, while priority only helps the IP address peers see
		if liveGossipPriorityIP == "" {
			t.Skip("Set liveGossipPriorityIP to your node's public IP address to run live gossip priority bids")
		}
		liveIP, err := netip.ParseAddr(liveGossipPriorityIP)
		require.NoError(t, err, "liveGossipPriorityIP must be an IP address")
		status, err := e.GetGossipPriorityAuctionStatus(t.Context())
		require.NoError(t, err, "GetGossipPriorityAuctionStatus must not error")
		require.GreaterOrEqual(t, len(status.Auctions), 2, "GetGossipPriorityAuctionStatus must return slot 1's auction")
		// A winning bid is burned, so the live test only bids the minimum, which can win once the falling price reaches it
		if price := status.Auctions[1].CurrentGas.Float64(); price <= 0 || price > 0.1 {
			t.Skipf("The slot 1 auction price of %v HYPE is not open to the live test's 0.1 HYPE bid", price)
		}
		arg.IP = liveIP
	}
	assert.NoError(t, e.BidGossipPriority(t.Context(), arg), "BidGossipPriority should not error")
}

func TestOrderRequestToWire(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arg  OrderRequest
		err  error
	}{
		{name: "no size", arg: OrderRequest{Price: 1, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}}, err: order.ErrAmountIsInvalid},
		{name: "a reduce-only trigger and no size", arg: OrderRequest{Price: 1, ReduceOnly: true, Trigger: &TriggerOrderType{TriggerPrice: 1, TakeProfitStopLoss: TriggerStopLoss}}, err: order.ErrAmountIsInvalid},
		{name: "no price", arg: OrderRequest{Size: 1, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}}, err: errOrderPriceInvalid},
		{name: "a size beyond 8 decimals", arg: OrderRequest{Price: 1, Size: 0.000000001, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}}, err: errWireNumberRounding},
		{name: "a size that rounds to zero", arg: OrderRequest{Price: 1, Size: 1e-13, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}}, err: errWireNumberRounding},
		{name: "a price beyond 8 decimals", arg: OrderRequest{Price: 0.000000001, Size: 1, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}}, err: errWireNumberRounding},
		{name: "a price that rounds to zero", arg: OrderRequest{Price: 1e-13, Size: 1, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}}, err: errWireNumberRounding},
		{name: "an invalid client order ID", arg: OrderRequest{Price: 1, Size: 1, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}, ClientOrderID: "0x1"}, err: errClientOrderIDInvalid},
		{name: "an unknown time in force", arg: OrderRequest{Price: 1, Size: 1, Limit: &LimitOrderType{TimeInForce: "Fok"}}, err: order.ErrUnsupportedTimeInForce},
		{name: "an unknown trigger kind", arg: OrderRequest{Price: 1, Size: 1, Trigger: &TriggerOrderType{TriggerPrice: 1}}, err: errInvalidTriggerKind},
		{name: "no trigger price", arg: OrderRequest{Price: 1, Size: 1, Trigger: &TriggerOrderType{TakeProfitStopLoss: TriggerStopLoss}}, err: errTriggerPriceRequired},
		{name: "a trigger price beyond 8 decimals", arg: OrderRequest{Price: 1, Size: 1, Trigger: &TriggerOrderType{TriggerPrice: 0.000000001, TakeProfitStopLoss: TriggerStopLoss}}, err: errWireNumberRounding},
		{name: "a trigger price that rounds to zero", arg: OrderRequest{Price: 1, Size: 1, Trigger: &TriggerOrderType{TriggerPrice: 1e-13, TakeProfitStopLoss: TriggerStopLoss}}, err: errWireNumberRounding},
		{name: "no order type", arg: OrderRequest{Price: 1, Size: 1}, err: errOrderTypeRequired},
		{name: "both order types", arg: OrderRequest{Price: 1, Size: 1, Limit: &LimitOrderType{TimeInForce: TimeInForceGTC}, Trigger: &TriggerOrderType{TriggerPrice: 1, TakeProfitStopLoss: TriggerStopLoss}}, err: errOrderTypeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.arg.ToWire()
			assert.ErrorIsf(t, err, tc.err, "ToWire should reject an order with %s", tc.name)
		})
	}

	limit := OrderRequest{Asset: 10107, IsBuy: true, Price: 95.5, Size: 1.5, ReduceOnly: true, Limit: &LimitOrderType{TimeInForce: TimeInForceALO}, ClientOrderID: strings.ToUpper(testClientOrderID)}
	wire, err := limit.ToWire()
	require.NoError(t, err, "ToWire must not error for a limit order")
	exp := OrderWire{Asset: 10107, IsBuy: true, Price: "95.5", Size: "1.5", ReduceOnly: true, Type: OrderTypeWire{Limit: &LimitOrderTypeWire{TimeInForce: TimeInForceALO}}, ClientOrderID: testClientOrderID}
	assert.Equal(t, exp, wire, "ToWire should format the limit order with a lower-case client order ID")

	trigger := OrderRequest{Asset: 0, Price: 79000, Size: 0.001, ReduceOnly: true, Trigger: &TriggerOrderType{IsMarket: true, TriggerPrice: 80000, TakeProfitStopLoss: TriggerStopLoss}}
	wire, err = trigger.ToWire()
	require.NoError(t, err, "ToWire must not error for a trigger order")
	exp = OrderWire{Price: "79000", Size: "0.001", ReduceOnly: true, Type: OrderTypeWire{Trigger: &TriggerOrderTypeWire{IsMarket: true, TriggerPrice: "80000", TakeProfitStopLoss: TriggerStopLoss}}}
	assert.Equal(t, exp, wire, "ToWire should format the trigger order")
}

func TestValidatePriorityGrouping(t *testing.T) {
	t.Parallel()
	immediate := OrderRequest{Limit: &LimitOrderType{TimeInForce: TimeInForceIOC}}
	addLiquidity := OrderRequest{Limit: &LimitOrderType{TimeInForce: TimeInForceALO}}
	for _, tc := range []struct {
		name string
		arg  *PlaceOrdersRequest
		err  error
	}{
		{name: "IOC orders", arg: &PlaceOrdersRequest{Orders: []OrderRequest{immediate, immediate}, PriorityRate: maximumPriorityRate}},
		{name: "ALO orders", arg: &PlaceOrdersRequest{Orders: []OrderRequest{addLiquidity}, Grouping: GroupingNone, PriorityRate: 1}},
		{name: "a rate above the maximum", arg: &PlaceOrdersRequest{Orders: []OrderRequest{immediate}, PriorityRate: maximumPriorityRate + 1}, err: errPriorityRateInvalid},
		{name: "a position TP/SL grouping", arg: &PlaceOrdersRequest{Orders: []OrderRequest{immediate}, Grouping: GroupingPositionTPSL, PriorityRate: 1}, err: errPriorityGroupingInvalid},
		{name: "mixed IOC and ALO orders", arg: &PlaceOrdersRequest{Orders: []OrderRequest{addLiquidity, immediate}, PriorityRate: 1}, err: errPriorityGroupingInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validatePriorityGrouping(tc.arg), tc.err, "validatePriorityGrouping should return the expected error for %s", tc.name)
		})
	}
}

func TestBuilderFeeWire(t *testing.T) {
	t.Parallel()
	spot := OrderRequest{Asset: 10107}
	perpetual := OrderRequest{Asset: 0}
	builder := OrderRequest{Asset: 110000}
	outcome := OrderRequest{Asset: 100279490}
	for _, tc := range []struct {
		name   string
		orders []OrderRequest
		fee    TenthsOfABasisPoint
		err    error
	}{
		{name: "spot orders at the spot maximum", orders: []OrderRequest{spot}, fee: maximumSpotBuilderFee},
		{name: "spot orders above the spot maximum", orders: []OrderRequest{spot}, fee: maximumSpotBuilderFee + 1, err: errBuilderFeeInvalid},
		{name: "a perpetual order above the perpetual maximum", orders: []OrderRequest{spot, perpetual}, fee: maximumPerpetualBuilderFee + 1, err: errBuilderFeeInvalid},
		{name: "a builder DEX order above the perpetual maximum", orders: []OrderRequest{builder}, fee: maximumPerpetualBuilderFee + 1, err: errBuilderFeeInvalid},
		{name: "a perpetual order at the perpetual maximum", orders: []OrderRequest{perpetual}, fee: maximumPerpetualBuilderFee},
		{name: "the first spot market at the spot maximum", orders: []OrderRequest{{Asset: 10000}}, fee: 1000},
		{name: "outcome orders at the spot maximum", orders: []OrderRequest{outcome}, fee: 1000},
		{name: "outcome orders above the spot maximum", orders: []OrderRequest{outcome}, fee: 1001, err: errBuilderFeeInvalid},
		{name: "spot and outcome orders at the spot maximum", orders: []OrderRequest{spot, outcome}, fee: 1000},
		{name: "outcome and spot orders at the spot maximum", orders: []OrderRequest{outcome, spot}, fee: 1000},
		{name: "the first outcome asset at the spot maximum", orders: []OrderRequest{{Asset: 100000000}}, fee: 1000},
		{name: "the last builder DEX asset above the perpetual maximum", orders: []OrderRequest{{Asset: 99999999}}, fee: 101, err: errBuilderFeeInvalid},
		{name: "an outcome and a perpetual order above the perpetual maximum", orders: []OrderRequest{outcome, perpetual}, fee: 101, err: errBuilderFeeInvalid},
		{name: "a spot and a builder DEX order above the perpetual maximum", orders: []OrderRequest{spot, builder}, fee: 101, err: errBuilderFeeInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wire, err := builderFeeWire(&BuilderFee{Builder: testBuilderAddress, Fee: tc.fee}, tc.orders)
			require.ErrorIsf(t, err, tc.err, "builderFeeWire must return the expected error for %s", tc.name)
			if tc.err == nil {
				assert.Equalf(t, BuilderFeeWire{Builder: testBuilderAddress, Fee: tc.fee}, wire, "builderFeeWire should return the fee for %s", tc.name)
			}
		})
	}
	for _, address := range []string{"invalid", testZeroAddress} {
		t.Run(subtestName(address), func(t *testing.T) {
			t.Parallel()
			_, err := builderFeeWire(&BuilderFee{Builder: address}, []OrderRequest{spot})
			assert.ErrorIsf(t, err, errInvalidAddress, "builderFeeWire should reject builder %q", address)
		})
	}
}

func TestModifyOrderID(t *testing.T) {
	t.Parallel()
	orderID, err := modifyOrderID(7, "")
	require.NoError(t, err, "modifyOrderID must not error for an order ID")
	assert.Equal(t, uint64(7), orderID, "modifyOrderID should return the order ID")
	orderID, err = modifyOrderID(0, strings.ToUpper(testClientOrderID))
	require.NoError(t, err, "modifyOrderID must not error for a client order ID")
	assert.Equal(t, testClientOrderID, orderID, "modifyOrderID should return the lower-case client order ID")
	_, err = modifyOrderID(7, testClientOrderID)
	assert.ErrorIs(t, err, errOrderIdentifiersConflict, "modifyOrderID should reject both identifiers")
	_, err = modifyOrderID(0, "")
	assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "modifyOrderID should require an identifier")
	_, err = modifyOrderID(0, "0x1")
	assert.ErrorIs(t, err, errClientOrderIDInvalid, "modifyOrderID should reject an invalid client order ID")
}

func TestParseActionStatuses(t *testing.T) {
	t.Parallel()
	_, err := parseActionStatuses[CancelActionStatusResponse](json.RawMessage(`[`), 1)
	assert.ErrorContains(t, err, "decoding action statuses", "parseActionStatuses should report invalid JSON")
	_, err = parseActionStatuses[CancelActionStatusResponse](json.RawMessage(`null`), 1)
	assert.ErrorIs(t, err, errActionStatusMalformed, "parseActionStatuses should reject a missing response")
	_, err = parseActionStatuses[CancelActionStatusResponse](json.RawMessage(`{"data":{"statuses":["success","success"]}}`), 3)
	assert.ErrorIs(t, err, errActionStatusCount, "parseActionStatuses should reject a status count that does not match the batch")
	statuses, err := parseActionStatuses[CancelActionStatusResponse](json.RawMessage(`{"type":"cancel","data":{"statuses":[{"error":"Invalid nonce"}]}}`), 2)
	require.NoError(t, err, "parseActionStatuses must not error for a lone status")
	assert.Equal(t, []CancelActionStatusResponse{{Error: "Invalid nonce"}, {Error: "Invalid nonce"}}, statuses, "parseActionStatuses should apply a lone status to every item")
}

func TestParseActionStatus(t *testing.T) {
	t.Parallel()
	_, err := parseActionStatus[CancelActionStatusResponse](json.RawMessage(`[`))
	assert.ErrorContains(t, err, "decoding action status response", "parseActionStatus should report invalid JSON")
	for _, response := range []string{`null`, `{"data":{}}`, `{"data":{"status":null}}`} {
		t.Run(subtestName(response), func(t *testing.T) {
			t.Parallel()
			_, err := parseActionStatus[CancelActionStatusResponse](json.RawMessage(response))
			assert.ErrorIsf(t, err, errActionStatusMalformed, "parseActionStatus should reject %s", response)
			assert.ErrorContainsf(t, err, "missing status", "parseActionStatus should report the status %s is missing", response)
		})
	}
	_, err = parseActionStatus[CancelActionStatusResponse](json.RawMessage(`{"data":{"status":"unknown"}}`))
	assert.ErrorIs(t, err, errUnknownCancelStatus, "parseActionStatus should return the status's decoding error")
	refused, err := parseActionStatus[CancelActionStatusResponse](json.RawMessage(`{"data":{"status":{"error":"Order ID is null."}}}`))
	require.NoError(t, err, "parseActionStatus must not error for a status that mentions null")
	assert.Equal(t, &CancelActionStatusResponse{Error: "Order ID is null."}, refused, "parseActionStatus should decode a status that mentions null")
	_, err = parseActionStatus[TWAPOrderStatusResponse](json.RawMessage(`{"data":{"status":[]}}`))
	assert.ErrorContains(t, err, "decoding action status: ", "parseActionStatus should report an undecodable status")
	status, err := parseActionStatus[TWAPOrderStatusResponse](json.RawMessage(`{"type":"twapOrder","data":{"status":{"running":{"twapId":2}}}}`))
	require.NoError(t, err, "parseActionStatus must not error")
	assert.Equal(t, &TWAPOrderStatusResponse{Running: &TWAPRunningStatus{TWAPID: 2}}, status, "parseActionStatus should decode the status")
}

func TestOrderActionStatusResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for data, exp := range map[string]OrderActionStatusResponse{
		`"waitingForFill"`:    {Waiting: orderStatusWaitingForFill},
		`"waitingForTrigger"`: {Waiting: orderStatusWaitingForTrigger},
		`{"resting":{"oid":1,"cloid":"` + testClientOrderID + `"}}`:                                  {Resting: &RestingOrderStatus{OrderID: 1, ClientOrderID: testClientOrderID}},
		`{"filled":{"totalSz":"0.02","avgPx":"1891.4","oid":2,"cloid":"` + testClientOrderID + `"}}`: {Filled: &FilledOrderStatus{TotalSize: 0.02, AveragePrice: 1891.4, OrderID: 2, ClientOrderID: testClientOrderID}},
		`{"error":"Order must have minimum value of $10."}`:                                          {Error: "Order must have minimum value of $10."},
	} {
		t.Run(subtestName(data), func(t *testing.T) {
			t.Parallel()
			var status OrderActionStatusResponse
			require.NoErrorf(t, json.Unmarshal([]byte(data), &status), "Unmarshal must not error for %s", data)
			assert.Equalf(t, exp, status, "OrderActionStatus should decode %s", data)
		})
	}
	for _, data := range []string{`"unknown"`, `{}`, `{"resting":{"oid":0}}`, `{"filled":{"oid":0}}`, `{"resting":{"oid":1},"error":"e"}`} {
		t.Run(subtestName(data), func(t *testing.T) {
			t.Parallel()
			var status OrderActionStatusResponse
			assert.ErrorIsf(t, json.Unmarshal([]byte(data), &status), errActionStatusMalformed, "OrderActionStatus should reject %s", data)
		})
	}
	// Unmarshal rejects an unterminated string before calling the method, so the method is called directly
	assert.Error(t, new(OrderActionStatusResponse).UnmarshalJSON([]byte(`"`)), "OrderActionStatus should reject an unterminated status string")
	var status OrderActionStatusResponse
	assert.Error(t, json.Unmarshal([]byte(`{"resting":1}`), &status), "OrderActionStatus should reject a mistyped resting status")
}

func TestCancelActionStatusResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var status CancelActionStatusResponse
	require.NoError(t, json.Unmarshal([]byte(`"success"`), &status), "Unmarshal must not error for success")
	assert.Equal(t, CancelActionStatusResponse{}, status, "CancelActionStatus should decode success without an error")
	require.NoError(t, json.Unmarshal([]byte(`{"error":"Order was never placed, already canceled, or filled."}`), &status), "Unmarshal must not error for an error")
	assert.Equal(t, CancelActionStatusResponse{Error: "Order was never placed, already canceled, or filled."}, status, "CancelActionStatus should decode the error")
	assert.ErrorIs(t, json.Unmarshal([]byte(`"unknown"`), &status), errUnknownCancelStatus, "CancelActionStatus should reject an unknown status")
	assert.ErrorIs(t, json.Unmarshal([]byte(`{}`), &status), errActionStatusMalformed, "CancelActionStatus should reject an object without an error")
	assert.Error(t, json.Unmarshal([]byte(`{"error":1}`), &status), "CancelActionStatus should reject a mistyped error")
	// Unmarshal rejects an unterminated string before calling the method, so the method is called directly
	assert.Error(t, new(CancelActionStatusResponse).UnmarshalJSON([]byte(`"`)), "CancelActionStatus should reject an unterminated string")
	t.Run("success after an error", func(t *testing.T) {
		t.Parallel()
		status := CancelActionStatusResponse{Error: "refused"}
		require.NoError(t, json.Unmarshal([]byte(`"success"`), &status), "Unmarshal must not error for success")
		assert.Empty(t, status, "CancelActionStatus should clear an earlier error when it decodes success")
	})
}

func TestTWAPOrderStatusResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for data, exp := range map[string]TWAPOrderStatusResponse{
		`{"running":{"twapId":77738308}}`:             {Running: &TWAPRunningStatus{TWAPID: 77738308}},
		`{"error":"Invalid TWAP duration: 1 min(s)"}`: {Error: "Invalid TWAP duration: 1 min(s)"},
	} {
		t.Run(subtestName(data), func(t *testing.T) {
			t.Parallel()
			var status TWAPOrderStatusResponse
			require.NoErrorf(t, json.Unmarshal([]byte(data), &status), "Unmarshal must not error for %s", data)
			assert.Equalf(t, exp, status, "TWAPOrderStatus should decode %s", data)
		})
	}
	for _, data := range []string{`{}`, `{"running":{"twapId":0}}`, `{"running":{"twapId":1},"error":"e"}`} {
		t.Run(subtestName(data), func(t *testing.T) {
			t.Parallel()
			var status TWAPOrderStatusResponse
			assert.ErrorIsf(t, json.Unmarshal([]byte(data), &status), errActionStatusMalformed, "TWAPOrderStatus should reject %s", data)
		})
	}
	var status TWAPOrderStatusResponse
	assert.Error(t, json.Unmarshal([]byte(`[]`), &status), "TWAPOrderStatus should reject an array")
}

func TestValidateClientOrderID(t *testing.T) {
	t.Parallel()
	for _, clientOrderID := range []string{testClientOrderID, strings.ToUpper(testClientOrderID)} {
		t.Run(subtestName(clientOrderID), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateClientOrderID(clientOrderID), "validateClientOrderID should accept %s", clientOrderID)
		})
	}
	for _, clientOrderID := range []string{"", "0x1", testClientOrderID[2:] + "00", "0x" + strings.Repeat("g", 32)} {
		t.Run(subtestName(clientOrderID), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, validateClientOrderID(clientOrderID), errClientOrderIDInvalid, "validateClientOrderID should reject %q", clientOrderID)
		})
	}
}

func TestFormatOutcomeAmount(t *testing.T) {
	t.Parallel()
	amount, err := formatOutcomeAmount(10)
	require.NoError(t, err, "formatOutcomeAmount must not error")
	assert.Equal(t, "10", amount, "formatOutcomeAmount should format the amount")
	for _, value := range []float64{0, -1, math.NaN(), 1e-13} {
		t.Run(strconv.FormatFloat(value, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			_, err := formatOutcomeAmount(value)
			assert.ErrorIsf(t, err, errOutcomeAmountInvalid, "formatOutcomeAmount should reject %v", value)
		})
	}
}

func TestFormatMergeAmount(t *testing.T) {
	t.Parallel()
	amount, err := formatMergeAmount(0)
	require.NoError(t, err, "formatMergeAmount must not error for zero")
	assert.Nil(t, amount, "formatMergeAmount should merge the maximum for zero")
	amount, err = formatMergeAmount(2.5)
	require.NoError(t, err, "formatMergeAmount must not error")
	assert.Equal(t, new("2.5"), amount, "formatMergeAmount should format the amount")
	_, err = formatMergeAmount(-1)
	assert.ErrorIs(t, err, errOutcomeAmountInvalid, "formatMergeAmount should reject a negative amount")
}

func TestExpiresAfterMilli(t *testing.T) {
	t.Parallel()
	expiresAfter, err := expiresAfterMilli(time.Time{})
	require.NoError(t, err, "expiresAfterMilli must not error for no expiry")
	assert.Nil(t, expiresAfter, "expiresAfterMilli should not set an expiry")
	for _, tc := range []struct {
		name  string
		delay time.Duration
		err   error
	}{
		{name: "a passed expiry", delay: -time.Millisecond, err: errExpiresAfterPassed},
		{name: "an expiry now", err: errExpiresAfterPassed},
		{name: "an expiry a millisecond ahead", delay: time.Millisecond},
		{name: "an expiry a minute ahead", delay: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// Off the millisecond the simulated clock starts on, so cutting the clock or rounding the expiry to one fails
				time.Sleep(700 * time.Microsecond)
				expiry := time.Now().Add(tc.delay)
				expiresAfter, err := expiresAfterMilli(expiry)
				require.ErrorIs(t, err, tc.err, "expiresAfterMilli must reject only an expiry that is not ahead")
				if tc.err != nil {
					assert.Nil(t, expiresAfter, "expiresAfterMilli should return no expiry with an error")
					return
				}
				assert.Equal(t, new(uint64(expiry.UnixMilli())), expiresAfter, "expiresAfterMilli should convert the expiry to Unix milliseconds")
			})
		})
	}
	t.Run("an expiry the request cannot hold", func(t *testing.T) {
		t.Parallel()
		_, err := expiresAfterMilli(time.UnixMilli(math.MaxInt64).Add(time.Millisecond))
		assert.ErrorIs(t, err, common.ErrTimeTooLate, "expiresAfterMilli should reject an expiry the request cannot hold")
	})
}

func TestSendUserSignedAction(t *testing.T) {
	t.Parallel()
	missing, _ := newRoleServerExchange(t, nil, nil, nil)
	_, err := missing.sendUserSignedAction(t.Context(), signingCredentials(), &USDSendAction{Destination: testWithdrawalAddress, Amount: "1"})
	require.ErrorIs(t, err, request.ErrAuthRequestFailed, "sendUserSignedAction must report failed authority as an authentication failure")

	var captured SignedActionRequest
	ex := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse)
	_, err = ex.sendUserSignedAction(t.Context(), signingCredentials(), &TokenDelegateAction{Validator: "invalid", AmountInWei: 1})
	require.ErrorIs(t, err, errEIP712Field, "sendUserSignedAction must return a signing error")
	ex.Config.UseSandbox = true
	nonce, err := ex.sendUserSignedAction(t.Context(), signingCredentials(), &USDSendAction{Destination: testWithdrawalAddress, Amount: "1"})
	require.NoError(t, err, "sendUserSignedAction must not error")
	exp := `{"type":"usdSend","signatureChainId":"0x66eee","hyperliquidChain":"Testnet","destination":"` + testWithdrawalAddress + `","amount":"1","time":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "sendUserSignedAction should send the payload for testnet in sandbox mode")
	assert.Equal(t, nonce, captured.Nonce, "sendUserSignedAction should send the action's nonce as the request nonce")
	signature, err := signUserSignedAction(testPrivateKey, "HyperliquidTransaction:UsdSend", []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Testnet"},
		{Name: "destination", Type: "string", Value: testWithdrawalAddress},
		{Name: "amount", Type: "string", Value: "1"},
		{Name: "time", Type: "uint64", Value: nonce},
	})
	require.NoError(t, err, "signUserSignedAction must not error")
	assert.Equal(t, signature, captured.Signature, "sendUserSignedAction should sign the chain, fields and nonce it sends, in order")

	rejected := newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), `{"status":"err","response":"Insufficient balance."}`)
	_, err = rejected.sendUserSignedAction(t.Context(), signingCredentials(), &USDSendAction{Destination: testWithdrawalAddress, Amount: "1"})
	assert.ErrorIs(t, err, errActionResponse, "sendUserSignedAction should return a rejected action")
	assert.True(t, authorityCached(t, rejected), "sendUserSignedAction should keep the validated authority after a rejection unrelated to the signer")

	signerRejected := newActionServerExchange(t, signingCredentials(), new(SignedActionRequest), `{"status":"err","response":"L1 error: User or API Wallet 0x0123456789abcdef0123456789abcdef01234567 does not exist."}`)
	_, err = signerRejected.sendUserSignedAction(t.Context(), signingCredentials(), &USDSendAction{Destination: testWithdrawalAddress, Amount: "1"})
	assert.ErrorIs(t, err, errSignerRejected, "sendUserSignedAction should return a signer rejection")
	assert.False(t, authorityCached(t, signerRejected), "sendUserSignedAction should revalidate authority after a signer rejection")
}

// assertSignedFieldsSent checks a user-signed payload's JSON body carries its type, the signature chain ID and exactly
// the fields it signs, since Hyperliquid recovers the signer by hashing the fields it receives
func assertSignedFieldsSent(t *testing.T, payload userSignedPayload, actionType string, fields []eip712Field) {
	t.Helper()
	exp := map[string]any{"type": actionType, "signatureChainId": userSignedChainIDHex}
	for _, field := range fields {
		exp[field.Name] = field.Value
	}
	expJSON, err := json.Marshal(exp)
	require.NoError(t, err, "Marshal must not error for the expected body")
	payloadJSON, err := json.Marshal(payload)
	require.NoError(t, err, "Marshal must not error for the payload")
	assert.JSONEq(t, string(expJSON), string(payloadJSON), "The payload should send its type, the signature chain ID and exactly the fields it signs")
}

func TestSendAssetActionSetEnvelope(t *testing.T) {
	t.Parallel()
	action := &SendAssetAction{Destination: testWithdrawalAddress, Amount: "1.5"}
	action.setEnvelope("Testnet", vectorNonce)
	exp := &SendAssetAction{Type: "sendAsset", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Testnet", Destination: testWithdrawalAddress, Amount: "1.5", Nonce: vectorNonce}
	assert.Equal(t, exp, action, "setEnvelope should set the sendAsset type, signature chain ID, chain and nonce")
}

func TestSendAssetActionSigningFields(t *testing.T) {
	t.Parallel()
	action := &SendAssetAction{Type: "sendAsset", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Mainnet", Destination: testWithdrawalAddress, SourceDEX: "spot", DestinationDEX: "xyz", Token: "USDC", Amount: "1.5", FromSubAccount: testSubAccountAddress, Nonce: vectorNonce}
	primaryType, fields := action.signingFields()
	assert.Equal(t, "HyperliquidTransaction:SendAsset", primaryType, "signingFields should return the SendAsset primary type")
	exp := []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Mainnet"},
		{Name: "destination", Type: "string", Value: testWithdrawalAddress},
		{Name: "sourceDex", Type: "string", Value: "spot"},
		{Name: "destinationDex", Type: "string", Value: "xyz"},
		{Name: "token", Type: "string", Value: "USDC"},
		{Name: "amount", Type: "string", Value: "1.5"},
		{Name: "fromSubAccount", Type: "string", Value: testSubAccountAddress},
		{Name: "nonce", Type: "uint64", Value: uint64(vectorNonce)},
	}
	assert.Equal(t, exp, fields, "signingFields should list the fields in EIP-712 type order")
	assertSignedFieldsSent(t, action, "sendAsset", fields)
}

func TestSendToEVMWithDataActionSetEnvelope(t *testing.T) {
	t.Parallel()
	action := &SendToEVMWithDataAction{Token: "USDC:0x6d1e7cde53ba9467b783cb7c530ce054", Amount: "5"}
	action.setEnvelope("Testnet", vectorNonce)
	exp := &SendToEVMWithDataAction{Type: "sendToEvmWithData", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Testnet", Token: "USDC:0x6d1e7cde53ba9467b783cb7c530ce054", Amount: "5", Nonce: vectorNonce}
	assert.Equal(t, exp, action, "setEnvelope should set the sendToEvmWithData type, signature chain ID, chain and nonce")
}

func TestSendToEVMWithDataActionSigningFields(t *testing.T) {
	t.Parallel()
	action := &SendToEVMWithDataAction{
		Type:                 "sendToEvmWithData",
		SignatureChainID:     userSignedChainIDHex,
		HyperliquidChain:     "Mainnet",
		Token:                "USDC:0x6d1e7cde53ba9467b783cb7c530ce054",
		Amount:               "5",
		SourceDEX:            "spot",
		DestinationRecipient: testWithdrawalAddress,
		AddressEncoding:      AddressEncodingHex,
		DestinationChainID:   999,
		GasLimit:             200000,
		Data:                 "0xdeadbeef",
		Nonce:                vectorNonce,
	}
	primaryType, fields := action.signingFields()
	assert.Equal(t, "HyperliquidTransaction:SendToEvmWithData", primaryType, "signingFields should return the SendToEvmWithData primary type")
	exp := []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Mainnet"},
		{Name: "token", Type: "string", Value: "USDC:0x6d1e7cde53ba9467b783cb7c530ce054"},
		{Name: "amount", Type: "string", Value: "5"},
		{Name: "sourceDex", Type: "string", Value: "spot"},
		{Name: "destinationRecipient", Type: "string", Value: testWithdrawalAddress},
		{Name: "addressEncoding", Type: "string", Value: AddressEncodingHex},
		{Name: "destinationChainId", Type: "uint32", Value: uint32(999)},
		{Name: "gasLimit", Type: "uint64", Value: uint64(200000)},
		{Name: "data", Type: "bytes", Value: "0xdeadbeef"},
		{Name: "nonce", Type: "uint64", Value: uint64(vectorNonce)},
	}
	assert.Equal(t, exp, fields, "signingFields should list the fields in EIP-712 type order")
	assertSignedFieldsSent(t, action, "sendToEvmWithData", fields)
}

func TestUSDSendActionSetEnvelope(t *testing.T) {
	t.Parallel()
	action := &USDSendAction{Destination: testWithdrawalAddress, Amount: "1.5"}
	action.setEnvelope("Testnet", vectorNonce)
	exp := &USDSendAction{Type: "usdSend", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Testnet", Destination: testWithdrawalAddress, Amount: "1.5", Time: vectorNonce}
	assert.Equal(t, exp, action, "setEnvelope should set the usdSend type, signature chain ID, chain and time nonce")
}

func TestUSDSendActionSigningFields(t *testing.T) {
	t.Parallel()
	action := &USDSendAction{Type: "usdSend", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Mainnet", Destination: testWithdrawalAddress, Amount: "1.5", Time: vectorNonce}
	primaryType, fields := action.signingFields()
	assert.Equal(t, "HyperliquidTransaction:UsdSend", primaryType, "signingFields should return the UsdSend primary type")
	exp := []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Mainnet"},
		{Name: "destination", Type: "string", Value: testWithdrawalAddress},
		{Name: "amount", Type: "string", Value: "1.5"},
		{Name: "time", Type: "uint64", Value: uint64(vectorNonce)},
	}
	assert.Equal(t, exp, fields, "signingFields should list the fields in EIP-712 type order")
	assertSignedFieldsSent(t, action, "usdSend", fields)
}

func TestSpotSendActionSetEnvelope(t *testing.T) {
	t.Parallel()
	action := &SpotSendAction{Destination: testWithdrawalAddress, Token: "HYPE:0x0d01dc56dcaaca66ad901c959b4011ec"}
	action.setEnvelope("Testnet", vectorNonce)
	exp := &SpotSendAction{Type: "spotSend", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Testnet", Destination: testWithdrawalAddress, Token: "HYPE:0x0d01dc56dcaaca66ad901c959b4011ec", Time: vectorNonce}
	assert.Equal(t, exp, action, "setEnvelope should set the spotSend type, signature chain ID, chain and time nonce")
}

func TestSpotSendActionSigningFields(t *testing.T) {
	t.Parallel()
	action := &SpotSendAction{Type: "spotSend", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Mainnet", Destination: testWithdrawalAddress, Token: "HYPE:0x0d01dc56dcaaca66ad901c959b4011ec", Amount: "1.5", Time: vectorNonce}
	primaryType, fields := action.signingFields()
	assert.Equal(t, "HyperliquidTransaction:SpotSend", primaryType, "signingFields should return the SpotSend primary type")
	exp := []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Mainnet"},
		{Name: "destination", Type: "string", Value: testWithdrawalAddress},
		{Name: "token", Type: "string", Value: "HYPE:0x0d01dc56dcaaca66ad901c959b4011ec"},
		{Name: "amount", Type: "string", Value: "1.5"},
		{Name: "time", Type: "uint64", Value: uint64(vectorNonce)},
	}
	assert.Equal(t, exp, fields, "signingFields should list the fields in EIP-712 type order")
	assertSignedFieldsSent(t, action, "spotSend", fields)
}

func TestUSDClassTransferActionSetEnvelope(t *testing.T) {
	t.Parallel()
	action := &USDClassTransferAction{Amount: "1", ToPerpetual: true}
	action.setEnvelope("Testnet", vectorNonce)
	exp := &USDClassTransferAction{Type: "usdClassTransfer", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Testnet", Amount: "1", ToPerpetual: true, Nonce: vectorNonce}
	assert.Equal(t, exp, action, "setEnvelope should set the usdClassTransfer type, signature chain ID, chain and nonce")
}

func TestUSDClassTransferActionSigningFields(t *testing.T) {
	t.Parallel()
	action := &USDClassTransferAction{Type: "usdClassTransfer", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Mainnet", Amount: "1 subaccount:" + testSubAccountAddress, ToPerpetual: true, Nonce: vectorNonce}
	primaryType, fields := action.signingFields()
	assert.Equal(t, "HyperliquidTransaction:UsdClassTransfer", primaryType, "signingFields should return the UsdClassTransfer primary type")
	exp := []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Mainnet"},
		{Name: "amount", Type: "string", Value: "1 subaccount:" + testSubAccountAddress},
		{Name: "toPerp", Type: "bool", Value: true},
		{Name: "nonce", Type: "uint64", Value: uint64(vectorNonce)},
	}
	assert.Equal(t, exp, fields, "signingFields should list the fields in EIP-712 type order")
	assertSignedFieldsSent(t, action, "usdClassTransfer", fields)
}

func TestCDepositActionSetEnvelope(t *testing.T) {
	t.Parallel()
	action := &CDepositAction{AmountInWei: 100000000}
	action.setEnvelope("Testnet", vectorNonce)
	exp := &CDepositAction{Type: "cDeposit", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Testnet", AmountInWei: 100000000, Nonce: vectorNonce}
	assert.Equal(t, exp, action, "setEnvelope should set the cDeposit type, signature chain ID, chain and nonce")
}

func TestCDepositActionSigningFields(t *testing.T) {
	t.Parallel()
	action := &CDepositAction{Type: "cDeposit", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Mainnet", AmountInWei: 100000000, Nonce: vectorNonce}
	primaryType, fields := action.signingFields()
	assert.Equal(t, "HyperliquidTransaction:CDeposit", primaryType, "signingFields should return the CDeposit primary type")
	exp := []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Mainnet"},
		{Name: "wei", Type: "uint64", Value: uint64(100000000)},
		{Name: "nonce", Type: "uint64", Value: uint64(vectorNonce)},
	}
	assert.Equal(t, exp, fields, "signingFields should list the fields in EIP-712 type order")
	assertSignedFieldsSent(t, action, "cDeposit", fields)
}

func TestCWithdrawActionSetEnvelope(t *testing.T) {
	t.Parallel()
	action := &CWithdrawAction{AmountInWei: 50000000}
	action.setEnvelope("Testnet", vectorNonce)
	exp := &CWithdrawAction{Type: "cWithdraw", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Testnet", AmountInWei: 50000000, Nonce: vectorNonce}
	assert.Equal(t, exp, action, "setEnvelope should set the cWithdraw type, signature chain ID, chain and nonce")
}

func TestCWithdrawActionSigningFields(t *testing.T) {
	t.Parallel()
	action := &CWithdrawAction{Type: "cWithdraw", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Mainnet", AmountInWei: 50000000, Nonce: vectorNonce}
	primaryType, fields := action.signingFields()
	assert.Equal(t, "HyperliquidTransaction:CWithdraw", primaryType, "signingFields should return the CWithdraw primary type")
	exp := []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Mainnet"},
		{Name: "wei", Type: "uint64", Value: uint64(50000000)},
		{Name: "nonce", Type: "uint64", Value: uint64(vectorNonce)},
	}
	assert.Equal(t, exp, fields, "signingFields should list the fields in EIP-712 type order")
	assertSignedFieldsSent(t, action, "cWithdraw", fields)
}

func TestTokenDelegateActionSetEnvelope(t *testing.T) {
	t.Parallel()
	action := &TokenDelegateAction{Validator: testValidatorAddress, AmountInWei: 2}
	action.setEnvelope("Testnet", vectorNonce)
	exp := &TokenDelegateAction{Type: "tokenDelegate", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Testnet", Validator: testValidatorAddress, AmountInWei: 2, Nonce: vectorNonce}
	assert.Equal(t, exp, action, "setEnvelope should set the tokenDelegate type, signature chain ID, chain and nonce")
}

func TestTokenDelegateActionSigningFields(t *testing.T) {
	t.Parallel()
	action := &TokenDelegateAction{Type: "tokenDelegate", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Mainnet", Validator: testValidatorAddress, AmountInWei: 2, IsUndelegate: true, Nonce: vectorNonce}
	primaryType, fields := action.signingFields()
	assert.Equal(t, "HyperliquidTransaction:TokenDelegate", primaryType, "signingFields should return the TokenDelegate primary type")
	exp := []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Mainnet"},
		{Name: "validator", Type: "address", Value: testValidatorAddress},
		{Name: "wei", Type: "uint64", Value: uint64(2)},
		{Name: "isUndelegate", Type: "bool", Value: true},
		{Name: "nonce", Type: "uint64", Value: uint64(vectorNonce)},
	}
	assert.Equal(t, exp, fields, "signingFields should list the fields in EIP-712 type order")
	assertSignedFieldsSent(t, action, "tokenDelegate", fields)
}

func TestApproveAgentActionSetEnvelope(t *testing.T) {
	t.Parallel()
	action := &ApproveAgentAction{AgentAddress: testAgentAddress, AgentName: "gct"}
	action.setEnvelope("Testnet", vectorNonce)
	exp := &ApproveAgentAction{Type: "approveAgent", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Testnet", AgentAddress: testAgentAddress, AgentName: "gct", Nonce: vectorNonce}
	assert.Equal(t, exp, action, "setEnvelope should set the approveAgent type, signature chain ID, chain and nonce")
}

func TestApproveAgentActionSigningFields(t *testing.T) {
	t.Parallel()
	action := &ApproveAgentAction{Type: "approveAgent", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Mainnet", AgentAddress: testAgentAddress, AgentName: "gct valid_until 1700000600000", Nonce: vectorNonce}
	primaryType, fields := action.signingFields()
	assert.Equal(t, "HyperliquidTransaction:ApproveAgent", primaryType, "signingFields should return the ApproveAgent primary type")
	exp := []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Mainnet"},
		{Name: "agentAddress", Type: "address", Value: testAgentAddress},
		{Name: "agentName", Type: "string", Value: "gct valid_until 1700000600000"},
		{Name: "nonce", Type: "uint64", Value: uint64(vectorNonce)},
	}
	assert.Equal(t, exp, fields, "signingFields should list the fields in EIP-712 type order")
	assertSignedFieldsSent(t, action, "approveAgent", fields)
}

func TestApproveBuilderFeeActionSetEnvelope(t *testing.T) {
	t.Parallel()
	action := &ApproveBuilderFeeAction{MaxFeeRate: "0.001%", Builder: testBuilderAddress}
	action.setEnvelope("Testnet", vectorNonce)
	exp := &ApproveBuilderFeeAction{Type: "approveBuilderFee", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Testnet", MaxFeeRate: "0.001%", Builder: testBuilderAddress, Nonce: vectorNonce}
	assert.Equal(t, exp, action, "setEnvelope should set the approveBuilderFee type, signature chain ID, chain and nonce")
}

func TestApproveBuilderFeeActionSigningFields(t *testing.T) {
	t.Parallel()
	action := &ApproveBuilderFeeAction{Type: "approveBuilderFee", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Mainnet", MaxFeeRate: "0.001%", Builder: testBuilderAddress, Nonce: vectorNonce}
	primaryType, fields := action.signingFields()
	assert.Equal(t, "HyperliquidTransaction:ApproveBuilderFee", primaryType, "signingFields should return the ApproveBuilderFee primary type")
	exp := []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Mainnet"},
		{Name: "maxFeeRate", Type: "string", Value: "0.001%"},
		{Name: "builder", Type: "address", Value: testBuilderAddress},
		{Name: "nonce", Type: "uint64", Value: uint64(vectorNonce)},
	}
	assert.Equal(t, exp, fields, "signingFields should list the fields in EIP-712 type order")
	assertSignedFieldsSent(t, action, "approveBuilderFee", fields)
}

func TestUserSetAbstractionActionSetEnvelope(t *testing.T) {
	t.Parallel()
	action := &UserSetAbstractionAction{User: testAccountAddress, Abstraction: AccountAbstractionPortfolioMargin}
	action.setEnvelope("Testnet", vectorNonce)
	exp := &UserSetAbstractionAction{Type: "userSetAbstraction", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Testnet", User: testAccountAddress, Abstraction: AccountAbstractionPortfolioMargin, Nonce: vectorNonce}
	assert.Equal(t, exp, action, "setEnvelope should set the userSetAbstraction type, signature chain ID, chain and nonce")
}

func TestUserSetAbstractionActionSigningFields(t *testing.T) {
	t.Parallel()
	action := &UserSetAbstractionAction{Type: "userSetAbstraction", SignatureChainID: userSignedChainIDHex, HyperliquidChain: "Mainnet", User: testAccountAddress, Abstraction: AccountAbstractionPortfolioMargin, Nonce: vectorNonce}
	primaryType, fields := action.signingFields()
	assert.Equal(t, "HyperliquidTransaction:UserSetAbstraction", primaryType, "signingFields should return the UserSetAbstraction primary type")
	exp := []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Mainnet"},
		{Name: "user", Type: "address", Value: testAccountAddress},
		{Name: "abstraction", Type: "string", Value: "portfolioMargin"},
		{Name: "nonce", Type: "uint64", Value: uint64(vectorNonce)},
	}
	assert.Equal(t, exp, fields, "signingFields should list the fields in EIP-712 type order")
	assertSignedFieldsSent(t, action, "userSetAbstraction", fields)
}

func TestUserSignedFields(t *testing.T) {
	t.Parallel()
	exp := []eip712Field{
		{Name: "hyperliquidChain", Type: "string", Value: "Testnet"},
		{Name: "amount", Type: "string", Value: "1"},
		{Name: "time", Type: "uint64", Value: uint64(1700000000000)},
	}
	assert.Equal(t, exp, userSignedFields("Testnet", nonceFieldTime, 1700000000000, eip712Field{Name: "amount", Type: "string", Value: "1"}), "userSignedFields should list the chain, the fields and then the nonce")
}

func TestSendAccountSignedAction(t *testing.T) {
	t.Parallel()
	action := &USDSendAction{Destination: testWithdrawalAddress, Amount: "1"}
	_, err := newActionServerExchange(t, subAccountCredentials(), new(SignedActionRequest), defaultActionResponse).sendAccountSignedAction(t.Context(), action)
	require.ErrorIs(t, err, errSubAccountUnsupported, "sendAccountSignedAction must reject a configured subaccount")
	_, err = newActionServerExchange(t, agentCredentials(), new(SignedActionRequest), defaultActionResponse).sendAccountSignedAction(t.Context(), action)
	require.ErrorIs(t, err, errUserSignedMasterRequired, "sendAccountSignedAction must require the account's own key")

	var captured SignedActionRequest
	nonce, err := newActionServerExchange(t, signingCredentials(), &captured, defaultActionResponse).sendAccountSignedAction(t.Context(), action)
	require.NoError(t, err, "sendAccountSignedAction must not error")
	exp := `{"type":"usdSend","signatureChainId":"0x66eee","hyperliquidChain":"Mainnet","destination":"` + testWithdrawalAddress + `","amount":"1","time":` + strconv.FormatUint(nonce, 10) + `}`
	assert.JSONEq(t, exp, capturedAction(t, &captured), "sendAccountSignedAction should send the action signed with the account's key")
	assert.Equal(t, nonce, captured.Nonce, "sendAccountSignedAction should send the action's nonce as the request nonce")
}

func TestGetAccountSigningCredentials(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	sharedtestvalues.SetTestCredentials(ex, signingCredentials())
	credentials, err := ex.getAccountSigningCredentials(t.Context())
	require.NoError(t, err, "getAccountSigningCredentials must not error")
	assert.Equal(t, testAccountAddress, credentials.Key, "getAccountSigningCredentials should return the account's credentials")
	sharedtestvalues.SetTestCredentials(ex, subAccountCredentials())
	_, err = ex.getAccountSigningCredentials(t.Context())
	assert.ErrorIs(t, err, errSubAccountUnsupported, "getAccountSigningCredentials should reject a configured subaccount")
	sharedtestvalues.SetTestCredentials(ex, agentCredentials())
	_, err = ex.getAccountSigningCredentials(t.Context())
	assert.ErrorIs(t, err, errUserSignedMasterRequired, "getAccountSigningCredentials should require the account's own key")
}

func TestPrepareTransfer(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"invalid", testZeroAddress} {
		t.Run(subtestName(address), func(t *testing.T) {
			t.Parallel()
			_, _, err := prepareTransfer(address, 1)
			assert.ErrorIsf(t, err, errInvalidAddress, "prepareTransfer should reject destination %q", address)
		})
	}
	_, _, err := prepareTransfer(testWithdrawalAddress, 0)
	assert.ErrorIs(t, err, errTransferAmountInvalid, "prepareTransfer should reject a zero amount")
	destination, amount, err := prepareTransfer("0X"+strings.ToUpper(testAccountAddress[2:]), 1.5)
	require.NoError(t, err, "prepareTransfer must not error")
	assert.Equal(t, testAccountAddress, destination, "prepareTransfer should normalise the destination to lower case")
	assert.Equal(t, "1.5", amount, "prepareTransfer should format the amount")
}

func TestAbstractionUser(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, subAccount, user, role, exp string
		lookups                           int32
		err                               error
	}{
		{name: "default master", exp: testAccountAddress},
		{name: "blank user", user: "  ", exp: testAccountAddress},
		{name: "explicit master", user: testAccountAddress, exp: testAccountAddress},
		{name: "master casing", subAccount: testSubAccountAddress, user: "0X" + strings.ToUpper(testAccountAddress[2:]), exp: testAccountAddress},
		{name: "configured owned", subAccount: testSubAccountAddress, exp: testSubAccountAddress, lookups: 1},
		{name: "configured owned casing", subAccount: testSubAccountAddress, user: "0X" + strings.ToUpper(testSubAccountAddress[2:]), exp: testSubAccountAddress, lookups: 1},
		{name: "unconfigured owned", user: testSubAccountAddress, exp: testSubAccountAddress, lookups: 1},
		{name: "another owned", subAccount: testTraderAddress, user: testSubAccountAddress, exp: testSubAccountAddress, lookups: 1},
		{name: "malformed", subAccount: testSubAccountAddress, user: strings.ToUpper(testAccountAddress[2:]), err: errInvalidAddress},
		{name: "unrelated user", user: testTraderAddress, role: `{"role":"user"}`, lookups: 1, err: errOwnedSubAccountRequired},
		{name: "unrelated despite configuration", subAccount: testSubAccountAddress, user: testTraderAddress, role: `{"role":"user"}`, lookups: 1, err: errOwnedSubAccountRequired},
		{name: "missing role", user: testTraderAddress, lookups: 1, err: errOwnedSubAccountRequired},
		{name: "another master", user: testTraderAddress, role: `{"role":"subAccount","data":{"master":"` + testWithdrawalAddress + `"}}`, lookups: 1, err: errOwnedSubAccountRequired},
		{name: "malformed master", user: testTraderAddress, role: `{"role":"subAccount","data":{"master":"invalid"}}`, lookups: 1, err: errOwnedSubAccountRequired},
		{name: "explicit vault", user: testVaultAddress, lookups: 1, err: errOwnedSubAccountRequired},
		{name: "configured vault", subAccount: testVaultAddress, lookups: 1, err: errOwnedSubAccountRequired},
		{name: "role failure", user: testTraderAddress, role: roleServerUnavailable, lookups: 1, err: request.ErrBadStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, lookups := newRoleServerExchange(t, map[string]string{
				testSubAccountAddress: `{"role":"subAccount","data":{"master":"0X` + strings.ToUpper(testAccountAddress[2:]) + `"}}`,
				testTraderAddress:     tc.role,
				testVaultAddress:      `{"role":"vault"}`,
			}, map[string]string{testVaultAddress: testAccountAddress}, nil)
			user, err := ex.abstractionUser(t.Context(), signingCredentials(), tc.subAccount, tc.user)
			require.ErrorIs(t, err, tc.err, "abstractionUser must return the expected error")
			assert.Equal(t, tc.exp, user, "abstractionUser should resolve the target")
			assert.Equal(t, tc.lookups, lookups.Load(), "abstractionUser should validate every non-master target")
		})
	}
}

func TestGetBridgeChain(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	assert.Equal(t, "Arbitrum", ex.getBridgeChain(), "getBridgeChain should return Arbitrum without a configuration")
	ex.SetDefaults()
	cfg, err := ex.GetStandardConfig()
	require.NoError(t, err, "GetStandardConfig must not error")
	cfg.UseSandbox = true
	ex.Config = cfg
	assert.Equal(t, "Arbitrum Sepolia", ex.getBridgeChain(), "getBridgeChain should return Arbitrum Sepolia in sandbox mode")
}

func TestFormatTransferAmount(t *testing.T) {
	t.Parallel()
	// Computed at run time, as constants would compute exactly, so the results carry their binary residue
	tenth, fifth, sevenTenths := 0.1, 0.2, 0.7
	for _, tc := range []struct {
		name   string
		amount float64
		exp    string
		err    error
		reason string
	}{
		{name: "amount", amount: 1.23, exp: "1.23"},
		{name: "whole amount", amount: 100, exp: "100"},
		{name: "amount with eight decimals", amount: 1.12345678, exp: "1.12345678"},
		{name: "smallest amount", amount: 0.00000001, exp: "0.00000001"},
		// Eight places of this amount would end in its binary residue, 0.00000001 short of the amount written
		{name: "amount with its binary residue in eight places", amount: 100000000.1, exp: "100000000.1"},
		{name: "amount with nine decimals", amount: 0.000000001, err: limits.ErrAmountExceedsStep, reason: "amount is not divisible by its step: 1e-09 has more than 8 decimal places"},
		{name: "amount with thirteen decimals", amount: 1e-13, err: limits.ErrAmountExceedsStep, reason: "amount is not divisible by its step: 1e-13 has more than 8 decimal places"},
		{name: "sum with more than eight decimals", amount: tenth + fifth, err: limits.ErrAmountExceedsStep, reason: "amount is not divisible by its step: 0.30000000000000004 has more than 8 decimal places"},
		{name: "product with more than eight decimals", amount: sevenTenths * sevenTenths, err: limits.ErrAmountExceedsStep, reason: "amount is not divisible by its step: 0.48999999999999994 has more than 8 decimal places"},
		{name: "amount a float below its eighth decimal", amount: math.Nextafter(0.00000001, 0), err: limits.ErrAmountExceedsStep, reason: "amount is not divisible by its step: 9.999999999999999e-09 has more than 8 decimal places"},
		{name: "amount a float below one", amount: math.Nextafter(1, 0), err: limits.ErrAmountExceedsStep, reason: "amount is not divisible by its step: 0.9999999999999999 has more than 8 decimal places"},
		{name: "amount a float above an eight-place amount", amount: math.Nextafter(0.00000005, 1), err: limits.ErrAmountExceedsStep, reason: "amount is not divisible by its step: 5.0000000000000004e-08 has more than 8 decimal places"},
		{name: "no amount", err: errTransferAmountInvalid, reason: "0 is not positive and finite"},
		{name: "negative amount", amount: -1, err: errTransferAmountInvalid, reason: "-1 is not positive and finite"},
		{name: "negative amount with nine decimals", amount: -0.123456789, err: errTransferAmountInvalid, reason: "-0.123456789 is not positive and finite"},
		{name: "amount that is not a number", amount: math.NaN(), err: errTransferAmountInvalid, reason: "NaN is not positive and finite"},
		{name: "infinite amount", amount: math.Inf(1), err: errTransferAmountInvalid, reason: "+Inf is not positive and finite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			amount, err := formatTransferAmount(tc.amount)
			require.ErrorIsf(t, err, tc.err, "formatTransferAmount must return the expected error for %v", tc.amount)
			assert.Equalf(t, tc.exp, amount, "formatTransferAmount should format %v as its shortest text", tc.amount)
			if tc.err != nil {
				assert.ErrorIsf(t, err, errTransferAmountInvalid, "formatTransferAmount should report %v as an invalid transfer amount", tc.amount)
				assert.EqualErrorf(t, err, "invalid transfer amount: "+tc.reason, "formatTransferAmount should say why it refuses %v", tc.amount)
			}
		})
	}
}

//nolint:tparallel // The cases share ex and its role server in order
func TestValidateUserSignedSubAccount(t *testing.T) {
	t.Parallel()
	roles := map[string]string{
		testSubAccountAddress: `{"role":"subAccount","data":{"master":"` + testAccountAddress + `"}}`,
		testVaultAddress:      `{"role":"vault"}`,
		testTraderAddress:     `{"role":"subAccount","data":{"master":"` + testOtherAddress + `"}}`,
	}
	ex, _ := newRoleServerExchange(t, roles, nil, nil)
	credentials := signingCredentials()
	assert.NoError(t, ex.validateUserSignedSubAccount(t.Context(), credentials, ""), "validateUserSignedSubAccount should accept no subaccount")
	assert.NoError(t, ex.validateUserSignedSubAccount(t.Context(), credentials, testSubAccountAddress), "validateUserSignedSubAccount should accept an owned subaccount")
	// The cases share ex and its role server in order, so each also checks that a rejection keeps nothing from the last
	for _, tc := range []struct{ name, subAccount string }{
		{name: "a vault", subAccount: testVaultAddress},
		{name: "another account's subaccount", subAccount: testTraderAddress},
		{name: "a missing account", subAccount: testOtherAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subAccount := tc.subAccount
			assert.ErrorIsf(t, ex.validateUserSignedSubAccount(t.Context(), credentials, subAccount), errOwnedSubAccountRequired, "validateUserSignedSubAccount should reject %s", subAccount)
		})
	}
	assert.ErrorIs(t, newUnavailableServerExchange(t).validateUserSignedSubAccount(t.Context(), credentials, testSubAccountAddress), request.ErrBadStatus, "validateUserSignedSubAccount should return a role failure")
}

func TestResolveTransferToken(t *testing.T) {
	t.Parallel()
	_, _, err := e.resolveTransferToken(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, errTransferTokenInvalid, "resolveTransferToken must reject an empty token")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "resolveTransferToken must report the empty token")

	token, identifier, err := e.resolveTransferToken(t.Context(), currency.HYPE)
	require.NoError(t, err, "resolveTransferToken must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SpotTokenMetadata{Name: currency.HYPE, SizeDecimals: 2, WeiDecimals: 8, Index: 150, TokenID: "0x0d01dc56dcaaca66ad901c959b4011ec", FullName: "Hyperliquid"}
		assert.Equal(t, exp, token, "resolveTransferToken should return the token's metadata")
		assert.Equal(t, "HYPE:0x0d01dc56dcaaca66ad901c959b4011ec", identifier, "resolveTransferToken should return the token's NAME:TOKEN_ID identifier")
	} else {
		assert.True(t, strings.HasPrefix(identifier, "HYPE:0x"), "resolveTransferToken should return the token's NAME:TOKEN_ID identifier")
	}
	_, _, err = e.resolveTransferToken(t.Context(), currency.NewCode("NOTATOKEN"))
	assert.ErrorIs(t, err, errTransferTokenInvalid, "resolveTransferToken should reject an unknown token")
	ambiguous := newInfoServerExchange(t, map[string]string{"spotMeta": `{"tokens":[{"name":"HYPE","index":150},{"name":"HYPE","index":151}]}`}, nil)
	_, _, err = ambiguous.resolveTransferToken(t.Context(), currency.HYPE)
	assert.ErrorIs(t, err, errTransferTokenInvalid, "resolveTransferToken should reject a name shared by two tokens")
	_, _, err = newUnavailableServerExchange(t).resolveTransferToken(t.Context(), currency.HYPE)
	assert.Error(t, err, "resolveTransferToken should return a metadata failure")
}

//nolint:tparallel // The cases share e in turn, before the later resolveTransferDEX calls
func TestResolveTransferDEX(t *testing.T) {
	t.Parallel()
	// The cases share e in turn, and parallel cases would start only after the resolveTransferDEX calls below
	for dex, exp := range map[string]string{"": "", " ": "", "SPOT": "spot", "xyz": "xyz"} {
		t.Run(subtestName(dex), func(t *testing.T) {
			resolved, err := e.resolveTransferDEX(t.Context(), dex)
			require.NoErrorf(t, err, "resolveTransferDEX must not error for %q", dex)
			assert.Equalf(t, exp, resolved, "resolveTransferDEX should resolve %q", dex)
		})
	}
	_, err := e.resolveTransferDEX(t.Context(), "notadex")
	assert.ErrorIs(t, err, errTransferDEXInvalid, "resolveTransferDEX should reject an unregistered DEX")
	_, err = newUnavailableServerExchange(t).resolveTransferDEX(t.Context(), "xyz")
	assert.Error(t, err, "resolveTransferDEX should return a registry failure")
}

func TestValidateSendAssetRoute(t *testing.T) {
	t.Parallel()
	// The cases share e in order, and parallel cases would start only after the validateSendAssetRoute calls below
	for _, tc := range []struct {
		name, source, destination string
		token                     currency.Code
		exp                       [3]string
	}{
		{name: "USDC to spot", destination: "spot", token: currency.USDC, exp: [3]string{"", "spot", "USDC"}},
		{name: "HYPE within spot", source: "spot", destination: "spot", token: currency.HYPE, exp: [3]string{"spot", "spot", "HYPE:0x0d01dc56dcaaca66ad901c959b4011ec"}},
		{name: "USDC from xyz", source: "xyz", destination: "", token: currency.USDC, exp: [3]string{"xyz", "", "USDC"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sourceDEX, destinationDEX, token, tokenMetadata, err := e.validateSendAssetRoute(t.Context(), tc.source, tc.destination, tc.token)
			require.NoErrorf(t, err, "validateSendAssetRoute must not error from %q to %q", tc.source, tc.destination)
			require.NotNilf(t, tokenMetadata, "validateSendAssetRoute must return the token's metadata from %q to %q", tc.source, tc.destination)
			assert.Truef(t, tokenMetadata.Name.Equal(tc.token), "validateSendAssetRoute should return %s's metadata", tc.token)
			if mockTests && !e.HTTPRecording {
				assert.Equalf(t, tc.exp, [3]string{sourceDEX, destinationDEX, token}, "validateSendAssetRoute should resolve the route from %q to %q", tc.source, tc.destination)
			}
		})
	}
	// The cases share e in order, and parallel cases would start only after the validateSendAssetRoute calls below
	for _, tc := range []struct {
		name, source, destination string
		token                     currency.Code
		err                       error
	}{
		{name: "an unregistered source DEX", source: "notadex", token: currency.USDC, err: errTransferDEXInvalid},
		{name: "an unregistered destination DEX", destination: "notadex", token: currency.USDC, err: errTransferDEXInvalid},
		{name: "an unknown token", token: currency.NewCode("NOTATOKEN"), err: errTransferTokenInvalid},
		{name: "a token that is not the DEX's collateral", destination: "xyz", token: currency.HYPE, err: errTransferTokenInvalid},
		{name: "a spot token that is not the DEX's collateral", source: "spot", destination: "xyz", token: currency.HYPE, err: errTransferTokenInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sourceDEX, destinationDEX, token, tokenMetadata, err := e.validateSendAssetRoute(t.Context(), tc.source, tc.destination, tc.token)
			assert.ErrorIsf(t, err, tc.err, "validateSendAssetRoute should reject %s from %q to %q", tc.token, tc.source, tc.destination)
			assert.Equalf(t, [3]string{}, [3]string{sourceDEX, destinationDEX, token}, "validateSendAssetRoute should return no route for %s from %q to %q", tc.token, tc.source, tc.destination)
			assert.Nilf(t, tokenMetadata, "validateSendAssetRoute should return no token for %s from %q to %q", tc.token, tc.source, tc.destination)
		})
	}
	ex := newInfoServerExchange(t, map[string]string{"spotMeta": `{"tokens":[{"name":"USDC","index":0}]}`, "meta": `{`}, nil)
	sourceDEX, destinationDEX, token, tokenMetadata, err := ex.validateSendAssetRoute(t.Context(), "", "spot", currency.USDC)
	assert.Error(t, err, "validateSendAssetRoute should return a metadata failure")
	assert.Equal(t, [3]string{}, [3]string{sourceDEX, destinationDEX, token}, "validateSendAssetRoute should return no route after a metadata failure")
	assert.Nil(t, tokenMetadata, "validateSendAssetRoute should return no token after a metadata failure")
	t.Run("a DEX with another collateral", func(t *testing.T) {
		t.Parallel()
		ex := newInfoServerExchange(t, map[string]string{"perpDexs": `[null,{"name":"xyz"}]`, "spotMeta": `{"tokens":[{"name":"USDC","index":0}]}`, "meta:": `{"universe":[],"collateralToken":0}`, "meta:xyz": `{"universe":[],"collateralToken":150}`}, nil)
		_, _, _, _, err := ex.validateSendAssetRoute(t.Context(), "", "xyz", currency.USDC)
		assert.ErrorIs(t, err, errTransferTokenInvalid, "validateSendAssetRoute should check the token against each DEX's own collateral")
	})
}

func TestValidateTransferAmount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		amount float64
		err    error
	}{
		{name: "a positive amount", amount: 1.5},
		{name: "the smallest positive amount", amount: math.SmallestNonzeroFloat64},
		{name: "the largest finite amount", amount: math.MaxFloat64},
		{name: "no amount", err: errTransferAmountInvalid},
		{name: "a negative amount", amount: -1, err: errTransferAmountInvalid},
		{name: "the largest negative amount", amount: -math.SmallestNonzeroFloat64, err: errTransferAmountInvalid},
		{name: "an amount that is not a number", amount: math.NaN(), err: errTransferAmountInvalid},
		{name: "an infinite amount", amount: math.Inf(1), err: errTransferAmountInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateTransferAmount(tc.amount)
			assert.ErrorIsf(t, err, tc.err, "validateTransferAmount should return the expected error for %v", tc.amount)
			if tc.err != nil {
				assert.EqualErrorf(t, err, "invalid transfer amount: "+strconv.FormatFloat(tc.amount, 'g', -1, 64)+" is not positive and finite", "validateTransferAmount should name the refused amount %v and why", tc.amount)
			}
		})
	}
}

func TestFormatTokenTransferAmount(t *testing.T) {
	t.Parallel()
	ubtc := &SpotTokenMetadata{Name: currency.NewCode("UBTC"), WeiDecimals: 10}
	ueth := &SpotTokenMetadata{Name: currency.NewCode("UETH"), WeiDecimals: 9}
	purr := &SpotTokenMetadata{Name: currency.NewCode("PURR"), WeiDecimals: 5}
	udoge := &SpotTokenMetadata{Name: currency.NewCode("UDOGE"), WeiDecimals: 9}
	usdc := &SpotTokenMetadata{Name: currency.USDC, WeiDecimals: 8}
	wide := &SpotTokenMetadata{Name: currency.NewCode("WIDE"), WeiDecimals: 20}
	// Computed at run time, as constants would compute exactly, so the results carry more decimals than the token has
	tenth, fifth, sevenTenths := 0.1, 0.2, 0.7
	for _, tc := range []struct {
		name   string
		token  *SpotTokenMetadata
		amount float64
		exp    string
		err    error
		text   string
	}{
		{name: "UBTC to ten decimals", token: ubtc, amount: 84.9371054562, exp: "84.9371054562"},
		{name: "UBTC whole amount", token: ubtc, amount: 10, exp: "10"},
		{name: "UBTC smallest amount", token: ubtc, amount: 0.0000000001, exp: "0.0000000001"},
		{name: "UETH to nine decimals", token: ueth, amount: 3.933596798, exp: "3.933596798"},
		{name: "PURR to eight decimals", token: purr, amount: 1.12345678, exp: "1.12345678"},
		{name: "eighteen decimals of a token reporting more", token: wide, amount: 1e-18, exp: "0.000000000000000001"},
		// Nine places of this amount would end in its binary residue, one wei short of the amount written
		{name: "UDOGE as written", token: udoge, amount: 10000000.12345679, exp: "10000000.12345679"},
		// Eight places of these amounts would end in their binary residue, 0.00000001 short of the amount written
		{name: "USDC as written", token: usdc, amount: 100000000.1, exp: "100000000.1"},
		{name: "PURR as written", token: purr, amount: 100000000.1, exp: "100000000.1"},
		// Ten places of this amount would end in its binary residue, one wei over the amount written
		{name: "UBTC as written to nine places", token: ubtc, amount: 1000000.000000006, exp: "1000000.000000006"},
		{name: "UBTC sum with more decimals than the token", token: ubtc, amount: tenth + fifth, err: limits.ErrAmountExceedsStep, text: "UBTC transfer amount: amount is not divisible by its step: 0.30000000000000004 has more than 10 decimal places"},
		{name: "USDC sum with more decimals than the token", token: usdc, amount: tenth + fifth, err: limits.ErrAmountExceedsStep, text: "USDC transfer amount: amount is not divisible by its step: 0.30000000000000004 has more than 8 decimal places"},
		{name: "UBTC product with more decimals than the token", token: ubtc, amount: sevenTenths * sevenTenths, err: limits.ErrAmountExceedsStep, text: "UBTC transfer amount: amount is not divisible by its step: 0.48999999999999994 has more than 10 decimal places"},
		{name: "UBTC beyond ten decimals", token: ubtc, amount: 0.00000000001, err: limits.ErrAmountExceedsStep, text: "UBTC transfer amount: amount is not divisible by its step: 1e-11 has more than 10 decimal places"},
		{name: "UBTC a float below its tenth decimal", token: ubtc, amount: math.Nextafter(0.0000000001, 0), err: limits.ErrAmountExceedsStep, text: "UBTC transfer amount: amount is not divisible by its step: 9.999999999999999e-11 has more than 10 decimal places"},
		{name: "UETH beyond nine decimals", token: ueth, amount: 0.0000000001, err: limits.ErrAmountExceedsStep, text: "UETH transfer amount: amount is not divisible by its step: 1e-10 has more than 9 decimal places"},
		{name: "PURR beyond eight decimals", token: purr, amount: 0.000000001, err: limits.ErrAmountExceedsStep, text: "PURR transfer amount: amount is not divisible by its step: 1e-09 has more than 8 decimal places"},
		{name: "beyond eighteen decimals of a token reporting more", token: wide, amount: 1e-19, err: limits.ErrAmountExceedsStep, text: "WIDE transfer amount: amount is not divisible by its step: 1e-19 has more than 18 decimal places"},
		{name: "a float below the eighteenth decimal of a token reporting more", token: wide, amount: math.Nextafter(1e-18, 0), err: limits.ErrAmountExceedsStep, text: "WIDE transfer amount: amount is not divisible by its step: 9.999999999999999e-19 has more than 18 decimal places"},
		{name: "no amount", token: ubtc, err: errTransferAmountInvalid, text: "invalid transfer amount: 0 is not positive and finite"},
		{name: "a negative amount with more decimals than the token", token: ubtc, amount: -0.00000000001, err: errTransferAmountInvalid, text: "invalid transfer amount: -1e-11 is not positive and finite"},
		{name: "an amount that is not a number", token: ubtc, amount: math.NaN(), err: errTransferAmountInvalid, text: "invalid transfer amount: NaN is not positive and finite"},
		{name: "an infinite amount", token: ubtc, amount: math.Inf(1), err: errTransferAmountInvalid, text: "invalid transfer amount: +Inf is not positive and finite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			amount, err := formatTokenTransferAmount(tc.amount, tc.token)
			require.ErrorIsf(t, err, tc.err, "formatTokenTransferAmount must return the expected error for %v %s", tc.amount, tc.token.Name)
			assert.Equalf(t, tc.exp, amount, "formatTokenTransferAmount should format %v %s to the token's decimals, eight at least", tc.amount, tc.token.Name)
			if tc.err != nil {
				assert.EqualErrorf(t, err, tc.text, "formatTokenTransferAmount should say why it refuses %v %s", tc.amount, tc.token.Name)
			}
		})
	}
}

// TestTokenTransferDecimals sends each token transfer of a UBTC balance as a portfolio margin account held it on 26
// October, whose ten decimals, which UBTC's wei decimals allow, Hyperliquid accepts
//
//nolint:tparallel // The cases share ex and amounts in turn
func TestTokenTransferDecimals(t *testing.T) {
	t.Parallel()
	var amounts []string
	ex := newInfoServerExchange(t, map[string]string{
		"spotMeta": `{"universe":[],"tokens":[{"name":"USDC","index":0,"szDecimals":8,"weiDecimals":8,"tokenId":"0x6d1e7cde53ba9467b783cb7c530ce054"},` +
			`{"name":"UBTC","index":197,"szDecimals":5,"weiDecimals":10,"tokenId":"0x8f254b963e8468305d409b33aa137c67"},` +
			// A transfer from HyperCore takes UETH's nine HyperCore decimals, not the eighteen of its HyperEVM contract
			`{"name":"UETH","index":221,"szDecimals":4,"weiDecimals":9,"tokenId":"0xe1edd30daaf5caac3fe63569e24748da","evmContract":{"address":"0xbe6727b535545c67d5caa73dea54865b92cf7907","evm_extra_wei_decimals":9}}]}`,
	}, func(action map[string]any) string {
		amount, _ := action["amount"].(string)
		token, _ := action["token"].(string)
		amounts = append(amounts, token+" "+amount)
		return `{"status":"ok","response":{"type":"default"}}`
	})
	ubtc, ueth := currency.NewCode("UBTC"), currency.NewCode("UETH")
	// Summed at run time, as constants would sum exactly, so the sum carries its binary residue
	tenth, fifth := 0.1, 0.2
	// The cases share ex and amounts in turn, so each also checks that a send keeps nothing from the last
	for name, send := range map[string]func(token currency.Code, amount float64) error{
		"SendAsset": func(token currency.Code, amount float64) error {
			_, err := ex.SendAsset(t.Context(), &SendAssetRequest{Destination: testTraderAddress, SourceDEX: "spot", DestinationDEX: "spot", Token: token, Amount: amount})
			return err
		},
		"AgentSendAsset": func(token currency.Code, amount float64) error {
			_, err := ex.AgentSendAsset(t.Context(), &AgentSendAssetRequest{Destination: testAccountAddress, SourceDEX: "spot", DestinationDEX: "spot", Token: token, Amount: amount})
			return err
		},
		"SendToEVMWithData": func(token currency.Code, amount float64) error {
			_, err := ex.SendToEVMWithData(t.Context(), &SendToEVMWithDataRequest{Token: token, Amount: amount, SourceDEX: "spot", DestinationRecipient: testTraderAddress, AddressEncoding: AddressEncodingHex, DestinationChainID: 1, GasLimit: 1})
			return err
		},
		"SendCoreSpot": func(token currency.Code, amount float64) error {
			_, err := ex.SendCoreSpot(t.Context(), &SendCoreSpotRequest{Destination: testTraderAddress, Token: token, Amount: amount})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				token  currency.Code
				amount float64
				exp    string
				err    string
			}{
				{name: "ten decimals", token: ubtc, amount: 84.9371054562, exp: "UBTC:0x8f254b963e8468305d409b33aa137c67 84.9371054562"},
				// Ten places of this amount would end in its binary residue, one wei over the amount written
				{name: "amount with its binary residue in ten places", token: ubtc, amount: 1000000.000000006, exp: "UBTC:0x8f254b963e8468305d409b33aa137c67 1000000.000000006"},
				{name: "eleven decimals", token: ubtc, amount: 84.93710545621, err: "UBTC transfer amount: amount is not divisible by its step: 84.93710545621 has more than 10 decimal places"},
				{name: "sum with more than ten decimals", token: ubtc, amount: tenth + fifth, err: "UBTC transfer amount: amount is not divisible by its step: 0.30000000000000004 has more than 10 decimal places"},
				{name: "ten decimals of a token holding nine", token: ueth, amount: 0.0000000001, err: "UETH transfer amount: amount is not divisible by its step: 1e-10 has more than 9 decimal places"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					amounts = nil
					err := send(tc.token, tc.amount)
					if tc.err != "" {
						require.ErrorIsf(t, err, limits.ErrAmountExceedsStep, "%s must refuse %v %s", name, tc.amount, tc.token)
						assert.EqualErrorf(t, err, tc.err, "%s should say why it refuses %v %s", name, tc.amount, tc.token)
						assert.Emptyf(t, amounts, "%s should send nothing for %v %s", name, tc.amount, tc.token)
						return
					}
					require.NoErrorf(t, err, "%s must not error for %v %s", name, tc.amount, tc.token)
					assert.Equalf(t, []string{tc.exp}, amounts, "%s should sign %v %s as written", name, tc.amount, tc.token)
				})
			}
		})
	}
}
