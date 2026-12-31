package mexc

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mock"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// Please supply your own keys here to do authenticated endpoint testing
//
// canManipulateRealOrders lets live tests with credentials change the account they act for, for example by placing,
// amending and cancelling orders, changing positions, leverage and margin settings, managing sub-accounts and
// self-trade prevention groups, and moving and withdrawing funds; the tests managing API keys also need
// canManipulateAPIEndpoints. The cancel-all tests cancel the account's open spot orders on BTCUSDT and on every symbol,
// and its open futures, plan and take-profit and stop-loss orders on BTC_USDT. The tests cancelling orders by ID name
// IDs assumed unused, for MEXC to refuse, and could cancel an active order of the account's with one of them: spot
// orders 1 and 987654 on BTCUSDT; futures orders 1000 to 1049, 101716841474621953, 108886241042563584 and
// 739106551624717312, and those with external IDs ext_11 and gct-1 on BTC_USDT; plan orders 1 on BTC_USDT and 2 on
// ETH_USDT; take-profit and stop-loss orders 1 on BTC_USDT and 2 on ETH_USDT; and trailing order 739628779353703936 on
// DOGE_USDT. The tests amending futures order 739204819784386560 skip while it is unfinished, and those amending plan
// order 739206374277809664, take-profit and stop-loss order 357859177 and trailing order 739628779353703936 skip while
// any order of their kind is open
const (
	apiKey                    = ""
	apiSecret                 = ""
	canManipulateRealOrders   = false
	canManipulateAPIEndpoints = false
	// marketMakerAccount is for a market maker account, the only accounts MEXC serves batch futures orders and
	// self-trade prevention groups to
	marketMakerAccount = false
	// liveSubAccount names a sub-account of a master test account, as MEXC serves a sub-account's futures leverage and
	// position mode only to its master account
	liveSubAccount = ""
)

var (
	e *Exchange

	assetsAndErrors = map[asset.Item]error{
		asset.Spot:    nil,
		asset.Futures: nil,
		asset.Options: asset.ErrNotSupported,
	}

	spotTradablePair currency.Pair

	futuresTradablePair = currency.NewPairWithDelimiter("BTC", "USDT", currency.UnderscoreDelimiter)
	futuresInversePair  = currency.NewPairWithDelimiter("BTC", "USD", currency.UnderscoreDelimiter)

	// unformattedPair is BTC/USDT in neither the form of a spot symbol nor that of a futures one
	unformattedPair = currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter)
)

// recentWindow returns a query window that stays inside the history endpoints' limits. Several of
// them accept only recent data - "Only 7 day's data can be queried", "The start time must be within
// 90 days from now", "Exceeded the queryable time range" - so a window pinned to a fixed date works
// when it is written and fails once that date has aged out.
// It stays short as well as recent, because the same window feeds the candle and trade endpoints,
// where a multi-day span would ask for more bars than a single response carries.
//
// Under the mock the window is the recorded one instead: mock responses are matched on the full
// request URL, so a moving window matches nothing.
func recentWindow() (start, end time.Time) {
	if mockTests {
		return time.UnixMilli(1767204283384), time.UnixMilli(1767204403384)
	}
	now := time.Now()
	return now.Add(-2 * time.Hour), now.Add(-time.Hour)
}

// skipIfAccountCannot skips when the exchange refused because of what the account is rather than
// what the code sent. Broker endpoints need a broker account, sub-account endpoints need
// sub-accounts to exist, and a lookup by a made-up id finds no record - none of which a plain spot
// key can satisfy. Skipping names the reason; passing would claim a coverage that never happened.
func skipIfAccountCannot(tb testing.TB, err error) {
	tb.Helper()
	if err == nil {
		return
	}
	for _, refusal := range []string{
		"No permission to access the endpoint",
		"subAccount not exist",
		"Record does not exist",
	} {
		if strings.Contains(err.Error(), refusal) {
			tb.Skipf("this account cannot exercise the endpoint: %s", refusal)
		}
	}
}

func (e *Exchange) setEnabledPairs(spotTradablePair currency.Pair) error {
	if err := e.CurrencyPairs.StorePairs(asset.Spot, []currency.Pair{spotTradablePair}, false); err != nil {
		return err
	}
	if err := e.CurrencyPairs.StorePairs(asset.Spot, []currency.Pair{spotTradablePair}, true); err != nil {
		return err
	}
	futuresPairs := currency.Pairs{futuresTradablePair, futuresInversePair}
	if err := e.CurrencyPairs.StorePairs(asset.Futures, futuresPairs, false); err != nil {
		return err
	}
	return e.CurrencyPairs.StorePairs(asset.Futures, futuresPairs, true)
}

var testExchanges atomic.Uint64

// testExchangeName returns a name for an exchange of the test's own. The tickers, books and order limits an exchange
// stores are kept by its name for the life of the test binary, so the name is numbered as well as the test's, or a run
// with -count could pass on what the last run stored
func testExchangeName(t *testing.T) string {
	t.Helper()
	return t.Name() + "#" + strconv.FormatUint(testExchanges.Add(1), 10)
}

// newIsolatedTestExchange returns an exchange of the test's own, serving the recorded responses under the mock
func newIsolatedTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = testExchangeName(t)
	if mockTests {
		require.NoError(t, testexch.MockHTTPInstance(ex), "MockHTTPInstance must not error")
	}
	require.NoError(t, ex.setEnabledPairs(spotTradablePair), "setEnabledPairs must not error")
	return ex
}

// futuresInverseCandles returns the recorded hourly BTC_USD candles of futuresWindow as the wrapper maps them
func futuresInverseCandles() *kline.Item {
	return &kline.Item{
		Exchange: "MEXC",
		Pair:     futuresInversePair,
		Asset:    asset.Futures,
		Interval: kline.OneHour,
		Candles: []kline.Candle{
			{Time: time.Unix(1792800000, 0), Open: 81056.1, High: 81079.9, Low: 80477.2, Close: 80493, Volume: 6.476927305570522},
			{Time: time.Unix(1792803600, 0), Open: 80493, High: 80840.1, Low: 80488.6, Close: 80803.1, Volume: 2.661336822224324},
			{Time: time.Unix(1792807200, 0), Open: 80803.1, High: 80866.3, Low: 80720, Close: 80866.3, Volume: 2.377179236252418},
			{Time: time.Unix(1792810800, 0), Open: 80866.3, High: 80960.1, Low: 80722.5, Close: 80845.5, Volume: 4.291749117604468},
			{Time: time.Unix(1792814400, 0), Open: 80845.5, High: 80963.5, Low: 80719.5, Close: 80755.5, Volume: 2.006685669693846},
			{Time: time.Unix(1792818000, 0), Open: 80755.5, High: 80761.5, Low: 80598, Close: 80633.4, Volume: 2.8458177805402807},
		},
	}
}

// eachRiskManagementFieldAlone returns risk management settings with one field of one setting set, keyed by the
// setting and the field, so that a check of only some of the fields fails a case
func eachRiskManagementFieldAlone() map[string]order.RiskManagementModes {
	settings := make(map[string]order.RiskManagementModes)
	for setting, set := range map[string]func(*order.RiskManagementModes, order.RiskManagement){
		"take-profit": func(m *order.RiskManagementModes, r order.RiskManagement) { m.TakeProfit = r },
		"stop-loss":   func(m *order.RiskManagementModes, r order.RiskManagement) { m.StopLoss = r },
		"stop entry":  func(m *order.RiskManagementModes, r order.RiskManagement) { m.StopEntry = r },
	} {
		for field, r := range map[string]order.RiskManagement{
			"enabled":            {Enabled: true},
			"trigger price type": {TriggerPriceType: order.MarkPrice},
			"price":              {Price: 44000},
			"limit price":        {LimitPrice: 43900},
			"order type":         {OrderType: order.Limit},
		} {
			var m order.RiskManagementModes
			set(&m, r)
			settings[setting+" "+field+" alone"] = m
		}
	}
	return settings
}

// eachOrderKind returns an order of each side, order type and time in force SubmitOrder takes, keyed by its kind, so
// that a check skipping some of them fails a case
func eachOrderKind() map[string]order.Submit {
	kinds := make(map[string]order.Submit)
	for sideName, side := range map[string]order.Side{"buy": order.Buy, "sell": order.Sell, "bid": order.Bid, "ask": order.Ask, "long": order.Long, "short": order.Short} {
		for tifName, tif := range map[string]order.TimeInForce{
			"":                               order.UnknownTIF,
			"good-till-cancelled ":           order.GoodTillCancel,
			"post-only ":                     order.PostOnly,
			"good-till-cancelled post-only ": order.GoodTillCancel | order.PostOnly,
			"immediate-or-cancel ":           order.ImmediateOrCancel,
			"fill-or-kill ":                  order.FillOrKill,
		} {
			kinds[tifName+"limit "+sideName] = order.Submit{Side: side, Type: order.Limit, TimeInForce: tif, Price: 45000, Amount: 1}
		}
		for tifName, tif := range map[string]order.TimeInForce{"": order.UnknownTIF, "good-till-cancelled ": order.GoodTillCancel, "immediate-or-cancel ": order.ImmediateOrCancel} {
			kinds[tifName+"market "+sideName] = order.Submit{Side: side, Type: order.Market, TimeInForce: tif, Amount: 1}
		}
	}
	return kinds
}

// eachSideAndTypeAlone returns cancellations naming one side or one order type, each but the unknown and any ones, of
// the pair and of every pair, keyed by the side or type and the pairs, so that a check of only some of them fails a case
func eachSideAndTypeAlone(pair currency.Pair) map[string]order.Cancel {
	cancellations := make(map[string]order.Cancel)
	add := func(name string, c order.Cancel) {
		c.Pair = pair
		cancellations[name+" orders"] = c
		c.Pair = currency.EMPTYPAIR
		cancellations[name+" orders of every pair"] = c
	}
	for side := order.Buy; side <= order.MissingData; side <<= 1 {
		if side != order.AnySide {
			add(side.String(), order.Cancel{Side: side})
		}
	}
	for oType := order.Limit; oType <= order.MarketMakerProtection; oType <<= 1 {
		if oType != order.AnyType {
			add(oType.String(), order.Cancel{Type: oType})
		}
	}
	for _, oType := range []order.Type{order.StopLimit, order.StopMarket, order.TakeProfitMarket, order.TakeProfitLimit, order.TrailingStopLimit, order.Bracket} {
		add(oType.String(), order.Cancel{Type: oType})
	}
	return cancellations
}

// eachNamingAnOrder returns cancellations naming an order by its ID, its client order ID or both, of the pair and of
// every pair, alone and with other fields set, so that an ID check another field turns off fails a case
func eachNamingAnOrder(pair currency.Pair) map[string]order.Cancel {
	cancellations := make(map[string]order.Cancel)
	add := func(name string, c order.Cancel) {
		for ids, named := range map[string][2]string{
			"order ID":          {"77", ""},
			"lettered order ID": {"C02__728298455591530497024", ""}, // MEXC's spot IDs can have letters
			"client order ID":   {"", "mine"},
			"both IDs":          {"77", "mine"},
		} {
			c.OrderID, c.ClientOrderID = named[0], named[1]
			c.Pair = pair
			cancellations[ids+name] = c
			c.Pair = currency.EMPTYPAIR
			cancellations[ids+name+", no pair"] = c
		}
	}
	add("", order.Cancel{})
	add(", any side", order.Cancel{Side: order.AnySide})
	add(", any type", order.Cancel{Type: order.AnyType})
	add(" of a limit buy", order.Cancel{Side: order.Buy, Type: order.Limit})
	add(" of a cash order", order.Cancel{MarginType: margin.NoMargin})
	add(" of an isolated order", order.Cancel{MarginType: margin.Isolated, Side: order.AnySide, Type: order.AnyType})
	add(" of a post-only order", order.Cancel{TimeInForce: order.PostOnly, Side: order.AnySide, Type: order.AnyType})
	add(", other fields set", order.Cancel{Exchange: "MEXC", AccountID: "1", ClientID: "1", Side: order.AnySide, Type: order.AnyType})
	return cancellations
}

// eachNarrowingMarginTypeOrTimeInForce returns cancellations naming a margin type or a time in force, of the pair and
// of every pair: each bit of either alone, and a few mixed with one another or with other fields, so that a check of
// only some of them, or one another field turns off, fails a case. Spot's cash margin type alone is left out, as it
// names every spot order
func eachNarrowingMarginTypeOrTimeInForce(a asset.Item, pair currency.Pair) map[string]order.Cancel {
	cancellations := make(map[string]order.Cancel)
	add := func(name string, c order.Cancel) {
		c.AssetType = a
		c.Pair = pair
		cancellations[name+" orders"] = c
		c.Pair = currency.EMPTYPAIR
		cancellations[name+" orders of every pair"] = c
	}
	for marginType := margin.Type(1); marginType != 0; marginType <<= 1 {
		if a != asset.Spot || marginType != margin.NoMargin {
			add("margin type "+strconv.FormatUint(uint64(marginType), 10), order.Cancel{MarginType: marginType})
		}
	}
	for tif := order.TimeInForce(1); tif != 0; tif <<= 1 {
		add("time in force "+strconv.FormatUint(uint64(tif), 10), order.Cancel{TimeInForce: tif})
	}
	add("isolated, any side", order.Cancel{MarginType: margin.Isolated, Side: order.AnySide})
	add("cross, any type", order.Cancel{MarginType: margin.Multi, Type: order.AnyType})
	add("post-only, any side and type", order.Cancel{TimeInForce: order.PostOnly, Side: order.AnySide, Type: order.AnyType})
	add("isolated post-only", order.Cancel{MarginType: margin.Isolated, TimeInForce: order.PostOnly})
	add("GTC and post-only", order.Cancel{TimeInForce: order.GoodTillCancel | order.PostOnly})
	add("every supported margin type at once", order.Cancel{MarginType: margin.Isolated | margin.Multi | margin.NoMargin | margin.SpotIsolated})
	otherFieldsSet := func(c order.Cancel) order.Cancel {
		c.Exchange, c.AccountID, c.ClientID = "MEXC", "1", "1"
		c.Side, c.Type = order.AnySide, order.AnyType
		return c
	}
	add("isolated, other fields set", otherFieldsSet(order.Cancel{MarginType: margin.Isolated}))
	add("post-only, other fields set", otherFieldsSet(order.Cancel{TimeInForce: order.PostOnly}))
	if a == asset.Spot {
		add("cash post-only", order.Cancel{MarginType: margin.NoMargin, TimeInForce: order.PostOnly})
		add("cash and isolated", order.Cancel{MarginType: margin.NoMargin | margin.Isolated})
	}
	return cancellations
}

func TestSendFuturesHTTPRequest(t *testing.T) {
	t.Parallel()
	// signature returns what the venue verifies a request's Signature header against
	signature := func(t *testing.T, r *http.Request, signed string) string {
		t.Helper()
		mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte("test-key"+r.Header.Get("Request-Time")+signed), []byte("test-secret"))
		assert.NoError(t, err, "GetHMAC should not error")
		return hex.EncodeToString(mac)
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete, http.MethodPost} {
		t.Run("signs a "+method, func(t *testing.T) {
			t.Parallel()
			values, body := url.Values{"z": {"1,2"}, "a": {"x y"}}, any(nil)
			if method == http.MethodPost {
				values, body = nil, map[string]any{"b": 2, "a": "x y"}
			}
			handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
				sent, err := io.ReadAll(r.Body)
				assert.NoError(t, err, "reading the request body should not error")
				signed := r.URL.RawQuery
				if method == http.MethodPost {
					signed = string(sent)
					assert.JSONEq(t, `{"a":"x y","b":2}`, signed, "a POST should carry its parameters as a JSON body")
					assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "a POST should declare its body as JSON")
				} else {
					const sorted = "a=x%20y&z=1%2C2"
					assert.Equal(t, sorted, signed, "the query should be sorted, with a space encoded as the venue signs it")
					assert.Empty(t, sent, "a request without a body should send none")
				}
				assert.Equal(t, "test-key", r.Header.Get("ApiKey"), "the API key should be sent")
				assert.Equal(t, signature(t, r, signed), r.Header.Get("Signature"), "the request should be signed over what it sends")
				_, _ = w.Write([]byte(`{"success":true,"code":0}`))
			})
			ex := newPrivateTestExchange(t, handler)
			require.NoError(t, ex.SendFuturesHTTPRequest(t.Context(), futuresAccountAssetsEPL, method, "private/probe", values, body, nil, true), "SendFuturesHTTPRequest must not error")
			assert.EqualValues(t, 1, requests.Load(), "the request should be sent once")
		})
	}

	// The spot and futures REST URLs default to the same host, so here the futures URL differs from the spot URL in
	// scheme, host and path, and a request sent with any part of the spot URL shows. The test server's client sends a
	// request for any host to the server, and one for https over TLS
	for _, tc := range []struct {
		name          string
		method        string
		path          string
		values        url.Values
		body          any
		authenticated bool
	}{
		{name: "a public GET with a query", method: http.MethodGet, path: "contract/detail/country", values: url.Values{"symbol": {"BTC_USDT"}}},
		{name: "a signed GET", method: http.MethodGet, path: "private/account/assets", authenticated: true},
		{name: "a signed POST", method: http.MethodPost, path: "private/position/change_position_mode", body: map[string]any{"positionMode": 1}, authenticated: true},
	} {
		t.Run(tc.name+" is sent to the futures REST URL", func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
				assert.NotNil(t, r.TLS, "the request should be sent over TLS, as the futures REST URL is https")
				assert.Equal(t, "futures.example.com/futures/api/v1/"+tc.path, r.Host+r.URL.Path, "the request should be sent to the futures REST URL")
				_, _ = w.Write([]byte(`{"success":true,"code":0}`))
			})
			ex := newPrivateTestExchange(t, handler)
			require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), "https://futures.example.com/futures"), "SetRunningURL must not error")
			require.NoError(t, ex.SendFuturesHTTPRequest(t.Context(), futuresServerTimeEPL, tc.method, tc.path, tc.values, tc.body, nil, tc.authenticated), "SendFuturesHTTPRequest must not error")
			assert.EqualValues(t, 1, requests.Load(), "the request should be sent once")
		})
	}

	for _, tc := range []struct {
		name          string
		authenticated bool
		err           error
		sent          int32
	}{
		{name: "a public request without API keys is sent", sent: 1},
		{name: "a private request without API keys is refused", authenticated: true, err: exchange.ErrCredentialsAreEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"success":true,"code":0}`)) })
			ex := newPrivateTestExchange(t, handler)
			ex.SkipAuthCheck, ex.API.AuthenticatedSupport = false, true
			ex.SetCredentials(nil)
			err := ex.SendFuturesHTTPRequest(t.Context(), futuresServerTimeEPL, http.MethodGet, "contract/ping", nil, nil, nil, tc.authenticated)
			assert.ErrorIs(t, err, tc.err, "SendFuturesHTTPRequest should return the expected error")
			assert.Equal(t, tc.sent, requests.Load(), "only a public request should be sent")
		})
	}

	t.Run("a body JSON can't hold is refused", func(t *testing.T) {
		t.Parallel()
		err := newUnsentTestExchange(t).SendFuturesHTTPRequest(t.Context(), futuresPlaceOrderEPL, http.MethodPost, "private/order/create", nil, map[string]float64{"vol": math.NaN()}, nil, true)
		assert.Error(t, err, "an amount which is not a number should not be sent")
	})

	for reply, exp := range map[string]struct {
		err     error
		message string
	}{
		`{"success":false,"code":1001,"message":"contract not activated"}`: {errFuturesRequestFailed, "code 1001: contract not activated"},
		`{"success":false,"code":600,"msg":"parameter error"}`:             {errFuturesRequestFailed, "code 600: parameter error"},
		// Success false is a refusal whatever its code, and a reply without success is refused only by a code which
		// is neither 0 nor 200
		`{"success":false,"code":0,"message":"refused"}`: {errFuturesRequestFailed, "code 0: refused"},
		`{"success":false,"code":200,"msg":"refused"}`:   {errFuturesRequestFailed, "code 200: refused"},
		`{"success":false}`:                              {errFuturesRequestFailed, "code 0: "},
		`{"code":500,"message":"system error"}`:          {errFuturesRequestFailed, "code 500: system error"},
		`{"code":201,"message":"created"}`:               {errFuturesRequestFailed, "code 201: created"},
		`{"success":true,"code":200,"msg":"success"}`:    {},
		`{"success":true,"code":201}`:                    {},
		`{"success":true,"code":0}`:                      {},
		`{"code":0}`:                                     {},
		`{"code":200,"msg":"success"}`:                   {},
	} {
		t.Run(reply, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(reply)) })
			ex := newPrivateTestExchange(t, handler)
			err := ex.SendFuturesHTTPRequest(t.Context(), futuresServerTimeEPL, http.MethodGet, "contract/ping", nil, nil, nil, false)
			assert.EqualValues(t, 1, requests.Load(), "the request should be sent once")
			assert.ErrorIsf(t, err, exp.err, "the reply %s should be read", reply)
			if exp.err != nil {
				assert.ErrorContainsf(t, err, exp.message, "the refusal %s should carry its code and message", reply)
			}
		})
	}

	// Place TP/SL by position documents a refusal whose data is a list of plan orders, where its success carries an ID
	for _, tc := range []struct {
		name    string
		reply   string
		exp     FuturesID
		err     error
		message string
	}{
		{
			name:    "a refusal's data is not decoded",
			reply:   `{"success":false,"code":0,"message":"","data":[{"id":0,"symbol":"","leverage":0,"side":0,"triggerPrice":0.0,"price":0.0,"vol":0.0,"openType":0,"triggerType":0,"state":0,"executeCycle":0,"trend":0,"orderType":0,"orderId":0,"errorCode":0,"createTime":"","updateTime":""}]}`,
			err:     errFuturesRequestFailed,
			message: "code 0: ",
		},
		{name: "success decodes the data", reply: `{"success":true,"code":0,"data":357859177}`, exp: "357859177"},
		{name: "null data leaves the result empty", reply: `{"success":true,"code":0,"data":null}`},
		{name: "absent data leaves the result empty", reply: `{"success":true,"code":0}`},
		{
			name:    "success data of another type fails the decode",
			reply:   `{"success":true,"code":0,"data":[357859177]}`,
			err:     errInvalidFuturesID,
			message: "error decoding private/stoporder/place reply data",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.reply)) })
			ex := newPrivateTestExchange(t, handler)
			var result FuturesID
			err := ex.SendFuturesHTTPRequest(t.Context(), futuresPlaceTakeProfitStopLossEPL, http.MethodPost, "private/stoporder/place", nil, nil, &result, true)
			assert.EqualValues(t, 1, requests.Load(), "the request should be sent once")
			if tc.err == nil {
				require.NoError(t, err, "SendFuturesHTTPRequest must not error")
			} else {
				require.ErrorIs(t, err, tc.err, "SendFuturesHTTPRequest must return the expected error")
				assert.ErrorContains(t, err, tc.message, "the error should carry its cause")
			}
			assert.Equal(t, tc.exp, result, "the result should hold the data of a successful reply only")
		})
	}

	// Close All documents its success with an empty list, and the other requests sent without a result with no data. A
	// reply without data which leaves a pointer result nil is no response, which a method would otherwise return without
	// an error; the sender refuses no list, map or value result for it
	for _, tc := range []struct {
		name string
		// noContent answers 204 No Content with no body, which the request layer does not decode
		noContent bool
		data      string
		result    func() any
		// exp is the value the result points to after the call
		exp any
		err error
	}{
		{name: "absent data into a pointer result", result: func() any { return new(*FuturesFairPriceResponse) }, exp: (*FuturesFairPriceResponse)(nil), err: common.ErrNoResponse},
		{name: "null data into a pointer result", data: `null`, result: func() any { return new(*FuturesFairPriceResponse) }, exp: (*FuturesFairPriceResponse)(nil), err: common.ErrNoResponse},
		{name: "an empty 204 reply into a pointer result", noContent: true, result: func() any { return new(*FuturesFairPriceResponse) }, exp: (*FuturesFairPriceResponse)(nil), err: common.ErrNoResponse},
		{name: "an empty object into a pointer result", data: `{}`, result: func() any { return new(*FuturesFairPriceResponse) }, exp: &FuturesFairPriceResponse{}},
		{
			name: "null data into a pointer result holding a value", data: `null`,
			result: func() any { held := &FuturesFairPriceResponse{FairPrice: 123}; return &held },
			exp:    (*FuturesFairPriceResponse)(nil), err: common.ErrNoResponse,
		},
		{
			name:   "absent data into a pointer result holding a value",
			result: func() any { held := &FuturesFairPriceResponse{FairPrice: 123}; return &held },
			exp:    &FuturesFairPriceResponse{FairPrice: 123},
		},
		{
			name: "an empty 204 reply into a pointer result holding a value", noContent: true,
			result: func() any { held := &FuturesFairPriceResponse{FairPrice: 123}; return &held },
			exp:    &FuturesFairPriceResponse{FairPrice: 123},
		},
		{name: "absent data into a list result", result: func() any { return new([]*FuturesAccountAssetResponse) }, exp: []*FuturesAccountAssetResponse(nil)},
		{name: "null data into a list result", data: `null`, result: func() any { return new([]*FuturesAccountAssetResponse) }, exp: []*FuturesAccountAssetResponse(nil)},
		{name: "an empty 204 reply into a list result", noContent: true, result: func() any { return new([]*FuturesAccountAssetResponse) }, exp: []*FuturesAccountAssetResponse(nil)},
		{
			name: "null data into a list result holding entries", data: `null`,
			result: func() any { return &[]*FuturesAccountAssetResponse{{AvailableBalance: 42}} },
			exp:    []*FuturesAccountAssetResponse(nil),
		},
		{
			name:   "absent data into a list result holding entries",
			result: func() any { return &[]*FuturesAccountAssetResponse{{AvailableBalance: 42}} },
			exp:    []*FuturesAccountAssetResponse{{AvailableBalance: 42}},
		},
		{
			name: "an empty 204 reply into a list result holding entries", noContent: true,
			result: func() any { return &[]*FuturesAccountAssetResponse{{AvailableBalance: 42}} },
			exp:    []*FuturesAccountAssetResponse{{AvailableBalance: 42}},
		},
		{name: "null data into a paged list result", data: `null`, result: func() any { return new(pagedList[*FuturesOrderResponse]) }, exp: pagedList[*FuturesOrderResponse](nil)},
		{name: "null data into a one or many result", data: `null`, result: func() any { return new(oneOrMany[*FuturesTickerResponse]) }, exp: oneOrMany[*FuturesTickerResponse](nil)},
		{name: "absent data into a map result", result: func() any { return new(map[string][]*FuturesRiskLimitResponse) }, exp: map[string][]*FuturesRiskLimitResponse(nil)},
		{name: "null data into a map result", data: `null`, result: func() any { return new(map[string][]*FuturesRiskLimitResponse) }, exp: map[string][]*FuturesRiskLimitResponse(nil)},
		{name: "an empty 204 reply into a map result", noContent: true, result: func() any { return new(map[string][]*FuturesRiskLimitResponse) }, exp: map[string][]*FuturesRiskLimitResponse(nil)},
		{
			name: "null data into a map result holding entries", data: `null`,
			result: func() any { return &map[string][]*FuturesRiskLimitResponse{"BTC_USDT": {{Level: 42}}} },
			exp:    map[string][]*FuturesRiskLimitResponse(nil),
		},
		{
			name:   "absent data into a map result holding entries",
			result: func() any { return &map[string][]*FuturesRiskLimitResponse{"BTC_USDT": {{Level: 42}}} },
			exp:    map[string][]*FuturesRiskLimitResponse{"BTC_USDT": {{Level: 42}}},
		},
		{
			name: "an empty 204 reply into a map result holding entries", noContent: true,
			result: func() any { return &map[string][]*FuturesRiskLimitResponse{"BTC_USDT": {{Level: 42}}} },
			exp:    map[string][]*FuturesRiskLimitResponse{"BTC_USDT": {{Level: 42}}},
		},
		{name: "absent data into a value result", result: func() any { return new(uint8) }, exp: uint8(0)},
		{name: "null data into a value result", data: `null`, result: func() any { return new(uint8) }, exp: uint8(0)},
		{name: "an empty 204 reply into a value result", noContent: true, result: func() any { return new(uint8) }, exp: uint8(0)},
		{name: "absent data into an object value result", result: func() any { return new(FuturesFairPriceResponse) }, exp: FuturesFairPriceResponse{}},
		{name: "null data into an object value result", data: `null`, result: func() any { return new(FuturesFairPriceResponse) }, exp: FuturesFairPriceResponse{}},
		{name: "an empty 204 reply into an object value result", noContent: true, result: func() any { return new(FuturesFairPriceResponse) }, exp: FuturesFairPriceResponse{}},
		{name: "absent data into a value result holding a value", result: func() any { held := uint8(7); return &held }, exp: uint8(7)},
		{name: "null data into a value result holding a value", data: `null`, result: func() any { held := uint8(7); return &held }, exp: uint8(7)},
		{name: "an empty 204 reply into a value result holding a value", noContent: true, result: func() any { held := uint8(7); return &held }, exp: uint8(7)},
		{
			name:   "absent data into an object value result holding a value",
			result: func() any { return &FuturesFairPriceResponse{FairPrice: 123} },
			exp:    FuturesFairPriceResponse{FairPrice: 123},
		},
		{
			name: "null data into an object value result holding a value", data: `null`,
			result: func() any { return &FuturesFairPriceResponse{FairPrice: 123} },
			exp:    FuturesFairPriceResponse{FairPrice: 123},
		},
		{
			name: "an empty 204 reply into an object value result holding a value", noContent: true,
			result: func() any { return &FuturesFairPriceResponse{FairPrice: 123} },
			exp:    FuturesFairPriceResponse{FairPrice: 123},
		},
		{name: "absent data without a result", result: func() any { return nil }},
		{name: "null data without a result", data: `null`, result: func() any { return nil }},
		{name: "an empty 204 reply without a result", noContent: true, result: func() any { return nil }},
		{name: "an empty list without a result", data: `[]`, result: func() any { return nil }},
		{name: "an empty object without a result", data: `{}`, result: func() any { return nil }},
		{name: "a value without a result", data: `true`, result: func() any { return nil }, err: errUnreadReplyData},
		{name: "a list without a result", data: `[1]`, result: func() any { return nil }, err: errUnreadReplyData},
		{name: "an object without a result", data: `{"orderId":1}`, result: func() any { return nil }, err: errUnreadReplyData},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			venue := futuresHandler(t, futuresRoute{method: http.MethodPost, path: "private/position/close_all", body: `{}`, data: tc.data})
			handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
				if !tc.noContent {
					venue(w, r)
					return
				}
				venue(httptest.NewRecorder(), r)
				w.WriteHeader(http.StatusNoContent)
			})
			ex := newPrivateTestExchange(t, handler)
			result := tc.result()
			err := ex.SendFuturesHTTPRequest(t.Context(), futuresCloseAllPositionsEPL, http.MethodPost, "private/position/close_all", nil, struct{}{}, result, true)
			assert.EqualValues(t, 1, requests.Load(), "the request should be sent once")
			assert.ErrorIs(t, err, tc.err, "SendFuturesHTTPRequest should report a reply which leaves a pointer result nil, or data no result reads, and only that")
			if result != nil {
				assert.Equal(t, tc.exp, reflect.ValueOf(result).Elem().Interface(), "the result should hold what the reply's data gives it")
			}
		})
	}

	unauthorised := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"success":false,"code":401,"message":"Not logged in"}`))
	}
	t.Run("a refused key fails the authenticated request", func(t *testing.T) {
		t.Parallel()
		err := newPrivateTestExchange(t, unauthorised).SendFuturesHTTPRequest(t.Context(), futuresAccountAssetsEPL, http.MethodGet, "private/account/assets", nil, nil, nil, true)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "a refused key should fail the authenticated request")
	})
	t.Run("a public request refused by its status isn't put down to the key", func(t *testing.T) {
		t.Parallel()
		err := newPrivateTestExchange(t, unauthorised).SendFuturesHTTPRequest(t.Context(), futuresServerTimeEPL, http.MethodGet, "contract/ping", nil, nil, nil, false)
		assert.ErrorIs(t, err, request.ErrBadStatus, "a public request refused by its status should fail")
		assert.NotErrorIs(t, err, request.ErrAuthRequestFailed, "a public request's failure should not be put down to the key")
	})

	// The venue refuses a request time outside its window
	t.Run("a retry is signed afresh", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			limit  request.EndpointLimit
			route  futuresRoute
			values url.Values
			body   any
		}{
			{name: "a read without parameters", limit: futuresAccountAssetsEPL, route: futuresRoute{method: http.MethodGet, path: "private/account/assets"}},
			{
				name:   "a read with parameters",
				limit:  futuresOpenOrdersEPL,
				route:  futuresRoute{method: http.MethodGet, path: "private/order/list/open_orders/BTC_USDT", query: "page_num=1"},
				values: url.Values{"page_num": {"1"}},
			},
			{
				name:  "a read sent as a POST",
				limit: futuresOrdersByExternalIDEPL,
				route: futuresRoute{method: http.MethodPost, path: "private/order/batch_query_with_external", body: `[{"symbol":"BTC_USDT","externalOid":"ext_001"}]`},
				body:  []map[string]string{{"symbol": "BTC_USDT", "externalOid": "ext_001"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var times, signatures []string
				// Each attempt has a venue of its own, as one reports a POST it receives twice
				first, second := futuresHandler(t, tc.route), futuresHandler(t, tc.route)
				ex := newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					times, signatures = append(times, r.Header.Get("Request-Time")), append(signatures, r.Header.Get("Signature"))
					attempt := len(times)
					mu.Unlock()
					if attempt == 1 {
						// Checked as the venue checks every attempt, but answered as a rate limited request
						first(httptest.NewRecorder(), r)
						w.WriteHeader(http.StatusTooManyRequests)
						return
					}
					second(w, r)
				})
				require.NoError(t, ex.SendFuturesHTTPRequest(t.Context(), tc.limit, tc.route.method, tc.route.path, tc.values, tc.body, nil, true), "a retried request must succeed")
				require.Len(t, times, 2, "the request must be retried once")
				assert.NotEqual(t, times[0], times[1], "the retry should carry a new request time")
				assert.NotEqual(t, signatures[0], signatures[1], "the retry should be signed again")
			})
		}
	})

	// MEXC refuses a request timed more than 10 seconds off its clock. A fake clock stands still while a request is sent,
	// so the time each should carry is exact
	t.Run("each request carries the time it is sent", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, strconv.FormatInt(time.Now().UnixMilli(), 10), r.Header.Get("Request-Time"), "a request should carry the time it is sent in milliseconds")
				_, _ = w.Write([]byte(`{"success":true,"code":0}`))
			})
			ex := newPrivateTestExchange(t, handler)
			// A time cut to whole seconds would pass at the clock's start, so the second request goes out off a whole second
			for _, wait := range []time.Duration{0, 1001 * time.Millisecond} {
				time.Sleep(wait)
				require.NoError(t, ex.SendFuturesHTTPRequest(t.Context(), futuresAccountAssetsEPL, http.MethodGet, "private/account/assets", nil, nil, nil, true), "SendFuturesHTTPRequest must not error")
			}
			assert.EqualValues(t, 2, requests.Load(), "each call should send one request")
		})
	})

	t.Run("live public", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, livePublic)
		var serverTime types.Time
		before := time.Now()
		require.NoError(t, ex.SendFuturesHTTPRequest(t.Context(), futuresServerTimeEPL, http.MethodGet, "contract/ping", nil, nil, &serverTime, false), "SendFuturesHTTPRequest must not error")
		assert.WithinRange(t, serverTime.Time(), before.Add(-10*time.Second), time.Now().Add(10*time.Second), "the server time should be within 10 seconds of the local time")
	})

	t.Run("live signed", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		var assets []*FuturesAccountAssetResponse
		require.NoError(t, ex.SendFuturesHTTPRequest(t.Context(), futuresAccountAssetsEPL, http.MethodGet, "private/account/assets", nil, nil, &assets, true), "SendFuturesHTTPRequest must not error")
		for _, a := range assets {
			require.NotNil(t, a, "an asset must not be null")
			assert.False(t, a.Currency.IsEmpty(), "an asset should name its currency")
			assert.GreaterOrEqualf(t, a.AvailableBalance, 0.0, "%s available balance should not be negative", a.Currency)
		}
	})
}

func TestSendFuturesHTTPRequestWithContentType(t *testing.T) {
	t.Parallel()
	for _, contentType := range []string{"application/x-www-form-urlencoded", "application/json"} {
		t.Run(contentType, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
				sent, err := io.ReadAll(r.Body)
				assert.NoError(t, err, "reading the request body should not error")
				assert.Empty(t, sent, "a POST without a body should send none")
				assert.Equal(t, contentType, r.Header.Get("Content-Type"), "the request should declare the content type asked for")
				mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte("test-key"+r.Header.Get("Request-Time")), []byte("test-secret"))
				assert.NoError(t, err, "GetHMAC should not error")
				assert.Equal(t, hex.EncodeToString(mac), r.Header.Get("Signature"), "the request should be signed over its empty payload")
				_, _ = w.Write([]byte(`{"success":true,"code":0}`))
			})
			ex := newPrivateTestExchange(t, handler)
			err := ex.sendFuturesHTTPRequestWithContentType(t.Context(), futuresMultiAssetModeEPL, http.MethodPost, "private/multiAssets/changeMultiAssetMode/true", contentType, nil, nil, nil, true)
			require.NoError(t, err, "sendFuturesHTTPRequestWithContentType must not error")
			assert.EqualValues(t, 1, requests.Load(), "the request should be sent once")
		})
	}
}

func TestSendHTTPRequest(t *testing.T) {
	t.Parallel()
	// Pins the encoding of the request signature. MEXC's spot API follows the same scheme as Binance and expects
	// the HMAC-SHA256 digest hex encoded; a base64 digest is rejected as an invalid signature, so the encoding is
	// part of the contract rather than a free choice.
	t.Run("signature is hex encoded", func(t *testing.T) {
		t.Parallel()
		var rawQuery string
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rawQuery = r.URL.RawQuery
			_, _ = w.Write([]byte(`{}`))
		}))
		_, err := e.GetAccountInformation(t.Context())
		require.NoError(t, err, "GetAccountInformation must not error")

		signed, signature, found := strings.Cut(rawQuery, "&signature=")
		require.True(t, found, "the signature must follow the other query parameters of an authenticated request")
		assert.Regexp(t, `^[0-9a-f]{64}$`, signature, "signature should be a hex encoded SHA256 digest, not base64")

		// Recompute the digest over the query string as transmitted before the signature, proving both that the
		// signature covers the request actually sent and that hex is the encoding applied to it.
		expected, err := crypto.GetHMAC(crypto.HashSHA256, []byte(signed), []byte(testCredentialSecret))
		require.NoError(t, err, "GetHMAC must not error")
		assert.Equal(t, hex.EncodeToString(expected), signature, "signature should be the hex encoded HMAC-SHA256 of the transmitted query")
	})

	t.Run("private endpoints are signed and versioned", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			call   func(ctx context.Context, e *Exchange) error
			method string
			path   string
			body   string
		}{
			{"CreateBrokerSubAccount", func(ctx context.Context, e *Exchange) error {
				_, err := e.CreateBrokerSubAccount(ctx, &BrokerSubAccountCreationRequest{SubAccount: "sub1", Note: "note"})
				return err
			}, http.MethodPost, "/broker/sub-account/virtualSubAccount", "{}"},
			{"GetBrokerAccountSubAccountList", func(ctx context.Context, e *Exchange) error {
				_, err := e.GetBrokerAccountSubAccountList(ctx, "", 0, 0)
				return err
			}, http.MethodGet, "/broker/sub-account/list", "{}"},
			{"GetSubAccountStatus", func(ctx context.Context, e *Exchange) error {
				_, err := e.GetSubAccountStatus(ctx, "sub1")
				return err
			}, http.MethodGet, "/broker/sub-account/status", "{}"},
			{"GetSubAccountUniversalTransferHistory", func(ctx context.Context, e *Exchange) error {
				_, err := e.GetSubAccountUniversalTransferHistory(ctx, &SubAccountUniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Spot})
				return err
			}, http.MethodGet, "/capital/sub-account/universalTransfer", "{}"},
			{"GetAccountInformation", func(ctx context.Context, e *Exchange) error {
				_, err := e.GetAccountInformation(ctx)
				return err
			}, http.MethodGet, "/account", "{}"},
			{"GetOpenOrders", func(ctx context.Context, e *Exchange) error {
				_, err := e.GetOpenOrders(ctx, spotTradablePair)
				return err
			}, http.MethodGet, "/openOrders", "[]"},
			{"GetOrderByID", func(ctx context.Context, e *Exchange) error {
				_, err := e.GetOrderByID(ctx, spotTradablePair, "", "123")
				return err
			}, http.MethodGet, "/order", "{}"},
			{"CancelAllOpenOrdersBySymbol", func(ctx context.Context, e *Exchange) error {
				_, err := e.CancelAllOpenOrdersBySymbol(ctx, spotTradablePair)
				return err
			}, http.MethodDelete, "/openOrders", "[]"},
			{"GetSubAccountAsset", func(ctx context.Context, e *Exchange) error {
				_, err := e.GetSubAccountAsset(ctx, "sub1", asset.Spot)
				return err
			}, http.MethodGet, "/sub-account/asset", "{}"},
			{"GetDepositAddressOfCoin", func(ctx context.Context, e *Exchange) error {
				_, err := e.GetDepositAddressOfCoin(ctx, currency.USDT, "")
				return err
			}, http.MethodGet, "/capital/deposit/address", "[]"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var gotMethod, gotPath, gotAPIKey, gotContentType, gotQuery, gotBody string
				e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					gotMethod = r.Method
					gotPath = r.URL.Path
					gotAPIKey = r.Header.Get("X-MEXC-APIKEY")
					gotContentType = r.Header.Get("Content-Type")
					gotQuery = r.URL.RawQuery
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err, "reading the request body should not error")
					gotBody = string(body)
					_, _ = w.Write([]byte(tc.body))
				}))
				require.NoError(t, tc.call(t.Context(), e), "the call must not error")
				assert.Equal(t, tc.method, gotMethod, "request method should match the documented endpoint")
				assert.Equal(t, "/api/v3"+tc.path, gotPath, "request path should be the documented endpoint under /api/v3")
				assert.Equal(t, testCredentialKey, gotAPIKey, "X-MEXC-APIKEY header should carry the API key")
				assert.Equal(t, "application/json", gotContentType, "Content-Type header should be the one MEXC documents")
				signed, signature, found := strings.Cut(gotQuery, "&signature=")
				require.True(t, found, "the signature must follow the other query parameters")
				mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte(signed+gotBody), []byte(testCredentialSecret))
				require.NoError(t, err, "GetHMAC must not error")
				assert.Equal(t, hex.EncodeToString(mac), signature, "the signature should be the HMAC-SHA256 of the query sent before it and the body")
			})
		}
	})

	// Each attempt of an authenticated request signs a fresh timestamp. doRequest re-invokes the request builder
	// on a rate-limit wait or 429; a timestamp minted once before the first attempt goes stale on the retry
	// (recvWindow exceeded) and is rejected. It also pins that every attempt carries the API key header.
	t.Run("each attempt is signed afresh", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var timestamps, keys []string
		var calls int
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			timestamps = append(timestamps, r.URL.Query().Get("timestamp"))
			keys = append(keys, r.Header.Get("X-MEXC-APIKEY"))
			calls++
			n := calls
			mu.Unlock()
			switch n {
			case 1:
				w.WriteHeader(http.StatusTooManyRequests)
			case 2:
				_, _ = w.Write([]byte(`{}`))
			default:
				http.Error(w, `{"code":-1,"msg":"sent again after its answer"}`, http.StatusBadRequest)
			}
		}))
		_, err := e.GetAccountInformation(t.Context())
		require.NoError(t, err, "the request must succeed after a retry")
		require.Len(t, timestamps, 2, "the 429 must have triggered exactly one retry")
		assert.NotEqual(t, timestamps[0], timestamps[1], "each attempt should sign a fresh timestamp, not reuse a stale one")
		assert.Equal(t, []string{testCredentialKey, testCredentialKey}, keys, "every attempt should carry the API key header")
	})

	// MEXC refuses a request stamped more than its receive window ago. A fake clock stands still while a request is sent, so
	// the time each should carry is exact
	t.Run("each request carries the time it is sent", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, strconv.FormatInt(time.Now().UnixMilli(), 10), r.URL.Query().Get("timestamp"), "a request should carry the time it is sent in milliseconds")
				_, _ = w.Write([]byte(`{}`))
			})
			e := newSignedTestExchange(t, handler)
			// A time cut to whole seconds would pass at the clock's start, so the second request goes out off a whole second
			for _, wait := range []time.Duration{0, 1001 * time.Millisecond} {
				time.Sleep(wait)
				_, err := e.GetAccountInformation(t.Context())
				require.NoError(t, err, "GetAccountInformation must not error")
			}
			assert.EqualValues(t, 2, requests.Load(), "each call should send one request")
		})
	})

	// An authenticated request failure keeps the underlying transport error matchable with errors.Is. Wrapping it
	// with %v (and duplicating the wrap SendPayload already applies) severed the chain.
	t.Run("transport error is wrapped", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":-1,"msg":"boom"}`))
		}))
		_, err := e.GetAccountInformation(t.Context())
		require.Error(t, err, "a 500 must surface as an error")
		assert.ErrorIs(t, err, request.ErrBadStatus, "the transport error should remain matchable with errors.Is")
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "an authenticated request failure should still report as such")
	})

	// The signature covers the query string plus the request body. MEXC signs totalParams = query string + body;
	// signing the query alone means the three body-carrying broker callers sign something other than what they
	// send.
	t.Run("signature covers query and body", func(t *testing.T) {
		t.Parallel()
		var (
			mu       sync.Mutex
			gotQuery url.Values
			gotBody  string
		)
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			gotQuery = r.URL.Query()
			gotBody = string(b)
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		}))
		arg := map[string]string{"note": "hello"}
		var result struct{}
		err := e.SendHTTPRequest(t.Context(), exchange.RestSpot, brokerEPL, http.MethodPost, "broker/sub-account/apiKey", url.Values{"symbol": {"BTCUSDT"}}, arg, &result, true)
		require.NoError(t, err, "SendHTTPRequest must not error")
		sig := gotQuery.Get("signature")
		require.NotEmpty(t, sig, "the signature must be present")
		require.NotEmpty(t, gotBody, "the request must carry a body")
		signed := url.Values{}
		for k, v := range gotQuery {
			if k != "signature" {
				signed[k] = v
			}
		}
		expected, err := crypto.GetHMAC(crypto.HashSHA256, []byte(signed.Encode()+gotBody), []byte(testCredentialSecret))
		require.NoError(t, err, "GetHMAC must not error")
		assert.Equal(t, hex.EncodeToString(expected), sig, "the signature should cover the query string plus the request body")
	})

	for _, tc := range []struct {
		name   string
		status int
		reply  string
		result func() any
		err    error
	}{
		{name: "a null reply into a pointer result", reply: `null`, result: func() any { return new(*AnnouncementsResponse) }, err: common.ErrNoResponse},
		{name: "an empty 204 reply into a pointer result", status: http.StatusNoContent, result: func() any { return new(*AnnouncementsResponse) }, err: common.ErrNoResponse},
		{name: "an object into a pointer result", reply: `{}`, result: func() any { return new(*AnnouncementsResponse) }},
		{name: "a null reply into a list result", reply: `null`, result: func() any { return new([]*AnnouncementPage) }},
		{name: "a null reply into a value result", reply: `null`, result: func() any { return new(AnnouncementsResponse) }},
		{name: "a null reply without a result", reply: `null`, result: func() any { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = w.Write([]byte(tc.reply))
			}))
			err := e.SendHTTPRequest(t.Context(), exchange.RestSpot, announcementsEPL, http.MethodGet, "announcements", nil, nil, tc.result(), false)
			assert.ErrorIs(t, err, tc.err, "SendHTTPRequest should report a reply which leaves a pointer result nil, and only that")
		})
	}
}

func TestNoReply(t *testing.T) {
	t.Parallel()
	var nilPointer *AnnouncementsResponse
	filled := &AnnouncementsResponse{}
	var nilList []*AnnouncementPage
	for _, tc := range []struct {
		name    string
		result  any
		noReply bool
	}{
		{name: "a nil pointer through a pointer", result: &nilPointer, noReply: true},
		{name: "a filled pointer through a pointer", result: &filled},
		{name: "a nil list through a pointer", result: &nilList},
		{name: "a value through a pointer", result: new(AnnouncementsResponse)},
		{name: "a nil pointer to a pointer", result: (**AnnouncementsResponse)(nil)},
		{name: "a nil pointer", result: nilPointer},
		{name: "no result", result: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.noReply, noReply(tc.result), "noReply should report a pointer result left nil, and only that")
		})
	}
}

func TestCarriesData(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		data    string
		carries bool
	}{
		{data: ``},
		{data: `null`},
		{data: `[]`},
		{data: `[ ]`},
		{data: `{}`},
		{data: ` { } `},
		{data: `true`, carries: true},
		{data: `false`, carries: true},
		{data: `0`, carries: true},
		{data: `""`, carries: true},
		{data: `[null]`, carries: true},
		{data: `[1]`, carries: true},
		{data: `{"orderId":1}`, carries: true},
		{data: `{`, carries: true},
	} {
		t.Run(strconv.Quote(tc.data), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.carries, carriesData(json.RawMessage(tc.data)), "carriesData should report data holding a value, and not data absent, null or an empty list or object")
		})
	}
}

func TestEncodeFuturesValues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		values url.Values
		exp    string
	}{
		{name: "nil values"},
		{name: "no values", values: url.Values{}},
		{name: "keys out of order", values: url.Values{"symbol": {"BTC_USDT"}, "page_size": {"20"}, "end_time": {"1761000000000"}}, exp: "end_time=1761000000000&page_size=20&symbol=BTC_USDT"},
		{name: "a key that begins another", values: url.Values{"id2": {"b"}, "id": {"a"}}, exp: "id=a&id2=b"},
		{name: "keys sorted by byte value", values: url.Values{"pageIndex": {"1"}, "page_size": {"20"}}, exp: "pageIndex=1&page_size=20"},
		{name: "spaces", values: url.Values{"remark": {"a b c"}}, exp: "remark=a%20b%20c"},
		{name: "two spaces together", values: url.Values{"remark": {"a  b"}}, exp: "remark=a%20%20b"},
		{name: "spaces around a value", values: url.Values{"remark": {" a "}}, exp: "remark=%20a%20"},
		{name: "a slash in a value", values: url.Values{"remark": {"a/b"}}, exp: "remark=a%2Fb"},
		{name: "a space in a key", values: url.Values{"a b": {"c"}}, exp: "a%20b=c"},
		{name: "literal pluses", values: url.Values{"remark": {"a+b+c"}}, exp: "remark=a%2Bb%2Bc"},
		{name: "query delimiters", values: url.Values{"remark": {"a&b=c"}}, exp: "remark=a%26b%3Dc"},
		{name: "a key outside ASCII", values: url.Values{"z": {"1"}, "é": {"2"}}, exp: "z=1&%C3%A9=2"},
		{name: "a comma in a value", values: url.Values{"states": {"1,2"}}, exp: "states=1%2C2"},
		{name: "a percent sign in a value", values: url.Values{"remark": {"a%2Fb"}}, exp: "remark=a%252Fb"},
		{name: "a key's repeated values", values: url.Values{"states": {"3", "1", "1"}}, exp: "states=3&states=1&states=1"},
		{name: "a key's repeated values beside another key", values: url.Values{"symbol": {"BTC_USDT"}, "states": {"3", "1"}}, exp: "states=3&states=1&symbol=BTC_USDT"},
		{name: "a key without values beside another key", values: url.Values{"page_num": nil, "symbol": {"BTC_USDT"}}, exp: "symbol=BTC_USDT"},
		{name: "an empty value", values: url.Values{"symbol": {""}}, exp: "symbol="},
		{name: "an empty repeated value", values: url.Values{"states": {"1", ""}}, exp: "states=1&states="},
		{name: "an empty first value", values: url.Values{"states": {"", "1"}}, exp: "states=&states=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, encodeFuturesValues(tc.values), "encodeFuturesValues should sort the values by key and escape a space as the venue signs it")
		})
	}
}

// droppedAnswerError is a timeout dropAnswerTransport can report in place of the venue's answer
type droppedAnswerError struct{}

func (droppedAnswerError) Error() string { return "timed out awaiting the venue's answer" }

// Timeout makes the requester take the error for a timeout, which it retries
func (droppedAnswerError) Timeout() bool { return true }

// clientTimeoutError is a droppedAnswerError that answers errors.Is, Timeout and Temporary as the timeout reported by
// net/http's client does, whose type isn't exported
type clientTimeoutError struct{ droppedAnswerError }

func (clientTimeoutError) Temporary() bool { return true }

func (clientTimeoutError) Is(target error) bool { return target == context.DeadlineExceeded }

// dropAnswerTransport delivers every request to the venue but drops the venue's first answers, reporting err in place of
// each, as when an answer to a request the venue has acted on is lost
type dropAnswerTransport struct {
	next    http.RoundTripper
	drops   int64
	err     error
	answers atomic.Int64
}

func (tr *dropAnswerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := tr.next.RoundTrip(r)
	if err != nil || tr.answers.Add(1) > tr.drops {
		return resp, err
	}
	if err := resp.Body.Close(); err != nil {
		return nil, err
	}
	return nil, tr.err
}

func TestTimedOutRequestRetries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// retried marks a request sent again when its answer times out: one that changes nothing, or the listen key's
		// keepalive, which sent twice only moves the key's expiry
		retried bool
		call    func(context.Context, *Exchange) error
	}{
		{name: "SetAPIKeyInfo", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SetAPIKeyInfo(ctx, "the-key", []string{"1.1.1.1"}, "note")
			return err
		}},
		{name: "EnableMXDeduct", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.EnableMXDeduct(ctx, true)
			return err
		}},
		{name: "CreateSelfTradePreventionGroup", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateSelfTradePreventionGroup(ctx, "tradeGroupOne")
			return err
		}},
		{name: "DeleteSelfTradePreventionGroup", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.DeleteSelfTradePreventionGroup(ctx, "92")
			return err
		}},
		{name: "AddSelfTradePreventionGroupUIDs", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AddSelfTradePreventionGroupUIDs(ctx, "92", []string{"49910594", "49910595"})
			return err
		}},
		{name: "DeleteSelfTradePreventionGroupUIDs", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.DeleteSelfTradePreventionGroupUIDs(ctx, "92", []string{"49910594", "49910595"})
			return err
		}},
		{name: "CreateBrokerSubAccount", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateBrokerSubAccount(ctx, &BrokerSubAccountCreationRequest{SubAccount: "mexc1", Note: "note1"})
			return err
		}},
		{name: "CreateBrokerSubAccountAPIKey", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateBrokerSubAccountAPIKey(ctx, &BrokerSubAccountAPIKeyCreationRequest{SubAccount: "mexc1", Permissions: []string{"SPOT_ACCOUNT_READ"}, Note: "note1"})
			return err
		}},
		{name: "DeleteBrokerAPIKeySubAccount", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.DeleteBrokerAPIKeySubAccount(ctx, &BrokerSubAccountAPIKeyDeletionRequest{SubAccount: "mexc1", APIKey: "the-key"})
			return err
		}},
		{name: "GenerateBrokerSubAccountDepositAddress", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GenerateBrokerSubAccountDepositAddress(ctx, &BrokerSubAccountDepositAddressCreationRequest{Coin: currency.ETH, Network: "ERC20"})
			return err
		}},
		{name: "CreateSubAccount", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateSubAccount(ctx, "mexc1", "note1")
			return err
		}},
		{name: "CreateAPIKeyForSubAccount", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateAPIKeyForSubAccount(ctx, "mexc1", "note1", "SPOT_ACCOUNT_READ", "")
			return err
		}},
		{name: "DeleteAPIKeySubAccount", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.DeleteAPIKeySubAccount(ctx, "mexc1", "the-key")
			return err
		}},
		{name: "SubAccountUniversalTransfer", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SubAccountUniversalTransfer(ctx, &SubAccountUniversalTransferRequest{ToAccount: "mexc1", FromAccountType: asset.Spot, ToAccountType: asset.Spot, Currency: currency.USDT, Amount: 1})
			return err
		}},
		{name: "NewOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.NewOrder(ctx, &NewOrderRequest{Symbol: spotTradablePair, Side: "SELL", OrderType: typeLimit, Quantity: 1, Price: 123456.78})
			return err
		}},
		{name: "NewTestOrder", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.NewTestOrder(ctx, &NewOrderRequest{Symbol: spotTradablePair, Side: "SELL", OrderType: typeLimit, Quantity: 1, Price: 123456.78})
			return err
		}},
		{name: "CreateBatchOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateBatchOrder(ctx, []BatchOrderCreationRequest{{OrderType: "limit", Price: 20000, Quantity: 0.0003, Symbol: currency.NewBTCUSDT(), Side: "BUY"}})
			return err
		}},
		{name: "CancelTradeOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelTradeOrder(ctx, currency.NewBTCUSDT(), "1196315350023612316", "", "")
			return err
		}},
		{name: "CancelAllOpenOrdersBySymbol", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOpenOrdersBySymbol(ctx, spotTradablePair)
			return err
		}},
		{name: "CancelAllOpenOrders", call: func(ctx context.Context, ex *Exchange) error {
			return ex.CancelAllOpenOrders(ctx)
		}},
		{name: "WithdrawCapital", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.WithdrawCapital(ctx, &WithdrawCapitalRequest{Amount: 1.2, Coin: currency.BTC, Network: "BNB", Address: core.BitcoinDonationAddress})
			return err
		}},
		{name: "CancelWithdrawal", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelWithdrawal(ctx, "ca7bd51895134fb5bd749f1cf875b8af")
			return err
		}},
		{name: "GenerateDepositAddress", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GenerateDepositAddress(ctx, currency.USDT, "TRC20")
			return err
		}},
		{name: "UserUniversalTransfer", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.UserUniversalTransfer(ctx, TransferAccountFutures, TransferAccountSpot, currency.USDT, 1000)
			return err
		}},
		{name: "DustConvert", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.DustConvert(ctx, []currency.Code{currency.BTC, currency.ETH})
			return err
		}},
		{name: "InternalTransfer", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.InternalTransfer(ctx, &InternalTransferRequest{ToAccountType: "EMAIL", ToAccount: "someone@example.com", Currency: currency.USDT, Amount: 1})
			return err
		}},
		{name: "GenerateListenKey", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GenerateListenKey(ctx)
			return err
		}},
		{name: "ExtendListenKey", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			return ex.ExtendListenKey(ctx, websocketDocumentedListenKey)
		}},
		{name: "CloseListenKey", call: func(ctx context.Context, ex *Exchange) error {
			return ex.CloseListenKey(ctx, websocketDocumentedListenKey)
		}},
		{name: "GetAccountInformation", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetAccountInformation(ctx)
			return err
		}},
		{name: "ChangeFuturesPositionMargin", call: func(ctx context.Context, ex *Exchange) error {
			return ex.ChangeFuturesPositionMargin(ctx, &FuturesChangeMarginRequest{PositionID: futuresExamplePositionID, Amount: 1, Type: FuturesMarginAdd})
		}},
		{name: "SetFuturesAutoAddMargin", call: func(ctx context.Context, ex *Exchange) error {
			return ex.SetFuturesAutoAddMargin(ctx, futuresExamplePositionID, true)
		}},
		{name: "ChangeFuturesLeverage", call: func(ctx context.Context, ex *Exchange) error {
			return ex.ChangeFuturesLeverage(ctx, &FuturesChangeLeverageRequest{PositionID: futuresExamplePositionID, Leverage: 20})
		}},
		{name: "ChangeFuturesPositionMode", call: func(ctx context.Context, ex *Exchange) error {
			return ex.ChangeFuturesPositionMode(ctx, FuturesPositionModeHedge)
		}},
		{name: "ChangeFuturesMultiAssetMode", call: func(ctx context.Context, ex *Exchange) error {
			return ex.ChangeFuturesMultiAssetMode(ctx, true)
		}},
		{name: "CreateFuturesSelfTradePreventionGroup", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateFuturesSelfTradePreventionGroup(ctx, &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: []uint64{45359845, 72009483}})
			return err
		}},
		{name: "UpdateFuturesSelfTradePreventionGroup", call: func(ctx context.Context, ex *Exchange) error {
			return ex.UpdateFuturesSelfTradePreventionGroup(ctx, &FuturesSelfTradePreventionGroupRequest{ConfigName: "stpconfi001", Blacklist: []uint64{45359845}})
		}},
		{name: "DeleteFuturesSelfTradePreventionGroup", call: func(ctx context.Context, ex *Exchange) error {
			return ex.DeleteFuturesSelfTradePreventionGroup(ctx, "stpconfi001")
		}},
		{name: "PlaceFuturesOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceFuturesOrder(ctx, &FuturesOrderRequest{Symbol: "BTC_USDT", Price: 50000, Volume: 1, Leverage: 20, Side: FuturesSideOpenLong, Type: FuturesOrderTypePostOnly, OpenType: FuturesOpenTypeIsolated})
			return err
		}},
		{name: "PlaceFuturesBatchOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceFuturesBatchOrders(ctx, []FuturesOrderRequest{{Symbol: "BTC_USDT", Price: 50000, Volume: 1, Leverage: 20, Side: FuturesSideOpenLong, Type: FuturesOrderTypePostOnly, OpenType: FuturesOpenTypeIsolated}})
			return err
		}},
		{name: "ChaseFuturesOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ChaseFuturesOrder(ctx, 739204819784386560)
			return err
		}},
		{name: "ModifyFuturesOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ModifyFuturesOrder(ctx, &FuturesModifyOrderRequest{OrderID: 739204819784386560, Price: 51000, Volume: 2})
			return err
		}},
		{name: "CancelFuturesOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelFuturesOrders(ctx, []uint64{739204819784386560})
			return err
		}},
		{name: "CancelFuturesOrdersByExternalID", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelFuturesOrdersByExternalID(ctx, []FuturesExternalOrderRequest{{Symbol: "BTC_USDT", ExternalOrderID: "ext_11"}})
			return err
		}},
		{name: "CancelFuturesOrderByExternalID", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelFuturesOrderByExternalID(ctx, futuresTradablePair, "gct-1")
			return err
		}},
		{name: "CancelAllFuturesOrders", call: func(ctx context.Context, ex *Exchange) error {
			return ex.CancelAllFuturesOrders(ctx, futuresTradablePair)
		}},
		{name: "ReverseFuturesPosition", call: func(ctx context.Context, ex *Exchange) error {
			return ex.ReverseFuturesPosition(ctx, &FuturesReversePositionRequest{Symbol: "BTC_USDT", PositionID: futuresExamplePositionID, Volume: 5})
		}},
		{name: "CloseAllFuturesPositions", call: func(ctx context.Context, ex *Exchange) error {
			return ex.CloseAllFuturesPositions(ctx)
		}},
		{name: "GetFuturesOrdersByExternalID", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetFuturesOrdersByExternalID(ctx, []FuturesExternalOrderRequest{{Symbol: "BTC_USDT", ExternalOrderID: "gct-1"}})
			return err
		}},
		{name: "PlaceFuturesPlanOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceFuturesPlanOrder(ctx, &FuturesPlanOrderRequest{Symbol: "BTC_USDT", Price: 50000, Volume: 1, Leverage: 20, Side: FuturesSideOpenLong, OpenType: FuturesOpenTypeIsolated, TriggerPrice: 50000, TriggerType: FuturesTriggerLessOrEqual, ExecuteCycle: FuturesExecuteCycle24Hours, OrderType: FuturesOrderTypeLimit, Trend: FuturesPriceTypeLatest})
			return err
		}},
		{name: "ModifyFuturesPlanOrder", call: func(ctx context.Context, ex *Exchange) error {
			return ex.ModifyFuturesPlanOrder(ctx, &FuturesModifyPlanOrderRequest{Symbol: "BTC_USDT", OrderID: 739206374277809664, TriggerPrice: 101000, Price: 101500, OrderType: FuturesOrderTypeLimit, TriggerType: FuturesTriggerGreaterOrEqual, Trend: FuturesPriceTypeFair})
		}},
		{name: "CancelFuturesPlanOrders", call: func(ctx context.Context, ex *Exchange) error {
			return ex.CancelFuturesPlanOrders(ctx, []FuturesCancelPlanOrderRequest{{Symbol: "BTC_USDT", OrderID: "1"}})
		}},
		{name: "CancelAllFuturesPlanOrders", call: func(ctx context.Context, ex *Exchange) error {
			return ex.CancelAllFuturesPlanOrders(ctx, futuresTradablePair)
		}},
		{name: "PlaceFuturesTakeProfitStopLossOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceFuturesTakeProfitStopLossOrder(ctx, &FuturesTakeProfitStopLossRequest{PositionID: futuresExamplePositionID, Volume: 5, LossTrend: FuturesPriceTypeLatest, ProfitTrend: FuturesPriceTypeFair, StopLossPrice: 100000, TakeProfitPrice: 120000})
			return err
		}},
		{name: "CancelFuturesTakeProfitStopLossOrders", call: func(ctx context.Context, ex *Exchange) error {
			return ex.CancelFuturesTakeProfitStopLossOrders(ctx, []FuturesCancelTakeProfitStopLossRequest{{Symbol: "BTC_USDT", StopPlanOrderID: 1}})
		}},
		{name: "CancelAllFuturesTakeProfitStopLossOrders", call: func(ctx context.Context, ex *Exchange) error {
			return ex.CancelAllFuturesTakeProfitStopLossOrders(ctx, 0, futuresTradablePair)
		}},
		{name: "ModifyFuturesLimitOrderTakeProfitStopLoss", call: func(ctx context.Context, ex *Exchange) error {
			return ex.ModifyFuturesLimitOrderTakeProfitStopLoss(ctx, &FuturesModifyTakeProfitStopLossRequest{OrderID: 739204819784386560, StopLossPrice: 100000})
		}},
		{name: "ModifyFuturesTakeProfitStopLossOrder", call: func(ctx context.Context, ex *Exchange) error {
			return ex.ModifyFuturesTakeProfitStopLossOrder(ctx, &FuturesModifyTakeProfitStopLossRequest{StopPlanOrderID: 357859177, TakeProfitPrice: 125000, ProfitTrend: FuturesPriceTypeIndex})
		}},
		{name: "ModifyFuturesPlanOrderTakeProfitStopLoss", call: func(ctx context.Context, ex *Exchange) error {
			return ex.ModifyFuturesPlanOrderTakeProfitStopLoss(ctx, &FuturesModifyPlanOrderTakeProfitStopLossRequest{Symbol: "BTC_USDT", OrderID: 739206374277809664, LossTrend: FuturesPriceTypeLatest, StopLossPrice: 95000})
		}},
		{name: "PlaceFuturesTrailingOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceFuturesTrailingOrder(ctx, &FuturesTrailingOrderRequest{Symbol: "BTC_USDT", Leverage: 20, Side: FuturesSideOpenLong, Volume: 1, OpenType: FuturesOpenTypeIsolated, Trend: FuturesPriceTypeLatest, BackType: FuturesCallbackPercentage, BackValue: 0.02, PositionMode: FuturesPositionModeHedge})
			return err
		}},
		{name: "CancelFuturesTrailingOrder", call: func(ctx context.Context, ex *Exchange) error {
			return ex.CancelFuturesTrailingOrder(ctx, futuresTradablePair, 739628779353703936)
		}},
		{name: "ModifyFuturesTrailingOrder", call: func(ctx context.Context, ex *Exchange) error {
			return ex.ModifyFuturesTrailingOrder(ctx, &FuturesModifyTrailingOrderRequest{Symbol: "DOGE_USDT", TrackOrderID: 739628779353703936, Trend: FuturesPriceTypeFair, ActivePrice: 0.19, BackType: FuturesCallbackAbsolute, BackValue: 0.001, Volume: 50})
		}},
		{name: "GetFuturesAccountAssets", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetFuturesAccountAssets(ctx)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, func(http.ResponseWriter, *http.Request) {
				assert.Fail(t, "no request should reach the venue the answers are not dropped from")
			})
			handler, requests := countRequests(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "refused", http.StatusTeapot)
			})
			venue := httptest.NewTestServer(t, handler)
			require.NoError(t, ex.SetHTTPClient(&http.Client{Transport: &dropAnswerTransport{next: venue.Client().Transport, drops: 1, err: droppedAnswerError{}}}), "SetHTTPClient must not error")
			for _, ep := range []exchange.URL{exchange.RestSpot, exchange.RestFutures} {
				require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(ep.String(), venue.URL), "SetRunningURL must not error for %s", ep)
			}
			err := tc.call(t.Context(), ex)
			if tc.retried {
				assert.ErrorIs(t, err, request.ErrBadStatus, "the call should return the answer to the request sent again")
				assert.EqualValues(t, 2, requests.Load(), "a request changing nothing more when sent twice should be sent again when its answer times out")
				return
			}
			assert.ErrorIs(t, err, droppedAnswerError{}, "the call should return the timeout")
			assert.EqualValues(t, 1, requests.Load(), "a request changing the account should be sent once, as the venue may have acted on it")
		})
	}
}

// venueCredentials are the ones spotHandler and futuresHandler check that private requests are signed with
var venueCredentials = &accounts.Credentials{Key: "test-key", Secret: "test-secret"}

// newPrivateTestExchange builds an isolated Exchange whose spot and futures REST endpoints point at a local
// httptest server returning recorded (fixture) MEXC responses, so the private response mapping is exercised without
// live keys. It signs with venueCredentials, which are dummy
func newPrivateTestExchange(t *testing.T, handler http.HandlerFunc) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.SetCredentials(venueCredentials)
	checkLimits(ex, t.Errorf)
	// Code asking again until a reply changes can run until go test's timeout, so past this bound the venue refuses
	// the request and fails the test; code that returns on the refusal then fails promptly
	const requestLimit = 100
	var requests atomic.Int32
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) > requestLimit {
			t.Errorf("the test venue received more than %d requests, the last for %s", requestLimit, r.URL)
			http.Error(w, "request limit reached", http.StatusBadRequest)
			return
		}
		handler(w, r)
	}))
	require.NoError(t, ex.SetHTTPClient(srv.Client()), "SetHTTPClient must not error")
	b := ex.GetBase()
	b.SkipAuthCheck = true
	require.NoError(t, b.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), srv.URL), "SetRunningURL must not error")
	require.NoError(t, b.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), srv.URL), "SetRunningURL must not error")
	require.NoError(t, ex.setEnabledPairs(spotTradablePair), "setEnabledPairs must not error")
	return ex
}

// liveAccess states what a test needs to run against the venue when built with -tags mock_test_off
type liveAccess uint8

const (
	// livePublic tests call public endpoints only and run live without credentials
	livePublic liveAccess = iota
	// liveReadOnly tests send no request that changes account state, beyond listen keys of their own, and run live once
	// credentials are set
	liveReadOnly
	// liveManipulatesOrders tests can send requests that change account state, such as an order, a position or margin
	// setting, an API key, a sub-account or a transfer, and also need canManipulateRealOrders
	liveManipulatesOrders
	// liveUnavailable tests run against a local venue only, as no live account gives their replies: records it doesn't
	// hold, a refusal, or nothing at all for a request which must never be sent
	liveUnavailable
)

// testExchangeFor returns the exchange a private test runs against. In mock mode it is an isolated
// instance serving the handler's recorded responses, so the test can assert the exact payload and
// values. Built with -tags mock_test_off it is the live instance, skipped unless the access the test
// needs is configured; a live test asserts the shape of the venue's response rather than the recorded
// values.
func testExchangeFor(t *testing.T, handler http.HandlerFunc, access liveAccess) *Exchange {
	t.Helper()
	if mockTests {
		return newPrivateTestExchange(t, handler)
	}
	switch access {
	case liveReadOnly:
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	case liveManipulatesOrders:
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	case liveUnavailable:
		t.Skip("the case needs replies only a local venue gives")
	}
	return e
}

// countRequests returns a handler counting the requests it passes to handler, and the count
func countRequests(handler http.HandlerFunc) (http.HandlerFunc, *atomic.Int32) {
	requests := new(atomic.Int32)
	return func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		handler(w, r)
	}, requests
}

// countPosts is countRequests for the POSTs alone, for a test of a call which reads before it sends one
func countPosts(handler http.HandlerFunc) (http.HandlerFunc, *atomic.Int32) {
	posted, posts := countRequests(handler)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posted(w, r)
			return
		}
		handler(w, r)
	}, posts
}

// assertFuturesRefusalReturned checks call, sending one request to a futures venue that refuses it, returns the refusal
// with its code and message
func assertFuturesRefusalReturned(t *testing.T, call func(*Exchange) error) {
	t.Helper()
	handler, requests := countRequests(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":false,"code":602,"message":"Signature verification failed!"}`))
	})
	err := call(testExchangeFor(t, handler, liveUnavailable))
	assert.ErrorIs(t, err, errFuturesRequestFailed, "the venue's refusal should be returned")
	assert.ErrorContains(t, err, "code 602: Signature verification failed!", "the refusal should carry the venue's code and message")
	assert.EqualValues(t, 1, requests.Load(), "the refused request should be sent once")
}

// assertSpotRefusalReturned checks call, sending one request to a spot venue that refuses it, returns the refusal with
// its code and message
func assertSpotRefusalReturned(t *testing.T, call func(*Exchange) error) {
	t.Helper()
	handler, requests := countRequests(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":700002,"msg":"Signature for this request is not valid"}`))
	})
	err := call(testExchangeFor(t, handler, liveUnavailable))
	refusal, ok := tradeRefusal(err)
	assert.Truef(t, ok, "the venue's refusal should be returned, not %v", err)
	assert.Equal(t, tradeVenueRefusal{Code: 700002, Message: "Signature for this request is not valid"}, refusal, "the refusal should carry the venue's code and message")
	assert.EqualValues(t, 1, requests.Load(), "the refused request should be sent once")
}

// testRefusalReturned checks for each asset that call, sending one request, returns the venue's refusal of it
func testRefusalReturned(t *testing.T, call func(ctx context.Context, ex *Exchange, p currency.Pair, a asset.Item) error) {
	t.Helper()
	for _, tc := range []struct {
		pair           currency.Pair
		asset          asset.Item
		assertReturned func(*testing.T, func(*Exchange) error)
	}{
		{spotTradablePair, asset.Spot, assertSpotRefusalReturned},
		{futuresTradablePair, asset.Futures, assertFuturesRefusalReturned},
	} {
		t.Run("a "+tc.asset.String()+" venue refusal is returned", func(t *testing.T) {
			t.Parallel()
			tc.assertReturned(t, func(ex *Exchange) error { return call(t.Context(), ex, tc.pair, tc.asset) })
		})
	}
}

// liveExchange returns the live instance for a test's live case, which runs only when built with -tags mock_test_off,
// and then only with the access it needs
func liveExchange(t *testing.T, access liveAccess) *Exchange {
	t.Helper()
	if mockTests {
		t.Skip("live cases run only with -tags mock_test_off")
	}
	return testExchangeFor(t, nil, access)
}

// skipUnlessMarketMaker skips a live case of an endpoint MEXC serves only to market maker accounts, unless the test
// account is one
func skipUnlessMarketMaker(t *testing.T) {
	t.Helper()
	if !marketMakerAccount {
		t.Skip("MEXC serves this endpoint only to market maker accounts")
	}
}

// skipWithoutSubAccount skips a live case of an endpoint MEXC serves only to a master account about one of its
// sub-accounts, unless the test settings name one
func skipWithoutSubAccount(t *testing.T) {
	t.Helper()
	if liveSubAccount == "" {
		t.Skip("MEXC serves this endpoint only to a master account, about a sub-account liveSubAccount names")
	}
}

// liveRestingBuyPrice is a BTC_USDT price far below the market, so a live post-only buy at it rests unfilled, or is
// refused by the venue's price limits
const liveRestingBuyPrice = 1000

// futuresFirstMeritsCode starts the range of MEXC's futures error codes for a request refused on its merits; the codes
// below it refuse the request itself
const futuresFirstMeritsCode = 2000

var (
	errRequestRefused  = errors.New("the venue refused the request itself")
	errUnexpectedOrder = errors.New("the venue returned another order")
	futuresRefusalCode = regexp.MustCompile(`code (\d+):`)
)

// answeredOnMerits returns nil for a live futures request the venue took, or refused on its merits, as it refuses an
// order or position the account doesn't hold. The venue's codes below 2000 refuse the request itself, such as one it
// couldn't read, authenticate, authorise or verify, one over the rate limit or sent during an outage, or one naming no
// account, contract or valid amount. So do a few higher ones, which outcomeOnMerits lists. A batch's errors, joined,
// are answered on their merits only when each is
func answeredOnMerits(err error) error {
	var joined interface{ Unwrap() []error }
	switch {
	case err == nil:
		return nil
	case errors.As(err, &joined):
		for _, part := range joined.Unwrap() {
			if partErr := answeredOnMerits(part); partErr != nil {
				if errors.Is(partErr, errRequestRefused) {
					return fmt.Errorf("%w: %w", errRequestRefused, err)
				}
				return err
			}
		}
		return nil
	case errors.Is(err, errFuturesRequestFailed):
		matches := futuresRefusalCode.FindAllStringSubmatch(err.Error(), -1)
		if len(matches) == 0 {
			return fmt.Errorf("%w: %w", errRequestRefused, err)
		}
		for _, match := range matches {
			if code, convErr := strconv.ParseUint(match[1], 10, 64); convErr != nil || code == 0 || !outcomeOnMerits(code) {
				return fmt.Errorf("%w: %w", errRequestRefused, err)
			}
		}
		return nil
	default:
		return err
	}
}

// outcomeOnMerits reports whether an order's error code in a batch reply is a success or a refusal on its merits
func outcomeOnMerits(code uint64) bool {
	switch code {
	case 2037, 2058, 3016, 3017, 3018, 3019, 6022, 9901, 9910, 9999, 11444:
		// MEXC's codes for trading too frequently, an operation that timed out, a trading or network error and a feature
		// that is unavailable for now, which say nothing of the order
		return false
	}
	return code == 0 || code >= futuresFirstMeritsCode
}

func TestOutcomeOnMerits(t *testing.T) {
	t.Parallel()
	for code, exp := range map[uint64]bool{
		0: true, 1: false, 510: false, 1999: false, 2000: true, 2036: true, 2037: false, 2038: true, 2040: true, 2055: true,
		2057: true, 2058: false, 2059: true, 3015: true, 3016: false, 3017: false, 3018: false, 3019: false, 3020: true,
		5002: true, 6021: true, 6022: false, 6023: true, 9900: true, 9901: false, 9902: true, 9909: true, 9910: false,
		9911: true, 9998: true, 9999: false, 10000: true, 11443: true, 11444: false, 11445: true,
	} {
		t.Run(strconv.FormatUint(code, 10), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, outcomeOnMerits(code), "only a success or a refusal of the order should be an outcome on its merits")
		})
	}
}

// refusedAsAbsentOrder reports whether the venue refused a request for naming an order it does not hold, which MEXC
// codes 2040, and for nothing else
func refusedAsAbsentOrder(err error) bool {
	if errors.Is(err, errFuturesRequestFailed) {
		matches := futuresRefusalCode.FindAllStringSubmatch(err.Error(), -1)
		return len(matches) == 1 && matches[0][1] == "2040"
	}
	return false
}

func TestRefusedAsAbsentOrder(t *testing.T) {
	t.Parallel()
	refused := func(text string) error { return fmt.Errorf("%w: %s", errFuturesRequestFailed, text) }
	for name, tc := range map[string]struct {
		err    error
		absent bool
	}{
		"order not held":         {refused("code 2040: Order does not exist"), true},
		"another merits refusal": {refused("code 2001: Order direction error"), false},
		"a request refusal":      {refused("code 602: Confirming signature failed"), false},
		"two codes":              {refused("code 2040: Order does not exist, code 602: unsigned"), false},
		"no code":                {refused("Order does not exist"), false},
		"a longer code":          {refused("code 20400: refused"), false},
		"not from the venue":     {errors.New("code 2040: Order does not exist"), false},
		"no error":               {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.absent, refusedAsAbsentOrder(tc.err), "only the venue's refusal of an order it does not hold should report the order absent")
		})
	}
}

func TestAnsweredOnMerits(t *testing.T) {
	t.Parallel()
	refused := func(text string) error { return fmt.Errorf("%w: %s", errFuturesRequestFailed, text) }
	coded := errors.New("decoding: code 2040: unexpected end")
	wrappedCoded := fmt.Errorf("decoding %w: code 2040: unexpected end", io.ErrUnexpectedEOF)
	for name, tc := range map[string]struct {
		err error
		// exp is an error the result wraps, or nil for a request answered on its merits
		exp error
	}{
		"taken":                          {nil, nil},
		"order not held":                 {refused("code 2040: Order does not exist"), nil},
		"batch order not held":           {refused("order 1: code 2040: order not exist"), nil},
		"position not held":              {refused("code 2009: Position is nonexistent or closed"), nil},
		"lowest merits code":             {refused("code 2000: refused"), nil},
		"unsigned":                       {refused("code 602: Confirming signature failed"), errRequestRefused},
		"parameter error":                {refused("code 600: Parameter error"), errRequestRefused},
		"no contract":                    {refused("code 1001: Contract does not exist"), errRequestRefused},
		"highest request code":           {refused("code 1999: refused"), errRequestRefused},
		"too frequent":                   {refused("code 2037: Trading too frequent, please try again later"), errRequestRefused},
		"timed out":                      {refused("code 3017: BTC_USDT trigger order timed out"), errRequestRefused},
		"refusal coded 0":                {refused("code 0: unsuccessful envelope"), errRequestRefused},
		"no code":                        {refused("refused"), errRequestRefused},
		"oversized code":                 {refused("code 99999999999999999999: refused"), errRequestRefused},
		"a request code after a merit":   {refused("order 1: code 2040: order not exist, order 2: code 602: unsigned"), errRequestRefused},
		"batch refused on its merits":    {common.AppendError(refused("order 1: code 2040: order not exist"), refused("order 2: code 2041: cancelled")), nil},
		"batch with a request refusal":   {common.AppendError(refused("order 1: code 2040: order not exist"), refused("code 602: unsigned")), errRequestRefused},
		"batch with an error of its own": {common.AppendError(refused("order 1: code 2040: order not exist"), errCancelOutcomeMissing), errCancelOutcomeMissing},
		"not from the venue":             {io.ErrUnexpectedEOF, io.ErrUnexpectedEOF},
		"not from the venue, coded":      {coded, coded},
		"wrapping another error, coded":  {wrappedCoded, wrappedCoded},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := answeredOnMerits(tc.err)
			switch {
			case tc.exp == nil:
				assert.NoError(t, err, "a request the venue took or refused on its merits should be answered")
			case errors.Is(tc.err, errFuturesRequestFailed):
				assert.ErrorIs(t, err, tc.exp, "a request the venue didn't answer on its merits should be reported")
				assert.ErrorIs(t, err, tc.err, "the venue's own error should be kept")
			default:
				assert.Same(t, tc.err, err, "an error not from the venue should be returned as it is")
			}
		})
	}
}

// futuresExamplePositionID is the position MEXC's documentation examples name, which the live cases change only once
// skipIfExamplePositionHeld finds the account doesn't hold it
const futuresExamplePositionID = 1109973831

// skipIfExamplePositionHeld skips a live case naming the documentation's example position when the account holds that
// position, which the case would change
func skipIfExamplePositionHeld(t *testing.T, ex *Exchange) {
	t.Helper()
	id := strconv.FormatUint(futuresExamplePositionID, 10)
	positions, err := ex.GetFuturesOpenPositions(t.Context(), currency.EMPTYPAIR, id)
	require.NoError(t, err, "GetFuturesOpenPositions must not error")
	if slices.ContainsFunc(positions, func(p *FuturesPositionResponse) bool { return p != nil && p.PositionID.Is(futuresExamplePositionID) }) {
		t.Skipf("the account holds position %s, which this would change", id)
	}
}

func TestSkipIfExamplePositionHeld(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		positions string
		skipped   bool
	}{
		"no position held":                       {positions: `[]`},
		"another position held":                  {positions: `[{"positionId":1109973832}]`},
		"example position held":                  {positions: `[{"positionId":1109973831}]`, skipped: true},
		"example position held, zero-padded":     {positions: `[{"positionId":"01109973831"}]`, skipped: true},
		"example position held, partly closed":   {positions: `[{"positionId":1109973831,"state":1,"holdVol":3,"closeVol":2}]`, skipped: true},
		"example position after another held":    {positions: `[{"positionId":1109973832},{"positionId":1109973831}]`, skipped: true},
		"null entry before the example position": {positions: `[null,{"positionId":1109973831}]`, skipped: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "private/position/open_positions",
				query:  "positionId=1109973831",
				data:   tc.positions,
			}), liveUnavailable)
			reached := false
			// Serial: the case reads reached as soon as this returns
			t.Run("guarded case", func(t *testing.T) {
				skipIfExamplePositionHeld(t, ex)
				reached = true
			})
			assert.Equalf(t, !tc.skipped, reached, "the guarded case should run only while the example position is not held, here with %s", name)
		})
	}
}

// futuresOrderFinishedStates are the states of an order that no longer rests: filled, cancelled and invalid
var futuresOrderFinishedStates = []uint8{FuturesOrderStateFilled, FuturesOrderStateCancelled, FuturesOrderStateInvalid}

// skipIfOrderOpen skips a live case naming an order by ID when the account holds that order unfinished, which the case
// would change
func skipIfOrderOpen(t *testing.T, ex *Exchange, orderID uint64) {
	t.Helper()
	id := strconv.FormatUint(orderID, 10)
	o, err := ex.GetFuturesOrder(t.Context(), id)
	held, err := heldUnfinished(id, o, err)
	require.NoError(t, err, "GetFuturesOrder must read the order or report the venue does not hold it")
	if held {
		t.Skipf("the account holds order %s unfinished, which this would change", id)
	}
}

// heldUnfinished reports whether a read of the order id names found the account holding it unfinished. A read the venue
// refused, other than as an order it does not hold, or one returning another order, is an error, as the order may be
// held
func heldUnfinished(id string, o *FuturesOrderResponse, err error) (bool, error) {
	switch {
	case refusedAsAbsentOrder(err):
		return false, nil
	case err != nil:
		return false, err
	case o == nil:
		return false, nil
	case o.OrderID.String() != id:
		return false, fmt.Errorf("%w: order %s read back as %s", errUnexpectedOrder, id, o.OrderID)
	}
	return !slices.Contains(futuresOrderFinishedStates, o.State), nil
}

func TestHeldUnfinished(t *testing.T) {
	t.Parallel()
	const id = "739204819784386560"
	read := func(state uint8) *FuturesOrderResponse { return &FuturesOrderResponse{OrderID: id, State: state} }
	refused := fmt.Errorf("%w: code 2001: refused", errFuturesRequestFailed)
	for name, tc := range map[string]struct {
		order *FuturesOrderResponse
		err   error
		held  bool
		exp   error
	}{
		"pending":                {order: read(FuturesOrderStatePending), held: true},
		"unfilled":               {order: read(FuturesOrderStateUnfilled), held: true},
		"filled":                 {order: read(FuturesOrderStateFilled)},
		"cancelled":              {order: read(FuturesOrderStateCancelled)},
		"invalid":                {order: read(FuturesOrderStateInvalid)},
		"no state":               {order: read(0), held: true},
		"unknown state":          {order: read(6), held: true},
		"nothing returned":       {},
		"not held":               {err: fmt.Errorf("%w: code 2040: Order does not exist", errFuturesRequestFailed)},
		"read refused otherwise": {err: refused, exp: refused},
		"read failed":            {err: io.ErrUnexpectedEOF, exp: io.ErrUnexpectedEOF},
		"another order":          {order: &FuturesOrderResponse{OrderID: "1", State: FuturesOrderStateCancelled}, exp: errUnexpectedOrder},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			held, err := heldUnfinished(id, tc.order, tc.err)
			require.ErrorIs(t, err, tc.exp, "heldUnfinished must report a read that cannot show the order absent or finished")
			assert.Equal(t, tc.held, held, "only an order read back unfinished should be held")
		})
	}
}

// skipIfOrdersOpen skips a live case naming a plan, take-profit and stop-loss or trailing order by ID while the account
// holds open orders of that kind, any of which the case could change. The venue lists such orders only by page, so
// the case does not look for the one it names
func skipIfOrdersOpen(t *testing.T, ex *Exchange, kind string, open func(*FuturesOpenOrderCountsResponse) uint64) {
	t.Helper()
	counts, err := ex.GetFuturesOpenOrderCounts(t.Context())
	require.NoError(t, err, "GetFuturesOpenOrderCounts must not error")
	require.NotNil(t, counts, "GetFuturesOpenOrderCounts must return the counts")
	if open(counts) > 0 {
		t.Skipf("the account holds open %s orders, which this could change", kind)
	}
}

// absentGroupName returns a self-trade prevention group name made up for a live case and checked to name no group
// the account holds, so that changing or deleting it changes nothing
func absentGroupName(t *testing.T, ex *Exchange) string {
	t.Helper()
	name := "gct" + strconv.FormatInt(time.Now().UnixNano(), 36)
	groups, err := ex.GetFuturesSelfTradePreventionGroups(t.Context(), "")
	require.NoError(t, err, "GetFuturesSelfTradePreventionGroups must list the account's groups")
	require.False(t, slices.ContainsFunc(groups, func(g *FuturesSelfTradePreventionGroupResponse) bool { return g != nil && g.GroupName == name }),
		"the made-up group name must name no group the account holds")
	return name
}

// assertLiveOrdersGone checks that the orders a live case placed rest no longer once it cancelled them, whichever
// cancel took them first, as a parallel live cancel-all may
func assertLiveOrdersGone(ctx context.Context, t *testing.T, ex *Exchange, orderIDs ...uint64) {
	t.Helper()
	for _, id := range orderIDs {
		o, err := ex.GetFuturesOrder(ctx, strconv.FormatUint(id, 10))
		assert.Truef(t, futuresOrderGone(o, err), "order %d should no longer rest once cancelled: read back %v, %v", id, o, err)
	}
}

// futuresOrderGone reports whether an order read back after its cancel no longer rests: the venue refused the read as
// one for an order it does not hold, or returned the order filled, cancelled or invalid
func futuresOrderGone(o *FuturesOrderResponse, err error) bool {
	if err != nil {
		return refusedAsAbsentOrder(err)
	}
	return o != nil && slices.Contains(futuresOrderFinishedStates, o.State)
}

func TestFuturesOrderGone(t *testing.T) {
	t.Parallel()
	read := func(state uint8) *FuturesOrderResponse {
		return &FuturesOrderResponse{OrderID: "739113577038255616", State: state}
	}
	for name, tc := range map[string]struct {
		order *FuturesOrderResponse
		err   error
		gone  bool
	}{
		"filled":                 {order: read(FuturesOrderStateFilled), gone: true},
		"cancelled":              {order: read(FuturesOrderStateCancelled), gone: true},
		"invalid":                {order: read(FuturesOrderStateInvalid), gone: true},
		"pending":                {order: read(FuturesOrderStatePending)},
		"unfilled":               {order: read(FuturesOrderStateUnfilled)},
		"no state":               {order: read(0)},
		"unknown state":          {order: read(6)},
		"not held":               {err: fmt.Errorf("%w: code 2040: Order does not exist", errFuturesRequestFailed), gone: true},
		"read refused otherwise": {err: fmt.Errorf("%w: code 2001: refused", errFuturesRequestFailed)},
		"read failed":            {err: io.ErrUnexpectedEOF},
		"nothing returned":       {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.gone, futuresOrderGone(tc.order, tc.err), "only an order the venue no longer holds, or holds finished, should be gone")
		})
	}
}

// futuresRoute is a recorded futures reply to a request. A route serves the requests of its method and path which carry
// its query and its body, where it names them
type futuresRoute struct {
	method string
	// path follows /api/v1/
	path string
	// query is the request's encoded query; a request to a route without one carries none, unless anyQuery is set
	query string
	// anyQuery serves the route's requests whatever their query, for a test that checks it another way or not at all
	anyQuery bool
	// body is the request's JSON body, compared as JSON; a request to a route without one carries none, unless anyBody
	// is set
	body string
	// anyBody serves the route's requests whatever their body, for a test that checks it another way or not at all
	anyBody bool
	// data is the reply's data member; a reply without one carries none
	data string
	// envelope is the reply's members besides data, for an endpoint whose documented reply differs from the default
	envelope string
}

// matches reports whether the route serves a request
func (f *futuresRoute) matches(t *testing.T, r *http.Request, body []byte) bool {
	t.Helper()
	if r.Method != f.method || r.URL.Path != "/api/v1/"+f.path || (!f.anyQuery && r.URL.RawQuery != f.query) {
		return false
	}
	if f.anyBody {
		return true
	}
	if f.body == "" {
		return len(body) == 0
	}
	// The handler runs off the test's goroutine, where a require would not stop the test
	want, err := exactJSON([]byte(f.body))
	if !assert.NoError(t, err, "the route's body should be JSON") {
		return false
	}
	got, err := exactJSON(body)
	return err == nil && reflect.DeepEqual(want, got)
}

// exactNumber is a JSON number held as its exact rational value
type exactNumber string

// exactJSON decodes JSON as unmarshalling into an any does, but keeps each number exact: as float64s, order IDs above
// 2^53 such as 739206374277809664 and 739206374277809665 compare equal
func exactJSON(data []byte) (any, error) {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	switch v.(type) {
	case map[string]any:
		var members map[string]json.RawMessage
		if err := json.Unmarshal(data, &members); err != nil {
			return nil, err
		}
		object := make(map[string]any, len(members))
		for name, member := range members {
			var err error
			if object[name], err = exactJSON(member); err != nil {
				return nil, err
			}
		}
		return object, nil
	case []any:
		var elements []json.RawMessage
		if err := json.Unmarshal(data, &elements); err != nil {
			return nil, err
		}
		list := make([]any, len(elements))
		for i, element := range elements {
			var err error
			if list[i], err = exactJSON(element); err != nil {
				return nil, err
			}
		}
		return list, nil
	case float64:
		n, _ := new(big.Rat).SetString(string(bytes.TrimSpace(data))) // every JSON number is a valid rational
		return exactNumber(n.RatString()), nil
	}
	return v, nil
}

// stampedWhileOpen reports whether a request's millisecond timestamp falls in the time its venue has been open. Its age
// alone is then no sign of a wrong clock, as a venue can read a request late while many tests run at once
func stampedWhileOpen(opened time.Time, timestamp int64) bool {
	return timestamp >= opened.UnixMilli() && timestamp <= time.Now().UnixMilli()
}

// routeHandler returns a handler which serves each request by the first route it matches. It reports a request no route
// matches and a second write to a route, as one sent again can place an order or move funds a second time
func routeHandler[R any](t *testing.T, routes []R, matches func(*R, *http.Request, []byte) bool, serve func(*R, http.ResponseWriter, *http.Request, []byte)) http.HandlerFunc {
	t.Helper()
	var writes sync.Map
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err, "reading the request body should not error") {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		i := slices.IndexFunc(routes, func(route R) bool { return matches(&route, r, body) })
		if i == -1 {
			t.Errorf("unexpected request %s %s %s", r.Method, r.URL, body)
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		if r.Method != http.MethodGet {
			if _, again := writes.LoadOrStore(i, true); again {
				t.Errorf("repeated request %s %s %s", r.Method, r.URL, body)
			}
		}
		serve(&routes[i], w, r, body)
	}
}

// futuresHandler serves recorded futures replies as routeHandler does, and checks each private request is signed
func futuresHandler(t *testing.T, routes ...futuresRoute) http.HandlerFunc {
	t.Helper()
	opened := time.Now()
	matches := func(f *futuresRoute, r *http.Request, body []byte) bool { return f.matches(t, r, body) }
	return routeHandler(t, routes, matches, func(f *futuresRoute, w http.ResponseWriter, r *http.Request, body []byte) {
		if strings.HasPrefix(f.path, "private/") {
			assertFuturesSigned(t, r, body, venueCredentials, opened)
		} else {
			assert.Emptyf(t, r.Header.Get("ApiKey"), "%s is public, so it should be sent without the API key", f.path)
		}
		envelope := `"success":true,"code":0`
		if f.envelope != "" {
			envelope = f.envelope
		}
		reply := `{` + envelope + `}`
		if f.data != "" {
			reply = `{` + envelope + `,"data":` + f.data + `}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	})
}

// assertFuturesSigned checks a private futures request carries creds' key, a time within 10 seconds of now or since its
// venue opened, and the signature MEXC verifies: a hex HMAC-SHA256 of the key, the request time and the query, or the
// body of a POST
func assertFuturesSigned(t *testing.T, r *http.Request, body []byte, creds *accounts.Credentials, opened time.Time) {
	t.Helper()
	requestTime, err := strconv.ParseInt(r.Header.Get("Request-Time"), 10, 64)
	if assert.NoErrorf(t, err, "%s's request time should be a number", r.URL.Path) && !stampedWhileOpen(opened, requestTime) {
		assert.InDeltaf(t, time.Now().UnixMilli(), requestTime, 10000, "%s should be stamped with the current time in milliseconds, as MEXC by default refuses one more than 10 seconds off its clock", r.URL.Path)
	}
	signed := r.URL.RawQuery
	if r.Method == http.MethodPost {
		signed = string(body)
	}
	mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte(creds.Key+r.Header.Get("Request-Time")+signed), []byte(creds.Secret))
	assert.NoError(t, err, "GetHMAC should not error")
	assert.Equalf(t, creds.Key, r.Header.Get("ApiKey"), "%s should carry the API key", r.URL.Path)
	assert.Equalf(t, hex.EncodeToString(mac), r.Header.Get("Signature"), "%s should be signed over the key, the request time and its parameters", r.URL.Path)
}

// spotRoute is a documented spot reply to a request. A route serves the requests of its method and path which carry
// exactly its parameters, besides those signing a private request, and its body, where it names one
type spotRoute struct {
	method string
	// path follows /api/v3/
	path string
	// params are the request's query parameters, besides those signing it
	params url.Values
	// body is the request's JSON body, compared as JSON
	body string
	// public routes serve requests sent without a key or signature
	public bool
	// status is the reply's HTTP status, 200 when unset
	status int
	reply  string
}

// matches reports whether the route serves a request
func (s *spotRoute) matches(r *http.Request, body []byte) bool {
	if r.Method != s.method || r.URL.EscapedPath() != "/api/v3/"+s.path {
		return false
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return false
	}
	if !s.public {
		for _, key := range []string{"signature", "timestamp", "recvWindow"} {
			delete(query, key)
		}
	}
	if !maps.EqualFunc(query, s.params, slices.Equal) {
		return false
	}
	if s.body == "" {
		return len(body) == 0
	}
	want, err := exactJSON([]byte(s.body))
	if err != nil {
		return false
	}
	got, err := exactJSON(body)
	return err == nil && reflect.DeepEqual(want, got)
}

// recordedData returns the data member of the reply testdata/http.json records to a public GET of path with query
func recordedData(t *testing.T, path, query string) string {
	t.Helper()
	contents, err := os.ReadFile("testdata/http.json")
	require.NoError(t, err, "ReadFile must not error")
	var recorded mock.VCRMock
	require.NoError(t, json.Unmarshal(contents, &recorded), "Unmarshal must not error for the recorded replies")
	for _, reply := range recorded.Routes[path][http.MethodGet] {
		if reply.QueryString != query {
			continue
		}
		var envelope struct {
			Data json.RawMessage `json:"data"`
		}
		require.NoError(t, json.Unmarshal(reply.Data, &envelope), "Unmarshal must not error for a recorded reply")
		return string(envelope.Data)
	}
	require.FailNowf(t, "the reply must be recorded", "testdata/http.json must record GET %s?%s", path, query)
	return ""
}

// spotHandler serves documented spot replies as routeHandler does. It checks each private request carries the API key
// once, a receive window of 5000 ms, a millisecond timestamp MEXC's time check accepts or that falls in the time since
// the handler was made, and a hex HMAC-SHA256 signature of the query string before it and the body
func spotHandler(t *testing.T, routes ...spotRoute) http.HandlerFunc {
	t.Helper()
	opened := time.Now()
	return routeHandler(t, routes, (*spotRoute).matches, func(s *spotRoute, w http.ResponseWriter, r *http.Request, body []byte) {
		if s.public {
			assert.Emptyf(t, r.Header.Values("X-MEXC-APIKEY"), "%s should carry no API key", s.path)
		} else {
			assertSpotSigned(t, r, body, venueCredentials, opened)
		}
		w.Header().Set("Content-Type", "application/json")
		if s.status != 0 {
			w.WriteHeader(s.status)
		}
		_, _ = w.Write([]byte(s.reply))
	})
}

// assertSpotSigned checks a private spot request carries creds' key once, a timestamp MEXC's time check accepts or that
// falls in the time since its venue opened, and the signature of its query string and body
func assertSpotSigned(t *testing.T, r *http.Request, body []byte, creds *accounts.Credentials, opened time.Time) {
	t.Helper()
	assert.Equal(t, []string{creds.Key}, r.Header.Values("X-MEXC-APIKEY"), "a private request should carry the API key once")
	query, err := url.ParseQuery(r.URL.RawQuery)
	if !assert.NoError(t, err, "the request's query should parse") {
		return
	}
	for _, key := range []string{"signature", "timestamp", "recvWindow"} {
		assert.Lenf(t, query[key], 1, "the request should send one %s", key)
	}
	assert.Equal(t, "5000", query.Get("recvWindow"), "the request should send MEXC's receive window of 5000 ms")
	timestamp, err := strconv.ParseInt(query.Get("timestamp"), 10, 64)
	if assert.NoError(t, err, "the timestamp should be a number") && !stampedWhileOpen(opened, timestamp) {
		now := time.Now()
		assert.Truef(t, spotTimestampAccepted(now, timestamp), "the timestamp should be the request's time in milliseconds, within MEXC's receive window, not %d ms old", now.UnixMilli()-timestamp)
	}
	signed, signature, found := strings.Cut(r.URL.RawQuery, "&signature=")
	if !assert.True(t, found, "the signature should follow the request's other parameters") {
		return
	}
	mac, err := crypto.GetHMAC(crypto.HashSHA256, append([]byte(signed), body...), []byte(creds.Secret))
	if assert.NoError(t, err, "GetHMAC should not error") {
		assert.Equal(t, hex.EncodeToString(mac), signature, "the signature should be the HMAC of the query string sent before it and the body")
	}
}

// spotTimestampAccepted reports whether MEXC's time check, which compares whole milliseconds, accepts a request stamped
// at timestamp when its clock reads now: one a second or more ahead, or older than the 5000 ms receive window, is refused
func spotTimestampAccepted(now time.Time, timestamp int64) bool {
	age := now.UnixMilli() - timestamp
	return age > -1000 && age <= 5000
}

func TestSpotTimestampAccepted(t *testing.T) {
	t.Parallel()
	// Half a millisecond into MEXC's millisecond, where a finer comparison misjudges both edges
	now := time.UnixMilli(1764720000000).Add(500 * time.Microsecond)
	for name, tc := range map[string]struct {
		timestamp int64
		exp       bool
	}{
		"stamped now":                   {1764720000000, true},
		"999 ms ahead":                  {1764720000999, true},
		"a second ahead":                {1764720001000, false},
		"as old as the window":          {1764719995000, true},
		"a millisecond past the window": {1764719994999, false},
		"in seconds":                    {1764720000, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, spotTimestampAccepted(now, tc.timestamp), "spotTimestampAccepted should agree with MEXC's time check")
		})
	}
}

func TestSpotRouteMatches(t *testing.T) {
	t.Parallel()
	query := &spotRoute{method: http.MethodGet, path: "capital/withdraw/address", params: url.Values{"coin": {"USDT"}, "page": {"2"}}}
	signedBody := &spotRoute{method: http.MethodPost, path: "broker/sub-account/apiKey", body: `{"subAccount":"sub","permissions":"SPOT_DEAL_READ"}`}
	public := &spotRoute{method: http.MethodGet, path: "depth", params: url.Values{"symbol": {"BTCUSDT"}}, public: true}
	for name, tc := range map[string]struct {
		route  *spotRoute
		method string
		target string
		body   string
		exp    bool
	}{
		"exact parameters":                  {query, http.MethodGet, "/api/v3/capital/withdraw/address?coin=USDT&page=2", "", true},
		"signed and reordered":              {query, http.MethodGet, "/api/v3/capital/withdraw/address?page=2&coin=USDT&recvWindow=5000&timestamp=1&signature=ab", "", true},
		"another method":                    {query, http.MethodPost, "/api/v3/capital/withdraw/address?coin=USDT&page=2", "", false},
		"another path":                      {query, http.MethodGet, "/api/v3/capital/withdraw/history?coin=USDT&page=2", "", false},
		"escaped path":                      {query, http.MethodGet, "/api/v3/capital%2Fwithdraw/address?coin=USDT&page=2", "", false},
		"a missing parameter":               {query, http.MethodGet, "/api/v3/capital/withdraw/address?coin=USDT", "", false},
		"an extra parameter":                {query, http.MethodGet, "/api/v3/capital/withdraw/address?coin=USDT&page=2&limit=1", "", false},
		"another value":                     {query, http.MethodGet, "/api/v3/capital/withdraw/address?coin=USDC&page=2", "", false},
		"a repeated parameter":              {query, http.MethodGet, "/api/v3/capital/withdraw/address?coin=USDT&coin=USDT&page=2", "", false},
		"a malformed query":                 {query, http.MethodGet, "/api/v3/capital/withdraw/address?coin=USDT&page=2&%ZZ", "", false},
		"an unexpected body":                {query, http.MethodGet, "/api/v3/capital/withdraw/address?coin=USDT&page=2", `{}`, false},
		"identical body":                    {signedBody, http.MethodPost, "/api/v3/broker/sub-account/apiKey?timestamp=1&recvWindow=5000&signature=ab", `{"subAccount":"sub","permissions":"SPOT_DEAL_READ"}`, true},
		"reordered body":                    {signedBody, http.MethodPost, "/api/v3/broker/sub-account/apiKey", `{ "permissions" : "SPOT_DEAL_READ", "subAccount" : "sub" }`, true},
		"another body":                      {signedBody, http.MethodPost, "/api/v3/broker/sub-account/apiKey", `{"subAccount":"other","permissions":"SPOT_DEAL_READ"}`, false},
		"no body":                           {signedBody, http.MethodPost, "/api/v3/broker/sub-account/apiKey", "", false},
		"public request":                    {public, http.MethodGet, "/api/v3/depth?symbol=BTCUSDT", "", true},
		"public request carrying signature": {public, http.MethodGet, "/api/v3/depth?symbol=BTCUSDT&timestamp=1&signature=ab", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), tc.method, tc.target, http.NoBody)
			assert.Equalf(t, tc.exp, tc.route.matches(r, []byte(tc.body)), "matching %s %s should report %t", tc.target, tc.body, tc.exp)
		})
	}
}

func TestFuturesRouteMatches(t *testing.T) {
	t.Parallel()
	const cancel = "/api/v1/private/planorder/cancel"
	withBody := &futuresRoute{method: http.MethodPost, path: "private/planorder/cancel", body: `[{"symbol":"BTC_USDT","orderId":739206374277809664}]`}
	bodiless := &futuresRoute{method: http.MethodPost, path: "private/multiAssets/changeMultiAssetMode/true"}
	anyBody := &futuresRoute{method: http.MethodPost, path: "private/order/create", anyBody: true}
	withQuery := &futuresRoute{method: http.MethodGet, path: "private/position/open_positions", query: "symbol=BTC_USDT"}
	queryless := &futuresRoute{method: http.MethodGet, path: "private/position/position_mode"}
	anyQuery := &futuresRoute{method: http.MethodGet, path: "contract/kline/BTC_USDT", anyQuery: true}
	for name, tc := range map[string]struct {
		route  *futuresRoute
		target string
		body   string
		exp    bool
	}{
		"identical body":                         {withBody, cancel, `[{"symbol":"BTC_USDT","orderId":739206374277809664}]`, true},
		"reordered with spaces":                  {withBody, cancel, `[ { "orderId" : 739206374277809664, "symbol" : "BTC_USDT" } ]`, true},
		"order ID in exponent form":              {withBody, cancel, `[{"symbol":"BTC_USDT","orderId":7.39206374277809664e17}]`, true},
		"next order ID":                          {withBody, cancel, `[{"symbol":"BTC_USDT","orderId":739206374277809665}]`, false},
		"quoted order ID":                        {withBody, cancel, `[{"symbol":"BTC_USDT","orderId":"739206374277809664"}]`, false},
		"extra member":                           {withBody, cancel, `[{"symbol":"BTC_USDT","orderId":739206374277809664,"x":1}]`, false},
		"truncated body":                         {withBody, cancel, `[{"symbol":"BTC_USDT","orderId":739206374277809664`, false},
		"a query beside the body":                {withBody, cancel + "?symbol=ETH_USDT", `[{"symbol":"BTC_USDT","orderId":739206374277809664}]`, false},
		"no body where the route names none":     {bodiless, "/api/v1/private/multiAssets/changeMultiAssetMode/true", "", true},
		"a body where the route names none":      {bodiless, "/api/v1/private/multiAssets/changeMultiAssetMode/true", `{"multiAssetMode":false}`, false},
		"any body where the route takes any":     {anyBody, "/api/v1/private/order/create", `{"symbol":"BTC_USDT"}`, true},
		"the query the route names":              {withQuery, "/api/v1/private/position/open_positions?symbol=BTC_USDT", "", true},
		"another query":                          {withQuery, "/api/v1/private/position/open_positions?symbol=ETH_USDT", "", false},
		"no query where the route names one":     {withQuery, "/api/v1/private/position/open_positions", "", false},
		"a query where the route names none":     {queryless, "/api/v1/private/position/position_mode?symbol=ETH_USDT", "", false},
		"any query where the route takes any":    {anyQuery, "/api/v1/contract/kline/BTC_USDT?interval=Min60", "", true},
		"no query where the route takes any one": {anyQuery, "/api/v1/contract/kline/BTC_USDT", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), tc.route.method, tc.target, http.NoBody)
			assert.Equalf(t, tc.exp, tc.route.matches(t, r, []byte(tc.body)), "matching %s %s should report %t", tc.target, tc.body, tc.exp)
		})
	}
}

const (
	testCredentialKey    = "mock"
	testCredentialSecret = "tester"
)

func newSignedTestExchange(t *testing.T, handler http.Handler) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "test exchange Setup must not error")
	ex.SetCredentials(&accounts.Credentials{Key: testCredentialKey, Secret: testCredentialSecret})
	ex.GetBase().SkipAuthCheck = true
	checkLimits(ex, t.Errorf)
	server := httptest.NewTestServer(t, handler)
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	for k := range ex.API.Endpoints.GetURLMap() {
		require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(k, server.URL), "SetRunningURL must not error for %s", k)
	}
	return ex
}

// newUnsentTestExchange returns an exchange whose local venue fails the test on any request, for a check that a
// request is refused before it is sent
func newUnsentTestExchange(t *testing.T) *Exchange {
	t.Helper()
	return newSignedTestExchange(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		assert.Fail(t, "no request should reach the venue")
	}))
}

// lateTime is after the last millisecond an int64 holds
var lateTime = time.UnixMilli(math.MaxInt64).Add(time.Millisecond)

// testTimeOutOfRangeRefused checks that call, given a start or an end before 1970 or at lateTime, is refused before it
// is sent
func testTimeOutOfRangeRefused(t *testing.T, call func(ctx context.Context, ex *Exchange, start, end time.Time) error) {
	t.Helper()
	for name, tc := range map[string]struct {
		start, end time.Time
		err        error
	}{
		"a start before 1970": {start: time.UnixMilli(-1), err: common.ErrTimeBeforeUnixEpoch},
		"an end before 1970":  {end: time.UnixMilli(-1), err: common.ErrTimeBeforeUnixEpoch},
		"a start too late":    {start: lateTime, err: common.ErrTimeTooLate},
		"an end too late":     {end: lateTime, err: common.ErrTimeTooLate},
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			t.Parallel()
			err := call(t.Context(), newUnsentTestExchange(t), tc.start, tc.end)
			assert.ErrorIsf(t, err, tc.err, "the request should be refused for %s before it is sent", name)
		})
	}
}

// testFuturesWindowRefused checks that call, given a time testTimeOutOfRangeRefused tries or a window wider than 90 days,
// is refused before it is sent
func testFuturesWindowRefused(t *testing.T, call func(ctx context.Context, ex *Exchange, start, end time.Time) error) {
	t.Helper()
	testTimeOutOfRangeRefused(t, call)
	t.Run("a window wider than 90 days is refused", func(t *testing.T) {
		t.Parallel()
		err := call(t.Context(), newUnsentTestExchange(t), requestFieldsStart, requestFieldsStart.Add(futuresHistoryWindow+time.Second))
		assert.ErrorIs(t, err, errHistoryWindowTooWide, "the window should be refused before it is sent")
	})
}

// testPageSizeRefused checks that call, given a page size over limit, is refused before it is sent
func testPageSizeRefused(t *testing.T, limit uint64, call func(ctx context.Context, ex *Exchange, size uint64) error) {
	t.Helper()
	for _, size := range []uint64{limit + 1, math.MaxUint64} {
		t.Run("a page size of "+strconv.FormatUint(size, 10)+" is refused", func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, call(t.Context(), newUnsentTestExchange(t), size), errInvalidLimit, "a page size over %d should be refused before it is sent", limit)
		})
	}
}

// testRequestNames checks req marshals to exp. Its values are there to tell its fields apart, so they needn't make a
// request MEXC would take
func testRequestNames(t *testing.T, req any, exp string) {
	t.Helper()
	t.Run("field names", func(t *testing.T) {
		t.Parallel()
		got, err := json.Marshal(req)
		require.NoError(t, err, "Marshal must not error")
		assert.JSONEq(t, exp, string(got), "each field should be sent under its own name")
	})
}

// testReplyNames checks reply decodes to exp. Its values are there to tell its fields apart, so they needn't be ones MEXC
// would send
func testReplyNames[T any](t *testing.T, reply string, exp T) {
	t.Helper()
	t.Run("reply field names", func(t *testing.T) {
		t.Parallel()
		var got T
		require.NoError(t, json.Unmarshal([]byte(reply), &got), "Unmarshal must not error")
		assert.Equal(t, exp, got, "each field should be read from its own name")
	})
}

// testFuturesFilters checks call sends every filter of req, a list request, in the query given
func testFuturesFilters[R, T any](t *testing.T, call func(*Exchange, context.Context, *R) ([]*T, error), req *R, path, query string) {
	t.Helper()
	testFuturesRequest(t, "every filter", &futuresRoute{method: http.MethodGet, path: path, query: query, data: "[]"}, func(ctx context.Context, ex *Exchange) error {
		_, err := call(ex, ctx, req)
		return err
	})
}

// testFuturesRequest checks that call sends the futures venue the request of route once and is answered, and returns the
// venue's refusal of it
func testFuturesRequest(t *testing.T, name string, route *futuresRoute, call func(context.Context, *Exchange) error) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		handler, requests := countRequests(futuresHandler(t, *route))
		ex := testExchangeFor(t, handler, liveUnavailable)
		require.NoError(t, call(t.Context(), ex), "the request must be answered")
		assert.EqualValues(t, 1, requests.Load(), "the request should be sent once")
	})
	t.Run(name+" refused", func(t *testing.T) {
		t.Parallel()
		assertFuturesRefusalReturned(t, func(ex *Exchange) error { return call(t.Context(), ex) })
	})
}

// testWindowBefore1970Refused checks that call, given a window that ends before 1970, is refused before it is sent
func testWindowBefore1970Refused(t *testing.T, name string, call func(ctx context.Context, ex *Exchange, start, end time.Time) error) {
	t.Helper()
	t.Run(name+" window before 1970 is refused", func(t *testing.T) {
		t.Parallel()
		err := call(t.Context(), newUnsentTestExchange(t), time.Unix(-7200, 0), time.Unix(-3600, 0))
		assert.ErrorIsf(t, err, common.ErrTimeBeforeUnixEpoch, "the %s window should be refused before it is sent", name)
	})
}

// The window the request field tests send, from 1 November 2026 UTC, with milliseconds so that a bound sent rounded
// or in seconds shows
var (
	requestFieldsStart = time.UnixMilli(1793491200123)
	requestFieldsEnd   = time.UnixMilli(1793577600456)
)

// sentRequest is a request a test exchange's local venue received, as it arrived, and the times the call sending it
// started and returned
type sentRequest struct {
	method, path, rawQuery, body string
	keys                         []string
	query                        url.Values
	callStart, callEnd           time.Time
}

// captureRequest runs call against a test exchange whose venue answers reply, requires call to send one request whose
// query parses and returns that request
func captureRequest(t *testing.T, reply string, call func(*Exchange) error) *sentRequest {
	t.Helper()
	var mu sync.Mutex
	sent := new(sentRequest)
	var queryErr error
	handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err, "reading the request body should not error")
		mu.Lock()
		sent.method, sent.path, sent.rawQuery, sent.body = r.Method, r.URL.EscapedPath(), r.URL.RawQuery, string(body)
		sent.keys = r.Header.Values("X-MEXC-APIKEY")
		sent.query, queryErr = url.ParseQuery(r.URL.RawQuery)
		mu.Unlock()
		_, _ = w.Write([]byte(reply))
	})
	ex := newSignedTestExchange(t, handler)
	callStart := time.Now()
	require.NoError(t, call(ex), "the call must not error")
	callEnd := time.Now()
	require.EqualValues(t, 1, requests.Load(), "the call must send one request")
	mu.Lock()
	defer mu.Unlock()
	require.NoError(t, queryErr, "the request's query must parse")
	sent.callStart, sent.callEnd = callStart, callEnd
	return sent
}

// testSentRequest checks that call, run as captureRequest runs it, sends one request signed with the test credentials,
// carrying the method, path and parameters given, besides those signing it, in its query alone, and returns the venue's
// refusal of it
func testSentRequest(t *testing.T, reply string, call func(*Exchange) error, method, path string, params url.Values) {
	t.Helper()
	sent := captureRequest(t, reply, call)
	assert.Equal(t, method, sent.method, "the request method should match the endpoint's")
	assert.Equal(t, path, sent.path, "the request path should match the endpoint's")
	assert.Empty(t, sent.body, "the request should carry no body")
	assert.Equal(t, []string{testCredentialKey}, sent.keys, "the request should carry the API key once")
	fields := maps.Clone(sent.query)
	for _, key := range []string{"signature", "timestamp", "recvWindow"} {
		assert.Lenf(t, fields[key], 1, "the request should send one %s", key)
		delete(fields, key)
	}
	assert.Equal(t, params, fields, "the request should carry every field set and nothing else")
	// MEXC signs the query string as sent, so the signature must cover its bytes in their order
	if signed, signature, found := strings.Cut(sent.rawQuery, "&signature="); assert.True(t, found, "the signature should follow the request's other parameters") {
		mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte(signed+sent.body), []byte(testCredentialSecret))
		require.NoError(t, err, "GetHMAC must not error")
		assert.Equal(t, hex.EncodeToString(mac), signature, "the signature should be the HMAC of the query string sent before it")
	}
	assert.Equal(t, "5000", sent.query.Get("recvWindow"), "the request should send MEXC's receive window of 5000 ms")
	if timestamp, err := strconv.ParseInt(sent.query.Get("timestamp"), 10, 64); assert.NoError(t, err, "the timestamp should be a number") {
		assert.WithinRange(t, time.UnixMilli(timestamp), sent.callStart.Truncate(time.Millisecond), sent.callEnd, "the timestamp should be the time of sending in milliseconds")
	}
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		assertSpotRefusalReturned(t, call)
	})
}
