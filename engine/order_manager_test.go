package engine

import (
	"context"
	"errors"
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
	onLookup func(string, asset.Item)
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

var errCancelRefused = errors.New("cancel refused")

// cancelHookExchange runs a callback before returning the venue's cancellation result.
type cancelHookExchange struct {
	exchange.IBotExchange
	during func()
	err    error
}

func (e cancelHookExchange) CancelOrder(context.Context, *order.Cancel) error {
	e.during()
	return e.err
}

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
	if f.onLookup != nil {
		f.onLookup(orderID, assetType)
	}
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
	case "unlisted-futures":
		return &order.Detail{
			Exchange:  testExchange,
			OrderID:   orderID,
			AssetType: assetType,
			Pair:      pair,
			Date:      time.Now().Add(-time.Hour),
			Amount:    2,
			Side:      order.Short,
			Status:    order.Cancelled,
		}, nil
	case "futures-fill-only", "futures-fill-only-with-times":
		trades := []order.TradeHistory{{TID: "first", Amount: 7, Price: 60}, {TID: "second", Amount: 3, Price: 61}}
		if orderID == "futures-fill-only-with-times" {
			trades[0].Timestamp = time.Unix(1700000001, 1000).UTC()
			trades[1].Timestamp = time.Unix(1700000002, 2000).UTC()
		}
		return &order.Detail{
			Exchange: testExchange, OrderID: orderID, AssetType: assetType, Pair: pair, Side: order.Long,
			Trades: trades,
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

func TestStore_modifyOrder(t *testing.T) {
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
	wantEvents := []base.Event{{Type: orderEventType, Message: "Exchange " + testExchange + " accepted cancellation request for order ID=Unknown."}}
	// The cases share the order manager and run in order, as the second needs the order added after the first
	t.Run("order on an exchange the order manager holds no orders for", func(t *testing.T) {
		require.NoError(t, m.Cancel(t.Context(), unknown), "Cancel must not error for an accepted request to cancel an order it does not hold")
		assert.Equal(t, wantEvents, comms.events, "Cancel should report the cancel and no error")
	})

	o := &order.Detail{
		Exchange:    testExchange,
		OrderID:     "1337",
		Status:      order.New,
		LastUpdated: time.Now().Add(-time.Hour),
	}
	err = m.orderStore.add(o)
	if err != nil {
		t.Error(err)
	}

	t.Run("order the order manager does not hold beside one it does", func(t *testing.T) {
		comms.events = nil
		require.NoError(t, m.Cancel(t.Context(), unknown), "Cancel must not error for an accepted request to cancel an order it does not hold")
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
	beforeCancel := time.Now()
	err = m.Cancel(t.Context(), cancel)
	assert.NoError(t, err)
	assert.False(t, o.LastUpdated.Before(beforeCancel), "an accepted cancellation request should stamp the order's update time")
	assert.Equal(t, order.Cancelling, o.Status, "the cancel acknowledgement should leave the order cancelling")
	closeTime := beforeCancel.Add(-30 * time.Millisecond)
	require.NoError(t, m.orderStore.updateExisting(&order.Detail{Exchange: testExchange, OrderID: "1337", Status: order.Cancelled, CloseTime: closeTime, LastUpdated: closeTime}), "older exchange confirmation must enrich the cancelling order")
	assert.Equal(t, closeTime, o.CloseTime, "exchange confirmation should preserve its close time despite the newer local stamp")

	if o.Status != order.Cancelled {
		t.Error("Failed to cancel")
	}
	assert.Equal(t, []base.Event{{Type: orderEventType, Message: "Exchange " + testExchange + " accepted cancellation request for order ID=1337."}}, comms.events, "Cancel should report the held order's cancellation acknowledgement")

	date := time.Now().Add(-time.Hour)
	t.Run("the venue's report sets an acknowledged cancel's status", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			stored order.Detail
		}{
			{name: "unfilled spot market buy", stored: order.Detail{AssetType: asset.Spot, Type: order.Market, Side: order.Buy, Amount: 2, RemainingAmount: 2, Price: 61000, Status: order.Open}},
			{name: "partly filled hidden spot market sell with a fee", stored: order.Detail{
				AssetType: asset.Spot, Type: order.Market, Side: order.Sell, HiddenOrder: true, Amount: 0.3, ExecutedAmount: 0.1, RemainingAmount: 0.2,
				ExecutedQuoteAmount: 6100.37, AverageExecutedPrice: 61003.6, Price: 61000, Fee: 0.03, FeeAsset: currency.NewCode("GT"), Status: order.PartiallyFilled,
				Trades: []order.TradeHistory{{TID: "fill-1", Price: 61003.6, Amount: 0.1, Fee: 0.01, Side: order.Sell, Timestamp: date}},
			}},
			{name: "perpetual limit short", stored: order.Detail{AssetType: asset.PerpetualContract, Type: order.Limit, Side: order.Short, Amount: 2, RemainingAmount: 2, Price: 61000, Status: order.Open}},
			{name: "spot stop limit buy the venue already reported pending cancel", stored: order.Detail{AssetType: asset.Spot, Type: order.StopLimit, Side: order.Buy, Amount: 2, RemainingAmount: 2, Price: 61000, TriggerPrice: 60500, Status: order.PendingCancel}},
			{name: "pending spot market buy sized in the quote currency with its budget spent", stored: order.Detail{AssetType: asset.Spot, Type: order.Market, Side: order.Buy, QuoteAmount: 100, ExecutedQuoteAmount: 100, Status: order.Pending}},
		} {
			for _, status := range []order.Status{order.Open, order.PartiallyFilled, order.PendingCancel, order.Cancelled, order.PartiallyCancelled, order.Filled} {
				t.Run(tc.name+"/"+status.String(), func(t *testing.T) {
					manager := OrdersSetup(t)
					entry := tc.stored
					entry.Exchange, entry.OrderID, entry.Pair, entry.Date, entry.LastUpdated = testExchange, "1338", btcusdPair, date, date
					require.NoError(t, manager.orderStore.add(&entry), "the order must be stored")
					want := entry.Copy()
					require.NoError(t, manager.Cancel(t.Context(), &order.Cancel{Exchange: testExchange, OrderID: entry.OrderID, AssetType: entry.AssetType, Pair: btcusdPair, Side: order.Buy}), "Cancel must accept the venue acknowledgement")
					assert.True(t, entry.LastUpdated.After(date), "an acknowledged cancel should stamp the order's update time")
					want.Status, want.LastUpdated = order.Cancelling, entry.LastUpdated
					assert.Equal(t, want, entry, "an acknowledged cancel should change only the status and update time")
					assert.False(t, entry.IsActive(), "an acknowledged cancel should leave the sweep")
					report := order.Detail{Exchange: testExchange, OrderID: entry.OrderID, AssetType: entry.AssetType, Pair: btcusdPair, Type: entry.Type, Side: entry.Side, Date: date, Status: status, Amount: 2}
					switch status {
					case order.PartiallyFilled, order.PartiallyCancelled:
						report.ExecutedAmount, report.RemainingAmount = 1, 1
					case order.Filled:
						report.ExecutedAmount = 2
					}
					_, err := manager.UpsertOrder(&report)
					require.NoError(t, err, "the venue report must merge")
					assert.Equal(t, status, entry.Status, "the stored order should follow the venue status")
					assert.Equal(t, !status.IsInactive(), entry.IsActive(), "polling eligibility should follow the venue status")
				})
			}
		}
	})

	// venueCall stores an open order on an exchange whose cancel call runs during, then answers with err
	venueCall := func(t *testing.T, during func(*OrderManager, *order.Detail), err error) (*OrderManager, *order.Detail) {
		t.Helper()
		manager := OrdersSetup(t)
		exch, getErr := manager.orderStore.exchangeManager.GetExchangeByName(testExchange)
		require.NoError(t, getErr, "GetExchangeByName must find the test exchange")
		entry := &order.Detail{Exchange: testExchange, OrderID: "1339", AssetType: asset.Spot, Pair: btcusdPair, Type: order.Limit, Side: order.Buy, Amount: 2, RemainingAmount: 2, Price: 61000, Status: order.Open, Date: date, LastUpdated: date}
		hooked := NewExchangeManager()
		require.NoError(t, hooked.Add(cancelHookExchange{IBotExchange: exch, during: func() { during(manager, entry) }, err: err}), "the hooked exchange must be added")
		manager.orderStore.exchangeManager = hooked
		require.NoError(t, manager.orderStore.add(entry), "the order must be stored")
		return manager, entry
	}

	t.Run("a refused cancel leaves the order as it was", func(t *testing.T) {
		manager, entry := venueCall(t, func(_ *OrderManager, entry *order.Detail) {
			assert.Equal(t, order.Open, entry.Status, "the order should keep its status while the venue answers")
		}, errCancelRefused)
		want := entry.Copy()
		require.ErrorIs(t, manager.Cancel(t.Context(), &order.Cancel{Exchange: testExchange, OrderID: entry.OrderID, AssetType: asset.Spot, Pair: btcusdPair}), errCancelRefused, "Cancel must return the venue's refusal")
		assert.Equal(t, want, *entry, "a refused cancel should leave the stored order as it was")
	})

	t.Run("an acknowledged cancel keeps a change made while the venue answered", func(t *testing.T) {
		manager, entry := venueCall(t, func(manager *OrderManager, entry *order.Detail) {
			assert.NoError(t, manager.orderStore.updateExisting(&order.Detail{Exchange: testExchange, OrderID: entry.OrderID, Price: 61020}), "the amendment should merge")
		}, nil)
		require.NoError(t, manager.Cancel(t.Context(), &order.Cancel{Exchange: testExchange, OrderID: entry.OrderID, AssetType: asset.Spot, Pair: btcusdPair}), "Cancel must accept the venue acknowledgement")
		assert.Equal(t, 61020.0, entry.Price, "the amendment made during the venue call should be kept")
		assert.Equal(t, order.Cancelling, entry.Status, "the acknowledged cancel should leave the order cancelling")
	})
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
	if checkDeets.Status != order.New {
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

	if checkDeets.Status != order.Cancelling {
		t.Error("Order should be cancelling", checkDeets.Status)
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
	assert.Equal(t, order.Cancelling, checkDeets.Status, "Stop should leave the acknowledged cancel cancelling")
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

func TestOrderManagerModifyReplacementExecution(t *testing.T) {
	t.Run("replacement arrives before the amend reply", func(t *testing.T) {
		original := order.Detail{Exchange: "Test", OrderID: "old", AssetType: asset.Spot, ExecutedAmount: 6}
		replacement := order.Detail{Exchange: "Test", OrderID: "new", AssetType: asset.Spot, ExecutedAmount: 1}
		s := store{Orders: map[string][]*order.Detail{"test": {&original, &replacement}}}
		err := s.modifyExisting("old", &order.ModifyResponse{Exchange: "Test", OrderID: "new"})
		require.NoError(t, err, "an amend reply for a tracked replacement must succeed")
		for id, amount := range map[string]float64{"old": 6, "new": 1} {
			got, err := s.getByExchangeAndID("Test", id)
			require.NoErrorf(t, err, "order %s must remain reachable", id)
			assert.Equalf(t, amount, got.ExecutedAmount, "order %s should retain its own fills", id)
		}
	})

	for _, tc := range []struct {
		name          string
		reply         order.ModifyResponse
		tracked, want []order.Detail
	}{
		{
			name:    "replacement tracked without its price and time in force",
			reply:   order.ModifyResponse{OrderID: "new", Price: 100.12, Amount: 12, Status: order.New, TimeInForce: order.GoodTillCancel},
			tracked: []order.Detail{{OrderID: "old", Price: 100, Amount: 10, ExecutedAmount: 4}, {OrderID: "new", Amount: 14, Status: order.New}},
			want:    []order.Detail{{OrderID: "old", Price: 100, Amount: 10, ExecutedAmount: 4}, {OrderID: "new", Price: 100.12, Amount: 12, Status: order.New, TimeInForce: order.GoodTillCancel}},
		},
		{
			name:    "replacement tracked with its last trade's price and amount",
			reply:   order.ModifyResponse{OrderID: "new", Price: 100.12, Amount: 12, RemainingAmount: 12, Status: order.New, TimeInForce: order.GoodTillCancel, LastUpdated: time.Unix(1, 0)},
			tracked: []order.Detail{{OrderID: "new", Price: 100.2, Amount: 7, ExecutedAmount: 12, Status: order.Filled, TimeInForce: order.PostOnly, LastUpdated: time.Unix(2, 0), Trades: []order.TradeHistory{{TID: "fill"}}}, {OrderID: "other", Price: 99, Amount: 8}, {OrderID: "old", Price: 100, Amount: 10, ExecutedAmount: 4}},
			want:    []order.Detail{{OrderID: "new", Price: 100.12, Amount: 12, ExecutedAmount: 12, Status: order.Filled, TimeInForce: order.PostOnly, LastUpdated: time.Unix(2, 0), Trades: []order.TradeHistory{{TID: "fill"}}}, {OrderID: "other", Price: 99, Amount: 8}, {OrderID: "old", Price: 100, Amount: 10, ExecutedAmount: 4}},
		},
		{
			name:    "amend reply without a price",
			reply:   order.ModifyResponse{OrderID: "new", Amount: 12, Status: order.New},
			tracked: []order.Detail{{OrderID: "old", Price: 100, Amount: 10}, {OrderID: "new", Price: 100.08, Amount: 11, Status: order.PartiallyFilled}},
			want:    []order.Detail{{OrderID: "old", Price: 100, Amount: 10}, {OrderID: "new", Price: 100.08, Amount: 12, Status: order.PartiallyFilled}},
		},
		{
			name:    "amend reply without an amount",
			reply:   order.ModifyResponse{OrderID: "new", Price: 100.12, Status: order.New},
			tracked: []order.Detail{{OrderID: "old", Price: 100, Amount: 10}, {OrderID: "new", Price: 100.08, Amount: 11, Status: order.PartiallyFilled}},
			want:    []order.Detail{{OrderID: "old", Price: 100, Amount: 10}, {OrderID: "new", Price: 100.12, Amount: 11, Status: order.PartiallyFilled}},
		},
		{
			name:    "amend reply repeats a request sized in the quote currency",
			reply:   order.ModifyResponse{OrderID: "new", Price: 49000, Amount: 1000, TimeInForce: order.GoodTillCancel},
			tracked: []order.Detail{{OrderID: "old", Price: 48000, Amount: 0.02}, {OrderID: "new", Price: 50000, Amount: 0.02, Status: order.New}},
			want:    []order.Detail{{OrderID: "old", Price: 48000, Amount: 0.02}, {OrderID: "new", Price: 50000, Amount: 0.02, Status: order.New, TimeInForce: order.GoodTillCancel}},
		},
		{
			name:  "replacement listed without its asset, type, client order ID and trigger price",
			reply: order.ModifyResponse{OrderID: "new", ClientOrderID: "client", AssetType: asset.Spot, Type: order.StopLimit, Price: 100.12, Amount: 12, TimeInForce: order.GoodTillCancel, Status: order.Active},
			tracked: []order.Detail{
				{OrderID: "old", ClientOrderID: "old client", AssetType: asset.Margin, Type: order.TakeProfitLimit, Price: 100, Amount: 10, TriggerPrice: 99, TimeInForce: order.FillOrKill, Status: order.Cancelled},
				{OrderID: "new", Price: 100.12, Amount: 12},
			},
			want: []order.Detail{
				{OrderID: "old", ClientOrderID: "old client", AssetType: asset.Margin, Type: order.TakeProfitLimit, Price: 100, Amount: 10, TriggerPrice: 99, TimeInForce: order.FillOrKill, Status: order.Cancelled},
				{OrderID: "new", ClientOrderID: "client", AssetType: asset.Spot, Type: order.StopLimit, Price: 100.12, Amount: 12, TriggerPrice: 99, TimeInForce: order.GoodTillCancel, Status: order.Active},
			},
		},
		{
			name:    "replacement listed with its own terms",
			reply:   order.ModifyResponse{OrderID: "new", ClientOrderID: "client", AssetType: asset.Margin, Type: order.Limit, Price: 100.12, Amount: 12, TriggerPrice: 98, TimeInForce: order.GoodTillCancel, Status: order.New},
			tracked: []order.Detail{{OrderID: "old", Price: 100, Amount: 10, TriggerPrice: 99}, {OrderID: "new", ClientOrderID: "listed", AssetType: asset.Spot, Type: order.StopLimit, Price: 100.12, Amount: 12, TriggerPrice: 97, TimeInForce: order.FillOrKill, Status: order.Active}},
			want:    []order.Detail{{OrderID: "old", Price: 100, Amount: 10, TriggerPrice: 99}, {OrderID: "new", ClientOrderID: "listed", AssetType: asset.Spot, Type: order.StopLimit, Price: 100.12, Amount: 12, TriggerPrice: 97, TimeInForce: order.FillOrKill, Status: order.Active}},
		},
		{
			name:    "replacement listed without its status, and a reply with a new trigger price but no status",
			reply:   order.ModifyResponse{OrderID: "new", ClientOrderID: "client", AssetType: asset.Spot, Type: order.StopLimit, Price: 100.12, Amount: 12, TriggerPrice: 98},
			tracked: []order.Detail{{OrderID: "old", Price: 100, Amount: 10, TriggerPrice: 99, Status: order.Cancelled}, {OrderID: "new", Price: 100.12, Amount: 12}},
			want:    []order.Detail{{OrderID: "old", Price: 100, Amount: 10, TriggerPrice: 99, Status: order.Cancelled}, {OrderID: "new", ClientOrderID: "client", AssetType: asset.Spot, Type: order.StopLimit, Price: 100.12, Amount: 12, TriggerPrice: 98, Status: order.New}},
		},
		{
			name:    "replacement of a stop limit order that has triggered",
			reply:   order.ModifyResponse{OrderID: "new", Type: order.Limit, Price: 100.12, Amount: 12, Status: order.Active},
			tracked: []order.Detail{{OrderID: "old", Type: order.StopLimit, Price: 100, Amount: 10, TriggerPrice: 99}, {OrderID: "new", Price: 100.12, Amount: 12}},
			want:    []order.Detail{{OrderID: "old", Type: order.StopLimit, Price: 100, Amount: 10, TriggerPrice: 99}, {OrderID: "new", Type: order.Limit, Price: 100.12, Amount: 12, Status: order.Active}},
		},
		{
			name:    "replacement that triggers before the amend reply",
			reply:   order.ModifyResponse{OrderID: "new", Type: order.StopLimit, Price: 100.12, Amount: 12, Status: order.Active},
			tracked: []order.Detail{{OrderID: "old", Type: order.StopLimit, Price: 100, Amount: 10, TriggerPrice: 99}, {OrderID: "new", Type: order.Limit, Price: 100.12, Amount: 12}},
			want:    []order.Detail{{OrderID: "old", Type: order.StopLimit, Price: 100, Amount: 10, TriggerPrice: 99}, {OrderID: "new", Type: order.Limit, Price: 100.12, Amount: 12, Status: order.Active}},
		},
		{
			name:    "replacement that triggers before an amend reply with a trigger price",
			reply:   order.ModifyResponse{OrderID: "new", Type: order.StopLimit, Price: 100.12, Amount: 12, TriggerPrice: 98, Status: order.Active},
			tracked: []order.Detail{{OrderID: "old", Type: order.StopLimit, Price: 100, Amount: 10, TriggerPrice: 99}, {OrderID: "new", Type: order.Limit, Price: 100.12, Amount: 12}},
			want:    []order.Detail{{OrderID: "old", Type: order.StopLimit, Price: 100, Amount: 10, TriggerPrice: 99}, {OrderID: "new", Type: order.Limit, Price: 100.12, Amount: 12, Status: order.Active}},
		},
		{
			name:    "amend reply keeps the order ID",
			reply:   order.ModifyResponse{OrderID: "old", Price: 100.12, Amount: 12, LastUpdated: time.Unix(2, 0)},
			tracked: []order.Detail{{OrderID: "old", Price: 100, Amount: 10, ExecutedAmount: 4, LastUpdated: time.Unix(1, 0)}},
			want:    []order.Detail{{OrderID: "old", Price: 100.12, Amount: 12, ExecutedAmount: 4, LastUpdated: time.Unix(2, 0)}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := store{Orders: map[string][]*order.Detail{}}
			for i := range tc.tracked {
				s.Orders["test"] = append(s.Orders["test"], &tc.tracked[i])
			}
			tc.reply.Exchange = "Test"
			require.NoError(t, s.modifyExisting("old", &tc.reply), "modifyExisting must not error")
			for i := range tc.want {
				assert.Equalf(t, &tc.want[i], s.Orders["test"][i], "order %s should keep its own terms and fills", tc.want[i].OrderID)
			}
		})
	}

	m := OrdersSetup(t)
	require.NoError(t, m.orderStore.add(&order.Detail{
		Exchange: testExchange, AssetType: asset.Spot, Pair: btcusdPair, OrderID: "original", Price: 100,
		Amount: 10, ExecutedAmount: 6, RemainingAmount: 4, ExecutedQuoteAmount: 600,
		AverageExecutedPrice: 100, Fee: 0.6, FeeAsset: currency.USD,
		Trades: []order.TradeHistory{{TID: "old-fill", Amount: 6}}, Status: order.PartiallyFilled,
	}), "original partially filled order must be stored")
	response, err := m.Modify(t.Context(), &order.Modify{Exchange: testExchange, OrderID: "original", AssetType: asset.Spot, Type: order.Limit, Price: 100, Amount: 10})
	require.NoError(t, err, "order manager modification must succeed")
	stored, err := m.orderStore.getByExchangeAndID(testExchange, response.OrderID)
	require.NoError(t, err, "replacement must be reachable under its new order ID")
	assert.Zero(t, stored.ExecutedAmount, "replacement should start its own execution history")
	assert.Zero(t, stored.ExecutedQuoteAmount, "replacement should not inherit the old quote total")
	assert.Zero(t, stored.AverageExecutedPrice, "replacement should not inherit the old average")
	assert.Zero(t, stored.Fee, "replacement should not inherit the old fee")
	assert.True(t, stored.FeeAsset.IsEmpty(), "replacement should not inherit the old fee currency")
	assert.Empty(t, stored.Trades, "replacement should not inherit the old trades")
	require.NoError(t, m.orderStore.updateExisting(&order.Detail{Exchange: testExchange, OrderID: response.OrderID, Amount: 10, ExecutedAmount: 1, RemainingAmount: 9, Status: order.Cancelled}), "replacement cancellation with a smaller cumulative fill must merge")
	stored, err = m.orderStore.getByExchangeAndID(testExchange, response.OrderID)
	require.NoError(t, err, "updated replacement must remain reachable")
	assert.Equal(t, order.Cancelled, stored.Status, "replacement should reach its own terminal state")
	assert.Equal(t, 1.0, stored.ExecutedAmount, "replacement should retain only its own cumulative execution")
}

func TestOrderManager_Modify(t *testing.T) {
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
	var lookupMu sync.Mutex
	lookups := make(map[string][]asset.Item)
	fakeExchange := omfExchange{
		IBotExchange: exch,
		onLookup: func(id string, a asset.Item) {
			lookupMu.Lock()
			lookups[id] = append(lookups[id], a)
			lookupMu.Unlock()
		},
	}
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
		OrderID:     "unlisted-futures",
		Date:        time.Now(),
	}); err != nil {
		t.Error(err)
	}

	m.processOrders(t.Context())

	future, err := m.orderStore.getByExchangeAndID(testExchange, "unlisted-futures")
	require.NoError(t, err, "the futures order must remain in the store")
	assert.Equal(t, strings.ToLower(testExchange), future.Exchange, "the futures tracker should normalise the exchange name")
	assert.Equal(t, order.Cancelled, future.Status, "the sweep should look up the unlisted futures order")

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
	t.Run("quote-sized orders absent from pending list", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			filled, spent float64
		}{
			{"unfilled", 0, 0}, {"partially filled", 100000, 5}, {"quote budget spent", 3, 10},
		} {
			t.Run(tc.name, func(t *testing.T) {
				id := "quote-sized-" + tc.name
				require.NoError(t, m.orderStore.add(&order.Detail{
					Exchange: testExchange, OrderID: id, Pair: pairs[0], AssetType: asset.Spot,
					Type: order.Market, Side: order.Buy, Status: order.PartiallyFilled,
					QuoteAmount: 10, ExecutedAmount: tc.filled, ExecutedQuoteAmount: tc.spent, LastUpdated: time.Now().Add(-time.Hour),
				}), "order store must accept a quote-sized order")
				m.processOrders(t.Context())
				stored, err := m.GetOrdersFiltered(&order.Filter{OrderID: id})
				require.NoError(t, err, "stored order lookup must not error")
				require.Len(t, stored, 1, "order must remain in the store")
				assert.Equal(t, order.Cancelled, stored[0].Status, "sweep should fetch final status after the order leaves the pending list")
			})
		}
	})

	t.Run("orders outside their own asset's pass are looked up", func(t *testing.T) {
		// Each row sweeps the shared order manager, so the rows run serially
		futuresOnly := currency.NewPair(currency.ETH, currency.USD)
		for _, tc := range []struct {
			name string
			a    asset.Item
			pair currency.Pair
		}{
			{"no asset type", asset.Empty, pairs[0]},
			{"asset type not enabled", asset.Margin, pairs[0]},
			{"pair enabled only under another asset", asset.Spot, futuresOnly},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if tc.pair.Equal(futuresOnly) {
					require.NoError(t, exch.GetBase().CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{pairs[0], futuresOnly}, false), "StorePairs must accept the futures pair")
					require.NoError(t, exch.GetBase().CurrencyPairs.EnablePair(asset.Futures, futuresOnly), "EnablePair must enable the futures pair")
				}
				id := "unlisted-" + tc.name
				require.NoError(t, m.orderStore.add(&order.Detail{
					Exchange: testExchange, OrderID: id, Pair: tc.pair, AssetType: tc.a, Type: order.Limit, Side: order.Buy,
					Price: 61000, Amount: 1, RemainingAmount: 1, Status: order.Open, LastUpdated: time.Now().Add(-time.Hour),
				}), "order store must accept the order")
				m.processOrders(t.Context())
				stored, err := m.GetOrdersFiltered(&order.Filter{OrderID: id})
				require.NoError(t, err, "stored order lookup must not error")
				require.Len(t, stored, 1, "order must remain in the store")
				assert.Equal(t, order.Cancelled, stored[0].Status, "sweep should fetch final status after the order leaves the open-order list")
				assert.Equal(t, []asset.Item{tc.a}, lookups[id], "the sweep should look up each order once using its stored asset")
			})
		}
	})

	t.Run("orders on pairs each enabled under one asset are looked up in one sweep", func(t *testing.T) {
		// Shares the order manager with the other subtests, so it runs serially
		unlisted := map[asset.Item]currency.Pair{
			asset.Spot:    currency.NewPair(currency.LTC, currency.USD),
			asset.Futures: currency.NewPair(currency.XRP, currency.USD),
		}
		for a, pair := range unlisted {
			available, err := exch.GetBase().CurrencyPairs.GetPairs(a, false)
			require.NoError(t, err, "GetPairs must not error")
			require.NoError(t, exch.GetBase().CurrencyPairs.StorePairs(a, append(available, pair), false), "StorePairs must accept the pair")
			require.NoError(t, exch.GetBase().CurrencyPairs.EnablePair(a, pair), "EnablePair must enable the pair")
			require.NoError(t, m.orderStore.add(&order.Detail{
				Exchange: testExchange, OrderID: "unlisted-only-" + a.String(), Pair: pair, Type: order.Limit, Side: order.Buy,
				Price: 61000, Amount: 1, RemainingAmount: 1, Status: order.Open, LastUpdated: time.Now().Add(-time.Hour),
			}), "order store must accept the order")
		}
		m.processOrders(t.Context())
		for a := range unlisted {
			stored, err := m.GetOrdersFiltered(&order.Filter{OrderID: "unlisted-only-" + a.String()})
			require.NoError(t, err, "stored order lookup must not error")
			require.Len(t, stored, 1, "order must remain in the store")
			assert.Equalf(t, order.Cancelled, stored[0].Status, "sweep should look up the order with no asset type on the pair only %s enables", a)
		}
	})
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

	t.Run("futures fill-only update preserves tracked order terms", func(t *testing.T) {
		m := OrdersSetup(t)
		exch, err := m.orderStore.exchangeManager.GetExchangeByName(testExchange)
		require.NoError(t, err, "the test exchange must be loaded")
		original := &order.Detail{
			Exchange: testExchange, OrderID: "futures-fill-only", AssetType: asset.Futures, Pair: btcusdPair,
			Side: order.Long, Status: order.Open, Amount: 10, Price: 60, Date: time.Unix(1700000000, 0),
		}
		require.NoError(t, m.Add(original), "the order must be tracked")
		require.NoError(t, m.FetchAndUpdateExchangeOrder(t.Context(), exch, original, asset.Futures), "the fills must merge into the stored order")
		stored, err := m.GetByExchangeAndID(testExchange, original.OrderID)
		require.NoError(t, err, "the order must remain in the store")
		assert.Equal(t, 10.0, stored.Amount, "the stored amount should be retained")
		assert.Equal(t, 60.0, stored.Price, "the order price should be retained")
		assert.Equal(t, order.Open, stored.Status, "the fill-only lookup should leave order status unchanged")
		assert.Len(t, stored.Trades, 2, "the order should contain both fills")
		position, err := m.orderStore.futuresPositionController.GetOpenPosition(testExchange, asset.Futures, btcusdPair)
		require.NoError(t, err, "the position must remain open")
		assert.True(t, position.LatestSize.Equal(decimal.NewFromInt(10)), "the tracked size should remain ten contracts")
		assert.True(t, position.UnrealisedPNL.IsZero(), "the update should preserve unrealised PNL")
	})

	t.Run("futures listing can enrich an undated fill-only lookup", func(t *testing.T) {
		m := OrdersSetup(t)
		exch, err := m.orderStore.exchangeManager.GetExchangeByName(testExchange)
		require.NoError(t, err, "the test exchange must be loaded")
		seen := &order.Detail{OrderID: "futures-fill-only", Pair: btcusdPair}
		require.NoError(t, m.FetchAndUpdateExchangeOrder(t.Context(), exch, seen, asset.Futures), "the fill-only lookup must be stored")
		stored, err := m.GetByExchangeAndID(testExchange, seen.OrderID)
		require.NoError(t, err, "the order must be available after the lookup")
		assert.True(t, stored.Date.IsZero(), "the fill-only lookup should leave the order creation time unset")

		placed := time.Unix(1700000000, 0).UTC()
		listing := &order.Detail{
			Exchange: testExchange, OrderID: seen.OrderID, AssetType: asset.Futures, Pair: btcusdPair,
			Side: order.Long, Status: order.Open, Amount: 3, Price: 60, Date: placed,
		}
		upserted, err := m.UpsertOrder(listing)
		require.NoError(t, err, "the open order listing must update and track the order")
		assert.False(t, upserted.IsNewOrder, "the listing should enrich the existing order")
		assert.Equal(t, placed, upserted.OrderDetails.Date, "the order should take its creation time from the listing")
		assert.Equal(t, order.Open, upserted.OrderDetails.Status, "the order should take its status from the listing")
		assert.Len(t, upserted.OrderDetails.Trades, 2, "the order should retain the fills")
		position, err := m.orderStore.futuresPositionController.GetOpenPosition(testExchange, asset.Futures, btcusdPair)
		require.NoError(t, err, "the position must be tracked")
		assert.True(t, position.LatestSize.Equal(decimal.NewFromInt(3)), "the position should use the reported amount")
		listing.Date = placed.Add(time.Second)
		upserted, err = m.UpsertOrder(listing)
		require.NoError(t, err, "the subsequent listing must update")
		assert.Equal(t, placed, upserted.OrderDetails.Date, "the update should preserve the known creation time")
	})

	t.Run("futures listing keeps creation, fill and update times apart", func(t *testing.T) {
		m := OrdersSetup(t)
		exch, err := m.orderStore.exchangeManager.GetExchangeByName(testExchange)
		require.NoError(t, err, "the test exchange must be loaded")
		seen := &order.Detail{OrderID: "futures-fill-only-with-times", Pair: btcusdPair}
		require.NoError(t, m.FetchAndUpdateExchangeOrder(t.Context(), exch, seen, asset.Futures), "the dated fills must be stored")
		stored, err := m.GetByExchangeAndID(testExchange, seen.OrderID)
		require.NoError(t, err, "the order must be available after the lookup")
		assert.True(t, stored.Date.IsZero(), "the fills should leave the order creation time unset")
		require.Len(t, stored.Trades, 2, "the lookup must retain both dated fills")
		assert.Equal(t, time.Unix(1700000001, 1000).UTC(), stored.Trades[0].Timestamp, "the first fill should keep its timestamp")
		assert.Equal(t, time.Unix(1700000002, 2000).UTC(), stored.Trades[1].Timestamp, "the second fill should keep its timestamp")
		require.False(t, stored.LastUpdated.IsZero(), "the lookup must record an update time")

		placed := time.Unix(1700000000, 123456789).UTC()
		upserted, err := m.UpsertOrder(&order.Detail{
			Exchange: testExchange, OrderID: seen.OrderID, AssetType: asset.Futures, Pair: btcusdPair,
			Side: order.Long, Status: order.Open, Amount: 3, Price: 60, Date: placed, LastUpdated: stored.LastUpdated.Add(-time.Second),
		})
		require.NoError(t, err, "the open order listing must update the order")
		assert.Equal(t, placed, upserted.OrderDetails.Date, "the order should take its creation time from the listing")
		assert.WithinDuration(t, stored.LastUpdated, upserted.OrderDetails.LastUpdated, 0, "an older listing should keep the lookup's update time")
		assert.Equal(t, stored.Trades, upserted.OrderDetails.Trades, "the listing should preserve the stored fills and their timestamps")
	})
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
