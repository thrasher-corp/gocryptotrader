package hyperliquid

import (
	"cmp"
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// Live tests of actions that need an operator's own value skip unless it is set; please supply your own
var (
	// liveTransferDestination is an address you control, which receives the funds of live transfer and withdrawal tests
	liveTransferDestination = ""
	// liveGossipPriorityIP is your node's public IP address, which live gossip priority bids are placed for
	liveGossipPriorityIP = ""
	// liveEVMDataRecipient is a HyperEVM address you control, which live sendToEvmWithData tests send 1 USDC to through
	// the coreReceiveWithData function of USDC's linked contract
	liveEVMDataRecipient = ""
	// liveVaultDepositAddress is a vault you accept leaving 5 USDC in, which live vault transfer tests deposit into;
	// Hyperliquid locks a deposit for the vault's lock-up period from the latest deposit, 4 days for HLP
	liveVaultDepositAddress = ""
)

const (
	// canManipulateRealOrders lets live tests change the account the credentials act for. They place and cancel orders
	// that cannot fill (small limits far from the market, a reduce-only TWAP and a trailing stop that never activates),
	// buy about $11 of BTC at market and sell it back, paying taker fees, ask to cancel the test pair's open orders after
	// finding none, which would also cancel one placed meanwhile, clear any scheduled cancel, set the account's current
	// leverage, margin and abstraction settings again, and move funds between its own balances and positions, outcome
	// tokens and, 1000 quote tokens at a time, a HIP-3 backstop liquidator. Some actions last: 0.01 HYPE staked, 0.01 HYPE
	// unstaked through the 7 day queue, 0.01 HYPE delegated to a validator for at least a day, a 1 hour API wallet for a
	// discarded key, 0.0005 USDC of request weight, and any unclaimed referral rewards claimed. Funds only reach other
	// addresses and vaults, and gossip priority is only bid for, when the operator values above are set. The amend and
	// cancel tests name order IDs 1 and 2, client order IDs 0x00000000000000000000000000000001 and
	// 0x00000000000000000000000000000002 and TWAP order ID 1, assumed unused, expecting Hyperliquid to refuse them, and
	// could amend or cancel an order or TWAP order of the account's with one of those IDs
	canManipulateRealOrders = false
	// testPrivateKey is the Python SDK's public signing test key, which mock mode signs with; testAccountAddress is its
	// account address
	testPrivateKey     = "0x0123456789012345678901234567890123456789012345678901234567890123"
	testAccountAddress = "0x14791697260e4c9a71f18484c9f997b308e59325"
	// testVaultAddress is the HLP vault and testTraderAddress its first child vault; both are public vaults used by the
	// documentation's examples, so live tests can query their account data without credentials
	testVaultAddress  = "0xdfc24b077bc1425ad1dea75bcb6f8158e10df303"
	testTraderAddress = "0x010461c14e146ac35fe42271bdc1134ee31c703a"
	// testVaultLeaderAddress leads the HLP vault, and testFoundationValidatorAddress is the Hyper Foundation 1 validator;
	// live tests query their vault equities, referral, portfolio and staking data, which the mock account lacks on the
	// venue
	testVaultLeaderAddress         = "0x677d831aef5328190852e24f13c46cac05f984e7"
	testFoundationValidatorAddress = "0x5ac99df645f3414876c816caa18b2d234024b487"
	// testAgentAddress is the address of testAgentPrivateKey, an API wallet of testAccountAddress in the mock responses
	testAgentAddress  = "0xed2ff3513c0f08c3ff181b1732745e256c97ce13"
	testClientOrderID = "0x000000000000000000065d27f23d749f"
	testOrderID       = 566563303535
	// Fixed mock time range, which the recorded requests use; live tests use the hours before now. Hyperliquid keeps an
	// interval's latest 5000 candles, so a recording made from 2 May 2027 on needs a later range
	mockStartTime = 1791252000000
	mockEndTime   = 1791273600000
	// mockUserSignedNonce is the nonce of the recorded user-signed actions, which sign their nonce inside the action
	mockUserSignedNonce = 4102444800000
)

var (
	e             *Exchange
	perpetualPair = currency.NewBTCUSDC().Format(dashFormat)
	spotPair      = currency.NewPair(currency.HYPE, currency.USDC).Format(dashFormat)
)

// getTime returns the mock time range in mock tests, so that a recording refreshes the entries replay reads, or
// otherwise the six whole hours before now
func getTime() (start, end time.Time) {
	if mockTests {
		return time.UnixMilli(mockStartTime), time.UnixMilli(mockEndTime)
	}
	end = time.Now().Truncate(time.Hour)
	return end.Add(-6 * time.Hour), end
}

// milli converts a Unix millisecond timestamp, as the info endpoint sends them, into a types.Time
func milli(timestamp int64) types.Time {
	return types.Time(time.UnixMilli(timestamp))
}

// newTestServerExchange returns an exchange whose REST requests the handler serves, for responses the mock recording
// cannot express, such as malformed payloads and errors
func newTestServerExchange(t *testing.T, handler http.Handler) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	var requests atomic.Int32
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Capped, so a pager or retry loop that never ends fails rather than running until go test's timeout
		if requests.Add(1) > 100 {
			assert.Fail(t, "The test should not send its server more than 100 requests")
			http.Error(w, "too many requests", http.StatusBadRequest)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")
	return ex
}

// infoUnavailable, returned to newInfoAnswerExchange, fails an info request as an unavailable server does
const infoUnavailable = "unavailable"

// newInfoAnswerExchange returns an exchange whose info requests answer receives decoded, replying with what it returns, or
// refusing them for nothing
func newInfoAnswerExchange[T any](t *testing.T, answer func(*T) string) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body T
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "Decoding the info request should not error") {
			return
		}
		switch response := answer(&body); response {
		case "":
			http.Error(w, "unexpected info request", http.StatusBadRequest)
		case infoUnavailable:
			http.Error(w, response, http.StatusServiceUnavailable)
		default:
			_, err := w.Write([]byte(response))
			assert.NoError(t, err, "Writing the response should not error")
		}
	}))
}

// newResponseServerExchange returns an exchange whose REST requests all receive one fixed response body
func newResponseServerExchange(t *testing.T, body string) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

// newUnavailableServerExchange returns an exchange signing as the mock signing account whose requests all fail
func newUnavailableServerExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	ex.Name = t.Name()
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey})
	return ex
}

// subtestName names a subtest after a case's input, which can be empty
func subtestName(s string) string {
	if s == "" {
		return "empty"
	}
	return s
}

// testCoinRequired checks that send refuses an empty and a blank coin
func testCoinRequired(t *testing.T, send func(ctx context.Context, coin string) error) {
	t.Helper()
	for _, tc := range []struct{ name, coin string }{{"no coin", ""}, {"a blank coin", " "}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, send(t.Context(), tc.coin), errCoinRequired, "The request should require a coin")
		})
	}
}

// testOpenOrder is the open order the mock responses return for testTraderAddress
func testOpenOrder() FrontendOpenOrderResponse {
	return FrontendOpenOrderResponse{
		Coin:             "BTC",
		Side:             "B",
		LimitPrice:       85000,
		Size:             0.001,
		OrderID:          testOrderID,
		Timestamp:        milli(1791275926947),
		OriginalSize:     0.002,
		ClientOrderID:    testClientOrderID,
		TriggerCondition: "N/A",
		Children: []FrontendOpenOrderResponse{{
			Coin:             "BTC",
			Side:             "A",
			LimitPrice:       90000,
			Size:             0.001,
			OrderID:          566563303536,
			Timestamp:        milli(1791275926947),
			OriginalSize:     0.001,
			TriggerCondition: "Price above 90000",
			IsTrigger:        true,
			TriggerPrice:     90000,
			Children:         []FrontendOpenOrderResponse{},
			ReduceOnly:       true,
			OrderType:        "Take Profit Market",
		}},
		OrderType:   "Limit",
		TimeInForce: TimeInForceGTC,
	}
}

// testPositionTPSLOrder is the position TP/SL order the mock responses return for testTraderAddress, which Hyperliquid
// lists without a size, as it closes the whole position
func testPositionTPSLOrder() FrontendOpenOrderResponse {
	return FrontendOpenOrderResponse{
		Coin:             "BTC",
		Side:             "A",
		LimitPrice:       72000,
		OrderID:          566563303544,
		Timestamp:        milli(1791275926947),
		TriggerCondition: "Price below 80000",
		IsTrigger:        true,
		TriggerPrice:     80000,
		Children:         []FrontendOpenOrderResponse{},
		IsPositionTPSL:   true,
		ReduceOnly:       true,
		OrderType:        "Stop Market",
	}
}

// testTakerFill is the mock responses' fill with every optional field set
func testTakerFill() FillResponse {
	return FillResponse{
		Coin:          "HYPE",
		Price:         92.618,
		Size:          0.14,
		Side:          "B",
		Time:          milli(1791263098221),
		StartPosition: -126.54,
		Direction:     "Close Short",
		ClosedPNL:     0.263368,
		Hash:          "0x278d87a9293512d629070445f50a3502060d0101c43831a8cb5632fbe838ecc0",
		OrderID:       566598358854,
		Crossed:       true,
		Fee:           0.018567,
		TradeID:       803925706272831,
		ClientOrderID: "0x59a57a0cd0915cb026713c7c048e511d",
		Liquidation:   &FillLiquidation{LiquidatedUser: "0x0000000000000000000000000000000000000015", MarkPrice: 92.6, Method: "backstop"},
		FeeToken:      currency.USDC,
		BuilderFee:    0.012966,
		TWAPID:        2288797,
	}
}

// testMakerFill is the mock responses' fill without optional fields, which earns a rebate
func testMakerFill() FillResponse {
	return FillResponse{
		Coin:          "BTC",
		Price:         85791.2407407407,
		Size:          0.00054,
		Side:          "A",
		Time:          milli(1791263098100),
		StartPosition: 0.12,
		Direction:     "Close Long",
		ClosedPNL:     -0.012,
		Hash:          "0x0000000000000000000000000000000000000000000000000000000000000000",
		OrderID:       566598358700,
		Fee:           -0.000463,
		TradeID:       803925706272800,
		FeeToken:      currency.USDC,
	}
}

func TestSendHTTPRequest(t *testing.T) {
	t.Parallel()
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method, "SendHTTPRequest should send a POST request")
		assert.Equal(t, "/info", r.URL.Path, "SendHTTPRequest should request the info endpoint")
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "SendHTTPRequest should send a JSON body")
		var body InfoRequest
		if assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "Decoding the info request should not error") {
			assert.Equal(t, InfoRequest{Type: "allMids", DEX: "xyz"}, body, "SendHTTPRequest should send the payload")
		}
		_, err := w.Write([]byte(`{"xyz:XYZ100":"31122.5","xyz:TSLA":"380.815"}`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	var result map[string]types.Number
	require.NoError(t, ex.SendHTTPRequest(t.Context(), infoLightEPL, &InfoRequest{Type: "allMids", DEX: "xyz"}, &result), "SendHTTPRequest must not error")
	assert.Equal(t, map[string]types.Number{"xyz:XYZ100": 31122.5, "xyz:TSLA": 380.815}, result, "SendHTTPRequest should decode the response")

	assert.Error(t, e.SendHTTPRequest(t.Context(), infoStandardEPL, make(chan int), nil), "SendHTTPRequest should error for a payload that cannot be marshalled")

	ex = new(Exchange)
	ex.SetDefaults()
	ex.API.Endpoints = ex.NewEndpoints()
	err := ex.SendHTTPRequest(t.Context(), infoStandardEPL, &InfoRequest{Type: "meta"}, nil)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendHTTPRequest should error without an endpoint")

	for _, tc := range []struct {
		name         string
		status       int
		body         string
		result       any
		exp          any
		err          error
		decodeErr    bool
		unmarshalErr bool
	}{
		{name: "a null object", body: `null`, result: new(*L2BookResponse), exp: new(*L2BookResponse), err: common.ErrNoResponse},
		{name: "an empty object with a 204 status", status: http.StatusNoContent, result: new(*L2BookResponse), exp: new(*L2BookResponse), err: common.ErrNoResponse},
		{name: "an empty object with a 200 status", result: new(*L2BookResponse), exp: new(*L2BookResponse), decodeErr: true},
		{name: "a null list", body: `null`, result: &[]BasicOrderResponse{{Coin: "BTC"}}, exp: new([]BasicOrderResponse)},
		{name: "a typed-nil object", body: `{"coin":"BTC"}`, result: (*L2BookResponse)(nil), exp: (*L2BookResponse)(nil), unmarshalErr: true},
		{name: "a typed-nil list", body: `[]`, result: (*[]BasicOrderResponse)(nil), exp: (*[]BasicOrderResponse)(nil), unmarshalErr: true},
		{name: "no result for a null response", body: `null`},
		{name: "no result for an empty response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(cmp.Or(tc.status, http.StatusOK))
				if tc.body != "" {
					_, err := w.Write([]byte(tc.body))
					assert.NoError(t, err, "Writing the response should not error")
				}
			}))
			err := ex.SendHTTPRequest(t.Context(), infoStandardEPL, &InfoRequest{Type: "meta"}, tc.result)
			switch {
			case tc.decodeErr:
				assert.Error(t, err, "SendHTTPRequest should return the request's decoding error")
			case tc.unmarshalErr:
				want := json.Unmarshal([]byte(tc.body), tc.result)
				require.Error(t, want, "Decoding the response into the result must error")
				assert.Equal(t, want, err, "SendHTTPRequest should return the decoder's error")
			default:
				assert.ErrorIs(t, err, tc.err, "SendHTTPRequest should return the expected error")
			}
			assert.Equal(t, tc.exp, tc.result, "SendHTTPRequest should leave the expected result")
		})
	}
}

func TestSendUserInfoRequest(t *testing.T) {
	t.Parallel()
	exp := InfoRequest{Type: "openOrders", DEX: "xyz", Coin: "BTC", User: testAccountAddress, OrderID: "id", StartTime: 1, EndTime: 2, AggregateByTime: true, Builder: "builder"}
	ex := newInfoAnswerExchange(t, func(body *InfoRequest) string {
		assert.Equal(t, &exp, body, "sendUserInfoRequest should send the payload with its address normalised")
		return `[{"coin":"BTC"}]`
	})

	t.Run("sent with its address normalised", func(t *testing.T) {
		t.Parallel()
		payload := exp
		payload.User = strings.ToUpper(exp.User)
		var result []BasicOrderResponse
		require.NoError(t, ex.sendUserInfoRequest(t.Context(), infoStandardEPL, &payload, &result), "sendUserInfoRequest must not error")
		assert.Equal(t, exp, payload, "sendUserInfoRequest should normalise the payload's address in place")
		assert.Equal(t, []BasicOrderResponse{{Coin: "BTC"}}, result, "sendUserInfoRequest should decode the response")
	})

	for _, tc := range []struct {
		name      string
		ex        *Exchange
		limit     request.EndpointLimit
		user      string
		cancelled bool
		err       error
	}{
		{name: "empty address", ex: ex, limit: infoStandardEPL, err: errInvalidAddress},
		{name: "blank address", ex: ex, limit: infoStandardEPL, user: " ", err: errInvalidAddress},
		{name: "invalid address", ex: ex, limit: infoStandardEPL, user: "invalid", err: errInvalidAddress},
		{name: "undefined rate limit", ex: newUnavailableServerExchange(t), limit: request.Unset, user: testAccountAddress, err: common.ErrNilPointer},
		{name: "unavailable server", ex: newUnavailableServerExchange(t), limit: infoStandardEPL, user: testAccountAddress, err: request.ErrBadStatus},
		{name: "cancelled context", ex: newUnavailableServerExchange(t), limit: infoStandardEPL, user: testAccountAddress, cancelled: true, err: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			err := tc.ex.sendUserInfoRequest(ctx, tc.limit, &InfoRequest{Type: "openOrders", User: tc.user, DEX: "xyz"}, new([]BasicOrderResponse))
			assert.ErrorIs(t, err, tc.err, "sendUserInfoRequest should return the expected error")
		})
	}
}

func TestDecodeInfoResponse(t *testing.T) {
	t.Parallel()
	type definedByte byte
	for _, tc := range []struct {
		name         string
		response     string
		result       any
		exp          any
		err          error
		unmarshalErr bool
	}{
		{name: "no result for a null response", response: `null`},
		{name: "no result for an empty response"},
		{name: "a typed-nil object", response: `{"coin":"BTC"}`, result: (*L2BookResponse)(nil), exp: (*L2BookResponse)(nil), unmarshalErr: true},
		{name: "a typed-nil list", response: `[]`, result: (*[]string)(nil), exp: (*[]string)(nil), unmarshalErr: true},
		{name: "a null typed-nil list", response: `null`, result: (*[]string)(nil), exp: (*[]string)(nil), unmarshalErr: true},
		{name: "an empty object", result: new(*L2BookResponse), exp: new(*L2BookResponse), err: common.ErrNoResponse},
		{name: "a null object", response: `null`, result: new(*L2BookResponse), exp: new(*L2BookResponse), err: common.ErrNoResponse},
		{name: "a padded null object", response: " null\n", result: new(*L2BookResponse), exp: new(*L2BookResponse), err: common.ErrNoResponse},
		{name: "a blank object", response: " \n", result: new(*L2BookResponse), exp: new(*L2BookResponse), err: common.ErrNoResponse},
		{name: "a null map", response: `null`, result: new(map[string]types.Number), exp: new(map[string]types.Number), err: common.ErrNoResponse},
		{name: "a null string", response: `null`, result: new(AccountAbstraction), exp: new(AccountAbstraction), err: common.ErrNoResponse},
		{name: "a null raw message", response: `null`, result: new(json.RawMessage), exp: new(json.RawMessage), err: common.ErrNoResponse},
		{name: "a null byte slice", response: `null`, result: &[]byte{1}, exp: &[]byte{1}, err: common.ErrNoResponse},
		{name: "an empty list", result: &[]string{"BTC"}, exp: &[]string{"BTC"}, err: common.ErrNoResponse},
		{name: "a null list", response: `null`, result: &[]string{"BTC"}, exp: new([]string)},
		{name: "a null list of a defined byte type", response: `null`, result: &[]definedByte{1}, exp: new([]definedByte)},
		{name: "a list", response: `["BTC"]`, result: new([]string), exp: &[]string{"BTC"}},
		{name: "an object", response: `{"BTC":"1.5"}`, result: new(map[string]types.Number), exp: &map[string]types.Number{"BTC": 1.5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := decodeInfoResponse(json.RawMessage(tc.response), tc.result)
			if tc.unmarshalErr {
				want := json.Unmarshal([]byte(tc.response), tc.result)
				require.Error(t, want, "Decoding the response into the result must error")
				assert.Equal(t, want, err, "decodeInfoResponse should return the decoder's error")
			} else {
				assert.ErrorIs(t, err, tc.err, "decodeInfoResponse should return the expected error")
			}
			assert.Equal(t, tc.exp, tc.result, "decodeInfoResponse should leave the expected result")
		})
	}
}

func TestSendExchangeRequest(t *testing.T) {
	t.Parallel()
	sign := func() (*SignedActionRequest, error) {
		return &SignedActionRequest{Action: CancelAction{Type: "cancel"}, Nonce: 1}, nil
	}
	for _, tc := range []struct {
		name    string
		body    string
		exp     json.RawMessage
		err     error
		message string
	}{
		{name: "an accepted action", body: `{"status":"ok","response":{"type":"default"}}`, exp: json.RawMessage(`{"type":"default"}`)},
		{name: "a signer rejection", body: `{"status":"err","response":"User or API Wallet does not exist."}`, err: errActionResponse, message: "User or API Wallet does not exist."},
		{name: "a rejection object", body: `{"status":"err","response":{"reason":"rejected"}}`, err: errActionResponse, message: `{"reason":"rejected"}`},
		{name: "a rejection without a response", body: `{"status":"err","response":null}`, err: errActionResponse, message: "exchange action failed: err"},
		{name: "a null response", body: `null`, err: common.ErrNoResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method, "sendExchangeRequest should send a POST request")
				assert.Equal(t, "/exchange", r.URL.Path, "sendExchangeRequest should request the exchange endpoint")
				assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "sendExchangeRequest should send a JSON body")
				_, err := w.Write([]byte(tc.body))
				assert.NoError(t, err, "Writing the response should not error")
			}))
			response, err := ex.sendExchangeRequest(t.Context(), exchangeActionEndpointLimit(1), sign)
			require.ErrorIsf(t, err, tc.err, "sendExchangeRequest must return the expected error for %s", tc.body)
			if tc.message != "" {
				assert.ErrorContainsf(t, err, tc.message, "sendExchangeRequest should report the rejection for %s", tc.body)
			}
			assert.Equalf(t, tc.exp, response, "sendExchangeRequest should return the response payload for %s", tc.body)
		})
	}

	retryAfter := request.DefaultBackoff()(1)
	for _, tc := range []struct {
		name      string
		expiresIn time.Duration
		requests  int
		err       error
	}{
		{name: "a retry of the action signed first", requests: 2},
		{name: "a retry in the millisecond of the expiry", expiresIn: retryAfter, requests: 2},
		{name: "an action that expires before its retry", expiresIn: retryAfter - time.Millisecond, requests: 1, err: errExpiresAfterPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var sent []string
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err, "Reading the request should not error")
					sent = append(sent, string(body))
					if len(sent) == 1 {
						w.WriteHeader(http.StatusTooManyRequests)
						return
					}
					_, err = w.Write([]byte(defaultActionResponse))
					assert.NoError(t, err, "Writing the response should not error")
				}))
				// Off a whole millisecond, as the expiry is sent in milliseconds
				synctest.Sleep(time.Millisecond / 2)
				signed := &SignedActionRequest{Action: EmptyAction{Type: "noop"}}
				if tc.expiresIn != 0 {
					signed.ExpiresAfter = new(uint64(time.Now().Add(tc.expiresIn).UnixMilli()))
				}
				_, err := ex.sendExchangeRequest(t.Context(), exchangeActionEndpointLimit(1), func() (*SignedActionRequest, error) {
					signed.Nonce++
					return signed, nil
				})
				require.ErrorIs(t, err, tc.err, "sendExchangeRequest must retry only an action that has not expired")
				require.Equal(t, uint64(1), signed.Nonce, "sendExchangeRequest must sign the action once")
				exp, err := json.Marshal(signed)
				require.NoError(t, err, "Marshal must not error")
				assert.Equal(t, slices.Repeat([]string{string(exp)}, tc.requests), sent, "sendExchangeRequest should send the same signed action each time")
			})
		})
	}

	_, err := newUnavailableServerExchange(t).sendExchangeRequest(t.Context(), exchangeActionEndpointLimit(1), sign)
	assert.ErrorIs(t, err, request.ErrBadStatus, "sendExchangeRequest should return a request failure")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "sendExchangeRequest should report a request failure as an authentication failure")

	_, err = e.sendExchangeRequest(t.Context(), exchangeActionEndpointLimit(1), func() (*SignedActionRequest, error) {
		return &SignedActionRequest{Action: make(chan int)}, nil
	})
	assert.Error(t, err, "sendExchangeRequest should error for a payload that cannot be marshalled")
	ex := new(Exchange)
	ex.SetDefaults()
	ex.API.Endpoints = ex.NewEndpoints()
	_, err = ex.sendExchangeRequest(t.Context(), exchangeActionEndpointLimit(1), sign)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "sendExchangeRequest should error without an endpoint")
}

func TestActionResponseData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		body           string
		exp            json.RawMessage
		err            error
		signerRejected bool
		message        string
	}{
		{name: "a null response", body: `null`, err: common.ErrNoResponse},
		{name: "an accepted action", body: `{"status":"ok","response":{"type":"cancel","data":{"statuses":["success"]}}}`, exp: json.RawMessage(`{"type":"cancel","data":{"statuses":["success"]}}`)},
		{name: "a rejection message", body: `{"status":"err","response":"Order has invalid size."}`, err: errActionResponse, message: "exchange action failed: Order has invalid size."},
		{name: "a rejection object", body: `{"status":"err","response":{"reason":"rejected"}}`, err: errActionResponse, message: `exchange action failed: {"reason":"rejected"}`},
		{name: "a null rejection", body: `{"status":"err","response":null}`, err: errActionResponse, message: "exchange action failed: err"},
		{name: "an empty rejection", body: `{"status":"err","response":""}`, err: errActionResponse, message: "exchange action failed: err"},
		{name: "a rejection reading null", body: `{"status":"err","response":"null"}`, err: errActionResponse, message: "exchange action failed: err"},
		{name: "a rejection that mentions null", body: `{"status":"err","response":"Order ID is null."}`, err: errActionResponse, message: "exchange action failed: Order ID is null."},
		{name: "a rejection without a response", body: `{"status":"err"}`, err: errActionResponse, message: "exchange action failed: err"},
		{
			name:           "an unknown signer",
			body:           `{"status":"err","response":"L1 error: User or API Wallet 0x0123456789abcdef0123456789abcdef01234567 does not exist."}`,
			err:            errActionResponse,
			signerRejected: true,
			message:        "exchange action failed: exchange rejected the signer: L1 error: User or API Wallet 0x0123456789abcdef0123456789abcdef01234567 does not exist.",
		},
		{
			name:           "an account without deposits",
			body:           `{"status":"err","response":"Must deposit before performing actions. User: 0x0123456789abcdef0123456789abcdef01234567"}`,
			err:            errActionResponse,
			signerRejected: true,
			message:        "exchange action failed: exchange rejected the signer: Must deposit before performing actions. User: 0x0123456789abcdef0123456789abcdef01234567",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var resp *ExchangeActionResponse
			require.NoErrorf(t, json.Unmarshal([]byte(tc.body), &resp), "Unmarshal must not error for %s", tc.body)
			data, err := actionResponseData(resp)
			require.ErrorIsf(t, err, tc.err, "actionResponseData must return the expected error for %s", tc.body)
			if tc.signerRejected {
				assert.ErrorIsf(t, err, errSignerRejected, "actionResponseData should identify the signer rejection %s", tc.body)
			} else {
				assert.NotErrorIsf(t, err, errSignerRejected, "actionResponseData should not treat %s as a signer rejection", tc.body)
			}
			if tc.message != "" {
				assert.EqualErrorf(t, err, tc.message, "actionResponseData should report the rejection of %s", tc.body)
			}
			assert.Equalf(t, tc.exp, data, "actionResponseData should return the accepted action's data for %s", tc.body)
		})
	}
}

func TestSendSignedAction(t *testing.T) {
	t.Parallel()
	action := CancelAction{Type: "cancel", Cancels: []CancelRequest{{Asset: 1, OrderID: 2}}}

	ex := new(Exchange)
	ex.SetDefaults()
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey})
	_, err := ex.SendSignedAction(t.Context(), action, &L1ActionOptionsRequest{BatchLength: maximumActionBatchSize + 1})
	assert.ErrorIs(t, err, errActionBatchTooLarge, "SendSignedAction should reject an oversized batch")
	_, err = ex.SendSignedAction(t.Context(), action, &L1ActionOptionsRequest{BatchLength: 1, ExpiresAfter: time.Now().Add(-time.Second)})
	assert.ErrorIs(t, err, errExpiresAfterPassed, "SendSignedAction should reject a passed expiry before signing")
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress})
	_, err = ex.SendSignedAction(t.Context(), action, &L1ActionOptionsRequest{BatchLength: 1})
	assert.ErrorIs(t, err, errPrivateKeyRequired, "SendSignedAction should require a private key")

	missing, _ := newRoleServerExchange(t, nil, nil, nil)
	sharedtestvalues.SetTestCredentials(missing, &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey})
	_, err = missing.SendSignedAction(t.Context(), action, &L1ActionOptionsRequest{BatchLength: 1})
	assert.ErrorIs(t, err, errConfiguredAccountMissing, "SendSignedAction should validate the account before signing")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendSignedAction should report failed authority as an authentication failure")
	assert.Zero(t, missing.lastNonce.Load(), "SendSignedAction should not consume a nonce when authority fails")

	var captured SignedActionRequest
	var sent []byte
	roles := map[string]string{
		testAccountAddress:    `{"role":"user"}`,
		testSubAccountAddress: `{"role":"subAccount","data":{"master":"` + testAccountAddress + `"}}`,
	}
	accepted, _ := newRoleServerExchange(t, roles, nil, func(w http.ResponseWriter, r *http.Request) {
		captured = SignedActionRequest{}
		var err error
		sent, err = io.ReadAll(r.Body)
		if !assert.NoError(t, err, "Reading the signed action should not error") || !assert.NoError(t, json.Unmarshal(sent, &captured), "Decoding the signed action should not error") {
			return
		}
		_, err = w.Write([]byte(`{"status":"ok","response":{"type":"cancel","data":{"statuses":["success"]}}}`))
		assert.NoError(t, err, "Writing the action response should not error")
	})
	sharedtestvalues.SetTestCredentials(accepted, &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey, SubAccount: testSubAccountAddress})
	expiresAfter := time.Now().Add(time.Minute)
	response, err := accepted.SendSignedAction(t.Context(), action, &L1ActionOptionsRequest{BatchLength: 1, ActForVault: true, ExpiresAfter: expiresAfter})
	require.NoError(t, err, "SendSignedAction must not error for an accepted action")
	assert.JSONEq(t, `{"type":"cancel","data":{"statuses":["success"]}}`, string(response), "SendSignedAction should return the response payload")
	assert.Equal(t, testSubAccountAddress, captured.VaultAddress, "SendSignedAction should act for the configured subaccount")
	assert.Equal(t, accepted.lastNonce.Load(), captured.Nonce, "SendSignedAction should send the nonce it consumed")
	require.NotNil(t, captured.ExpiresAfter, "SendSignedAction must send the expiry")
	assert.Equal(t, uint64(expiresAfter.UnixMilli()), *captured.ExpiresAfter, "SendSignedAction should send the expiry in Unix milliseconds")
	exp, err := signL1Action(testPrivateKey, action, testSubAccountAddress, captured.Nonce, captured.ExpiresAfter, true)
	require.NoError(t, err, "signL1Action must not error")
	assert.Equal(t, exp, captured.Signature, "SendSignedAction should sign the vault and expiry it sends")
	assert.JSONEq(t, `{"action":{"type":"cancel","cancels":[{"a":1,"o":2}]},"nonce":`+strconv.FormatUint(captured.Nonce, 10)+`,"signature":{"r":"`+exp.R+`","s":"`+exp.S+`","v":`+strconv.FormatUint(uint64(exp.V), 10)+`},"vaultAddress":"`+testSubAccountAddress+`","expiresAfter":`+strconv.FormatInt(expiresAfter.UnixMilli(), 10)+`}`, string(sent), "SendSignedAction should send each field under Hyperliquid's name")

	var boundNonce uint64
	_, err = accepted.SendSignedAction(t.Context(), action, &L1ActionOptionsRequest{BatchLength: 1, SetNonce: func(nonce uint64) { boundNonce = nonce }})
	require.NoError(t, err, "SendSignedAction must not error without the vault")
	assert.Empty(t, captured.VaultAddress, "SendSignedAction should not act for the vault unless the action accepts one")
	assert.Nil(t, captured.ExpiresAfter, "SendSignedAction should not send an unset expiry")
	assert.Equal(t, captured.Nonce, boundNonce, "SendSignedAction should pass the action its nonce before signing")
	exp, err = signL1Action(testPrivateKey, action, "", captured.Nonce, nil, true)
	require.NoError(t, err, "signL1Action must not error")
	assert.Equal(t, exp, captured.Signature, "SendSignedAction should sign without a vault")

	t.Run("a batch weighed by its length", func(t *testing.T) {
		t.Parallel()
		ex := newTradingServerExchange(t, nil, func(map[string]any) string { return defaultActionResponse })
		_, err := ex.SendSignedAction(t.Context(), action, &L1ActionOptionsRequest{BatchLength: 1})
		require.NoError(t, err, "SendSignedAction must not error for the action that validates the account")
		// With the account validated, only the action is sent. A batch of 80 weighs three, and taking any other limit fails
		limits := maps.Clone(rateLimits)
		maps.DeleteFunc(limits, func(_ any, limit *request.RateLimiterWithWeight) bool { return limit.Weight() != 3 })
		request.WithLimiter(limits)(ex.Requester)
		_, err = ex.SendSignedAction(t.Context(), CancelAction{Type: "cancel", Cancels: slices.Repeat(action.Cancels, 80)}, &L1ActionOptionsRequest{BatchLength: 80})
		assert.NoError(t, err, "SendSignedAction should weigh an action by its batch length")
	})

	for _, tc := range []struct {
		name      string
		expiresIn time.Duration
		err       error
	}{
		{name: "signed after the wait for the rate limit", expiresIn: time.Minute + time.Millisecond},
		{name: "expired once the wait for the rate limit ends", expiresIn: time.Minute, err: errExpiresAfterPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var queued SignedActionRequest
				ex := newActionServerExchange(t, signingCredentials(), &queued, defaultActionResponse)
				delayFirstAction(t, ex)
				start := time.Now()
				_, err := ex.SendSignedAction(t.Context(), action, &L1ActionOptionsRequest{ExpiresAfter: start.Add(tc.expiresIn)})
				require.ErrorIs(t, err, tc.err, "SendSignedAction must reject only an action that expires before it is sent")
				if tc.err != nil {
					assert.Nil(t, queued.Action, "SendSignedAction should not send an expired action")
					return
				}
				assert.Equal(t, uint64(start.Add(time.Minute).UnixMilli()), queued.Nonce, "SendSignedAction should take its nonce when it sends the action")
			})
		})
	}

	lastNonce := accepted.lastNonce.Load()
	_, err = accepted.SendSignedAction(t.Context(), action, &L1ActionOptionsRequest{BatchLength: 1, Nonce: 1700000000000, SetNonce: func(nonce uint64) { boundNonce = nonce }})
	require.NoError(t, err, "SendSignedAction must not error with an explicit nonce")
	assert.Equal(t, uint64(1700000000000), captured.Nonce, "SendSignedAction should sign with the explicit nonce")
	assert.Equal(t, captured.Nonce, boundNonce, "SendSignedAction should pass the action an explicit nonce too")
	assert.Equal(t, lastNonce, accepted.lastNonce.Load(), "SendSignedAction should not consume a nonce when given one")

	accepted.Config.UseSandbox = true
	_, err = accepted.SendSignedAction(t.Context(), action, nil)
	require.NoError(t, err, "SendSignedAction must not error in sandbox mode")
	exp, err = signL1Action(testPrivateKey, action, "", captured.Nonce, nil, false)
	require.NoError(t, err, "signL1Action must not error")
	assert.Equal(t, exp, captured.Signature, "SendSignedAction should sign for testnet in sandbox mode")

	captured = SignedActionRequest{}
	_, err = accepted.SendSignedAction(t.Context(), make(chan int), nil)
	assert.Error(t, err, "SendSignedAction should error for an action that cannot be signed")
	assert.Zero(t, captured.Nonce, "SendSignedAction should not send an action that cannot be signed")

	accepted.websocketPostConnection = nil
	_, err = accepted.SendSignedAction(t.Context(), action, &L1ActionOptionsRequest{BatchLength: 1, Websocket: true})
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "SendSignedAction should post the action over the websocket when asked")
	assert.Zero(t, captured.Nonce, "SendSignedAction should not send a websocket action to the exchange endpoint")

	for _, tc := range []struct {
		name                string
		response            string
		signerRejected      bool
		expAuthorityRetains bool
	}{
		{name: "insufficient margin", response: `{"status":"err","response":"Insufficient margin."}`, expAuthorityRetains: true},
		{name: "an unknown signer", response: `{"status":"err","response":"L1 error: User or API Wallet 0x0123456789abcdef0123456789abcdef01234567 does not exist."}`, signerRejected: true},
		{name: "an account without deposits", response: `{"status":"err","response":"Must deposit before performing actions. User: 0x0123456789abcdef0123456789abcdef01234567"}`, signerRejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var actionRequests atomic.Int32
			rejected, _ := newRoleServerExchange(t, map[string]string{testAccountAddress: `{"role":"user"}`}, nil, func(w http.ResponseWriter, _ *http.Request) {
				actionRequests.Add(1)
				_, err := w.Write([]byte(tc.response))
				assert.NoError(t, err, "Writing the action response should not error")
			})
			sharedtestvalues.SetTestCredentials(rejected, &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey})
			_, err := rejected.SendSignedAction(t.Context(), action, &L1ActionOptionsRequest{BatchLength: 1})
			assert.ErrorIsf(t, err, errActionResponse, "SendSignedAction should report the rejected action %s", tc.response)
			if tc.signerRejected {
				assert.ErrorIsf(t, err, errSignerRejected, "SendSignedAction should identify the signer rejection %s", tc.response)
			} else {
				assert.NotErrorIsf(t, err, errSignerRejected, "SendSignedAction should not treat %s as a signer rejection", tc.response)
			}
			assert.Equalf(t, tc.expAuthorityRetains, authorityCached(t, rejected), "SendSignedAction should revalidate authority only after a signer rejection, not after %s", tc.response)
			assert.Equalf(t, int32(1), actionRequests.Load(), "SendSignedAction should send the action once for %s", tc.response)
		})
	}

	t.Run("a noop through the shared exchange", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		skipLiveWithoutPrivateKey(t, e)
		response, err := e.SendSignedAction(t.Context(), EmptyAction{Type: "noop"}, nil)
		require.NoError(t, err, "SendSignedAction must not error")
		assert.JSONEq(t, `{"type":"default"}`, string(response), "SendSignedAction should return Hyperliquid's response")
	})

	// The exchange endpoint counts what it receives, so the case shows the websocket option bypasses it, and that a signer
	// rejected over the websocket invalidates the cached authority
	t.Run("over the websocket instead of REST", func(t *testing.T) {
		t.Parallel()
		var exchangeRequests atomic.Int32
		ex := newTradingServerExchange(t, nil, func(map[string]any) string {
			exchangeRequests.Add(1)
			return defaultActionResponse
		})
		connection := &websocketConnectionFixture{exchange: ex, reply: replyToPost(`{"type":"action","payload":{"status":"ok","response":{"type":"default"}}}`)}
		ex.websocketPostConnection = connection
		_, err := ex.SendSignedAction(t.Context(), make(chan int), &L1ActionOptionsRequest{Websocket: true})
		assert.ErrorContains(t, err, "encoding action as msgpack", "SendSignedAction should return why it cannot sign an action for the websocket")
		response, err := ex.SendSignedAction(t.Context(), EmptyAction{Type: "noop"}, &L1ActionOptionsRequest{Websocket: true})
		require.NoError(t, err, "SendSignedAction must not error over the websocket")
		assert.JSONEq(t, `{"type":"default"}`, string(response), "SendSignedAction should return the websocket response")
		assertWebsocketActionPost(t, connection.sentRequests(), `{"type":"noop"}`)
		assert.True(t, authorityCached(t, ex), "SendSignedAction should cache the validated authority")

		connection.reply = replyToPost(`{"type":"action","payload":{"status":"err","response":"User or API Wallet ` + testAccountAddress + ` does not exist."}}`)
		_, err = ex.SendSignedAction(t.Context(), EmptyAction{Type: "noop"}, &L1ActionOptionsRequest{Websocket: true})
		assert.ErrorIs(t, err, errSignerRejected, "SendSignedAction should report a signer rejected over the websocket")
		assert.False(t, authorityCached(t, ex), "SendSignedAction should invalidate the cached authority after a signer rejection over the websocket")

		connection.reply = replyToPost(`{"type":"action","payload":{"status":"err","response":"Order has invalid price."}}`)
		_, err = ex.SendSignedAction(t.Context(), EmptyAction{Type: "noop"}, &L1ActionOptionsRequest{Websocket: true})
		assert.ErrorIs(t, err, errActionResponse, "SendSignedAction should return an action rejected over the websocket")
		assert.True(t, authorityCached(t, ex), "SendSignedAction should revalidate the authority and keep it after another rejection")
		assert.Zero(t, exchangeRequests.Load(), "SendSignedAction should not post to the exchange endpoint")
	})
}

func TestGetAllMids(t *testing.T) {
	t.Parallel()
	result, err := e.GetAllMids(t.Context(), "")
	require.NoError(t, err, "GetAllMids must not error")
	if mockTests && !e.HTTPRecording {
		exp := map[string]types.Number{"BTC": 85812.5, "ETH": 2713.25, "HPOS": 0.04515, "PURR/USDC": 0.150495, "@107": 93.141, "@230": 1, "#10": 0.515}
		assert.Equal(t, exp, result, "GetAllMids should decode every mid price")
	} else {
		assert.NotZero(t, result["BTC"], "GetAllMids should include BTC")
	}

	result, err = e.GetAllMids(t.Context(), "xyz")
	require.NoError(t, err, "GetAllMids must not error for a builder DEX")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, map[string]types.Number{"xyz:XYZ100": 31122.5, "xyz:TSLA": 380.815}, result, "GetAllMids should decode the builder DEX's mid prices")
	} else {
		assert.NotEmpty(t, result, "GetAllMids should return the builder DEX's mid prices")
	}

	_, err = newResponseServerExchange(t, `null`).GetAllMids(t.Context(), "")
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetAllMids should reject a null response")
	_, err = newUnavailableServerExchange(t).GetAllMids(t.Context(), "")
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAllMids should return a request failure")
}

//nolint:tparallel // The cases share e in order, so each also checks that a call keeps nothing from the last
func TestGetOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenOrders(t.Context(), "invalid", "")
	require.ErrorIs(t, err, errInvalidAddress, "GetOpenOrders must reject an invalid address")

	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		dex string
		exp []BasicOrderResponse
	}{
		{
			exp: []BasicOrderResponse{
				{Coin: "PURR/USDC", Side: "A", LimitPrice: 0.14922, Size: 131, OrderID: 566598803191, Timestamp: milli(1791279137528), OriginalSize: 1171, ClientOrderID: "0x00000000000000000b831bfccf6ef32d"},
				{Coin: "BTC", Side: "B", LimitPrice: 85700, Size: 0.05, OrderID: 566598803180, Timestamp: milli(1791279137001), OriginalSize: 0.05},
			},
		},
		{
			dex: "xyz",
			exp: []BasicOrderResponse{{Coin: "xyz:XYZ100", Side: "B", LimitPrice: 31100, Size: 0.25, OrderID: 566598803100, Timestamp: milli(1791279130000), OriginalSize: 0.3, ClientOrderID: "0x00000000000000000b831bfccf6ef300"}},
		},
	} {
		t.Run(subtestName(tc.dex), func(t *testing.T) {
			result, err := e.GetOpenOrders(t.Context(), testTraderAddress, tc.dex)
			require.NoErrorf(t, err, "GetOpenOrders must not error for DEX %q", tc.dex)
			if mockTests && !e.HTTPRecording {
				assert.Equalf(t, tc.exp, result, "GetOpenOrders should decode every order field for DEX %q", tc.dex)
			} else if len(result) > 0 {
				assert.NotZerof(t, result[0].OrderID, "GetOpenOrders should return order IDs for DEX %q", tc.dex)
			}
		})
	}
}

func TestGetFrontendOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetFrontendOpenOrders(t.Context(), "invalid", "")
	require.ErrorIs(t, err, errInvalidAddress, "GetFrontendOpenOrders must reject an invalid address")

	result, err := e.GetFrontendOpenOrders(t.Context(), testTraderAddress, "")
	require.NoError(t, err, "GetFrontendOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, []FrontendOpenOrderResponse{testOpenOrder(), testPositionTPSLOrder()}, result, "GetFrontendOpenOrders should decode every order field")
	} else if len(result) > 0 {
		assert.NotZero(t, result[0].OrderID, "GetFrontendOpenOrders should return order IDs")
	}
}

func TestGetUserFills(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserFills(t.Context(), "invalid", false)
	require.ErrorIs(t, err, errInvalidAddress, "GetUserFills must reject an invalid address")

	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name            string
		aggregateByTime bool
		exp             []FillResponse
	}{
		{name: "unaggregated", exp: []FillResponse{testTakerFill(), testMakerFill()}},
		{name: "aggregated by time", aggregateByTime: true, exp: []FillResponse{testTakerFill()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := e.GetUserFills(t.Context(), testTraderAddress, tc.aggregateByTime)
			require.NoErrorf(t, err, "GetUserFills must not error when aggregating by time is %t", tc.aggregateByTime)
			if mockTests && !e.HTTPRecording {
				assert.Equalf(t, tc.exp, result, "GetUserFills should decode every fill field when aggregating by time is %t", tc.aggregateByTime)
			} else {
				assert.NotEmptyf(t, result, "GetUserFills should return the trader's fills when aggregating by time is %t", tc.aggregateByTime)
			}
		})
	}
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).GetUserFills(t.Context(), testTraderAddress, false)
		assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserFills should return the request failure")
	})
}

func TestGetUserFillsByTime(t *testing.T) {
	t.Parallel()
	start, end := getTime()
	for _, tc := range []struct {
		name string
		arg  *UserFillsByTimeRequest
		err  error
	}{
		{name: "nil", err: common.ErrNilPointer},
		{name: "an invalid user", arg: &UserFillsByTimeRequest{User: "invalid", StartTime: start}, err: errInvalidAddress},
		{name: "no start time", arg: &UserFillsByTimeRequest{User: testTraderAddress}, err: common.ErrDateUnset},
		{name: "a start at the Unix epoch", arg: &UserFillsByTimeRequest{User: testTraderAddress, StartTime: time.Unix(0, 0)}, err: common.ErrDateUnset},
		{name: "a start after the end", arg: &UserFillsByTimeRequest{User: testTraderAddress, StartTime: end, EndTime: start}, err: common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetUserFillsByTime(t.Context(), tc.arg)
			require.ErrorIsf(t, err, tc.err, "GetUserFillsByTime must reject %+v", tc.arg)
		})
	}

	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name string
		arg  *UserFillsByTimeRequest
	}{
		{name: "a range aggregated by time", arg: &UserFillsByTimeRequest{User: testTraderAddress, StartTime: start, EndTime: end, AggregateByTime: true}},
		{name: "no end time", arg: &UserFillsByTimeRequest{User: testTraderAddress, StartTime: start}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arg := tc.arg
			result, err := e.GetUserFillsByTime(t.Context(), arg)
			require.NoErrorf(t, err, "GetUserFillsByTime must not error for %+v", arg)
			if mockTests && !e.HTTPRecording {
				assert.Equalf(t, []FillResponse{testMakerFill(), testTakerFill()}, result, "GetUserFillsByTime should decode every fill, oldest first, for %+v", arg)
			} else if len(result) > 1 {
				assert.Falsef(t, result[1].Time.Time().Before(result[0].Time.Time()), "GetUserFillsByTime should return fills oldest first for %+v", arg)
			}
		})
	}
}

func TestGetUserRateLimit(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserRateLimit(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetUserRateLimit must reject an invalid address")

	result, err := e.GetUserRateLimit(t.Context(), testTraderAddress)
	require.NoError(t, err, "GetUserRateLimit must not error")
	if mockTests && !e.HTTPRecording {
		exp := &UserRateLimitResponse{CumulativeVolume: 193560424863.1700134277, NumberOfRequestsUsed: 59044382253, NumberOfRequestsCap: 193560434863, NumberOfRequestsSurplus: 5000}
		assert.Equal(t, exp, result, "GetUserRateLimit should decode every field")
	} else {
		assert.GreaterOrEqual(t, result.NumberOfRequestsCap, uint64(10000), "GetUserRateLimit should include the initial request buffer")
	}

	_, err = newResponseServerExchange(t, `null`).GetUserRateLimit(t.Context(), testTraderAddress)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetUserRateLimit should reject a null response")
	_, err = newUnavailableServerExchange(t).GetUserRateLimit(t.Context(), testTraderAddress)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserRateLimit should return a request failure")
}

func TestGetOrderStatus(t *testing.T) {
	t.Parallel()
	// The requests after the loop, the next loop's among them, call GetOrderStatus too, so the cases run in order before them
	for _, tc := range []struct {
		name string
		arg  *OrderStatusRequest
		err  error
	}{
		{name: "nil", err: common.ErrNilPointer},
		{name: "an invalid user", arg: &OrderStatusRequest{User: "invalid", OrderID: 1}, err: errInvalidAddress},
		{name: "no order ID", arg: &OrderStatusRequest{User: testTraderAddress}, err: order.ErrOrderIDNotSet},
		{name: "both order IDs", arg: &OrderStatusRequest{User: testTraderAddress, OrderID: 1, ClientOrderID: testClientOrderID}, err: errOrderIdentifiersConflict},
		{name: "an invalid client order ID", arg: &OrderStatusRequest{User: testTraderAddress, ClientOrderID: "0x1"}, err: errClientOrderIDInvalid},
		{name: "a client order ID that is not hexadecimal", arg: &OrderStatusRequest{User: testTraderAddress, ClientOrderID: "0x" + strings.Repeat("z", 32)}, err: errClientOrderIDInvalid},
		{name: "a client order ID without its 0x prefix", arg: &OrderStatusRequest{User: testTraderAddress, ClientOrderID: testClientOrderID[2:]}, err: errClientOrderIDInvalid},
		{name: "a client order ID with a leading space", arg: &OrderStatusRequest{User: testTraderAddress, ClientOrderID: " " + testClientOrderID}, err: errClientOrderIDInvalid},
		{name: "a client order ID with a trailing space", arg: &OrderStatusRequest{User: testTraderAddress, ClientOrderID: testClientOrderID + " "}, err: errClientOrderIDInvalid},
		{name: "an order ID and an invalid client order ID", arg: &OrderStatusRequest{User: testTraderAddress, OrderID: 1, ClientOrderID: "0x1"}, err: errOrderIdentifiersConflict},
		{name: "an order ID and a client order ID without its 0x prefix", arg: &OrderStatusRequest{User: testTraderAddress, OrderID: 1, ClientOrderID: testClientOrderID[2:]}, err: errOrderIdentifiersConflict},
		{name: "an order ID and an upper case client order ID", arg: &OrderStatusRequest{User: testTraderAddress, OrderID: 1, ClientOrderID: strings.ToUpper(testClientOrderID)}, err: errOrderIdentifiersConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.GetOrderStatus(t.Context(), tc.arg)
			require.ErrorIsf(t, err, tc.err, "GetOrderStatus must reject %+v", tc.arg)
		})
	}

	// The requests after the loop call GetOrderStatus too, so the cases run in order before them
	for _, arg := range []*OrderStatusRequest{
		{User: testTraderAddress, OrderID: testOrderID},
		{User: testTraderAddress, ClientOrderID: testClientOrderID},
	} {
		t.Run("order "+cmp.Or(arg.ClientOrderID, strconv.FormatUint(arg.OrderID, 10)), func(t *testing.T) {
			if !mockTests || e.HTTPRecording {
				t.Skip("The recorded order exists only in the mock responses")
			}
			result, err := e.GetOrderStatus(t.Context(), arg)
			require.NoErrorf(t, err, "GetOrderStatus must not error for %+v", arg)
			exp := &OrderStatusResponse{Status: "order", Order: &HistoricalOrderResponse{Order: testOpenOrder(), Status: "open", StatusTimestamp: milli(1791275930650)}}
			assert.Equalf(t, exp, result, "GetOrderStatus should decode the order for %+v", arg)
		})
	}
	// Hyperliquid refuses an order ID sent as a string and a client order ID with an upper case 0X prefix
	for _, tc := range []struct {
		name string
		arg  *OrderStatusRequest
		oid  string
	}{
		{name: "an order ID", arg: &OrderStatusRequest{User: testTraderAddress, OrderID: testOrderID}, oid: strconv.FormatUint(testOrderID, 10)},
		{name: "an upper case client order ID", arg: &OrderStatusRequest{User: testTraderAddress, ClientOrderID: strings.ToUpper(testClientOrderID)}, oid: `"` + testClientOrderID + `"`},
	} {
		t.Run(tc.name+" sent", func(t *testing.T) {
			t.Parallel()
			var sent []byte
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var err error
				sent, err = io.ReadAll(r.Body)
				assert.NoError(t, err, "Reading the request should not error")
				_, err = w.Write([]byte(`{"status":"unknownOid"}`))
				assert.NoError(t, err, "Writing the response should not error")
			}))
			_, err := ex.GetOrderStatus(t.Context(), tc.arg)
			require.NoError(t, err, "GetOrderStatus must not error")
			assert.JSONEq(t, `{"type":"orderStatus","user":"`+testTraderAddress+`","oid":`+tc.oid+`}`, string(sent), "GetOrderStatus should send the identifier as Hyperliquid parses it")
		})
	}
	if !mockTests {
		t.Run("an order of the account's", func(t *testing.T) {
			t.Parallel()
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
			// liveOrderID is the order ID of a recent limit order of the account the credentials act for, as orderStatus
			// can report an older open order as unknown; please supply your own for live testing
			liveOrderID := uint64(0)
			if liveOrderID == 0 {
				t.Skip("liveOrderID names no order of the account's to look up")
			}
			user, err := e.getWatchAddress(t.Context())
			require.NoError(t, err, "getWatchAddress must not error")
			result, err := e.GetOrderStatus(t.Context(), &OrderStatusRequest{User: user, OrderID: liveOrderID})
			require.NoError(t, err, "GetOrderStatus must not error for the account's order")
			assert.Equal(t, "order", result.Status, "GetOrderStatus should find the account's order")
			require.NotNil(t, result.Order, "GetOrderStatus must return the account's order")
			assert.Equal(t, liveOrderID, result.Order.Order.OrderID, "GetOrderStatus should return the order asked for")
			assert.NotEmpty(t, result.Order.Order.Coin, "GetOrderStatus should return the order's market")
			assert.NotEmpty(t, result.Order.Order.Side, "GetOrderStatus should return the order's side")
			assert.Positive(t, result.Order.Order.LimitPrice.Float64(), "GetOrderStatus should return the order's limit price")
			assert.Positive(t, result.Order.Order.OriginalSize.Float64(), "GetOrderStatus should return the order's size")
			assert.False(t, result.Order.Order.Timestamp.Time().IsZero(), "GetOrderStatus should return the order's placement time")
			assert.NotEmpty(t, result.Order.Status, "GetOrderStatus should return the order's status")
		})
	}

	result, err := e.GetOrderStatus(t.Context(), &OrderStatusRequest{User: testTraderAddress, OrderID: 1})
	require.NoError(t, err, "GetOrderStatus must not error for an unknown order")
	assert.Equal(t, &OrderStatusResponse{Status: "unknownOid"}, result, "GetOrderStatus should report an unknown order")

	_, err = newResponseServerExchange(t, `null`).GetOrderStatus(t.Context(), &OrderStatusRequest{User: testTraderAddress, OrderID: 1})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetOrderStatus should reject a null response")
	_, err = newUnavailableServerExchange(t).GetOrderStatus(t.Context(), &OrderStatusRequest{User: testTraderAddress, OrderID: 1})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderStatus should return a request failure")
}

//nolint:tparallel // The cases run in order before the requests after them, which call GetL2Book too
func TestGetL2Book(t *testing.T) {
	t.Parallel()
	// The requests after the loop call GetL2Book too, so the cases run in order before them
	for _, tc := range []struct {
		name string
		arg  *L2BookRequest
		err  error
	}{
		{name: "nil", err: common.ErrNilPointer},
		{name: "a blank coin", arg: &L2BookRequest{Coin: " "}, err: errCoinRequired},
		{name: "one significant figure", arg: &L2BookRequest{Coin: "BTC", NumberOfSignificantFigures: 1}, err: errInvalidSignificantFigures},
		{name: "a mantissa with four significant figures", arg: &L2BookRequest{Coin: "BTC", NumberOfSignificantFigures: 4, Mantissa: 2}, err: errInvalidMantissa},
		{name: "mantissa 1", arg: &L2BookRequest{Coin: "BTC", NumberOfSignificantFigures: 5, Mantissa: 1}, err: errInvalidMantissa},
		{name: "mantissa 3", arg: &L2BookRequest{Coin: "BTC", NumberOfSignificantFigures: 5, Mantissa: 3}, err: errInvalidMantissa},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.GetL2Book(t.Context(), tc.arg)
			require.ErrorIsf(t, err, tc.err, "GetL2Book must reject %+v", tc.arg)
		})
	}

	result, err := e.GetL2Book(t.Context(), &L2BookRequest{Coin: "BTC"})
	require.NoError(t, err, "GetL2Book must not error")
	if mockTests && !e.HTTPRecording {
		exp := &L2BookResponse{
			Coin: "BTC",
			Time: milli(1791275808695),
			Levels: [][]L2Level{
				{{Price: 85812, Size: 0.41043, NumberOfOrders: 4}, {Price: 85811, Size: 1.62719, NumberOfOrders: 7}},
				{{Price: 85813, Size: 4.71207, NumberOfOrders: 19}, {Price: 85814, Size: 0.0035, NumberOfOrders: 1}},
			},
		}
		assert.Equal(t, exp, result, "GetL2Book should decode every level")
	} else {
		assert.NotEmpty(t, result.Levels[0], "GetL2Book should return bids")
	}

	result, err = e.GetL2Book(t.Context(), &L2BookRequest{Coin: "BTC", NumberOfSignificantFigures: 5, Mantissa: 2})
	require.NoError(t, err, "GetL2Book must not error for an aggregated book")
	if mockTests && !e.HTTPRecording {
		exp := &L2BookResponse{
			Coin:   "BTC",
			Time:   milli(1791275810375),
			Levels: [][]L2Level{{{Price: 85812, Size: 0.09813, NumberOfOrders: 4}}, {{Price: 85814, Size: 4.7155, NumberOfOrders: 20}}},
			Spread: 1,
		}
		assert.Equal(t, exp, result, "GetL2Book should decode the aggregated book's spread")
	} else {
		assert.NotZero(t, result.Spread, "GetL2Book should return the aggregated book's spread")
	}

	_, err = newResponseServerExchange(t, `{"coin":"BTC","levels":[[]]}`).GetL2Book(t.Context(), &L2BookRequest{Coin: "BTC"})
	assert.ErrorIs(t, err, errInvalidBookLevelCount, "GetL2Book should reject a book without both sides")
	_, err = newResponseServerExchange(t, `null`).GetL2Book(t.Context(), &L2BookRequest{Coin: "BTC"})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetL2Book should reject a null response")
	_, err = newUnavailableServerExchange(t).GetL2Book(t.Context(), &L2BookRequest{Coin: "BTC"})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetL2Book should return a request failure")
}

func TestValidateBookAggregation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		significantFigures uint64
		mantissa           uint64
		err                error
	}{
		{},
		{significantFigures: 2},
		{significantFigures: 3},
		{significantFigures: 4},
		{significantFigures: 5},
		{significantFigures: 5, mantissa: 2},
		{significantFigures: 5, mantissa: 5},
		{significantFigures: 1, err: errInvalidSignificantFigures},
		{significantFigures: 6, err: errInvalidSignificantFigures},
		{significantFigures: 6, mantissa: 5, err: errInvalidSignificantFigures},
		{mantissa: 2, err: errInvalidMantissa},
		{significantFigures: 4, mantissa: 5, err: errInvalidMantissa},
		{significantFigures: 5, mantissa: 1, err: errInvalidMantissa},
		{significantFigures: 5, mantissa: 3, err: errInvalidMantissa},
		{significantFigures: 3, mantissa: 1, err: errInvalidMantissa},
	} {
		t.Run(strconv.FormatUint(tc.significantFigures, 10)+" significant figures and mantissa "+strconv.FormatUint(tc.mantissa, 10), func(t *testing.T) {
			t.Parallel()
			err := validateBookAggregation(tc.significantFigures, tc.mantissa)
			assert.ErrorIsf(t, err, tc.err, "validateBookAggregation should return the expected error for %d significant figures and mantissa %d", tc.significantFigures, tc.mantissa)
		})
	}
}

//nolint:tparallel // The cases share e in order, so each also checks that a call keeps nothing from the last
func TestGetCandleSnapshot(t *testing.T) {
	t.Parallel()
	start, end := getTime()
	// The requests after the loop call GetCandleSnapshot too, so the cases run in order before them
	for _, tc := range []struct {
		name string
		arg  *CandleSnapshotRequest
		err  error
	}{
		{name: "nil", err: common.ErrNilPointer},
		{name: "no coin", arg: &CandleSnapshotRequest{Interval: kline.OneHour, StartTime: start, EndTime: end}, err: errCoinRequired},
		{name: "a blank coin", arg: &CandleSnapshotRequest{Coin: " ", Interval: kline.OneHour, StartTime: start, EndTime: end}, err: errCoinRequired},
		{name: "an unsupported interval", arg: &CandleSnapshotRequest{Coin: "BTC", Interval: kline.TenMin, StartTime: start, EndTime: end}, err: kline.ErrUnsupportedInterval},
		{name: "a start at the Unix epoch", arg: &CandleSnapshotRequest{Coin: "BTC", Interval: kline.OneHour, StartTime: time.Unix(0, 0), EndTime: end}, err: common.ErrDateUnset},
		{name: "a start after the end", arg: &CandleSnapshotRequest{Coin: "BTC", Interval: kline.OneHour, StartTime: end, EndTime: start}, err: common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.GetCandleSnapshot(t.Context(), tc.arg)
			require.ErrorIsf(t, err, tc.err, "GetCandleSnapshot must reject %+v", tc.arg)
		})
	}

	// Only the limit for 61 to 120 candles is defined. A range from 400 hours ago would need another if it were weighed up
	// to now
	var requestBody []byte
	limited := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		requestBody, err = io.ReadAll(r.Body)
		assert.NoError(t, err, "Reading the request body should not error")
		_, err = w.Write([]byte(`[]`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	request.WithLimiter(request.RateLimitDefinitions{candleEndpointLimit(90): rateLimits[candleEndpointLimit(90)]})(limited.Requester)
	recentStart := time.Now().Add(-90 * time.Hour)
	_, err := limited.GetCandleSnapshot(t.Context(), &CandleSnapshotRequest{Coin: "BTC", Interval: kline.OneHour, StartTime: recentStart})
	require.NoError(t, err, "GetCandleSnapshot must weigh a request without an end time by the candles up to now")
	assert.JSONEq(t, `{"type":"candleSnapshot","req":{"coin":"BTC","interval":"1h","startTime":`+strconv.FormatInt(recentStart.UnixMilli(), 10)+`}}`, string(requestBody), "GetCandleSnapshot should omit a zero end time")
	// Hyperliquid returns every candle overlapping the range of a market trading throughout it, as BTC does: the 61
	// overlapping 60 hours from an hour up to now, and the 61 overlapping a range from half past an hour to 59 and a half
	// hours later, which spans 59 whole hours
	_, err = limited.GetCandleSnapshot(t.Context(), &CandleSnapshotRequest{Coin: "BTC", Interval: kline.OneHour, StartTime: time.Now().Truncate(time.Hour).Add(-60 * time.Hour)})
	require.NoError(t, err, "GetCandleSnapshot must weigh the candle opening at the end of a range starting on an interval")
	// The cases share the request body, so they run in order
	for coin, hours := range map[string]int{"BTC": 100, "ETH": 400} {
		t.Run("a "+coin+" range starting "+strconv.Itoa(hours)+" hours ago", func(t *testing.T) {
			hour := time.Now().Truncate(time.Hour).Add(-time.Duration(hours) * time.Hour)
			_, err := limited.GetCandleSnapshot(t.Context(), &CandleSnapshotRequest{Coin: coin, Interval: kline.OneHour, StartTime: hour.Add(30 * time.Minute), EndTime: hour.Add(60 * time.Hour)})
			require.NoError(t, err, "GetCandleSnapshot must weigh the candle holding the start of a range starting within an interval")
			assert.JSONEq(t, `{"type":"candleSnapshot","req":{"coin":"`+coin+`","interval":"1h","startTime":`+strconv.FormatInt(hour.Add(30*time.Minute).UnixMilli(), 10)+`,"endTime":`+strconv.FormatInt(hour.Add(60*time.Hour).UnixMilli(), 10)+`}}`, string(requestBody), "GetCandleSnapshot should send the end time it is given")
		})
	}

	exp := []CandleResponse{
		{OpenTime: milli(1791252000000), CloseTime: milli(1791255599999), Coin: "BTC", Interval: "1h", Open: 85641, Close: 85513, High: 85739, Low: 85433, Volume: 526.02537, NumberOfTrades: 7830},
		{OpenTime: milli(1791255600000), CloseTime: milli(1791259199999), Coin: "BTC", Interval: "1h", Open: 85513, Close: 85690, High: 85702, Low: 85390, Volume: 611.8724, NumberOfTrades: 8104},
	}
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name string
		arg  *CandleSnapshotRequest
	}{
		{name: "a range", arg: &CandleSnapshotRequest{Coin: "BTC", Interval: kline.OneHour, StartTime: start, EndTime: end}},
		{name: "a range without the candle at its end", arg: &CandleSnapshotRequest{Coin: "BTC", Interval: kline.OneHour, StartTime: start, EndTime: end.Add(-time.Millisecond)}},
		// Without an end time Hyperliquid returns the candles up to now
		{name: "no end time", arg: &CandleSnapshotRequest{Coin: "BTC", Interval: kline.OneHour, StartTime: start}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arg := tc.arg
			result, err := e.GetCandleSnapshot(t.Context(), arg)
			require.NoErrorf(t, err, "GetCandleSnapshot must not error for %+v", arg)
			if mockTests && !e.HTTPRecording {
				assert.Equalf(t, exp, result, "GetCandleSnapshot should decode every candle field for %+v", arg)
			} else {
				assert.NotEmptyf(t, result, "GetCandleSnapshot should return candles for %+v", arg)
			}
		})
	}
}

func TestGetMaxBuilderFee(t *testing.T) {
	t.Parallel()
	_, err := e.GetMaxBuilderFee(t.Context(), "invalid", "0x0000000000000000000000000000000000000016")
	require.ErrorIs(t, err, errInvalidAddress, "GetMaxBuilderFee must reject an invalid user address")
	_, err = e.GetMaxBuilderFee(t.Context(), testTraderAddress, "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetMaxBuilderFee must reject an invalid builder address")

	for _, tc := range []struct{ name, user, builder string }{
		{name: "lower-case addresses", user: testTraderAddress, builder: "0x0000000000000000000000000000000000000016"},
		{name: "upper-case addresses", user: strings.ToUpper(testTraderAddress), builder: "0X0000000000000000000000000000000000000016"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetMaxBuilderFee(t.Context(), tc.user, tc.builder)
			require.NoError(t, err, "GetMaxBuilderFee must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, TenthsOfABasisPoint(1000), result, "GetMaxBuilderFee should return the approved fee in tenths of a basis point")
			}
		})
	}
	// The recorded builder's address holds no letters
	t.Run("an upper-case builder with letters", func(t *testing.T) {
		t.Parallel()
		ex := newInfoAnswerExchange(t, func(body *InfoRequest) string {
			assert.Equal(t, &InfoRequest{Type: "maxBuilderFee", User: testTraderAddress, Builder: testVaultAddress}, body, "GetMaxBuilderFee should send both addresses in lower case")
			return `1000`
		})
		result, err := ex.GetMaxBuilderFee(t.Context(), testTraderAddress, strings.ToUpper(testVaultAddress))
		require.NoError(t, err, "GetMaxBuilderFee must not error")
		assert.Equal(t, TenthsOfABasisPoint(1000), result, "GetMaxBuilderFee should return the fee answered")
	})

	_, err = newResponseServerExchange(t, `null`).GetMaxBuilderFee(t.Context(), testTraderAddress, "0x0000000000000000000000000000000000000016")
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetMaxBuilderFee should reject a null response")
	_, err = newUnavailableServerExchange(t).GetMaxBuilderFee(t.Context(), testTraderAddress, "0x0000000000000000000000000000000000000016")
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetMaxBuilderFee should return a request failure")
}

func TestGetHistoricalOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetHistoricalOrders(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetHistoricalOrders must reject an invalid address")

	result, err := e.GetHistoricalOrders(t.Context(), testTraderAddress)
	require.NoError(t, err, "GetHistoricalOrders must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, []HistoricalOrderResponse{{Order: testOpenOrder(), Status: "open", StatusTimestamp: milli(1791275930650)}}, result, "GetHistoricalOrders should decode every order field")
	} else {
		assert.NotEmpty(t, result, "GetHistoricalOrders should return the trader's orders")
	}
}

func TestGetUserTWAPSliceFills(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserTWAPSliceFills(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetUserTWAPSliceFills must reject an invalid address")

	result, err := e.GetUserTWAPSliceFills(t.Context(), testTraderAddress)
	require.NoError(t, err, "GetUserTWAPSliceFills must not error")
	if mockTests && !e.HTTPRecording {
		exp := []TWAPSliceFillResponse{{
			Fill: FillResponse{
				Coin:          "NEAR",
				Price:         5.2062,
				Size:          34.7,
				Side:          "B",
				Time:          milli(1791278901040),
				StartPosition: -269420.5,
				Direction:     "Close Short",
				ClosedPNL:     -27.370319,
				Hash:          "0x0000000000000000000000000000000000000000000000000000000000000000",
				OrderID:       566595262718,
				Crossed:       true,
				Fee:           0.065035,
				TradeID:       86235454845785,
				FeeToken:      currency.USDC,
			},
			TWAPID: 2288797,
		}}
		assert.Equal(t, exp, result, "GetUserTWAPSliceFills should decode the slice fill and its TWAP ID")
	}
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).GetUserTWAPSliceFills(t.Context(), testTraderAddress)
		assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserTWAPSliceFills should return the request failure")
	})
}

func TestGetSubAccounts(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubAccounts(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetSubAccounts must reject an invalid address")

	// No public organisation is known to have subaccounts, so live tests only check that the response decodes
	result, err := e.GetSubAccounts(t.Context(), testAccountAddress)
	require.NoError(t, err, "GetSubAccounts must not error")
	if mockTests && !e.HTTPRecording {
		exp := []SubAccountResponse{{
			Name:           "pr2_12",
			SubAccountUser: "0x0000000000000000000000000000000000000017",
			Master:         testAccountAddress,
			ClearinghouseState: ClearinghouseStateResponse{
				MarginSummary:              MarginSummary{AccountValue: 16754.533684, TotalNotionalPosition: 46230.3741, TotalRawUSD: 62984.907784, TotalMarginUsed: 4623.03741},
				CrossMarginSummary:         MarginSummary{AccountValue: 15554.033684, TotalNotionalPosition: 40227.8741, TotalRawUSD: 55781.907784, TotalMarginUsed: 4022.78741},
				CrossMaintenanceMarginUsed: 577.879676,
				Withdrawable:               12131.496274,
				AssetPositions: []AssetPosition{{
					Type: "oneWay",
					Position: Position{
						Coin:              "ETH",
						SignedSize:        -2.25,
						Leverage:          Leverage{Type: "isolated", Value: 5, RawUSD: 7203},
						EntryPrice:        2667.5,
						PositionValue:     6002.5,
						UnrealisedPNL:     -0.625,
						ReturnOnEquity:    -0.0005206,
						LiquidationPrice:  3165.3090145624,
						MarginUsed:        1200.5,
						MaxLeverage:       25,
						CumulativeFunding: CumulativeFunding{AllTime: -316.183281, SinceOpen: -1.179902, SinceChange: -0.577939},
					},
				}},
				Time: milli(1791278778100),
			},
			SpotState: SpotClearinghouseStateResponse{Balances: []SpotBalance{{Coin: currency.HYPE, Token: new(uint64(150)), Total: 367.68703816, Hold: 120, EntryNotional: 34398.42600243}}},
		}}
		assert.Equal(t, exp, result, "GetSubAccounts should decode every subaccount field")
	}

	result, err = newResponseServerExchange(t, `null`).GetSubAccounts(t.Context(), testAccountAddress)
	require.NoError(t, err, "GetSubAccounts must not error for an account without subaccounts")
	assert.Empty(t, result, "GetSubAccounts should return no subaccounts for a null response")
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).GetSubAccounts(t.Context(), testTraderAddress)
		assert.ErrorIs(t, err, request.ErrBadStatus, "GetSubAccounts should return the request failure")
	})
}

//nolint:tparallel // The cases run in order before the requests after them, which call GetVaultDetails too
func TestGetVaultDetails(t *testing.T) {
	t.Parallel()
	_, err := e.GetVaultDetails(t.Context(), "invalid", "")
	require.ErrorIs(t, err, errInvalidAddress, "GetVaultDetails must reject an invalid vault address")
	_, err = e.GetVaultDetails(t.Context(), testVaultAddress, "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetVaultDetails must reject an invalid user address")

	follower := &VaultFollower{
		User:           "0x0000000000000000000000000000000000000010",
		VaultEquity:    604894.1647215381,
		PNL:            80759.3609095381,
		AllTimePNL:     156784.7214235381,
		DaysFollowing:  655,
		VaultEntryTime: milli(1734650428028),
		LockupUntil:    milli(1770680880422),
	}
	exp := &VaultDetailsResponse{
		Name:         "Hyperliquidity Provider (HLP)",
		VaultAddress: testVaultAddress,
		Leader:       "0x677d831aef5328190852e24f13c46cac05f984e7",
		Description:  "This community-owned vault provides liquidity to Hyperliquid through multiple market making strategies, performs liquidations, and accrues platform fees.",
		Portfolio: []PortfolioPeriodResponse{
			{Period: "day", History: PortfolioHistory{
				AccountValueHistory: []PortfolioValue{{Time: milli(1791189344472), Value: 181448095.7272160053}},
				PNLHistory:          []PortfolioValue{{Time: milli(1791189344472), Value: 10342.6522}},
				Volume:              152843,
			}},
			{Period: "allTime", History: PortfolioHistory{
				AccountValueHistory: []PortfolioValue{{Time: milli(1734650428028), Value: 155362400}},
				PNLHistory:          []PortfolioValue{{Time: milli(1734650428028), Value: 91224556.29}},
				Volume:              60119255511.06,
			}},
		},
		AnnualPercentageRate:  0.036051779465087176,
		FollowerState:         follower,
		LeaderFraction:        0.0019940895074468785,
		LeaderCommission:      0.1,
		Followers:             []VaultFollower{*follower},
		MaxDistributable:      41851855.944809,
		MaxWithdrawable:       742557.680863,
		IsClosed:              true,
		Relationship:          VaultRelationship{Type: "parent", Data: VaultRelationshipData{ChildAddresses: []string{testTraderAddress}}},
		AllowDeposits:         true,
		AlwaysCloseOnWithdraw: true,
	}
	// The requests after the loop call GetVaultDetails too, so the cases run in order before them
	for _, tc := range []struct{ name, vault, user string }{
		{name: "no user", vault: testVaultAddress},
		{name: "a user", vault: testVaultAddress, user: testTraderAddress},
		{name: "an upper-case vault without a user", vault: strings.ToUpper(testVaultAddress)},
		{name: "an upper-case user", vault: testVaultAddress, user: strings.ToUpper(testTraderAddress)},
		{name: "upper-case addresses", vault: strings.ToUpper(testVaultAddress), user: strings.ToUpper(testTraderAddress)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := e.GetVaultDetails(t.Context(), tc.vault, tc.user)
			require.NoError(t, err, "GetVaultDetails must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, exp, result, "GetVaultDetails should decode every field")
			} else {
				assert.Equal(t, testVaultAddress, result.VaultAddress, "GetVaultDetails should return the vault")
			}

			// The recorded reply is the same with a user and without one
			ex := newInfoAnswerExchange(t, func(body *InfoRequest) string {
				assert.Equal(t, &InfoRequest{Type: "vaultDetails", VaultAddress: testVaultAddress, User: strings.ToLower(tc.user)}, body, "GetVaultDetails should send both addresses in lower case")
				return `{"name":"vault"}`
			})
			result, err = ex.GetVaultDetails(t.Context(), tc.vault, tc.user)
			require.NoError(t, err, "GetVaultDetails must not error")
			assert.Equal(t, &VaultDetailsResponse{Name: "vault"}, result, "GetVaultDetails should return the vault answered")
		})
	}

	_, err = newResponseServerExchange(t, `null`).GetVaultDetails(t.Context(), testVaultAddress, "")
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetVaultDetails should reject a null response")
	_, err = newUnavailableServerExchange(t).GetVaultDetails(t.Context(), testVaultAddress, "")
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetVaultDetails should return a request failure")
}

func TestGetUserVaultEquities(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserVaultEquities(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetUserVaultEquities must reject an invalid address")

	result, err := e.GetUserVaultEquities(t.Context(), testVaultLeaderAddress)
	require.NoError(t, err, "GetUserVaultEquities must not error")
	if mockTests && !e.HTTPRecording {
		exp := []UserVaultEquityResponse{{VaultAddress: testVaultAddress, Equity: 604897.465556, LockedUntilTimestamp: milli(1770680880422)}}
		assert.Equal(t, exp, result, "GetUserVaultEquities should decode every field")
	} else {
		assert.NotEmpty(t, result, "GetUserVaultEquities should return the leader's vault equity")
	}
}

//nolint:tparallel // The cases run in order before the requests after them, which call GetUserRole too
func TestGetUserRole(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserRole(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetUserRole must reject an invalid address")

	result, err := e.GetUserRole(t.Context(), testVaultAddress)
	require.NoError(t, err, "GetUserRole must not error")
	assert.Equal(t, &UserRoleResponse{Role: "vault"}, result, "GetUserRole should identify the vault")
	// The test agent and subaccount are only linked to the test account in the mock responses. The requests after the
	// loop call GetUserRole too, so the cases run in order before them
	for _, tc := range []struct {
		name string
		user string
		exp  *UserRoleResponse
	}{
		{name: "the test agent", user: testAgentAddress, exp: &UserRoleResponse{Role: "agent", Data: UserRoleData{User: testAccountAddress}}},
		{name: "the test subaccount", user: testSubAccountAddress, exp: &UserRoleResponse{Role: "subAccount", Data: UserRoleData{Master: testAccountAddress}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := e.GetUserRole(t.Context(), tc.user)
			require.NoErrorf(t, err, "GetUserRole must not error for %s", tc.user)
			if mockTests && !e.HTTPRecording {
				assert.Equalf(t, tc.exp, result, "GetUserRole should decode the linked account of %s", tc.user)
			} else {
				assert.Containsf(t, []string{"missing", "user", "agent", "vault", "subAccount"}, result.Role, "GetUserRole should return a known role for %s", tc.user)
			}
		})
	}

	_, err = newResponseServerExchange(t, `null`).GetUserRole(t.Context(), testVaultAddress)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetUserRole should reject a null response")
	_, err = newUnavailableServerExchange(t).GetUserRole(t.Context(), testVaultAddress)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserRole should return a request failure")
}

func TestGetPortfolio(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolio(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetPortfolio must reject an invalid address")

	result, err := e.GetPortfolio(t.Context(), testVaultLeaderAddress)
	require.NoError(t, err, "GetPortfolio must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioPeriodResponse{
			{Period: "month", History: PortfolioHistory{
				AccountValueHistory: []PortfolioValue{{Time: milli(1734565200011), Value: 50551.370822}},
				PNLHistory:          []PortfolioValue{{Time: milli(1734565200011), Value: 476.765822}},
				Volume:              4396031.2199999997,
			}},
			{Period: "perpDay", History: PortfolioHistory{
				AccountValueHistory: []PortfolioValue{{Time: milli(1791193200017), Value: 52011.58}},
				PNLHistory:          []PortfolioValue{{Time: milli(1791193200017), Value: -12.5}},
				Volume:              1503.25,
			}},
		}
		assert.Equal(t, exp, result, "GetPortfolio should decode every period")
	} else {
		require.NotEmpty(t, result, "GetPortfolio must return the portfolio periods")
		assert.NotEmpty(t, result[0].History.AccountValueHistory, "GetPortfolio should return the first period's account value history")
	}
}

//nolint:tparallel // The cases run in order before the requests after them, which call GetReferral too
func TestGetReferral(t *testing.T) {
	t.Parallel()
	_, err := e.GetReferral(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetReferral must reject an invalid address")

	usdcTotals := ReferralTokenState{CumulativeVolume: 22552.31, UnclaimedRewards: 403.80768, ClaimedRewards: 19055.21949223, BuilderRewards: 18949.2614927}
	referredUSDCTotals := ReferralStateTokenState{CumulativeVolume: 2663707.7000000002, CumulativeRewardedFeesSinceReferred: 3864.243222, CumulativeFeesRewardedToReferrer: 115.73759}
	// The requests after the loop call GetReferral too, so the cases run in order before them
	for _, tc := range []struct {
		name string
		user string
		exp  *ReferralResponse
	}{
		{
			name: "the vault leader",
			user: testVaultLeaderAddress,
			exp: &ReferralResponse{
				ReferralTokenState: usdcTotals,
				ReferredBy:         &ReferredBy{Referrer: "0x0000000000000000000000000000000000000018", Code: "SEABOND"},
				ReferrerState: ReferrerState{
					Stage: "ready",
					Data: ReferrerStateData{
						Code:              "GCTTEST",
						NumberOfReferrals: 1,
						ReferralStates: []ReferralState{{
							ReferralStateTokenState: referredUSDCTotals,
							TimeJoined:              milli(1785734755702),
							User:                    "0x0000000000000000000000000000000000000019",
							TokenToState: []ReferralStateTokenEntry{
								{State: referredUSDCTotals},
								{Token: 360, State: ReferralStateTokenState{CumulativeVolume: 1520.5, CumulativeRewardedFeesSinceReferred: 0.684225, CumulativeFeesRewardedToReferrer: 0.0684225}},
							},
						}},
					},
				},
				RewardHistory: []ReferralReward{{Earned: 0.24564, Volume: 3541.88913, ReferralVolume: 12.5, Time: milli(1686181525632)}},
				TokenToState: []ReferralTokenStateEntry{
					{State: usdcTotals},
					{Token: 360, State: ReferralTokenState{CumulativeVolume: 1500, UnclaimedRewards: 1.25, ClaimedRewards: 3.5, BuilderRewards: 0.75}},
				},
			},
		},
		{
			name: "the trader",
			user: testTraderAddress,
			exp: &ReferralResponse{
				CumulativeVolume: 1.9,
				ReferrerState:    ReferrerState{Stage: "needToTrade", Data: ReferrerStateData{Required: 9998.1}},
				RewardHistory:    []ReferralReward{},
				TokenToState:     []ReferralTokenStateEntry{{State: ReferralTokenState{CumulativeVolume: 1.9}}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := e.GetReferral(t.Context(), tc.user)
			require.NoErrorf(t, err, "GetReferral must not error for %s", tc.user)
			if mockTests && !e.HTTPRecording {
				assert.Equalf(t, tc.exp, result, "GetReferral should decode every field for %s", tc.user)
				return
			}
			assert.NotEmptyf(t, result.ReferrerState.Stage, "GetReferral should return the referrer stage for %s", tc.user)
			if tc.user == testVaultLeaderAddress {
				assert.NotEmpty(t, result.ReferrerState.Data.ReferralStates, "GetReferral should return the accounts the leader referred")
				assert.NotEmpty(t, result.RewardHistory, "GetReferral should return the leader's legacy rewards")
			}
		})
	}

	_, err = newResponseServerExchange(t, `null`).GetReferral(t.Context(), testVaultLeaderAddress)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetReferral should reject a null response")
	_, err = newUnavailableServerExchange(t).GetReferral(t.Context(), testVaultLeaderAddress)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetReferral should return a request failure")
}

func TestGetUserFees(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserFees(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetUserFees must reject an invalid address")

	result, err := e.GetUserFees(t.Context(), testVaultAddress)
	require.NoError(t, err, "GetUserFees must not error")
	if mockTests && !e.HTTPRecording {
		exp := &UserFeesResponse{
			DailyUserVolume: []DailyUserVolume{{Date: CalendarDate(time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)), UserTakerVolume: 15201.6, UserMakerVolume: 9821.33, ExchangeVolume: 6311325373.4300003052}},
			FeeSchedule: FeeSchedule{
				TakerFeeRate:     0.00045,
				MakerFeeRate:     0.00015,
				SpotTakerFeeRate: 0.0007,
				SpotMakerFeeRate: 0.0004,
				Tiers: FeeTiers{
					VIP:         []VIPFeeTier{{NotionalCutoff: 5000000, TakerFeeRate: 0.0004, MakerFeeRate: 0.00012, SpotTakerFeeRate: 0.0006, SpotMakerFeeRate: 0.0003, TrialMinimumAccountValue: 1000}},
					MarketMaker: []MarketMakerFeeTier{{MakerFractionCutoff: 0.005, MakerFeeRate: -0.00001, TrialMinimumAccountValue: 300000}},
				},
				ReferralDiscount:     0.04,
				StakingDiscountTiers: []StakingDiscountTier{{BPSOfMaxSupply: 0.0001, Discount: 0.05}},
			},
			UserTakerFeeRate:       0.000315,
			UserMakerFeeRate:       0.000105,
			UserSpotTakerFeeRate:   0.00049,
			UserSpotMakerFeeRate:   0.00028,
			ActiveReferralDiscount: 0.04,
			Trial:                  json.RawMessage(`null`),
			TokenToFeeTrialEscrow:  []TokenAmount{{Amount: 1.5}},
			LastFinishedTrial:      json.RawMessage(`null`),
			StakingLink:            &StakingLink{Type: "tradingUser", StakingUser: "0x0000000000000000000000000000000000000011"},
			ActiveStakingDiscount:  StakingDiscountTier{BPSOfMaxSupply: 4.7577998927, Discount: 0.3},
		}
		assert.Equal(t, exp, result, "GetUserFees should decode every field")
	} else {
		assert.NotZero(t, result.UserTakerFeeRate, "GetUserFees should return the taker rate")
	}

	_, err = newResponseServerExchange(t, `null`).GetUserFees(t.Context(), testVaultAddress)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetUserFees should reject a null response")
	_, err = newUnavailableServerExchange(t).GetUserFees(t.Context(), testVaultAddress)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserFees should return a request failure")
}

func TestGetDelegations(t *testing.T) {
	t.Parallel()
	_, err := e.GetDelegations(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetDelegations must reject an invalid address")

	result, err := e.GetDelegations(t.Context(), testFoundationValidatorAddress)
	require.NoError(t, err, "GetDelegations must not error")
	if mockTests && !e.HTTPRecording {
		exp := []DelegationResponse{{Validator: "0x000000000000000000000000000000000000001a", Amount: 10740.27855992, LockedUntilTimestamp: milli(1746044474341)}}
		assert.Equal(t, exp, result, "GetDelegations should decode every field")
	} else {
		assert.NotEmpty(t, result, "GetDelegations should return the validator's self-delegation")
	}
}

func TestGetDelegatorSummary(t *testing.T) {
	t.Parallel()
	_, err := e.GetDelegatorSummary(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetDelegatorSummary must reject an invalid address")

	result, err := e.GetDelegatorSummary(t.Context(), testFoundationValidatorAddress)
	require.NoError(t, err, "GetDelegatorSummary must not error")
	if mockTests && !e.HTTPRecording {
		exp := &DelegatorSummaryResponse{Delegated: 10740.27855992, Undelegated: 44.29025178, TotalPendingWithdrawal: 900, NumberOfPendingWithdrawals: 1}
		assert.Equal(t, exp, result, "GetDelegatorSummary should decode every field")
	} else {
		assert.NotZero(t, result.Delegated, "GetDelegatorSummary should return the validator's delegated stake")
	}

	_, err = newResponseServerExchange(t, `null`).GetDelegatorSummary(t.Context(), testFoundationValidatorAddress)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetDelegatorSummary should reject a null response")
	_, err = newUnavailableServerExchange(t).GetDelegatorSummary(t.Context(), testFoundationValidatorAddress)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetDelegatorSummary should return a request failure")
}

func TestGetDelegatorHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetDelegatorHistory(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetDelegatorHistory must reject an invalid address")

	result, err := e.GetDelegatorHistory(t.Context(), testFoundationValidatorAddress)
	require.NoError(t, err, "GetDelegatorHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []DelegatorUpdateResponse{
			{
				Time:  milli(1787860095825),
				Hash:  "0x1dd5a477b2ec41601f4f04431c75e7020573005d4def6032c19e4fca71e01b4a",
				Delta: DelegatorDelta{Withdrawal: &WithdrawalDelta{Amount: 900, Phase: "initiated"}},
			},
			{
				Time:  milli(1787860085543),
				Hash:  "0xbe5a6f43f7e6fb41bfd404431c754f020b3b002992ea1a1362231a96b6ead52c",
				Delta: DelegatorDelta{Delegate: &DelegateDelta{Validator: "0x000000000000000000000000000000000000001a", Amount: 900, IsUndelegate: true}},
			},
			{
				Time:  milli(1745955948735),
				Hash:  "0x2d6cb9002f3ec074bc0404227ee01401a90075a294f67195f3734cc428a99ddb",
				Delta: DelegatorDelta{CDeposit: &CDepositDelta{Amount: 10001}},
			},
		}
		assert.Equal(t, exp, result, "GetDelegatorHistory should decode every staking change")
	} else {
		assert.NotEmpty(t, result, "GetDelegatorHistory should return the validator's staking history")
	}
}

func TestGetDelegatorRewards(t *testing.T) {
	t.Parallel()
	_, err := e.GetDelegatorRewards(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetDelegatorRewards must reject an invalid address")

	result, err := e.GetDelegatorRewards(t.Context(), testFoundationValidatorAddress)
	require.NoError(t, err, "GetDelegatorRewards must not error")
	if mockTests && !e.HTTPRecording {
		exp := []DelegatorRewardResponse{
			{Time: milli(1791244800027), Source: "delegation", TotalAmount: 0.63878098},
			{Time: milli(1791244800027), Source: "commission", TotalAmount: 17.51099385},
		}
		assert.Equal(t, exp, result, "GetDelegatorRewards should decode every field")
	} else {
		assert.NotEmpty(t, result, "GetDelegatorRewards should return the validator's staking rewards")
	}
}

//nolint:tparallel // The cases run in order before the requests after them, which call GetUserAbstraction too
func TestGetUserAbstraction(t *testing.T) {
	t.Parallel()
	_, err := e.GetUserAbstraction(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetUserAbstraction must reject an invalid address")

	result, err := e.GetUserAbstraction(t.Context(), testVaultAddress)
	require.NoError(t, err, "GetUserAbstraction must not error")
	assert.Equal(t, AccountAbstractionDefault, result, "GetUserAbstraction should return the vault's mode")

	// The requests after the loop call GetUserAbstraction too, so the cases run before them
	for name, mode := range map[string]AccountAbstraction{
		"default": AccountAbstractionDefault, "disabled": AccountAbstractionDisabled, "dexAbstraction": AccountAbstractionDEXAbstraction,
		"unifiedAccount": AccountAbstractionUnifiedAccount, "portfolioMargin": AccountAbstractionPortfolioMargin,
	} {
		t.Run(name, func(t *testing.T) {
			result, err := newResponseServerExchange(t, `"`+name+`"`).GetUserAbstraction(t.Context(), testVaultAddress)
			require.NoErrorf(t, err, "GetUserAbstraction must not error for %s", name)
			assert.Equalf(t, mode, result, "GetUserAbstraction should return %s", name)
		})
	}
	t.Run("null response", func(t *testing.T) {
		_, err := newResponseServerExchange(t, `null`).GetUserAbstraction(t.Context(), testVaultAddress)
		assert.ErrorIs(t, err, common.ErrNoResponse, "GetUserAbstraction should reject a null response")
	})
	_, err = newResponseServerExchange(t, `"unknown"`).GetUserAbstraction(t.Context(), testVaultAddress)
	assert.ErrorIs(t, err, errAccountAbstractionInvalid, "GetUserAbstraction should reject an unknown mode")
	_, err = newUnavailableServerExchange(t).GetUserAbstraction(t.Context(), testVaultAddress)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserAbstraction should return a request failure")
}

func TestGetBorrowLendUserState(t *testing.T) {
	t.Parallel()
	_, err := e.GetBorrowLendUserState(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetBorrowLendUserState must reject an invalid address")

	result, err := e.GetBorrowLendUserState(t.Context(), testAccountAddress)
	require.NoError(t, err, "GetBorrowLendUserState must not error")
	if mockTests && !e.HTTPRecording {
		exp := &BorrowLendUserStateResponse{
			TokenToState: []BorrowLendTokenStateEntry{{
				Token: 150,
				State: BorrowLendTokenState{Borrow: BorrowLendBalance{Basis: 12.5, Value: 12.51}, Supply: BorrowLendBalance{Basis: 44.69295862, Value: 44.69692314}},
			}},
			Health:       "healthy",
			HealthFactor: 2.5,
		}
		assert.Equal(t, exp, result, "GetBorrowLendUserState should decode every field")
	} else {
		assert.NotEmpty(t, result.Health, "GetBorrowLendUserState should return the account's health")
	}

	_, err = newResponseServerExchange(t, `null`).GetBorrowLendUserState(t.Context(), testAccountAddress)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetBorrowLendUserState should reject a null response")
	_, err = newUnavailableServerExchange(t).GetBorrowLendUserState(t.Context(), testAccountAddress)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBorrowLendUserState should return a request failure")
}

func TestGetBorrowLendReserveState(t *testing.T) {
	t.Parallel()
	result, err := e.GetBorrowLendReserveState(t.Context(), 0)
	require.NoError(t, err, "GetBorrowLendReserveState must not error for USDC")
	if mockTests && !e.HTTPRecording {
		exp := &BorrowLendReserveStateResponse{
			BorrowYearlyRate: 0.05,
			SupplyYearlyRate: 0.0346721009,
			Balance:          124148247.9570675939,
			Utilisation:      0.7704911304,
			OraclePrice:      1,
			LoanToValue:      0.65,
			TotalSupplied:    540929789.4645597935,
			TotalBorrowed:    416781604.9600116611,
		}
		assert.Equal(t, exp, result, "GetBorrowLendReserveState should decode every field")
	} else {
		assert.Positive(t, result.TotalSupplied.Float64(), "GetBorrowLendReserveState should return USDC's supply")
	}

	var body map[string]any
	captured := newInfoAnswerExchange(t, func(sent *map[string]any) string {
		body = *sent
		return `null`
	})
	_, err = captured.GetBorrowLendReserveState(t.Context(), 0)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetBorrowLendReserveState should reject a null response")
	assert.Equal(t, map[string]any{"type": "borrowLendReserveState", "token": float64(0)}, body, "GetBorrowLendReserveState should send token 0 rather than omit it")
	_, err = newUnavailableServerExchange(t).GetBorrowLendReserveState(t.Context(), 0)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetBorrowLendReserveState should return a request failure")
}

func TestGetAllBorrowLendReserveStates(t *testing.T) {
	t.Parallel()
	result, err := e.GetAllBorrowLendReserveStates(t.Context())
	require.NoError(t, err, "GetAllBorrowLendReserveStates must not error")
	if mockTests && !e.HTTPRecording {
		exp := []BorrowLendReserveStateEntryResponse{
			{Token: 150, State: BorrowLendReserveStateResponse{BorrowYearlyRate: 0.05, Balance: 13338366.2448045798, OraclePrice: 93.248, LoanToValue: 0.65, TotalSupplied: 13338366.2448045798}},
			{Token: 268, State: BorrowLendReserveStateResponse{
				BorrowYearlyRate: 0.05,
				SupplyYearlyRate: 0.0231915985,
				Balance:          1340936.4669496501,
				Utilisation:      0.5153688564,
				OraclePrice:      0.99965,
				TotalSupplied:    2766921.6155478801,
				TotalBorrowed:    1425985.2287287901,
			}},
		}
		assert.Equal(t, exp, result, "GetAllBorrowLendReserveStates should decode every reserve")
	} else {
		assert.NotEmpty(t, result, "GetAllBorrowLendReserveStates should return the reserves")
	}
	t.Run("refused request", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).GetAllBorrowLendReserveStates(t.Context())
		assert.ErrorIs(t, err, request.ErrBadStatus, "GetAllBorrowLendReserveStates should return a refused request's error")
	})
}

func TestGetApprovedBuilders(t *testing.T) {
	t.Parallel()
	_, err := e.GetApprovedBuilders(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetApprovedBuilders must reject an invalid address")

	result, err := e.GetApprovedBuilders(t.Context(), testAccountAddress)
	require.NoError(t, err, "GetApprovedBuilders must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, []string{"0x0000000000000000000000000000000000000016"}, result, "GetApprovedBuilders should return the approved builder")
	}
}

func TestGetExchangeStatus(t *testing.T) {
	t.Parallel()
	result, err := e.GetExchangeStatus(t.Context())
	require.NoError(t, err, "GetExchangeStatus must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, &ExchangeStatusResponse{SpecialStatuses: "synthetic", Time: milli(1791592715097)}, result, "GetExchangeStatus should decode every field")
	} else {
		assert.WithinDuration(t, time.Now(), result.Time.Time(), time.Minute, "GetExchangeStatus should return the server time")
	}

	_, err = newResponseServerExchange(t, `null`).GetExchangeStatus(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetExchangeStatus should reject a null response")
	_, err = newUnavailableServerExchange(t).GetExchangeStatus(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetExchangeStatus should return a request failure")
}

func TestGetRecentTradesForCoin(t *testing.T) {
	t.Parallel()
	testCoinRequired(t, func(ctx context.Context, coin string) error {
		_, err := e.GetRecentTradesForCoin(ctx, coin)
		return err
	})

	result, err := e.GetRecentTradesForCoin(t.Context(), "BTC")
	require.NoError(t, err, "GetRecentTradesForCoin must not error")
	if mockTests && !e.HTTPRecording {
		exp := []RecentTradeResponse{
			{Coin: "BTC", Side: "A", Price: 85812, Size: 0.00347, Time: milli(1791275814004), Hash: "0xe3c768699c49511ce5410445f45e660201be004f374c6fee879013bc5b4d2b07", TradeID: 284092582946010, Users: []string{"0x000000000000000000000000000000000000000a", "0x000000000000000000000000000000000000000b"}},
			{Coin: "BTC", Side: "B", Price: 85813, Size: 0.01757, Time: milli(1791275814806), Hash: "0x0000000000000000000000000000000000000000000000000000000000000000", TradeID: 744489298526402, Users: []string{"0x000000000000000000000000000000000000000c", "0x000000000000000000000000000000000000000d"}},
		}
		assert.Equal(t, exp, result, "GetRecentTradesForCoin should decode every trade field")
	} else {
		assert.NotEmpty(t, result, "GetRecentTradesForCoin should return trades")
	}
}

func TestGetTWAPHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetTWAPHistory(t.Context(), "invalid")
	require.ErrorIs(t, err, errInvalidAddress, "GetTWAPHistory must reject an invalid address")

	// No public account is known to have TWAP history, so live tests only check that the response decodes
	result, err := e.GetTWAPHistory(t.Context(), testTraderAddress)
	require.NoError(t, err, "GetTWAPHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []TWAPHistoryEntryResponse{
			{
				Time: types.Time(time.Unix(1791348375, 0)),
				State: TWAPState{
					Coin:             "xyz:SMSN",
					User:             testTraderAddress,
					Side:             "B",
					Size:             271.24,
					ExecutedSize:     135.62,
					ExecutedNotional: 27358.31,
					Minutes:          120,
					ReduceOnly:       true,
					Randomise:        true,
					Timestamp:        milli(1791348375494),
					Trigger:          &TWAPTrigger{Price: 201.5, Above: true},
					StopPrice:        215,
				},
				Status: TWAPStatus{Status: "activated"},
				TWAPID: 2292056,
			},
			{
				Time: types.Time(time.Unix(1784091798, 0)),
				State: TWAPState{
					Coin:      "xyz:SKHY",
					User:      testTraderAddress,
					Side:      "A",
					Size:      1400,
					Minutes:   1440,
					Timestamp: milli(1784091796275),
				},
				Status: TWAPStatus{Status: "error", Description: "Insufficient margin to place order."},
				TWAPID: 2031821,
			},
		}
		assert.Equal(t, exp, result, "GetTWAPHistory should decode every field")
	}
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).GetTWAPHistory(t.Context(), testTraderAddress)
		assert.ErrorIs(t, err, request.ErrBadStatus, "GetTWAPHistory should return the request failure")
	})
}

func TestGetUserTWAPSliceFillsByTime(t *testing.T) {
	t.Parallel()
	start, end := getTime()
	for _, tc := range []struct {
		name string
		arg  *UserTWAPSliceFillsByTimeRequest
		err  error
	}{
		{name: "nil", err: common.ErrNilPointer},
		{name: "an invalid user", arg: &UserTWAPSliceFillsByTimeRequest{User: "invalid", StartTime: start}, err: errInvalidAddress},
		{name: "no start time", arg: &UserTWAPSliceFillsByTimeRequest{User: testTraderAddress}, err: common.ErrDateUnset},
		{name: "a start at the Unix epoch", arg: &UserTWAPSliceFillsByTimeRequest{User: testTraderAddress, StartTime: time.Unix(0, 0)}, err: common.ErrDateUnset},
		{name: "a start after the end", arg: &UserTWAPSliceFillsByTimeRequest{User: testTraderAddress, StartTime: end, EndTime: start}, err: common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetUserTWAPSliceFillsByTime(t.Context(), tc.arg)
			require.ErrorIsf(t, err, tc.err, "GetUserTWAPSliceFillsByTime must reject %+v", tc.arg)
		})
	}
	t.Run("a refused request", func(t *testing.T) {
		t.Parallel()
		ex := newInfoAnswerExchange(t, func(body *InfoRequest) string {
			assert.Equal(t, &InfoRequest{Type: "userTwapSliceFillsByTime", User: testTraderAddress, StartTime: uint64(start.UnixMilli()), EndTime: uint64(end.UnixMilli())}, body, "GetUserTWAPSliceFillsByTime should ask for the range given")
			return infoUnavailable
		})
		_, err := ex.GetUserTWAPSliceFillsByTime(t.Context(), &UserTWAPSliceFillsByTimeRequest{User: testTraderAddress, StartTime: start, EndTime: end})
		assert.ErrorIs(t, err, request.ErrBadStatus, "GetUserTWAPSliceFillsByTime should return the request failure")
	})

	if mockTests && e.HTTPRecording {
		t.Skip("The recorded TWAP slice fills exist only in the mock responses")
	}
	// No public account is known to have TWAP slice fills, so live tests only check that the response decodes
	exp := []TWAPSliceFillResponse{
		{
			Fill: FillResponse{
				Coin:          "BTC",
				Price:         85536,
				Size:          0.00347,
				Side:          "A",
				Time:          milli(1791263130059),
				StartPosition: 7.57725,
				Direction:     "Close Long",
				ClosedPNL:     7.072207,
				Hash:          "0x0000000000000000000000000000000000000000000000000000000000000000",
				OrderID:       567180581716,
				Crossed:       true,
				Fee:           0.106851,
				TradeID:       744181485982398,
				FeeToken:      currency.USDC,
			},
			TWAPID: 2288752,
		},
		{
			Fill: FillResponse{
				Coin:          "BTC",
				Price:         85536,
				Size:          0.00347,
				Side:          "A",
				Time:          milli(1791263136038),
				StartPosition: 7.57378,
				Direction:     "Close Long",
				ClosedPNL:     7.072207,
				Hash:          "0x0000000000000000000000000000000000000000000000000000000000000000",
				OrderID:       567180647975,
				Crossed:       true,
				Fee:           0.106851,
				TradeID:       347271508998491,
				FeeToken:      currency.USDC,
			},
			TWAPID: 2288753,
		},
	}
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name string
		arg  *UserTWAPSliceFillsByTimeRequest
	}{
		{name: "a range", arg: &UserTWAPSliceFillsByTimeRequest{User: testTraderAddress, StartTime: start, EndTime: end}},
		{name: "no end time", arg: &UserTWAPSliceFillsByTimeRequest{User: testTraderAddress, StartTime: start}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arg := tc.arg
			result, err := e.GetUserTWAPSliceFillsByTime(t.Context(), arg)
			require.NoErrorf(t, err, "GetUserTWAPSliceFillsByTime must not error for %+v", arg)
			if mockTests && !e.HTTPRecording {
				assert.Equalf(t, exp, result, "GetUserTWAPSliceFillsByTime should decode every slice fill, oldest first, for %+v", arg)
			}
		})
	}
}

func TestGetGossipPriorityAuctionStatus(t *testing.T) {
	t.Parallel()
	result, err := e.GetGossipPriorityAuctionStatus(t.Context())
	require.NoError(t, err, "GetGossipPriorityAuctionStatus must not error")
	if mockTests && !e.HTTPRecording {
		exp := &GossipPriorityAuctionStatusResponse{
			PreviousWinners: []string{"192.0.2.10", "198.51.100.20"},
			Auctions: []GasAuctionResponse{
				{StartTime: types.Time(time.Unix(1791279360, 0)), Duration: types.DurationSeconds(3 * time.Minute), StartGas: 14.4468832, EndGas: 1.45386754},
				{StartTime: types.Time(time.Unix(1791279360, 0)), Duration: types.DurationSeconds(3 * time.Minute), StartGas: 1.5771516, CurrentGas: 0.19290462},
			},
		}
		assert.Equal(t, exp, result, "GetGossipPriorityAuctionStatus should decode the winners and every auction field")
	} else {
		assert.NotEmpty(t, result.Auctions, "GetGossipPriorityAuctionStatus should return the slot auctions")
	}

	_, err = newResponseServerExchange(t, `null`).GetGossipPriorityAuctionStatus(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetGossipPriorityAuctionStatus should reject a null response")
	_, err = newUnavailableServerExchange(t).GetGossipPriorityAuctionStatus(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetGossipPriorityAuctionStatus should return a request failure")
}

func TestFormatInterval(t *testing.T) {
	t.Parallel()
	for interval, exp := range map[kline.Interval]string{
		kline.OneMin:     "1m",
		kline.ThreeMin:   "3m",
		kline.FiveMin:    "5m",
		kline.FifteenMin: "15m",
		kline.ThirtyMin:  "30m",
		kline.OneHour:    "1h",
		kline.TwoHour:    "2h",
		kline.FourHour:   "4h",
		kline.EightHour:  "8h",
		kline.TwelveHour: "12h",
		kline.OneDay:     "1d",
		kline.ThreeDay:   "3d",
		kline.OneWeek:    "1w",
		kline.OneMonth:   "1M",
	} {
		t.Run(interval.Short(), func(t *testing.T) {
			t.Parallel()
			formatted, err := formatInterval(interval)
			require.NoErrorf(t, err, "formatInterval must not error for %s", interval)
			assert.Equalf(t, exp, formatted, "formatInterval should format %s", interval)
		})
	}
	_, err := formatInterval(kline.TenMin)
	assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "formatInterval should reject an unsupported interval")
}

func TestParseInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		interval string
		exp      kline.Interval
		err      error
	}{
		{interval: "1m", exp: kline.OneMin},
		{interval: "3m", exp: kline.ThreeMin},
		{interval: "5m", exp: kline.FiveMin},
		{interval: "15m", exp: kline.FifteenMin},
		{interval: "30m", exp: kline.ThirtyMin},
		{interval: "1h", exp: kline.OneHour},
		{interval: "2h", exp: kline.TwoHour},
		{interval: "4h", exp: kline.FourHour},
		{interval: "8h", exp: kline.EightHour},
		{interval: "12h", exp: kline.TwelveHour},
		{interval: "1d", exp: kline.OneDay},
		{interval: "3d", exp: kline.ThreeDay},
		{interval: "1w", exp: kline.OneWeek},
		{interval: "1M", exp: kline.OneMonth},
		{interval: "10m", err: kline.ErrUnsupportedInterval},
		{interval: "bad", err: kline.ErrInvalidInterval},
	} {
		t.Run(subtestName(tc.interval), func(t *testing.T) {
			t.Parallel()
			parsed, err := parseInterval(tc.interval)
			require.ErrorIsf(t, err, tc.err, "parseInterval must return the expected error for %q", tc.interval)
			assert.Equalf(t, tc.exp, parsed, "parseInterval should parse %q", tc.interval)
		})
	}
}

func TestTenthsOfABasisPointRate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fee  TenthsOfABasisPoint
		rate float64
	}{
		{fee: 0, rate: 0},
		{fee: 1, rate: 0.00001},
		{fee: 10, rate: 0.0001},
		{fee: 1000, rate: 0.01},
		{fee: 1250, rate: 0.0125},
	} {
		t.Run(strconv.FormatUint(uint64(tc.fee), 10), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.rate, tc.fee.Rate(), "Rate should convert %d tenths of a basis point to a fraction", tc.fee)
		})
	}
}

func TestTenthsOfABasisPointPercentage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fee        TenthsOfABasisPoint
		percentage float64
	}{
		{fee: 0, percentage: 0},
		{fee: 1, percentage: 0.001},
		{fee: 10, percentage: 0.01},
		{fee: 1000, percentage: 1},
		{fee: 1250, percentage: 1.25},
	} {
		t.Run(strconv.FormatUint(uint64(tc.fee), 10), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.percentage, tc.fee.Percentage(), "Percentage should convert %d tenths of a basis point to a percentage", tc.fee)
		})
	}
}

func TestTenthsOfABasisPointPercentageText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fee  TenthsOfABasisPoint
		text string
	}{
		{fee: 0, text: "0"},
		{fee: 1, text: "0.001"},
		{fee: 10, text: "0.01"},
		{fee: 1000, text: "1"},
		{fee: 1250, text: "1.25"},
	} {
		t.Run(strconv.FormatUint(uint64(tc.fee), 10), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.text, tc.fee.percentageText(), "percentageText should format %d tenths of a basis point exactly", tc.fee)
		})
	}
}

func TestZonelessTimeUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var z ZonelessTime
	require.NoError(t, json.Unmarshal([]byte(`"2025-11-23T17:37:10.033211662"`), &z), "Unmarshal must not error for a zone-less timestamp")
	assert.Equal(t, time.Date(2025, 11, 23, 17, 37, 10, 33211662, time.UTC), z.Time(), "ZonelessTime should decode as UTC")
	require.NoError(t, json.Unmarshal([]byte(`""`), &z), "Unmarshal must not error for an empty timestamp")
	assert.True(t, z.Time().IsZero(), "ZonelessTime should decode an empty timestamp as zero")
	assert.ErrorIs(t, json.Unmarshal([]byte(`1`), &z), errInvalidZonelessTime, "ZonelessTime should reject a number")
	assert.ErrorIs(t, json.Unmarshal([]byte(`"2025-11-23 17:37"`), &z), errInvalidZonelessTime, "ZonelessTime should reject another layout")
}

func TestZonelessTimeMarshalJSON(t *testing.T) {
	t.Parallel()
	exp := `"2025-11-23T17:37:10.033211662"`
	var z ZonelessTime
	require.NoError(t, json.Unmarshal([]byte(exp), &z), "Unmarshal must not error for a zone-less timestamp")
	encoded, err := json.Marshal(z)
	require.NoError(t, err, "Marshal must not error")
	assert.Equal(t, exp, string(encoded), "ZonelessTime should encode as Hyperliquid sends it")
	encoded, err = json.Marshal(ZonelessTime(time.Date(2025, 11, 23, 19, 37, 10, 33211662, time.FixedZone("UTC+2", 2*60*60))))
	require.NoError(t, err, "Marshal must not error for a timestamp outside UTC")
	assert.Equal(t, exp, string(encoded), "ZonelessTime should encode the UTC time")
	encoded, err = json.Marshal(ZonelessTime{})
	require.NoError(t, err, "Marshal must not error for an unset timestamp")
	assert.Equal(t, `""`, string(encoded), "ZonelessTime should encode an unset timestamp as an empty string")
}

func TestZonelessTimeTime(t *testing.T) {
	t.Parallel()
	exp := time.Date(2025, 11, 23, 17, 37, 10, 0, time.UTC)
	assert.Equal(t, exp, ZonelessTime(exp).Time(), "Time should return the timestamp as a time.Time")
}

func TestCalendarDateUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var d CalendarDate
	require.NoError(t, json.Unmarshal([]byte(`"2026-10-06"`), &d), "Unmarshal must not error for a calendar date")
	assert.Equal(t, time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC), d.Time(), "CalendarDate should decode as the start of the UTC day")
	require.NoError(t, json.Unmarshal([]byte(`""`), &d), "Unmarshal must not error for an empty date")
	assert.True(t, d.Time().IsZero(), "CalendarDate should decode an empty date as zero")
	assert.ErrorIs(t, json.Unmarshal([]byte(`20261006`), &d), errInvalidCalendarDate, "CalendarDate should reject a number")
	assert.ErrorIs(t, json.Unmarshal([]byte(`"2026-10-06T00:00:00Z"`), &d), errInvalidCalendarDate, "CalendarDate should reject a timestamp")
}

func TestCalendarDateMarshalJSON(t *testing.T) {
	t.Parallel()
	var volume DailyUserVolume
	require.NoError(t, json.Unmarshal([]byte(`{"date":"2026-10-06"}`), &volume), "Unmarshal must not error for a calendar date")
	encoded, err := json.Marshal(volume.Date)
	require.NoError(t, err, "Marshal must not error")
	assert.Equal(t, `"2026-10-06"`, string(encoded), "CalendarDate should encode as Hyperliquid sends it")
	encoded, err = json.Marshal(volume)
	require.NoError(t, err, "Marshal must not error for the day's volume")
	var decoded DailyUserVolume
	require.NoError(t, json.Unmarshal(encoded, &decoded), "Unmarshal must decode an encoded day's volume")
	assert.Equal(t, volume.Date.Time(), decoded.Date.Time(), "CalendarDate should decode what it encodes")
	encoded, err = json.Marshal(CalendarDate(time.Date(2026, 10, 6, 1, 0, 0, 0, time.FixedZone("UTC+2", 2*60*60))))
	require.NoError(t, err, "Marshal must not error for a date outside UTC")
	assert.Equal(t, `"2026-10-05"`, string(encoded), "CalendarDate should encode the UTC day")
	encoded, err = json.Marshal(CalendarDate{})
	require.NoError(t, err, "Marshal must not error for an unset date")
	assert.Equal(t, `""`, string(encoded), "CalendarDate should encode an unset date as an empty string")
}

func TestCalendarDateTime(t *testing.T) {
	t.Parallel()
	exp := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, exp, CalendarDate(exp).Time(), "Time should return the date as a time.Time")
}

func TestIsHex128(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value string
		exp   bool
	}{
		{value: testClientOrderID, exp: true},
		{value: "0X" + strings.ToUpper(testClientOrderID[2:]), exp: true},
		{value: testClientOrderID[2:]},
		{value: testClientOrderID[:33]},
		{value: testClientOrderID + "0"},
		{value: "0x" + strings.Repeat("g", 32)},
		{value: "1x" + testClientOrderID[2:]},
	} {
		t.Run(subtestName(tc.value), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isHex128(tc.value), "isHex128 should report whether %q is a 16-byte hexadecimal value", tc.value)
		})
	}
}

func TestUnmarshalTuple(t *testing.T) {
	t.Parallel()
	var value AssetValue
	require.NoError(t, unmarshalTuple([]byte(`["BTC","1.5"]`), &value.Coin, &value.Value), "unmarshalTuple must not error")
	assert.Equal(t, AssetValue{Coin: "BTC", Value: 1.5}, value, "unmarshalTuple should decode each element into its target")
	// Decoding each element apart, a null element resets a reused target and a rejected tuple leaves every target alone
	value = AssetValue{Coin: "ETH", Value: 17}
	require.NoError(t, unmarshalTuple([]byte(`["BTC",null]`), &value.Coin, &value.Value), "unmarshalTuple must not error for a null element")
	assert.Equal(t, AssetValue{Coin: "BTC"}, value, "unmarshalTuple should decode a null element rather than keep its target's previous value")
	value = AssetValue{Coin: "ETH", Value: 17}
	assert.ErrorIs(t, unmarshalTuple([]byte(`["BTC"]`), &value.Coin, &value.Value), errInvalidTupleLength, "unmarshalTuple should reject a short tuple")
	assert.ErrorIs(t, unmarshalTuple([]byte(`["BTC","1","2"]`), &value.Coin, &value.Value), errInvalidTupleLength, "unmarshalTuple should reject a long tuple")
	assert.Equal(t, AssetValue{Coin: "ETH", Value: 17}, value, "unmarshalTuple should leave the targets of a tuple it rejects")
	assert.Error(t, unmarshalTuple([]byte(`{}`), &value.Coin, &value.Value), "unmarshalTuple should reject an object")
	assert.Error(t, unmarshalTuple([]byte(`[1,"1"]`), &value.Coin, &value.Value), "unmarshalTuple should reject a mistyped element")
}

func TestPortfolioPeriodResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var period PortfolioPeriodResponse
	require.NoError(t, json.Unmarshal([]byte(`["week",{"accountValueHistory":[[1791189344472,"1.5"]],"pnlHistory":[[1791189344472,"-0.5"]],"vlm":"2.0"}]`), &period), "Unmarshal must not error")
	exp := PortfolioPeriodResponse{
		Period: "week",
		History: PortfolioHistory{
			AccountValueHistory: []PortfolioValue{{Time: milli(1791189344472), Value: 1.5}},
			PNLHistory:          []PortfolioValue{{Time: milli(1791189344472), Value: -0.5}},
			Volume:              2,
		},
	}
	assert.Equal(t, exp, period, "PortfolioPeriod should decode its period and history")
	assert.ErrorIs(t, json.Unmarshal([]byte(`["week"]`), &period), errInvalidTupleLength, "PortfolioPeriod should reject a short tuple")
}

func TestPortfolioValueUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var value PortfolioValue
	require.NoError(t, json.Unmarshal([]byte(`[1791189344472,"181448095.72"]`), &value), "Unmarshal must not error")
	assert.Equal(t, PortfolioValue{Time: milli(1791189344472), Value: 181448095.72}, value, "PortfolioValue should decode its time and value")
	assert.ErrorIs(t, json.Unmarshal([]byte(`[1791189344472]`), &value), errInvalidTupleLength, "PortfolioValue should reject a short tuple")
}

func TestReferralTokenStateEntryUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var entry ReferralTokenStateEntry
	require.NoError(t, json.Unmarshal([]byte(`[360,{"cumVlm":"1.5","unclaimedRewards":"0.25","claimedRewards":"0.5","builderRewards":"0.125"}]`), &entry), "Unmarshal must not error")
	exp := ReferralTokenStateEntry{Token: 360, State: ReferralTokenState{CumulativeVolume: 1.5, UnclaimedRewards: 0.25, ClaimedRewards: 0.5, BuilderRewards: 0.125}}
	assert.Equal(t, exp, entry, "ReferralTokenStateEntry should decode its token and state")
	assert.ErrorIs(t, json.Unmarshal([]byte(`[360]`), &entry), errInvalidTupleLength, "ReferralTokenStateEntry should reject a short tuple")
}

func TestReferralStateTokenEntryUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var entry ReferralStateTokenEntry
	require.NoError(t, json.Unmarshal([]byte(`[360,{"cumVlm":"1.5","cumRewardedFeesSinceReferred":"0.25","cumFeesRewardedToReferrer":"0.025"}]`), &entry), "Unmarshal must not error")
	exp := ReferralStateTokenEntry{Token: 360, State: ReferralStateTokenState{CumulativeVolume: 1.5, CumulativeRewardedFeesSinceReferred: 0.25, CumulativeFeesRewardedToReferrer: 0.025}}
	assert.Equal(t, exp, entry, "ReferralStateTokenEntry should decode its token and state")
	assert.ErrorIs(t, json.Unmarshal([]byte(`[360]`), &entry), errInvalidTupleLength, "ReferralStateTokenEntry should reject a short tuple")
}

func TestBorrowLendTokenStateEntryUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var entry BorrowLendTokenStateEntry
	require.NoError(t, json.Unmarshal([]byte(`[150,{"borrow":{"basis":"1.0","value":"1.5"},"supply":{"basis":"2.0","value":"2.5"}}]`), &entry), "Unmarshal must not error")
	exp := BorrowLendTokenStateEntry{Token: 150, State: BorrowLendTokenState{Borrow: BorrowLendBalance{Basis: 1, Value: 1.5}, Supply: BorrowLendBalance{Basis: 2, Value: 2.5}}}
	assert.Equal(t, exp, entry, "BorrowLendTokenStateEntry should decode its token and state")
	assert.ErrorIs(t, json.Unmarshal([]byte(`[150]`), &entry), errInvalidTupleLength, "BorrowLendTokenStateEntry should reject a short tuple")
}

func TestBorrowLendReserveStateEntryResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var entry BorrowLendReserveStateEntryResponse
	require.NoError(t, json.Unmarshal([]byte(`[0,{"borrowYearlyRate":"0.05","totalBorrowed":"0.5"}]`), &entry), "Unmarshal must not error")
	assert.Equal(t, BorrowLendReserveStateEntryResponse{State: BorrowLendReserveStateResponse{BorrowYearlyRate: 0.05, TotalBorrowed: 0.5}}, entry, "BorrowLendReserveStateEntry should decode its token and state")
	assert.ErrorIs(t, json.Unmarshal([]byte(`[0]`), &entry), errInvalidTupleLength, "BorrowLendReserveStateEntry should reject a short tuple")
}

func TestGossipPriorityAuctionStatusResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var status GossipPriorityAuctionStatusResponse
	require.NoError(t, json.Unmarshal([]byte(`[["192.0.2.10"],[{"startTimeSeconds":1791279360,"durationSeconds":180,"startGas":"2.0","currentGas":"1.0","endGas":null}]]`), &status), "Unmarshal must not error")
	exp := GossipPriorityAuctionStatusResponse{
		PreviousWinners: []string{"192.0.2.10"},
		Auctions:        []GasAuctionResponse{{StartTime: types.Time(time.Unix(1791279360, 0)), Duration: types.DurationSeconds(3 * time.Minute), StartGas: 2, CurrentGas: 1}},
	}
	assert.Equal(t, exp, status, "GossipPriorityAuctionStatusResponse should decode its winners and auctions")
	assert.ErrorIs(t, json.Unmarshal([]byte(`[["192.0.2.10"]]`), &status), errInvalidTupleLength, "GossipPriorityAuctionStatusResponse should reject a short tuple")
}
