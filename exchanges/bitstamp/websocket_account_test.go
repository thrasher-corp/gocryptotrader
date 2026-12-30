package bitstamp

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func TestProcessOrderEvent(t *testing.T) {
	t.Parallel()
	t.Run("executed amounts", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		for _, tc := range []struct {
			name                string
			atCreate, remaining string
			traded, executed    float64
		}{
			// A float subtraction leaves 0.30000000000000004
			{name: "inexact float difference", atCreate: "1", remaining: "0.7", executed: 0.3},
			// As floats, 67110000.00000002 and 67109999.00000002 lose their last digit, so subtracting floats leaves 1, 0 and 1
			{name: "large order executed 1.00000001", atCreate: "67110000.00000002", remaining: "67109999.00000001", executed: 1.00000001},
			{name: "large order executed 0.00000001", atCreate: "67110000.00000002", remaining: "67110000.00000001", executed: 0.00000001},
			{name: "large order executed 0.99999999", atCreate: "67110000.00000001", remaining: "67109999.00000002", executed: 0.99999999},
			// The amount executed by this event is already in the total, and the amounts may be sent to different scales
			{name: "traded amount already in the total", atCreate: "1.00000000", remaining: "0.70000000", traded: 0.1, executed: 0.3},
			{name: "amounts at different scales", atCreate: "1.00000001", remaining: "1", executed: 0.00000001},
			// Floats of 67110000.00000001 and 67110000.00000002 are equal, as are floats of 92233720367.999995 and
			// 92233720368, so an order with that little left executed the float below its amount
			{name: "large order with 0.00000001 left", atCreate: "67110000.00000002", remaining: "0.00000001", executed: 67110000},
			{name: "large order with 0.00000001 left after one trade", atCreate: "67110000.00000002", remaining: "0.00000001", traded: 67110000.00000001, executed: 67110000},
			{name: "very large order with 0.000005 left", atCreate: "92233720368", remaining: "0.000005", executed: 92233720367.99998},
		} {
			for _, event := range []string{orderEventChanged, orderEventCreated, orderEventReplaced} {
				ex := newWebsocketTestInstance(t)
				t.Run(tc.name+" "+event, func(t *testing.T) {
					t.Parallel()
					require.NoErrorf(t, ex.processOrderEvent(ctx, event, &OrderEventData{ID: 1, AmountAtCreate: preciseNumber(t, tc.atCreate), RemainingAmount: preciseNumber(t, tc.remaining), AmountTraded: types.Number(tc.traded)}, wsSpotPair, asset.Spot), "processOrderEvent must not error for %s remaining of %s", tc.remaining, tc.atCreate)
					payloads := dataHandlerPayloads(t, ex)
					require.Lenf(t, payloads, 1, "the data handler must receive the event for %s remaining of %s", tc.remaining, tc.atCreate)
					d, ok := payloads[0].(*order.Detail)
					require.Truef(t, ok, "the payload must be an order detail for %s remaining of %s", tc.remaining, tc.atCreate)
					assert.Equalf(t, tc.executed, d.ExecutedAmount, "processOrderEvent should subtract the exact amounts for %s remaining of %s", tc.remaining, tc.atCreate)
					assert.Equalf(t, order.PartiallyFilled, d.Status, "processOrderEvent should report an executed amount as partially filled for %s remaining of %s", tc.remaining, tc.atCreate)
					assert.Truef(t, d.IsActive(), "processOrderEvent should relay an order with some amount left as active for %s remaining of %s", tc.remaining, tc.atCreate)
				})
			}
		}
	})
	t.Run("nothing left", func(t *testing.T) {
		t.Parallel()
		for _, event := range []string{orderEventChanged, orderEventCreated, orderEventReplaced} {
			ex := newWebsocketTestInstance(t)
			t.Run(event, func(t *testing.T) {
				t.Parallel()
				require.NoErrorf(t, ex.processOrderEvent(t.Context(), event, &OrderEventData{ID: 1, AmountAtCreate: preciseNumber(t, "1"), RemainingAmount: preciseNumber(t, "0")}, wsSpotPair, asset.Spot), "processOrderEvent must not error for %s", event)
				payloads := dataHandlerPayloads(t, ex)
				require.Lenf(t, payloads, 1, "the data handler must receive the %s event", event)
				d, ok := payloads[0].(*order.Detail)
				require.Truef(t, ok, "the %s payload must be an order detail", event)
				assert.Equalf(t, 1.0, d.ExecutedAmount, "processOrderEvent should report the whole amount as executed for %s with nothing left", event)
				assert.Falsef(t, d.IsActive(), "processOrderEvent should not relay an order with nothing left as active for %s", event)
			})
		}
	})
	ex := newWebsocketTestInstance(t)
	err := ex.processOrderEvent(t.Context(), orderEventCreated, &OrderEventData{RemainingAmount: preciseNumber(t, "1")}, wsPerpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, errOrderIDMissing, "processOrderEvent should error without an order ID")
	err = ex.handleWSAccountOrder(t.Context(), nil, orderEventCreated, []byte(`{"id":"wibble"}`), wsPerpetualPair, asset.PerpetualContract)
	assert.Error(t, err, "handleWSAccountOrder should error on malformed data")

	t.Run("events", func(t *testing.T) {
		ctx := t.Context()
		// Serial and in order, as the events go through the same exchange; each checks the payload it relays
		for _, tc := range []struct {
			name, event, data string
			exp               any
		}{
			{
				name:  "order changed",
				event: orderEventChanged,
				data:  `{"id":1500000001,"id_str":"1500000001","client_order_id":"my-order-001","amount":0.5,"amount_str":"0.50000000","amount_traded":"0","amount_at_create":"0.50000000","price":61200.00,"price_str":"61200.00","order_type":0,"order_subtype":0,"datetime":"1712131200","microtimestamp":"1712131200000000","trade_account_id":0,"is_liquidation":false}`,
				exp: &order.Detail{
					Exchange:        ex.Name,
					OrderID:         "1500000001",
					ClientOrderID:   "my-order-001",
					Type:            order.Limit,
					TimeInForce:     order.GoodTillCancel,
					Side:            order.Buy,
					Status:          order.Open,
					AssetType:       asset.PerpetualContract,
					Pair:            wsPerpetualPair,
					Date:            time.UnixMicro(1712131200000000),
					LastUpdated:     time.UnixMicro(1712131200000000),
					Price:           61200,
					Amount:          0.5,
					RemainingAmount: 0.5,
				},
			},
			{
				name:  "order replaced",
				event: orderEventReplaced,
				data:  `{"id":1500000002,"id_str":"1500000002","orig_order_id":1500000001,"client_order_id":"my-order-002","amount":0.3,"amount_str":"0.30000000","amount_traded":"0.00000000","amount_at_create":"0.30000000","price":61500.00,"price_str":"61500.00","order_type":0,"order_subtype":8,"datetime":"1712131201","microtimestamp":"1712131201000000","trade_account_id":0,"is_liquidation":false}`,
				exp: []order.Detail{
					{
						Exchange:        ex.Name,
						OrderID:         "1500000002",
						ClientOrderID:   "my-order-002",
						Type:            order.Limit,
						TimeInForce:     order.GoodTillTime,
						Side:            order.Buy,
						Status:          order.New,
						AssetType:       asset.PerpetualContract,
						Pair:            wsPerpetualPair,
						Date:            time.UnixMicro(1712131201000000),
						LastUpdated:     time.UnixMicro(1712131201000000),
						Price:           61500,
						Amount:          0.3,
						RemainingAmount: 0.3,
					},
					{
						Exchange:    ex.Name,
						OrderID:     "1500000001",
						Status:      order.Cancelled,
						AssetType:   asset.PerpetualContract,
						Pair:        wsPerpetualPair,
						LastUpdated: time.UnixMicro(1712131201000000),
					},
				},
			},
			{
				// The API's account order data example, which shows half the order already executed
				name:  "partly executed order created",
				event: orderEventCreated,
				data:  `{"id":1458532827766784,"id_str":"1458532827766784","order_type":0,"order_subtype":0,"datetime":"1643698764","microtimestamp":"1643698764000000","amount":0.5,"amount_str":"0.5","amount_traded":"0.5","amount_at_create":"1.0","price":50000,"price_str":"50000.00","is_liquidation":false,"trade_account_id":0,"client_order_id":"my-order-123","stop_price":"48000.00"}`,
				exp: &order.Detail{
					Exchange:        ex.Name,
					OrderID:         "1458532827766784",
					ClientOrderID:   "my-order-123",
					Type:            order.Limit,
					TimeInForce:     order.GoodTillCancel,
					Side:            order.Buy,
					Status:          order.PartiallyFilled,
					AssetType:       asset.PerpetualContract,
					Pair:            wsPerpetualPair,
					Date:            time.UnixMicro(1643698764000000),
					LastUpdated:     time.UnixMicro(1643698764000000),
					Price:           50000,
					Amount:          1,
					RemainingAmount: 0.5,
					ExecutedAmount:  0.5,
					TriggerPrice:    48000,
				},
			},
			{
				name:  "partly executed market order created",
				event: orderEventCreated,
				data:  `{"id":1500000011,"id_str":"1500000011","order_type":1,"order_subtype":2,"datetime":"1712131209","microtimestamp":"1712131209000000","amount":0.5,"amount_str":"0.50000000","amount_traded":"0.50000000","amount_at_create":"1.00000000","price":0,"price_str":"0","trade_account_id":0,"is_liquidation":false}`,
				exp: &order.Detail{
					Exchange:        ex.Name,
					OrderID:         "1500000011",
					Type:            order.Market,
					Side:            order.Sell,
					Status:          order.PartiallyFilled,
					AssetType:       asset.PerpetualContract,
					Pair:            wsPerpetualPair,
					Date:            time.UnixMicro(1712131209000000),
					LastUpdated:     time.UnixMicro(1712131209000000),
					Amount:          1,
					RemainingAmount: 0.5,
					ExecutedAmount:  0.5,
				},
			},
			{
				name:  "partly executed replacement",
				event: orderEventReplaced,
				data:  `{"id":1500000010,"id_str":"1500000010","orig_order_id":1500000002,"client_order_id":"my-order-010","amount":0.1,"amount_str":"0.10000000","amount_traded":"0.20000000","amount_at_create":"0.30000000","price":61500.00,"price_str":"61500.00","order_type":1,"order_subtype":0,"datetime":"1712131208","microtimestamp":"1712131208000000","trade_account_id":0,"is_liquidation":false}`,
				exp: []order.Detail{
					{
						Exchange:        ex.Name,
						OrderID:         "1500000010",
						ClientOrderID:   "my-order-010",
						Type:            order.Limit,
						TimeInForce:     order.GoodTillCancel,
						Side:            order.Sell,
						Status:          order.PartiallyFilled,
						AssetType:       asset.PerpetualContract,
						Pair:            wsPerpetualPair,
						Date:            time.UnixMicro(1712131208000000),
						LastUpdated:     time.UnixMicro(1712131208000000),
						Price:           61500,
						Amount:          0.3,
						RemainingAmount: 0.1,
						ExecutedAmount:  0.2,
					},
					{
						Exchange:    ex.Name,
						OrderID:     "1500000002",
						Status:      order.Cancelled,
						AssetType:   asset.PerpetualContract,
						Pair:        wsPerpetualPair,
						LastUpdated: time.UnixMicro(1712131208000000),
					},
				},
			},
			{
				name:  "replacement with cumulative execution and no new trade",
				event: orderEventReplaced,
				data:  `{"activation_price":"49000.00","amount":0.5,"amount_at_create":"1.0","amount_str":"0.5","amount_traded":"0","client_order_id":"my-order-123","datetime":"1643698765","id":1458532827766786,"id_str":"1458532827766786","is_liquidation":false,"microtimestamp":"1643698765000000","order_subtype":22,"order_type":1,"orig_order_id":1458532827766700,"price":50000,"price_str":"50000.00","reduce_only":true,"stop_price":"48000.00","trade_account_id":0,"trailing_delta":50}`,
				exp: []order.Detail{
					{
						Exchange:        ex.Name,
						OrderID:         "1458532827766786",
						ClientOrderID:   "my-order-123",
						Type:            order.StopLimit,
						Side:            order.Sell,
						Status:          order.PartiallyFilled,
						AssetType:       asset.PerpetualContract,
						Pair:            wsPerpetualPair,
						Date:            time.UnixMicro(1643698765000000),
						LastUpdated:     time.UnixMicro(1643698765000000),
						Amount:          1.0,
						ExecutedAmount:  0.5,
						RemainingAmount: 0.5,
						Price:           50000.0,
						TriggerPrice:    48000.0,
						ReduceOnly:      true,
					},
					{
						Exchange:    ex.Name,
						OrderID:     "1458532827766700",
						Status:      order.Cancelled,
						AssetType:   asset.PerpetualContract,
						Pair:        wsPerpetualPair,
						LastUpdated: time.UnixMicro(1643698765000000),
					},
				},
			},
			{
				name:  "market creation before an amount is known",
				event: orderEventCreated,
				data:  `{"id":1658864794234880,"id_str":"1658864794234880","order_type":0,"datetime":"1693831262","microtimestamp":"1693831262313000","amount":0,"amount_str":"0","amount_traded":"0","amount_at_create":"0","price":999999999,"price_str":"999999999","trade_account_id":3141592,"client_order_id":"test_market_buy"}`,
				exp: &order.Detail{
					Exchange:      ex.Name,
					OrderID:       "1658864794234880",
					ClientOrderID: "test_market_buy",
					Type:          order.Limit,
					TimeInForce:   order.GoodTillCancel,
					Side:          order.Buy,
					Status:        order.New,
					AssetType:     asset.PerpetualContract,
					Pair:          wsPerpetualPair,
					Date:          time.UnixMicro(1693831262313000),
					LastUpdated:   time.UnixMicro(1693831262313000),
					Price:         999999999.0,
					AccountID:     "3141592",
				},
			},
			{
				name:  "unexecuted limit creation",
				event: orderEventCreated,
				data:  `{"id":1658869033291777,"id_str":"1658869033291777","order_type":1,"datetime":"1693832297","microtimestamp":"1693832297239000","amount":0.00038692,"amount_str":"0.00038692","amount_traded":"0","amount_at_create":"0.00038692","price":25845,"price_str":"25845","trade_account_id":3141592,"client_order_id":"test_limit_sell"}`,
				exp: &order.Detail{
					Exchange:        ex.Name,
					OrderID:         "1658869033291777",
					ClientOrderID:   "test_limit_sell",
					Type:            order.Limit,
					TimeInForce:     order.GoodTillCancel,
					Side:            order.Sell,
					Status:          order.New,
					AssetType:       asset.PerpetualContract,
					Pair:            wsPerpetualPair,
					Date:            time.UnixMicro(1693832297239000),
					LastUpdated:     time.UnixMicro(1693832297239000),
					Amount:          0.00038692,
					RemainingAmount: 0.00038692,
					Price:           25845.0,
					AccountID:       "3141592",
				},
			},
			{
				name:  "stop limit activated",
				event: orderEventStopActive,
				data:  `{"id":1500000003,"id_str":"1500000003","amount":0.01,"amount_str":"0.01000","amount_traded":"0","amount_at_create":"0.01000","price":83000,"price_str":"83000","order_type":1,"order_subtype":22,"datetime":"1712131202","microtimestamp":"1712131202000000","trade_account_id":0,"is_liquidation":false,"reduce_only":true,"stop_price":"83500"}`,
				exp: &order.Detail{
					Exchange:        ex.Name,
					OrderID:         "1500000003",
					Type:            order.StopLimit,
					Side:            order.Sell,
					Status:          order.Active,
					AssetType:       asset.PerpetualContract,
					Pair:            wsPerpetualPair,
					Date:            time.UnixMicro(1712131202000000),
					LastUpdated:     time.UnixMicro(1712131202000000),
					Price:           83000,
					Amount:          0.01,
					RemainingAmount: 0.01,
					ReduceOnly:      true,
					TriggerPrice:    83500,
				},
			},
			{
				name:  "stop market deactivated",
				event: orderEventStopInactive,
				data:  `{"id":1500000004,"id_str":"1500000004","amount":0.01,"amount_str":"0.01000","amount_traded":"0","amount_at_create":"0.01000","price":0,"price_str":"0","order_type":1,"order_subtype":20,"datetime":"1712131203","microtimestamp":"1712131203000000","trade_account_id":0,"is_liquidation":false,"stop_price":"82000"}`,
				exp: &order.Detail{
					Exchange:        ex.Name,
					OrderID:         "1500000004",
					Type:            order.StopMarket,
					Side:            order.Sell,
					Status:          order.Cancelled,
					AssetType:       asset.PerpetualContract,
					Pair:            wsPerpetualPair,
					Date:            time.UnixMicro(1712131203000000),
					LastUpdated:     time.UnixMicro(1712131203000000),
					Amount:          0.01,
					RemainingAmount: 0.01,
					TriggerPrice:    82000,
				},
			},
			{
				name:  "partly executed order deleted",
				event: orderEventDeleted,
				data:  `{"client_order_id":"my-order-005","amount_str":"0.40000000","amount_at_create":"1.00000000","price_str":"61000","order_type":0,"microtimestamp":"1712131204000000","trade_account_id":42}`,
				exp: &order.Detail{
					Exchange:        ex.Name,
					ClientOrderID:   "my-order-005",
					AccountID:       "42",
					Type:            order.Limit,
					TimeInForce:     order.GoodTillCancel,
					Side:            order.Buy,
					Status:          order.PartiallyCancelled,
					AssetType:       asset.PerpetualContract,
					Pair:            wsPerpetualPair,
					Date:            time.UnixMicro(1712131204000000),
					LastUpdated:     time.UnixMicro(1712131204000000),
					Price:           61000,
					Amount:          1,
					RemainingAmount: 0.4,
					ExecutedAmount:  0.6,
				},
			},
			{
				name:  "unexecuted order deleted",
				event: orderEventDeleted,
				data:  `{"id":1500000006,"amount_str":"1.00000000","amount_at_create":"1.00000000","price_str":"61000","order_type":0,"microtimestamp":"1712131205000000"}`,
				exp: &order.Detail{
					Exchange:        ex.Name,
					OrderID:         "1500000006",
					Type:            order.Limit,
					TimeInForce:     order.GoodTillCancel,
					Side:            order.Buy,
					Status:          order.Cancelled,
					AssetType:       asset.PerpetualContract,
					Pair:            wsPerpetualPair,
					Date:            time.UnixMicro(1712131205000000),
					LastUpdated:     time.UnixMicro(1712131205000000),
					Price:           61000,
					Amount:          1,
					RemainingAmount: 1,
				},
			},
			{
				name:  "filled order deleted",
				event: orderEventDeleted,
				data:  `{"id":1500000007,"amount_str":"0","amount_at_create":"1.00000000","price_str":"61000","order_type":0,"microtimestamp":"1712131206000000"}`,
				exp: &order.Detail{
					Exchange:       ex.Name,
					OrderID:        "1500000007",
					Type:           order.Limit,
					TimeInForce:    order.GoodTillCancel,
					Side:           order.Buy,
					Status:         order.Filled,
					AssetType:      asset.PerpetualContract,
					Pair:           wsPerpetualPair,
					Date:           time.UnixMicro(1712131206000000),
					LastUpdated:    time.UnixMicro(1712131206000000),
					Price:          61000,
					Amount:         1,
					ExecutedAmount: 1,
				},
			},
			{
				name:  "trailing stop activated",
				event: orderEventStopActive,
				data:  `{"id":1500000009,"amount_str":"0.01000","amount_at_create":"0.01000","price_str":"0","order_type":1,"order_subtype":24,"microtimestamp":"1712131207000000","activation_price":"50000","trailing_delta":"50"}`,
				exp: &order.Detail{
					Exchange:        ex.Name,
					OrderID:         "1500000009",
					Type:            order.TrailingStop,
					Side:            order.Sell,
					Status:          order.Active,
					AssetType:       asset.PerpetualContract,
					Pair:            wsPerpetualPair,
					Date:            time.UnixMicro(1712131207000000),
					LastUpdated:     time.UnixMicro(1712131207000000),
					Amount:          0.01,
					RemainingAmount: 0.01,
					TriggerPrice:    50000,
				},
			},
			{
				name:  "unknown event",
				event: "order_unknown",
				data:  `{"id":1500000008}`,
				exp:   websocket.UnhandledMessageWarning{Message: fmt.Sprintf("%s%sorder_unknown %+v", ex.Name, websocket.UnhandledMessage, &OrderEventData{ID: 1500000008})},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoErrorf(t, ex.handleWSAccountOrder(ctx, nil, tc.event, []byte(tc.data), wsPerpetualPair, asset.PerpetualContract), "handleWSAccountOrder must not error for %s", tc.event)
				assert.Equal(t, []any{tc.exp}, relayedPayloads(t, ex), "order events should be sent to the data handler")
			})
		}
	})

	// A replacement and the order it replaced take one payload, so the data handler accepts or refuses them together
	ex.Websocket.DataHandler = stream.NewRelay(1)
	require.NoError(t, ex.processOrderEvent(t.Context(), orderEventReplaced, &OrderEventData{ID: 2, OriginalOrderID: 1}, wsPerpetualPair, asset.PerpetualContract), "processOrderEvent must relay a replacement to a data handler with room for one payload")
	require.Len(t, ex.Websocket.DataHandler.C, 1, "the data handler must receive one payload")
	replacement, ok := (<-ex.Websocket.DataHandler.C).Data.([]order.Detail)
	require.True(t, ok, "a replacement must be relayed as order details")
	assert.Len(t, replacement, 2, "the payload should hold the replacement and the order it replaced")
	ex.Websocket.DataHandler = fullDataHandler(t)
	assert.Error(t, ex.processOrderEvent(t.Context(), orderEventReplaced, &OrderEventData{ID: 2, OriginalOrderID: 1}, wsPerpetualPair, asset.PerpetualContract), "processOrderEvent should error when the data handler refuses a replacement")

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The deleted order's totals are read from the live API")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, api := newAuthenticatedTestInstance(t)
		deletion := expiredOrderDeletion(t)
		require.NoError(t, ex.processOrderEvent(t.Context(), deletion.event, &deletion.data, deletion.pair, deletion.asset), "processOrderEvent must not error")
		waitForOrderTotalFetches(t, ex)
		requireExpiredOrderDeletionRelayed(t, ex)
		requireExpiredOrderNotFound(t, api)
	})
}

// orderEventsKey is the market and order source of the events orderEventFrame returns
var orderEventsKey = wsSpotPair.String() + "|" + asset.Spot.String() + "|orderbook"

// orderEventFrame returns a private orders channel event for an order, chained to the event before it
func orderEventFrame(eventID, preEventID string, orderID uint64) []byte {
	pre := "null"
	if preEventID != "" {
		pre = `"` + preEventID + `"`
	}
	return fmt.Appendf(nil, `{"event":"order_changed","channel":"private-my_orders_btcusd-123456","event_id":%q,"pre_event_id":%s,"order_source":"orderbook","data":{"id":%d,"amount_str":"0.5","amount_at_create":"1","price_str":"61200","order_type":0,"microtimestamp":"1712131200000000"}}`, eventID, pre, orderID)
}

// relayedOrderIDs returns the IDs of the orders relayed to the data handler since it was last read
func relayedOrderIDs(t *testing.T, ex *Exchange) []string {
	t.Helper()
	var ids []string
	for {
		select {
		case p := <-ex.Websocket.DataHandler.C:
			d, ok := p.Data.(*order.Detail)
			require.Truef(t, ok, "the data handler must only receive order details, not %T %v", p.Data, p.Data)
			ids = append(ids, d.OrderID)
		default:
			return ids
		}
	}
}

// fullDataHandler returns a data handler whose buffer is full, so it refuses everything sent to it
func fullDataHandler(t *testing.T) *stream.Relay {
	t.Helper()
	r := stream.NewRelay(1)
	require.NoError(t, r.Send(t.Context(), "filler"), "Send must not error")
	return r
}

// newOrderEventsTestExchange returns an exchange whose account order data requests return events event-N for order N,
// from the since ID inclusive to the until ID exclusive and at most 1000 at a time as the API does, with no order ID
// for the events listed in withoutOrderID, and a function returning the since ID of every request
// A request fails when fail returns true for its since ID, and like the API, a range which is empty is rejected
func newOrderEventsTestExchange(t *testing.T, fail func(sinceID string) bool, withoutOrderID ...int) (ex *Exchange, sinceIDs func() []string) {
	t.Helper()
	var mu sync.Mutex
	var received []string
	ex = newTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v2/account_order_data/", r.URL.Path, "path should be the account order data")
		assert.NoError(t, r.ParseForm(), "ParseForm should not error")
		sinceID := r.PostForm.Get("since_id")
		mu.Lock()
		received = append(received, sinceID)
		mu.Unlock()
		since, err := strconv.Atoi(strings.TrimPrefix(sinceID, "event-"))
		assert.NoError(t, err, "since_id should name an event")
		until, err := strconv.Atoi(strings.TrimPrefix(r.PostForm.Get("until_id"), "event-"))
		assert.NoError(t, err, "until_id should name an event")
		if until <= since {
			w.WriteHeader(http.StatusBadRequest)
			_, err = w.Write([]byte(`{"status":"error","reason":"Invalid event ID range: until_id must be greater than since_id.","response_code":"400.085"}`))
			assert.NoError(t, err, "Write should not error")
			return
		}
		if fail != nil && fail(sinceID) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var events []string
		for i := since; i < until && len(events) < maxResultLimit; i++ {
			orderID := i
			if slices.Contains(withoutOrderID, i) {
				orderID = 0
			}
			events = append(events, fmt.Sprintf(`{"event":"order_changed","event_id":"event-%d","order_source":"orderbook","data":{"id":%d,"amount_str":"0.5","amount_at_create":"1"}}`, i, orderID))
		}
		_, err = w.Write([]byte("[" + strings.Join(events, ",") + "]"))
		assert.NoError(t, err, "Write should not error")
	})
	ex.Websocket.DataHandler = stream.NewRelay(100)
	return ex, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(received)
	}
}

// newAuthenticatedTestInstance returns a live exchange with the package exchange's credentials, which relays order
// updates to a data handler of its own and records each request it sends with the API's answer
func newAuthenticatedTestInstance(t *testing.T) (*Exchange, *apiExchangeRecorder) {
	t.Helper()
	ex := newLiveTestInstance(t)
	creds, err := e.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	ex.API.AuthenticatedSupport = true
	ex.SetCredentials(creds)
	ex.Websocket.DataHandler = stream.NewRelay(100000)
	recorder := &apiExchangeRecorder{base: http.DefaultTransport}
	require.NoError(t, ex.SetHTTPClient(&http.Client{Transport: recorder, Timeout: time.Minute}), "SetHTTPClient must not error")
	return ex, recorder
}

// apiExchange is a request sent to the API, with the API's answer and whether the requester retries the request after it
type apiExchange struct {
	path, body, response string
	status               int
	retryable            bool
}

// apiExchangeRecorder records the requests sent through it with the API's answers, so a live case can check the answer
// to a request its function sends off the test's goroutine
type apiExchangeRecorder struct {
	base      http.RoundTripper
	mu        sync.Mutex
	exchanges []apiExchange
}

// RoundTrip sends a request through the base transport, and records it with the API's answer once the answer is closed,
// so that the requester reads, retries and fails on the answer as it would without the recorder
func (r *apiExchangeRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	x := apiExchange{path: req.URL.Path}
	if req.GetBody != nil {
		// The copy only feeds the record, so a copy which cannot be read leaves the record short rather than the request
		if b, err := req.GetBody(); err == nil {
			body, _ := io.ReadAll(b)
			_ = b.Close()
			x.body = string(body)
		}
	}
	resp, err := r.base.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	x.status = resp.StatusCode
	x.retryable, _ = request.DefaultRetryPolicy(resp, nil)
	resp.Body = &recordedBody{ReadCloser: resp.Body, recorder: r, exchange: x}
	return resp, nil
}

// requestsTo returns the recorded requests to a path in the order their answers were closed
func (r *apiExchangeRecorder) requestsTo(path string) []apiExchange {
	r.mu.Lock()
	defer r.mu.Unlock()
	var sent []apiExchange
	for _, x := range r.exchanges {
		if strings.HasSuffix(x.path, path) {
			sent = append(sent, x)
		}
	}
	return sent
}

// recordedBody passes an answer through to the requester, and records its exchange with what was read once closed
type recordedBody struct {
	io.ReadCloser
	recorder *apiExchangeRecorder
	exchange apiExchange
	read     bytes.Buffer
	closed   sync.Once
}

// Read reads the answer, keeping what it reads for the record
func (b *recordedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read.Write(p[:n])
	return n, err
}

// Close closes the answer and records its exchange
func (b *recordedBody) Close() error {
	b.closed.Do(func() {
		b.exchange.response = b.read.String()
		b.recorder.mu.Lock()
		b.recorder.exchanges = append(b.recorder.exchanges, b.exchange)
		b.recorder.mu.Unlock()
	})
	return b.ReadCloser.Close()
}

// requireExpiredOrderNotFound checks that every order status read sent asked for order 1, that only a read whose answer
// the requester retries was repeated, and that the API refused the last as an order it does not hold, as it returns
// closed orders for 30 days
func requireExpiredOrderNotFound(t *testing.T, r *apiExchangeRecorder) {
	t.Helper()
	reads := r.requestsTo("/v2/order_status/")
	require.NotEmpty(t, reads, "the order's totals must be read")
	for _, x := range reads {
		assert.Equal(t, "id=1", x.body, "the read should ask for order 1")
	}
	for _, x := range reads[:len(reads)-1] {
		assert.Truef(t, x.retryable, "the read should only be repeated after an answer the requester retries, not status %d", x.status)
	}
	last := reads[len(reads)-1]
	err := checkResponseError(json.RawMessage(last.response), last.status >= http.StatusBadRequest)
	requireRefusedOnMerits(t, err)
	assert.ErrorContains(t, err, "Order not found", "the API should answer that it holds no such order")
}

// requireExpiredOrderDeletionRelayed checks that the deletion of order 1 was relayed alone, half executed
func requireExpiredOrderDeletionRelayed(t *testing.T, ex *Exchange) {
	t.Helper()
	require.Len(t, ex.Websocket.DataHandler.C, 1, "the deletion alone must be relayed")
	d, ok := (<-ex.Websocket.DataHandler.C).Data.(*order.Detail)
	require.True(t, ok, "the deletion must be relayed as an order detail")
	assert.Equal(t, "1", d.OrderID, "the deletion should be of order 1")
	assert.Equal(t, order.PartiallyCancelled, d.Status, "an order deleted half executed should be partially cancelled")
	assert.Equal(t, 1.0, d.Amount, "the deletion should hold the order's amount")
	assert.Equal(t, 0.5, d.ExecutedAmount, "the deletion should hold the executed amount")
	assert.Equal(t, 0.5, d.RemainingAmount, "the deletion should hold the remaining amount")
}

// expiredOrderDeletion returns a deleted order event which executed half of order 1, which the API no longer returns
func expiredOrderDeletion(t *testing.T) *keptOrderEvent {
	t.Helper()
	return &keptOrderEvent{
		eventID:     "live-deletion",
		event:       orderEventDeleted,
		data:        OrderEventData{ID: 1, AmountAtCreate: preciseNumber(t, "1"), RemainingAmount: preciseNumber(t, "0.5"), Microtimestamp: types.Time(time.Now())},
		pair:        spotPair,
		asset:       asset.Spot,
		orderSource: "orderbook",
	}
}

func TestHandleWebsocketAccountOrder(t *testing.T) {
	t.Parallel()
	t.Run("captured order events", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestInstance(t)
		testexch.FixtureToDataHandler(t, "testdata/wsMyOrders.jsonl", func(ctx context.Context, b []byte) error { return ex.wsHandleData(ctx, nil, b) })
		payloads := dataHandlerPayloads(t, ex)
		require.Len(t, payloads, 8, "the data handler must receive an update for each order event")

		// The fixture was captured before order subtypes were published, so every order is decoded as a limit order
		partialMarketBuy, partialMarketSell := 0.00038666, 0.00038678
		for i, exp := range []struct {
			name, orderID, clientOrderID              string
			status                                    order.Status
			side                                      order.Side
			price, amount, remainingAmount, execution float64
			date                                      time.Time
		}{
			{"market buy created", "1658864794234880", "test_market_buy", order.New, order.Buy, 999999999, 0, 0, 0, time.UnixMicro(1693831262313000)},
			{"market buy partly filled", "1658864794234880", "test_market_buy", order.PartiallyFilled, order.Buy, 25862, 0.00038667, 0.00000001, partialMarketBuy, time.UnixMicro(1693831262313000)},
			{"market buy partly cancelled", "1658864794234880", "test_market_buy", order.PartiallyCancelled, order.Buy, 25862, 0.00038667, 0.00000001, partialMarketBuy, time.UnixMicro(1693831262313000)},
			{"market sell created", "1658870500933632", "test_market_sell", order.New, order.Sell, 0, 0, 0, 0, time.UnixMicro(1693832655550000)},
			{"market sell partly filled", "1658870500933632", "test_market_sell", order.PartiallyFilled, order.Sell, 25854, 0.00038679, 0.00000001, partialMarketSell, time.UnixMicro(1693832655550000)},
			{"market sell partly cancelled", "1658870500933632", "test_market_sell", order.PartiallyCancelled, order.Sell, 25854, 0.00038679, 0.00000001, partialMarketSell, time.UnixMicro(1693832655550000)},
			{"limit sell created", "1658869033291777", "test_limit_sell", order.New, order.Sell, 25845, 0.00038692, 0.00038692, 0, time.UnixMicro(1693832297239000)},
			{"limit sell filled", "1658869033291777", "test_limit_sell", order.Filled, order.Sell, 25845, 0.00038692, 0, 0.00038692, time.UnixMicro(1693832302664000)},
		} {
			t.Run(exp.name, func(t *testing.T) {
				t.Parallel()
				d, ok := payloads[i].(*order.Detail)
				require.Truef(t, ok, "payload %d must be an order detail", i)
				assert.Equalf(t, &order.Detail{
					Exchange:        ex.Name,
					OrderID:         exp.orderID,
					ClientOrderID:   exp.clientOrderID,
					Type:            order.Limit,
					TimeInForce:     order.GoodTillCancel,
					Side:            exp.side,
					Status:          exp.status,
					AssetType:       asset.Spot,
					Pair:            wsSpotPair,
					Date:            exp.date,
					LastUpdated:     exp.date,
					AccountID:       "3141592",
					Price:           exp.price,
					Amount:          exp.amount,
					RemainingAmount: exp.remainingAmount,
					ExecutedAmount:  exp.execution,
				}, d, "order event %d should be correct", i)
			})
		}
	})
	t.Run("gap recovery", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var requests []url.Values
		failRecovery := true
		var totalsFetched []url.Values
		ex := newTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.NoError(t, r.ParseForm(), "ParseForm should not error")
			mu.Lock()
			defer mu.Unlock()
			if r.URL.Path == "/api/v2/order_status/" {
				// The recovered deletion of an order which executed fetches its totals, which this test leaves unanswered
				totalsFetched = append(totalsFetched, r.PostForm)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			assert.Equal(t, "/api/v2/account_order_data/", r.URL.Path, "path should be the account order data")
			if failRecovery {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			requests = append(requests, r.PostForm)
			// Events are returned from the since ID inclusive, at most 1000 at a time
			var events []string
			switch r.PostForm.Get("since_id") {
			case "event-2":
				for i := 2; i <= 1001; i++ {
					events = append(events, fmt.Sprintf(`{"event":"order_changed","event_id":"event-%d","order_source":"orderbook","data":{"id":%d,"amount_str":"0.5","amount_at_create":"1"}}`, i, i))
				}
			case "event-1001":
				events = append(events,
					`{"event":"order_changed","event_id":"event-1001","order_source":"orderbook","data":{"id":1001,"amount_str":"0.5","amount_at_create":"1"}}`,
					`{"event":"order_deleted","event_id":"event-1002","order_source":"orderbook","data":{"id":1002,"amount_str":"0","amount_at_create":"1"}}`)
			}
			_, err := w.Write([]byte("[" + strings.Join(events, ",") + "]"))
			assert.NoError(t, err, "Write should not error")
		})
		ex.Websocket.DataHandler = stream.NewRelay(2000)

		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "event-0", 1)), "the first event must be processed")
		assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be processed without recovery")
		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-2", "event-1", 2)), "a chained event must be processed")
		assert.Equal(t, []string{"2"}, relayedOrderIDs(t, ex), "a chained event should be processed without recovery")

		// A gap whose recovery fails holds the event back, and is retried from the same event with the next event
		err := ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1002", "event-1001", 1002))
		assert.ErrorIs(t, err, errOrderEventRecovery, "a failed recovery should be reported")
		assert.Empty(t, relayedOrderIDs(t, ex), "an event should not be relayed before the events missed ahead of it")

		mu.Lock()
		failRecovery = false
		mu.Unlock()
		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1003", "event-1002", 1003)), "an event after a gap must be processed")
		ids := relayedOrderIDs(t, ex)
		require.Len(t, ids, 1001, "every missed event must be processed once before the event")
		assert.Equal(t, "3", ids[0], "recovered events should start after the last processed event")
		assert.Equal(t, "1001", ids[998], "recovered events should be paged")
		assert.Equal(t, "1002", ids[999], "the event held back by the failed recovery should be recovered")
		assert.Equal(t, "1003", ids[1000], "the event should be processed after the recovered events")
		mu.Lock()
		assert.Equal(t, []url.Values{
			{"market": {"BTC/USD"}, "order_source": {"orderbook"}, "since_id": {"event-2"}, "until_id": {"event-1003"}},
			{"market": {"BTC/USD"}, "order_source": {"orderbook"}, "since_id": {"event-1001"}, "until_id": {"event-1003"}},
		}, requests, "recovery should resume from the last processed event and page from the last recovered event")
		mu.Unlock()

		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1004", "event-1003", 1004)), "a chained event must be processed")
		assert.Equal(t, []string{"1004"}, relayedOrderIDs(t, ex), "an event chained to a recovered gap should be processed without recovery")
		waitForOrderTotalFetches(t, ex)
		mu.Lock()
		assert.Equal(t, []url.Values{{"id": {"1002"}}}, totalsFetched, "the totals of the recovered order which executed should be fetched")
		mu.Unlock()
	})
	t.Run("refused events", func(t *testing.T) {
		t.Parallel()
		t.Run("later event", func(t *testing.T) {
			t.Parallel()
			ex, sinceIDs := newOrderEventsTestExchange(t, nil)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "event-0", 1)), "the first event must be processed")
			ex.Websocket.DataHandler = fullDataHandler(t)
			assert.Error(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-2", "event-1", 2)), "a refused event should error")
			ex.Websocket.DataHandler = stream.NewRelay(100)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-3", "event-2", 3)), "the next event must be processed")
			assert.Equal(t, []string{"2", "3"}, relayedOrderIDs(t, ex), "the refused event should be recovered before the next event")
			assert.Equal(t, []string{"event-2"}, sinceIDs(), "recovery should start with the refused event")
		})
		for name, preEventID := range map[string]string{"first event": "event-0", "first event after a server restart": ""} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex, sinceIDs := newOrderEventsTestExchange(t, nil)
				ex.Websocket.DataHandler = fullDataHandler(t)
				assert.Error(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", preEventID, 1)), "a refused event should error")
				ex.Websocket.DataHandler = stream.NewRelay(100)
				require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-2", "event-1", 2)), "the next event must be processed")
				assert.Equal(t, []string{"1", "2"}, relayedOrderIDs(t, ex), "the refused event should be recovered before the next event")
				assert.Equal(t, []string{"event-1"}, sinceIDs(), "recovery should start with the refused event")
			})
		}
		t.Run("event after recovery", func(t *testing.T) {
			t.Parallel()
			ex, sinceIDs := newOrderEventsTestExchange(t, nil)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "event-0", 1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			// The data handler takes the two recovered events and refuses the event they were recovered for
			ex.Websocket.DataHandler = stream.NewRelay(2)
			assert.Error(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-4", "event-3", 4)), "a refused event should error")
			assert.Equal(t, []string{"2", "3"}, relayedOrderIDs(t, ex), "the missed events should be relayed")
			ex.Websocket.DataHandler = stream.NewRelay(100)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-5", "event-4", 5)), "the next event must be processed")
			assert.Equal(t, []string{"4", "5"}, relayedOrderIDs(t, ex), "only the refused event should be recovered before the next event")
			assert.Equal(t, []string{"event-1", "event-4"}, sinceIDs(), "recovery should resume with the refused event")
		})
		t.Run("recovered event", func(t *testing.T) {
			t.Parallel()
			ex, sinceIDs := newOrderEventsTestExchange(t, nil)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "event-0", 1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			// The data handler takes one recovered event and refuses the next
			ex.Websocket.DataHandler = stream.NewRelay(1)
			err := ex.wsHandleData(t.Context(), nil, orderEventFrame("event-4", "event-3", 4))
			assert.ErrorIs(t, err, errOrderEventRecovery, "a refused recovered event should stop recovery")
			assert.Equal(t, []string{"2"}, relayedOrderIDs(t, ex), "the event should be held back with the events after the refused event")
			ex.Websocket.DataHandler = stream.NewRelay(100)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-5", "event-4", 5)), "the next event must be processed")
			assert.Equal(t, []string{"3", "4", "5"}, relayedOrderIDs(t, ex), "recovery should resume with the refused event")
			assert.Equal(t, []string{"event-1", "event-3"}, sinceIDs(), "recovery should resume with the refused event")
		})
	})
	t.Run("event without an order ID", func(t *testing.T) {
		t.Parallel()
		ex, sinceIDs := newOrderEventsTestExchange(t, nil, 3)
		assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "event-0", 0)), errOrderIDMissing, "an event without an order ID should error")
		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-2", "event-1", 2)), "an event chained to an event without an order ID must be processed")
		assert.Empty(t, sinceIDs(), "an event without an order ID should not be recovered, as its recovered copy has no order ID either")
		assert.Equal(t, []string{"2"}, relayedOrderIDs(t, ex), "the chained event should be relayed")

		// Recovered events without an order ID are reported and skipped, so recovery does not stop at them
		err := ex.wsHandleData(t.Context(), nil, orderEventFrame("event-5", "event-4", 5))
		assert.ErrorIs(t, err, errOrderIDMissing, "a recovered event without an order ID should be reported")
		assert.NotErrorIs(t, err, errOrderEventRecovery, "a recovered event without an order ID should not stop recovery")
		assert.Equal(t, []string{"4", "5"}, relayedOrderIDs(t, ex), "the events after an event without an order ID should be relayed")
		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-6", "event-5", 6)), "a chained event must be processed")
		assert.Equal(t, []string{"6"}, relayedOrderIDs(t, ex), "a chained event should be relayed without recovery")
		assert.Equal(t, []string{"event-2"}, sinceIDs(), "recovery should only be requested for the gap")
	})
	t.Run("repeated event", func(t *testing.T) {
		t.Parallel()
		t.Run("relayed event", func(t *testing.T) {
			t.Parallel()
			ex, sinceIDs := newOrderEventsTestExchange(t, nil)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "event-0", 1)), "the first event must be processed")
			require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "event-0", 1)), "a repeated event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "a repeated event should not be relayed again")
			require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-2", "event-1", 2)), "the next event must be processed")
			assert.Equal(t, []string{"2"}, relayedOrderIDs(t, ex), "the next event should be relayed")
			assert.Empty(t, sinceIDs(), "a repeated event should not be recovered")
		})
		t.Run("refused event", func(t *testing.T) {
			t.Parallel()
			ex, sinceIDs := newOrderEventsTestExchange(t, nil)
			ex.Websocket.DataHandler = fullDataHandler(t)
			assert.Error(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "event-0", 1)), "a refused event should error")
			ex.Websocket.DataHandler = stream.NewRelay(100)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "event-0", 1)), "a repeated refused event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "a repeated refused event should be relayed")
			require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-2", "event-1", 2)), "the next event must be processed")
			assert.Equal(t, []string{"2"}, relayedOrderIDs(t, ex), "the next event should be relayed")
			assert.Empty(t, sinceIDs(), "a repeated event should not be recovered")
		})
	})
	t.Run("recovery page failure", func(t *testing.T) {
		t.Parallel()
		var failed atomic.Bool
		ex, sinceIDs := newOrderEventsTestExchange(t, func(sinceID string) bool {
			return sinceID == "event-1000" && failed.CompareAndSwap(false, true)
		})
		ex.Websocket.DataHandler = stream.NewRelay(2000)
		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "event-0", 1)), "the first event must be processed")
		assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")

		err := ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1003", "event-1002", 1003))
		assert.ErrorIs(t, err, errOrderEventRecovery, "a page which cannot be fetched should be reported")
		ids := relayedOrderIDs(t, ex)
		require.Len(t, ids, 999, "the events of the first page must be relayed")
		assert.Equal(t, "2", ids[0], "recovered events should start after the last relayed event")
		assert.Equal(t, "1000", ids[998], "recovered events should end with the first page")

		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1004", "event-1003", 1004)), "the next event must be processed")
		assert.Equal(t, []string{"1001", "1002", "1003", "1004"}, relayedOrderIDs(t, ex), "recovery should resume after the first page without relaying it again")
		assert.Equal(t, []string{"event-1", "event-1000", "event-1000"}, sinceIDs(), "recovery should resume from the last relayed event")
	})
	t.Run("giving up on recovery", func(t *testing.T) {
		t.Parallel()
		frame := func(id uint64) []byte {
			return orderEventFrame("event-"+strconv.FormatUint(id, 10), "event-"+strconv.FormatUint(id-1, 10), id)
		}
		t.Run("recovery keeps failing", func(t *testing.T) {
			t.Parallel()
			ex, sinceIDs := newOrderEventsTestExchange(t, func(string) bool { return true })
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			ctx := t.Context()
			for _, id := range []uint64{4, 5} {
				err := ex.wsHandleData(ctx, nil, frame(id))
				assert.ErrorIsf(t, err, errOrderEventRecovery, "the failed recovery before event %d should be reported", id)
				assert.NotErrorIsf(t, err, errOrderEventsSkipped, "the failed recovery before event %d should not skip the missed events", id)
				assert.Emptyf(t, relayedOrderIDs(t, ex), "event %d should be held back while recovery fails", id)
			}
			err := ex.wsHandleData(t.Context(), nil, frame(6))
			assert.ErrorIs(t, err, errOrderEventRecovery, "the third failed recovery should be reported")
			assert.ErrorIs(t, err, errOrderEventsSkipped, "the third failed recovery in a row should skip the missed events")
			assert.Equal(t, []string{"4", "5", "6"}, relayedOrderIDs(t, ex), "the events held back should be relayed before the event once the missed events are skipped")
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(7)), "an event chained to the skipped events must be processed")
			assert.Equal(t, []string{"7"}, relayedOrderIDs(t, ex), "an event chained to the skipped events should be relayed without recovery")
			assert.Equal(t, []string{"event-1", "event-1", "event-1"}, sinceIDs(), "recovery should be retried from the last relayed event until the missed events are skipped")
		})
		t.Run("recovery succeeds between failures", func(t *testing.T) {
			t.Parallel()
			var failing atomic.Bool
			failing.Store(true)
			ex, _ := newOrderEventsTestExchange(t, func(string) bool { return failing.Load() })
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			ctx := t.Context()
			for _, id := range []uint64{4, 5} {
				assert.ErrorIsf(t, ex.wsHandleData(ctx, nil, frame(id)), errOrderEventRecovery, "the failed recovery before event %d should be reported", id)
			}
			failing.Store(false)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(6)), "an event after a recovered gap must be processed")
			assert.Equal(t, []string{"1", "2", "3", "4", "5", "6"}, relayedOrderIDs(t, ex), "the missed events should be recovered before the event")
			failing.Store(true)
			err := ex.wsHandleData(t.Context(), nil, frame(9))
			assert.ErrorIs(t, err, errOrderEventRecovery, "a failed recovery should be reported")
			assert.NotErrorIs(t, err, errOrderEventsSkipped, "a failed recovery after a successful one should not skip the missed events")
			assert.Empty(t, relayedOrderIDs(t, ex), "the event should be held back while recovery fails")
		})
		t.Run("no permission", func(t *testing.T) {
			t.Parallel()
			ex := newResponseTestExchange(t, http.StatusForbidden, `{"status":"error","reason":"No permission found","code":"API0003"}`)
			ex.Websocket.DataHandler = stream.NewRelay(100)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			err := ex.wsHandleData(t.Context(), nil, frame(4))
			assert.ErrorIs(t, err, errNoPermission, "the permission error should be reported")
			assert.ErrorIs(t, err, errOrderEventsSkipped, "a recovery the API key lacks permission for should skip the missed events at once")
			assert.Equal(t, []string{"1", "4"}, relayedOrderIDs(t, ex), "the event should be relayed without the missed events")
		})
	})
	t.Run("stale event", func(t *testing.T) {
		t.Parallel()
		var failing atomic.Bool
		ex, sinceIDs := newOrderEventsTestExchange(t, func(string) bool { return failing.Load() })
		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "event-0", 1)), "the first event must be processed")
		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-2", "event-1", 2)), "a chained event must be processed")
		assert.Equal(t, []string{"1", "2"}, relayedOrderIDs(t, ex), "the events should be relayed")
		for range maxOrderEventRecoveryFailures {
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "event-0", 1)), errStaleOrderEvent, "an event before the last one handled should be dropped")
		}
		assert.Empty(t, relayedOrderIDs(t, ex), "an event before the last one handled should not be relayed")

		// Dropped events are not failed recoveries, so a later gap is still held back until recovery has failed three times
		failing.Store(true)
		ctx := t.Context()
		for _, id := range []uint64{5, 6} {
			err := ex.wsHandleData(ctx, nil, orderEventFrame("event-"+strconv.FormatUint(id, 10), "event-"+strconv.FormatUint(id-1, 10), id))
			assert.ErrorIsf(t, err, errOrderEventRecovery, "the failed recovery before event %d should be reported", id)
			assert.NotErrorIsf(t, err, errOrderEventsSkipped, "the failed recovery before event %d should not skip the missed events", id)
		}
		assert.Empty(t, relayedOrderIDs(t, ex), "events should be held back while recovery fails")
		failing.Store(false)
		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-7", "event-6", 7)), "an event after a recovered gap must be processed")
		assert.Equal(t, []string{"3", "4", "5", "6", "7"}, relayedOrderIDs(t, ex), "the missed events should be recovered before the event")
		assert.Equal(t, []string{"event-2", "event-2", "event-2", "event-2", "event-2", "event-2"}, sinceIDs(), "recovery should be requested from the last relayed event")
	})
	t.Run("kept events", func(t *testing.T) {
		t.Parallel()
		frame := func(id uint64) []byte {
			return orderEventFrame("event-"+strconv.FormatUint(id, 10), "event-"+strconv.FormatUint(id-1, 10), id)
		}
		t.Run("refused event", func(t *testing.T) {
			t.Parallel()
			ex, _ := newOrderEventsTestExchange(t, func(string) bool { return true })
			ex.Websocket.DataHandler = fullDataHandler(t)
			assert.Error(t, ex.wsHandleData(t.Context(), nil, frame(1)), "a refused event should error")
			ex.Websocket.DataHandler = stream.NewRelay(100)
			ctx := t.Context()
			for _, id := range []uint64{2, 3} {
				assert.ErrorIsf(t, ex.wsHandleData(ctx, nil, frame(id)), errOrderEventRecovery, "the failed recovery before event %d should be reported", id)
			}
			assert.Empty(t, relayedOrderIDs(t, ex), "events should be held back while recovery fails")
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(4)), errOrderEventsSkipped, "the third failed recovery in a row should skip the missed events")
			assert.Equal(t, []string{"1", "2", "3", "4"}, relayedOrderIDs(t, ex), "the refused event and the events held back should be relayed before the event")
		})
		t.Run("refused recovered event", func(t *testing.T) {
			t.Parallel()
			var failing atomic.Bool
			ex, _ := newOrderEventsTestExchange(t, func(string) bool { return failing.Load() })
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			failing.Store(true)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(4)), errOrderEventRecovery, "a failed recovery should be reported")
			failing.Store(false)
			// The data handler takes one recovered event and refuses the next
			ex.Websocket.DataHandler = stream.NewRelay(1)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(5)), errOrderEventRecovery, "a refused recovered event should stop recovery")
			assert.Equal(t, []string{"2"}, relayedOrderIDs(t, ex), "the recovered events before the refused event should be relayed")
			ex.Websocket.DataHandler = stream.NewRelay(100)
			failing.Store(true)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(6)), errOrderEventsSkipped, "the third failed recovery in a row should skip the missed events")
			assert.Equal(t, []string{"3", "4", "5", "6"}, relayedOrderIDs(t, ex), "the refused recovered event should be relayed ahead of the events held back behind it")
		})
		t.Run("events fetched after a refused event", func(t *testing.T) {
			t.Parallel()
			var failing atomic.Bool
			ex, _ := newOrderEventsTestExchange(t, func(string) bool { return failing.Load() })
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			// Event 4 is only ever fetched, after the refused event 3
			ex.Websocket.DataHandler = stream.NewRelay(1)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(5)), errOrderEventRecovery, "a refused recovered event should stop recovery")
			assert.Equal(t, []string{"2"}, relayedOrderIDs(t, ex), "the recovered events before the refused event should be relayed")
			ex.Websocket.DataHandler = stream.NewRelay(100)
			failing.Store(true)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(6)), errOrderEventRecovery, "a failed recovery should be reported")
			assert.Empty(t, relayedOrderIDs(t, ex), "events should be held back while recovery fails")
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(7)), errOrderEventsSkipped, "the third failed recovery in a row should skip the missed events")
			assert.Equal(t, []string{"3", "4", "5", "6", "7"}, relayedOrderIDs(t, ex), "the refused event and the events fetched after it should be relayed before the events held back")
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(8)), "an event chained to the relayed events must be processed")
			assert.Equal(t, []string{"8"}, relayedOrderIDs(t, ex), "an event chained to the relayed events should be relayed without recovery")
		})
		t.Run("live copy of a fetched event", func(t *testing.T) {
			t.Parallel()
			var failing atomic.Bool
			ex, _ := newOrderEventsTestExchange(t, func(string) bool { return failing.Load() })
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			ex.Websocket.DataHandler = stream.NewRelay(1)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(5)), errOrderEventRecovery, "a refused recovered event should stop recovery")
			assert.Equal(t, []string{"2"}, relayedOrderIDs(t, ex), "the recovered events before the refused event should be relayed")
			ex.Websocket.DataHandler = stream.NewRelay(100)
			failing.Store(true)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-4", "event-3", 4)), errOrderEventRecovery, "a failed recovery should be reported")
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(6)), errOrderEventsSkipped, "the third failed recovery in a row should skip the missed events")
			assert.Equal(t, []string{"3", "4", "5", "6"}, relayedOrderIDs(t, ex), "an event received both fetched and live should be relayed once")
		})
		t.Run("refused while giving up", func(t *testing.T) {
			t.Parallel()
			ex, _ := newOrderEventsTestExchange(t, func(string) bool { return true })
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			ctx := t.Context()
			for _, id := range []uint64{4, 5} {
				assert.ErrorIsf(t, ex.wsHandleData(ctx, nil, frame(id)), errOrderEventRecovery, "the failed recovery before event %d should be reported", id)
			}
			// The data handler takes the first event held back and refuses the next
			ex.Websocket.DataHandler = stream.NewRelay(1)
			err := ex.wsHandleData(t.Context(), nil, frame(6))
			assert.ErrorIs(t, err, errOrderEventsSkipped, "the third failed recovery in a row should skip the missed events")
			assert.ErrorIs(t, err, errOrderEventRecovery, "the refused event should be reported")
			assert.Equal(t, []string{"4"}, relayedOrderIDs(t, ex), "the events held back should be relayed until the data handler refuses one")
			ex.Websocket.DataHandler = stream.NewRelay(100)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(7)), errOrderEventsSkipped, "the next failed recovery should give up at once")
			assert.Equal(t, []string{"5", "6", "7"}, relayedOrderIDs(t, ex), "the rest of the events held back should be relayed before the next event")
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(8)), "an event chained to the relayed events must be processed")
			assert.Equal(t, []string{"8"}, relayedOrderIDs(t, ex), "an event chained to the relayed events should be relayed without recovery")
		})
		t.Run("repeated event refused while giving up", func(t *testing.T) {
			t.Parallel()
			ex, _ := newOrderEventsTestExchange(t, func(string) bool { return true })
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			ctx := t.Context()
			for _, id := range []uint64{4, 5} {
				assert.ErrorIsf(t, ex.wsHandleData(ctx, nil, frame(id)), errOrderEventRecovery, "the failed recovery before event %d should be reported", id)
			}
			// Event 4 arrives again as recovery gives up, and the data handler takes it but refuses event 5
			ex.Websocket.DataHandler = stream.NewRelay(1)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(4)), errOrderEventsSkipped, "the third failed recovery in a row should skip the missed events")
			assert.Equal(t, []string{"4"}, relayedOrderIDs(t, ex), "the repeated event should be relayed among the events held back")
			ex.Websocket.DataHandler = stream.NewRelay(100)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(6)), errOrderEventsSkipped, "the next failed recovery should give up at once")
			assert.Equal(t, []string{"5", "6"}, relayedOrderIDs(t, ex), "the repeated event should not be relayed again")
		})
		t.Run("events recovered while kept", func(t *testing.T) {
			t.Parallel()
			var failing atomic.Bool
			failing.Store(true)
			ex, _ := newOrderEventsTestExchange(t, func(string) bool { return failing.Load() })
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			ctx := t.Context()
			for _, id := range []uint64{4, 5} {
				assert.ErrorIsf(t, ex.wsHandleData(ctx, nil, frame(id)), errOrderEventRecovery, "the failed recovery before event %d should be reported", id)
			}
			failing.Store(false)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(6)), "an event after a recovered gap must be processed")
			assert.Equal(t, []string{"1", "2", "3", "4", "5", "6"}, relayedOrderIDs(t, ex), "the missed events and the events held back should be recovered before the event")
			failing.Store(true)
			for _, id := range []uint64{9, 10} {
				assert.ErrorIsf(t, ex.wsHandleData(ctx, nil, frame(id)), errOrderEventRecovery, "the failed recovery before event %d should be reported", id)
			}
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(11)), errOrderEventsSkipped, "the third failed recovery in a row should skip the missed events")
			assert.Equal(t, []string{"9", "10", "11"}, relayedOrderIDs(t, ex), "the events a recovery relayed should not be relayed again when recovery gives up")
		})
		t.Run("kept event a recovery does not return", func(t *testing.T) {
			t.Parallel()
			var failing atomic.Bool
			ex := newTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				if failing.Load() {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				// The events after the since ID are not available yet, as when the API's event log lags the websocket
				_, err := w.Write([]byte(`[]`))
				assert.NoError(t, err, "Write should not error")
			})
			ex.Websocket.DataHandler = stream.NewRelay(100)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			failing.Store(true)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(3)), errOrderEventRecovery, "a failed recovery should be reported")
			failing.Store(false)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(4)), "an event after a recovery must be processed")
			assert.Equal(t, []string{"3", "4"}, relayedOrderIDs(t, ex), "an event kept should be relayed before the event when the recovery does not return it")
			require.NoError(t, ex.wsHandleData(t.Context(), nil, heartbeatReply), "a heartbeat reply with nothing kept must be processed")
			assert.Empty(t, relayedOrderIDs(t, ex), "a heartbeat reply should relay nothing once the kept event was relayed")
		})
		t.Run("kept event refused after a recovery", func(t *testing.T) {
			t.Parallel()
			var failing atomic.Bool
			ex := newTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				if failing.Load() {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				// The events after the since ID are not available yet, as when the API's event log lags the websocket
				_, err := w.Write([]byte(`[]`))
				assert.NoError(t, err, "Write should not error")
			})
			ex.Websocket.DataHandler = stream.NewRelay(100)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			failing.Store(true)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(3)), errOrderEventRecovery, "a failed recovery should be reported")
			failing.Store(false)
			ex.Websocket.DataHandler = fullDataHandler(t)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(4)), errOrderEventRecovery, "a refused event should be reported")
			ex.Websocket.DataHandler = stream.NewRelay(100)
			failing.Store(true)
			ctx := t.Context()
			// The recovery succeeded, so the failures before it no longer count towards giving up
			for _, id := range []uint64{5, 6} {
				err := ex.wsHandleData(ctx, nil, frame(id))
				assert.ErrorIsf(t, err, errOrderEventRecovery, "the failed recovery before event %d should be reported", id)
				assert.NotErrorIsf(t, err, errOrderEventsSkipped, "the failed recovery before event %d should not skip the missed events", id)
			}
			assert.Empty(t, relayedOrderIDs(t, ex), "events should be held back while recovery fails")
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(7)), errOrderEventsSkipped, "the third failed recovery in a row should skip the missed events")
			assert.Equal(t, []string{"3", "4", "5", "6", "7"}, relayedOrderIDs(t, ex), "the events kept should be relayed in event order when recovery gives up")
		})
		t.Run("stale event on a heartbeat", func(t *testing.T) {
			t.Parallel()
			var reply atomic.Int32
			var requests atomic.Int32
			ex := newTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				if reply.Load() == http.StatusBadRequest {
					w.WriteHeader(http.StatusBadRequest)
					_, err := w.Write([]byte(`{"status":"error","reason":"Invalid event ID range: until_id must be greater than since_id.","response_code":"400.085"}`))
					assert.NoError(t, err, "Write should not error")
					return
				}
				w.WriteHeader(http.StatusInternalServerError)
			})
			ex.Websocket.DataHandler = stream.NewRelay(100)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(3)), errOrderEventRecovery, "a failed recovery should be reported")
			// The API now refuses the range, as it does for an event which is not after the checkpoint
			reply.Store(http.StatusBadRequest)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, heartbeatReply), errStaleOrderEvent, "a heartbeat retry the API refuses the range of should drop the event")
			require.NoError(t, ex.wsHandleData(t.Context(), nil, heartbeatReply), "a heartbeat reply after the event was dropped must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "a dropped event should not be relayed")
			assert.Equal(t, int32(2), requests.Load(), "a dropped event should not be retried")
		})
		t.Run("heartbeat retry", func(t *testing.T) {
			t.Parallel()
			var failing atomic.Bool
			ex, sinceIDs := newOrderEventsTestExchange(t, func(string) bool { return failing.Load() })
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			failing.Store(true)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(3)), errOrderEventRecovery, "a failed recovery should be reported")
			failing.Store(false)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, heartbeatReply), "a heartbeat reply must retry the recovery")
			assert.Equal(t, []string{"2", "3"}, relayedOrderIDs(t, ex), "a heartbeat reply should recover the missed events and relay the event held back")
			require.NoError(t, ex.wsHandleData(t.Context(), nil, heartbeatReply), "a heartbeat reply with nothing held back must be processed")
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(4)), "an event chained to the relayed events must be processed")
			assert.Equal(t, []string{"4"}, relayedOrderIDs(t, ex), "an event chained to the relayed events should be relayed without recovery")
			assert.Equal(t, []string{"event-1", "event-1"}, sinceIDs(), "the heartbeat reply should retry the recovery once from the last relayed event")
		})
		t.Run("failed heartbeat retries", func(t *testing.T) {
			t.Parallel()
			ex, sinceIDs := newOrderEventsTestExchange(t, func(string) bool { return true })
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(3)), errOrderEventRecovery, "a failed recovery should be reported")
			err := ex.wsHandleData(t.Context(), nil, heartbeatReply)
			assert.ErrorIs(t, err, errOrderEventRecovery, "a failed heartbeat retry should be reported")
			assert.NotErrorIs(t, err, errOrderEventsSkipped, "the second failed recovery should not skip the missed events")
			// Another connection's heartbeat reply can arrive straight after
			assert.NoError(t, ex.wsHandleData(t.Context(), nil, heartbeatReply), "a heartbeat reply within the retry interval should not retry")
			assert.Empty(t, relayedOrderIDs(t, ex), "the event should be held back while recovery fails")
			assert.ErrorIs(t, heartbeatReplyAfterRetryInterval(t, ex), errOrderEventsSkipped, "a failed heartbeat retry should count towards giving up")
			assert.Equal(t, []string{"3"}, relayedOrderIDs(t, ex), "the event held back should be relayed when recovery gives up")
			require.NoError(t, heartbeatReplyAfterRetryInterval(t, ex), "a heartbeat reply with nothing held back must be processed")
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(4)), "an event chained to the relayed event must be processed")
			assert.Equal(t, []string{"4"}, relayedOrderIDs(t, ex), "an event chained to the relayed event should be relayed without recovery")
			assert.Equal(t, []string{"event-1", "event-1", "event-1"}, sinceIDs(), "recovery should be retried once a retry interval until it gives up")
		})
		t.Run("refused event on a heartbeat", func(t *testing.T) {
			t.Parallel()
			ex, sinceIDs := newOrderEventsTestExchange(t, nil)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			ex.Websocket.DataHandler = fullDataHandler(t)
			assert.Error(t, ex.wsHandleData(t.Context(), nil, frame(2)), "a refused event should error")
			ex.Websocket.DataHandler = stream.NewRelay(100)
			require.NoError(t, ex.wsHandleData(t.Context(), nil, heartbeatReply), "a heartbeat reply must relay a refused event")
			assert.Equal(t, []string{"2"}, relayedOrderIDs(t, ex), "a heartbeat reply should relay the refused event")
			assert.Empty(t, sinceIDs(), "a refused event should be relayed from its kept copy")
		})
		t.Run("heartbeat retries on several connections", func(t *testing.T) {
			t.Parallel()
			var failing atomic.Bool
			ex, _ := newOrderEventsTestExchange(t, func(string) bool { return failing.Load() })
			require.NoError(t, ex.wsHandleData(t.Context(), nil, frame(1)), "the first event must be processed")
			assert.Equal(t, []string{"1"}, relayedOrderIDs(t, ex), "the first event should be relayed")
			failing.Store(true)
			assert.ErrorIs(t, ex.wsHandleData(t.Context(), nil, frame(4)), errOrderEventRecovery, "a failed recovery should be reported")
			failing.Store(false)
			// Each connection's read loop handles its own heartbeat replies, and one of them the next event
			start := make(chan struct{})
			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() {
					<-start
					assert.NoError(t, ex.wsHandleData(t.Context(), nil, heartbeatReply), "a heartbeat reply should be processed")
				})
			}
			wg.Go(func() {
				<-start
				assert.NoError(t, ex.wsHandleData(t.Context(), nil, frame(5)), "the next event should be processed")
			})
			close(start)
			wg.Wait()
			assert.Equal(t, []string{"2", "3", "4", "5"}, relayedOrderIDs(t, ex), "each event should be relayed once and in order, however the read loops interleave")
		})
	})
	t.Run("server restart", func(t *testing.T) {
		t.Parallel()
		var recovered []url.Values
		var mu sync.Mutex
		ex := newTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.NoError(t, r.ParseForm(), "ParseForm should not error")
			mu.Lock()
			recovered = append(recovered, r.PostForm)
			mu.Unlock()
			_, err := w.Write([]byte(`[]`))
			assert.NoError(t, err, "Write should not error")
		})
		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-1", "", 1)), "an event after a restart must be processed")
		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-2", "event-1", 2)), "a chained event must be processed")
		mu.Lock()
		assert.Empty(t, recovered, "events should not be recovered without a gap or a known previous event")
		mu.Unlock()
		require.NoError(t, ex.wsHandleData(t.Context(), nil, orderEventFrame("event-3", "", 3)), "an event after a server restart must be processed")
		mu.Lock()
		assert.Equal(t, []url.Values{{"market": {"BTC/USD"}, "order_source": {"orderbook"}, "since_id": {"event-2"}, "until_id": {"event-3"}}}, recovered, "a server restart should recover events from the last processed event")
		mu.Unlock()
	})
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The deleted order's totals are read from the live API")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, api := newAuthenticatedTestInstance(t)
		frame := []byte(`{"event":"order_deleted","event_id":"live-deletion","pre_event_id":null,"order_source":"orderbook"}`)
		require.NoError(t, ex.handleWSAccountOrder(t.Context(), frame, orderEventDeleted, []byte(`{"id":1,"amount_str":"0.5","amount_at_create":"1"}`), spotPair, asset.Spot), "handleWSAccountOrder must not error")
		waitForOrderTotalFetches(t, ex)
		requireExpiredOrderDeletionRelayed(t, ex)
		requireExpiredOrderNotFound(t, api)
	})
}

func TestHandleKeyedOrderEvent(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The deleted order's totals are read from the live API")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, api := newAuthenticatedTestInstance(t)
		require.NoError(t, ex.handleKeyedOrderEvent(t.Context(), orderEventsKey, expiredOrderDeletion(t), false, ""), "handleKeyedOrderEvent must not error")
		waitForOrderTotalFetches(t, ex)
		requireExpiredOrderDeletionRelayed(t, ex)
		requireExpiredOrderNotFound(t, api)
		assert.Equal(t, orderEventCheckpoint{eventID: "live-deletion"}, ex.orderEventCheckpoints[orderEventsKey], "handleKeyedOrderEvent should store the relayed event as the checkpoint")
	})
}

func TestFlushKeptOrderEvents(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The deleted order's totals are read from the live API")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, api := newAuthenticatedTestInstance(t)
		ex.keepOrderEvent(orderEventsKey, expiredOrderDeletion(t))
		done, last, err := ex.flushKeptOrderEvents(t.Context(), orderEventsKey, "live-deletion")
		require.NoError(t, err, "flushKeptOrderEvents must not error")
		assert.True(t, done, "flushKeptOrderEvents should report relaying the current event")
		assert.Equal(t, &orderEventCheckpoint{eventID: "live-deletion"}, last, "flushKeptOrderEvents should return the relayed event's checkpoint")
		waitForOrderTotalFetches(t, ex)
		requireExpiredOrderDeletionRelayed(t, ex)
		requireExpiredOrderNotFound(t, api)
		assert.Empty(t, ex.orderEventsKept[orderEventsKey], "flushKeptOrderEvents should remove the relayed event")
	})
}

func TestRetryKeptOrderEvents(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The deleted order's totals are read from the live API")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, api := newAuthenticatedTestInstance(t)
		ex.keepOrderEvent(orderEventsKey, expiredOrderDeletion(t))
		require.NoError(t, ex.retryKeptOrderEvents(t.Context()), "retryKeptOrderEvents must not error")
		waitForOrderTotalFetches(t, ex)
		requireExpiredOrderDeletionRelayed(t, ex)
		requireExpiredOrderNotFound(t, api)
		assert.Empty(t, ex.orderEventsKept[orderEventsKey], "retryKeptOrderEvents should remove the relayed event")
	})
}

func TestRecoverOrderEvents(t *testing.T) {
	t.Parallel()
	ex, sinceIDs := newOrderEventsTestExchange(t, nil, 3)
	checkpoint, err := ex.recoverOrderEvents(t.Context(), orderEventsKey, wsSpotPair, asset.Spot, "orderbook", orderEventCheckpoint{eventID: "event-1"}, "event-5")
	assert.ErrorIs(t, err, errOrderIDMissing, "recoverOrderEvents should report an event without an order ID")
	assert.NotErrorIs(t, err, errOrderEventRecovery, "recoverOrderEvents should not stop at an event without an order ID")
	assert.Equal(t, orderEventCheckpoint{eventID: "event-4"}, checkpoint, "recoverOrderEvents should return the last event handled")
	assert.Equal(t, []string{"2", "4"}, relayedOrderIDs(t, ex), "recoverOrderEvents should relay the events after the checkpoint")

	checkpoint, err = ex.recoverOrderEvents(t.Context(), orderEventsKey, wsSpotPair, asset.Spot, "orderbook", orderEventCheckpoint{eventID: "event-4", pending: true}, "event-6")
	require.NoError(t, err, "recoverOrderEvents must not error")
	assert.Equal(t, orderEventCheckpoint{eventID: "event-5"}, checkpoint, "recoverOrderEvents should return the last event handled")
	assert.Equal(t, []string{"4", "5"}, relayedOrderIDs(t, ex), "recoverOrderEvents should relay a pending checkpoint's event")

	ex.Websocket.DataHandler = stream.NewRelay(1)
	checkpoint, err = ex.recoverOrderEvents(t.Context(), orderEventsKey, wsSpotPair, asset.Spot, "orderbook", orderEventCheckpoint{eventID: "event-5"}, "event-9")
	assert.ErrorIs(t, err, errOrderEventRecovery, "recoverOrderEvents should error when the data handler refuses an event")
	assert.Equal(t, orderEventCheckpoint{eventID: "event-7", pending: true}, checkpoint, "recoverOrderEvents should return the refused event as pending")
	assert.Equal(t, []string{"6"}, relayedOrderIDs(t, ex), "recoverOrderEvents should stop at the refused event")
	assert.Equal(t, []string{"event-1", "event-4", "event-5"}, sinceIDs(), "recoverOrderEvents should request events from the checkpoint")

	ex = newTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	checkpoint, err = ex.recoverOrderEvents(t.Context(), orderEventsKey, wsSpotPair, asset.Spot, "orderbook", orderEventCheckpoint{eventID: "event-1"}, "event-3")
	assert.ErrorIs(t, err, errOrderEventRecovery, "recoverOrderEvents should error when the events cannot be fetched")
	assert.Equal(t, orderEventCheckpoint{eventID: "event-1"}, checkpoint, "recoverOrderEvents should keep the checkpoint when the events cannot be fetched")

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The account's order events are read from the live API")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, api := newAuthenticatedTestInstance(t)
		// A recovered deletion's totals are fetched even after the test's context ends, so the cleanup waits for a day of
		// them to be read one at a time
		t.Cleanup(func() {
			fetched := make(chan struct{})
			go func() {
				ex.orderTotalFetches.Wait()
				close(fetched)
			}()
			select {
			case <-fetched:
			case <-time.After(2 * time.Minute):
				assert.Fail(t, "a day of closed orders' totals should be read within two minutes")
			}
		})
		// Without event IDs the API returns the events of the last 24 hours
		checkpoint, err := ex.recoverOrderEvents(t.Context(), orderEventsKey, spotPair, asset.Spot, "orderbook", orderEventCheckpoint{}, "")
		require.NoError(t, err, "recoverOrderEvents must not error")
		assert.False(t, checkpoint.pending, "recoverOrderEvents should relay every event")
		reads := api.requestsTo("/v2/account_order_data/")
		require.NotEmpty(t, reads, "the account's order events must be read")
		assert.Equal(t, url.Values{"market": {"BTC/USD"}, "order_source": {"orderbook"}}.Encode(), reads[0].body, "the first read should ask for the market's order book events without event IDs")
		var events []json.RawMessage
		assert.NoError(t, json.Unmarshal([]byte(reads[len(reads)-1].response), &events), "the API should answer the last read with JSON")
		assert.NotNil(t, events, "the API should answer the last read with a list of the market's order events")
		for len(ex.Websocket.DataHandler.C) > 0 {
			switch d := (<-ex.Websocket.DataHandler.C).Data.(type) {
			case *order.Detail:
				assert.Equal(t, spotPair, d.Pair, "recoverOrderEvents should relay the requested market's orders")
			case []order.Detail:
				for i := range d {
					assert.Equal(t, spotPair, d[i].Pair, "recoverOrderEvents should relay the requested market's orders")
				}
			default:
				assert.Failf(t, "recoverOrderEvents should relay only order details", "relayed %T", d)
			}
		}
	})
}

func TestSetOrderEventCheckpoint(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestInstance(t)
	ex.setOrderEventCheckpoint("BTC/USD|spot|orderbook", orderEventCheckpoint{eventID: "event-1", pending: true})
	ex.setOrderEventCheckpoint("BTC/USD|spot|stop_order", orderEventCheckpoint{eventID: "event-2"})
	ex.setOrderEventCheckpoint("BTC/USD|spot|orderbook", orderEventCheckpoint{eventID: "event-3"})
	assert.Equal(t, map[string]orderEventCheckpoint{
		"BTC/USD|spot|orderbook":  {eventID: "event-3"},
		"BTC/USD|spot|stop_order": {eventID: "event-2"},
	}, ex.orderEventCheckpoints, "setOrderEventCheckpoint should store the last checkpoint of each key")
}

// heartbeatReply is the server's reply to the heartbeats the ping handler sends
var heartbeatReply = []byte(`{"event":"bts:heartbeat","channel":"","data":{"status":"success"}}`)

// heartbeatReplyAfterRetryInterval handles a heartbeat reply as though keptOrderEventRetryInterval had passed since the
// last retry of the kept order events
func heartbeatReplyAfterRetryInterval(t *testing.T, ex *Exchange) error {
	t.Helper()
	ex.orderEventHandlingMu.Lock()
	ex.keptOrderEventsRetried = time.Time{}
	ex.orderEventHandlingMu.Unlock()
	return ex.wsHandleData(t.Context(), nil, heartbeatReply)
}

func TestKeepOrderEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kept map[string][]keptOrderEvent
		keep []keptOrderEvent
		exp  map[string][]keptOrderEvent
	}{
		{
			name: "live events kept once each in the order they arrive",
			keep: []keptOrderEvent{{eventID: "event-4"}, {eventID: "event-5"}, {eventID: "event-4"}},
			exp:  map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-4"}, {eventID: "event-5"}}},
		},
		{
			name: "copy already kept left in place",
			kept: map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-1", event: orderEventCreated}}},
			keep: []keptOrderEvent{{eventID: "event-1", event: orderEventChanged}},
			exp:  map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-1", event: orderEventCreated}}},
		},
		{
			name: "other markets' events left",
			kept: map[string][]keptOrderEvent{"ETH/USD|spot|orderbook": {{eventID: "event-1"}}},
			keep: []keptOrderEvent{{eventID: "event-1"}},
			exp:  map[string][]keptOrderEvent{"ETH/USD|spot|orderbook": {{eventID: "event-1"}}, orderEventsKey: {{eventID: "event-1"}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := &Exchange{orderEventsKept: tc.kept}
			for i := range tc.keep {
				ex.keepOrderEvent(orderEventsKey, &tc.keep[i])
			}
			assert.Equal(t, tc.exp, ex.orderEventsKept, "keepOrderEvent should keep live events once each, in the order they arrive")
		})
	}
	t.Run("oldest events dropped beyond the bound", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestInstance(t)
		keptIDs := func() []string {
			ex.orderEventMu.Lock()
			defer ex.orderEventMu.Unlock()
			ids := make([]string, len(ex.orderEventsKept[orderEventsKey]))
			for i := range ex.orderEventsKept[orderEventsKey] {
				ids[i] = ex.orderEventsKept[orderEventsKey][i].eventID
			}
			return ids
		}
		// The events are kept and removed through their functions, not set directly, so anything else those functions track is exercised too
		ex.keepOrderEvent(orderEventsKey, &keptOrderEvent{eventID: "event-4"})
		ex.keepOrderEvent(orderEventsKey, &keptOrderEvent{eventID: "event-5"})
		ex.keepOrderEvent(orderEventsKey, &keptOrderEvent{eventID: "event-4"})
		require.Equal(t, []string{"event-4", "event-5"}, keptIDs(), "keepOrderEvent must keep live events once each, in the order they arrive")
		ex.keepRecoveredOrderEvents(orderEventsKey, []keptOrderEvent{{eventID: "event-2"}, {eventID: "event-3"}, {eventID: "event-4"}})
		require.Equal(t, []string{"event-2", "event-3", "event-4", "event-5"}, keptIDs(), "keepRecoveredOrderEvents must keep recovered events ahead of the events kept, once each")
		ex.removeKeptOrderEvent(orderEventsKey, "event-3")
		ex.removeKeptOrderEvent(orderEventsKey, "event-9")
		require.Equal(t, []string{"event-2", "event-4", "event-5"}, keptIDs(), "removeKeptOrderEvent must remove only a kept event")
		for i := range maxKeptOrderEvents {
			ex.keepOrderEvent(orderEventsKey, &keptOrderEvent{eventID: "event-" + strconv.Itoa(10+i)})
		}
		ids := keptIDs()
		require.Len(t, ids, maxKeptOrderEvents, "the kept events must be bounded")
		assert.Equal(t, "event-10", ids[0], "the oldest kept events should be dropped beyond the bound")
		assert.Equal(t, "event-"+strconv.Itoa(9+maxKeptOrderEvents), ids[len(ids)-1], "the newest event should be kept")
	})
}

func TestKeepRecoveredOrderEvents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		kept      map[string][]keptOrderEvent
		recovered []keptOrderEvent
		exp       map[string][]keptOrderEvent
	}{
		{
			name:      "ahead of the live events kept, once each",
			kept:      map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-4"}, {eventID: "event-5"}}},
			recovered: []keptOrderEvent{{eventID: "event-2"}, {eventID: "event-3"}, {eventID: "event-4"}},
			exp:       map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-2"}, {eventID: "event-3"}, {eventID: "event-4"}, {eventID: "event-5"}}},
		},
		{
			name:      "nothing kept before",
			recovered: []keptOrderEvent{{eventID: "event-2"}, {eventID: "event-3"}},
			exp:       map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-2"}, {eventID: "event-3"}}},
		},
		{
			name: "nothing recovered",
			kept: map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-4"}}},
			exp:  map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-4"}}},
		},
		{
			name:      "recovered copy kept over the live copy",
			kept:      map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-4", event: orderEventChanged}}},
			recovered: []keptOrderEvent{{eventID: "event-4", event: orderEventDeleted}},
			exp:       map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-4", event: orderEventDeleted}}},
		},
		{
			name:      "event recovered twice kept once",
			recovered: []keptOrderEvent{{eventID: "event-2"}, {eventID: "event-2"}, {eventID: "event-3"}},
			exp:       map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-2"}, {eventID: "event-3"}}},
		},
		{
			name:      "other markets' events left",
			kept:      map[string][]keptOrderEvent{"ETH/USD|spot|orderbook": {{eventID: "event-4"}}},
			recovered: []keptOrderEvent{{eventID: "event-2"}},
			exp:       map[string][]keptOrderEvent{"ETH/USD|spot|orderbook": {{eventID: "event-4"}}, orderEventsKey: {{eventID: "event-2"}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := &Exchange{orderEventsKept: tc.kept}
			ex.keepRecoveredOrderEvents(orderEventsKey, tc.recovered)
			assert.Equal(t, tc.exp, ex.orderEventsKept, "keepRecoveredOrderEvents should keep recovered events ahead of the events kept, once each")
		})
	}
}

func TestSetKeptOrderEvents(t *testing.T) {
	t.Parallel()
	orderEvents := func(from, to int) []keptOrderEvent {
		events := make([]keptOrderEvent, 0, to-from+1)
		for i := from; i <= to; i++ {
			events = append(events, keptOrderEvent{eventID: "event-" + strconv.Itoa(i)})
		}
		return events
	}
	for _, tc := range []struct {
		name string
		kept map[string][]keptOrderEvent
		set  []keptOrderEvent
		exp  map[string][]keptOrderEvent
	}{
		{name: "nothing kept before", set: orderEvents(1, 2), exp: map[string][]keptOrderEvent{orderEventsKey: orderEvents(1, 2)}},
		{name: "events kept before replaced", kept: map[string][]keptOrderEvent{orderEventsKey: orderEvents(1, 1)}, set: orderEvents(2, 3), exp: map[string][]keptOrderEvent{orderEventsKey: orderEvents(2, 3)}},
		{
			name: "other markets' events left",
			kept: map[string][]keptOrderEvent{"ETH/USD|spot|orderbook": orderEvents(1, 1)},
			set:  orderEvents(2, 2),
			exp:  map[string][]keptOrderEvent{"ETH/USD|spot|orderbook": orderEvents(1, 1), orderEventsKey: orderEvents(2, 2)},
		},
		{name: "events at the bound", set: orderEvents(1, maxKeptOrderEvents), exp: map[string][]keptOrderEvent{orderEventsKey: orderEvents(1, maxKeptOrderEvents)}},
		{name: "oldest events dropped beyond the bound", set: orderEvents(1, maxKeptOrderEvents+2), exp: map[string][]keptOrderEvent{orderEventsKey: orderEvents(3, maxKeptOrderEvents+2)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := &Exchange{orderEventsKept: tc.kept}
			ex.orderEventMu.Lock()
			ex.setKeptOrderEvents(orderEventsKey, tc.set)
			ex.orderEventMu.Unlock()
			assert.Equal(t, tc.exp, ex.orderEventsKept, "setKeptOrderEvents should store the events, dropping the oldest beyond the bound")
		})
	}
}

func TestRemoveKeptOrderEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		kept   map[string][]keptOrderEvent
		remove []string
		exp    map[string][]keptOrderEvent
	}{
		{
			name:   "only a kept event removed",
			kept:   map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-2"}, {eventID: "event-3"}, {eventID: "event-4"}, {eventID: "event-5"}}},
			remove: []string{"event-3", "event-9"},
			exp:    map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-2"}, {eventID: "event-4"}, {eventID: "event-5"}}},
		},
		{name: "nothing kept", remove: []string{"event-1"}},
		{
			name:   "last kept event",
			kept:   map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-1"}}},
			remove: []string{"event-1"},
			exp:    map[string][]keptOrderEvent{orderEventsKey: {}},
		},
		{
			name:   "other markets' events left",
			kept:   map[string][]keptOrderEvent{orderEventsKey: {{eventID: "event-1"}}, "ETH/USD|spot|orderbook": {{eventID: "event-1"}}},
			remove: []string{"event-1"},
			exp:    map[string][]keptOrderEvent{orderEventsKey: {}, "ETH/USD|spot|orderbook": {{eventID: "event-1"}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := &Exchange{orderEventsKept: tc.kept}
			for _, eventID := range tc.remove {
				ex.removeKeptOrderEvent(orderEventsKey, eventID)
			}
			assert.Equal(t, tc.exp, ex.orderEventsKept, "removeKeptOrderEvent should remove only a kept event")
		})
	}
}

func TestFetchOrderTotals(t *testing.T) {
	t.Parallel()
	t.Run("one fetch at a time", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var inFlight, peak int
		ex := newTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			inFlight++
			peak = max(peak, inFlight)
			mu.Unlock()
			defer func() {
				mu.Lock()
				inFlight--
				mu.Unlock()
			}()
			// The request layer only holds back another request for 50ms, so a fetch which is not waited for overlaps this
			time.Sleep(200 * time.Millisecond)
			_, err := w.Write([]byte(`{"id":1,"datetime":"2024-04-03 08:00:00","type":"0","status":"Finished","market":"BTC/USD","transactions":[{"tid":1,"price":"100","btc":"1","usd":"-100","fee":"0.1","datetime":"2024-04-03 08:00:01","type":2}],"amount_remaining":"0"}`))
			assert.NoError(t, err, "Write should not error")
		})
		ex.Websocket.DataHandler = stream.NewRelay(10)
		for id := uint64(1); id <= 2; id++ {
			require.NoErrorf(t, ex.processOrderEvent(t.Context(), orderEventDeleted, &OrderEventData{ID: id, AmountAtCreate: preciseNumber(t, "1")}, wsSpotPair, asset.Spot), "processOrderEvent must not error for order %d", id)
		}
		require.Len(t, dataHandlerPayloads(t, ex), 4, "the data handler must receive each event and its totals")
		// The fetches share the request rate limiter with order placements and cancellations, so a burst of them must not
		// queue ahead of those
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, 1, peak, "the totals of deleted orders should be fetched one at a time")
	})
	t.Run("replaced order", func(t *testing.T) {
		t.Parallel()
		const replacement = `{"id":1002,"orig_order_id":1001,"amount_str":"0.5","amount_at_create":"0.5","price_str":"100","order_type":0,"microtimestamp":"1712131206000000"}`
		const status = `{"id":1001,"datetime":"2024-04-03 08:00:00","type":"0","status":%q,"market":"BTC/USD","transactions":[%s],"amount_remaining":%q}`
		const transaction = `{"tid":1,"price":"100","btc":"0.3","usd":"-30","fee":"0.1","datetime":"2024-04-03 08:00:01","type":2}`
		replacedAt, created := time.UnixMicro(1712131206000000), time.Date(2024, 4, 3, 8, 0, 0, 0, time.UTC)
		for _, tc := range []struct {
			name      string
			reply     string
			totals    bool
			amount    float64
			perpetual bool
		}{
			{name: "partly executed", reply: fmt.Sprintf(status, "Canceled", transaction, "0.7"), totals: true, amount: 1},
			{name: "perpetual partly executed", reply: strings.Replace(fmt.Sprintf(status, "Canceled", transaction, "0.7"), `"market":"BTC/USD"`, `"market":"BTC/USD-PERP"`, 1), totals: true, amount: 1, perpetual: true},
			// Without a remaining amount, executed plus remaining is not the order's amount, which a stored order keeps
			{name: "partly executed, none remaining", reply: fmt.Sprintf(status, "Canceled", transaction, "0"), totals: true},
			{name: "nothing executed", reply: fmt.Sprintf(status, "Canceled", "", "1")},
			{name: "still open", reply: fmt.Sprintf(status, "Open", transaction, "0.7")},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int64
				ex := newTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					assert.Equal(t, "/api/v2/order_status/", r.URL.Path, "path should be the order status")
					assert.NoError(t, r.ParseForm(), "ParseForm should not error")
					assert.Equal(t, url.Values{"id": {"1001"}}, r.PostForm, "the replaced order's status should be requested")
					_, err := w.Write([]byte(tc.reply))
					assert.NoError(t, err, "Write should not error")
				})
				ex.Websocket.DataHandler = stream.NewRelay(10)
				pair, a := wsSpotPair, asset.Spot
				if tc.perpetual {
					pair, a = wsPerpetualPair, asset.PerpetualContract
				}
				var o OrderEventData
				require.NoError(t, json.Unmarshal([]byte(replacement), &o), "Unmarshal must not error")
				require.NoError(t, ex.processOrderEvent(t.Context(), orderEventReplaced, &o, pair, a), "processOrderEvent must not error")
				payloads := dataHandlerPayloads(t, ex)
				assert.Equal(t, int64(1), requests.Load(), "the replaced order's totals should be fetched")
				if !tc.totals {
					assert.Len(t, payloads, 1, "the data handler should only receive the event")
					return
				}
				require.Len(t, payloads, 2, "the data handler must receive the event and the replaced order's totals")
				assert.Equal(t, &order.Detail{
					Exchange:             ex.Name,
					OrderID:              "1001",
					Side:                 order.Buy,
					Status:               order.PartiallyCancelled,
					AssetType:            a,
					Pair:                 pair,
					Date:                 created,
					LastUpdated:          replacedAt,
					Amount:               tc.amount,
					ExecutedAmount:       0.3,
					Fee:                  0.1,
					FeeAsset:             currency.USD,
					Cost:                 30,
					CostAsset:            currency.USD,
					AverageExecutedPrice: 100,
				}, payloads[1], "the replaced order's totals should be relayed with its status and side after the replacement")
			})
		}
	})
	t.Run("deleted order without a side", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write([]byte(`{"id":1001,"datetime":"2024-04-03 08:00:00","type":"0","status":"Canceled","market":"BTC/USD-PERP","transactions":[{"tid":1,"price":"100","btc":"0.3","usd":"-30","fee":"0.1","datetime":"2024-04-03 08:00:01","type":2}],"amount_remaining":"0.7"}`))
			assert.NoError(t, err, "Write should not error")
		})
		ex.Websocket.DataHandler = stream.NewRelay(10)
		var o OrderEventData
		require.NoError(t, json.Unmarshal([]byte(`{"id":1001,"amount_str":"0.7","amount_at_create":"1","price_str":"100","order_subtype":0,"microtimestamp":"1712131206000000"}`), &o), "Unmarshal must not error")
		require.NoError(t, ex.processOrderEvent(t.Context(), orderEventDeleted, &o, wsPerpetualPair, asset.PerpetualContract), "processOrderEvent must not error")
		payloads := dataHandlerPayloads(t, ex)
		require.Len(t, payloads, 2, "the data handler must receive the event and the order's totals")
		// Only a replaced order takes its side from the read, so a deleted order keeps its event's side, unknown here; the
		// read's side would add this perpetual to its position, where the tracker fails to calculate its PNL
		assert.Equal(t, &order.Detail{
			Exchange:             ex.Name,
			OrderID:              "1001",
			Type:                 order.Limit,
			TimeInForce:          order.GoodTillCancel,
			Status:               order.PartiallyCancelled,
			AssetType:            asset.PerpetualContract,
			Pair:                 wsPerpetualPair,
			Date:                 time.Date(2024, 4, 3, 8, 0, 0, 0, time.UTC),
			LastUpdated:          time.UnixMicro(1712131206000000),
			Price:                100,
			Amount:               1,
			RemainingAmount:      0.7,
			ExecutedAmount:       0.3,
			Fee:                  0.1,
			FeeAsset:             currency.USD,
			Cost:                 30,
			CostAsset:            currency.USD,
			AverageExecutedPrice: 100,
		}, payloads[1], "the deleted order's totals should be relayed with its event's detail, leaving its side unknown")
	})
	const deleted = `{"id":1001,"amount_str":%q,"amount_at_create":"1","price_str":"100","order_type":0,"order_subtype":0,"microtimestamp":"1712131206000000"}`
	const status = `{"id":1001,"datetime":"2024-04-03 08:00:00","type":"0","status":%q,"market":"BTC/USD","transactions":[%s],"amount_remaining":%q}`
	transaction := func(id int, amount, fee string) string {
		return fmt.Sprintf(`{"tid":%d,"price":"100","btc":%q,"usd":"-1","fee":%q,"datetime":"2024-04-03 08:00:0%d","type":2}`, id, amount, fee, id)
	}
	deletedAt, created := time.UnixMicro(1712131206000000), time.Date(2024, 4, 3, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		event     string
		data      string
		reply     string
		replyCode int
		requests  int64
		totals    *order.Detail
		// amount is the event's amount at creation when it is not 1
		amount float64
		// relayBuffer is the data handler's buffer when it is not 10
		relayBuffer uint
	}{
		{
			name: "filled", event: orderEventDeleted, data: fmt.Sprintf(deleted, "0"),
			reply:    fmt.Sprintf(status, "Finished", transaction(1, "0.4", "0.5")+","+transaction(2, "0.6", "0.7"), "0"),
			requests: 1,
			totals:   &order.Detail{Status: order.Filled, ExecutedAmount: 1, RemainingAmount: 0, Fee: 1.2, Cost: 100, AverageExecutedPrice: 100},
		},
		{
			name: "partly cancelled", event: orderEventDeleted, data: fmt.Sprintf(deleted, "0.7"),
			reply:    fmt.Sprintf(status, "Canceled", transaction(1, "0.3", "0.1"), "0.7"),
			requests: 1,
			totals:   &order.Detail{Status: order.PartiallyCancelled, ExecutedAmount: 0.3, RemainingAmount: 0.7, Fee: 0.1, Cost: 30, AverageExecutedPrice: 100},
		},
		{
			name: "expired", event: orderEventDeleted, data: fmt.Sprintf(deleted, "0.5"),
			reply:    fmt.Sprintf(status, "Expired", transaction(1, "0.5", "0.2"), "0.5"),
			requests: 1,
			totals:   &order.Detail{Status: order.Expired, ExecutedAmount: 0.5, RemainingAmount: 0.5, Fee: 0.2, Cost: 50, AverageExecutedPrice: 100},
		},
		{name: "still open", event: orderEventDeleted, data: fmt.Sprintf(deleted, "0"), reply: fmt.Sprintf(status, "Open", transaction(1, "0.4", "0.5"), "0.6"), requests: 1},
		{name: "still open with the event's executions", event: orderEventDeleted, data: fmt.Sprintf(deleted, "0.6"), reply: fmt.Sprintf(status, "Open", transaction(1, "0.4", "0.5"), "0.6"), requests: 1},
		{name: "less executed", event: orderEventDeleted, data: fmt.Sprintf(deleted, "0"), reply: fmt.Sprintf(status, "Finished", transaction(1, "0.4", "0.5"), "0"), requests: 1},
		// The event's executed amount is exact, though a float of either amount loses its last digit
		{
			name: "less executed than a large order's event", event: orderEventDeleted,
			data:  `{"id":1001,"amount_str":"67109999.00000001","amount_at_create":"67110000.00000002","price_str":"100","order_type":0,"order_subtype":0,"microtimestamp":"1712131206000000"}`,
			reply: fmt.Sprintf(status, "Canceled", transaction(1, "1", "0.5"), "67109999.00000001"), requests: 1,
		},
		// A float of the read's executed amount loses this order's last digit, so the event's exact amount is compared
		// with it as a float
		{
			name: "as executed as a large order's event", event: orderEventDeleted, amount: 67110000.00000002,
			data:     `{"id":1001,"amount_str":"0","amount_at_create":"67110000.00000002","price_str":"100","order_type":0,"order_subtype":0,"microtimestamp":"1712131206000000"}`,
			reply:    fmt.Sprintf(status, "Finished", `{"tid":1,"price":"1","btc":"67110000.00000002","usd":"-67110000.00000002","fee":"0.5","datetime":"2024-04-03 08:00:01","type":2}`, "0"),
			requests: 1,
			totals:   &order.Detail{Status: order.Filled, ExecutedAmount: 67110000.00000002, Fee: 0.5, Cost: 67110000.00000002, AverageExecutedPrice: 1},
		},
		// A cancelled order is not active either way, so it keeps the float of what it executed, though that is the float of
		// its amount
		{
			name: "partly cancelled large order", event: orderEventDeleted, amount: 67110000.00000002,
			data:     `{"id":1001,"amount_str":"0.00000001","amount_at_create":"67110000.00000002","price_str":"100","order_type":0,"order_subtype":0,"microtimestamp":"1712131206000000"}`,
			reply:    fmt.Sprintf(status, "Canceled", `{"tid":1,"price":"1","btc":"67110000.00000001","usd":"-67110000.00000001","fee":"0.5","datetime":"2024-04-03 08:00:01","type":2}`, "0.00000001"),
			requests: 1,
			totals:   &order.Detail{Status: order.PartiallyCancelled, ExecutedAmount: 67110000.00000001, RemainingAmount: 0.00000001, Fee: 0.5, Cost: 67110000.00000001, AverageExecutedPrice: 1},
		},
		{name: "executed amount overflowing a float", event: orderEventDeleted, data: fmt.Sprintf(deleted, "0"), reply: fmt.Sprintf(status, "Finished", transaction(1, "1e308", "0.5")+","+transaction(2, "1e308", "0.5"), "0"), requests: 1},
		{name: "totals refused", event: orderEventDeleted, data: fmt.Sprintf(deleted, "0"), reply: fmt.Sprintf(status, "Finished", transaction(1, "1", "0.5"), "0"), requests: 1, relayBuffer: 1},
		{name: "status refused", event: orderEventDeleted, data: fmt.Sprintf(deleted, "0"), replyCode: http.StatusInternalServerError, requests: 1},
		{name: "nothing executed", event: orderEventDeleted, data: fmt.Sprintf(deleted, "1")},
		{name: "client order ID only", event: orderEventDeleted, data: `{"client_order_id":"my-order","amount_str":"0","amount_at_create":"1","price_str":"100","order_type":0,"microtimestamp":"1712131206000000"}`},
		{name: "replaced, read refused", event: orderEventReplaced, data: `{"id":1002,"orig_order_id":1001,"amount_str":"0.5","amount_at_create":"0.5","price_str":"100","order_type":0,"microtimestamp":"1712131206000000"}`, replyCode: http.StatusInternalServerError, requests: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int64
			ex := newTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				assert.Equal(t, "/api/v2/order_status/", r.URL.Path, "path should be the order status")
				assert.NoError(t, r.ParseForm(), "ParseForm should not error")
				assert.Equal(t, url.Values{"id": {"1001"}}, r.PostForm, "the closed order's status should be requested")
				if tc.replyCode != 0 {
					w.WriteHeader(tc.replyCode)
					return
				}
				_, err := w.Write([]byte(tc.reply))
				assert.NoError(t, err, "Write should not error")
			})
			ex.Websocket.DataHandler = stream.NewRelay(cmp.Or(tc.relayBuffer, 10))
			var o OrderEventData
			require.NoError(t, json.Unmarshal([]byte(tc.data), &o), "Unmarshal must not error")
			require.NoError(t, ex.processOrderEvent(t.Context(), tc.event, &o, wsSpotPair, asset.Spot), "processOrderEvent must not error")
			payloads := dataHandlerPayloads(t, ex)
			assert.Equal(t, tc.requests, requests.Load(), "the totals should be fetched only for a replaced order or a deleted order which executed")
			if tc.totals == nil {
				assert.Len(t, payloads, 1, "the data handler should only receive the event")
				return
			}
			require.Len(t, payloads, 2, "the data handler must receive the event and the order's totals")
			event, ok := payloads[0].(*order.Detail)
			require.True(t, ok, "the event must be relayed as an order detail")
			exp := &order.Detail{
				Exchange:        ex.Name,
				OrderID:         "1001",
				Type:            order.Limit,
				TimeInForce:     order.GoodTillCancel,
				Side:            order.Buy,
				Status:          event.Status,
				AssetType:       asset.Spot,
				Pair:            wsSpotPair,
				Date:            deletedAt,
				LastUpdated:     deletedAt,
				Price:           100,
				Amount:          cmp.Or(tc.amount, 1),
				RemainingAmount: tc.totals.RemainingAmount,
				ExecutedAmount:  tc.totals.ExecutedAmount,
			}
			assert.Equal(t, exp, event, "the event should be relayed as it arrived")
			exp.Status = tc.totals.Status
			exp.ExecutedAmount = tc.totals.ExecutedAmount
			exp.Date = created
			exp.Fee = tc.totals.Fee
			exp.FeeAsset = currency.USD
			exp.Cost = tc.totals.Cost
			exp.CostAsset = currency.USD
			exp.AverageExecutedPrice = tc.totals.AverageExecutedPrice
			assert.Equal(t, exp, payloads[1], "the totals should be relayed with the event's detail, last update and no trades")
		})
	}
	// The event's executed amount is exact, and a float of the read's loses the last digit of 67110000.00000002, so
	// the read is as executed as an event of 67110000.00000001 or 67110000.00000002, and less than one of 67110000.00000003
	t.Run("exact executed amount", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		for executed, relayed := range map[string]int{"67110000.00000001": 1, "67110000.00000002": 1, "67110000.00000003": 0} {
			ex := newTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				_, err := w.Write(fmt.Appendf(nil, status, "Finished", `{"tid":1,"price":"1","btc":"67110000.00000002","usd":"-67110000.00000002","fee":"0.5","datetime":"2024-04-03 08:00:01","type":2}`, "0"))
				assert.NoError(t, err, "Write should not error")
			})
			ex.Websocket.DataHandler = stream.NewRelay(1)
			t.Run("event executed "+executed, func(t *testing.T) {
				t.Parallel()
				ex.fetchOrderTotals(ctx, &order.Detail{Exchange: ex.Name, OrderID: "1001", AssetType: asset.Spot, Pair: wsSpotPair}, preciseNumber(t, executed).Decimal())
				assert.Lenf(t, dataHandlerPayloads(t, ex), relayed, "fetchOrderTotals should relay the read's totals for an event which executed %s only if that is no more than the read as a float", executed)
			})
		}
	})

	t.Run("socket retired with a read in flight and another queued", func(t *testing.T) {
		t.Parallel()
		const reply = `{"id":%s,"datetime":"2024-04-03 08:00:00","type":"0","status":"Finished","market":"BTC/USD","transactions":[%s],"amount_remaining":"0"}`
		type read struct{ orderID, auth, trace string }
		var (
			readsMu sync.Mutex
			reads   []read
		)
		replies := make(map[string][]byte, 2)
		for orderID, fee := range map[string]string{"1001": "0.1", "1002": "0.2"} {
			replies[orderID] = fmt.Appendf(nil, reply, orderID, transaction(1, "1", fee))
		}
		started, release := make(chan struct{}, 1), make(chan struct{})
		ex := newTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.NoError(t, r.ParseForm(), "ParseForm should not error")
			orderID := r.PostForm.Get("id")
			readsMu.Lock()
			reads = append(reads, read{orderID: orderID, auth: r.Header.Get("X-Auth"), trace: r.Header.Get("X-Trace")})
			readsMu.Unlock()
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
			_, err := w.Write(replies[orderID])
			assert.NoError(t, err, "Write should not error")
		})
		releaseReads := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseReads)
		ex.Websocket.DataHandler = stream.NewRelay(2)
		socketCtx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "socket", Secret: "secret"})
		socketCtx, retire := context.WithCancel(request.WithHeaders(socketCtx, http.Header{"X-Trace": {"socket"}}))
		for _, orderID := range []string{"1001", "1002"} {
			ex.fetchOrderTotals(socketCtx, &order.Detail{Exchange: ex.Name, OrderID: orderID, AssetType: asset.Spot, Pair: wsSpotPair}, decimal.NewFromInt(1))
		}
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "a totals read must start")
		}
		retire()
		releaseReads()
		payloads := dataHandlerPayloads(t, ex)
		require.Len(t, payloads, 2, "both orders' totals must be relayed after the socket's context ends")
		relayedFees := make(map[string]float64, len(payloads))
		for _, p := range payloads {
			d, ok := p.(*order.Detail)
			require.True(t, ok, "the totals must be relayed as an order detail")
			relayedFees[d.OrderID] = d.Fee
		}
		assert.Equal(t, map[string]float64{"1001": 0.1, "1002": 0.2}, relayedFees, "each order's totals should come from its own read")
		readsMu.Lock()
		defer readsMu.Unlock()
		assert.ElementsMatch(t, []read{{"1001", "BITSTAMP socket", "socket"}, {"1002", "BITSTAMP socket", "socket"}}, reads, "each read should send the socket context's API key and trace header")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The order is read from the live API")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, api := newAuthenticatedTestInstance(t)
		deletion := expiredOrderDeletion(t)
		ex.fetchOrderTotals(t.Context(), &order.Detail{Exchange: ex.Name, OrderID: "1", Pair: deletion.pair, AssetType: deletion.asset, Status: order.PartiallyCancelled}, decimal.NewFromInt(1))
		waitForOrderTotalFetches(t, ex)
		assert.Empty(t, relayedOrderIDs(t, ex), "fetchOrderTotals should not relay the totals of an order the API does not return")
		requireExpiredOrderNotFound(t, api)
	})
}

func TestIsOrderEventRetryable(t *testing.T) {
	t.Parallel()
	assert.False(t, isOrderEventRetryable(nil), "a relayed event should not be retried")
	missingOrderID := fmt.Errorf("%w: order_changed", errOrderIDMissing)
	assert.False(t, isOrderEventRetryable(missingOrderID), "an event without an order ID should not be retried")
	assert.True(t, isOrderEventRetryable(fullDataHandler(t).Send(t.Context(), nil)), "an event the data handler refused should be retried")
}

func TestOrderTypeFromSubtypeID(t *testing.T) {
	// Serial and in order, so that the unknown subtype is mapped after the known ones
	for _, tc := range []struct {
		subtype uint8
		typ     order.Type
		tif     order.TimeInForce
	}{
		{0, order.Limit, order.GoodTillCancel},
		{1, order.Market, order.UnknownTIF},
		{2, order.Market, order.UnknownTIF},
		{3, order.Limit, order.GoodTillDay},
		{4, order.Limit, order.ImmediateOrCancel},
		{5, order.Limit, order.PostOnly},
		{6, order.Limit, order.FillOrKill},
		{7, order.Market, order.UnknownTIF},
		{8, order.Limit, order.GoodTillTime},
		{20, order.StopMarket, order.UnknownTIF},
		{21, order.TakeProfitMarket, order.UnknownTIF},
		{22, order.StopLimit, order.UnknownTIF},
		{23, order.TakeProfit | order.Limit, order.UnknownTIF},
		{24, order.TrailingStop, order.UnknownTIF},
		{25, order.TrailingStop, order.UnknownTIF},
		{26, order.TrailingStopLimit, order.UnknownTIF},
		{27, order.TrailingStopLimit, order.UnknownTIF},
		{99, order.UnknownType, order.UnknownTIF},
	} {
		t.Run("subtype "+strconv.FormatUint(uint64(tc.subtype), 10), func(t *testing.T) {
			typ, tif := orderTypeFromSubtypeID(tc.subtype)
			assert.Equalf(t, tc.typ, typ, "orderTypeFromSubtypeID should return the order type for %d", tc.subtype)
			assert.Equalf(t, tc.tif, tif, "orderTypeFromSubtypeID should return the time in force for %d", tc.subtype)
		})
	}
}

func TestHandleWebsocketMyTrade(t *testing.T) {
	t.Parallel()
	data := []byte(`{"id":296050733,"id_str":"296050733","trade_uti":"BSTP-20240403-296050733","order_id":1500000001,"client_order_id":"my-order-001","amount":0.1,"price":61200.00,"fee":"0.01","side":"buy","microtimestamp":"1712131200500000","trade_account_id":0,"position_id":null,"is_liquidation":null,"trade_type":"ORDERBOOK"}`)

	ex := newWebsocketTestInstance(t)
	require.NoError(t, ex.handleWSMyTrade(data, wsPerpetualPair, asset.PerpetualContract), "handleWSMyTrade must not error with the fills feed disabled")
	assert.Error(t, ex.handleWSMyTrade([]byte(`{"price":[]}`), wsPerpetualPair, asset.PerpetualContract), "handleWSMyTrade should error on malformed data with the fills feed disabled")
	assert.Empty(t, dataHandlerPayloads(t, ex), "executions should not be sent with the fills feed disabled")

	ex = newFeedTestInstance(t)
	assert.Error(t, ex.handleWSMyTrade([]byte(`{"price":[]}`), wsPerpetualPair, asset.PerpetualContract), "handleWSMyTrade should error on malformed data")
	err := ex.handleWSMyTrade([]byte(`{"id":1,"side":"wibble"}`), wsPerpetualPair, asset.PerpetualContract)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "handleWSMyTrade should error on an invalid side")
	require.NoError(t, ex.handleWSMyTrade(data, wsPerpetualPair, asset.PerpetualContract), "handleWSMyTrade must not error")
	require.NoError(t, ex.handleWSMyTrade([]byte(`{"client_order_id":"my-order-002","amount":0.2,"price":61000,"side":"sell","microtimestamp":"1712131201000000"}`), wsSpotPair, asset.Spot), "handleWSMyTrade must not error without IDs")
	// Executions are only relayed as fills, as one which reaches the order store before its order would be stored
	// without the order's date, status, type and amount
	assert.Equal(t, []any{
		[]fill.Data{{
			Timestamp:     time.UnixMicro(1712131200500000),
			Exchange:      ex.Name,
			AssetType:     asset.PerpetualContract,
			CurrencyPair:  wsPerpetualPair,
			Side:          order.Buy,
			OrderID:       "1500000001",
			ClientOrderID: "my-order-001",
			TradeID:       "296050733",
			Price:         61200,
			Amount:        0.1,
		}},
		[]fill.Data{{
			Timestamp:     time.UnixMicro(1712131201000000),
			Exchange:      ex.Name,
			AssetType:     asset.Spot,
			CurrencyPair:  wsSpotPair,
			Side:          order.Sell,
			ClientOrderID: "my-order-002",
			Price:         61000,
			Amount:        0.2,
		}},
	}, dataHandlerPayloads(t, ex), "executions should only be sent to the data handler as fills")
}

func TestHandleWebsocketSelfTrade(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestInstance(t)
	assert.Error(t, ex.handleWSSelfTrade(t.Context(), []byte(`{"amount_str":[]}`), wsSpotPair, asset.Spot), "handleWSSelfTrade should error on malformed data")
	data := []byte(`{"buy_order_id":1500000010,"sell_order_id":1500000011,"amount":0.05,"amount_str":"0.05000000","price":61200.00,"price_str":"61200.00","type":0,"timestamp":"1712131205","microtimestamp":"1712131205000000","sellers_trade_account_id":7,"buyers_trade_account_id":0}`)
	require.NoError(t, ex.handleWSSelfTrade(t.Context(), data, wsSpotPair, asset.Spot), "handleWSSelfTrade must not error")
	assert.Equal(t, []any{&WebsocketSelfTrade{
		Pair:                  wsSpotPair,
		AssetType:             asset.Spot,
		BuyOrderID:            1500000010,
		SellOrderID:           1500000011,
		Amount:                0.05,
		Price:                 61200,
		Side:                  OrderSide(order.Buy),
		Timestamp:             types.Time(time.Unix(1712131205, 0)),
		Microtimestamp:        types.Time(time.UnixMicro(1712131205000000)),
		SellersTradeAccountID: 7,
	}}, dataHandlerPayloads(t, ex), "self trades should be sent to the data handler")
}

func TestHandleWebsocketSettlement(t *testing.T) { //nolint:tparallel // The settlements go through the same exchange in turn
	t.Parallel()
	ex := newWebsocketTestInstance(t)
	assert.Error(t, ex.handleWSSettlement(t.Context(), "settlement", []byte(`{"as":[]}`)), "handleWSSettlement should error on malformed data")
	ctx := t.Context()
	var expected, relayed []any
	// Serial and in order, as the settlements go through the same exchange; each checks the settlement it relays
	for _, tc := range []struct {
		event, data string
		exp         *WebsocketSettlement
	}{
		{
			event: "settlement",
			data:  `{"id":"1234567890","tnx_id":"123123","ts":"1712131200","price":"61200","ccy":"USD","as":"-1.5","ap":"-1","atf":"-0.25","alf":"0","afu":"-0.25","asl":"0","sp":"61000","typ":"C"}`,
			exp: &WebsocketSettlement{
				Event:                 "settlement",
				PositionID:            "1234567890",
				TransactionID:         "123123",
				Timestamp:             types.Time(time.Unix(1712131200, 0)),
				Price:                 61200,
				Currency:              currency.USD,
				AmountSettled:         -1.5,
				AmountFromPrice:       -1,
				AmountFromTradingFees: -0.25,
				AmountFromFunding:     -0.25,
				StrikePrice:           61000,
				SettlementType:        "C",
			},
		},
		{
			event: "insurance_fund_premium",
			data:  `{"tnx_id":"123124","ts":"1712131200","ccy":"USD","amount":"-0.5"}`,
			exp: &WebsocketSettlement{
				Event:         "insurance_fund_premium",
				TransactionID: "123124",
				Timestamp:     types.Time(time.Unix(1712131200, 0)),
				Currency:      currency.USD,
				Amount:        -0.5,
			},
		},
	} {
		t.Run(tc.event, func(t *testing.T) {
			require.NoErrorf(t, ex.handleWSSettlement(ctx, tc.event, []byte(tc.data)), "handleWSSettlement must not error for %s", tc.event)
			payloads := relayedPayloads(t, ex)
			assert.Equal(t, []any{tc.exp}, payloads, "settlements should be sent to the data handler")
			expected, relayed = append(expected, tc.exp), append(relayed, payloads...)
		})
	}
	// Settlements are relayed by pointer, so each must keep its values once a later one is relayed
	assert.Equal(t, expected, relayed, "relayed settlements should keep their values")
}
