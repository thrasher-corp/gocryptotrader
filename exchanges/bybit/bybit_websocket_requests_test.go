package bybit

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestSendWebsocketTradeRequest(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"private retires during rate limit", "private retires after write", "private confirms before trade acknowledgement"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				privatePeers := make(chan *gws.Conn, 2)
				type tradeRequest struct {
					payload WebsocketGeneralPayload
					peer    *gws.Conn
				}
				writes := make(chan tradeRequest, 1)
				mux := http.NewServeMux()
				mux.HandleFunc("/private", func(w http.ResponseWriter, r *http.Request) {
					var upgrader gws.Upgrader
					peer, err := upgrader.Upgrade(w, r, nil)
					if !assert.NoError(t, err, "private websocket should upgrade") {
						return
					}
					defer peer.Close()
					privatePeers <- peer
					_, _, _ = peer.ReadMessage()
				})
				mux.HandleFunc("/trade", mockws.CurryWsMockUpgrader(t, func(_ testing.TB, raw []byte, peer *gws.Conn) error {
					msg := tradeRequest{peer: peer}
					if err := json.Unmarshal(raw, &msg.payload); err != nil {
						return err
					}
					writes <- msg
					return nil
				}))
				mock, dialer := mockws.NewTestServer(t, mux)
				ws := websocket.NewManager()
				e := new(Exchange)
				e.Websocket = ws
				require.NoError(t, ws.Setup(&websocket.ManagerSetup{
					UseMultiConnectionManagement: true,
					ExchangeConfig: &config.Exchange{
						Name: "Bybit", Features: &config.FeaturesConfig{Enabled: config.FeaturesEnabledConfig{Websocket: true}},
						WebsocketTrafficTimeout: time.Minute, ConnectionMonitorDelay: time.Second,
					},
					Features: &protocol.Features{},
				}), "manager must initialise")
				limiter := request.NewWeightedRateLimitByDuration(time.Second)
				for _, route := range []string{InboundPrivateConnection, OutboundTradeConnection} {
					setup := &websocket.ConnectionSetup{
						URL: "ws" + strings.TrimPrefix(mock.URL, "http") + "/private", MessageFilter: route,
						SubscriptionsNotRequired: true, ResponseMaxLimit: time.Minute,
						Connector: func(ctx context.Context, conn websocket.Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
						Handler:   e.wsHandleAuthenticatedData,
					}
					if route == OutboundTradeConnection {
						setup.URL = "ws" + strings.TrimPrefix(mock.URL, "http") + "/trade"
						setup.RateLimit = limiter
						setup.Handler = func(_ context.Context, conn websocket.Connection, raw []byte) error {
							return e.wsHandleTradeData(conn, raw)
						}
					}
					require.NoError(t, ws.SetupNewConnection(setup), "managed route must initialise")
				}
				require.NoError(t, ws.Connect(t.Context()), "both routes must connect")
				defer func() {
					assert.NoError(t, ws.Disable(), "manager should disable")
					synctest.Sleep(2 * time.Second)
				}()
				private := <-privatePeers
				if scenario == "private retires during rate limit" {
					require.NoError(t, limiter.RateLimit(t.Context()), "the next trade must wait for admission")
				}
				type result struct {
					order *WebsocketOrderDetails
					err   error
				}
				done := make(chan result, 1)
				go func() {
					got, err := e.WSCreateOrder(t.Context(), &PlaceOrderRequest{
						Category: cSpot, Symbol: currency.NewBTCUSDT(), Side: "Buy", OrderType: "Limit",
						Price: 55000, OrderQuantity: 0.0001, OrderLinkID: "local-1",
					})
					done <- result{got, err}
				}()
				synctest.Wait()
				switch scenario {
				case "private retires during rate limit":
					require.Empty(t, writes, "the rate limit must hold the order")
					require.NoError(t, private.Close(), "the confirmation peer must disconnect")
					synctest.Wait()
					require.Len(t, privatePeers, 1, "the manager must reconnect the private route before trade admission")
					synctest.Sleep(time.Second)
					require.Len(t, done, 1, "the order must return at admission")
					got := <-done
					assert.ErrorIs(t, got.err, websocket.ErrNotConnected, "the retired socket should refuse confirmation")
					assert.NotErrorIs(t, got.err, ErrOrderOutcomeUnknown, "the caller should know the order was never sent")
					assert.Empty(t, writes, "the venue should receive no trade request")
				case "private retires after write":
					require.Len(t, writes, 1, "the venue must have received one trade request")
					require.NoError(t, private.Close(), "the confirmation peer must disconnect")
					synctest.Wait()
					require.Len(t, done, 1, "socket retirement must release both pending waits immediately")
					got := <-done
					assert.ErrorIs(t, got.err, ErrOrderOutcomeUnknown, "the caller should be warned against resubmission")
					assert.ErrorIs(t, got.err, websocket.ErrNotConnected, "the caller should see why confirmation failed")
					assert.ErrorContains(t, got.err, "local-1", "the caller should be able to reconcile by order link ID")
				default:
					require.Len(t, writes, 1, "the venue must have received one trade request")
					msg := <-writes
					require.NoError(t, private.WriteMessage(gws.TextMessage, []byte(`{"topic":"order","data":[{"orderLinkId":"local-1","orderId":"venue-1","orderStatus":"Filled","rejectReason":"EC_NoError"}]}`)), "private confirmation must be sent")
					synctest.Wait()
					require.Empty(t, done, "the caller must still wait for the trade acknowledgement")
					require.NoError(t, msg.peer.WriteJSON(WebsocketConfirmation{RequestID: msg.payload.RequestID}), "trade acknowledgement must be sent")
					synctest.Wait()
					require.Len(t, done, 1, "the caller must receive the confirmed order")
					got := <-done
					require.NoError(t, got.err, "both replies must confirm the order")
					require.NotNil(t, got.order, "the order details must be present")
					assert.Equal(t, "Filled", got.order.OrderStatus, "the private order status should reach the caller")
					assert.Equal(t, "venue-1", got.order.OrderID, "the venue order ID should reach the caller")
				}
			})
		})
	}
}

func TestWebsocketOrderResponse(t *testing.T) {
	t.Parallel()
	const response = `{"topic":"order","id":"74199870_22004_157776604406","creationTime":1786689290245,"data":[{"category":"spot","symbol":"FLOWUSDT","orderId":"2281309546159014400","orderLinkId":"019ffefa-ffb4-738f-9c29-ad4fe85302e5","blockTradeId":"","side":"Sell","positionIdx":0,"orderStatus":"Filled","cancelType":"UNKNOWN","rejectReason":"EC_NoError","timeInForce":"FOK","isLeverage":"0","price":"0.03154","qty":"194.10","avgPrice":"0.03154","leavesQty":"0","leavesValue":"0.0000000","cumExecQty":"194.1","cumExecValue":"6.1219140","cumExecFee":"0.0048975312","orderType":"Limit","stopOrderType":"","orderIv":"","triggerPrice":"0.00000","takeProfit":"0.00000","stopLoss":"0.00000","triggerBy":"","tpTriggerBy":"","slTriggerBy":"","triggerDirection":0,"placeType":"","lastPriceOnCreated":"0.03157","closeOnTrigger":false,"reduceOnly":false,"smpGroup":"0","smpType":"None","smpOrderId":"","slLimitPrice":"0.00000","tpLimitPrice":"0.00000","marketUnit":"","createdTime":"1786689290243","updatedTime":"1786689290244","feeCurrency":"USDT","slippageTolerance":"","slippageToleranceType":"UNKNOWN","cumFeeDetail":{"USDT":"0.0048975312"},"rpiTakerAccess":false,"rpiMatchedQty":"0"}]}`

	var result WebsocketOrderResponse
	require.NoError(t, json.Unmarshal([]byte(response), &result), "order response must decode")
	require.Len(t, result.OrderDetails, 1, "response must contain one order")
	require.Equal(t, "74199870_22004_157776604406", result.ID, "response ID must match")
	require.Equal(t, "order", result.Topic, "response topic must match")
	require.Equal(t, "FLOWUSDT", result.OrderDetails[0].Symbol, "order symbol must match")
	require.Equal(t, "2281309546159014400", result.OrderDetails[0].OrderID, "order ID must match")
	require.Equal(t, "Filled", result.OrderDetails[0].OrderStatus, "order status must match")
	require.Equal(t, types.Time(time.UnixMilli(1786689290245)), result.CreationTime, "creation time must match")
	require.Equal(t, types.Time(time.UnixMilli(1786689290243)), result.OrderDetails[0].CreatedTime, "created time must match")
	require.Equal(t, types.Time(time.UnixMilli(1786689290244)), result.OrderDetails[0].UpdatedTime, "updated time must match")
	require.Equal(t, order.Sell, result.OrderDetails[0].Side, "order side must match")
	require.Equal(t, "UNKNOWN", result.OrderDetails[0].SlippageToleranceType, "slippage tolerance type must match")
	require.Equal(t, types.Number(0.0048975312), result.OrderDetails[0].CumulativeFeeDetail["USDT"], "cumulative fee must match")
}

func TestWSCreateOrder(t *testing.T) {
	t.Parallel()

	arg := &PlaceOrderRequest{}
	_, err := e.WSCreateOrder(t.Context(), arg)
	require.ErrorIs(t, err, errCategoryNotSet)

	arg.Category = cSpot
	_, err = e.WSCreateOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.WSCreateOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.Side = "Buy"
	_, err = e.WSCreateOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid)

	arg.OrderType = "Limit"
	_, err = e.WSCreateOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	arg.OrderQuantity = 0.0001
	arg.TriggerDirection = 69
	_, err = e.WSCreateOrder(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidTriggerDirection)

	arg.TriggerDirection = 0
	arg.OrderFilter = "dodgy"
	_, err = e.WSCreateOrder(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidOrderFilter)

	arg.OrderFilter = "Order"
	arg.TriggerPriceType = "dodgy"
	_, err = e.WSCreateOrder(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidTriggerPriceType)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	e := getWebsocketInstance(t)
	got, err := e.WSCreateOrder(t.Context(), &PlaceOrderRequest{
		Category:      cSpot,
		Symbol:        currency.NewBTCUSDT(),
		Side:          "Buy",
		OrderType:     "Limit",
		Price:         55000,
		OrderQuantity: -0.0001, // Replace with a valid quantity
		TimeInForce:   "FOK",   // Replace with GTC to submit a valid order if outside current trading price range.
	})
	require.NoError(t, err)
	require.NotEmpty(t, got)
}

func TestWebsocketSubmitOrder(t *testing.T) {
	t.Parallel()

	// Test quote amount needs to be used due to protocol trade requirements
	s := &order.Submit{
		Exchange:  e.Name,
		Pair:      currency.NewBTCUSDT(),
		AssetType: asset.Spot,
		Side:      order.Buy,
		Type:      order.Market,
		Amount:    0.0001,
	}

	_, err := e.WebsocketSubmitOrder(t.Context(), s)
	require.ErrorIs(t, err, order.ErrAmountMustBeSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	e := getWebsocketInstance(t)

	s.Type = order.Limit
	s.Price = 55000
	s.Amount = -0.0001 // Replace with a valid quantity
	got, err := e.WebsocketSubmitOrder(t.Context(), s)
	require.NoError(t, err)
	require.NotEmpty(t, got)
}

func TestWSAmendOrder(t *testing.T) {
	t.Parallel()
	arg := &AmendOrderRequest{}
	_, err := e.WSAmendOrder(t.Context(), arg)
	require.ErrorIs(t, err, errCategoryNotSet)

	arg.Category = cSpot
	_, err = e.WSAmendOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.WSAmendOrder(t.Context(), arg)
	require.ErrorIs(t, err, errEitherOrderIDOROrderLinkIDRequired)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	e := getWebsocketInstance(t)
	arg.OrderID = "1793353687809485568" // Replace with a valid order ID
	arg.OrderQuantity = 0.0002
	got, err := e.WSAmendOrder(t.Context(), arg)
	require.NoError(t, err)
	require.NotEmpty(t, got)
}

func TestWebsocketModifyOrder(t *testing.T) {
	t.Parallel()
	mod := &order.Modify{
		Pair:      currency.NewBTCUSDT(),
		AssetType: asset.Spot,
		Amount:    0.0001,
		OrderID:   "1793388409122024192", // Replace with a valid order ID
	}

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	e := getWebsocketInstance(t)

	got, err := e.WebsocketModifyOrder(t.Context(), mod)
	require.NoError(t, err)
	require.NotEmpty(t, got)
}

func TestWSCancelOrder(t *testing.T) {
	t.Parallel()
	arg := &CancelOrderRequest{}
	_, err := e.WSCancelOrder(t.Context(), arg)
	require.ErrorIs(t, err, errCategoryNotSet)

	arg.Category = cSpot
	_, err = e.WSCancelOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.WSCancelOrder(t.Context(), arg)
	require.ErrorIs(t, err, errEitherOrderIDOROrderLinkIDRequired)

	arg.OrderID = "1793353687809485568" // Replace with a valid order ID

	arg.OrderFilter = "dodgy"
	_, err = e.WSCancelOrder(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidOrderFilter)

	arg.Category = cLinear
	_, err = e.WSCancelOrder(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidCategory)

	arg.Category = cSpot
	arg.OrderFilter = "Order"

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	e := getWebsocketInstance(t)
	got, err := e.WSCancelOrder(t.Context(), arg)
	require.NoError(t, err)
	require.NotEmpty(t, got)
}

func TestWebsocketCancelOrder(t *testing.T) {
	t.Parallel()
	cancel := &order.Cancel{
		OrderID:   "1793388409122024192", // Replace with a valid order ID
		Pair:      currency.NewBTCUSDT(),
		AssetType: asset.Spot,
	}

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	e := getWebsocketInstance(t)

	err := e.WebsocketCancelOrder(t.Context(), cancel)
	require.NoError(t, err)
}

// getWebsocketInstance returns a websocket instance copy for live bi-directional testing
func getWebsocketInstance(t *testing.T) *Exchange {
	t.Helper()
	cfg := &config.Config{}
	root, err := testutils.RootPathFromCWD()
	require.NoError(t, err)

	err = cfg.LoadConfig(filepath.Join(root, "testdata", "configtest.json"), true)
	require.NoError(t, err)

	pairs := &e.CurrencyPairs
	e := new(Exchange)
	e.SetDefaults()
	bConf, err := cfg.GetExchangeConfig("Bybit")
	require.NoError(t, err)
	bConf.API.AuthenticatedSupport = true
	bConf.API.AuthenticatedWebsocketSupport = true
	bConf.API.Credentials.Key = apiCredentials.Key
	bConf.API.Credentials.Secret = apiCredentials.Secret

	require.NoError(t, e.Setup(bConf), "Setup must not error")
	e.CurrencyPairs.Load(pairs)
	require.NoError(t, e.Websocket.Connect(t.Context()))
	return e
}
