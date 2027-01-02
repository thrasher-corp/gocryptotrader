package bybit

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"runtime"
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
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// Please supply your own keys here to do authenticated endpoint testing
const canManipulateRealOrders = false

var apiCredentials = &accounts.Credentials{
	Key:    "",
	Secret: "",
}

// demoAPICredentials are a demo trading account's keys, which Bybit's demo trading host requires
var demoAPICredentials = &accounts.Credentials{
	Key:    "",
	Secret: "",
}

var (
	e *Exchange

	spotTradablePair, usdcMarginedTradablePair, usdtMarginedTradablePair, inverseTradablePair, optionsTradablePair currency.Pair
)

func TestStringToOrderStatus(t *testing.T) {
	t.Parallel()
	input := []struct {
		OrderStatus string
		Expectation order.Status
	}{
		{
			OrderStatus: "",
			Expectation: order.UnknownStatus,
		},
		{
			OrderStatus: "UNKNOWN",
			Expectation: order.UnknownStatus,
		},
		{
			OrderStatus: "Cancelled",
			Expectation: order.Cancelled,
		},
		{
			OrderStatus: "ACTIVE",
			Expectation: order.Active,
		},
		{
			OrderStatus: "NEW",
			Expectation: order.New,
		},
		{
			OrderStatus: "FILLED",
			Expectation: order.Filled,
		},
		{
			OrderStatus: "UNTRIGGERED",
			Expectation: order.Pending,
		},
		// Bybit's documented orderStatus values, spelt as the API sends them
		{
			OrderStatus: "New",
			Expectation: order.New,
		},
		{
			OrderStatus: "PartiallyFilled",
			Expectation: order.PartiallyFilled,
		},
		{
			OrderStatus: "Untriggered",
			Expectation: order.Pending,
		},
		{
			OrderStatus: "Rejected",
			Expectation: order.Rejected,
		},
		{
			OrderStatus: "PartiallyFilledCanceled",
			Expectation: order.PartiallyFilledCancelled,
		},
		{
			OrderStatus: "Filled",
			Expectation: order.Filled,
		},
		{
			OrderStatus: "Triggered",
			Expectation: order.Open,
		},
		{
			OrderStatus: "Deactivated",
			Expectation: order.Cancelled,
		},
		// Other spellings the function accepts
		{
			OrderStatus: "Created",
			Expectation: order.Open,
		},
		{
			OrderStatus: "PARTIALLY_FILLED",
			Expectation: order.PartiallyFilled,
		},
		{
			OrderStatus: "PENDING_CANCEL",
			Expectation: order.PendingCancel,
		},
		{
			OrderStatus: "Canceled",
			Expectation: order.Cancelled,
		},
	}
	for x := range input {
		t.Run(strconv.Quote(input[x].OrderStatus), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, input[x].Expectation, StringToOrderStatus(input[x].OrderStatus), "StringToOrderStatus should return %s for %q", input[x].Expectation, input[x].OrderStatus)
		})
	}
}

// genericRefusalCodes are the codes the error page's UTA section gives for refusals that say nothing of the appeal or
// upload a live test sends: for the request's timing, key, signature, permissions, rate limits, IP, symbol or route,
// for the account, its type, mode or region, or for Bybit's own load or fault. The live tests take the section's other
// codes, such as those for an order, a position, a product, collateral or a UID, as Bybit refusing what they send
var genericRefusalCodes = []int64{-2015, -1, 429, 10000, 10002, 10003, 10004, 10005, 10006, 10007, 10008, 10009, 10010, 10016, 10017, 10018, 10027, 10028, 10029, 33004, 100028, 110037, 110067, 110077, 182103, 3100197, 3400214}

// newTransportTestExchange returns an exchange whose REST requests reach handler, with placeholder credentials
func newTransportTestExchange(t *testing.T, handler http.HandlerFunc) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	server := httptest.NewTestServer(t, handler)
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "key", Secret: "secret"})
	return ex
}

// testSignedWithCredentials checks that call signs its request when credentials are set, and only then
func testSignedWithCredentials(t *testing.T, call func(context.Context, *Exchange) error) {
	t.Helper()
	for _, signed := range []bool{true, false} {
		t.Run(fmt.Sprintf("signed %t", signed), func(t *testing.T) {
			t.Parallel()
			ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, signed, r.Header.Get("X-BAPI-SIGN") != "", "the request should be signed when credentials are set, and only then")
				_, err := fmt.Fprint(w, emptyReply)
				assert.NoError(t, err, "writing the reply should not error")
			})
			if !signed {
				ex.SetCredentials(nil)
			}
			assert.NoError(t, call(t.Context(), ex), "the call should not error")
		})
	}
}

// testSignedForCaller checks that call signs its request with the secret in its context, though the exchange has one of
// its own
func testSignedForCaller(t *testing.T, call func(context.Context, *Exchange) error) {
	t.Helper()
	t.Run("caller's secret", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int64
		ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "reading the request body should not error")
			exp := getSign(r.Header.Get("X-BAPI-TIMESTAMP")+"caller"+defaultRecvWindow+r.URL.RawQuery+string(body), "caller's secret")
			assert.Equal(t, exp, r.Header.Get("X-BAPI-SIGN"), "the request should be signed with the caller's secret")
			_, err = fmt.Fprint(w, emptyReply)
			assert.NoError(t, err, "writing the reply should not error")
		})
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "caller", Secret: "caller's secret"})
		assert.NoError(t, call(ctx, ex), "the call should not error")
		assert.EqualValues(t, 1, requests.Load(), "the call should send one request")
	})
}

// argument is an argument of a request method or a field of one, its name, the value that it is given and the number of
// parameters that it gives a request
type argument struct {
	reflect.Value
	name       string
	given      reflect.Value
	parameters int
}

// String returns the argument's name, for a failed check to show
func (a argument) String() string {
	return a.name
}

// fillArgument gives v, an argument of a request method or a field of one, a value: text for a string, and one that goes
// by number for most others. It returns arguments with v added, called name, after its fields when it has several
func fillArgument(v reflect.Value, name, text string, number uint8, arguments []argument) []argument {
	n := len(arguments)
	switch arg := v.Addr().Interface().(type) {
	case *currency.Code:
		*arg = currency.NewCode("COIN" + strconv.Itoa(int(number)))
	case *time.Time:
		*arg = time.Unix(0, 0).UTC().AddDate(0, 0, 4*n+int(number)) // Some are sent as dates, and a window's end comes after its start
	default:
		switch v.Kind() {
		case reflect.Pointer:
			v.Set(reflect.New(v.Type().Elem()))
			arguments = fillArgument(v.Elem(), name, text, number, arguments)
		case reflect.Slice:
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
			arguments = fillArgument(v.Index(0), name, text, number, arguments)
		case reflect.Array:
			v.Index(0).SetUint(uint64(number)) // A transfer's ID
		case reflect.Struct:
			for field, value := range v.Fields() {
				arguments = fillArgument(value, field.Name, text, number, arguments)
			}
		case reflect.Bool:
			v.SetBool(true)
		case reflect.String:
			v.SetString(text)
		case reflect.Uint64:
			v.SetUint(uint64(number))
		case reflect.Int64:
			v.SetInt(int64(number) * int64(time.Minute))
		case reflect.Float64:
			v.SetFloat(float64(number))
		}
	}
	parameters := 0
	for _, field := range arguments[n:] {
		if field.parameters == 1 {
			parameters++
		}
	}
	if parameters < 2 {
		arguments, parameters = arguments[:n], 1
	}
	return append(arguments, argument{v, name, reflect.ValueOf(v.Interface()), parameters})
}

// sentParameters adds each parameter in v, which a request sends as name, to parameters by its full name. To ignore a
// withdrawal's default timestamp, it skips numbers that read as Unix milliseconds less than an hour ago or in the future
func sentParameters(parameters map[string]string, name string, v any) {
	if text, ok := v.(string); ok {
		var object map[string]any
		if json.Unmarshal([]byte(text), &object) == nil {
			v = object // A questionnaire is sent as JSON text
		}
	}
	switch v := v.(type) {
	case map[string]any:
		for key, value := range v {
			sentParameters(parameters, name+"."+key, value)
		}
	case []any:
		if len(v) == 0 {
			parameters[name] = "[]"
		}
		for _, value := range v {
			sentParameters(parameters, name, value)
		}
	default:
		if ms, ok := v.(float64); ok && time.Since(time.UnixMilli(int64(ms))) < time.Hour {
			return
		}
		parameters[name] += fmt.Sprint(v)
	}
}

// testArguments checks what each argument of method gives a request. sent is the request that send sends and returns
// with all of them. A request that is still sent without an argument must lack as many parameters as the argument gives
// and have the others unchanged, though one in kept may change instead. If nothing is sent without an argument that
// gives one parameter, a request with another value for it, when one is sent, must differ in one parameter. A coin in
// lower case must give the same request as in upper case, bar GetWeb3LPPoolList's token symbol, which is sent as given. A
// request must also be sent without the bool arguments, without the time.Time ones and without both, bar
// BatchCreateTaxReports, which needs its times. Last, the times together, and then the arguments that give one parameter
// one by one, are left out where the request can do without them, from each end of the list. With any one of these given
// back, a request must be sent, bar those in paired, and the first check must hold for it
func testArguments(t *testing.T, method string, arguments []argument, sent []map[string]string, send func() ([]map[string]string, error)) {
	t.Helper()
	kept := []string{ // Sent without their argument too, such as a zero quantity, which closes a position
		"BatchCreateTaxReports.items.number", "BatchSetCollateralCoin.request.collateralSwitch", "CommitComplianceAppeal.decisionType",
		"CreatePrivateWealthManagementCustomisedInvestmentPlan.products", "CreatePrivateWealthManagementFund.managementFeeRate",
		"CreatePrivateWealthManagementFund.profitShareRate", "CreateStrategyOrder.povParams.mode",
		"CreateStrategyOrder.povParams.participationRate", "CreateSubUIDAPIKey.readOnly", "ExecutePredictionBuy.slippage",
		"ExecutePredictionSell.slippage", "ExecuteWeb3Purchase.quoteMode", "ExecuteWeb3Purchase.slippage", "ExecuteWeb3Redeem.quoteMode",
		"ExecuteWeb3Redeem.slippage", "FreezeSubUID.frozen", "GetConvertCoinList.side", "GetLaunchpoolProjectList.status",
		"GetP2PChatMessageList.lastId", "GetP2PChatSessionList.lastId", "GetP2PChatSessionList.readStatus", "GetPuzzleProjectList.status",
		"GetTokenSplashProjectList.status", "ModifyEarnPosition.autoReinvest", "PlaceBatchOrder.request.qty", "PlaceOrder.qty",
		"PostP2PAd.premium", "PostP2PAd.price", "PostP2PAd.remark", "PostP2PAd.tradingPreferenceSet", "PreCheckOrder.qty",
		"SetAutoAddMargin.autoAddMargin", "SetCollateralCoin.collateralSwitch", "SetDeltaNeutralMode.deltaEnable",
		"SetFlexibleSavingAutoSavings.isSelected", "SetMarketMakerProtection.frozenPeriod", "SetPriceLimitBehaviour.modifyEnable",
		"SetSpotHedging.setHedgingMode", "SetSpotMarginAutoRepayMode.autoRepayMode", "SetSpotMarginTradeAutoRepay.autoRepay",
		"SetTradingStop.positionIdx", "SwitchPositionMode.mode", "ToggleMarginTrade.spotMarginMode", "UpdateP2PAd.premium",
		"UpdateP2PAd.price", "UpdateP2PAd.remark", "UpdateP2PAd.tradingPreferenceSet",
	}
	paired := []string{ // Need another argument that the request can do without, such as a start that needs an end
		"CreateSpotGridBot.InvestMode", "GetAffiliateSubAffiliateList.EndDate", "GetAffiliateSubAffiliateList.StartDate",
		"GetExchangeBrokerEarning.Begin", "GetExchangeBrokerEarning.End", "GetFixedSavingOrderList.ProductID",
		"GetFundingAccountTransactionHistory.EndTime", "GetFundingAccountTransactionHistory.StartTime", "GetFundingRateHistory.StartTime",
		"GetHistoricalVolatility.EndTime", "GetHistoricalVolatility.StartTime", "GetLaunchpoolUserActivityLog.EndTime",
		"GetLaunchpoolUserActivityLog.StartTime", "GetLaunchpoolUserHistory.EndTime", "GetLaunchpoolUserHistory.StartTime",
		"GetPreUpgradeOrderHistory.EndTime", "GetPreUpgradeOrderHistory.StartTime", "GetSingleCoinBalance.WithLoanToValueTransferSafeAmount",
		"GetSpotMarginHistoricalInterestRate.EndTime", "GetSpotMarginHistoricalInterestRate.StartTime",
	}
	// differs sends a request without some arguments, or with the values they have now if out is false, and then gives them
	// back their first ones. As many of sent's parameters as they give must be gone, or have another value where they may,
	// and no other may be new or have changed. It reports whether there was a request
	differs := func(out bool, some ...argument) bool {
		parameters := 0
		for _, v := range some {
			if out {
				v.SetZero()
			}
			parameters += v.parameters
		}
		other, _ := send()
		for _, v := range some {
			v.Set(v.given)
		}
		if len(other) == 0 {
			return false
		}
		maps.DeleteFunc(other[0], func(name, now string) bool {
			was, ok := sent[0][name]
			return ok && was != now && (!out || slices.ContainsFunc(kept, func(k string) bool { return strings.HasPrefix(name+".", k+".") }))
		})
		assert.Subsetf(t, sent[0], other[0], "no other parameter should depend on %v", some)
		assert.Lenf(t, other[0], len(sent[0])-parameters, "%d parameters should depend on %v", parameters, some)
		return true
	}
	for i, v := range arguments {
		if !differs(true, v) && v.parameters == 1 {
			fillArgument(v.Value, v.name, "3", 3, slices.Clip(arguments[:i]))
			differs(false, v)
		}
	}
	for _, v := range arguments {
		var lower reflect.Value
		switch coins := v.given.Interface().(type) {
		case currency.Code:
			lower = reflect.ValueOf(coins.Lower())
		case []currency.Code:
			lower = reflect.ValueOf([]currency.Code{coins[0].Lower()})
		default:
			continue
		}
		t.Run(v.name+" in lower case", func(t *testing.T) { // Not in parallel, as the cases share the request's arguments
			v.Set(lower)
			other, _ := send()
			v.Set(v.given)
			if method == "GetWeb3LPPoolList" {
				name := method + ".tokenSymbol"
				assert.Equal(t, []map[string]string{{name: "COIN1"}, {name: "coin1"}}, slices.Concat(sent, other), "the token symbol should be sent as given")
			} else {
				assert.Equal(t, sent, other, "the coin should be sent as in upper case")
			}
		})
	}
	of := func(types ...reflect.Type) []argument {
		return slices.DeleteFunc(slices.Clone(arguments), func(v argument) bool { return !slices.Contains(types, v.Type()) })
	}
	flag, date := reflect.TypeFor[bool](), reflect.TypeFor[time.Time]()
	for _, some := range [][]argument{of(flag), of(date), of(flag, date)} {
		assert.Truef(t, differs(true, some...) || method == "BatchCreateTaxReports", "a request should be sent without these arguments: %v", some)
	}
	// leaveOut leaves some arguments out if the request can do without them
	leaveOut := func(some ...argument) {
		for _, v := range some {
			v.SetZero()
		}
		if other, _ := send(); len(other) == 0 {
			for _, v := range some {
				v.Set(v.given)
			}
		}
	}
	for range 2 { // From each end, as an argument may be needed only with another, or only without it
		slices.Reverse(arguments)
		leaveOut(of(date)...) // Together first, as a start may need an end
		for _, v := range arguments {
			if v.parameters == 1 {
				leaveOut(v)
			}
		}
		for _, v := range arguments {
			if v.parameters == 1 && v.IsZero() {
				v.Set(v.given)
				if sent, _ = send(); len(sent) != 0 {
					differs(true, v)
				} else {
					assert.Contains(t, paired, method+"."+v.name, "an argument should need no other that the request can do without")
				}
				v.SetZero()
			}
		}
		for _, v := range arguments {
			v.Set(v.given)
		}
	}
}

// TestRequestMethods checks the methods that take a context and that IBotExchange lacks, bar those in untested, those
// that use the websocket and those that take a function or an interface. Each must send one request and return Bybit's
// refusal of it, and its arguments must pass testArguments. Without credentials, each must also send one request and
// return its refusal, or send nothing and say that it needs them. A signed request must carry the API key in the caller's
// context, when there is one, whether or not the exchange has a key of its own
func TestRequestMethods(t *testing.T) {
	t.Parallel()
	untested := []string{
		// Send no request
		"AreCredentialsValid", "GenerateInverseDefaultSubscriptions", "GenerateOptionsDefaultSubscriptions", "GetAuthenticationPayload",
		"GetCachedOpenInterest", "InitiateRateLimit",
		// Take values of their own, refuse some arguments together, or send a form or two parameters for one; their own tests
		// cover them
		"AddLiquidity", "ConstructOrderDetails", "ExecuteWeb3LPStake", "GetFileUploadSign", "GetLiquidityMiningOrderInfo",
		"PlaceRealWorldAssetOrder", "RequestQuote", "UploadP2PChatFile",
	}
	wrapper := reflect.TypeFor[exchange.IBotExchange]()
	for method := range reflect.TypeFor[*Exchange]().Methods() {
		in := slices.Collect(method.Type.Ins())
		if len(in) < 2 || in[1] != reflect.TypeFor[context.Context]() || strings.HasPrefix(method.Name, "Websocket") || slices.Contains(untested, method.Name) {
			continue
		}
		if _, ok := wrapper.MethodByName(method.Name); ok || slices.ContainsFunc(in[2:], func(arg reflect.Type) bool { return arg.Kind() == reflect.Func || arg.Kind() == reflect.Interface }) {
			continue
		}
		t.Run(method.Name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var requests []map[string]string
			var key string // The last request's API key
			ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				parameters := make(map[string]string)
				for name, values := range r.URL.Query() {
					parameters[method.Name+"."+name] = strings.Join(values, ",")
				}
				if r.Header.Get("Content-Type") == "application/json" {
					var body any
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "decoding the request body should not error")
					sentParameters(parameters, method.Name, body)
				}
				mu.Lock()
				defer mu.Unlock()
				requests = append(requests, parameters)
				key = r.Header.Get("X-BAPI-API-KEY")
				_, err := fmt.Fprint(w, marketErrorReply)
				assert.NoError(t, err, "writing the reply should not error")
			})
			require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
			call := method.Func.Call
			if method.Type.IsVariadic() {
				call = method.Func.CallSlice
			}
			var args []reflect.Value
			var values []argument
			send := func() ([]map[string]string, error) {
				mu.Lock()
				requests = nil
				mu.Unlock()
				out := call(args)
				err, _ := reflect.TypeAssert[error](out[len(out)-1])
				assert.Error(t, err, "a call that Bybit refuses, or that sends nothing, should return an error")
				mu.Lock()
				defer mu.Unlock()
				return requests, err
			}
			var sent []map[string]string
			var err error
			for _, text := range []string{"linear", "1"} { // One method takes only a known category, and three take a number as text
				args, values = []reflect.Value{reflect.ValueOf(ex), reflect.ValueOf(t.Context())}, nil
				for i, arg := range in[2:] {
					v := reflect.New(arg).Elem()
					values = fillArgument(v, "argument "+strconv.Itoa(i+1), text, 1, values)
					args = append(args, v)
				}
				if sent, err = send(); len(sent) != 0 {
					break
				}
			}
			require.ErrorIs(t, err, errAPIResponse, "the method must return Bybit's refusal")
			require.Len(t, sent, 1, "the method must send one request")
			signed := key != ""
			testArguments(t, method.Name, values, sent, send)

			ex.SetCredentials(nil)
			if sent, err = send(); len(sent) == 0 {
				assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "a method that sends no request without credentials should say that it needs them")
			} else {
				assert.ErrorIs(t, err, errAPIResponse, "the method should return Bybit's refusal without credentials")
				assert.Len(t, sent, 1, "the method should send one request without credentials")
			}

			args[1] = reflect.ValueOf(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "caller", Secret: "secret"}))
			for _, own := range []*accounts.Credentials{nil, {Key: "key", Secret: "secret"}} {
				// Not parallel, as the cases share the exchange
				t.Run(fmt.Sprintf("caller's account, exchange's own account %t", own != nil), func(t *testing.T) {
					ex.SetCredentials(own)
					sent, err = send()
					assert.ErrorIs(t, err, errAPIResponse, "the method should return Bybit's refusal with the caller's credentials")
					require.Len(t, sent, 1, "the method must send one request with the caller's credentials")
					assert.Equal(t, signed, key == "caller", "a signed request, and no other, should carry the caller's API key")
				})
			}
		})
	}
}

// emptyReply is Bybit's answer to a request that returns no result
const emptyReply = `{"retCode":0,"retMsg":"OK","result":{},"retExtInfo":{},"time":1760000000000}`

// emptyListReply is Bybit's answer to a request whose result is a list, when it has nothing to list
const emptyListReply = `{"retCode":0,"retMsg":"OK","result":[],"retExtInfo":{},"time":1760000000000}`

// requireRefusal checks that call sends one request, without a query, whether Bybit accepts or refuses it, and returns
// the refusal
func requireRefusal(t *testing.T, call func(*Exchange) error) {
	t.Helper()
	requireOneRequest(t, "", emptyReply, call)
}

// requireQuery checks that call sends one request, with query, whether Bybit accepts or refuses it, and returns the
// refusal
func requireQuery(t *testing.T, query string, call func(*Exchange) error) {
	t.Helper()
	requireOneRequest(t, query, emptyReply, call)
}

// requireOneRequest checks that call sends one request, with query, whether Bybit accepts it, with accepted as its
// reply, or refuses it, and returns the refusal
func requireOneRequest(t *testing.T, query, accepted string, call func(*Exchange) error) {
	t.Helper()
	var requests atomic.Int64
	ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		reply := marketErrorReply
		if requests.Add(1) == 1 {
			reply = accepted
		}
		assert.Equal(t, query, r.URL.RawQuery, "the request should carry the parameters the call is given and no others")
		_, err := fmt.Fprint(w, reply)
		assert.NoError(t, err, "writing the reply should not error")
	})
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	require.NoError(t, call(ex), "the call must not error, or send another request, when Bybit accepts its request")
	require.ErrorIs(t, call(ex), errAPIResponse, "the call must return Bybit's refusal")
	assert.EqualValues(t, 2, requests.Load(), "each call should send one request")
}

// newRequestCapture returns an exchange whose signed requests reach a local server answering reply, and a function
// returning the bodies the server has received, one after another, so that two requests don't read as valid JSON
func newRequestCapture(t *testing.T, reply string) (ex *Exchange, sent func() string) {
	t.Helper()
	var mu sync.Mutex
	var bodies strings.Builder
	ex = newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		n, err := io.Copy(&bodies, r.Body)
		assert.NoError(t, err, "reading the request body should not error")
		assert.Positive(t, n, "the request should have a body")
		_, err = fmt.Fprint(w, reply)
		assert.NoError(t, err, "writing the reply should not error")
	})
	return ex, func() string {
		mu.Lock()
		defer mu.Unlock()
		return bodies.String()
	}
}

// testRequestBody checks, in a subtest called name, that call sends one request, with body, whether Bybit accepts or
// refuses it, and returns the refusal
func testRequestBody(t *testing.T, name, body string, call func(*Exchange) error) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		for reply, expErr := range map[string]error{emptyReply: nil, marketErrorReply: errAPIResponse} {
			ex, sent := newRequestCapture(t, reply)
			require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
			require.ErrorIs(t, call(ex), expErr, "the call must return Bybit's refusal and no other error")
			assert.JSONEq(t, body, sent(), "the request should hold the parameters the call is given and no others")
		}
	})
}

// newPagingTestExchange returns an exchange whose server answers the first request for each cursor in pages with that
// page as the result, and refuses any other request, so a listing that pages on past its last page fails rather than
// asking forever. Each listing by order status is answered once with an empty page, as Bybit leaves the pages' open
// orders out of it
func newPagingTestExchange(t *testing.T, pages map[string]string) *Exchange {
	t.Helper()
	var mu sync.Mutex
	asked := make(map[[2]string]bool)
	ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		cursor := r.URL.Query().Get("cursor")
		key := [2]string{r.URL.Query().Get("orderStatus"), cursor}
		mu.Lock()
		again := asked[key]
		asked[key] = true
		mu.Unlock()
		page, ok := pages[cursor]
		if key[0] != "" {
			page, ok = `{"nextPageCursor":"","list":[]}`, cursor == ""
		}
		reply := `{"retCode":10001,"retMsg":"params error","result":{},"retExtInfo":{},"time":1760000000000}`
		if ok && !again {
			reply = `{"retCode":0,"retMsg":"success","result":` + page + `,"retExtInfo":{},"time":1760000000000}`
		}
		_, err := fmt.Fprint(w, reply)
		assert.NoError(t, err, "writing the reply should not error")
	})
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	return ex
}

func setFirstEnabledPairs(tb testing.TB) {
	tb.Helper()
	for a, p := range map[asset.Item]*currency.Pair{
		asset.Spot:                &spotTradablePair,
		asset.USDTMarginedFutures: &usdtMarginedTradablePair,
		asset.USDCMarginedFutures: &usdcMarginedTradablePair,
		asset.CoinMarginedFutures: &inverseTradablePair,
		asset.Options:             &optionsTradablePair,
	} {
		pairs, err := e.GetEnabledPairs(a)
		require.NoErrorf(tb, err, "GetEnabledPairs must not error for %s", a)
		require.NotEmptyf(tb, pairs, "GetEnabledPairs must return pairs for %s", a)
		*p = pairs[0]
	}
}

// sendsReplayInputs reports whether a test sends the inputs only its fixtures answer, such as placeholder cursors and
// dates past the history Bybit keeps: on replay, but neither live nor while ex records, as a recording would save
// Bybit's refusal or empty reply over the reply replay reads
func sendsReplayInputs(ex *Exchange) bool {
	return mockTests && !ex.HTTPRecording
}

// skipWhileRecording skips a test that sends replay's inputs live as well, while ex records, as the recording would
// save Bybit's refusal or empty reply over the reply replay reads
func skipWhileRecording(tb testing.TB, ex *Exchange) {
	tb.Helper()
	if ex.HTTPRecording {
		tb.Skip("a recording would save Bybit's reply to the fixtures' inputs over the reply replay reads")
	}
}

// recordingProduct returns the first of the products Bybit lists, passing over replay's, which isReplays reports, while
// ex records, so that a recording sends none of replay's inputs. It fails the test if Bybit lists no product, and skips
// it if Bybit lists only replay's
func recordingProduct[T any](tb testing.TB, ex *Exchange, listed []T, isReplays func(T) bool) T {
	tb.Helper()
	require.NotEmpty(tb, listed, "Bybit must list a product")
	for _, p := range listed {
		if !ex.HTTPRecording || !isReplays(p) {
			return p
		}
	}
	tb.Skip("Bybit lists no product other than the one replay reads")
	var none T
	return none
}

func TestRecordingProduct(t *testing.T) {
	t.Parallel()
	isReplays := func(productID string) bool { return productID == "8" }
	for _, tc := range []struct {
		name      string
		recording bool
		listed    []string
		exp       string
		expSkip   bool
		expFail   bool
	}{
		{name: "replay takes the first product", listed: []string{"8", "9"}, exp: "8"},
		{name: "replay takes the first product when it is not replay's", listed: []string{"7", "8"}, exp: "7"},
		{name: "a recording takes the first product when it is not replay's", recording: true, listed: []string{"7", "8"}, exp: "7"},
		{name: "a recording passes over replay's product", recording: true, listed: []string{"8", "9"}, exp: "9"},
		{name: "a recording takes the first product after replay's", recording: true, listed: []string{"8", "7", "9"}, exp: "7"},
		{name: "a recording passes over each listing of replay's product", recording: true, listed: []string{"8", "8", "7"}, exp: "7"},
		{name: "a recording skips when Bybit lists only replay's product", recording: true, listed: []string{"8"}, expSkip: true},
		{name: "a recording skips when Bybit lists only replay's product more than once", recording: true, listed: []string{"8", "8"}, expSkip: true},
		{name: "replay fails when Bybit's list is null", expFail: true},
		{name: "a recording fails when Bybit's list is null", recording: true, expFail: true},
		{name: "replay fails when Bybit's list is empty", listed: []string{}, expFail: true},
		{name: "a recording fails when Bybit's list is empty", recording: true, listed: []string{}, expFail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.HTTPRecording = tc.recording
			var got string
			var returned bool
			var failed, skipped atomic.Bool
			done := make(chan struct{})
			go func() {
				defer close(done)
				got = recordingProduct(outcomeTB{TB: t, failed: &failed, skipped: &skipped}, ex, tc.listed, isReplays) //nolint:testifylint // outcomeTB records a failure and ends only this goroutine
				returned = true
			}()
			select {
			case <-done:
			case <-time.After(time.Minute):
				require.Fail(t, "recordingProduct must return, fail or skip")
			}
			assert.Equal(t, tc.expFail, failed.Load(), "recordingProduct should fail the test only when Bybit lists no product")
			// A test that fails and then skips fails, so only a skip without a failure counts as one
			assert.Equal(t, tc.expSkip, skipped.Load() && !failed.Load(), "recordingProduct should skip, without failing, only when it has no product to take")
			assert.Equal(t, !tc.expFail && !tc.expSkip, returned, "recordingProduct should return only a product it takes")
			assert.Equal(t, tc.exp, got, "recordingProduct should take the expected product")
		})
	}
}

// outcomeTB records whether a test failed or skipped, and reports it, rather than failing or skipping the test, ending
// the calling goroutine where testing.TB would
type outcomeTB struct {
	testing.TB
	failed, skipped *atomic.Bool
}

func (o outcomeTB) Error(...any) { o.Fail() }

func (o outcomeTB) Errorf(string, ...any) { o.Fail() }

func (o outcomeTB) Fail() { o.failed.Store(true) }

func (o outcomeTB) Failed() bool { return o.failed.Load() }

func (o outcomeTB) FailNow() {
	o.Fail()
	runtime.Goexit()
}

func (o outcomeTB) Fatal(...any) { o.FailNow() }

func (o outcomeTB) Fatalf(string, ...any) { o.FailNow() }

func (o outcomeTB) Skip(...any) { o.SkipNow() }

func (o outcomeTB) Skipf(string, ...any) { o.SkipNow() }

func (o outcomeTB) Skipped() bool { return o.skipped.Load() }

func (o outcomeTB) SkipNow() {
	o.skipped.Store(true)
	runtime.Goexit()
}

// recentWindow returns the days up to now in UTC, where a week is 168 hours: a local week across the end of daylight
// saving can be 169, past the 7 days some Bybit histories allow
func recentWindow(now time.Time, days int) (start, end time.Time) {
	end = now.UTC()
	return end.AddDate(0, 0, -days), end
}

func TestRecentWindow(t *testing.T) {
	t.Parallel()
	// Sydney's clocks go back an hour at 03:00 on 5 April 2026, within both windows
	sydney, err := time.LoadLocation("Australia/Sydney")
	require.NoError(t, err, "LoadLocation must not error")
	now := time.Date(2026, time.April, 6, 12, 0, 0, 0, sydney)
	for _, days := range []int{3, 7} {
		t.Run(strconv.Itoa(days)+" days", func(t *testing.T) {
			t.Parallel()
			start, end := recentWindow(now, days)
			assert.Equal(t, now.UTC(), end, "recentWindow should end now")
			assert.Equal(t, time.Duration(days)*24*time.Hour, end.Sub(start), "recentWindow should span whole days of 24 hours")
		})
	}
}

func TestSetTimeWindow(t *testing.T) {
	t.Parallel()
	start, end, upcoming := time.UnixMilli(1775100000000), time.UnixMilli(1775200000000), time.Now().Add(time.Hour)
	for _, tc := range []struct {
		name       string
		start, end time.Time
		exp        url.Values
		err        error
	}{
		{name: "no window", exp: url.Values{}},
		{name: "start only", start: start, exp: url.Values{"startTime": {"1775100000000"}}},
		{name: "end only", end: end, exp: url.Values{"endTime": {"1775200000000"}}},
		{name: "both bounds", start: start, end: end, exp: url.Values{"startTime": {"1775100000000"}, "endTime": {"1775200000000"}}},
		{name: "start after end", start: end, end: start, exp: url.Values{}, err: common.ErrStartAfterEnd},
		{name: "start equals end", start: start, end: start, exp: url.Values{}, err: common.ErrStartEqualsEnd},
		{name: "window yet to start", start: upcoming, end: upcoming.Add(time.Hour), exp: url.Values{}, err: common.ErrStartAfterTimeNow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			assert.ErrorIs(t, setTimeWindow(params, tc.start, tc.end), tc.err, "setTimeWindow should return the expected error")
			assert.Equal(t, tc.exp, params, "setTimeWindow should set each given bound in milliseconds, and nothing for a rejected window")
		})
	}
}

func TestSetPage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cursor string
		limit  uint64
		exp    url.Values
	}{
		{name: "neither", exp: url.Values{}},
		{name: "cursor only", cursor: "21%3A0%2C21%3A0", exp: url.Values{"cursor": {"21%3A0%2C21%3A0"}}},
		{name: "limit only", limit: 50, exp: url.Values{"limit": {"50"}}},
		{name: "cursor and limit", cursor: "next", limit: 50, exp: url.Values{"cursor": {"next"}, "limit": {"50"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			setPage(params, tc.cursor, tc.limit)
			assert.Equal(t, tc.exp, params, "setPage should set only the values given")
		})
	}
}

func TestIsNil(t *testing.T) {
	t.Parallel()
	coin := "BTC"
	for _, tc := range []struct {
		name string
		v    any
		exp  bool
	}{
		{name: "nil interface", v: nil, exp: true},
		{name: "nil pointer", v: (*string)(nil), exp: true},
		{name: "nil map", v: map[string]any(nil), exp: true},
		{name: "nil slice", v: []string(nil), exp: true},
		{name: "pointer", v: &coin, exp: false},
		{name: "empty map", v: map[string]any{}, exp: false},
		{name: "empty slice", v: []string{}, exp: false},
		{name: "struct", v: struct{}{}, exp: false},
		{name: "empty string", v: "", exp: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isNil(tc.v), "isNil should report whether %#v is nil", tc.v)
		})
	}
}

func TestSendHTTPRequest(t *testing.T) {
	t.Parallel()
	var body string
	ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method, "public requests should use GET")
		assert.Equal(t, "/v5/market/time", r.URL.Path, "the path should reach the server unchanged")
		assert.Equal(t, "category=spot", r.URL.RawQuery, "the query string should reach the server unchanged")
		assert.Empty(t, r.Header.Get("X-BAPI-API-KEY"), "public requests should not carry the API key")
		_, err := fmt.Fprint(w, body)
		assert.NoError(t, err, "writing the response should not error")
	})

	body = `{"retCode":0,"retMsg":"OK","result":{"timeSecond":"1688639403"},"retExtInfo":{},"time":1688639403423}`
	var result struct {
		TimeSecond types.Time `json:"timeSecond"`
	}
	require.NoError(t, ex.SendHTTPRequest(t.Context(), exchange.RestSpot, "/v5/market/time?category=spot", defaultEPL, &result), "SendHTTPRequest must not error")
	assert.Equal(t, time.Unix(1688639403, 0), result.TimeSecond.Time(), "SendHTTPRequest should decode the envelope's result")

	require.NoError(t, ex.SendHTTPRequest(t.Context(), exchange.RestSpot, "/v5/market/time?category=spot", defaultEPL, nil), "SendHTTPRequest must not error with a nil result")

	body = `{"retCode":0,"retMsg":"OK","result":null,"retExtInfo":{},"time":1688639403423}`
	err := ex.SendHTTPRequest(t.Context(), exchange.RestSpot, "/v5/market/time?category=spot", defaultEPL, &result)
	assert.ErrorIs(t, err, common.ErrNoResponse, "SendHTTPRequest should reject a null result")

	body = `{"retCode":170121,"retMsg":"Invalid symbol.","result":{},"retExtInfo":{},"time":1688639403423}`
	err = ex.SendHTTPRequest(t.Context(), exchange.RestSpot, "/v5/market/time?category=spot", defaultEPL, &result)
	assert.ErrorIs(t, err, errAPIResponse, "SendHTTPRequest should return an API error")
	assert.ErrorIs(t, err, currency.ErrPairNotFound, "SendHTTPRequest should map Invalid symbol to ErrPairNotFound")
	assert.NotErrorIs(t, err, request.ErrAuthRequestFailed, "a public request's API error should not be an authentication failure")

	err = ex.SendHTTPRequest(t.Context(), exchange.RestSwap, "/v5/market/time", defaultEPL, &result)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendHTTPRequest should error for an unset URL key")
}

var errBodyNotEncodable = errors.New("body cannot be encoded")

// unencodableBody is a request body whose JSON encoding fails
type unencodableBody struct{}

// MarshalJSON returns errBodyNotEncodable
func (unencodableBody) MarshalJSON() ([]byte, error) {
	return nil, errBodyNotEncodable
}

func TestSendAuthHTTPRequest(t *testing.T) {
	t.Parallel()

	t.Run("signs each attempt", func(t *testing.T) {
		t.Parallel()
		// The requester builds each attempt after its rate limit wait and a retry's backoff, and Bybit refuses a timestamp
		// older than its receive window, so each attempt must be signed when it is sent
		var mu sync.Mutex
		var timestamps, signatures []string
		ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			timestamps = append(timestamps, r.Header.Get("X-BAPI-TIMESTAMP"))
			signatures = append(signatures, r.Header.Get("X-BAPI-SIGN"))
			first := len(timestamps) == 1
			mu.Unlock()
			if first {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, err := fmt.Fprint(w, `{"retCode":0,"retMsg":"OK","result":{},"retExtInfo":{},"time":1688639403423}`)
			assert.NoError(t, err, "writing the response should not error")
		})
		require.NoError(t, ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodGet, "/v5/account/info", url.Values{"category": {"spot"}}, nil, nil, defaultEPL), "SendAuthHTTPRequest must not error once its retry succeeds")
		mu.Lock()
		defer mu.Unlock()
		require.Len(t, timestamps, 2, "SendAuthHTTPRequest must send the request again after a 429")
		first, err := strconv.ParseInt(timestamps[0], 10, 64)
		require.NoError(t, err, "the first timestamp must be an integer")
		retried, err := strconv.ParseInt(timestamps[1], 10, 64)
		require.NoError(t, err, "the retried timestamp must be an integer")
		assert.Greater(t, retried, first, "a retried request should carry the time it is sent at")
		assert.Equal(t, getSign(timestamps[1]+"key"+defaultRecvWindow+"category=spot", "secret"), signatures[1], "a retried request should be signed with its own timestamp")
	})

	testSignedForCaller(t, func(ctx context.Context, ex *Exchange) error {
		return ex.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/v5/account/info", url.Values{"category": {"spot"}}, nil, nil, defaultEPL)
	})

	var body string
	var gotMethod, gotQuery, gotBody string
	var gotHeader http.Header
	ex := newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotQuery, gotHeader = r.Method, r.URL.RawQuery, r.Header
		raw, err := io.ReadAll(r.Body)
		assert.NoError(t, err, "reading the request body should not error")
		gotBody = string(raw)
		_, err = fmt.Fprint(w, body)
		assert.NoError(t, err, "writing the response should not error")
	})

	err := ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodGet, "/v5/order/realtime", nil, struct{}{}, nil, defaultEPL)
	assert.ErrorIs(t, err, errBodyWithGet, "SendAuthHTTPRequest should reject a GET with a body")
	err = ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/v5/order/create", url.Values{"category": {"spot"}}, map[string]string{"category": "spot"}, nil, defaultEPL)
	assert.ErrorIs(t, err, errQueryWithBody, "SendAuthHTTPRequest should reject a POST with both query parameters and a body")

	sign := func(timestamp, payload string) string {
		mac := hmac.New(sha256.New, []byte("secret"))
		_, err := mac.Write([]byte(timestamp + "key" + defaultRecvWindow + payload))
		require.NoError(t, err, "hashing must not error")
		return hex.EncodeToString(mac.Sum(nil))
	}

	body = `{"retCode":0,"retMsg":"OK","result":{"orderId":"1"},"retExtInfo":{},"time":1688639403423}`
	var result struct {
		OrderID string `json:"orderId"`
	}
	params := url.Values{"category": {"spot"}, "symbol": {"BTCUSDT"}}
	before := time.Now().Truncate(time.Millisecond)
	require.NoError(t, ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodGet, "/v5/order/realtime", params, nil, &result, defaultEPL), "SendAuthHTTPRequest must not error")
	assert.Equal(t, "1", result.OrderID, "SendAuthHTTPRequest should decode the envelope's result")
	assert.Equal(t, http.MethodGet, gotMethod, "the request should keep its method")
	assert.Equal(t, "category=spot&symbol=BTCUSDT", gotQuery, "a GET request should carry its parameters in the query string")
	assert.Empty(t, gotBody, "a GET request should not carry a body")
	assert.Equal(t, "key", gotHeader.Get("X-BAPI-API-KEY"), "the request should carry the API key")
	assert.Equal(t, defaultRecvWindow, gotHeader.Get("X-BAPI-RECV-WINDOW"), "the request should carry the receive window")
	assert.Equal(t, sign(gotHeader.Get("X-BAPI-TIMESTAMP"), gotQuery), gotHeader.Get("X-BAPI-SIGN"), "a GET request should sign its query string")
	// Bybit refuses a request whose timestamp, in milliseconds, falls outside its receive window
	sentAt, err := strconv.ParseInt(gotHeader.Get("X-BAPI-TIMESTAMP"), 10, 64)
	require.NoError(t, err, "the timestamp header must be an integer")
	assert.WithinRange(t, time.UnixMilli(sentAt), before, time.Now(), "the request should carry the current time in milliseconds")

	before = time.Now().Truncate(time.Millisecond)
	require.NoError(t, ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/v5/order/create", nil, map[string]string{"category": "spot"}, &result, defaultEPL), "SendAuthHTTPRequest must not error")
	sentAt, err = strconv.ParseInt(gotHeader.Get("X-BAPI-TIMESTAMP"), 10, 64)
	require.NoError(t, err, "the timestamp header must be an integer")
	assert.WithinRange(t, time.UnixMilli(sentAt), before, time.Now(), "a POST request should carry the current time in milliseconds")
	assert.JSONEq(t, `{"category":"spot"}`, gotBody, "a POST request should send its body as JSON")
	assert.Empty(t, gotQuery, "a POST request should not carry a query string")
	assert.Equal(t, "application/json", gotHeader.Get("Content-Type"), "a POST request should declare a JSON body")
	assert.Equal(t, sign(gotHeader.Get("X-BAPI-TIMESTAMP"), gotBody), gotHeader.Get("X-BAPI-SIGN"), "a POST request should sign its body")

	body = `{"retCode":0,"retMsg":"OK","retExtInfo":{},"time":1688639403423}`
	require.NoError(t, ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/v5/account/mmp-reset", nil, nil, nil, defaultEPL), "SendAuthHTTPRequest must not error without a result")
	assert.Equal(t, "{}", gotBody, "a POST request without a body should send an empty object")
	require.NoError(t, ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/v5/account/mmp-reset", url.Values{}, nil, nil, defaultEPL), "SendAuthHTTPRequest must not error with empty query parameters")
	assert.Equal(t, "{}", gotBody, "a POST request with empty query parameters should send an empty object")
	assert.Empty(t, gotQuery, "a POST request with empty query parameters should not carry a query string")
	ctx := t.Context()
	// A nil map, pointer or slice holds no body, as a nil interface does. Cases share ex, so they run in order
	for _, typedNil := range []any{map[string]any(nil), (*struct{ Coin string })(nil), []any(nil)} {
		t.Run(fmt.Sprintf("%T body", typedNil), func(t *testing.T) {
			require.NoErrorf(t, ex.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodPost, "/v5/account/mmp-reset", nil, typedNil, nil, defaultEPL), "SendAuthHTTPRequest must not error with a %T body", typedNil)
			assert.Equalf(t, "{}", gotBody, "a POST request with a %T body should send an empty object", typedNil)
			assert.NoErrorf(t, ex.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/v5/order/realtime", nil, typedNil, nil, defaultEPL), "SendAuthHTTPRequest should send a GET with a %T body", typedNil)
		})
	}

	require.NoError(t, ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/v5/card/reward/point/cashback/detail", url.Values{"bizTxnId": {"TXN20230101001"}}, nil, nil, defaultEPL), "SendAuthHTTPRequest must not error")
	assert.Equal(t, http.MethodPost, gotMethod, "a POST request with query parameters should keep its method")
	assert.Equal(t, "bizTxnId=TXN20230101001", gotQuery, "a POST request should carry its query parameters in the query string")
	assert.Empty(t, gotBody, "a POST request with query parameters should not carry a body")
	assert.Empty(t, gotHeader.Get("Content-Type"), "a POST request without a body should not declare one")
	assert.Equal(t, sign(gotHeader.Get("X-BAPI-TIMESTAMP"), ""), gotHeader.Get("X-BAPI-SIGN"), "a POST request with query parameters should sign its empty body")

	body = `{"retCode":0,"retMsg":"OK","result":{"list":[{"orderId":"1"}]},"retExtInfo":{"list":[{"code":0,"msg":"OK"}]},"time":1688639403423}`
	var envelope RestResponse
	require.NoError(t, ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/v5/order/create-batch", nil, nil, &envelope, defaultEPL), "SendAuthHTTPRequest must not error")
	exp := RestResponse{
		ReturnMessage:      "OK",
		Result:             json.RawMessage(`{"list":[{"orderId":"1"}]}`),
		ReturnExtendedInfo: json.RawMessage(`{"list":[{"code":0,"msg":"OK"}]}`),
		Time:               types.Time(time.UnixMilli(1688639403423)),
	}
	assert.Equal(t, exp, envelope, "a *RestResponse result should receive the whole envelope")
	gotMethod = ""
	err = ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/v5/order/create-batch", nil, nil, (*RestResponse)(nil), defaultEPL)
	assert.ErrorIs(t, err, common.ErrNilPointer, "SendAuthHTTPRequest should refuse a nil *RestResponse result")
	assert.Empty(t, gotMethod, "SendAuthHTTPRequest should send nothing for a result it could not fill")

	body = `{"retCode":110001,"retMsg":"Order does not exist","result":{},"retExtInfo":{},"time":1688639403423}`
	err = ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/v5/order/cancel", nil, nil, &result, defaultEPL)
	assert.ErrorIs(t, err, errAPIResponse, "SendAuthHTTPRequest should return an API error")
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "SendAuthHTTPRequest should map Order does not exist to ErrOrderNotFound")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "an authenticated request's API error should be an authentication failure")
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "the error must be an APIError")
	assert.Equal(t, int64(110001), apiErr.Code, "the APIError should keep the code")
	assert.Equal(t, "Order does not exist", apiErr.Message, "the APIError should keep the message")

	gotMethod = ""
	err = ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/v5/order/create", nil, unencodableBody{}, &result, defaultEPL)
	assert.ErrorIs(t, err, errBodyNotEncodable, "SendAuthHTTPRequest should return the body's encoding error")
	err = ex.SendAuthHTTPRequest(t.Context(), exchange.RestSwap, http.MethodGet, "/v5/order/realtime", nil, nil, &result, defaultEPL)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendAuthHTTPRequest should error for an unset URL key")
	assert.Empty(t, gotMethod, "SendAuthHTTPRequest should send nothing when it cannot encode the body or find the URL")

	ex.SetCredentials(&accounts.Credentials{})
	err = ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodGet, "/v5/order/realtime", nil, nil, &result, defaultEPL)
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "SendAuthHTTPRequest should require credentials")
}

func TestPinCredentials(t *testing.T) {
	t.Parallel()
	first, second := &accounts.Credentials{Key: "first", Secret: "secret"}, &accounts.Credentials{Key: "second", Secret: "secret"}

	t.Run("without credentials", func(t *testing.T) {
		t.Parallel()
		ex := newTransportTestExchange(t, func(http.ResponseWriter, *http.Request) {})
		ex.SetCredentials(&accounts.Credentials{})
		_, err := ex.pinCredentials(t.Context())
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "pinCredentials should require credentials")
	})

	t.Run("cancelled with the caller's context", func(t *testing.T) {
		t.Parallel()
		ex := newTransportTestExchange(t, func(http.ResponseWriter, *http.Request) {})
		ctx, cancel := context.WithCancel(t.Context())
		pinned, err := ex.pinCredentials(ctx)
		require.NoError(t, err, "pinCredentials must not error")
		cancel()
		assert.ErrorIs(t, pinned.Err(), context.Canceled, "cancelling the caller's context should cancel the pinned one")
	})

	// A call sends every signed request for the account it began with, and stores balances for it, though the exchange's
	// credentials, or those in the caller's context, change as the reply to its first request is written
	ok := func(result string) string { return `{"retCode":0,"result":` + result + `}` }
	const openOrder = `{"orderId":"1","symbol":"BTCUSDT","side":"Buy","orderType":"Limit","orderStatus":"New"}`
	option := currency.NewPairWithDelimiter("BTC", "26NOV24-92000-C", "-")
	orders := func() *order.MultiOrderRequest {
		return &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType}
	}
	for _, tc := range []struct {
		name      string
		replies   []string // To the signed requests, in order
		estimates bool     // The call answers without an account
		call      func(context.Context, *Exchange) error
	}{
		{name: "UpdateAccountBalances", replies: []string{ok(`{"list":[{"coin":[{"coin":"BTC","walletBalance":"0.5"}]}]}`)}, call: func(ctx context.Context, ex *Exchange) error {
			if _, err := ex.UpdateAccountBalances(ctx, asset.Spot); err != nil {
				return err
			}
			_, err := ex.Accounts.CurrencyBalances(first, asset.Spot)
			return err
		}},
		{name: "GetWithdrawalsHistory", replies: []string{ok(`{"rows":[{}],"nextPageCursor":"2"}`), ok(`{"rows":[{}]}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetWithdrawalsHistory(ctx, currency.BTC, asset.Spot)
			return err
		}},
		{name: "CancelOrder", replies: []string{`{"retCode":170213}`, `{"retCode":170213}`, ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			return ex.CancelOrder(ctx, &order.Cancel{AssetType: asset.Spot, Pair: currency.NewBTCUSDT(), ClientOrderID: "a", Type: order.Stop})
		}},
		{name: "CancelAllOrders of spot", replies: slices.Repeat([]string{ok(`{"success":"1"}`)}, len(spotOrderFilters)), call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.Spot, Pair: currency.NewBTCUSDT()})
			return err
		}},
		{name: "CancelAllOrders of futures", replies: []string{ok(`{"success":"1","list":[{"orderId":"1"}` + strings.Repeat(`,{"orderId":"1"}`, cancelAllLimit-1) + `]}`), ok(`{"success":"1"}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.USDTMarginedFutures})
			return err
		}},
		{name: "GetOrderInfo", replies: []string{ok(`{}`), ok(`{}`), ok(`{"list":[` + openOrder + `]}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetOrderInfo(ctx, "1", currency.NewBTCUSDT(), asset.Spot)
			return err
		}},
		{name: "GetActiveOrders", replies: []string{ok(`{"list":[` + openOrder + `],"nextPageCursor":"2"}`), ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetActiveOrders(ctx, orders())
			return err
		}},
		{name: "GetOrderHistory", replies: []string{ok(`{"list":[` + openOrder + `],"nextPageCursor":"2"}`), ok(`{}`), ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetOrderHistory(ctx, orders())
			return err
		}},
		{name: "GetFeeByType", estimates: true, replies: []string{ok(`{"list":[{"baseCoin":"BTC","takerFeeRate":"0.0003"}]}`), ok(`{"vipLevel":"PRO-5"}`)}, call: func(ctx context.Context, ex *Exchange) error {
			if err := ex.CurrencyPairs.StorePairs(asset.Options, currency.Pairs{option}, false); err != nil {
				return err
			}
			_, err := ex.GetFeeByType(ctx, &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: option, Amount: 1, PurchasePrice: 1})
			return err
		}},
		{name: "SetLeverage of the buy side", replies: []string{ok(`{}`), ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			return ex.SetLeverage(ctx, asset.USDTMarginedFutures, currency.NewBTCUSDT(), margin.Isolated, 5, order.Buy)
		}},
		{name: "SetLeverage of the sell side", replies: []string{ok(`{}`), ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			return ex.SetLeverage(ctx, asset.USDTMarginedFutures, currency.NewBTCUSDT(), margin.Isolated, 5, order.Sell)
		}},
		// The rest send one signed request, and TestRequestMethods leaves them out
		{name: "SubmitOrder", replies: []string{ok(`{"orderId":"1"}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SubmitOrder(ctx, &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: currency.NewBTCUSDT(), Side: order.Buy, Type: order.Limit, Price: 80000, Amount: 1})
			return err
		}},
		{name: "ModifyOrder", replies: []string{ok(`{"orderId":"1"}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ModifyOrder(ctx, &order.Modify{Exchange: ex.Name, OrderID: "1", AssetType: asset.Spot, Pair: currency.NewBTCUSDT(), Price: 79000})
			return err
		}},
		{name: "CancelBatchOrders", replies: []string{`{"retCode":0,"result":{"list":[{"orderId":"1"}]},"retExtInfo":{"list":[{"code":0}]}}`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelBatchOrders(ctx, []order.Cancel{{OrderID: "1", AssetType: asset.USDTMarginedFutures, Pair: currency.NewBTCUSDT()}})
			return err
		}},
		{name: "GetDepositAddress", replies: []string{ok(`{"chains":[{"chain":"BTC"}]}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetDepositAddress(ctx, currency.BTC, "", "BTC")
			return err
		}},
		{name: "GetAvailableTransferChains", replies: []string{ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetAvailableTransferChains(ctx, currency.BTC)
			return err
		}},
		{name: "WithdrawCryptocurrencyFunds", replies: []string{ok(`{"id":"1"}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.WithdrawCryptocurrencyFunds(ctx, &withdraw.Request{Exchange: ex.Name, Type: withdraw.Crypto, Currency: currency.BTC, Amount: 1, Crypto: withdraw.CryptoRequest{Chain: "BTC", Address: core.BitcoinDonationAddress}})
			return err
		}},
		{name: "ValidateAPICredentials", replies: []string{ok(`{"list":[{}]}`)}, call: func(ctx context.Context, ex *Exchange) error {
			return ex.ValidateAPICredentials(ctx, asset.Spot)
		}},
		{name: "AddLiquidity", replies: []string{ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AddLiquidity(ctx, &AddLiquidityRequest{ProductID: "36", OrderLinkID: "lm-001", QuoteAmount: 200, QuoteAccountType: "FUND"})
			return err
		}},
		{name: "ExecuteWeb3LPStake", replies: []string{ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ExecuteWeb3LPStake(ctx, &Web3LPStakeRequest{PoolAddress: web3PoolAddress, PayTokenAmount: 1000, PayTokenCode: "CEX_1", RangeUpper: 2000, RangeLower: 1800})
			return err
		}},
		{name: "GetFileUploadSign", replies: []string{ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetFileUploadSign(ctx, &FileUploadSignRequest{FileType: "fiat-pdf", FileMD5: "1B2M2Y8AsgTpgAmY7PhCfg==", FileName: "empty.pdf", FileMimeType: "application/pdf"})
			return err
		}},
		{name: "GetLiquidityMiningOrderInfo", replies: []string{ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetLiquidityMiningOrderInfo(ctx, &LiquidityMiningOrderInfoRequest{})
			return err
		}},
		{name: "PlaceRealWorldAssetOrder", replies: []string{ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceRealWorldAssetOrder(ctx, &PlaceRealWorldAssetOrderRequest{ProductID: 3, OrderType: "Stake", Coin: currency.USDC, OrderLinkID: "my-stake-001", StakeAmount: 500})
			return err
		}},
		{name: "RequestQuote", replies: []string{ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.RequestQuote(ctx, &RequestQuoteRequest{AccountType: "eb_convert_uta", FromCoin: currency.XRP, ToCoin: currency.USDT, RequestAmount: 1})
			return err
		}},
		{name: "UploadP2PChatFile", replies: []string{ok(`{}`)}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.UploadP2PChatFile(ctx, "proof.png", p2pTestPNG)
			return err
		}},
	} {
		for _, own := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, exchange's own account %t", tc.name, own), func(t *testing.T) {
				t.Parallel()
				store := new(accounts.ContextCredentialsStore)
				store.Load(first)
				var mu sync.Mutex
				var signed []string
				var ex *Exchange
				ex = newTransportTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					// The option's ticker is the one request that is not signed
					reply := ok(`{"list":[{"indexPrice":"80000"}]}`)
					if key := r.Header.Get("X-BAPI-API-KEY"); key != "" {
						mu.Lock()
						signed = append(signed, key)
						reply = `{"retCode":10001,"retMsg":"a signed request too many"}`
						if n := len(signed); n <= len(tc.replies) {
							reply = tc.replies[n-1]
						}
						mu.Unlock()
						ex.SetCredentials(second)
						store.Load(second)
					}
					_, err := fmt.Fprint(w, reply)
					assert.NoError(t, err, "writing the reply should not error")
				})
				require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
				ctx := t.Context()
				if own {
					ex.SetCredentials(first)
				} else {
					ex.SetCredentials(second)
					ctx = context.WithValue(ctx, accounts.ContextCredentialsFlag, store)
				}
				require.NoError(t, tc.call(ctx, ex), "the call must not error")
				mu.Lock()
				defer mu.Unlock()
				assert.Equal(t, slices.Repeat([]string{"first"}, len(tc.replies)), signed, "every signed request should be for the account the call began with")
			})
		}
		t.Run(tc.name+" without an account", func(t *testing.T) {
			t.Parallel()
			ex := newTransportTestExchange(t, func(http.ResponseWriter, *http.Request) {
				assert.Fail(t, "no request should be sent without an account")
			})
			ex.SetCredentials(&accounts.Credentials{})
			err := tc.call(t.Context(), ex)
			if tc.estimates {
				assert.NoError(t, err, "the call should answer without an account")
				return
			}
			assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "the call should require an account")
		})
	}
}

var errRequestItem = errors.New("request item cannot be built")

func TestSendRequest(t *testing.T) {
	t.Parallel()
	// serve returns an exchange whose server answers every request with status and body, and a builder of requests
	// to that server
	serve := func(t *testing.T, status int, body string) (*Exchange, func() (*request.Item, error)) {
		t.Helper()
		ex := newTransportTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, err := fmt.Fprint(w, body)
			assert.NoError(t, err, "writing the response should not error")
		})
		endpoint, err := ex.API.Endpoints.GetURL(exchange.RestSpot)
		require.NoError(t, err, "GetURL must not error")
		return ex, func() (*request.Item, error) {
			return &request.Item{Method: http.MethodGet, Path: endpoint + "/v5/market/time"}, nil
		}
	}

	t.Run("result", func(t *testing.T) {
		t.Parallel()
		ex, newItem := serve(t, http.StatusOK, `{"retCode":0,"retMsg":"OK","result":{"timeSecond":"1688639403","timeNano":"1688639403423213947"},"retExtInfo":{},"time":1688639403423}`)
		var result *ServerTimeResponse
		require.NoError(t, ex.sendRequest(t.Context(), defaultEPL, request.UnauthenticatedRequest, &result, newItem), "sendRequest must not error")
		exp := &ServerTimeResponse{
			TimeSecond: types.Time(time.Unix(1688639403, 0)),
			TimeNano:   types.Time(time.Unix(0, 1688639403423213947)),
		}
		assert.Equal(t, exp, result, "sendRequest should decode the envelope's result")
	})

	t.Run("no nonce lock", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		for _, tc := range []struct {
			name string
			auth request.AuthType
		}{
			{"unauthenticated", request.UnauthenticatedRequest},
			{"authenticated", request.AuthenticatedRequest},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, newItem := serve(t, http.StatusOK, `{"retCode":0,"retMsg":"OK","result":{"timeSecond":"1688639403","timeNano":"1688639403423213947"},"retExtInfo":{},"time":1688639403423}`)
				var sent *request.Item
				var result *ServerTimeResponse
				require.NoErrorf(t, ex.sendRequest(ctx, defaultEPL, tc.auth, &result, func() (*request.Item, error) {
					item, err := newItem()
					sent = item
					return item, err
				}), "sendRequest must not error for auth type %d", tc.auth)
				require.NotNilf(t, sent, "sendRequest must build its request for auth type %d", tc.auth)
				assert.Truef(t, sent.NonceEnabled, "sendRequest should not queue a request of auth type %d for the requester's nonce lock, which would move it past its booked send time", tc.auth)
			})
		}
	})

	t.Run("nil result", func(t *testing.T) {
		t.Parallel()
		var sent atomic.Bool
		ex := newTransportTestExchange(t, func(http.ResponseWriter, *http.Request) { sent.Store(true) })
		endpoint, err := ex.API.Endpoints.GetURL(exchange.RestSpot)
		require.NoError(t, err, "GetURL must not error")
		ctx := t.Context()
		// Cases share ex and the sent flag checked after them, so they run in order
		for _, result := range []any{(*ServerTimeResponse)(nil), (**ServerTimeResponse)(nil), (*RestResponse)(nil), map[string]any(nil), []any(nil)} {
			t.Run(fmt.Sprintf("%T", result), func(t *testing.T) {
				err := ex.sendRequest(ctx, defaultEPL, request.UnauthenticatedRequest, result, func() (*request.Item, error) {
					return &request.Item{Method: http.MethodGet, Path: endpoint + "/v5/market/time"}, nil
				})
				assert.ErrorIsf(t, err, common.ErrNilPointer, "sendRequest should refuse a nil %T result", result)
			})
		}
		assert.False(t, sent.Load(), "sendRequest should send nothing for a result it could not decode into")
	})

	t.Run("whole envelope", func(t *testing.T) {
		t.Parallel()
		ex, newItem := serve(t, http.StatusOK, `{"retCode":0,"retMsg":"OK","result":{"list":[{"orderId":"1"}]},"retExtInfo":{"list":[{"code":0,"msg":"OK"}]},"time":1688639403423}`)
		var result RestResponse
		require.NoError(t, ex.sendRequest(t.Context(), defaultEPL, request.AuthenticatedRequest, &result, newItem), "sendRequest must not error")
		exp := RestResponse{
			ReturnMessage:      "OK",
			Result:             json.RawMessage(`{"list":[{"orderId":"1"}]}`),
			ReturnExtendedInfo: json.RawMessage(`{"list":[{"code":0,"msg":"OK"}]}`),
			Time:               types.Time(time.UnixMilli(1688639403423)),
		}
		assert.Equal(t, exp, result, "sendRequest should give a *RestResponse result the whole envelope")
	})

	t.Run("no result wanted", func(t *testing.T) {
		t.Parallel()
		ex, newItem := serve(t, http.StatusOK, `{"retCode":0,"retMsg":"OK","result":{},"retExtInfo":{},"time":1688639403423}`)
		assert.NoError(t, ex.sendRequest(t.Context(), defaultEPL, request.AuthenticatedRequest, nil, newItem), "sendRequest should not error without a result")
	})

	for _, tc := range []struct {
		name, body string
	}{
		{name: "null result", body: `{"retCode":0,"retMsg":"OK","result":null,"retExtInfo":{},"time":1688639403423}`},
		{name: "missing result", body: `{"retCode":0,"retMsg":"OK","retExtInfo":{},"time":1688639403423}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, newItem := serve(t, http.StatusOK, tc.body)
			var result *ServerTimeResponse
			err := ex.sendRequest(t.Context(), defaultEPL, request.UnauthenticatedRequest, &result, newItem)
			assert.ErrorIs(t, err, common.ErrNoResponse, "sendRequest should reject a response without a result")
		})
	}

	t.Run("result of the wrong type", func(t *testing.T) {
		t.Parallel()
		ex, newItem := serve(t, http.StatusOK, `{"retCode":0,"retMsg":"OK","result":"maintenance","retExtInfo":{},"time":1688639403423}`)
		var result *ServerTimeResponse
		err := ex.sendRequest(t.Context(), defaultEPL, request.UnauthenticatedRequest, &result, newItem)
		// The decoding error's type depends on the JSON backend, standard library or Sonic, so only its presence is checked
		assert.Error(t, err, "sendRequest should return the result's decoding error")
	})

	t.Run("public API error", func(t *testing.T) {
		t.Parallel()
		ex, newItem := serve(t, http.StatusOK, `{"retCode":10001,"retMsg":"params error","result":{},"retExtInfo":{},"time":1688639403423}`)
		err := ex.sendRequest(t.Context(), defaultEPL, request.UnauthenticatedRequest, nil, newItem)
		assert.ErrorIs(t, err, errAPIResponse, "sendRequest should return the API error")
		assert.NotErrorIs(t, err, request.ErrAuthRequestFailed, "a public request's API error should not be an authentication failure")
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "the error must be an APIError")
		assert.Equal(t, &APIError{Code: 10001, Message: "params error", ExtendedInfo: json.RawMessage(`{}`), Result: json.RawMessage(`{}`)}, apiErr, "the APIError should keep the code, message, details and result")
	})

	t.Run("P2P API error", func(t *testing.T) {
		t.Parallel()
		ex, newItem := serve(t, http.StatusOK, `{"ret_code":912100005,"ret_msg":"item not exist","result":null,"ext_code":"","ext_info":{},"time_now":"1741589049.123456"}`)
		err := ex.sendRequest(t.Context(), defaultEPL, request.AuthenticatedRequest, nil, newItem)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "the error must be an APIError")
		assert.Equal(t, int64(912100005), apiErr.Code, "the APIError should keep the code")
		assert.Equal(t, "item not exist", apiErr.Message, "the APIError should keep the message")
	})

	t.Run("signed API error", func(t *testing.T) {
		t.Parallel()
		ex, newItem := serve(t, http.StatusOK, `{"retCode":10004,"retMsg":"error sign!","result":{},"retExtInfo":{},"time":1688639403423}`)
		err := ex.sendRequest(t.Context(), defaultEPL, request.AuthenticatedRequest, nil, newItem)
		assert.ErrorIs(t, err, errAPIResponse, "sendRequest should return the API error")
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "a signed request's API error should be an authentication failure")
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "the error must be an APIError")
		assert.Equal(t, int64(10004), apiErr.Code, "the APIError should keep the code")
	})

	t.Run("API error with an error status", func(t *testing.T) {
		t.Parallel()
		ex, newItem := serve(t, http.StatusUnauthorized, `{"retCode":10003,"retMsg":"API key is invalid.","result":{},"retExtInfo":{},"time":1688639403423}`)
		err := ex.sendRequest(t.Context(), defaultEPL, request.AuthenticatedRequest, nil, newItem)
		assert.ErrorIs(t, err, errAPIResponse, "sendRequest should return the API error")
		assert.ErrorIs(t, err, request.ErrBadStatus, "sendRequest should keep the HTTP status error")
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "a signed request's error should be an authentication failure")
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "the error must be an APIError")
		assert.Equal(t, int64(10003), apiErr.Code, "the APIError should keep the code")
	})

	t.Run("error status without an envelope", func(t *testing.T) {
		t.Parallel()
		ex, newItem := serve(t, http.StatusForbidden, "403 Forbidden")
		err := ex.sendRequest(t.Context(), defaultEPL, request.UnauthenticatedRequest, nil, newItem)
		assert.ErrorIs(t, err, request.ErrBadStatus, "sendRequest should return the HTTP status error")
		assert.NotErrorIs(t, err, errAPIResponse, "sendRequest should not report an API error the response does not carry")
	})

	t.Run("request cannot be built", func(t *testing.T) {
		t.Parallel()
		ex := newTransportTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "sendRequest should not send a request it cannot build")
		})
		err := ex.sendRequest(t.Context(), defaultEPL, request.UnauthenticatedRequest, nil, func() (*request.Item, error) {
			return nil, errRequestItem
		})
		assert.ErrorIs(t, err, errRequestItem, "sendRequest should return the request builder's error")
	})
}

func TestRetryPolicy(t *testing.T) {
	t.Parallel()
	// The HTTP client names a request's method in the errors it returns
	failed := func(op string, err error) error {
		return &url.Error{Op: op, URL: bybitAPIURL + "/v5/order/create", Err: err}
	}
	post, get := &http.Request{Method: http.MethodPost}, &http.Request{Method: http.MethodGet}
	for _, tc := range []struct {
		name  string
		resp  *http.Response
		err   error
		retry bool
		// errReturned is whether the policy returns the error it was given
		errReturned bool
	}{
		// Bybit may have applied a POST that timed out
		{name: "POST timeout", err: failed("Post", context.DeadlineExceeded)},
		{name: "POST timeout with the method upper case", err: failed(http.MethodPost, context.DeadlineExceeded)},
		{name: "GET timeout", err: failed("Get", context.DeadlineExceeded), retry: true},
		{name: "POST error that is not a timeout", err: failed("Post", io.ErrUnexpectedEOF), errReturned: true},
		{name: "GET error that is not a timeout", err: failed("Get", io.ErrUnexpectedEOF), errReturned: true},
		// A POST that Bybit turns away with 429 or Retry-After was not applied
		{name: "POST rate limited", resp: &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Request: post}, retry: true},
		{name: "POST told to retry after", resp: &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": {"1"}}, Request: post}, retry: true},
		{name: "GET rate limited", resp: &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Request: get}, retry: true},
		{name: "POST answered", resp: &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: post}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			retry, err := retryPolicy(tc.resp, tc.err)
			assert.Equal(t, tc.retry, retry, "retryPolicy should decide whether to retry")
			if tc.errReturned {
				assert.ErrorIs(t, err, tc.err, "retryPolicy should return the request's error")
				return
			}
			assert.NoError(t, err, "retryPolicy should not error")
		})
	}
}

func TestRestResponseAPIError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		resp RestResponse
		exp  error
	}{
		{name: "success", resp: RestResponse{ReturnMessage: "OK"}},
		{name: "negative code", resp: RestResponse{ReturnCode: -1, ReturnMessage: "request expired"}, exp: &APIError{Code: -1, Message: "request expired"}},
		{name: "camel case", resp: RestResponse{ReturnCode: 10001, ReturnMessage: "params error", Result: json.RawMessage(`{}`), ReturnExtendedInfo: json.RawMessage(`{}`)}, exp: &APIError{Code: 10001, Message: "params error", ExtendedInfo: json.RawMessage(`{}`), Result: json.RawMessage(`{}`)}},
		{name: "snake case", resp: RestResponse{SnakeReturnCode: 912100005, SnakeReturnMessage: "item not exist"}, exp: &APIError{Code: 912100005, Message: "item not exist"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.resp.apiError(), "apiError should return the envelope's error")
		})
	}
}

func TestAPIErrorError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		err    *APIError
		expect string
	}{
		{name: "mapped code", err: &APIError{Code: 110001, Message: "Order does not exist", ExtendedInfo: json.RawMessage(`{"list":[{"code":110001,"msg":"Order does not exist"}]}`)}, expect: `bybit API error: order not found: code 110001 msg Order does not exist retExtInfo {"list":[{"code":110001,"msg":"Order does not exist"}]}`},
		{name: "unmapped code with details", err: &APIError{Code: 10001, Message: "params error", ExtendedInfo: json.RawMessage(`{"list":[{"code":10001,"msg":"params error"}]}`)}, expect: `bybit API error: code 10001 msg params error retExtInfo {"list":[{"code":10001,"msg":"params error"}]}`},
		{name: "empty details", err: &APIError{Code: 10001, Message: "params error", ExtendedInfo: json.RawMessage(`{}`)}, expect: "bybit API error: code 10001 msg params error"},
		{name: "details sent as an empty string", err: &APIError{Code: 10001, Message: "params error", ExtendedInfo: json.RawMessage(`""`)}, expect: "bybit API error: code 10001 msg params error"},
		{name: "details sent as null", err: &APIError{Code: 10001, Message: "params error", ExtendedInfo: json.RawMessage("null")}, expect: "bybit API error: code 10001 msg params error"},
		{name: "no details", err: &APIError{Code: 10001, Message: "params error", ExtendedInfo: json.RawMessage("")}, expect: "bybit API error: code 10001 msg params error"},
		{name: "details of one character", err: &APIError{Code: 10001, Message: "params error", ExtendedInfo: json.RawMessage("0")}, expect: "bybit API error: code 10001 msg params error retExtInfo 0"},
		{name: "a result without details", err: &APIError{Code: 3400045, Message: "Set margin mode failed", Result: json.RawMessage(`{"reasons":[{"reasonCode":"3400000","reasonMsg":"Equity needs to be equal to or greater than 1000 USDC"}]}`)}, expect: "bybit API error: code 3400045 msg Set margin mode failed"},
		{name: "negative code", err: &APIError{Code: -1, Message: "params error"}, expect: "bybit API error: code -1 msg params error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expect, tc.err.Error(), "Error should name any mapped error, the code and message, and any details")
		})
	}
}

func TestAPIErrorUnwrap(t *testing.T) {
	t.Parallel()
	t.Run("mapped code", func(t *testing.T) {
		t.Parallel()
		err := &APIError{Code: 110001, Message: "Order does not exist", ExtendedInfo: json.RawMessage(`{"list":[{"code":110001,"msg":"Order does not exist"}]}`)}
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "a mapped code should unwrap to its package error")
		assert.ErrorIs(t, err, errAPIResponse, "every APIError should unwrap to errAPIResponse")
	})

	t.Run("unmapped code", func(t *testing.T) {
		t.Parallel()
		err := &APIError{Code: 10001, Message: "params error", ExtendedInfo: json.RawMessage(`{}`)}
		assert.Equal(t, []error{errAPIResponse}, err.Unwrap(), "an unmapped code should unwrap to errAPIResponse only")
		assert.NotErrorIs(t, err, order.ErrOrderNotFound, "an unmapped code should not unwrap to a package error")
	})

	mapped := map[int64]error{110001: order.ErrOrderNotFound, 170213: order.ErrOrderNotFound, 170121: currency.ErrPairNotFound}
	require.Len(t, errorCodeToErrorMap, len(mapped), "every mapped code must have its package error listed here")
	for code, exp := range mapped {
		t.Run(strconv.FormatInt(code, 10), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, []error{errAPIResponse, exp}, (&APIError{Code: code}).Unwrap(), "Unwrap should return errAPIResponse and the package error for the code")
		})
	}
}

func TestDecodeErrorResult(t *testing.T) {
	t.Parallel()
	failure := &APIError{
		Code: 3400045, Message: "Set margin mode failed",
		Result: json.RawMessage(`{"reasons":[{"reasonCode":"3400000","reasonMsg":"Equity needs to be equal to or greater than 1000 USDC"}]}`),
	}
	for _, tc := range []struct {
		name string
		err  error
		exp  *SetMarginModeResponse
	}{
		{name: "no error"},
		{name: "not an API error", err: errRequestItem},
		{name: "API error without a result", err: &APIError{Code: 10001, Message: "params error"}},
		{name: "API error with a null result", err: &APIError{Code: 10001, Message: "params error", Result: json.RawMessage(`null`)}},
		{
			name: "wrapped API error with a result",
			err:  fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, failure),
			exp:  &SetMarginModeResponse{Reasons: []SetMarginModeReason{{ReasonCode: "3400000", ReasonMessage: "Equity needs to be equal to or greater than 1000 USDC"}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var result *SetMarginModeResponse
			assert.Equal(t, tc.err, decodeErrorResult(tc.err, &result), "decodeErrorResult should return the error unchanged")
			assert.Equal(t, tc.exp, result, "decodeErrorResult should decode the result the API error carries")
		})
	}

	t.Run("undecodable result", func(t *testing.T) {
		t.Parallel()
		apiErr := &APIError{Code: 3400045, Message: "Set margin mode failed", Result: json.RawMessage(`{"reasons":"none"}`)}
		var result *SetMarginModeResponse
		err := decodeErrorResult(apiErr, &result)
		assert.ErrorIs(t, err, apiErr, "decodeErrorResult should keep the API error")
		// The decoding error's type depends on the JSON backend, standard library or Sonic, so only its context is checked
		assert.ErrorContains(t, err, "decoding its result", "decodeErrorResult should add the result's decoding error")
	})
}
