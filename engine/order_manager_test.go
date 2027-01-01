package engine

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/communications/base"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

// omfExchange aka order manager fake exchange overrides exchange functions
// we're not testing an actual exchange's implemented functions
type omfExchange struct {
	exchange.IBotExchange
}

type gracefulShutdownCtxObservation struct {
	err         error
	hasDeadline bool
}

type gracefulShutdownCtxExchange struct {
	omfExchange
	seenCtx chan gracefulShutdownCtxObservation
}

func (f gracefulShutdownCtxExchange) CancelOrder(ctx context.Context, _ *order.Cancel) error {
	_, hasDeadline := ctx.Deadline()
	f.seenCtx <- gracefulShutdownCtxObservation{err: ctx.Err(), hasDeadline: hasDeadline}
	return ctx.Err()
}

var btcusdPair = currency.NewBTCUSD()

// CancelOrder overrides testExchange's cancel order function
// to do the bare minimum required with no API calls or credentials required
func (f omfExchange) CancelOrder(_ context.Context, _ *order.Cancel) error {
	return nil
}

func (f omfExchange) GetCachedTicker(p currency.Pair, a asset.Item) (*ticker.Price, error) {
	return &ticker.Price{
		Last:                  1337,
		High:                  1337,
		Low:                   1337,
		Bid:                   1337,
		Ask:                   1337,
		BaseVolume:            1337,
		QuoteVolume:           1337,
		Open:                  1337,
		Close:                 1337,
		Pair:                  p,
		ExchangeName:          f.GetName(),
		AssetType:             a,
		LastUpdated:           time.Now(),
		FlashReturnRate:       1337,
		BidPeriod:             1337,
		BidSize:               1337,
		AskPeriod:             1337,
		AskSize:               1337,
		FlashReturnRateAmount: 1337,
	}, nil
}

// GetOrderInfo overrides testExchange's get order function
// to do the bare minimum required with no API calls or credentials required
func (f omfExchange) GetOrderInfo(_ context.Context, orderID string, pair currency.Pair, assetType asset.Item) (*order.Detail, error) {
	switch orderID {
	case "":
		return nil, errors.New("")
	case "Order1-unknown-to-active":
		return &order.Detail{
			Exchange:    testExchange,
			Pair:        currency.Pair{Base: currency.BTC, Quote: currency.USD},
			AssetType:   asset.Spot,
			Amount:      1.0,
			Side:        order.Buy,
			Status:      order.Active,
			LastUpdated: time.Now().Add(-time.Hour),
			OrderID:     "Order1-unknown-to-active",
		}, nil
	case "Order2-active-to-inactive":
		return &order.Detail{
			Exchange:    testExchange,
			Pair:        currency.Pair{Base: currency.BTC, Quote: currency.USD},
			AssetType:   asset.Spot,
			Amount:      1.0,
			Side:        order.Sell,
			Status:      order.Cancelled,
			LastUpdated: time.Now().Add(-time.Hour),
			OrderID:     "Order2-active-to-inactive",
		}, nil
	}

	return &order.Detail{
		Exchange:  testExchange,
		OrderID:   orderID,
		Pair:      pair,
		AssetType: assetType,
		Status:    order.Cancelled,
	}, nil
}

// GetActiveOrders overrides the function used by processOrders to return 1 active order
func (f omfExchange) GetActiveOrders(_ context.Context, _ *order.MultiOrderRequest) (order.FilteredOrders, error) {
	return []order.Detail{{
		Exchange:    testExchange,
		Pair:        currency.Pair{Base: currency.BTC, Quote: currency.USD},
		AssetType:   asset.Spot,
		Amount:      2.0,
		Side:        order.Sell,
		Status:      order.Active,
		LastUpdated: time.Now().Add(-time.Hour),
		OrderID:     "Order3-unknown-to-active",
	}}, nil
}

func (f omfExchange) ModifyOrder(_ context.Context, action *order.Modify) (*order.ModifyResponse, error) {
	modResp, err := action.DeriveModifyResponse()
	if err != nil {
		return nil, err
	}
	modResp.OrderID = "modified_order_id"
	return modResp, nil
}

func (f omfExchange) GetFuturesPositions(_ context.Context, req *futures.PositionsRequest) ([]futures.PositionDetails, error) {
	id := uuid.NewV4()
	resp := make([]futures.PositionDetails, len(req.Pairs))
	tt := time.Now()
	for i := range req.Pairs {
		resp[i] = futures.PositionDetails{
			Exchange: f.GetName(),
			Asset:    req.Asset,
			Pair:     req.Pairs[i],
			Orders: []order.Detail{
				{
					Exchange:        f.GetName(),
					Price:           1337,
					Amount:          1337,
					InternalOrderID: id,
					OrderID:         "1337",
					ClientOrderID:   "1337",
					Type:            order.Market,
					Side:            order.Short,
					Status:          order.Open,
					AssetType:       req.Asset,
					Date:            tt,
					CloseTime:       tt,
					LastUpdated:     tt,
					Pair:            req.Pairs[i],
				},
			},
		}
	}
	return resp, nil
}

func TestSetupOrderManager(t *testing.T) {
	_, err := SetupOrderManager(nil, nil, nil, nil)
	assert.ErrorIs(t, err, errNilExchangeManager)

	_, err = SetupOrderManager(NewExchangeManager(), nil, nil, nil)
	assert.ErrorIs(t, err, errNilCommunicationsManager)

	_, err = SetupOrderManager(NewExchangeManager(), &CommunicationManager{}, nil, &config.OrderManager{})
	assert.ErrorIs(t, err, errNilWaitGroup)

	var wg sync.WaitGroup
	_, err = SetupOrderManager(NewExchangeManager(), &CommunicationManager{}, &wg, &config.OrderManager{})
	require.NoError(t, err)

	_, err = SetupOrderManager(NewExchangeManager(), &CommunicationManager{}, &wg, &config.OrderManager{ActivelyTrackFuturesPositions: true})
	require.ErrorIs(t, err, errInvalidFuturesTrackingSeekDuration)

	_, err = SetupOrderManager(NewExchangeManager(), &CommunicationManager{}, &wg, &config.OrderManager{ActivelyTrackFuturesPositions: true, FuturesTrackingSeekDuration: time.Hour})
	require.NoError(t, err)
}

func TestOrderManagerStart(t *testing.T) {
	var m *OrderManager
	err := m.Start(t.Context())
	assert.ErrorIs(t, err, ErrNilSubsystem)

	var wg sync.WaitGroup
	m, err = SetupOrderManager(NewExchangeManager(), &CommunicationManager{}, &wg, &config.OrderManager{})
	assert.NoError(t, err)

	err = m.Start(t.Context())
	assert.NoError(t, err)

	err = m.Start(t.Context())
	assert.ErrorIs(t, err, ErrSubSystemAlreadyStarted)
}

func TestOrderManagerIsRunning(t *testing.T) {
	var m *OrderManager
	if m.IsRunning() {
		t.Error("expected false")
	}

	var wg sync.WaitGroup
	m, err := SetupOrderManager(NewExchangeManager(), &CommunicationManager{}, &wg, &config.OrderManager{})
	assert.NoError(t, err)

	if m.IsRunning() {
		t.Error("expected false")
	}

	err = m.Start(t.Context())
	assert.NoError(t, err)

	if !m.IsRunning() {
		t.Error("expected true")
	}
}

func TestOrderManagerStop(t *testing.T) {
	var m *OrderManager
	err := m.Stop()
	assert.ErrorIs(t, err, ErrNilSubsystem)

	var wg sync.WaitGroup
	m, err = SetupOrderManager(NewExchangeManager(), &CommunicationManager{}, &wg, &config.OrderManager{})
	assert.NoError(t, err)

	err = m.Stop()
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	err = m.Start(t.Context())
	assert.NoError(t, err)

	err = m.Stop()
	assert.NoError(t, err)
}

func OrdersSetup(t *testing.T) *OrderManager {
	t.Helper()
	var wg sync.WaitGroup
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}

	require.NoError(t, testexch.Setup(exch), "testexch.Setup must not error")
	fakeExchange := omfExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	m, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{})
	assert.NoError(t, err)

	m.started.Store(true)
	return m
}

// newOrderStoreTestManager returns a started order manager holding the test exchange with only its defaults set, for a test
// that needs none of the pairs OrdersSetup loads from the test config
func newOrderStoreTestManager(t *testing.T) *OrderManager {
	t.Helper()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err, "NewExchangeByName must not error")
	exch.SetDefaults()
	require.NoError(t, em.Add(omfExchange{IBotExchange: exch}), "Add must not error")
	m, err := SetupOrderManager(em, &CommunicationManager{}, &sync.WaitGroup{}, &config.OrderManager{})
	require.NoError(t, err, "SetupOrderManager must not error")
	m.started.Store(true)
	return m
}

// positionTrackerTimeUnset returns the error the futures position tracker wraps for an order without a time, which its
// package does not export
func positionTrackerTimeUnset(t *testing.T) error {
	t.Helper()
	controller := futures.SetupPositionController()
	timeUnset := errors.Unwrap(controller.TrackNewOrder(&order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy}))
	require.EqualError(t, timeUnset, "time unset", "the position tracker must wrap its error for an order without a time")
	return timeUnset
}

func TestOrdersGet(t *testing.T) {
	m := OrdersSetup(t)
	if m.orderStore.get() == nil {
		t.Error("orderStore not established")
	}
}

func TestOrdersAdd(t *testing.T) {
	m := OrdersSetup(t)
	err := m.orderStore.add(&order.Detail{
		Exchange: testExchange,
		OrderID:  "TestOrdersAdd",
	})
	if err != nil {
		t.Error(err)
	}
	err = m.orderStore.add(&order.Detail{
		Exchange: "testTest",
		OrderID:  "TestOrdersAdd",
	})
	if err == nil {
		t.Error("Expected error from non existent exchange")
	}

	err = m.orderStore.add(nil)
	if err == nil {
		t.Error("Expected error from nil order")
	}

	err = m.orderStore.add(&order.Detail{
		Exchange: testExchange,
		OrderID:  "TestOrdersAdd",
	})
	if err == nil {
		t.Error("Expected error re-adding order")
	}
}

func TestGetByExchangeAndID(t *testing.T) {
	m := OrdersSetup(t)
	err := m.orderStore.add(&order.Detail{
		Exchange: testExchange,
		OrderID:  "TestGetByExchangeAndID",
	})
	if err != nil {
		t.Error(err)
	}

	o, err := m.orderStore.getByExchangeAndID(testExchange, "TestGetByExchangeAndID")
	if err != nil {
		t.Error(err)
	}
	if o.OrderID != "TestGetByExchangeAndID" {
		t.Error("Expected to retrieve order")
	}

	_, err = m.orderStore.getByExchangeAndID("", "TestGetByExchangeAndID")
	if err != ErrExchangeNotFound {
		t.Error(err)
	}

	_, err = m.orderStore.getByExchangeAndID(testExchange, "")
	if err != ErrOrderNotFound {
		t.Error(err)
	}
}

func TestExists(t *testing.T) {
	m := OrdersSetup(t)
	if m.orderStore.exists(nil) {
		t.Error("Expected false")
	}
	o := &order.Detail{
		Exchange: testExchange,
		OrderID:  "TestExists",
	}
	if err := m.orderStore.add(o); err != nil {
		t.Error(err)
	}
	if b := m.orderStore.exists(o); !b {
		t.Error("Expected true")
	}
}

func TestStore_modifyExisting(t *testing.T) {
	// OrdersSetup below can make the first load of the test config, which can set the global database path, so this test
	// is serial, and so is the trailing stop limit group, as tparallel would otherwise ask this test to be parallel
	t.Run("trailing stop limit prices", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			orderType   order.Type
			side        order.Side
			storedPrice float64
			reply       order.ModifyResponse // the reply's type and fill; its ID, price and amount are the edit's
			expPrice    float64
			expType     order.Type
		}{
			{name: "trailing stop limit replied to without a type", orderType: order.TrailingStopLimit, side: order.Sell, storedPrice: 79900, expPrice: 79900, expType: order.TrailingStopLimit},
			{name: "trailing stop limit replied to as a trailing stop limit", orderType: order.TrailingStopLimit, side: order.Sell, storedPrice: 79900, reply: order.ModifyResponse{Type: order.TrailingStopLimit}, expPrice: 79900, expType: order.TrailingStopLimit},
			{name: "trailing stop limit replaced by a stop limit", orderType: order.TrailingStopLimit, side: order.Sell, storedPrice: 79900, reply: order.ModifyResponse{Type: order.StopLimit}, expPrice: 150, expType: order.StopLimit},
			{name: "limit replied to as a trailing stop limit", orderType: order.Limit, side: order.Sell, storedPrice: 79900, reply: order.ModifyResponse{Type: order.TrailingStopLimit}, expPrice: 150, expType: order.TrailingStopLimit},
			{name: "order of unknown type replied to without a type", side: order.Sell, storedPrice: 79900, expPrice: 150},
			{name: "trailing stop limit without a working price replied to without a type", orderType: order.TrailingStopLimit, side: order.Sell, expType: order.TrailingStopLimit},
			{name: "trailing stop limit replied to with a fill", orderType: order.TrailingStopLimit, side: order.Sell, storedPrice: 79900, reply: order.ModifyResponse{Status: order.PartiallyFilled, ExecutedAmount: 0.5, RemainingAmount: 1.5}, expPrice: 79900, expType: order.TrailingStopLimit},
			{name: "trailing stop limit without a side replied to without a type", orderType: order.TrailingStopLimit, storedPrice: 79900, expPrice: 79900, expType: order.TrailingStopLimit},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := newOrderStoreTestManager(t)
				require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), OrderID: "0", Type: order.TrailingStopLimit, Side: order.Sell, Price: 40100, TriggerPrice: 40000, Amount: 3}), "orderStore.add must not error for the order ahead of the one edited")
				neighbour, err := m.orderStore.getByExchangeAndID(testExchange, "0")
				require.NoError(t, err, "getByExchangeAndID must not error for the order ahead of the one edited")
				require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), OrderID: "1", Type: tc.orderType, Side: tc.side, Price: tc.storedPrice, TriggerPrice: 80000, Amount: 3}), "orderStore.add must not error")
				reply := tc.reply
				// The store finds an order by its exchange's name whatever its case, as the reply may give it
				reply.Exchange, reply.OrderID, reply.Price, reply.Amount = strings.ToLower(testExchange), "1", 150, 2
				sent := reply
				require.NoError(t, m.orderStore.modifyExisting("1", &reply), "modifyExisting must not error")
				assert.Equal(t, sent, reply, "modifyExisting should leave the reply as the exchange returned it")
				stored, err := m.orderStore.getByExchangeAndID(testExchange, "1")
				require.NoError(t, err, "getByExchangeAndID must not error")
				assert.Equal(t, tc.expPrice, stored.Price, "modifyExisting should store the reply's price, except as a trailing stop limit's, which is an offset")
				assert.Equal(t, tc.expType, stored.Type, "modifyExisting should store the reply's type, if it names one")
				assert.Equal(t, 2.0, stored.Amount, "modifyExisting should store the reply's amount")
				assert.Equal(t, 80000.0, stored.TriggerPrice, "modifyExisting should keep the trigger price the reply leaves out")
				assert.Equal(t, tc.reply.Status, stored.Status, "modifyExisting should store the reply's status")
				assert.Equal(t, tc.reply.ExecutedAmount, stored.ExecutedAmount, "modifyExisting should store what the reply reports executed")
				assert.Equal(t, tc.reply.RemainingAmount, stored.RemainingAmount, "modifyExisting should store what the reply reports remaining")
				other, err := m.orderStore.getByExchangeAndID(testExchange, "0")
				require.NoError(t, err, "getByExchangeAndID must not error for the order ahead of the one edited")
				assert.Equal(t, neighbour, other, "modifyExisting should leave the order ahead of the one edited as stored")
			})
		}
		t.Run("trailing stop limits with the same client order ID, ahead of a limit order", func(t *testing.T) {
			t.Parallel()
			m := newOrderStoreTestManager(t)
			// An exchange can take a client order ID again once its order has finished
			orders := []*order.Detail{
				{OrderID: "1", ClientOrderID: "used again", Type: order.TrailingStopLimit, Price: 79900, TriggerPrice: 80000},
				{OrderID: "2", ClientOrderID: "used again", Type: order.TrailingStopLimit, Price: 79800, TriggerPrice: 80000},
				{OrderID: "3", Type: order.Limit, Price: 40200},
			}
			exp := make([]*order.Detail, len(orders))
			for i, o := range orders {
				o.Exchange, o.AssetType, o.Pair, o.Side, o.Amount = testExchange, asset.Spot, currency.NewBTCUSD(), order.Sell, 3
				require.NoError(t, m.orderStore.add(o), "orderStore.add must not error")
				exp[i] = o.CopyToPointer()
			}
			for _, o := range exp[:2] {
				require.NoErrorf(t, m.orderStore.modifyExisting(o.OrderID, &order.ModifyResponse{Exchange: testExchange, OrderID: o.OrderID, ClientOrderID: o.ClientOrderID, Price: 150, Amount: 2}), "modifyExisting must not error for order %s", o.OrderID)
				stored := m.orderStore.Orders[strings.ToLower(testExchange)]
				for i := range stored {
					stored[i].LastUpdated = time.Time{}
				}
				o.Amount = 2
				assert.Equalf(t, exp, stored, "modifyExisting should give order %s alone the reply's amount, and keep its price, as a trailing stop limit's reply gives an offset", o.OrderID)
			}
		})
	})

	m := OrdersSetup(t)
	pair := currency.Pair{
		Base:  currency.NewCode("XXXXX"),
		Quote: currency.NewCode("YYYYY"),
	}
	err := m.orderStore.add(&order.Detail{
		Exchange:  testExchange,
		AssetType: asset.Spot,
		Pair:      pair,
		OrderID:   "fake_order_id",

		Price:  8,
		Amount: 128,
	})
	if err != nil {
		t.Error(err)
	}

	err = m.orderStore.modifyExisting("fake_order_id", &order.ModifyResponse{
		Exchange: testExchange,
		OrderID:  "another_fake_order_id",
		Price:    16,
		Amount:   256,
	})
	if err != nil {
		t.Error(err)
	}

	_, err = m.orderStore.getByExchangeAndID(testExchange, "fake_order_id")
	if err == nil {
		// Expected error, such an order should not exist anymore in the store.
		t.Fatal("Expected error")
	}

	det, err := m.orderStore.getByExchangeAndID(testExchange, "another_fake_order_id")
	if det == nil || err != nil { //nolint:staticcheck,nolintlint // SA5011 Ignore the nil warnings
		t.Fatal("Failed to fetch order details")
	}
	if det.OrderID != "another_fake_order_id" || det.Price != 16 || det.Amount != 256 { //nolint:staticcheck,nolintlint // SA5011 Ignore the nil warnings
		t.Errorf(
			"have (%s,%f,%f), want (%s,%f,%f)",
			det.OrderID, det.Price, det.Amount,
			"another_fake_order_id", 16., 256.,
		)
	}
}

func TestOrderManagerCancel(t *testing.T) {
	m := OrdersSetup(t)

	err := m.Cancel(t.Context(), nil)
	if err == nil {
		t.Error("Expected error due to empty order")
	}

	err = m.Cancel(t.Context(), &order.Cancel{})
	if err == nil {
		t.Error("Expected error due to empty order")
	}

	err = m.Cancel(t.Context(), &order.Cancel{
		Exchange: testExchange,
	})
	if err == nil {
		t.Error("Expected error due to no order ID")
	}

	err = m.Cancel(t.Context(), &order.Cancel{
		OrderID: "ID",
	})
	if err == nil {
		t.Error("Expected error due to no Exchange")
	}

	err = m.Cancel(t.Context(), &order.Cancel{
		OrderID:   "ID",
		Exchange:  testExchange,
		AssetType: asset.Binary,
	})
	if err == nil {
		t.Error("Expected error due to bad asset type")
	}

	comms := &testCommsManager{}
	m.orderStore.commsManager = comms
	unknown := &order.Cancel{
		OrderID:   "Unknown",
		Exchange:  strings.ToLower(testExchange),
		AssetType: asset.Spot,
	}
	wantEvents := []base.Event{{Type: orderEventType, Message: "Exchange " + testExchange + " order ID=Unknown cancelled."}}
	// The cases share the order manager and run in order, as the second needs the order added after the first
	t.Run("order on an exchange the order manager holds no orders for", func(t *testing.T) {
		require.NoError(t, m.Cancel(t.Context(), unknown), "Cancel must not error once the exchange has cancelled the order")
		assert.Equal(t, wantEvents, comms.events, "Cancel should report the cancel and no error")
	})

	o := &order.Detail{
		Exchange: testExchange,
		OrderID:  "1337",
		Status:   order.New,
	}
	err = m.orderStore.add(o)
	if err != nil {
		t.Error(err)
	}

	t.Run("order the order manager does not hold beside one it does", func(t *testing.T) {
		comms.events = nil
		require.NoError(t, m.Cancel(t.Context(), unknown), "Cancel must not error once the exchange has cancelled the order")
		assert.Equal(t, order.New, o.Status, "Cancel should leave the orders the order manager holds as they were")
		assert.Equal(t, wantEvents, comms.events, "Cancel should report the cancel and no error")
	})

	cancel := &order.Cancel{
		Exchange:  testExchange,
		OrderID:   "1337",
		Side:      order.Sell,
		AssetType: asset.Spot,
		Pair:      btcusdPair,
	}
	comms.events = nil
	err = m.Cancel(t.Context(), cancel)
	assert.NoError(t, err)

	if o.Status != order.Cancelled {
		t.Error("Failed to cancel")
	}
	assert.Equal(t, []base.Event{{Type: orderEventType, Message: "Exchange " + testExchange + " order ID=1337 cancelled."}}, comms.events, "Cancel should report the held order's cancel")
}

func TestGetOrderInfo(t *testing.T) {
	m := OrdersSetup(t)
	_, err := m.GetOrderInfo(t.Context(), "", "", currency.EMPTYPAIR, asset.Empty)
	if err == nil {
		t.Error("Expected error due to empty order")
	}

	var result order.Detail
	result, err = m.GetOrderInfo(t.Context(),
		testExchange, "1337", currency.EMPTYPAIR, asset.Empty)
	if err != nil {
		t.Error(err)
	}
	if result.OrderID != "1337" {
		t.Error("unexpected order returned")
	}

	result, err = m.GetOrderInfo(t.Context(),
		testExchange, "1337", currency.EMPTYPAIR, asset.Empty)
	if err != nil {
		t.Error(err)
	}
	if result.OrderID != "1337" {
		t.Error("unexpected order returned")
	}
}

func TestCancelAllOrders(t *testing.T) {
	m := OrdersSetup(t)
	o := &order.Detail{
		Exchange: testExchange,
		OrderID:  "TestCancelAllOrders",
		Status:   order.New,
	}
	if err := m.orderStore.add(o); err != nil {
		t.Error(err)
	}

	m.CancelAllOrders(t.Context(), []exchange.IBotExchange{})
	checkDeets, err := m.orderStore.getByExchangeAndID(testExchange, "TestCancelAllOrders")
	if err != nil {
		t.Fatal(err)
	}
	if checkDeets.Status == order.Cancelled {
		t.Error("Order should not be cancelled")
	}

	exch, err := m.orderStore.exchangeManager.GetExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}

	m.CancelAllOrders(t.Context(), []exchange.IBotExchange{exch})
	checkDeets, err = m.orderStore.getByExchangeAndID(testExchange, "TestCancelAllOrders")
	if err != nil {
		t.Fatal(err)
	}

	if checkDeets.Status != order.Cancelled {
		t.Error("Order should be cancelled", checkDeets.Status)
	}
}

func TestOrderManagerGracefulShutdownUsesBoundedContextWhenRuntimeCancelled(t *testing.T) {
	var wg sync.WaitGroup
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err)

	require.NoError(t, testexch.Setup(exch), "testexch.Setup must not error")

	seenCtx := make(chan gracefulShutdownCtxObservation, 1)
	fakeExchange := gracefulShutdownCtxExchange{
		IBotExchange: exch,
		seenCtx:      seenCtx,
	}
	require.NoError(t, em.Add(fakeExchange))

	m, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{CancelOrdersOnShutdown: true})
	require.NoError(t, err)
	m.started.Store(true)

	require.NoError(t, m.orderStore.add(&order.Detail{
		Exchange:  testExchange,
		OrderID:   "shutdown-context-cancel",
		Status:    order.New,
		Pair:      btcusdPair,
		AssetType: asset.Spot,
	}))

	runtimeCtx, cancel := context.WithCancel(t.Context())
	cancel()

	m.gracefulShutdown(runtimeCtx)

	select {
	case obs := <-seenCtx:
		require.NoError(t, obs.err)
		assert.True(t, obs.hasDeadline)
	default:
		t.Fatal("expected cancel order to be called with shutdown context")
	}
}

func TestOrderManagerStopCancelsOrdersOnShutdown(t *testing.T) {
	var wg sync.WaitGroup
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err)

	require.NoError(t, testexch.Setup(exch), "testexch.Setup must not error")

	seenCtx := make(chan gracefulShutdownCtxObservation, 1)
	fakeExchange := gracefulShutdownCtxExchange{
		IBotExchange: exch,
		seenCtx:      seenCtx,
	}
	require.NoError(t, em.Add(fakeExchange))

	m, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{CancelOrdersOnShutdown: true})
	require.NoError(t, err)
	require.NoError(t, m.Start(t.Context()))

	const orderID = "shutdown-stop-cancel"
	require.NoError(t, m.orderStore.add(&order.Detail{
		Exchange:  testExchange,
		OrderID:   orderID,
		Status:    order.New,
		Pair:      btcusdPair,
		AssetType: asset.Spot,
	}))

	require.NoError(t, m.Stop())

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for order manager shutdown")
	}

	select {
	case obs := <-seenCtx:
		require.NoError(t, obs.err)
		assert.True(t, obs.hasDeadline)
	default:
		t.Fatal("expected cancel order to be called during Stop")
	}

	checkDeets, err := m.orderStore.getByExchangeAndID(testExchange, orderID)
	require.NoError(t, err)
	assert.Equal(t, order.Cancelled, checkDeets.Status)
}

func TestSubmit(t *testing.T) {
	m := OrdersSetup(t)
	_, err := m.Submit(t.Context(), nil)
	require.ErrorIs(t, err, errNilOrder)

	o := &order.Submit{Type: order.Market}
	_, err = m.Submit(t.Context(), o)
	if err == nil {
		t.Error("Expected error from empty exchange")
	}

	o.Exchange = testExchange
	_, err = m.Submit(t.Context(), o)
	if err == nil {
		t.Error("Expected error from validation")
	}

	m.cfg.EnforceLimitConfig = true
	m.cfg.AllowMarketOrders = false
	o.Pair = btcusdPair
	o.AssetType = asset.Spot
	o.Side = order.Buy
	o.Amount = 1
	o.Price = 1
	_, err = m.Submit(t.Context(), o)
	if err == nil {
		t.Error("Expected fail due to order market type is not allowed")
	}
	m.cfg.AllowMarketOrders = true
	m.cfg.LimitAmount = 1
	o.Amount = 2
	_, err = m.Submit(t.Context(), o)
	if err == nil {
		t.Error("Expected fail due to order limit exceeds allowed limit")
	}
	m.cfg.LimitAmount = 0
	m.cfg.AllowedExchanges = []string{"fake"}
	_, err = m.Submit(t.Context(), o)
	if err == nil {
		t.Error("Expected fail due to order exchange not found in allowed list")
	}

	failPair, err := currency.NewPairFromString("BTCAUD")
	if err != nil {
		t.Fatal(err)
	}

	m.cfg.AllowedExchanges = nil
	m.cfg.AllowedPairs = currency.Pairs{failPair}
	_, err = m.Submit(t.Context(), o)
	if err == nil {
		t.Error("Expected fail due to order pair not found in allowed list")
	}

	m.cfg.AllowedPairs = nil
	_, err = m.Submit(t.Context(), o)
	assert.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled)

	err = m.orderStore.add(&order.Detail{
		Exchange: testExchange,
		OrderID:  "FakePassingExchangeOrder",
	})
	assert.NoError(t, err)

	o2, err := m.orderStore.getByExchangeAndID(testExchange, "FakePassingExchangeOrder")
	if err != nil {
		t.Error(err)
	}
	if o2.InternalOrderID == uuid.Nil() {
		t.Error("Failed to assign internal order id")
	}
}

// TestSubmitOrderAlreadyInStore ensures that if an order is submitted, but the WS sees the conf before processSubmittedOrder
// then we don't error that it was there already
func TestSubmitOrderAlreadyInStore(t *testing.T) {
	m := OrdersSetup(t)
	submitReq := &order.Submit{
		Type:      order.Market,
		Pair:      btcusdPair,
		AssetType: asset.Spot,
		Side:      order.Buy,
		Amount:    1,
		Price:     1,
		Exchange:  testExchange,
	}
	submitResp, err := submitReq.DeriveSubmitResponse("batman.obvs")
	assert.NoError(t, err, "Deriving a SubmitResp should not error")

	id := uuid.NewV4()
	d, err := submitResp.DeriveDetail(id)
	assert.NoError(t, err, "Derive Detail should not error")

	d.ClientOrderID = "SecretSquirrelSauce"
	err = m.orderStore.add(d)
	assert.NoError(t, err, "Adding an order should not error")

	resp, err := m.SubmitFakeOrder(submitReq, submitResp, false)

	if assert.NoError(t, err, "SumbitFakeOrder should not error that the order is already in the store") {
		assert.Equal(t, d.ClientOrderID, resp.ClientOrderID, "resp should contain the ClientOrderID from the store")
	}
}

func TestProcessSubmittedOrder(t *testing.T) {
	t.Parallel()
	timeUnset := positionTrackerTimeUnset(t)
	m := newOrderStoreTestManager(t)
	_, err := m.processSubmittedOrder(nil)
	assert.ErrorIs(t, err, order.ErrOrderDetailIsNil, "processSubmittedOrder should error for a nil response")

	reply := &order.SubmitResponse{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.New, Amount: 3}
	resp, err := m.processSubmittedOrder(reply)
	require.NoError(t, err, "processSubmittedOrder must not error")
	assert.Equal(t, order.New, resp.Status, "processSubmittedOrder should return the reply's status")
	stored, err := m.GetByExchangeAndID(testExchange, "o-1")
	require.NoError(t, err, "GetByExchangeAndID must not error")
	assert.Equal(t, 3.0, stored.Amount, "processSubmittedOrder should store the reply's amount")
	assert.Equal(t, stored.InternalOrderID.String(), resp.InternalOrderID, "processSubmittedOrder should return the internal ID stored")
	assert.Equal(t, stored.InternalOrderID, resp.Detail.InternalOrderID, "processSubmittedOrder should return details with the internal ID stored")
	assert.NotEqual(t, uuid.Nil(), stored.InternalOrderID, "processSubmittedOrder should give the order an internal ID")

	// An order that cannot be stored or tracked has still been placed, so its reply is returned
	resp, err = m.processSubmittedOrder(&order.SubmitResponse{Exchange: "not loaded", OrderID: "o-2", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.New})
	require.NoError(t, err, "processSubmittedOrder must not error for an exchange that is not loaded")
	assert.Equal(t, order.New, resp.Status, "processSubmittedOrder should return the reply's status for an exchange that is not loaded")

	streamed := &order.Detail{Exchange: testExchange, OrderID: "o-3", Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Status: order.Open}
	assert.ErrorIs(t, m.orderStore.add(streamed), timeUnset, "add should error for a futures order the position tracker refuses for want of a time")
	resp, err = m.processSubmittedOrder(&order.SubmitResponse{Exchange: testExchange, OrderID: "o-3", Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Status: order.New, Amount: 3})
	require.NoError(t, err, "processSubmittedOrder must not error for a merged order the position tracker refuses")
	assert.Equal(t, order.Open, resp.Status, "processSubmittedOrder should return the merged status when the position tracker refuses the order")
	assert.Equal(t, 3.0, resp.Amount, "processSubmittedOrder should return the merged amount when the position tracker refuses the order")

	// The details of an order the websocket reports before processSubmittedOrder supersede the submission's, which give
	// what they leave out
	t.Run("order the websocket stored first", func(t *testing.T) {
		t.Parallel()
		placed := time.Date(2026, 10, 31, 1, 2, 3, 0, time.UTC)
		trade := order.TradeHistory{TID: "fill-1", Price: 100, Amount: 1}
		for _, tc := range []struct {
			name     string
			streamed order.Detail
			exp      order.Detail
		}{
			{
				name:     "a fill alone, which gives no status or quantities",
				streamed: order.Detail{Trades: []order.TradeHistory{trade}},
				exp:      order.Detail{Status: order.PartiallyFilled, Amount: 3, ExecutedAmount: 1, RemainingAmount: 2, Trades: []order.TradeHistory{trade}},
			},
			{
				name:     "filled by its fills",
				streamed: order.Detail{Status: order.Filled, Amount: 3, ExecutedAmount: 3, Trades: []order.TradeHistory{trade}},
				exp:      order.Detail{Status: order.Filled, Amount: 3, ExecutedAmount: 3, Trades: []order.TradeHistory{trade}},
			},
			{
				name:     "removed, the report naming only the order",
				streamed: order.Detail{Status: order.Cancelled},
				exp:      order.Detail{Status: order.Cancelled, Amount: 3, ExecutedAmount: 1, RemainingAmount: 2},
			},
			{
				name:     "amended and partly filled",
				streamed: order.Detail{Status: order.PartiallyFilled, Amount: 2.5, ExecutedAmount: 2, RemainingAmount: 0.5, ClientOrderID: "streamed"},
				exp:      order.Detail{Status: order.PartiallyFilled, Amount: 2.5, ExecutedAmount: 2, RemainingAmount: 0.5, ClientOrderID: "streamed"},
			},
		} {
			for _, a := range []asset.Item{asset.Spot, asset.Futures, asset.USDTMarginedFutures} {
				t.Run(a.String()+" "+tc.name, func(t *testing.T) {
					t.Parallel()
					m := newOrderStoreTestManager(t)
					other := &order.Detail{Exchange: testExchange, OrderID: "o-2", Pair: btcusdPair, AssetType: a, Side: order.Buy, Status: order.Open, Amount: 9, Date: placed}
					require.NoError(t, m.orderStore.add(other), "add must not error")
					streamed := tc.streamed
					streamed.Exchange, streamed.OrderID, streamed.Pair, streamed.AssetType, streamed.Side = testExchange, "o-1", btcusdPair, a, order.Buy
					// A futures report without a time is stored, and refused by the position tracker alone
					if err := m.orderStore.add(&streamed); a == asset.Spot {
						require.NoError(t, err, "add must not error for a spot order")
					}
					internalID := streamed.InternalOrderID
					report := streamed.Copy()

					submit := &order.Submit{Type: order.Limit, Pair: btcusdPair, AssetType: a, Side: order.Buy, Amount: 3, Price: 1, ReduceOnly: true, Exchange: testExchange}
					submitResp, err := submit.DeriveSubmitResponse("o-1")
					require.NoError(t, err, "DeriveSubmitResponse must not error")
					submitResp.Date, submitResp.Status, submitResp.ExecutedAmount, submitResp.RemainingAmount = placed, order.PartiallyFilled, 1, 2
					submitResp.QuoteAmount, submitResp.AverageExecutedPrice, submitResp.Fee = 100, 50, 0.7
					resp, err := m.SubmitFakeOrder(submit, submitResp, false)
					require.NoError(t, err, "SubmitFakeOrder must not error for an order the WS stored first")
					assert.Equal(t, report, streamed, "SubmitFakeOrder should not write to the report the websocket routine stored, which it can still be reading")

					stored, err := m.GetByExchangeAndID(testExchange, "o-1")
					require.NoError(t, err, "GetByExchangeAndID must not error")
					assert.Equal(t, stored.Status, resp.Status, "Submit should return the status stored")
					assert.Equal(t, stored.Amount, resp.Amount, "Submit should return the amount stored")
					assert.Equal(t, internalID, stored.InternalOrderID, "InternalOrderID should stay the one the order was first stored under")
					assert.Equal(t, placed, stored.Date, "Date should be the submission's")
					assert.Equal(t, 1.0, stored.Price, "Price should be the submission's, which the report left out")
					assert.Equal(t, 100.0, stored.QuoteAmount, "QuoteAmount should be the submission's, which the report left out")
					assert.Equal(t, 50.0, stored.AverageExecutedPrice, "AverageExecutedPrice should be the submission's, which the report left out")
					assert.Equal(t, 0.7, stored.Fee, "Fee should be the submission's, which the report left out")
					assert.True(t, stored.ReduceOnly, "ReduceOnly should be the submission's, which the report left out")
					assert.Equal(t, tc.exp.Status, stored.Status, "Status should be the report's, or the submission's without one")
					assert.Equal(t, tc.exp.Amount, stored.Amount, "Amount should be the report's, or the submission's without one")
					assert.Equal(t, tc.exp.ExecutedAmount, stored.ExecutedAmount, "ExecutedAmount should be the report's, or the submission's without one")
					assert.Equal(t, tc.exp.RemainingAmount, stored.RemainingAmount, "RemainingAmount should be the report's, or the submission's without one")
					assert.Equal(t, tc.exp.Trades, stored.Trades, "Trades should be the report's")
					assert.Equal(t, tc.exp.ClientOrderID, stored.ClientOrderID, "ClientOrderID should be the report's, or the submission's without one")
					untouched, err := m.GetByExchangeAndID(testExchange, "o-2")
					require.NoError(t, err, "GetByExchangeAndID must not error")
					assert.Equal(t, 9.0, untouched.Amount, "Another order's amount should stay as it was")
					if a.IsFutures() {
						position, err := m.orderStore.futuresPositionController.GetOpenPosition(testExchange, a, btcusdPair)
						require.NoError(t, err, "GetOpenPosition must not error")
						require.Len(t, position.Orders, 2, "the position must hold the order once the submission gives its time")
						tracked := position.Orders[slices.IndexFunc(position.Orders, func(d order.Detail) bool { return d.OrderID == "o-1" })]
						assert.Equal(t, stored.Amount, tracked.Amount, "the position should hold the merged order's amount")
						assert.Equal(t, stored.ExecutedAmount, tracked.ExecutedAmount, "the position should hold the merged order's executed amount")
					}
				})
			}
		}

		m := newOrderStoreTestManager(t)
		reported := time.Date(2026, 10, 31, 1, 2, 2, 0, time.UTC)
		streamed := &order.Detail{Exchange: testExchange, OrderID: "o-3", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.Open, Date: reported, ReduceOnly: true, CostAsset: currency.USDT, SettlementCurrency: currency.USDC, MarginType: margin.Isolated, Fee: -0.4, Trades: []order.TradeHistory{trade}}
		require.NoError(t, m.orderStore.add(streamed), "add must not error")
		submit := &order.Submit{Type: order.Limit, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Amount: 3, Price: 1, Exchange: testExchange}
		submitResp, err := submit.DeriveSubmitResponse("o-3")
		require.NoError(t, err, "DeriveSubmitResponse must not error")
		submitResp.Date, submitResp.Fee = placed, 0.4
		resp, err := m.SubmitFakeOrder(submit, submitResp, false)
		require.NoError(t, err, "SubmitFakeOrder must not error for an order the WS stored first")
		resp.Amount = 99
		resp.Trades[0].Amount = 99
		stored, err := m.GetByExchangeAndID(testExchange, "o-3")
		require.NoError(t, err, "GetByExchangeAndID must not error")
		assert.Equal(t, 3.0, stored.Amount, "Amount should not change with what Submit returned")
		assert.Equal(t, trade.Amount, stored.Trades[0].Amount, "A trade should not change with what Submit returned")
		assert.Equal(t, reported, stored.Date, "Date should stay the report's")
		assert.True(t, stored.ReduceOnly, "ReduceOnly should stay the report's")
		assert.Equal(t, currency.USDT, stored.CostAsset, "CostAsset should stay the report's")
		assert.Equal(t, currency.USDC, stored.SettlementCurrency, "SettlementCurrency should stay the report's")
		assert.Equal(t, margin.Isolated, stored.MarginType, "MarginType should stay the report's")
		assert.Equal(t, -0.4, stored.Fee, "Fee should stay the report's, a rebate being below zero")
		_, err = m.orderStore.mergeStreamed(&order.Detail{Exchange: testExchange, OrderID: "o-3", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy})
		assert.NoError(t, err, "mergeStreamed should not track a spot order as a position")

		rebate := &order.Detail{Exchange: testExchange, OrderID: "o-5", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.Open, Fee: -0.4}
		require.NoError(t, m.orderStore.add(rebate), "add must not error")
		submitResp, err = submit.DeriveSubmitResponse("o-5")
		require.NoError(t, err, "DeriveSubmitResponse must not error")
		_, err = m.SubmitFakeOrder(submit, submitResp, false)
		require.NoError(t, err, "SubmitFakeOrder must not error for an order the WS stored first")
		stored, err = m.GetByExchangeAndID(testExchange, "o-5")
		require.NoError(t, err, "GetByExchangeAndID must not error")
		assert.Equal(t, -0.4, stored.Fee, "Fee should stay the report's when the submission gives none")

		det := &order.Detail{Exchange: testExchange, OrderID: "not stored"}
		got, err := m.orderStore.mergeStreamed(det)
		assert.ErrorIs(t, err, ErrOrderNotFound, "mergeStreamed should error for an order not stored")
		assert.Same(t, det, got, "mergeStreamed should return the submission's details for an order not stored")

		refused := &order.Detail{Exchange: testExchange, OrderID: "o-4", Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Status: order.Open}
		assert.ErrorIs(t, m.orderStore.add(refused), timeUnset, "add should error for a futures order the position tracker refuses for want of a time")
		got, err = m.orderStore.mergeStreamed(&order.Detail{Exchange: testExchange, OrderID: "o-4", Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Amount: 3})
		assert.ErrorIs(t, err, timeUnset, "mergeStreamed should return the position tracker's error")
		assert.ErrorContains(t, err, "time unset", "mergeStreamed should return the position tracker's error message")
		require.NotNil(t, got, "mergeStreamed must return the merged details with the position tracker's error")
		assert.Equal(t, 3.0, got.Amount, "mergeStreamed should return the merged details with the position tracker's error")
	})
}

func TestStoreMergeStreamed(t *testing.T) {
	t.Parallel()
	placed := time.Date(2026, 10, 31, 1, 2, 3, 0, time.UTC)
	reported := time.Date(2026, 10, 31, 1, 2, 2, 0, time.UTC)
	updated := time.Date(2026, 10, 31, 1, 2, 4, 0, time.UTC)
	storedID := uuid.MustParse("0198a0b4-5b1e-7a3c-9d2e-0123456789ab")
	submittedID := uuid.MustParse("0198a0b4-5b1e-7a3c-9d2e-ba9876543210")
	ethusdPair := currency.NewPair(currency.ETH, currency.USD)
	trade := order.TradeHistory{TID: "fill-1", Price: 100, Amount: 1}
	reportedTrade := order.TradeHistory{TID: "fill-1", Price: 100, Amount: 1, Fee: 0.01, IsMaker: true}
	laterTrade := order.TradeHistory{TID: "fill-2", Price: 101, Amount: 0.5}
	feeTrade := order.TradeHistory{TID: "fill-1", Price: 100, Amount: 1, Fee: 0.4, FeeAsset: "USD"}
	correctedTrade := order.TradeHistory{TID: "fill-1", Price: 101, Amount: 1.5}
	enrichedTrade := order.TradeHistory{TID: "fill-1", Price: 100, Amount: 1, Type: order.Limit, Side: order.Buy, Fee: 0.1, FeeAsset: "USD", Total: 100, Timestamp: reported}
	makerTrade := order.TradeHistory{TID: "fill-1", Price: 100, Amount: 1, IsMaker: true}
	timeUnset := positionTrackerTimeUnset(t)
	for _, tc := range []struct {
		name               string
		report, submission *order.Detail
		// exp is nil for a submission whose order is not stored
		exp        *order.Detail
		errIs      error
		inPosition bool
		// updatedNow is whether the merged order is dated at the merge, for a change reported without an update time
		updatedNow bool
	}{
		{
			name:       "report supersedes the submission",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.PartiallyFilled, Amount: 2.5, ExecutedAmount: 2, RemainingAmount: 0.5, ClientOrderID: "streamed", Trades: []order.TradeHistory{reportedTrade}, Fee: -0.4, CostAsset: currency.USDT, SettlementCurrency: currency.USDC, MarginType: margin.Isolated, Date: reported, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: submittedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, QuoteAmount: 100, ClientOrderID: "submitted", Trades: []order.TradeHistory{trade}, ReduceOnly: true, Fee: 0.7, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, Amount: 2.5, Price: 1, QuoteAmount: 100, ExecutedAmount: 2, RemainingAmount: 0.5, ClientOrderID: "streamed", Trades: []order.TradeHistory{reportedTrade}, ReduceOnly: true, Fee: -0.4, CostAsset: currency.USDT, SettlementCurrency: currency.USDC, MarginType: margin.Isolated, Date: reported, LastUpdated: updated},
		},
		{
			name:       "fill alone takes the submission's status, quantities and time",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Trades: []order.TradeHistory{trade}, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: submittedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, ExecutedAmount: 1, RemainingAmount: 2, Fee: 0.7, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, ExecutedAmount: 1, RemainingAmount: 2, Trades: []order.TradeHistory{trade}, Fee: 0.7, Date: placed, LastUpdated: updated},
		},
		{
			name:       "report of an order that only reduces",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.Open, ReduceOnly: true, Fee: 0.2, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Fee: 0.7, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.Open, Amount: 3, Price: 1, ReduceOnly: true, Fee: 0.2, Date: placed, LastUpdated: updated},
		},
		{
			name:       "report giving an amount alone",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.Open, Amount: 2.5, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: submittedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, ExecutedAmount: 1, RemainingAmount: 2, ClientOrderID: "submitted", Trades: []order.TradeHistory{trade}, Fee: -0.3, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.Open, Amount: 2.5, Price: 1, ExecutedAmount: 1, RemainingAmount: 2, ClientOrderID: "submitted", Trades: []order.TradeHistory{trade}, Fee: -0.3, Date: placed, LastUpdated: updated},
		},
		{
			name:       "fills, rebates and reduce-only from both",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.PartiallyFilled, Trades: []order.TradeHistory{laterTrade}, ReduceOnly: true, Fee: -0.4, Date: updated, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Trades: []order.TradeHistory{trade}, ReduceOnly: true, Fee: -0.3, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, Amount: 3, Price: 1, Trades: []order.TradeHistory{trade, laterTrade}, ReduceOnly: true, Fee: -0.4, Date: updated, LastUpdated: updated},
		},
		{
			name:       "report's values supersede each the submission gives",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, TimeInForce: order.ImmediateOrCancel, HiddenOrder: true, Status: order.Open, Price: 2, AverageExecutedPrice: 60, QuoteAmount: 120, Cost: 12, FeeAsset: currency.USDT, TriggerPrice: 4, Leverage: 3, ClientID: "reported-client", AccountID: "reported-account", ContractAmount: 6, LimitPriceUpper: 8, LimitPriceLower: 0.6, CloseTime: updated, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: ethusdPair, AssetType: asset.Margin, Side: order.Sell, Type: order.Market, TimeInForce: order.GoodTillCancel, Status: order.New, Price: 1, AverageExecutedPrice: 50, QuoteAmount: 100, Cost: 10, FeeAsset: currency.BTC, TriggerPrice: 3, Leverage: 2, ClientID: "submitted-client", AccountID: "submitted-account", ContractAmount: 5, LimitPriceUpper: 7, LimitPriceLower: 0.5, CloseTime: placed, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, TimeInForce: order.ImmediateOrCancel, HiddenOrder: true, Status: order.Open, Price: 2, AverageExecutedPrice: 60, QuoteAmount: 120, Cost: 12, FeeAsset: currency.USDT, TriggerPrice: 4, Leverage: 3, ClientID: "reported-client", AccountID: "reported-account", ContractAmount: 6, LimitPriceUpper: 8, LimitPriceLower: 0.6, CloseTime: updated, Date: placed, LastUpdated: updated},
		},
		{
			name:       "report leaving out what the submission gives",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Status: order.Open, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: submittedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, TimeInForce: order.ImmediateOrCancel, Status: order.New, Price: 1, Amount: 3, ContractAmount: 3, QuoteAmount: 100, TriggerPrice: 7, LimitPriceUpper: 8, LimitPriceLower: 0.6, AverageExecutedPrice: 50, ExecutedAmount: 1, RemainingAmount: 2, Cost: 5, Fee: 0.7, FeeAsset: currency.USDT, Leverage: 2, ClientID: "submitted-client", ClientOrderID: "submitted", AccountID: "submitted-account", Trades: []order.TradeHistory{trade}, ReduceOnly: true, Date: placed, CloseTime: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, TimeInForce: order.ImmediateOrCancel, Status: order.Open, Price: 1, Amount: 3, ContractAmount: 3, QuoteAmount: 100, TriggerPrice: 7, LimitPriceUpper: 8, LimitPriceLower: 0.6, AverageExecutedPrice: 50, ExecutedAmount: 1, RemainingAmount: 2, Cost: 5, Fee: 0.7, FeeAsset: currency.USDT, Leverage: 2, ClientID: "submitted-client", ClientOrderID: "submitted", AccountID: "submitted-account", Trades: []order.TradeHistory{trade}, ReduceOnly: true, Date: placed, CloseTime: placed, LastUpdated: updated},
		},
		{
			name:       "filled report stating what executed and what remains",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.Filled, ExecutedAmount: 2.25, RemainingAmount: 0.75, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, Amount: 3, Price: 1, ExecutedAmount: 1, RemainingAmount: 2, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.Filled, Amount: 3, Price: 1, ExecutedAmount: 2.25, RemainingAmount: 0.75, Date: placed, LastUpdated: updated},
		},
		{
			name:       "report giving what executed alone",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.PartiallyFilled, ExecutedAmount: 1.5, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, ExecutedAmount: 1, RemainingAmount: 2, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, Amount: 3, Price: 1, ExecutedAmount: 1.5, RemainingAmount: 2, Date: placed, LastUpdated: updated},
		},
		{
			name:       "report giving what remains alone",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.PartiallyFilled, RemainingAmount: 1.5, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, ExecutedAmount: 1, RemainingAmount: 2, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, Amount: 3, Price: 1, ExecutedAmount: 1, RemainingAmount: 1.5, Date: placed, LastUpdated: updated},
		},
		{
			name:       "report correcting a fill the submission gave with its fee",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.PartiallyFilled, Trades: []order.TradeHistory{correctedTrade}, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Trades: []order.TradeHistory{feeTrade}, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, Amount: 3, Price: 1, Trades: []order.TradeHistory{{TID: "fill-1", Price: 101, Amount: 1.5, Fee: 0.4, FeeAsset: "USD"}}, Date: placed, LastUpdated: updated},
		},
		{
			name:       "status change reported with an earlier update time",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.Open, LastUpdated: reported},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.Open, Amount: 3, Price: 1, Date: placed, LastUpdated: reported},
		},
		{
			name:       "sparse submission of a stored spot order",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.Open, Amount: 3, Price: 1, Date: reported, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.Open, Amount: 3, Price: 1, Date: reported, LastUpdated: updated},
		},
		{
			name:       "report changing nothing keeps the submission's update time",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Date: placed, LastUpdated: placed},
		},
		{
			name:       "report changing nothing with a later update time keeps the submission's update time",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Date: placed, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Date: placed, LastUpdated: placed},
		},
		{
			name:       "status change reported without an update time",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.Open},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.Open, Amount: 3, Date: placed},
			updatedNow: true,
		},
		{
			name:       "report of two fills",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.PartiallyFilled, Trades: []order.TradeHistory{trade, laterTrade}, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, Amount: 3, Price: 1, Trades: []order.TradeHistory{trade, laterTrade}, Date: placed, LastUpdated: updated},
		},
		{
			name:       "report enriching a fill the submission gave",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.PartiallyFilled, Trades: []order.TradeHistory{enrichedTrade}, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Trades: []order.TradeHistory{trade}, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, Amount: 3, Price: 1, Trades: []order.TradeHistory{enrichedTrade}, Date: placed, LastUpdated: updated},
		},
		{
			name:       "report clearing the maker flag of a fill the submission gave",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.PartiallyFilled, Trades: []order.TradeHistory{trade}, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Trades: []order.TradeHistory{makerTrade}, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, Amount: 3, Price: 1, Trades: []order.TradeHistory{trade}, Date: placed, LastUpdated: updated},
		},
		{
			name:       "submission naming the exchange in another case",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.Open, LastUpdated: updated},
			submission: &order.Detail{Exchange: strings.ToUpper(testExchange), OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: strings.ToUpper(testExchange), OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.Open, Amount: 3, Date: placed, LastUpdated: updated},
		},
		{
			name:       "futures order tracked as a position",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Trades: []order.TradeHistory{trade}, Date: reported, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: submittedID, Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Trades: []order.TradeHistory{trade}, Date: reported, LastUpdated: updated},
			inPosition: true,
		},
		{
			name:       "perpetual swap order tracked as a position",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.PerpetualSwap, Side: order.Buy, Trades: []order.TradeHistory{trade}, Date: reported, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: submittedID, Pair: btcusdPair, AssetType: asset.PerpetualSwap, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.PerpetualSwap, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Trades: []order.TradeHistory{trade}, Date: reported, LastUpdated: updated},
			inPosition: true,
		},
		{
			name:       "coin-margined futures order tracked as a position",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Trades: []order.TradeHistory{trade}, Date: reported, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: submittedID, Pair: btcusdPair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.CoinMarginedFutures, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Trades: []order.TradeHistory{trade}, Date: reported, LastUpdated: updated},
			inPosition: true,
		},
		{
			name:       "filled futures report giving no quantities",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Status: order.Filled, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, Amount: 3, Price: 1, ExecutedAmount: 1, RemainingAmount: 2, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.Filled, Amount: 3, Price: 1, ExecutedAmount: 3, Date: placed, LastUpdated: updated},
			inPosition: true,
		},
		{
			name:       "futures report of an order submitted as spot",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Status: order.Open, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.Open, Amount: 3, Price: 1, Date: placed, LastUpdated: updated},
			inPosition: true,
		},
		{
			name:       "report leaving out the asset of a futures submission",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, Side: order.Buy, Status: order.Open, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.Open, Amount: 3, Price: 1, Date: placed, LastUpdated: updated},
			inPosition: true,
		},
		{
			name:       "futures order with no update time tracked as a position",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Date: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Price: 1, Date: placed},
			inPosition: true,
		},
		{
			name:       "futures order the position tracker refuses for want of a time",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Status: order.Open, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Amount: 3, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Side: order.Buy, Status: order.Open, Amount: 3, LastUpdated: updated},
			errIs:      timeUnset,
		},
		{
			name:       "futures order the position tracker refuses for want of a side",
			report:     &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Status: order.Open, LastUpdated: updated},
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Futures, Amount: 3, Date: placed, LastUpdated: placed},
			exp:        &order.Detail{Exchange: testExchange, OrderID: "o-1", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Futures, Status: order.Open, Amount: 3, Date: placed, LastUpdated: updated},
			errIs:      order.ErrSideIsInvalid,
		},
		{
			name:       "order not stored",
			submission: &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Amount: 3, Date: placed},
		},
		{
			name:       "exchange with no orders stored",
			submission: &order.Detail{Exchange: "Kraken", OrderID: "o-2", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Amount: 3, Date: placed},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name := strings.ToLower(testExchange)
			other := &order.Detail{Exchange: testExchange, OrderID: "o-2", InternalOrderID: uuid.MustParse("0198a0b4-5b1e-7a3c-9d2e-000000000002"), Pair: btcusdPair, AssetType: asset.Spot, Side: order.Sell, Status: order.Open, Amount: 9, Date: placed}
			otherWas := other.Copy()
			s := &store{Orders: map[string][]*order.Detail{name: {other}}, futuresPositionController: futures.SetupPositionController()}
			var reportWas order.Detail
			if tc.report != nil {
				s.Orders[name] = append(s.Orders[name], tc.report)
				reportWas = tc.report.Copy()
			}
			submissionWas := tc.submission.Copy()

			before := time.Now()
			got, err := s.mergeStreamed(tc.submission)
			after := time.Now()
			require.True(t, s.m.TryLock(), "mergeStreamed must release the store's lock")
			s.m.Unlock()
			assert.Equal(t, otherWas, *other, "mergeStreamed should leave another order as it was")
			if tc.exp == nil {
				assert.ErrorIs(t, err, ErrOrderNotFound, "mergeStreamed should error for an order not stored")
				assert.Same(t, tc.submission, got, "mergeStreamed should return the submission's details for an order not stored")
				assert.Equal(t, submissionWas, *tc.submission, "mergeStreamed should leave the submission's details as they were")
				assert.Equal(t, map[string][]*order.Detail{name: {other}}, s.Orders, "mergeStreamed should leave the store as it was")
				return
			}
			if tc.errIs != nil {
				assert.ErrorIs(t, err, tc.errIs, "mergeStreamed should return the position tracker's error")
			} else {
				assert.NoError(t, err, "mergeStreamed should not error")
			}
			require.NotNil(t, got, "mergeStreamed must return the merged order")
			want := tc.exp
			if tc.updatedNow {
				assert.WithinRange(t, got.LastUpdated, before, after, "mergeStreamed should date a change reported without an update time at the merge")
				dated := tc.exp.Copy()
				dated.LastUpdated = got.LastUpdated
				want = &dated
			}
			assert.Equal(t, want, got, "mergeStreamed should return the merged order")
			// The store's path gives futures orders to the position tracker, which refuses one without a time or side, so
			// only other merges are compared with it
			if !tc.report.AssetType.IsFutures() && !tc.submission.AssetType.IsFutures() {
				m := newOrderStoreTestManager(t)
				submission := tc.submission.Copy()
				require.NoError(t, m.orderStore.add(&submission), "add must not error")
				follows, err := m.orderStore.upsert(tc.report.CopyToPointer())
				require.NoError(t, err, "upsert must not error")
				// When the report follows the submission, the store keeps the ID it stored the submission under, and
				// UpdateOrderFromDetail takes from the report its fee only above zero, its date only for an order without
				// one and no reduce-only flag, cost asset, margin type or settlement currency; mergeStreamed takes the
				// report's cost asset, margin type and settlement currency, its fee and date when it gives them, and the
				// reduce-only flag when either gives it
				exp := follows.OrderDetails
				exp.InternalOrderID, exp.Date, exp.Fee, exp.ReduceOnly = got.InternalOrderID, got.Date, got.Fee, got.ReduceOnly
				exp.CostAsset, exp.MarginType, exp.SettlementCurrency = got.CostAsset, got.MarginType, got.SettlementCurrency
				if tc.updatedNow {
					exp.LastUpdated = got.LastUpdated
				}
				assert.Equal(t, exp, *got, "mergeStreamed should otherwise merge as the store does when the report follows the submission")
			}
			assert.Equal(t, submissionWas, *tc.submission, "mergeStreamed should leave the submission's details as they were")
			orders := s.Orders[name]
			require.Len(t, orders, 2, "the store must hold both orders")
			assert.Same(t, other, orders[0], "the store should keep the other order")
			assert.NotSame(t, tc.report, orders[1], "the merged order should replace the stored report")
			assert.Equal(t, reportWas, *tc.report, "mergeStreamed should not write over the stored report, which the websocket routine can still be reading")
			assert.Equal(t, want, orders[1], "the store should hold the merged order")
			require.NotSame(t, orders[1], got, "mergeStreamed must return a copy of the order stored")
			got.Amount = 99
			for i := range got.Trades {
				got.Trades[i].Amount = 99
			}
			assert.Equal(t, want, orders[1], "the order stored should not change with the copy returned")

			if !want.AssetType.IsFutures() {
				return
			}
			positions, err := s.futuresPositionController.GetPositionsForExchange(testExchange, want.AssetType, btcusdPair)
			if !tc.inPosition {
				var held []order.Detail
				for i := range positions {
					held = append(held, positions[i].Orders...)
				}
				assert.Empty(t, held, "no position should hold the order")
				return
			}
			require.NoError(t, err, "GetPositionsForExchange must not error")
			require.Len(t, positions, 1, "the order must open one position")
			tracked := want.Copy()
			tracked.Exchange = name
			assert.Equal(t, []order.Detail{tracked}, positions[0].Orders, "the position should hold the merged order")
		})
	}
	for at, place := range []string{"first", "second", "last"} {
		t.Run("report stored "+place+" of three orders", func(t *testing.T) {
			t.Parallel()
			exp := slices.Insert([]*order.Detail{
				{Exchange: testExchange, OrderID: "o-2", ClientOrderID: "used again", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Sell, Status: order.Cancelled, Amount: 9, Fee: 1.5, ReduceOnly: true},
				{Exchange: testExchange, OrderID: "o-3", ClientOrderID: "used again", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Sell, Status: order.Filled, Amount: 9, Fee: 2.5, ReduceOnly: true},
			}, at, &order.Detail{Exchange: testExchange, OrderID: "o-1", ClientOrderID: "used again", InternalOrderID: storedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.Open, Fee: 0.75, LastUpdated: updated})
			name := strings.ToLower(testExchange)
			s := &store{Orders: map[string][]*order.Detail{name: make([]*order.Detail, len(exp))}}
			for i, o := range exp {
				s.Orders[name][i] = o.CopyToPointer()
			}
			got, err := s.mergeStreamed(&order.Detail{Exchange: testExchange, OrderID: "o-1", ClientOrderID: "used again", InternalOrderID: submittedID, Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 3, Date: placed, LastUpdated: placed})
			require.NoError(t, err, "mergeStreamed must not error")
			exp[at].Type, exp[at].Amount, exp[at].Date = order.Limit, 3, placed
			assert.Equal(t, exp[at], got, "mergeStreamed should return the merged order")
			assert.Equal(t, exp, s.Orders[name], "mergeStreamed should store the merged order in the report's place and keep the others")
		})
	}
}

// modifyRecordingExchange records the modification the order manager sends it
type modifyRecordingExchange struct {
	omfExchange
	received  *order.Modify
	inPlace   bool       // whether the edit keeps the order's ID, as an amendment does
	retyped   bool       // whether the reply names replyType rather than the edit's type
	replyType order.Type // the type the reply names when retyped
	during    func()     // run while the edit is in flight, if set
}

func (e *modifyRecordingExchange) ModifyOrder(ctx context.Context, action *order.Modify) (*order.ModifyResponse, error) {
	received := *action
	e.received = &received
	if e.during != nil {
		e.during()
	}
	resp, err := e.omfExchange.ModifyOrder(ctx, action)
	if err == nil && e.inPlace {
		resp.OrderID = action.OrderID
	}
	if err == nil && e.retyped {
		resp.Type = e.replyType
	}
	return resp, err
}

// newModifyTestOrderManager returns a started order manager holding a spot order of the type and side given, whose
// exchange records the edits sent to it
func newModifyTestOrderManager(t *testing.T, orderType order.Type, side order.Side) (*OrderManager, *modifyRecordingExchange) {
	t.Helper()
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	require.NoError(t, err, "NewExchangeByName must not error")
	exch.SetDefaults()
	recorder := &modifyRecordingExchange{IBotExchange: exch}
	require.NoError(t, em.Add(recorder), "Add must not error")
	m, err := SetupOrderManager(em, &CommunicationManager{}, &sync.WaitGroup{}, &config.OrderManager{})
	require.NoError(t, err, "SetupOrderManager must not error")
	m.started.Store(true)
	require.NoError(t, m.orderStore.add(&order.Detail{
		Exchange:     testExchange,
		AssetType:    asset.Spot,
		Pair:         currency.NewBTCUSD(),
		OrderID:      "trailing_order_id",
		Type:         orderType,
		Side:         side,
		Price:        79900,
		TriggerPrice: 80000,
		Amount:       3,
	}), "orderStore.add must not error")
	return m, recorder
}

func TestOrderManager_Modify(t *testing.T) {
	// OrdersSetup below can make the first load of the test config, which can set the global database path, so this test
	// is serial, and so are its groups, as tparallel would otherwise ask this test to be parallel
	t.Run("price sent with an edit of the amount", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			orderType order.Type
			side      order.Side
			editType  order.Type
			trigger   float64
			price     float64
			expPrice  float64
		}{
			{name: "trailing stop limit sell", orderType: order.TrailingStopLimit, side: order.Sell},
			{name: "trailing stop limit buy", orderType: order.TrailingStopLimit, side: order.Buy},
			{name: "trailing stop limit sell edit naming its type", orderType: order.TrailingStopLimit, side: order.Sell, editType: order.TrailingStopLimit},
			{name: "trailing stop limit buy edit naming its type", orderType: order.TrailingStopLimit, side: order.Buy, editType: order.TrailingStopLimit},
			{name: "trailing stop limit sell edit of its trigger too", orderType: order.TrailingStopLimit, side: order.Sell, trigger: 80500},
			{name: "trailing stop limit sell with an offset", orderType: order.TrailingStopLimit, side: order.Sell, price: -150, expPrice: -150},
			{name: "trailing stop limit buy with an offset", orderType: order.TrailingStopLimit, side: order.Buy, price: 150, expPrice: 150},
			{name: "trailing stop sell", orderType: order.TrailingStop, side: order.Sell, expPrice: 79900},
			{name: "stop limit sell", orderType: order.StopLimit, side: order.Sell, expPrice: 79900},
			{name: "take profit limit sell", orderType: order.TakeProfit | order.Limit, side: order.Sell, expPrice: 79900},
			{name: "limit buy", orderType: order.Limit, side: order.Buy, expPrice: 79900},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m, recorder := newModifyTestOrderManager(t, tc.orderType, tc.side)
				_, err := m.Modify(t.Context(), &order.Modify{Exchange: testExchange, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), OrderID: "trailing_order_id", Type: tc.editType, Amount: 2, Price: tc.price, TriggerPrice: tc.trigger})
				require.NoError(t, err, "Modify must not error")
				require.NotNil(t, recorder.received, "Modify must send the edit to the exchange")
				assert.Equal(t, 2.0, recorder.received.Amount, "Modify should send the edit's amount")
				assert.Equal(t, tc.expPrice, recorder.received.Price, "Modify should send the edit's price, or the stored price when it has none, except for an order whose limit trails")
			})
		}
	})

	t.Run("prices stored after an edit", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			orderType  order.Type
			side       order.Side
			editType   order.Type
			price      float64
			trigger    float64
			inPlace    bool       // whether the edit keeps the order's ID
			retyped    bool       // whether the reply names replyType rather than the edit's type
			replyType  order.Type // the type the reply names when retyped
			moved      float64    // where a read while the edit is in flight stores the limit, if anywhere
			movedType  order.Type // the type that read reports, if not the order's
			expPrice   float64
			expTrigger float64
			expType    order.Type // the type stored after the edit, checked when set
		}{
			{name: "trailing stop limit buy with an offset", orderType: order.TrailingStopLimit, side: order.Buy, price: 150, expPrice: 79900, expTrigger: 80000},
			{name: "trailing stop limit sell with an offset", orderType: order.TrailingStopLimit, side: order.Sell, price: -150, expPrice: 79900, expTrigger: 80000},
			{name: "trailing stop limit sell edit naming its type", orderType: order.TrailingStopLimit, side: order.Sell, editType: order.TrailingStopLimit, price: 150, expPrice: 79900, expTrigger: 80000},
			{name: "trailing stop limit sell with an offset and a trigger price", orderType: order.TrailingStopLimit, side: order.Sell, price: 150, trigger: 80500, expPrice: 79900, expTrigger: 80500},
			{name: "trailing stop sell with a price", orderType: order.TrailingStop, side: order.Sell, price: 79800, expPrice: 79800, expTrigger: 80000},
			{name: "stop limit sell with a price and a trigger price", orderType: order.StopLimit, side: order.Sell, price: 79800, trigger: 80500, expPrice: 79800, expTrigger: 80500},
			{name: "take profit limit sell with a price", orderType: order.TakeProfit | order.Limit, side: order.Sell, price: 80100, expPrice: 80100, expTrigger: 80000},
			{name: "limit buy with a price", orderType: order.Limit, side: order.Buy, price: 80100, expPrice: 80100, expTrigger: 80000},
			{name: "limit buy edit naming trailing stop limit", orderType: order.Limit, side: order.Buy, editType: order.TrailingStopLimit, price: 80100, expPrice: 80100, expTrigger: 80000},
			{name: "trailing stop limit sell replaced by a stop limit", orderType: order.TrailingStopLimit, side: order.Sell, editType: order.StopLimit, price: 80100, expPrice: 80100, expTrigger: 80000, expType: order.StopLimit},
			{name: "trailing stop limit buy amended in place with an offset", orderType: order.TrailingStopLimit, side: order.Buy, price: 150, inPlace: true, expPrice: 79900, expTrigger: 80000},
			{name: "trailing stop limit sell whose limit moves while an offset edit is in flight", orderType: order.TrailingStopLimit, side: order.Sell, price: 150, moved: 80300, expPrice: 80300, expTrigger: 80000},
			{name: "order of unknown type read as a trailing stop limit while an offset edit is in flight", side: order.Sell, price: 150, moved: 80300, movedType: order.TrailingStopLimit, expPrice: 80300, expTrigger: 80000, expType: order.TrailingStopLimit},
			{name: "order of unknown type read as a trailing stop limit at its price while an offset amendment is in flight", side: order.Buy, price: 150, inPlace: true, moved: 79900, movedType: order.TrailingStopLimit, expPrice: 79900, expTrigger: 80000, expType: order.TrailingStopLimit},
			{name: "trailing stop limit buy read as a limit while an edit is in flight", orderType: order.TrailingStopLimit, side: order.Buy, price: 80100, moved: 79950, movedType: order.Limit, expPrice: 80100, expTrigger: 80000, expType: order.Limit},
			{name: "trailing stop limit sell edit naming another type, replied to without a type", orderType: order.TrailingStopLimit, side: order.Sell, editType: order.StopLimit, retyped: true, price: 150, expPrice: 79900, expTrigger: 80000, expType: order.TrailingStopLimit},
			{name: "trailing stop limit sell edit naming no type, replaced by a stop limit", orderType: order.TrailingStopLimit, side: order.Sell, retyped: true, replyType: order.StopLimit, price: 80100, expPrice: 80100, expTrigger: 80000, expType: order.StopLimit},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m, recorder := newModifyTestOrderManager(t, tc.orderType, tc.side)
				recorder.inPlace, recorder.retyped, recorder.replyType = tc.inPlace, tc.retyped, tc.replyType
				if tc.moved != 0 {
					recorder.during = func() {
						assert.NoError(t, m.UpdateExistingOrder(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), OrderID: "trailing_order_id", Type: cmp.Or(tc.movedType, tc.orderType), Side: tc.side, Price: tc.moved}), "UpdateExistingOrder should store the read made while the edit is in flight")
					}
				}
				id := "modified_order_id"
				if tc.inPlace {
					id = "trailing_order_id"
				}
				resp, err := m.Modify(t.Context(), &order.Modify{Exchange: testExchange, AssetType: asset.Spot, Pair: currency.NewBTCUSD(), OrderID: "trailing_order_id", Type: tc.editType, Amount: 2, Price: tc.price, TriggerPrice: tc.trigger})
				require.NoError(t, err, "Modify must not error")
				require.Equal(t, id, resp.OrderID, "Modify must return the edited order's ID")
				stored, err := m.GetByExchangeAndID(testExchange, id)
				require.NoError(t, err, "GetByExchangeAndID must not error")
				assert.Equal(t, 2.0, stored.Amount, "Modify should store the edit's amount")
				assert.Equal(t, tc.expPrice, stored.Price, "Modify should store the edit's price, except as a trailing stop limit's, which is an offset")
				assert.Equal(t, tc.expTrigger, stored.TriggerPrice, "Modify should store the edit's trigger price")
				if tc.expType != order.UnknownType {
					assert.Equal(t, tc.expType, stored.Type, "Modify should store the type of the order the edit leaves")
				}
			})
		}
	})

	pair := currency.Pair{
		Base:  currency.NewCode("XXXXX"),
		Quote: currency.NewCode("YYYYY"),
	}
	f := func(mod order.Modify, expectError bool, price, amount float64) {
		t.Helper()

		m := OrdersSetup(t)
		err := m.orderStore.add(&order.Detail{
			Exchange:  testExchange,
			AssetType: asset.Spot,
			Pair:      pair,
			OrderID:   "fake_order_id",
			Price:     8,
			Amount:    128,
		})
		if err != nil {
			t.Error(err)
		}

		resp, err := m.Modify(t.Context(), &mod)
		if expectError {
			if err == nil {
				t.Fatal("Expected error")
			}
			return
		} else if err != nil {
			t.Fatal(err)
		}

		if resp.OrderID != "modified_order_id" {
			t.Errorf("have \"%s\", want \"modified_order_id\"", resp.OrderID)
		}

		det, err := m.orderStore.getByExchangeAndID(testExchange, resp.OrderID)
		if err != nil {
			t.Fatal(err)
		}
		if det.OrderID != resp.OrderID || det.Price != price || det.Amount != amount {
			t.Errorf(
				"have (%s,%f,%f), want (%s,%f,%f)",
				det.OrderID, det.Price, det.Amount,
				resp.OrderID, price, amount,
			)
		}
	}

	model := order.Modify{
		// These fields identify the order.
		Exchange:  testExchange,
		AssetType: asset.Spot,
		Pair:      pair,
		OrderID:   "fake_order_id",
		// These fields modify the order.
		Price:  0,
		Amount: 0,
	}

	// [1] Test if nonexistent order returns an error.
	one := model
	one.OrderID = "nonexistent_order_id"
	f(one, true, 0, 0)

	// [2] Test if price of 0 is ignored.
	two := model
	two.Price = 0
	two.Amount = 256
	f(two, false, 8, 256)

	// [3] Test if amount of 0 is ignored.
	three := model
	three.Price = 16
	three.Amount = 0
	f(three, false, 16, 128)

	// [4] Test if both fields work together.
	four := model
	four.Price = 16
	four.Amount = 256
	f(four, false, 16, 256)

	// [5] Test if both fields missing modifies anything but the ID.
	five := model
	five.Price = 0
	five.Amount = 0
	f(five, false, 8, 128)
}

func TestProcessOrders(t *testing.T) {
	var wg sync.WaitGroup
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	fakeExchange := &orderLookupExchange{IBotExchange: exch}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	m, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{})
	assert.NoError(t, err)

	m.started.Store(true)
	pairs := currency.Pairs{
		currency.Pair{Base: currency.BTC, Quote: currency.USD},
	}
	// Ensure processOrders() can run the REST calls to GetActiveOrders
	// and to GetOrders
	exch.GetBase().API = exchange.API{
		AuthenticatedSupport:          true,
		AuthenticatedWebsocketSupport: false,
	}
	exch.GetBase().Features = exchange.Features{
		Supports: exchange.FeaturesSupported{
			REST: true,
			RESTCapabilities: protocol.Features{
				GetOrder: true,
			},
		},
	}
	exch.GetBase().CurrencyPairs = currency.PairsManager{
		UseGlobalFormat: true,
		RequestFormat: &currency.PairFormat{
			Delimiter: "-",
			Uppercase: true,
		},
		ConfigFormat: &currency.PairFormat{
			Delimiter: "-",
			Uppercase: true,
		},
		Pairs: map[asset.Item]*currency.PairStore{
			asset.Spot: {
				AssetEnabled: true,
				Enabled:      pairs,
				Available:    pairs,
			},
			asset.Futures: {
				AssetEnabled: true,
				Enabled:      pairs,
				Available:    pairs,
			},
		},
	}
	exch.GetBase().Config = &config.Exchange{
		CurrencyPairs: &currency.PairsManager{
			UseGlobalFormat: true,
			RequestFormat: &currency.PairFormat{
				Delimiter: "-",
				Uppercase: true,
			},
			ConfigFormat: &currency.PairFormat{
				Delimiter: "-",
				Uppercase: true,
			},
			Pairs: map[asset.Item]*currency.PairStore{
				asset.Spot: {
					AssetEnabled: true,
					Enabled:      pairs,
					Available:    pairs,
				},
				asset.Futures: {
					AssetEnabled: true,
					Enabled:      pairs,
					Available:    pairs,
				},
			},
		},
	}

	orders := []order.Detail{
		{
			Exchange:    testExchange,
			Pair:        pairs[0],
			AssetType:   asset.Spot,
			Amount:      1.0,
			Side:        order.Buy,
			Status:      order.UnknownStatus,
			LastUpdated: time.Now().Add(-time.Hour),
			OrderID:     "Order1-unknown-to-active",
		},
		{
			Exchange:    testExchange,
			Pair:        pairs[0],
			AssetType:   asset.Spot,
			Amount:      1.0,
			Side:        order.Sell,
			Status:      order.Active,
			LastUpdated: time.Now().Add(-time.Hour),
			OrderID:     "Order2-active-to-inactive",
		},
		{
			Exchange:    testExchange,
			Pair:        pairs[0],
			AssetType:   asset.Spot,
			Amount:      2.0,
			Side:        order.Sell,
			Status:      order.UnknownStatus,
			LastUpdated: time.Now().Add(-time.Hour),
			OrderID:     "Order3-unknown-to-active",
		},
	}
	for i := range orders {
		if err = m.orderStore.add(&orders[i]); err != nil {
			t.Error(err)
		}
	}

	m.orderStore.futuresPositionController = futures.SetupPositionController()
	if err = m.orderStore.add(&order.Detail{
		Exchange:    testExchange,
		Pair:        pairs[0],
		AssetType:   asset.Futures,
		Amount:      2.0,
		Side:        order.Short,
		Status:      order.Open,
		LastUpdated: time.Now().Add(-time.Hour),
		OrderID:     "4",
		Date:        time.Now(),
	}); err != nil {
		t.Error(err)
	}

	m.processOrders(t.Context())

	// Order1 is not returned by exch.GetActiveOrders()
	// It will be fetched by exch.GetOrderInfo(), which will say it is active
	res, err := m.GetOrdersFiltered(&order.Filter{OrderID: "Order1-unknown-to-active"})
	if err != nil {
		t.Error(err)
	}
	if len(res) != 1 {
		t.Errorf("Expected 1 result, got: %d", len(res))
	}
	if res[0].Status != order.Active {
		t.Errorf("Order 1 should be active, but status is %s", res[0].Status)
	}

	// Order2 is not returned by exch.GetActiveOrders()
	// It will be fetched by exch.GetOrderInfo(), which will say it is cancelled
	res, err = m.GetOrdersFiltered(&order.Filter{OrderID: "Order2-active-to-inactive"})
	if err != nil {
		t.Error(err)
	}
	if len(res) != 1 {
		t.Errorf("Expected 1 result, got: %d", len(res))
	}
	if res[0].Status != order.Cancelled {
		t.Errorf("Order 2 should be cancelled, but status is %s", res[0].Status)
	}

	// Order3 is returned by exch.GetActiveOrders(), which will say it is active
	res, err = m.GetOrdersFiltered(&order.Filter{OrderID: "Order3-unknown-to-active"})
	if err != nil {
		t.Error(err)
	}
	if len(res) != 1 {
		t.Errorf("Expected 1 result, got: %d", len(res))
	}
	if res[0].Status != order.Active {
		t.Errorf("Order 3 should be active, but status is %s", res[0].Status)
	}

	// Order 4 is a futures order exch.GetActiveOrders() leaves out
	assert.NotContains(t, fakeExchange.lookedUp(), "4", "processOrders should not look up a futures order the exchange no longer lists as open")
}

func TestGetOrdersFiltered(t *testing.T) {
	m := OrdersSetup(t)
	_, err := m.GetOrdersFiltered(nil)
	if err == nil {
		t.Error("Expected error from nil filter")
	}
	orders := []order.Detail{
		{
			Exchange: testExchange,
			OrderID:  "Test1",
		},
		{
			Exchange: testExchange,
			OrderID:  "Test2",
		},
	}
	for i := range orders {
		if err = m.orderStore.add(&orders[i]); err != nil {
			t.Error(err)
		}
	}
	res, err := m.GetOrdersFiltered(&order.Filter{OrderID: "Test2"})
	if err != nil {
		t.Error(err)
	}
	if len(res) != 1 {
		t.Errorf("Expected 1 result, got: %d", len(res))
	}
}

func TestGetFilteredOrders(t *testing.T) {
	m := OrdersSetup(t)

	_, err := m.orderStore.getFilteredOrders(nil)
	if err == nil {
		t.Error("Error expected when Filter is nil")
	}

	orders := []order.Detail{
		{
			Exchange: testExchange,
			OrderID:  "Test1",
		},
		{
			Exchange: testExchange,
			OrderID:  "Test2",
		},
	}
	for i := range orders {
		if err = m.orderStore.add(&orders[i]); err != nil {
			t.Error(err)
		}
	}
	res, err := m.orderStore.getFilteredOrders(&order.Filter{OrderID: "Test1"})
	if err != nil {
		t.Error(err)
	}
	if len(res) != 1 {
		t.Errorf("Expected 1 result, got: %d", len(res))
	}
}

func TestGetOrdersActive(t *testing.T) {
	m := OrdersSetup(t)
	var err error
	orders := []order.Detail{
		{
			Exchange: testExchange,
			Amount:   1.0,
			Side:     order.Buy,
			Status:   order.Cancelled,
			OrderID:  "Test1",
		},
		{
			Exchange: testExchange,
			Amount:   1.0,
			Side:     order.Sell,
			Status:   order.Active,
			OrderID:  "Test2",
		},
	}
	for i := range orders {
		if err = m.orderStore.add(&orders[i]); err != nil {
			t.Error(err)
		}
	}
	res, err := m.GetOrdersActive(nil)
	if err != nil {
		t.Error(err)
	}
	if len(res) != 1 {
		t.Errorf("TestGetOrdersActive - Expected 1 result, got: %d", len(res))
	}
	res, err = m.GetOrdersActive(&order.Filter{Side: order.Sell})
	if err != nil {
		t.Error(err)
	}
	if len(res) != 1 {
		t.Errorf("TestGetOrdersActive - Expected 1 result, got: %d", len(res))
	}
	res, err = m.GetOrdersActive(&order.Filter{Side: order.Buy})
	if err != nil {
		t.Error(err)
	}
	if len(res) != 0 {
		t.Errorf("TestGetOrdersActive - Expected 0 results, got: %d", len(res))
	}
}

func TestProcessMatchingOrders(t *testing.T) {
	// OrdersSetup below can make the first load of the test config, which can set the global database path, so this test
	// is serial, and so is the futures case, as tparallel would otherwise ask this test to be parallel
	t.Run("futures orders looked up only when their status is unknown", func(t *testing.T) {
		m := newOrderStoreTestManager(t)
		exch, err := m.orderStore.exchangeManager.GetExchangeByName(testExchange)
		require.NoError(t, err, "GetExchangeByName must not error")
		f := &orderLookupExchange{IBotExchange: exch}
		stale := time.Now().Add(-time.Hour)
		assets := asset.Supported()
		statuses := []order.Status{order.New, order.Open, order.PartiallyFilled, order.UnknownStatus}
		orders := make([]order.Detail, 0, len(assets)*len(statuses))
		var exp []string
		for _, a := range assets {
			for _, s := range statuses {
				id := a.String() + " " + s.String()
				orders = append(orders, order.Detail{Exchange: testExchange, OrderID: id, Pair: btcusdPair, AssetType: a, Status: s, LastUpdated: stale})
				if !a.IsFutures() || s == order.UnknownStatus {
					exp = append(exp, id)
				}
			}
		}
		m.processMatchingOrders(t.Context(), f, orders, nil)
		assert.Equal(t, exp, f.lookedUp(), "processMatchingOrders should look up futures orders of unknown status alone, and every other asset's orders")
	})

	m := OrdersSetup(t)
	exch, err := m.orderStore.exchangeManager.GetExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	orders := []order.Detail{
		{
			Exchange:    testExchange,
			OrderID:     "Test2",
			LastUpdated: time.Now(),
		},
		{
			Exchange:    testExchange,
			OrderID:     "Test4",
			LastUpdated: time.Now().Add(-time.Hour),
		},
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go m.processMatchingOrders(t.Context(), exch, orders, &wg)
	wg.Wait()
	res, err := m.GetOrdersFiltered(&order.Filter{Exchange: testExchange})
	if err != nil {
		t.Error(err)
	}
	if len(res) != 1 {
		t.Errorf("Expected 1 result, got: %d", len(res))
	}
	if res[0].OrderID != "Test4" {
		t.Error("Order Test4 should have been fetched and updated")
	}
}

// orderLookupExchange records the orders the order manager looks up, answering as omfExchange does
type orderLookupExchange struct {
	omfExchange
	mu      sync.Mutex
	lookups []string
}

func (f *orderLookupExchange) GetOrderInfo(ctx context.Context, orderID string, pair currency.Pair, assetType asset.Item) (*order.Detail, error) {
	f.mu.Lock()
	f.lookups = append(f.lookups, orderID)
	f.mu.Unlock()
	return f.omfExchange.GetOrderInfo(ctx, orderID, pair, assetType)
}

// lookedUp returns the IDs of the orders looked up so far
func (f *orderLookupExchange) lookedUp() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.lookups)
}

func TestFetchAndUpdateExchangeOrder(t *testing.T) {
	m := OrdersSetup(t)
	exch, err := m.orderStore.exchangeManager.GetExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	err = m.FetchAndUpdateExchangeOrder(t.Context(), exch, nil, asset.Spot)
	if err == nil {
		t.Error("Error expected when order is nil")
	}
	o := &order.Detail{
		Exchange: testExchange,
		Amount:   1.0,
		Side:     order.Sell,
		Status:   order.Active,
		OrderID:  "Test",
	}
	err = m.FetchAndUpdateExchangeOrder(t.Context(), exch, o, asset.Spot)
	if err != nil {
		t.Error(err)
	}
	if o.Status != order.Active {
		t.Error("Order should be active")
	}
	res, err := m.GetOrdersFiltered(&order.Filter{Exchange: testExchange})
	if err != nil {
		t.Error(err)
	}
	if len(res) != 1 {
		t.Errorf("Expected 1 result, got: %d", len(res))
	}

	o.Status = order.PartiallyCancelled
	err = m.FetchAndUpdateExchangeOrder(t.Context(), exch, o, asset.Spot)
	if err != nil {
		t.Error(err)
	}
	res, err = m.GetOrdersFiltered(&order.Filter{Exchange: testExchange})
	if err != nil {
		t.Error(err)
	}
	if len(res) != 1 {
		t.Errorf("Expected 1 result, got: %d", len(res))
	}
}

func TestGetActiveOrders(t *testing.T) {
	m := OrdersSetup(t)
	var err error
	orders := []order.Detail{
		{
			Exchange: testExchange,
			Amount:   1.0,
			Side:     order.Buy,
			Status:   order.Cancelled,
			OrderID:  "Test1",
		},
		{
			Exchange: testExchange,
			Amount:   1.0,
			Side:     order.Sell,
			Status:   order.Active,
			OrderID:  "Test2",
		},
	}
	for i := range orders {
		if err = m.orderStore.add(&orders[i]); err != nil {
			t.Error(err)
		}
	}
	res := m.orderStore.getActiveOrders(nil)
	if len(res) != 1 {
		t.Errorf("Test_getActiveOrders - Expected 1 result, got: %d", len(res))
	}
	res = m.orderStore.getActiveOrders(&order.Filter{Side: order.Sell})
	if len(res) != 1 {
		t.Errorf("Test_getActiveOrders - Expected 1 result, got: %d", len(res))
	}
	res = m.orderStore.getActiveOrders(&order.Filter{Side: order.Buy})
	if len(res) != 0 {
		t.Errorf("Test_getActiveOrders - Expected 0 results, got: %d", len(res))
	}
}

func TestGetFuturesPositionsForExchange(t *testing.T) {
	t.Parallel()
	o := &OrderManager{}
	cp := currency.NewBTCUSDT()
	_, err := o.GetFuturesPositionsForExchange("test", asset.Spot, cp)
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	o.started.Store(true)
	o.orderStore.futuresPositionController = futures.SetupPositionController()
	_, err = o.GetFuturesPositionsForExchange("test", asset.Spot, cp)
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	_, err = o.GetFuturesPositionsForExchange("test", asset.Futures, cp)
	assert.ErrorIs(t, err, futures.ErrPositionNotFound)

	err = o.orderStore.futuresPositionController.TrackNewOrder(&order.Detail{
		OrderID:   "test",
		Date:      time.Now(),
		Exchange:  "test",
		AssetType: asset.Futures,
		Pair:      cp,
		Side:      order.Buy,
		Amount:    1,
		Price:     1,
	})
	assert.NoError(t, err)

	resp, err := o.GetFuturesPositionsForExchange("test", asset.Futures, cp)
	assert.NoError(t, err)

	if len(resp) != 1 {
		t.Error("expected 1 position")
	}

	o = nil
	_, err = o.GetFuturesPositionsForExchange("test", asset.Futures, cp)
	assert.ErrorIs(t, err, ErrNilSubsystem)
}

func TestClearFuturesPositionsForExchange(t *testing.T) {
	t.Parallel()
	o := &OrderManager{}
	cp := currency.NewBTCUSDT()
	err := o.ClearFuturesTracking("test", asset.Spot, cp)
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	o.started.Store(true)
	o.orderStore.futuresPositionController = futures.SetupPositionController()
	err = o.ClearFuturesTracking("test", asset.Spot, cp)
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	err = o.ClearFuturesTracking("test", asset.Futures, cp)
	assert.ErrorIs(t, err, futures.ErrPositionNotFound)

	err = o.orderStore.futuresPositionController.TrackNewOrder(&order.Detail{
		OrderID:   "test",
		Date:      time.Now(),
		Exchange:  "test",
		AssetType: asset.Futures,
		Pair:      cp,
		Side:      order.Buy,
		Amount:    1,
		Price:     1,
	})
	assert.NoError(t, err)

	err = o.ClearFuturesTracking("test", asset.Futures, cp)
	assert.NoError(t, err)

	resp, err := o.GetFuturesPositionsForExchange("test", asset.Futures, cp)
	assert.NoError(t, err)

	if len(resp) != 0 {
		t.Errorf("expected no position, received '%v'", len(resp))
	}

	o = nil
	err = o.ClearFuturesTracking("test", asset.Futures, cp)
	assert.ErrorIs(t, err, ErrNilSubsystem)
}

func TestUpdateOpenPositionUnrealisedPNL(t *testing.T) {
	t.Parallel()
	o := &OrderManager{}
	cp := currency.NewBTCUSDT()
	_, err := o.UpdateOpenPositionUnrealisedPNL("test", asset.Spot, cp, 1, time.Now())
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	o.started.Store(true)
	o.orderStore.futuresPositionController = futures.SetupPositionController()
	_, err = o.UpdateOpenPositionUnrealisedPNL("test", asset.Spot, cp, 1, time.Now())
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	_, err = o.UpdateOpenPositionUnrealisedPNL("test", asset.Futures, cp, 1, time.Now())
	assert.ErrorIs(t, err, futures.ErrPositionNotFound)

	err = o.orderStore.futuresPositionController.TrackNewOrder(&order.Detail{
		OrderID:   "test",
		Date:      time.Now(),
		Exchange:  "test",
		AssetType: asset.Futures,
		Pair:      cp,
		Side:      order.Buy,
		Amount:    1,
		Price:     1,
	})
	assert.NoError(t, err)

	unrealised, err := o.UpdateOpenPositionUnrealisedPNL("test", asset.Futures, cp, 2, time.Now())
	assert.NoError(t, err)

	if !unrealised.Equal(decimal.NewFromInt(1)) {
		t.Errorf("received '%v', expected '%v'", unrealised, 1)
	}

	o = nil
	_, err = o.UpdateOpenPositionUnrealisedPNL("test", asset.Spot, cp, 1, time.Now())
	assert.ErrorIs(t, err, ErrNilSubsystem)
}

func TestSubmitFakeOrder(t *testing.T) {
	t.Parallel()
	o := &OrderManager{}
	resp := &order.SubmitResponse{}
	_, err := o.SubmitFakeOrder(nil, resp, false)
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	o.started.Store(true)
	_, err = o.SubmitFakeOrder(nil, resp, false)
	assert.ErrorIs(t, err, errNilOrder)

	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	err = em.Add(exch)
	require.NoError(t, err)

	o.orderStore.exchangeManager = em

	ord := &order.Submit{}
	_, err = o.SubmitFakeOrder(ord, resp, false)
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	ord.Exchange = testExchange
	ord.AssetType = asset.Spot
	ord.Pair = currency.NewPair(currency.BTC, currency.DOGE)
	ord.Side = order.Buy
	ord.Type = order.Market
	ord.Amount = 1337

	resp, err = ord.DeriveSubmitResponse("1234")
	if err != nil {
		t.Fatal(err)
	}

	resp.Status = order.Filled
	o.orderStore.commsManager = &CommunicationManager{}
	o.orderStore.Orders = make(map[string][]*order.Detail)
	_, err = o.SubmitFakeOrder(ord, resp, false)
	assert.NoError(t, err)
}

func TestGetOrdersSnapshot(t *testing.T) {
	t.Parallel()
	o := &OrderManager{}
	o.GetOrdersSnapshot(order.AnyStatus)
	o.started.Store(true)
	o.orderStore.Orders = make(map[string][]*order.Detail)
	o.orderStore.Orders[testExchange] = []*order.Detail{
		{
			Status: order.Open,
		},
	}
	snap := o.GetOrdersSnapshot(order.Open)
	if len(snap) != 1 {
		t.Error("expected 1")
	}
	snap = o.GetOrdersSnapshot(order.Closed)
	if len(snap) != 0 {
		t.Error("expected 0")
	}

	held := []order.Detail{
		{Exchange: testExchange, OrderID: "o-1", Status: order.Filled},
		{Exchange: testExchange, OrderID: "o-2", Status: order.Open},
		{Exchange: testExchange, OrderID: "o-3", Status: order.Open},
		{Exchange: testExchange, OrderID: "o-4", Status: order.UnknownStatus},
		{Exchange: "another", OrderID: "o-2", Status: order.Open},
	}
	for status, exp := range map[order.Status][]order.Detail{order.Filled: held[:1], order.Open: {held[1], held[2], held[4]}, order.AnyStatus: held, order.UnknownStatus: held} {
		t.Run("status "+status.String()+" of two exchanges' orders", func(t *testing.T) {
			t.Parallel()
			m := newOrderStoreTestManager(t)
			m.orderStore.Orders = make(map[string][]*order.Detail)
			for i := range held {
				name := strings.ToLower(held[i].Exchange)
				m.orderStore.Orders[name] = append(m.orderStore.Orders[name], held[i].CopyToPointer())
			}
			assert.ElementsMatch(t, exp, m.GetOrdersSnapshot(status), "GetOrdersSnapshot should return each order once")
		})
	}

	t.Run("holds the store's lock", func(t *testing.T) {
		t.Parallel()
		m := newOrderStoreTestManager(t)
		stored := &order.Detail{Exchange: testExchange, OrderID: "o-1", Pair: btcusdPair, AssetType: asset.Spot, Side: order.Buy, Status: order.Open, Trades: []order.TradeHistory{{TID: "t-1", Amount: 1}}}
		require.NoError(t, m.orderStore.add(stored), "add must not error")
		m.orderStore.m.Lock()
		snapshots := make(chan []order.Detail, 1)
		go func() { snapshots <- m.GetOrdersSnapshot(order.AnyStatus) }()
		assert.Never(t, func() bool { return len(snapshots) != 0 }, 50*time.Millisecond, 5*time.Millisecond, "GetOrdersSnapshot should wait for a write to the store")
		// A snapshot taken under the lock returns this write, and the race detector reports one taken without it, whichever
		// runs first
		stored.Status = order.Filled
		m.orderStore.m.Unlock()
		var snapshot []order.Detail
		select {
		case snapshot = <-snapshots:
		case <-time.After(time.Minute):
			// A run stalled past the first wait still finds the snapshot within the second
			select {
			case snapshot = <-snapshots:
			case <-time.After(time.Minute):
				require.FailNow(t, "GetOrdersSnapshot must return once the store is unlocked")
			}
		}
		require.Len(t, snapshot, 1, "GetOrdersSnapshot must return the stored order")
		assert.Equal(t, order.Filled, snapshot[0].Status, "GetOrdersSnapshot should return the stored order as the write made under the lock left it")
		snapshot[0].Trades[0].Amount = 99
		assert.Equal(t, 1.0, stored.Trades[0].Amount, "GetOrdersSnapshot should not share a stored order's trades")
	})
}

func TestUpdateExisting(t *testing.T) {
	t.Parallel()
	s := &store{}
	s.Orders = make(map[string][]*order.Detail)
	err := s.updateExisting(nil)
	assert.ErrorIs(t, err, errNilOrder)

	od := &order.Detail{Exchange: testExchange}
	err = s.updateExisting(od)
	assert.ErrorIs(t, err, ErrExchangeNotFound)

	s.Orders[strings.ToLower(testExchange)] = nil
	err = s.updateExisting(od)
	assert.ErrorIs(t, err, ErrOrderNotFound)

	od.Exchange = testExchange
	od.AssetType = asset.Futures
	od.OrderID = "123"
	od.Pair = currency.NewBTCUSDT()
	od.Side = order.Buy
	od.Type = order.Market
	od.Date = time.Now()
	od.Amount = 1337
	s.Orders[strings.ToLower(testExchange)] = []*order.Detail{
		od,
	}
	s.futuresPositionController = futures.SetupPositionController()
	err = s.futuresPositionController.TrackNewOrder(od)
	assert.NoError(t, err)

	err = s.updateExisting(od)
	assert.NoError(t, err)

	pos, err := s.futuresPositionController.GetPositionsForExchange(testExchange, asset.Futures, od.Pair)
	assert.NoError(t, err)

	if len(pos) != 1 {
		t.Error("expected 1")
	}
}

// TestStoreFuturesOrdersKeepExchangeName pins that futures orders stay matched by their exchange's name once they are
// tracked as positions, as the order store's filters, such as RPC GetManagedOrders', match orders by that name
func TestStoreFuturesOrdersKeepExchangeName(t *testing.T) {
	t.Parallel()
	m := newOrderStoreTestManager(t)
	newOrder := func(id string) *order.Detail {
		return &order.Detail{
			Exchange:  testExchange,
			AssetType: asset.Futures,
			Pair:      currency.NewBTCUSDT(),
			OrderID:   id,
			Side:      order.Buy,
			Type:      order.Limit,
			Status:    order.Open,
			Amount:    1,
			Price:     1,
			Date:      time.Now(),
		}
	}
	require.NoError(t, m.orderStore.add(newOrder("added")), "add must not error")
	_, err := m.orderStore.upsert(newOrder("upserted"))
	require.NoError(t, err, "upsert must not error")
	require.NoError(t, m.orderStore.updateExisting(newOrder("added")), "updateExisting must not error")
	require.NoError(t, m.orderStore.modifyExisting("upserted", &order.ModifyResponse{Exchange: testExchange, OrderID: "upserted", Amount: 2}), "modifyExisting must not error")

	active := m.orderStore.getActiveOrders(&order.Filter{Exchange: testExchange})
	ids := make([]string, len(active))
	for i := range active {
		ids[i] = active[i].OrderID
		assert.Equal(t, testExchange, active[i].Exchange, "a tracked futures order should keep its exchange's name")
	}
	assert.ElementsMatch(t, []string{"added", "upserted"}, ids, "the active futures orders should be matched by their exchange's name")
}

func TestOrderManagerExists(t *testing.T) {
	t.Parallel()
	o := &OrderManager{}
	if o.Exists(nil) {
		t.Error("expected false")
	}
	o.started.Store(true)
	if o.Exists(nil) {
		t.Error("expected false")
	}

	o = nil
	if o.Exists(nil) {
		t.Error("expected false")
	}
}

func TestOrderManagerAdd(t *testing.T) {
	t.Parallel()
	o := &OrderManager{}
	err := o.Add(nil)
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	o.started.Store(true)
	err = o.Add(nil)
	assert.ErrorIs(t, err, errNilOrder)

	o = nil
	err = o.Add(nil)
	assert.ErrorIs(t, err, ErrNilSubsystem)
}

func TestGetAllOpenFuturesPositions(t *testing.T) {
	t.Parallel()
	wg := &sync.WaitGroup{}
	o, err := SetupOrderManager(NewExchangeManager(), &CommunicationManager{}, wg, &config.OrderManager{FuturesTrackingSeekDuration: time.Hour})
	assert.NoError(t, err)

	o.started.Store(false)
	_, err = o.GetAllOpenFuturesPositions()
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	o.started.Store(true)
	o.activelyTrackFuturesPositions = true
	o.orderStore.futuresPositionController = futures.SetupPositionController()
	_, err = o.GetAllOpenFuturesPositions()
	assert.ErrorIs(t, err, futures.ErrNoPositionsFound)

	o = nil
	_, err = o.GetAllOpenFuturesPositions()
	assert.ErrorIs(t, err, ErrNilSubsystem)
}

func TestGetOpenFuturesPosition(t *testing.T) {
	t.Parallel()
	wg := &sync.WaitGroup{}
	o, err := SetupOrderManager(NewExchangeManager(), &CommunicationManager{}, wg, &config.OrderManager{FuturesTrackingSeekDuration: time.Hour})
	assert.NoError(t, err)

	o.started.Store(false)
	cp := currency.NewPair(currency.BTC, currency.PERP)
	_, err = o.GetOpenFuturesPosition(testExchange, asset.Spot, cp)
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	o.started.Store(true)
	_, err = o.GetOpenFuturesPosition(testExchange, asset.Spot, cp)
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true
	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Futures] = &currency.PairStore{
		AssetEnabled:  true,
		RequestFormat: &currency.PairFormat{Delimiter: "-"},
		ConfigFormat:  &currency.PairFormat{Delimiter: "-"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	}
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp},
		Enabled:       currency.Pairs{cp},
	}
	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	o, err = SetupOrderManager(em, &CommunicationManager{}, wg, &config.OrderManager{
		Enabled:                       true,
		FuturesTrackingSeekDuration:   time.Hour,
		Verbose:                       true,
		ActivelyTrackFuturesPositions: true,
	})
	assert.NoError(t, err)

	o.started.Store(true)

	_, err = o.GetOpenFuturesPosition(testExchange, asset.Spot, cp)
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	_, err = o.GetOpenFuturesPosition(testExchange, asset.Futures, cp)
	assert.ErrorIs(t, err, futures.ErrPositionNotFound)

	err = o.orderStore.futuresPositionController.TrackNewOrder(&order.Detail{
		AssetType: asset.Futures,
		OrderID:   "123",
		Pair:      cp,
		Side:      order.Buy,
		Type:      order.Market,
		Date:      time.Now(),
		Amount:    1337,
		Exchange:  testExchange,
	})
	assert.NoError(t, err)

	_, err = o.GetOpenFuturesPosition(testExchange, asset.Futures, cp)
	assert.NoError(t, err)

	o = nil
	_, err = o.GetOpenFuturesPosition(testExchange, asset.Spot, cp)
	assert.ErrorIs(t, err, ErrNilSubsystem)
}

func TestProcessFuturesPositions(t *testing.T) {
	t.Parallel()
	o := &OrderManager{}
	err := o.processFuturesPositions(t.Context(), nil, nil)
	assert.ErrorIs(t, err, errFuturesTrackingDisabled)

	em := NewExchangeManager()
	exch, err := em.NewExchangeByName("binance")
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	b := exch.GetBase()
	b.Name = fakeExchangeName
	b.Enabled = true

	cp, err := currency.NewPairFromString("btc-perp")
	if err != nil {
		t.Fatal(err)
	}
	cp2, err := currency.NewPairFromString("btc-usd")
	if err != nil {
		t.Fatal(err)
	}

	b.CurrencyPairs.Pairs = make(map[asset.Item]*currency.PairStore)
	b.CurrencyPairs.Pairs[asset.Futures] = &currency.PairStore{
		AssetEnabled:  true,
		RequestFormat: &currency.PairFormat{Delimiter: "-"},
		ConfigFormat:  &currency.PairFormat{Delimiter: "-"},
		Available:     currency.Pairs{cp, cp2},
		Enabled:       currency.Pairs{cp, cp2},
	}
	b.CurrencyPairs.Pairs[asset.Spot] = &currency.PairStore{
		AssetEnabled:  true,
		ConfigFormat:  &currency.PairFormat{Delimiter: "/"},
		RequestFormat: &currency.PairFormat{Delimiter: "/"},
		Available:     currency.Pairs{cp, cp2},
		Enabled:       currency.Pairs{cp, cp2},
	}
	fakeExchange := fExchange{
		IBotExchange: exch,
	}
	err = em.Add(fakeExchange)
	require.NoError(t, err)

	var wg sync.WaitGroup
	o, err = SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{ActivelyTrackFuturesPositions: true, FuturesTrackingSeekDuration: time.Hour})
	assert.NoError(t, err)

	o.started.Store(true)

	err = o.processFuturesPositions(t.Context(), fakeExchange, nil)
	assert.ErrorIs(t, err, common.ErrNilPointer)

	position := &futures.PositionResponse{
		Asset:  asset.Spot,
		Pair:   cp,
		Orders: nil,
	}
	err = o.processFuturesPositions(t.Context(), fakeExchange, position)
	assert.ErrorIs(t, err, errNilOrder)

	od := &order.Detail{
		AssetType: asset.Spot,
		OrderID:   "123",
		Pair:      cp,
		Side:      order.Buy,
		Type:      order.Market,
		Date:      time.Now().Add(-time.Hour),
		Amount:    1337,
		Exchange:  b.Name,
	}
	position.Orders = []order.Detail{
		*od,
	}
	err = o.processFuturesPositions(t.Context(), fakeExchange, position)
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset)

	position.Orders[0].AssetType = asset.Futures
	position.Asset = asset.Futures
	err = o.processFuturesPositions(t.Context(), fakeExchange, position)
	assert.NoError(t, err)

	b.Features.Supports.FuturesCapabilities.FundingRates = true
	err = o.processFuturesPositions(t.Context(), fakeExchange, position)
	assert.NoError(t, err)
}

// TestGetByDetail tests orderstore.getByDetail
func TestGetByDetail(t *testing.T) {
	t.Parallel()
	m := OrdersSetup(t)
	assert.Nil(t, m.orderStore.getByDetail(nil), "Fetching a nil order should return nil")
	od := &order.Detail{
		Exchange:      testExchange,
		AssetType:     asset.Spot,
		OrderID:       "AdmiralHarold",
		ClientOrderID: "DuskyLeafMonkey",
	}
	id := &order.Detail{
		Exchange: od.Exchange,
		OrderID:  od.OrderID,
	}

	assert.Nil(t, m.orderStore.getByDetail(od), "Fetching a non-stored order should return nil")
	assert.NoError(t, m.orderStore.add(od), "Adding the details should not error")

	byOrig := m.orderStore.getByDetail(od)
	byID := m.orderStore.getByDetail(id)

	if assert.NotNil(t, byOrig, "Retrieve by orig pointer should find a record") {
		assert.NotSame(t, byOrig, od, "Retrieve by orig pointer should return a new pointer")
		assert.Equal(t, od.ClientOrderID, byOrig.ClientOrderID, "Retrieve by orig pointer should contain the correct ClientOrderID")
	}

	if assert.NotNil(t, byID, "Retrieve by new pointer should find a record") {
		assert.NotSame(t, byID, id, "Retrieve by new pointer should return a different new pointer than we passed in")
		assert.NotSame(t, byID, od, "Retrieve by new pointer should return a different new pointer than the original object")
		assert.Equal(t, od.ClientOrderID, byID.ClientOrderID, "Retrieve by id pointer should contain the correct ClientOrderID")
	}
}
