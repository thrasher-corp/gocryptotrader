package mexc

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mexc/mexc_proto_types"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

// The listen key replies below, and the pushes of the cases named "the documented push", are the venue's documented
// examples

// websocketDocumentedListenKey is the listen key the venue's documented listen key replies carry
const websocketDocumentedListenKey = "pqia91ma19a5s61cv6a81va65sdf19v8a65a1a5s61cv6a81va65sdf19v8a65a1"

// websocketLiveListenKeys returns the live account's valid listen keys
func websocketLiveListenKeys(ctx context.Context, t *testing.T, ex *Exchange) []string {
	t.Helper()
	keys, err := ex.GetListenKeys(ctx)
	require.NoError(t, err, "GetListenKeys must not error")
	require.NotNil(t, keys, "GetListenKeys must return the account's listen keys")
	return keys.ListenKeys
}

// websocketReleaseListenKey closes a live listen key once the test ends, unless the test closed it, as the venue caps
// the listen keys an account holds
func websocketReleaseListenKey(t *testing.T, ex *Exchange, listenKey string) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	t.Cleanup(func() {
		if slices.Contains(websocketLiveListenKeys(ctx, t, ex), listenKey) {
			assert.NoError(t, ex.CloseListenKey(ctx, listenKey), "closing the test's listen key should not error")
		}
	})
}

// websocketLiveListenKey generates a live listen key, which is closed once the test ends
func websocketLiveListenKey(t *testing.T, ex *Exchange) string {
	t.Helper()
	listenKey, err := ex.GenerateListenKey(t.Context())
	require.NoError(t, err, "GenerateListenKey must not error")
	require.NotEmpty(t, listenKey, "GenerateListenKey must return a listen key")
	websocketReleaseListenKey(t, ex, listenKey)
	return listenKey
}

func TestGenerateListenKey(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "userDataStream",
		reply:  `{"listenKey":"` + websocketDocumentedListenKey + `"}`,
	}), liveReadOnly)
	listenKey, err := ex.GenerateListenKey(t.Context())
	require.NoError(t, err, "GenerateListenKey must not error")
	if !mockTests {
		require.NotEmpty(t, listenKey, "GenerateListenKey must return a listen key")
		websocketReleaseListenKey(t, ex, listenKey)
		assert.True(t, slices.Contains(websocketLiveListenKeys(t.Context(), t, ex), listenKey), "the generated listen key should be valid")
		return
	}
	assert.Equal(t, websocketDocumentedListenKey, listenKey, "GenerateListenKey should return the listen key")
}

func TestGetListenKeys(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "userDataStream",
		reply: `{"total":200,"listenKey":["342e83dfc434e8a5639a6f405d3cf9dc3caaf11ca6f6b9a475a6f2e9a4e1bf8d",` +
			`"c716a755cc12fc905159c4f318920ccd25938224230d676431607735609719ed"],"available":198}`,
	}), liveReadOnly)
	result, err := ex.GetListenKeys(t.Context())
	require.NoError(t, err, "GetListenKeys must not error")
	if !mockTests {
		require.NotNil(t, result, "GetListenKeys must return the account's listen keys")
		assert.Equal(t, result.Total, uint64(len(result.ListenKeys))+result.Available, "the total should be the keys held plus those still available")
		for _, listenKey := range result.ListenKeys {
			assert.NotEmpty(t, listenKey, "each listen key should be named")
		}
		return
	}
	exp := &ListenKeys{
		ListenKeys: []string{
			"342e83dfc434e8a5639a6f405d3cf9dc3caaf11ca6f6b9a475a6f2e9a4e1bf8d",
			"c716a755cc12fc905159c4f318920ccd25938224230d676431607735609719ed",
		},
		Total:     200,
		Available: 198,
	}
	assert.Equal(t, exp, result, "GetListenKeys should decode every field")
}

func TestExtendListenKey(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertSpotRefusalReturned(t, func(ex *Exchange) error {
			return ex.ExtendListenKey(t.Context(), websocketDocumentedListenKey)
		})
	})

	t.Run("an empty listen key is refused", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, newUnsentTestExchange(t).ExtendListenKey(t.Context(), ""), errListenKeyRequired, "ExtendListenKey should require a listen key")
	})

	handler, requests := countRequests(spotHandler(t, spotRoute{
		method: http.MethodPut,
		path:   "userDataStream",
		params: url.Values{"listenKey": {websocketDocumentedListenKey}},
		reply:  `{"listenKey":"` + websocketDocumentedListenKey + `"}`,
	}))
	ex := testExchangeFor(t, handler, liveReadOnly)
	listenKey := websocketDocumentedListenKey
	if !mockTests {
		listenKey = websocketLiveListenKey(t, ex)
	}
	require.NoError(t, ex.ExtendListenKey(t.Context(), listenKey), "ExtendListenKey must not error")
	if mockTests {
		assert.EqualValues(t, 1, requests.Load(), "ExtendListenKey should send one request")
		return
	}
	assert.True(t, slices.Contains(websocketLiveListenKeys(t.Context(), t, ex), listenKey), "the extended listen key should stay valid")
}

func TestCloseListenKey(t *testing.T) {
	t.Parallel()
	t.Run("a venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		assertSpotRefusalReturned(t, func(ex *Exchange) error {
			return ex.CloseListenKey(t.Context(), websocketDocumentedListenKey)
		})
	})

	t.Run("an empty listen key is refused", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, newUnsentTestExchange(t).CloseListenKey(t.Context(), ""), errListenKeyRequired, "CloseListenKey should require a listen key")
	})

	handler, requests := countRequests(spotHandler(t, spotRoute{
		method: http.MethodDelete,
		path:   "userDataStream",
		params: url.Values{"listenKey": {websocketDocumentedListenKey}},
		reply:  `{"listenKey":"` + websocketDocumentedListenKey + `"}`,
	}))
	ex := testExchangeFor(t, handler, liveReadOnly)
	listenKey := websocketDocumentedListenKey
	if !mockTests {
		listenKey = websocketLiveListenKey(t, ex)
	}
	require.NoError(t, ex.CloseListenKey(t.Context(), listenKey), "CloseListenKey must not error")
	if mockTests {
		assert.EqualValues(t, 1, requests.Load(), "CloseListenKey should send one request")
		return
	}
	assert.False(t, slices.Contains(websocketLiveListenKeys(t.Context(), t, ex), listenKey), "the closed listen key should no longer be valid")
}

func TestKeepListenKeyAlive(t *testing.T) {
	// Serial: three cases shorten the package-level listenKeyKeepAliveInterval, which renewers started by other tests read

	// A renewer reading one shared key slot would renew only the key minted last
	t.Run("each connection's own key is renewed", func(t *testing.T) {
		prev := listenKeyKeepAliveInterval
		listenKeyKeepAliveInterval = 5 * time.Millisecond
		t.Cleanup(func() { listenKeyKeepAliveInterval = prev })

		var mu sync.Mutex
		renewed := map[string]int{}
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The request that closes a key names it too, so only a renewal counts
			if r.Method == http.MethodPut {
				mu.Lock()
				renewed[r.URL.Query().Get("listenKey")]++
				mu.Unlock()
			}
			_, _ = w.Write([]byte(`{}`))
		}))
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		ex.Websocket.Wg.Go(func() { ex.keepListenKeyAlive(ctx, &listenKeyTestConn{}, "KEY_A") })
		ex.Websocket.Wg.Go(func() { ex.keepListenKeyAlive(ctx, &listenKeyTestConn{}, "KEY_B") })
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return renewed["KEY_A"] > 1 && renewed["KEY_B"] > 1
		}, localVenueWait, 5*time.Millisecond, "each connection's own listen key must be renewed more than once")
		cancel()
		stopped := make(chan struct{})
		go func() {
			ex.Websocket.Wg.Wait()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			assert.Fail(t, "the renewers should stop once their context is cancelled")
			// Stop them through the manager's shutdown instead, so they don't go on renewing after the test
			close(ex.Websocket.ShutdownC)
		}
	})

	t.Run("a refused renewal is relayed and the key renewed again", func(t *testing.T) {
		prev := listenKeyKeepAliveInterval
		listenKeyKeepAliveInterval = 5 * time.Millisecond
		t.Cleanup(func() { listenKeyKeepAliveInterval = prev })

		var renewals atomic.Int64
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut && r.URL.Query().Get("listenKey") == "KEY_A" && renewals.Add(1) == 1 {
				http.Error(w, `{"code":700002,"msg":"Signature for this request is not valid"}`, http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		}))
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		done := make(chan struct{})
		go func() {
			ex.keepListenKeyAlive(ctx, &listenKeyTestConn{}, "KEY_A")
			close(done)
		}()
		assert.ErrorIs(t, relayedError(t, ex), request.ErrBadStatus, "the refused renewal should be relayed")
		assert.Eventually(t, func() bool { return renewals.Load() > 1 }, localVenueWait, 5*time.Millisecond, "the key should be renewed again after a refusal")
		cancel()
		select {
		case <-done:
		case <-time.After(localVenueWait):
			require.Fail(t, "the renewer must stop once its context is cancelled")
		}
	})

	// The manager rolls back the connections already made when a later one fails, without closing ShutdownC
	t.Run("stops with its connection", func(t *testing.T) {
		prev := listenKeyKeepAliveInterval
		listenKeyKeepAliveInterval = 5 * time.Millisecond
		t.Cleanup(func() { listenKeyKeepAliveInterval = prev })

		var renewed atomic.Int64
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				_, _ = w.Write([]byte(`{"listenKey":"key-1"}`))
				return
			}
			if r.Method == http.MethodPut && r.URL.Query().Get("listenKey") == "key-1" {
				renewed.Add(1)
			}
			_, _ = w.Write([]byte(`{}`))
		}))
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		conn := &listenKeyTestConn{url: "wss://one"}
		require.NoError(t, ex.wsConnectPrivate(t.Context(), conn), "wsConnectPrivate must not error")
		assert.Equal(t, "wss://one?listenKey=key-1", conn.url, "the connection should dial with its listen key")
		require.Eventually(t, func() bool { return renewed.Load() > 0 }, time.Second, 5*time.Millisecond, "the key must be renewed while its connection is open")

		conn.closed.Store(true)
		stopped := make(chan struct{})
		go func() {
			ex.Websocket.Wg.Wait()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(time.Second):
			assert.Fail(t, "the renewer should stop once its connection is closed")
		}
	})

	// Every reconnect mints a listen key, and the venue caps the keys an account holds
	t.Run("closes its key", func(t *testing.T) {
		var mu sync.Mutex
		var closed []string
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				mu.Lock()
				closed = append(closed, r.URL.Query().Get("listenKey"))
				mu.Unlock()
			}
			_, _ = w.Write([]byte(`{}`))
		}))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			ex.keepListenKeyAlive(ctx, &listenKeyTestConn{}, "KEY_A")
			close(done)
		}()
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			require.Fail(t, "the renewer must stop once its context is cancelled")
		}
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"KEY_A"}, closed, "the renewer should close its own listen key when it stops")
	})

	t.Run("live", func(t *testing.T) {
		ex := liveExchange(t, liveReadOnly)
		listenKey := websocketLiveListenKey(t, ex)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		ex.keepListenKeyAlive(ctx, &listenKeyTestConn{}, listenKey)
		assert.False(t, slices.Contains(websocketLiveListenKeys(t.Context(), t, ex), listenKey), "the renewer should close its listen key when it stops")
	})
}

func TestMintListenKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		status    int
		reply     string
		listenKey string
		err       error
		refusal   *tradeVenueRefusal
	}{
		{name: "a minted key is returned", status: http.StatusOK, reply: `{"listenKey":"` + websocketDocumentedListenKey + `"}`, listenKey: websocketDocumentedListenKey},
		{
			name: "a refusal is returned", status: http.StatusBadRequest, reply: `{"code":700003,"msg":"listen key limit reached"}`,
			err: request.ErrBadStatus, refusal: &tradeVenueRefusal{Code: 700003, Message: "listen key limit reached"},
		},
		{name: "a reply with an empty key is refused", status: http.StatusOK, reply: `{"listenKey":""}`, err: errEmptyListenKey},
		{name: "a reply without a key is refused", status: http.StatusOK, reply: `{}`, err: errEmptyListenKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method, "a listen key should be minted with a POST")
				assert.Equal(t, "/api/v3/userDataStream", r.URL.Path, "a listen key should be minted at the user data stream endpoint")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.reply))
			})
			ex := newSignedTestExchange(t, handler)
			listenKey, err := ex.mintListenKey(t.Context())
			assert.EqualValues(t, 1, requests.Load(), "one listen key should be asked for")
			assert.Equal(t, tc.listenKey, listenKey, "mintListenKey should return the minted key and nothing on a refusal")
			if tc.err == nil {
				require.NoError(t, err, "mintListenKey must not error")
				return
			}
			assert.ErrorIs(t, err, errNoListenKey, "the missing listen key should be named")
			assert.ErrorIs(t, err, tc.err, "why there is no listen key should be returned")
			if tc.refusal != nil {
				refusal, ok := tradeRefusal(err)
				assert.True(t, ok, "the venue's refusal should be returned")
				assert.Equal(t, *tc.refusal, refusal, "the refusal should carry the venue's code and message")
			}
		})
	}
}

func TestWebsocketHandlePrivateAccount(t *testing.T) {
	t.Parallel()
	// balanceAmount is the available balance and frozenAmount the frozen part, as UpdateAccountBalances reads them
	// over REST
	for _, tc := range []struct {
		name              string
		push              *mexc_proto_types.PrivateAccountV3Api
		total, hold, free float64
	}{
		{
			name:  "replaces the stored balance",
			push:  &mexc_proto_types.PrivateAccountV3Api{VcoinName: "USDT", BalanceAmount: "100.5", FrozenAmount: "0.5"},
			total: 101,
			hold:  0.5,
			free:  100.5,
		},
		{
			name: "the documented push",
			push: &mexc_proto_types.PrivateAccountV3Api{
				VcoinName:           "USDT",
				CoinId:              "128f589271cb4951b03e71e6323eb7be",
				BalanceAmount:       "21.94210356004384",
				BalanceAmountChange: "10",
				FrozenAmount:        "0",
				FrozenAmountChange:  "0",
				Type:                "CONTRACT_TRANSFER",
				Time:                1736416910000,
			},
			total: 21.94210356004384,
			free:  21.94210356004384,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testCredentialKey, Secret: testCredentialSecret})
			require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{{
				AssetType: asset.Spot,
				Balances:  accounts.CurrencyBalances{currency.USDT: {Currency: currency.USDT, Total: 50, Free: 50}},
			}}, true), "seeding the account store must not error")
			handled := time.Now()
			require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, wsPushFrame(t, "spot@"+channelAccountV3, 1736417034307, tc.push)), "WebsocketHandleData must not error")
			balances, err := ex.GetCachedCurrencyBalances(t.Context(), asset.Spot)
			require.NoError(t, err, "GetCachedCurrencyBalances must not error")
			updated := balances[currency.USDT].UpdatedAt
			assert.WithinRange(t, updated, handled, time.Now(), "the balance should be stamped when the push was handled")
			exp := accounts.CurrencyBalances{currency.USDT: {Currency: currency.USDT, Total: tc.total, Hold: tc.hold, Free: tc.free, UpdatedAt: updated}}
			assert.Equal(t, exp, balances, "the push should replace the stored balance, totalling the available and frozen amounts")
			assert.Equal(t, []any{accounts.SubAccounts{{AssetType: asset.Spot, Balances: exp}}}, drainData(t, ex), "the stored balance should be relayed")
		})
	}

	t.Run("no account to store it for", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		push := wsPushFrame(t, "spot@"+channelAccountV3, 1736417034307, &mexc_proto_types.PrivateAccountV3Api{VcoinName: "USDT", BalanceAmount: "100.5", FrozenAmount: "0.5"})
		assert.ErrorIs(t, ex.WebsocketHandleData(t.Context(), nil, push), exchange.ErrAuthenticationSupportNotEnabled, "the balance should be refused")
		assert.Empty(t, drainData(t, ex), "no balance should be relayed")
	})
}

func TestWebsocketHandlePrivateDeals(t *testing.T) {
	t.Parallel()
	mx := currency.NewPair(currency.MX, currency.USDT)
	// A fill's base size is quantity, where amount is its quote value, and tradeId names the fill where orderId names
	// the order, which a partially filled order's fills share
	for _, tc := range []struct {
		name     string
		symbol   string
		sendTime int64
		push     *mexc_proto_types.PrivateDealsV3Api
		exp      *fill.Data
	}{
		{
			name:     "relays the fill with its trade and order",
			symbol:   wsTestSymbol,
			sendTime: 1736409765052,
			push: &mexc_proto_types.PrivateDealsV3Api{
				Price:         "93220.00",
				Quantity:      "0.044",
				Amount:        "4101.68",
				TradeType:     1,
				TradeId:       "t-1",
				ClientOrderId: "c-1",
				OrderId:       "o-1",
				Time:          1736409765051,
			},
			exp: &fill.Data{
				ID:            "t-1",
				Timestamp:     time.UnixMilli(1736409765051),
				CurrencyPair:  spotTradablePair,
				Side:          order.Buy,
				OrderID:       "o-1",
				ClientOrderID: "c-1",
				TradeID:       "t-1",
				Price:         93220,
				Amount:        0.044,
			},
		},
		{
			name:     "the documented push",
			symbol:   "MXUSDT",
			sendTime: 1736417034332,
			push: &mexc_proto_types.PrivateDealsV3Api{
				Price:       "3.6962",
				Quantity:    "1",
				Amount:      "3.6962",
				TradeType:   2,
				TradeId:     "505979017439002624X1",
				OrderId:     "C02__505979017439002624115",
				FeeAmount:   "0.0003998377369698171",
				FeeCurrency: "MX",
				Time:        1736417034280,
			},
			exp: &fill.Data{
				ID:           "505979017439002624X1",
				Timestamp:    time.UnixMilli(1736417034280),
				CurrencyPair: mx,
				Side:         order.Sell,
				OrderID:      "C02__505979017439002624115",
				TradeID:      "505979017439002624X1",
				Price:        3.6962,
				Amount:       1,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{spotTradablePair, mx}, false), "storing available pairs must not error")
			raw := wsPushFrameForSymbol(t, tc.symbol, "spot@"+channelPrivateDealsV3, tc.sendTime, tc.push)
			require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, raw), "WebsocketHandleData must not error")
			exp := *tc.exp
			exp.Exchange, exp.AssetType = ex.Name, asset.Spot
			assert.Equal(t, []any{[]fill.Data{exp}}, drainData(t, ex), "the fill should be relayed with its base quantity, trade ID and order IDs")
		})
	}
}

func TestWebsocketHandlePrivateOrders(t *testing.T) {
	t.Parallel()
	const createTime, sendTime = 1736409765000, 1736409765052
	triggerPrice, lastDealQuantity := "18000", "1"
	for _, tc := range []struct {
		name string
		push *mexc_proto_types.PrivateOrdersV3Api
		exp  *order.Detail
	}{
		{
			// The documented push, at the cases' times: it has no id, and its clientId carries the order's ID
			name: "the venue's example",
			push: &mexc_proto_types.PrivateOrdersV3Api{
				ClientId:           "C02__505979017439002624115",
				Price:              "3.5121",
				Quantity:           "1",
				Amount:             "0",
				AvgPrice:           "3.6962",
				OrderType:          5,
				TradeType:          2,
				RemainAmount:       "0",
				RemainQuantity:     "0",
				LastDealQuantity:   &lastDealQuantity,
				CumulativeQuantity: "1",
				CumulativeAmount:   "3.6962",
				Status:             2,
				CreateTime:         createTime,
			},
			exp: &order.Detail{
				Price:                3.5121,
				Amount:               1,
				AverageExecutedPrice: 3.6962,
				ExecutedAmount:       1,
				Cost:                 3.6962,
				OrderID:              "C02__505979017439002624115",
				Type:                 order.Market,
				Side:                 order.Sell,
				Status:               order.Filled,
			},
		},
		{
			// quantity, remainQuantity and cumulativeQuantity are base figures, and amount and cumulativeAmount quote ones
			name: "base and quote figures",
			push: &mexc_proto_types.PrivateOrdersV3Api{
				Id:                 "o-2",
				ClientId:           "c-2",
				Price:              "100",
				Quantity:           "10",
				Amount:             "1000",
				AvgPrice:           "101",
				OrderType:          1,
				TradeType:          1,
				RemainAmount:       "600",
				RemainQuantity:     "6",
				CumulativeQuantity: "4",
				CumulativeAmount:   "404",
				Status:             3,
				CreateTime:         createTime,
			},
			exp: &order.Detail{
				TimeInForce:          order.GoodTillCancel,
				Price:                100,
				Amount:               10,
				AverageExecutedPrice: 101,
				QuoteAmount:          1000,
				ExecutedAmount:       4,
				RemainingAmount:      6,
				Cost:                 404,
				OrderID:              "o-2",
				ClientOrderID:        "c-2",
				Type:                 order.Limit,
				Side:                 order.Buy,
				Status:               order.PartiallyFilled,
			},
		},
		{
			name: "a stop order keeps its trigger price",
			push: &mexc_proto_types.PrivateOrdersV3Api{
				Id:           "o-4",
				ClientId:     "c-4",
				Price:        "19000",
				Quantity:     "1",
				OrderType:    100,
				TradeType:    2,
				Status:       1,
				CreateTime:   createTime,
				TriggerPrice: &triggerPrice,
			},
			exp: &order.Detail{
				Price:         19000,
				Amount:        1,
				TriggerPrice:  18000,
				OrderID:       "o-4",
				ClientOrderID: "c-4",
				Type:          order.StopMarket,
				Side:          order.Sell,
				Status:        order.New,
			},
		},
		{
			name: "an order without a trigger price",
			push: &mexc_proto_types.PrivateOrdersV3Api{Id: "o-5", Price: "19000", Quantity: "1", OrderType: 1, TradeType: 2, Status: 1, CreateTime: createTime},
			exp: &order.Detail{
				TimeInForce: order.GoodTillCancel,
				Price:       19000,
				Amount:      1,
				OrderID:     "o-5",
				Type:        order.Limit,
				Side:        order.Sell,
				Status:      order.New,
			},
		},
		// MEXC sends a limit order's constraint as its order type
		{
			name: "post-only",
			push: &mexc_proto_types.PrivateOrdersV3Api{Id: "o-3", ClientId: "c-3", Price: "100", Quantity: "1", OrderType: 2, TradeType: 1, Status: 1, CreateTime: createTime},
			exp:  &order.Detail{TimeInForce: order.PostOnly, Price: 100, Amount: 1, OrderID: "o-3", ClientOrderID: "c-3", Type: order.Limit, Side: order.Buy, Status: order.New},
		},
		{
			name: "immediate or cancel",
			push: &mexc_proto_types.PrivateOrdersV3Api{Id: "o-3", ClientId: "c-3", Price: "100", Quantity: "1", OrderType: 3, TradeType: 1, Status: 1, CreateTime: createTime},
			exp:  &order.Detail{TimeInForce: order.ImmediateOrCancel, Price: 100, Amount: 1, OrderID: "o-3", ClientOrderID: "c-3", Type: order.Limit, Side: order.Buy, Status: order.New},
		},
		{
			name: "fill or kill",
			push: &mexc_proto_types.PrivateOrdersV3Api{Id: "o-3", ClientId: "c-3", Price: "100", Quantity: "1", OrderType: 4, TradeType: 1, Status: 1, CreateTime: createTime},
			exp:  &order.Detail{TimeInForce: order.FillOrKill, Price: 100, Amount: 1, OrderID: "o-3", ClientOrderID: "c-3", Type: order.Limit, Side: order.Buy, Status: order.New},
		},
		{
			name: "market",
			push: &mexc_proto_types.PrivateOrdersV3Api{Id: "o-3", ClientId: "c-3", Price: "100", Quantity: "1", OrderType: 5, TradeType: 1, Status: 1, CreateTime: createTime},
			exp:  &order.Detail{Price: 100, Amount: 1, OrderID: "o-3", ClientOrderID: "c-3", Type: order.Market, Side: order.Buy, Status: order.New},
		},
		{
			name: "cancelled",
			push: &mexc_proto_types.PrivateOrdersV3Api{Id: "o-7", ClientId: "c-7", Price: "100", Quantity: "1", OrderType: 1, TradeType: 1, RemainQuantity: "1", Status: 4, CreateTime: createTime},
			exp:  &order.Detail{TimeInForce: order.GoodTillCancel, Price: 100, Amount: 1, RemainingAmount: 1, OrderID: "o-7", ClientOrderID: "c-7", Type: order.Limit, Side: order.Buy, Status: order.Cancelled},
		},
		{
			name: "cancelled after a partial fill",
			push: &mexc_proto_types.PrivateOrdersV3Api{Id: "o-8", ClientId: "c-8", Price: "100", Quantity: "4", AvgPrice: "99", OrderType: 1, TradeType: 2, RemainQuantity: "3", CumulativeQuantity: "1", CumulativeAmount: "99", Status: 5, CreateTime: createTime},
			exp:  &order.Detail{TimeInForce: order.GoodTillCancel, Price: 100, Amount: 4, AverageExecutedPrice: 99, ExecutedAmount: 1, RemainingAmount: 3, Cost: 99, OrderID: "o-8", ClientOrderID: "c-8", Type: order.Limit, Side: order.Sell, Status: order.PartiallyCancelled},
		},
		{
			// The order is still published, its type and status reported as unknown rather than guessed
			name: "an unknown type and status",
			push: &mexc_proto_types.PrivateOrdersV3Api{Id: "o-6", ClientId: "c-6", Price: "1", Quantity: "1", OrderType: 101, TradeType: 1, Status: 9, CreateTime: createTime},
			exp:  &order.Detail{Price: 1, Amount: 1, OrderID: "o-6", ClientOrderID: "c-6", Type: order.UnknownType, Side: order.Buy, Status: order.UnknownStatus},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, wsPushFrame(t, "spot@"+channelPrivateOrdersAPI, sendTime, tc.push)), "WebsocketHandleData must not error")
			exp := *tc.exp
			exp.Exchange, exp.AssetType, exp.Pair, exp.CostAsset = ex.Name, asset.Spot, spotTradablePair, spotTradablePair.Quote
			exp.Date, exp.LastUpdated = time.UnixMilli(createTime), time.UnixMilli(sendTime)
			assert.Equal(t, []any{&exp}, drainData(t, ex), "the order should be relayed with its figures, type, time in force, side and status")
		})
	}
}
