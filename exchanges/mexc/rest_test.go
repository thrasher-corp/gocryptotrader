package mexc

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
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
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

// Please supply your own keys here to do authenticated endpoint testing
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

// newIsolatedTestExchange returns an exchange named for the test, serving the recorded responses under the mock. The
// tickers and books it stores are keyed by its name, so a test reading them back cannot pass on what another test
// stored
func newIsolatedTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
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
	for _, oType := range []order.Type{order.StopLimit, order.StopMarket, order.TakeProfitMarket, order.TrailingStopLimit, order.Bracket} {
		add(oType.String(), order.Cancel{Type: oType})
	}
	return cancellations
}

// eachNarrowingMarginTypeOrTimeInForce returns cancellations naming a margin type or a time in force, of the pair and
// of every pair: each bit of either type alone, but a spot cancellation's cash margin type, which names every spot
// order, and a few with any side or type, both fields, two flags, every supported margin type at once, cash with
// another margin type or every other field set, so that a check of only some of them, or one another field turns off,
// fails a case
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
	everyOtherFieldSet := func(c order.Cancel) order.Cancel {
		c.Exchange, c.OrderID, c.ClientOrderID, c.AccountID, c.ClientID = "MEXC", "42", "client-42", "1", "1"
		c.Side, c.Type = order.AnySide, order.AnyType
		return c
	}
	add("isolated, every other field set", everyOtherFieldSet(order.Cancel{MarginType: margin.Isolated}))
	add("post-only, every other field set", everyOtherFieldSet(order.Cancel{TimeInForce: order.PostOnly}))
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
			ex := newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				sent, err := io.ReadAll(r.Body)
				assert.NoError(t, err, "reading the request body should not error")
				signed := r.URL.RawQuery
				if method == http.MethodPost {
					signed = string(sent)
					assert.JSONEq(t, `{"a":"x y","b":2}`, signed, "a POST should carry its parameters as a JSON body")
				} else {
					const sorted = "a=x%20y&z=1%2C2"
					assert.Equal(t, sorted, signed, "the query should be sorted, with a space encoded as the venue signs it")
					assert.Empty(t, sent, "a request without a body should send none")
				}
				assert.Equal(t, "test-key", r.Header.Get("ApiKey"), "the API key should be sent")
				assert.Equal(t, signature(t, r, signed), r.Header.Get("Signature"), "the request should be signed over what it sends")
				_, _ = w.Write([]byte(`{"success":true,"code":0}`))
			})
			require.NoError(t, ex.SendFuturesHTTPRequest(t.Context(), futuresAccountAssetsEPL, method, "private/probe", values, body, nil, true), "SendFuturesHTTPRequest must not error")
		})
	}

	// The statements after the loop also call SendFuturesHTTPRequest, so the cases run before them, in order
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
		`{"success":true,"code":200,"msg":"success"}`:    {},
		`{"success":true,"code":0}`:                      {},
		`{"code":0}`:                                     {},
		`{"code":200,"msg":"success"}`:                   {},
	} {
		t.Run(reply, func(t *testing.T) {
			ex := newPrivateTestExchange(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(reply)) })
			err := ex.SendFuturesHTTPRequest(t.Context(), futuresServerTimeEPL, http.MethodGet, "contract/ping", nil, nil, nil, false)
			assert.ErrorIsf(t, err, exp.err, "the reply %s should be read", reply)
			if exp.err != nil {
				assert.ErrorContainsf(t, err, exp.message, "the refusal %s should carry its code and message", reply)
			}
		})
	}

	ex := newPrivateTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"success":false,"code":401,"message":"Not logged in"}`))
	})
	err := ex.SendFuturesHTTPRequest(t.Context(), futuresAccountAssetsEPL, http.MethodGet, "private/account/assets", nil, nil, nil, true)
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "a refused key should fail the authenticated request")

	// A retry is signed afresh, since the venue refuses a request time outside its window
	var mu sync.Mutex
	var times, signatures []string
	ex = newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		times, signatures = append(times, r.Header.Get("Request-Time")), append(signatures, r.Header.Get("Signature"))
		attempt := len(times)
		mu.Unlock()
		if attempt == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"success":true,"code":0}`))
	})
	require.NoError(t, ex.SendFuturesHTTPRequest(t.Context(), futuresAccountAssetsEPL, http.MethodGet, "private/account/assets", nil, nil, nil, true), "a retried request must succeed")
	require.Len(t, times, 2, "the request must be retried once")
	assert.NotEqual(t, times[0], times[1], "the retry should carry a new request time")
	assert.NotEqual(t, signatures[0], signatures[1], "the retry should be signed again")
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
			name         string
			call         func(ctx context.Context, e *Exchange) error
			method       string
			pathContains string
			body         string
		}{
			{"CreateBrokerSubAccount", func(ctx context.Context, e *Exchange) error {
				_, err := e.CreateBrokerSubAccount(ctx, &BrokerSubAccountCreationParams{SubAccount: "sub1", Note: "note"})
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
				var gotMethod, gotPath, gotAPIKey, gotSignature string
				e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					gotMethod = r.Method
					gotPath = r.URL.Path
					gotAPIKey = r.Header.Get("X-MEXC-APIKEY")
					gotSignature = r.URL.Query().Get("signature")
					_, _ = w.Write([]byte(tc.body))
				}))
				err := tc.call(t.Context(), e)
				require.NoError(t, err)
				assert.Equal(t, tc.method, gotMethod, "request method should match the documented endpoint")
				assert.Contains(t, gotPath, tc.pathContains, "request path should target the documented endpoint")
				assert.Truef(t, strings.HasPrefix(gotPath, "/api/v3/"), "spot and broker endpoints should be versioned under /api/v3/, got %s", gotPath)
				assert.NotEmpty(t, gotAPIKey, "X-MEXC-APIKEY header should be set on an authenticated request")
				assert.NotEmpty(t, gotSignature, "signature query parameter should be set on an authenticated request")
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
			if n == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		}))
		_, err := e.GetAccountInformation(t.Context())
		require.NoError(t, err, "the request must succeed after a retry")
		require.Len(t, timestamps, 2, "the 429 must have triggered exactly one retry")
		assert.NotEqual(t, timestamps[0], timestamps[1], "each attempt should sign a fresh timestamp, not reuse a stale one")
		assert.Equal(t, []string{testCredentialKey, testCredentialKey}, keys, "every attempt should carry the API key header")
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
}

// newPrivateTestExchange builds an isolated Exchange whose spot and futures REST endpoints point at a local
// httptest server returning recorded (fixture) MEXC responses, so the private response mapping is exercised without
// live keys. The credentials are dummy; the spot handlers ignore the signature, which futuresHandler checks
func newPrivateTestExchange(t *testing.T, handler http.HandlerFunc) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.SetCredentials(&accounts.Credentials{Key: "test-key", Secret: "test-secret"})
	// The limiters are shared by every instance and the server is local, so a test exchange does not
	// draw on the budget the other tests wait on.
	require.NoError(t, ex.Requester.DisableRateLimiter(), "DisableRateLimiter must not error")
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
	// liveReadOnly tests read account data and run live once credentials are set
	liveReadOnly
	// liveManipulatesOrders tests place, cancel or withdraw and also need canManipulateRealOrders
	liveManipulatesOrders
	// liveUnavailable tests replay recorded replies only, since they name records, such as order IDs, which no live
	// account holds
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
		t.Skip("the test names records which only its recorded replies hold")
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

// newRefusingTestExchange returns an isolated exchange whose venue refuses every request, and the count of the
// requests sent to it, for a test of a request refused before anything is sent. It runs in mock mode only, since a
// regression would send the request to the live venue
func newRefusingTestExchange(t *testing.T) (*Exchange, *atomic.Int32) {
	t.Helper()
	handler, requests := countRequests(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nothing should be sent", http.StatusTeapot)
	})
	return testExchangeFor(t, handler, liveUnavailable), requests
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

// futuresFirstMeritsCode is the lowest of MEXC's futures error codes for a request refused on its merits; the codes
// below it refuse the request itself
const futuresFirstMeritsCode = 2000

var (
	errRequestRefused  = errors.New("the venue refused the request itself")
	errUnexpectedOrder = errors.New("the venue returned another order")
	futuresRefusalCode = regexp.MustCompile(`code (\d+):`)
)

// answeredOnMerits returns nil for a live futures request the venue took, or refused on its merits, as it refuses an
// order or position the account doesn't hold. The venue's codes below 2000 refuse the request itself: one it couldn't
// read, authenticate, authorise or verify, one over the rate limit, or one naming no account, contract or valid amount.
// A batch's errors, joined, are answered on their merits only when each is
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
			if code, convErr := strconv.ParseUint(match[1], 10, 64); convErr != nil || code < futuresFirstMeritsCode {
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
	return code == 0 || code >= futuresFirstMeritsCode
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
	// query is the request's encoded query
	query string
	// body is the request's JSON body, compared as JSON
	body string
	// data is the reply's data member; a reply without one carries none
	data string
}

// matches reports whether the route serves a request
func (f *futuresRoute) matches(t *testing.T, r *http.Request, body []byte) bool {
	t.Helper()
	if r.Method != f.method || r.URL.Path != "/api/v1/"+f.path || (f.query != "" && r.URL.RawQuery != f.query) {
		return false
	}
	if f.body == "" {
		return true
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

// futuresHandler serves recorded futures replies and reports a request no route serves. It checks each private
// request's signature as the venue verifies it: a hex HMAC-SHA256 of the API key, the request time and the query, or
// the body of a POST
func futuresHandler(t *testing.T, routes ...futuresRoute) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err, "reading the request body should not error") {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		i := slices.IndexFunc(routes, func(f futuresRoute) bool { return f.matches(t, r, body) })
		if i == -1 {
			t.Errorf("unexpected request %s %s %s", r.Method, r.URL, body)
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		if strings.HasPrefix(routes[i].path, "private/") {
			signed := r.URL.RawQuery
			if r.Method == http.MethodPost {
				signed = string(body)
			}
			mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte("test-key"+r.Header.Get("Request-Time")+signed), []byte("test-secret"))
			assert.NoError(t, err, "GetHMAC should not error")
			assert.Equalf(t, "test-key", r.Header.Get("ApiKey"), "%s should carry the API key", routes[i].path)
			assert.Equalf(t, hex.EncodeToString(mac), r.Header.Get("Signature"), "%s should be signed over the key, the request time and its parameters", routes[i].path)
		}
		reply := `{"success":true,"code":0}`
		if routes[i].data != "" {
			reply = `{"success":true,"code":0,"data":` + routes[i].data + `}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	}
}

func TestFuturesRouteMatches(t *testing.T) {
	t.Parallel()
	route := &futuresRoute{method: http.MethodPost, path: "private/planorder/cancel", body: `[{"symbol":"BTC_USDT","orderId":739206374277809664}]`}
	for name, tc := range map[string]struct {
		body string
		exp  bool
	}{
		"identical body":            {`[{"symbol":"BTC_USDT","orderId":739206374277809664}]`, true},
		"reordered with spaces":     {`[ { "orderId" : 739206374277809664, "symbol" : "BTC_USDT" } ]`, true},
		"order ID in exponent form": {`[{"symbol":"BTC_USDT","orderId":7.39206374277809664e17}]`, true},
		"next order ID":             {`[{"symbol":"BTC_USDT","orderId":739206374277809665}]`, false},
		"quoted order ID":           {`[{"symbol":"BTC_USDT","orderId":"739206374277809664"}]`, false},
		"extra member":              {`[{"symbol":"BTC_USDT","orderId":739206374277809664,"x":1}]`, false},
		"truncated body":            {`[{"symbol":"BTC_USDT","orderId":739206374277809664`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/private/planorder/cancel", http.NoBody)
			assert.Equalf(t, tc.exp, route.matches(t, r, []byte(tc.body)), "matching %s should report %t", tc.body, tc.exp)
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
	// The limiters are shared by every instance and the server is local, so a test exchange does not
	// draw on the budget the other tests wait on.
	require.NoError(t, ex.Requester.DisableRateLimiter(), "DisableRateLimiter must not error")
	server := httptest.NewTestServer(t, handler)
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	for k := range ex.API.Endpoints.GetURLMap() {
		require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(k, server.URL), "SetRunningURL must not error for %s", k)
	}
	return ex
}

// documentedEndpoint is the documented example of an endpoint: the request call must send, the reply MEXC documents
// and call's checks of the decoded reply. When built with -tags mock_test_off live runs instead, to check the shape
// of the venue's answer; an endpoint without one changes account settings, so it runs against the documented reply
// only
type documentedEndpoint struct {
	method string
	path   string
	query  url.Values
	body   string
	call   func(context.Context, *testing.T, *Exchange)
	live   func(context.Context, *testing.T)
}

// testDocumentedEndpoint checks an endpoint against its documented example
func testDocumentedEndpoint(t *testing.T, tc *documentedEndpoint) {
	t.Helper()
	if !mockTests {
		if tc.live == nil {
			t.Skip("changes account settings, so it runs against the recorded response only")
		}
		tc.live(t.Context(), t)
		return
	}
	var method, path string
	var query url.Values
	e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, query = r.Method, r.URL.Path, r.URL.Query()
		_, _ = w.Write([]byte(tc.body))
	}))
	tc.call(t.Context(), t, e)
	assert.Equal(t, tc.method, method, "the request method should match the documented endpoint")
	assert.Equal(t, tc.path, path, "the request path should match the documented endpoint")
	for k := range tc.query {
		assert.Equalf(t, tc.query.Get(k), query.Get(k), "%s should be sent", k)
	}
}

// newUnsentTestExchange returns an exchange whose local venue fails the test on any request, for a check that a
// request is refused before it is sent
func newUnsentTestExchange(t *testing.T) *Exchange {
	t.Helper()
	return newSignedTestExchange(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		assert.Fail(t, "no request should reach the venue")
	}))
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
// carrying the method, path and parameters given, besides those signing it, in its query alone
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
}
