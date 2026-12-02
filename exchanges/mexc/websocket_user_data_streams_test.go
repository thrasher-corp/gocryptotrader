package mexc

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mexc/mexc_proto_types"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

func TestGenerateListenKey(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	listenKey, err := e.GenerateListenKey(t.Context())
	require.NoError(t, err)
	assert.NotEmpty(t, listenKey)
}

func TestGetListenKeys(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		testDocumentedEndpoint(t, &documentedEndpoint{
			method: http.MethodGet,
			path:   "/api/v3/userDataStream",
			body:   `{"total":200,"listenKey":["342e","c716"],"available":198}`,
			call: func(ctx context.Context, t *testing.T, e *Exchange) {
				t.Helper()
				keys, err := e.GetListenKeys(ctx)
				require.NoError(t, err, "GetListenKeys must not error")
				assert.Equal(t, []string{"342e", "c716"}, keys.ListenKeys, "ListenKeys should be decoded")
				assert.Equal(t, uint64(198), keys.Available, "Available should be decoded")
			},
			live: func(ctx context.Context, t *testing.T) {
				t.Helper()
				sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
				keys, err := e.GetListenKeys(ctx)
				require.NoError(t, err, "GetListenKeys must not error")
				assert.Positive(t, keys.Total, "Total should be decoded")
				assert.LessOrEqual(t, keys.Available, keys.Total, "Available should not exceed Total")
			},
		})
	})
}

// TestExtendListenKey asserts the user data stream keepalive is a PUT to userDataStream carrying the
// listen key. The private stream closes 60 minutes after creation unless a keepalive is sent, and
// nothing renewed it.
func TestExtendListenKey(t *testing.T) {
	t.Parallel()

	t.Run("builds the PUT request", func(t *testing.T) {
		t.Parallel()
		var (
			mu        sync.Mutex
			gotMethod string
			gotPath   string
			gotKey    string
			gotAPIKey string
		)
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotKey = r.URL.Query().Get("listenKey")
			gotAPIKey = r.Header.Get("X-MEXC-APIKEY")
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		}))
		require.NoError(t, e.ExtendListenKey(t.Context(), "LISTEN123"), "ExtendListenKey must not error")
		assert.Equal(t, http.MethodPut, gotMethod, "the keepalive should be a PUT")
		assert.Contains(t, gotPath, "/api/v3/userDataStream", "the keepalive should target userDataStream")
		assert.Equal(t, "LISTEN123", gotKey, "the keepalive should carry the listen key")
		assert.NotEmpty(t, gotAPIKey, "the keepalive should be authenticated")
	})

	t.Run("rejects an empty listen key", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{}`))
		}))
		assert.ErrorIs(t, e.ExtendListenKey(t.Context(), ""), errListenKeyRequired, "an empty listen key should be rejected")
	})
}

func TestCloseListenKey(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		testDocumentedEndpoint(t, &documentedEndpoint{
			method: http.MethodDelete,
			path:   "/api/v3/userDataStream",
			query:  url.Values{"listenKey": {"KEY1"}},
			body:   `{}`,
			call: func(ctx context.Context, t *testing.T, e *Exchange) {
				t.Helper()
				require.NoError(t, e.CloseListenKey(ctx, "KEY1"), "CloseListenKey must not error")
			},
			live: func(ctx context.Context, t *testing.T) {
				t.Helper()
				sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
				key, err := e.GenerateListenKey(ctx)
				require.NoError(t, err, "GenerateListenKey must not error")
				require.NoError(t, e.CloseListenKey(ctx, key), "CloseListenKey must not error")
			},
		})
	})

	t.Run("missing listen key is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		assert.ErrorIs(t, e.CloseListenKey(t.Context(), ""), errListenKeyRequired, "CloseListenKey should require a listen key")
	})
}

func TestKeepListenKeyAlive(t *testing.T) {
	// Serial: the renewal cases shorten the package-level listenKeyKeepAliveInterval

	// Each keyed connection's renewer renews its own listen key, not a shared last-minted slot, so no stream's key
	// is left to expire. Reverting the renewer to a single shared key renews only one of the two here.
	t.Run("each connection's own key is renewed", func(t *testing.T) {
		prev := listenKeyKeepAliveInterval
		listenKeyKeepAliveInterval = 5 * time.Millisecond
		t.Cleanup(func() { listenKeyKeepAliveInterval = prev })

		var mu sync.Mutex
		renewed := map[string]int{}
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			renewed[r.URL.Query().Get("listenKey")]++
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		}))
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		go ex.keepListenKeyAlive(ctx, nil, "KEY_A")
		go ex.keepListenKeyAlive(ctx, nil, "KEY_B")
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return renewed["KEY_A"] > 0 && renewed["KEY_B"] > 0
		}, 2*time.Second, 5*time.Millisecond, "each connection's own listen key must be renewed")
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

	// Stops renewing a key once its own connection is closed. When a later connection fails, the manager rolls
	// back the ones already made without closing ShutdownC, so a renewer watching only ShutdownC keeps the dead
	// key alive until the next full shutdown.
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
			renewed.Add(1)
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

	// Releases a connection's listen key once its renewer stops, so keys do not pile up against the account's
	// limit across reconnects.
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
			ex.keepListenKeyAlive(ctx, nil, "KEY_A")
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
}

// TestWsHandlePrivateAccount asserts a private account frame is routed, stored and relayed. The private
// channels carry no symbol after the channel name, so routing on the raw bytes never reached them.
func TestWsHandlePrivateAccount(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	ex.API.AuthenticatedSupport = true
	ex.API.AuthenticatedWebsocketSupport = true
	ex.SetCredentials(&accounts.Credentials{Key: "key", Secret: "secret"})
	ex.Websocket.DataHandler = stream.NewRelay(10)
	require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{{
		AssetType: asset.Spot,
		Balances:  accounts.CurrencyBalances{currency.USDT: {Currency: currency.USDT, Total: 50, Free: 50}},
	}}, true), "seeding the account store must not error")
	raw := wsPushFrame(t, "spot@"+channelAccountV3, 1736409765052,
		&mexc_proto_types.PrivateAccountV3Api{VcoinName: "USDT", BalanceAmount: "100.5", FrozenAmount: "0.5"})
	require.NoError(t, ex.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")

	// balanceAmount is the available balance and frozenAmount is the frozen part, so total is their
	// sum, free is balanceAmount and hold is frozenAmount - matching UpdateAccountBalances over REST.
	balances, err := ex.GetCachedCurrencyBalances(t.Context(), asset.Spot)
	require.NoError(t, err, "GetCachedCurrencyBalances must not error")
	stored := balances[currency.USDT]
	assert.Equal(t, 101.0, stored.Total, "the stored total should be available plus frozen")
	assert.Equal(t, 0.5, stored.Hold, "the stored hold should be the frozen amount")
	assert.Equal(t, 100.5, stored.Free, "the stored free balance should be the available amount")

	require.Len(t, ex.Websocket.DataHandler.C, 1, "one payload must be relayed")
	payload := <-ex.Websocket.DataHandler.C
	subAccounts, ok := payload.Data.(accounts.SubAccounts)
	require.Truef(t, ok, "payload must be accounts.SubAccounts, got %T", payload.Data)
	require.Len(t, subAccounts, 1, "one sub-account must be relayed")
	assert.Equal(t, asset.Spot, subAccounts[0].AssetType, "AssetType should be correct")
	assert.Equal(t, stored, subAccounts[0].Balances[currency.USDT], "the relayed balance should be the stored one")
}

// TestWsHandlePrivateDeals asserts a private fill is relayed as fill.Data with the base quantity as
// Amount, the trade id as TradeID and the order id as OrderID. MEXC's private deals frame carries both a
// base quantity and a quote amount, and both a tradeId and an orderId: the order id identifies the
// order, not the fill, and would collide across a partially filled order's fills.
func TestWsHandlePrivateDeals(t *testing.T) {
	drainData(t)
	raw := wsPushFrame(t, "spot@"+channelPrivateDealsV3, 1736409765052,
		&mexc_proto_types.PrivateDealsV3Api{
			Price: "93220.00", Quantity: "0.044", Amount: "4101.68", TradeId: "t-1", OrderId: "o-1", ClientOrderId: "c-1", TradeType: 1, Time: 1736409765051,
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")

	fills := requireOneOf[[]fill.Data](t)
	require.Len(t, fills, 1, "one fill must be relayed")
	assert.Equal(t, "t-1", fills[0].TradeID, "TradeID should be the trade id, not the order id")
	assert.Equal(t, "t-1", fills[0].ID, "ID should be the trade id")
	assert.Equal(t, "o-1", fills[0].OrderID, "OrderID should name the order the fill belongs to")
	assert.Equal(t, "c-1", fills[0].ClientOrderID, "ClientOrderID should carry the order's client id")
	assert.Equal(t, 93220.00, fills[0].Price, "Price should be correct")
	assert.Equal(t, 0.044, fills[0].Amount, "Amount should be the base quantity, not the quote amount")
	assert.Equal(t, order.Buy, fills[0].Side, "tradeType 1 should map to Buy")
	assert.Equal(t, int64(1736409765051), fills[0].Timestamp.UnixMilli(), "Timestamp should come from the deal time")
}

// TestWsHandlePrivateOrders asserts a private order frame is routed and that the base and quote
// figures land in the matching order.Detail fields: MEXC sends quantity/remainQuantity/
// cumulativeQuantity in base terms and amount/remainAmount/cumulativeAmount in quote terms.
func TestWsHandlePrivateOrders(t *testing.T) {
	drainData(t)
	raw := wsPushFrame(t, "spot@"+channelPrivateOrdersAPI, 1736409765052,
		&mexc_proto_types.PrivateOrdersV3Api{
			Id: "o-2", ClientId: "c-2", Price: "100", AvgPrice: "101",
			Quantity: "10", RemainQuantity: "6", CumulativeQuantity: "4",
			Amount: "1000", RemainAmount: "600", CumulativeAmount: "404",
			OrderType: 1, TradeType: 1, Status: 3, CreateTime: 1736409765000,
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")

	detail := requireOneOf[*order.Detail](t)
	assert.Equal(t, "o-2", detail.OrderID, "OrderID should be correct")
	assert.Equal(t, "c-2", detail.ClientOrderID, "ClientOrderID should carry the order's client id")
	assert.Equal(t, 100.0, detail.Price, "Price should be correct")
	assert.Equal(t, 101.0, detail.AverageExecutedPrice, "AverageExecutedPrice should be correct")
	assert.Equal(t, 10.0, detail.Amount, "Amount should be the base quantity")
	assert.Equal(t, 1000.0, detail.QuoteAmount, "QuoteAmount should be the quote amount")
	assert.Equal(t, 404.0, detail.Cost, "Cost should be the cumulative quote amount")
	assert.Equal(t, detail.Pair.Quote, detail.CostAsset, "CostAsset should be the quote currency")
	assert.False(t, detail.CostAsset.IsEmpty(), "CostAsset should be set")
	assert.Equal(t, 4.0, detail.ExecutedAmount, "ExecutedAmount should be the base cumulative quantity")
	assert.Equal(t, 6.0, detail.RemainingAmount, "RemainingAmount should be the base remaining quantity")
	assert.Equal(t, order.Limit, detail.Type, "orderType 1 should map to a limit order")
	assert.Equal(t, order.GoodTillCancel, detail.TimeInForce, "orderType 1 should map to GoodTillCancel")
	assert.Equal(t, order.PartiallyFilled, detail.Status, "status 3 should map to PartiallyFilled")
	assert.Equal(t, order.Buy, detail.Side, "tradeType 1 should map to Buy")
	assert.Equal(t, int64(1736409765000), detail.Date.UnixMilli(), "Date should come from createTime")
	assert.Equal(t, int64(1736409765052), detail.LastUpdated.UnixMilli(), "LastUpdated should come from the push send time")
	assert.Equal(t, asset.Spot, detail.AssetType, "AssetType should be correct")
}

// TestWsPrivateOrderTriggerPrice asserts a stop order's trigger price survives the websocket push.
// The REST mappers already report stopPrice, so the same order must not lose it over the socket.
func TestWsPrivateOrderTriggerPrice(t *testing.T) {
	drainData(t)
	triggerPrice := "18000"
	raw := wsPushFrame(t, "spot@"+channelPrivateOrdersAPI, 1736409765052,
		&mexc_proto_types.PrivateOrdersV3Api{
			Id: "o-4", ClientId: "c-4", Price: "19000", Quantity: "1",
			OrderType: 100, TradeType: 2, Status: 1, CreateTime: 1736409765000,
			TriggerPrice: &triggerPrice,
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")
	detail := requireOneOf[*order.Detail](t)
	assert.Equal(t, 18000.0, detail.TriggerPrice, "TriggerPrice should carry the push's trigger price")

	// The field is optional: a push without one must stay at zero rather than fail to decode.
	drainData(t)
	raw = wsPushFrame(t, "spot@"+channelPrivateOrdersAPI, 1736409765052,
		&mexc_proto_types.PrivateOrdersV3Api{
			Id: "o-5", Price: "19000", Quantity: "1",
			OrderType: 1, TradeType: 2, Status: 1, CreateTime: 1736409765000,
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error without a trigger price")
	detail = requireOneOf[*order.Detail](t)
	assert.Zero(t, detail.TriggerPrice, "TriggerPrice should stay zero when the push omits it")
}

// TestWsHandlePrivateOrdersTypeMapping asserts the private order push maps MEXC's numeric order types
// to the domain type and time-in-force. Types 2, 3 and 4 are limit orders (post-only, IOC and FOK):
// the exchange carries the constraint in the order type field and the order still rests as a limit.
func TestWsHandlePrivateOrdersTypeMapping(t *testing.T) {
	for _, tc := range []struct {
		name      string
		orderType int32
		wantType  order.Type
		wantTIF   order.TimeInForce
	}{
		{"post-only", 2, order.Limit, order.PostOnly},
		{"ioc", 3, order.Limit, order.ImmediateOrCancel},
		{"fok", 4, order.Limit, order.FillOrKill},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drainData(t)
			raw := wsPushFrame(t, "spot@"+channelPrivateOrdersAPI, 1736409765052,
				&mexc_proto_types.PrivateOrdersV3Api{
					Id: "o-3", ClientId: "c-3", Price: "100", Quantity: "1",
					OrderType: tc.orderType, TradeType: 1, Status: 1, CreateTime: 1736409765000,
				})
			require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")
			detail := requireOneOf[*order.Detail](t)
			assert.Equal(t, tc.wantType, detail.Type, "order type mapping mismatch")
			assert.Equal(t, tc.wantTIF, detail.TimeInForce, "time-in-force mapping mismatch")
		})
	}
}

// TestWsPrivateOrderUnknownTypePublishes asserts an unrecognised order type or status does not sink
// the frame: the order is still published, reported as UnknownType/UnknownStatus rather than guessed
// from a non-authoritative source or silently dropped.
func TestWsPrivateOrderUnknownTypePublishes(t *testing.T) {
	drainData(t)
	raw := wsPushFrame(t, "spot@"+channelPrivateOrdersAPI, 1736409765052,
		&mexc_proto_types.PrivateOrdersV3Api{
			Id: "o-6", ClientId: "c-6", Price: "1", Quantity: "1",
			OrderType: 101, TradeType: 1, Status: 9, CreateTime: 1736409765000,
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "an unknown order type or status must not error or drop the frame")
	detail := requireOneOf[*order.Detail](t)
	assert.Equal(t, "o-6", detail.OrderID, "the order should still be published")
	assert.Equal(t, order.UnknownType, detail.Type, "an unrecognised order type should be reported as unknown, not guessed")
	assert.Equal(t, order.UnknownStatus, detail.Status, "an unrecognised status should be reported as unknown, not guessed")
}
