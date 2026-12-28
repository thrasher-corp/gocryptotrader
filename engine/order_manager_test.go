package engine

import (
	"context"
	"errors"
	"strconv"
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
	if strings.HasPrefix(orderID, "filled-trailing-stop") {
		return &order.Detail{
			Exchange:       testExchange,
			OrderID:        orderID,
			Pair:           pair,
			AssetType:      assetType,
			Type:           order.TrailingStop,
			Side:           order.Short,
			Status:         order.Filled,
			Amount:         2,
			ExecutedAmount: 2,
			Date:           time.Now().Add(-time.Hour),
		}, nil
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

// restingAlgoOrders returns an order of each type the position tracker leaves out, in each resting status and between them
// of every futures asset, under spellings of the exchange's name other than its own
func restingAlgoOrders() []*order.Detail {
	lower, upper := strings.ToLower(testExchange), strings.ToUpper(testExchange)
	orders := []*order.Detail{
		{Exchange: lower, AssetType: asset.Futures, Type: order.Trigger, Status: order.New},
		{Exchange: upper, AssetType: asset.PerpetualContract, Type: order.Trigger, Status: order.Open},
		{Exchange: lower, AssetType: asset.PerpetualSwap, Type: order.ConditionalStop, Status: order.New},
		{Exchange: upper, AssetType: asset.DeliveryFutures, Type: order.ConditionalStop, Status: order.Open},
		{Exchange: lower, AssetType: asset.UpsideProfitContract, Type: order.OCO, Status: order.New},
		{Exchange: upper, AssetType: asset.DownsideProfitContract, Type: order.OCO, Status: order.Open},
		{Exchange: lower, AssetType: asset.CoinMarginedFutures, Type: order.TrailingStop, Status: order.New},
		{Exchange: upper, AssetType: asset.USDTMarginedFutures, Type: order.TrailingStop, Status: order.Open},
		{Exchange: lower, AssetType: asset.USDCMarginedFutures, Type: order.Chase, Status: order.New},
		{Exchange: upper, AssetType: asset.FutureCombo, Type: order.Chase, Status: order.Open},
		{Exchange: lower, AssetType: asset.LinearContract, Type: order.TWAP, Status: order.New},
		{Exchange: upper, AssetType: asset.Spread, Type: order.TWAP, Status: order.Open},
	}
	for i, d := range orders {
		d.Pair, d.OrderID, d.Side, d.Amount, d.Date = btcusdPair, "resting-"+strconv.Itoa(i), order.Short, 2, time.Now()
	}
	return orders
}

func TestOrdersAdd(t *testing.T) {
	t.Parallel()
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

	for _, d := range restingAlgoOrders() {
		t.Run(d.Status.String()+" "+d.AssetType.String()+" "+d.Type.String()+" order added as "+d.Exchange, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, m.orderStore.add(d), "add must not error")
			assert.Equal(t, testExchange, d.Exchange, "the stored order should have the exchange's own name")
		})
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

func TestStoreUpsert(t *testing.T) {
	t.Parallel()
	m := OrdersSetup(t)
	_, err := m.orderStore.upsert(nil)
	require.ErrorIs(t, err, errNilOrder, "upsert must refuse a nil order")
	_, err = m.orderStore.upsert(&order.Detail{Exchange: "unknown", OrderID: "1"})
	require.ErrorIs(t, err, ErrExchangeNotFound, "upsert must refuse an order of an exchange which is not loaded")

	added, err := m.orderStore.upsert(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: btcusdPair, OrderID: "1", Type: order.Limit, Side: order.Buy, Status: order.New, Amount: 2})
	require.NoError(t, err, "upsert must not error for an unseen order")
	assert.True(t, added.IsNewOrder, "upsert should report an unseen order as new")
	assert.NotEqual(t, uuid.Nil(), added.OrderDetails.InternalOrderID, "upsert should give an unseen order an internal order ID")
	updated, err := m.orderStore.upsert(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: btcusdPair, OrderID: "1", Status: order.PartiallyFilled, ExecutedAmount: 1})
	require.NoError(t, err, "upsert must not error for a stored order")
	assert.False(t, updated.IsNewOrder, "upsert should not report a stored order as new")
	assert.Equal(t, added.OrderDetails.InternalOrderID, updated.OrderDetails.InternalOrderID, "upsert should keep the stored order's internal order ID")
	assert.Equal(t, order.PartiallyFilled, updated.OrderDetails.Status, "upsert should update the stored order's status")
	assert.Equal(t, 1.0, updated.OrderDetails.ExecutedAmount, "upsert should update the stored order's executed amount")
	assert.Len(t, m.orderStore.get()[strings.ToLower(testExchange)], 1, "upsert should store the order once")

	t.Run("resting futures trailing stops without an exchange order ID", func(t *testing.T) {
		t.Parallel()
		om := OrdersSetup(t)
		for _, clientOrderID := range []string{"first", "second"} {
			_, err := om.orderStore.upsert(&order.Detail{Exchange: testExchange, AssetType: asset.Futures, Pair: btcusdPair, ClientOrderID: clientOrderID, Date: time.Now(), Type: order.TrailingStop, Side: order.Sell, Status: order.Active, Amount: 2})
			assert.ErrorIsf(t, err, order.ErrOrderIDNotSet, "upsert should refuse the order with client ID %s and no exchange order ID", clientOrderID)
		}
		assert.Empty(t, om.orderStore.get()[strings.ToLower(testExchange)], "upsert should store neither order")
	})

	t.Run("a resting futures trailing stop without a date", func(t *testing.T) {
		t.Parallel()
		om := OrdersSetup(t)
		d := order.Detail{Exchange: testExchange, AssetType: asset.Futures, Pair: btcusdPair, OrderID: "1", Type: order.TrailingStop, Side: order.Sell, Status: order.Active, Amount: 2}
		_, err := om.orderStore.upsert(d.CopyToPointer())
		require.ErrorContains(t, err, "time unset", "upsert must refuse the order")
		// Once stored, the order would keep its missing date, so its fill could not be tracked
		d.Date, d.Status, d.ExecutedAmount = time.Now(), order.Filled, 2
		require.NoError(t, om.orderStore.add(&d), "add must not error for the order's fill")
		positions, err := om.orderStore.futuresPositionController.GetPositionsForExchange(testExchange, asset.Futures, btcusdPair)
		require.NoError(t, err, "GetPositionsForExchange must not error")
		require.Len(t, positions, 1, "the fill must open one position")
		assert.Equal(t, "2", positions[0].LatestSize.String(), "the position should have the fill's size")
	})

	for _, d := range restingAlgoOrders() {
		t.Run(d.Status.String()+" "+d.AssetType.String()+" "+d.Type.String()+" order upserted as "+d.Exchange, func(t *testing.T) {
			t.Parallel()
			partial := d.Copy()
			partial.Status, partial.ExecutedAmount = order.PartiallyFilled, 1
			resp, err := m.orderStore.upsert(d)
			require.NoError(t, err, "upsert must not error")
			assert.Equal(t, testExchange, resp.OrderDetails.Exchange, "the stored order should have the exchange's own name")
			resp, err = m.orderStore.upsert(&partial)
			require.NoError(t, err, "upsert must not error once the order has executed something")
			assert.Equal(t, testExchange, resp.OrderDetails.Exchange, "the stored order should keep the exchange's own name once it has executed something")
		})
	}
}

func TestStoreModifyExisting(t *testing.T) {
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

	replaced, err := m.orderStore.getByExchangeAndID(testExchange, "fake_order_id")
	require.NoError(t, err, "getByExchangeAndID must find the replaced order")
	assert.Equal(t, order.PendingCancel, replaced.Status, "replaced order should be pending cancellation")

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

	// The subtests share m's order store, so they run serially
	t.Run("replacement keeps the replaced order's fills", func(t *testing.T) {
		for _, d := range []*order.Detail{
			{
				Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "replaced", Status: order.PartiallyFilled,
				Price: 8, Amount: 10, ExecutedAmount: 3, RemainingAmount: 7, Trades: []order.TradeHistory{{TID: "t1", Amount: 3, Price: 8}},
			},
			{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "sibling", Status: order.New, Price: 8, Amount: 1, RemainingAmount: 1},
		} {
			require.NoError(t, m.orderStore.add(d), "add must not error")
		}
		stored, err := m.orderStore.getByExchangeAndID(testExchange, "replaced")
		require.NoError(t, err, "getByExchangeAndID must find the order to replace")
		modifiedAt := time.Now()
		require.NoError(t, m.orderStore.modifyExisting("replaced", &order.ModifyResponse{Exchange: testExchange, OrderID: "replacement", Price: 9, Amount: 7}), "modifyExisting must not error")
		prior, err := m.orderStore.getByExchangeAndID(testExchange, "replaced")
		require.NoError(t, err, "getByExchangeAndID must find the replaced order")
		assert.Equal(t, order.PendingCancel, prior.Status, "replaced order should be pending cancellation")
		assert.False(t, prior.LastUpdated.Before(modifiedAt), "replaced order should be marked updated, so the sync waits before looking it up")
		assert.Equal(t, 3.0, prior.ExecutedAmount, "replaced order should keep its executed amount")
		assert.Equal(t, stored.InternalOrderID, prior.InternalOrderID, "replaced order should keep its internal order ID")
		replacement, err := m.orderStore.getByExchangeAndID(testExchange, "replacement")
		require.NoError(t, err, "getByExchangeAndID must find the replacement")
		assert.Equal(t, order.New, replacement.Status, "replacement should be a new order")
		assert.Zero(t, replacement.ExecutedAmount, "replacement should start with nothing executed")
		assert.Equal(t, 7.0, replacement.RemainingAmount, "replacement should have its whole amount to fill")
		assert.Empty(t, replacement.Trades, "replacement should start with no trades")
		assert.NotEqual(t, stored.InternalOrderID, replacement.InternalOrderID, "replacement should have its own internal order ID")
		assert.True(t, m.orderStore.isReplaced(testExchange, "replaced"), "replaced order should be recorded as replaced")
		assert.False(t, m.orderStore.isReplaced(testExchange, "replacement"), "replacement should not be recorded as replaced")
		_, err = m.orderStore.getByExchangeAndID(testExchange, "sibling")
		assert.NoError(t, err, "getByExchangeAndID should still find an order stored after the replaced one")

		require.NoError(t, m.orderStore.updateExisting(&order.Detail{Exchange: testExchange, OrderID: "replacement", Trades: []order.TradeHistory{{TID: "t3", Amount: 1, Price: 9}}}), "updateExisting must not error")
		prior, err = m.orderStore.getByExchangeAndID(testExchange, "replaced")
		require.NoError(t, err, "getByExchangeAndID must find the replaced order")
		require.Len(t, prior.Trades, 1, "replaced order must keep its trade")
		assert.Equal(t, "t1", prior.Trades[0].TID, "replaced order should keep its own trade after a trade on the replacement")
	})

	for _, status := range []order.Status{order.Filled, order.PartiallyFilled} {
		t.Run(status.String()+" order executed in full before its replacement keeps its status", func(t *testing.T) {
			id := "executed " + status.String()
			require.NoError(t, m.orderStore.add(&order.Detail{
				Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: id, Status: status,
				Price: 8, Amount: 10, ExecutedAmount: 10, Trades: []order.TradeHistory{{TID: id, Amount: 10, Price: 8}},
			}), "add must not error")
			require.NoError(t, m.orderStore.modifyExisting(id, &order.ModifyResponse{Exchange: testExchange, OrderID: "placed after " + id, Price: 9, Amount: 7}), "modifyExisting must not error")
			prior, err := m.orderStore.getByExchangeAndID(testExchange, id)
			require.NoError(t, err, "getByExchangeAndID must find the executed order")
			assert.Equal(t, status, prior.Status, "executed order should keep its status")
			assert.Equal(t, 10.0, prior.ExecutedAmount, "executed order should keep its executed amount")
			assert.True(t, m.orderStore.isReplaced(testExchange, id), "executed order should be recorded as replaced")
		})
	}

	t.Run("an order a read reported cancelled before its replacement's reply keeps its status", func(t *testing.T) {
		require.NoError(t, m.orderStore.add(&order.Detail{
			Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "cancelled first", Status: order.Cancelled,
			Price: 8, Amount: 10, ExecutedAmount: 3, RemainingAmount: 7,
		}), "add must not error")
		require.NoError(t, m.orderStore.modifyExisting("cancelled first", &order.ModifyResponse{Exchange: testExchange, OrderID: "placed after cancelled first", Price: 9, Amount: 7}), "modifyExisting must not error")
		prior, err := m.orderStore.getByExchangeAndID(testExchange, "cancelled first")
		require.NoError(t, err, "getByExchangeAndID must find the cancelled order")
		assert.Equal(t, order.Cancelled, prior.Status, "an order a read reported cancelled should keep its status")
		assert.Equal(t, 3.0, prior.ExecutedAmount, "an order a read reported cancelled should keep its executed amount")
		assert.True(t, m.orderStore.isReplaced(testExchange, "cancelled first"), "an order a read reported cancelled should be recorded as replaced")
	})

	for name, amount := range map[string]float64{"zero": 0, "signed": -2.5} {
		t.Run("active order with a "+name+" amount is pending cancellation once replaced", func(t *testing.T) {
			id := "active with a " + name + " amount"
			require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: id, Status: order.Active, Price: 8, Amount: amount}), "add must not error")
			require.NoError(t, m.orderStore.modifyExisting(id, &order.ModifyResponse{Exchange: testExchange, OrderID: "placed after " + id, Price: 9, Amount: amount}), "modifyExisting must not error")
			prior, err := m.orderStore.getByExchangeAndID(testExchange, id)
			require.NoError(t, err, "getByExchangeAndID must find the replaced order")
			assert.Equal(t, order.PendingCancel, prior.Status, "a live order a venue reports with a zero or signed amount should be pending cancellation once replaced")
			assert.True(t, m.orderStore.isReplaced(testExchange, id), "a live order a venue reports with a zero or signed amount should be recorded as replaced")
		})
	}

	t.Run("a replacement the store already holds is kept", func(t *testing.T) {
		require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "replaced first", Status: order.Active, Price: 8, Amount: 10, RemainingAmount: 10}), "add must not error")
		require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "reported first", Status: order.Filled, Price: 9, Amount: 10, ExecutedAmount: 10}), "add must not error")
		require.NoError(t, m.orderStore.modifyExisting("replaced first", &order.ModifyResponse{Exchange: testExchange, OrderID: "reported first", Price: 9, Amount: 10}), "modifyExisting must not error")
		rows, err := m.orderStore.getFilteredOrders(&order.Filter{Exchange: testExchange, OrderID: "reported first"})
		require.NoError(t, err, "getFilteredOrders must not error")
		require.Len(t, rows, 1, "a replacement the venue reported first must not be stored twice")
		assert.Equal(t, order.Filled, rows[0].Status, "the replacement should keep the state the venue reported")
		assert.Equal(t, 10.0, rows[0].ExecutedAmount, "the replacement should keep its fills")
		prior, err := m.orderStore.getByExchangeAndID(testExchange, "replaced first")
		require.NoError(t, err, "getByExchangeAndID must find the replaced order")
		assert.Equal(t, order.PendingCancel, prior.Status, "the replaced order should be pending cancellation")
		assert.True(t, m.orderStore.isReplaced(testExchange, "replaced first"), "the replaced order should be recorded as replaced")
	})

	t.Run("a replacement the store already holds ahead of another order is kept", func(t *testing.T) {
		for _, d := range []*order.Detail{
			{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "replaced before a later order", Status: order.Active, Price: 8, Amount: 5, RemainingAmount: 5},
			{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "reported before a later order", Status: order.PartiallyFilled, Price: 9, Amount: 5, ExecutedAmount: 2, RemainingAmount: 3},
			{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "reported after the replacement", Status: order.Active, Price: 7, Amount: 1, RemainingAmount: 1},
		} {
			require.NoError(t, m.orderStore.add(d), "add must not error")
		}
		require.NoError(t, m.orderStore.modifyExisting("replaced before a later order", &order.ModifyResponse{Exchange: testExchange, OrderID: "reported before a later order", Price: 9, Amount: 5}), "modifyExisting must not error")
		rows, err := m.orderStore.getFilteredOrders(&order.Filter{Exchange: testExchange, OrderID: "reported before a later order"})
		require.NoError(t, err, "getFilteredOrders must not error")
		require.Len(t, rows, 1, "a replacement the venue reported before another order must not be stored twice")
		assert.Equal(t, order.PartiallyFilled, rows[0].Status, "the replacement should keep the state the venue reported")
		assert.Equal(t, 2.0, rows[0].ExecutedAmount, "the replacement should keep its fills")
	})

	t.Run("a replacement the store already holds takes the terms it lacks from the reply and the replaced order's identity", func(t *testing.T) {
		name := strings.ToLower(testExchange)
		s := &store{Orders: map[string][]*order.Detail{name: {
			{
				Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "850", Side: order.Buy, Type: order.Limit, TimeInForce: order.GoodTillCancel,
				Status: order.Active, Price: 100, Amount: 4, RemainingAmount: 4, TriggerPrice: 99,
			},
			{Exchange: testExchange, OrderID: "851", Status: order.Active},
		}}}
		modifiedAt := time.Now()
		require.NoError(t, s.modifyExisting("850", &order.ModifyResponse{Exchange: testExchange, OrderID: "851", Price: 105, Amount: 8, ExecutedAmount: 1, RemainingAmount: 7}), "modifyExisting must not error")
		require.Len(t, s.Orders[name], 2, "a replacement the store holds must not be stored twice")
		held := *s.Orders[name][1]
		assert.False(t, held.LastUpdated.Before(modifiedAt), "the replacement should be marked updated")
		assert.False(t, held.Date.Before(modifiedAt), "the replacement should be dated by the modification")
		held.LastUpdated, held.Date = time.Time{}, time.Time{}
		assert.Equal(t, order.Detail{
			Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "851", Side: order.Buy, Type: order.Limit, TimeInForce: order.GoodTillCancel,
			Status: order.Active, Price: 105, Amount: 8, ExecutedAmount: 1, RemainingAmount: 7, TriggerPrice: 99,
		}, held, "the replacement should take the terms and fills it lacks from the reply, and the replaced order's identity it lacks, and keep its status")
	})

	t.Run("a replacement the store already holds keeps the status and remainder the venue reports, taking the fills the reply gives", func(t *testing.T) {
		name := strings.ToLower(testExchange)
		s := &store{Orders: map[string][]*order.Detail{name: {
			{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "850", Side: order.Buy, Type: order.Limit, Status: order.Active, Price: 100, Amount: 4},
			{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "851", Side: order.Buy, Type: order.Limit, Status: order.New, Price: 105, Amount: 8, RemainingAmount: 8},
		}}}
		require.NoError(t, s.modifyExisting("850", &order.ModifyResponse{Exchange: testExchange, OrderID: "851", Status: order.Filled, Price: 105, Amount: 8, ExecutedAmount: 8}), "modifyExisting must not error")
		require.Len(t, s.Orders[name], 2, "a replacement the store holds must not be stored twice")
		held := s.Orders[name][1]
		assert.Equal(t, order.New, held.Status, "the replacement should keep the status the venue reports")
		assert.Equal(t, 8.0, held.ExecutedAmount, "the replacement should take the fills the reply gives where the venue reports none")
		assert.Equal(t, 8.0, held.RemainingAmount, "the replacement should keep the remainder the venue reports")
	})

	t.Run("a replacement the store already holds keeps the terms and fills the venue reports", func(t *testing.T) {
		name := strings.ToLower(testExchange)
		s := &store{Orders: map[string][]*order.Detail{name: {
			{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "850", Side: order.Buy, Type: order.Limit, Status: order.Active, Price: 100, Amount: 4, RemainingAmount: 4},
			{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "851", Side: order.Buy, Type: order.Limit, Status: order.Open, Price: 115, Amount: 14, ExecutedAmount: 2, RemainingAmount: 12},
		}}}
		require.NoError(t, s.modifyExisting("850", &order.ModifyResponse{Exchange: testExchange, OrderID: "851", Price: 105, Amount: 8}), "modifyExisting must not error")
		require.Len(t, s.Orders[name], 2, "a replacement the store holds must not be stored twice")
		held := s.Orders[name][1]
		assert.Equal(t, 115.0, held.Price, "the replacement should keep the price the venue reports")
		assert.Equal(t, 14.0, held.Amount, "the replacement should keep the amount the venue reports")
		assert.Equal(t, 2.0, held.ExecutedAmount, "the replacement should keep its fills")
		assert.Equal(t, 12.0, held.RemainingAmount, "the replacement should keep what remains of it")
		assert.Equal(t, order.Open, held.Status, "the replacement should keep its status")
	})

	t.Run("a replacement and the order it replaced change in copies, leaving the orders a caller added alone", func(t *testing.T) {
		name := strings.ToLower(testExchange)
		original := &order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "850", Side: order.Buy, Type: order.Limit, Status: order.Active, Price: 100, Amount: 8, RemainingAmount: 8}
		reported := &order.Detail{Exchange: testExchange, OrderID: "851", Status: order.Active, Price: 102}
		s := &store{Orders: map[string][]*order.Detail{name: {original, reported}}}
		require.NoError(t, s.modifyExisting("850", &order.ModifyResponse{Exchange: testExchange, OrderID: "851", Price: 105, Amount: 8}), "modifyExisting must not error")
		require.Len(t, s.Orders[name], 2, "a replacement the store holds must not be stored twice")
		assert.Equal(t, order.Active, original.Status, "the order a caller added should be left alone")
		assert.Equal(t, &order.Detail{Exchange: testExchange, OrderID: "851", Status: order.Active, Price: 102}, reported, "the replacement a caller added should be left alone")
		assert.Equal(t, order.PendingCancel, s.Orders[name][0].Status, "the store should hold the replaced order pending cancellation")
		assert.Equal(t, 102.0, s.Orders[name][1].Price, "the store should hold the replacement at the price the venue reports")
		assert.Equal(t, 8.0, s.Orders[name][1].Amount, "the store should hold the replacement with the amount the reply gives")
	})

	t.Run("a replacement another exchange holds an order of the same ID for is stored", func(t *testing.T) {
		name := strings.ToLower(testExchange)
		another := &order.Detail{Exchange: "another", AssetType: asset.Spot, Pair: pair, OrderID: "851", Status: order.Filled, Price: 7, Amount: 10, ExecutedAmount: 10}
		s := &store{Orders: map[string][]*order.Detail{
			"another": {another},
			name:      {{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "850", Status: order.Active, Price: 100, Amount: 4}},
		}}
		require.NoError(t, s.modifyExisting("850", &order.ModifyResponse{Exchange: testExchange, OrderID: "851", Price: 105, Amount: 8}), "modifyExisting must not error")
		require.Len(t, s.Orders[name], 2, "the replacement must be stored at its own exchange")
		assert.Equal(t, order.New, s.Orders[name][1].Status, "the replacement should be a new order")
		assert.Equal(t, 105.0, s.Orders[name][1].Price, "the replacement should take the reply's price")
		assert.Equal(t, &order.Detail{Exchange: "another", AssetType: asset.Spot, Pair: pair, OrderID: "851", Status: order.Filled, Price: 7, Amount: 10, ExecutedAmount: 10}, another, "another exchange's order of the same ID should be left alone")
		assert.False(t, s.isReplaced("another", "850"), "another exchange's order should not be recorded as replaced")
	})

	t.Run("amendment keeping its order ID updates the order in place", func(t *testing.T) {
		require.NoError(t, m.orderStore.add(&order.Detail{
			Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "amended", Status: order.PartiallyFilled,
			Price: 8, Amount: 10, ExecutedAmount: 3, RemainingAmount: 7,
		}), "add must not error")
		require.NoError(t, m.orderStore.modifyExisting("amended", &order.ModifyResponse{Exchange: testExchange, OrderID: "amended", Price: 9, Amount: 10}), "modifyExisting must not error")
		rows, err := m.orderStore.getFilteredOrders(&order.Filter{Exchange: testExchange, OrderID: "amended"})
		require.NoError(t, err, "getFilteredOrders must not error")
		require.Len(t, rows, 1, "an amendment keeping its order ID must leave one stored order")
		assert.Equal(t, order.PartiallyFilled, rows[0].Status, "amended order should keep its status")
		assert.Equal(t, 9.0, rows[0].Price, "amended order should take the new price")
		assert.Equal(t, 3.0, rows[0].ExecutedAmount, "amended order should keep its executed amount")
		assert.False(t, m.orderStore.isReplaced(testExchange, "amended"), "an order amended in place should not be recorded as replaced")
	})

	t.Run("a futures order's replacement is tracked as its own order", func(t *testing.T) {
		placed := time.UnixMilli(1700000000000)
		s := &store{
			Orders: map[string][]*order.Detail{strings.ToLower(testExchange): {{
				Exchange: testExchange, AssetType: asset.Futures, Pair: currency.NewBTCUSDT(), OrderID: "futures-replaced", Side: order.Buy, Type: order.Limit,
				Status: order.New, Price: 100, Amount: 2, RemainingAmount: 2, Date: placed, LastUpdated: placed,
			}}},
			futuresPositionController: futures.SetupPositionController(),
		}
		require.NoError(t, s.modifyExisting("futures-replaced", &order.ModifyResponse{Exchange: testExchange, OrderID: "futures-replacement", Price: 101, Amount: 2}), "modifyExisting must not error")
		positions, err := s.futuresPositionController.GetPositionsForExchange(testExchange, asset.Futures, currency.NewBTCUSDT())
		require.NoError(t, err, "GetPositionsForExchange must not error")
		require.Len(t, positions, 1, "the replacement must open a tracked position")
		require.Len(t, positions[0].Orders, 1, "the position must hold one order")
		assert.Equal(t, "futures-replacement", positions[0].Orders[0].OrderID, "the position should track the replacement")
		assert.Equal(t, 101.0, positions[0].Orders[0].Price, "the position should track the replacement's price")
	})

	t.Run("a futures replacement the store already holds without a date is dated by the modification and tracked", func(t *testing.T) {
		placed := time.UnixMilli(1700000000000)
		s := &store{
			Orders: map[string][]*order.Detail{strings.ToLower(testExchange): {
				{
					Exchange: testExchange, AssetType: asset.Futures, Pair: currency.NewBTCUSDT(), OrderID: "futures-replaced", Side: order.Buy, Type: order.Limit,
					Status: order.New, Price: 100, Amount: 2, RemainingAmount: 2, Date: placed, LastUpdated: placed,
				},
				{Exchange: testExchange, OrderID: "futures-replacement", Status: order.New, LastUpdated: placed},
			}},
			futuresPositionController: futures.SetupPositionController(),
		}
		modifiedAt := time.Now()
		require.NoError(t, s.modifyExisting("futures-replaced", &order.ModifyResponse{Exchange: testExchange, OrderID: "futures-replacement", Price: 101, Amount: 2}), "modifyExisting must not error")
		assert.False(t, s.Orders[strings.ToLower(testExchange)][1].Date.Before(modifiedAt), "the replacement should be dated by the modification")
		positions, err := s.futuresPositionController.GetPositionsForExchange(testExchange, asset.Futures, currency.NewBTCUSDT())
		require.NoError(t, err, "GetPositionsForExchange must not error")
		require.Len(t, positions, 1, "the replacement must open a tracked position")
		require.Len(t, positions[0].Orders, 1, "the position must hold one order")
		assert.Equal(t, "futures-replacement", positions[0].Orders[0].OrderID, "the position should track the replacement")
	})

	t.Run("a replacement is dated by the time the reply gives, even the replaced order's last update time", func(t *testing.T) {
		name := strings.ToLower(testExchange)
		createdAt := time.UnixMilli(1700000000000)
		s := &store{Orders: map[string][]*order.Detail{name: {
			{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "850", Status: order.Active, Price: 100, Amount: 4, Date: createdAt.Add(-time.Minute), LastUpdated: createdAt},
		}}}
		require.NoError(t, s.modifyExisting("850", &order.ModifyResponse{Exchange: testExchange, OrderID: "851", Price: 105, Amount: 4, LastUpdated: createdAt}), "modifyExisting must not error")
		require.Len(t, s.Orders[name], 2, "the replacement must be stored")
		assert.Equal(t, createdAt, s.Orders[name][1].Date, "the replacement should be dated by the time the reply gives")
		assert.Equal(t, createdAt.Add(-time.Minute), s.Orders[name][0].Date, "the replaced order should keep its date")
	})

	t.Run("an amendment of an order stored without an order ID updates it in place, taking the ID the reply gives", func(t *testing.T) {
		name := strings.ToLower(testExchange)
		placed := time.UnixMilli(1700000000000)
		stored := &order.Detail{
			Exchange: testExchange, AssetType: asset.Spot, Pair: pair, ClientOrderID: "client-850", InternalOrderID: uuid.NewV4(), Status: order.PartiallyFilled,
			Price: 100, Amount: 10, ExecutedAmount: 3, RemainingAmount: 7, Date: placed, LastUpdated: placed,
		}
		internalOrderID := stored.InternalOrderID
		s := &store{Orders: map[string][]*order.Detail{name: {stored}}}
		require.NoError(t, s.modifyExisting("", &order.ModifyResponse{Exchange: testExchange, OrderID: "venue-850", ClientOrderID: "client-850", Price: 101, Amount: 10}), "modifyExisting must not error")
		require.Len(t, s.Orders[name], 1, "an order stored without an order ID must be updated in place")
		held := s.Orders[name][0]
		assert.Equal(t, "venue-850", held.OrderID, "the order should take the ID the reply gives")
		assert.Equal(t, internalOrderID, held.InternalOrderID, "the order should keep its internal order ID")
		assert.Equal(t, placed, held.Date, "the order should keep its date")
		assert.Equal(t, order.PartiallyFilled, held.Status, "the order should keep its status")
		assert.Equal(t, 3.0, held.ExecutedAmount, "the order should keep its fills")
		assert.Equal(t, 101.0, held.Price, "the order should take the amended price")
		assert.False(t, s.isReplaced(testExchange, ""), "the order should not be recorded as replaced")
	})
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

func TestOrderManager_Modify(t *testing.T) {
	t.Parallel()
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

	t.Run("an order a replacement left pending cancellation is not modified again", func(t *testing.T) {
		t.Parallel()
		m := OrdersSetup(t)
		require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "fake_order_id", Price: 8, Amount: 128}), "add must not error")
		retry := model
		retry.Amount = 256
		resp, err := m.Modify(t.Context(), &retry)
		require.NoError(t, err, "Modify must not error")
		require.Equal(t, "modified_order_id", resp.OrderID, "Modify must return the replacement's ID")
		retry = model
		retry.Amount = 512
		_, err = m.Modify(t.Context(), &retry)
		assert.ErrorIs(t, err, errOrderNotModifiable, "Modify should refuse the order the replacement left pending cancellation")
		replacement, err := m.orderStore.getByExchangeAndID(testExchange, "modified_order_id")
		require.NoError(t, err, "getByExchangeAndID must find the replacement")
		assert.Equal(t, 256.0, replacement.Amount, "the replacement should keep the amount of the modification which placed it")
	})

	t.Run("an order pending cancellation is not modified", func(t *testing.T) {
		t.Parallel()
		m := OrdersSetup(t)
		require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "fake_order_id", Price: 8, Amount: 128, Status: order.PendingCancel}), "add must not error")
		mod := model
		mod.Price = 16
		_, err := m.Modify(t.Context(), &mod)
		assert.ErrorIs(t, err, errOrderNotModifiable, "Modify should refuse an order pending cancellation")
	})

	t.Run("an inactive order is not modified", func(t *testing.T) {
		t.Parallel()
		m := OrdersSetup(t)
		require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "fake_order_id", Price: 8, Amount: 128, ExecutedAmount: 128, Status: order.Filled}), "add must not error")
		mod := model
		_, err := m.Modify(t.Context(), &mod)
		assert.ErrorIs(t, err, errOrderNotModifiable, "Modify should refuse a filled order")
	})

	t.Run("a cancelled order with an amount left to fill is not modified", func(t *testing.T) {
		t.Parallel()
		m := OrdersSetup(t)
		require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "fake_order_id", Price: 8, Amount: 128, ExecutedAmount: 1, Status: order.Cancelled}), "add must not error")
		mod := model
		_, err := m.Modify(t.Context(), &mod)
		assert.ErrorIs(t, err, errOrderNotModifiable, "Modify should refuse a cancelled order")
	})

	for name, executed := range map[string]float64{"reach": 128, "exceed": 130} {
		t.Run("an order whose stored fills "+name+" its stored amount is modified once", func(t *testing.T) {
			t.Parallel()
			m := OrdersSetup(t)
			require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "fake_order_id", Price: 8, Amount: 128, ExecutedAmount: executed, Status: order.PartiallyFilled}), "add must not error")
			mod := model
			mod.Price = 16
			resp, err := m.Modify(t.Context(), &mod)
			require.NoError(t, err, "Modify must leave the venue to judge an order whose stored quantities can lag its own")
			assert.Equal(t, "modified_order_id", resp.OrderID, "Modify should return the replacement's ID")
			stored, err := m.orderStore.getByExchangeAndID(testExchange, "fake_order_id")
			require.NoError(t, err, "getByExchangeAndID must find the replaced order")
			require.Equal(t, order.PartiallyFilled, stored.Status, "the replaced order its fills ended must keep its status")
			mod = model
			mod.Price = 32
			_, err = m.Modify(t.Context(), &mod)
			assert.ErrorIs(t, err, errOrderNotModifiable, "Modify should refuse the order the modification replaced")
		})
	}

	t.Run("a partly filled order is modified", func(t *testing.T) {
		t.Parallel()
		m := OrdersSetup(t)
		require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "fake_order_id", Price: 8, Amount: 128, ExecutedAmount: 127, Status: order.PartiallyFilled}), "add must not error")
		mod := model
		mod.Price = 16
		resp, err := m.Modify(t.Context(), &mod)
		require.NoError(t, err, "Modify must not refuse an order with an amount left to fill")
		assert.Equal(t, "modified_order_id", resp.OrderID, "Modify should return the replacement's ID")
	})

	for name, amount := range map[string]float64{"zero": 0, "signed": -2.5} {
		t.Run("an active order with a "+name+" amount is modified", func(t *testing.T) {
			t.Parallel()
			m := OrdersSetup(t)
			require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "fake_order_id", Status: order.Active, Price: 8, Amount: amount}), "add must not error")
			mod := model
			mod.Price = 16
			resp, err := m.Modify(t.Context(), &mod)
			require.NoError(t, err, "Modify must not refuse a live order whatever amount the venue reports")
			assert.Equal(t, "modified_order_id", resp.OrderID, "Modify should return the replacement's ID")
			mod = model
			mod.Price = 32
			_, err = m.Modify(t.Context(), &mod)
			assert.ErrorIs(t, err, errOrderNotModifiable, "Modify should refuse the order the replacement left pending cancellation")
		})
	}

	t.Run("an order holding the internal order ID of an order a modification replaced is modified", func(t *testing.T) {
		t.Parallel()
		m := OrdersSetup(t)
		require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "fake_order_id", Status: order.Active, Price: 8, Amount: 128}), "add must not error")
		mod := model
		mod.Price = 16
		_, err := m.Modify(t.Context(), &mod)
		require.NoError(t, err, "Modify must not error")
		replaced, err := m.orderStore.getByExchangeAndID(testExchange, "fake_order_id")
		require.NoError(t, err, "getByExchangeAndID must find the replaced order")
		require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "another_order_id", InternalOrderID: replaced.InternalOrderID, Status: order.Active, Price: 8, Amount: 64}), "add must not error")
		mod = model
		mod.OrderID = "another_order_id"
		mod.Price = 32
		_, err = m.Modify(t.Context(), &mod)
		assert.NoError(t, err, "Modify should modify an order a modification did not replace whatever its internal order ID")
	})

	for name, amount := range map[string]float64{"positive": 128, "zero": 0, "signed": -2.5} {
		t.Run("an order with a "+name+" amount a modification replaced is not modified again whatever a later read reports", func(t *testing.T) {
			t.Parallel()
			m := OrdersSetup(t)
			require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "fake_order_id", Status: order.Active, Price: 8, Amount: amount}), "add must not error")
			mod := model
			mod.Price = 16
			_, err := m.Modify(t.Context(), &mod)
			require.NoError(t, err, "Modify must not error")
			_, err = m.orderStore.upsert(&order.Detail{Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "fake_order_id", Status: order.PartiallyFilled, Price: 8, Amount: amount, ExecutedAmount: 1})
			require.NoError(t, err, "upsert must not error")
			stored, err := m.orderStore.getByExchangeAndID(testExchange, "fake_order_id")
			require.NoError(t, err, "getByExchangeAndID must find the replaced order")
			require.Equal(t, order.PartiallyFilled, stored.Status, "the later read must replace the pending cancellation")
			mod = model
			mod.Price = 32
			_, err = m.Modify(t.Context(), &mod)
			assert.ErrorIs(t, err, errOrderNotModifiable, "Modify should refuse an order a modification replaced")
		})
	}
}

func TestProcessOrders(t *testing.T) {
	var wg sync.WaitGroup
	em := NewExchangeManager()
	exch, err := em.NewExchangeByName(testExchange)
	if err != nil {
		t.Fatal(err)
	}
	exch.SetDefaults()
	fakeExchange := omfExchange{
		IBotExchange: exch,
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

	for name, amount := range map[string]float64{"zero": 0, "signed": -2.5} {
		t.Run("an order pending cancellation with a "+name+" amount is looked up", func(t *testing.T) {
			id := "pending-cancel-" + name
			require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, Pair: pairs[0], AssetType: asset.Spot, Amount: amount, Side: order.Buy, Status: order.PendingCancel, LastUpdated: time.Now().Add(-time.Hour), OrderID: id}), "add must not error")
			m.processOrders(t.Context())
			res, err := m.GetOrdersFiltered(&order.Filter{OrderID: id})
			require.NoError(t, err, "GetOrdersFiltered must not error")
			require.Len(t, res, 1, "GetOrdersFiltered must return the order")
			assert.Equal(t, order.Cancelled, res[0].Status, "the sync should record the state the venue reports")
		})

		t.Run("an order a replacement left pending cancellation with a "+name+" amount is looked up", func(t *testing.T) {
			id := "replaced-" + name
			require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, Pair: pairs[0], AssetType: asset.Spot, Price: 8, Amount: amount, Side: order.Buy, Status: order.Active, LastUpdated: time.Now().Add(-time.Hour), OrderID: id}), "add must not error")
			_, err := m.Modify(t.Context(), &order.Modify{Exchange: testExchange, AssetType: asset.Spot, OrderID: id, Price: 16})
			require.NoError(t, err, "Modify must not error")
			var status order.Status
			m.orderStore.m.Lock()
			for _, d := range m.orderStore.Orders[strings.ToLower(testExchange)] {
				if d.OrderID == id {
					status = d.Status
					d.LastUpdated = time.Now().Add(-time.Hour)
				}
			}
			m.orderStore.m.Unlock()
			require.Equal(t, order.PendingCancel, status, "Modify must leave the replaced order pending cancellation")
			m.processOrders(t.Context())
			res, err := m.GetOrdersFiltered(&order.Filter{OrderID: id})
			require.NoError(t, err, "GetOrdersFiltered must not error")
			require.Len(t, res, 1, "GetOrdersFiltered must return the replaced order")
			assert.Equal(t, order.Cancelled, res[0].Status, "the sync should record the state the venue reports for the replaced order")
		})

		t.Run("an order a modification replaced that a read reports open again with a "+name+" amount is looked up", func(t *testing.T) {
			id := "reopened-" + name
			require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, Pair: pairs[0], AssetType: asset.Spot, Price: 8, Amount: amount, Side: order.Buy, Status: order.Active, LastUpdated: time.Now().Add(-time.Hour), OrderID: id}), "add must not error")
			_, err := m.Modify(t.Context(), &order.Modify{Exchange: testExchange, AssetType: asset.Spot, OrderID: id, Price: 16})
			require.NoError(t, err, "Modify must not error")
			upserted, err := m.orderStore.upsert(&order.Detail{Exchange: testExchange, Pair: pairs[0], AssetType: asset.Spot, Price: 8, Amount: amount, ExecutedAmount: 1, Side: order.Buy, Status: order.PartiallyFilled, LastUpdated: time.Now().Add(-time.Hour), OrderID: id})
			require.NoError(t, err, "upsert must not error")
			require.Equal(t, order.PartiallyFilled, upserted.OrderDetails.Status, "the read must replace the pending cancellation")
			m.processOrders(t.Context())
			res, err := m.GetOrdersFiltered(&order.Filter{OrderID: id})
			require.NoError(t, err, "GetOrdersFiltered must not error")
			require.Len(t, res, 1, "GetOrdersFiltered must return the replaced order")
			assert.Equal(t, order.Cancelled, res[0].Status, "the sync should look up a replaced order a read reports open again")
		})
	}

	for stored, store := range map[string]func(*order.Detail) error{
		"added": m.orderStore.add,
		"upserted": func(d *order.Detail) error {
			_, err := m.orderStore.upsert(d)
			return err
		},
	} {
		for _, name := range []string{testExchange, strings.ToLower(testExchange), strings.ToUpper(testExchange)} {
			// Serial, as each case gives the manager they share a position controller of its own
			t.Run("a trailing stop "+stored+" as "+name+" opens a position once the sync finds it filled", func(t *testing.T) {
				m.orderStore.futuresPositionController = futures.SetupPositionController()
				require.NoError(t, store(&order.Detail{
					Exchange: name, Pair: pairs[0], AssetType: asset.Futures, OrderID: "filled-trailing-stop-" + stored + "-" + name, Type: order.TrailingStop, Side: order.Short,
					Status: order.New, Amount: 2, Date: time.Now().Add(-time.Hour), LastUpdated: time.Now().Add(-time.Hour),
				}), "storing the order must not error")
				_, err := m.orderStore.futuresPositionController.GetPositionsForExchange(testExchange, asset.Futures, pairs[0])
				require.ErrorIs(t, err, futures.ErrPositionNotFound, "a resting trailing stop must open no position")
				m.processOrders(t.Context())
				positions, err := m.orderStore.futuresPositionController.GetPositionsForExchange(testExchange, asset.Futures, pairs[0])
				require.NoError(t, err, "GetPositionsForExchange must not error")
				require.Len(t, positions, 1, "the fill must open one position")
				assert.Equal(t, "2", positions[0].LatestSize.String(), "the position should have the order's size")
			})
		}
	}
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

func TestMergeReplacementReply(t *testing.T) {
	t.Parallel()
	pair := currency.NewPair(currency.NewCode("XXXXX"), currency.NewCode("YYYYY"))
	placed, observed := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 1, 0, time.UTC)
	storedID, derivedID := uuid.MustParse("2c065b5b-48b0-4f9b-bd00-21c47ee87cde"), uuid.MustParse("6f1c2d3e-4b5a-4c6d-8e7f-90a1b2c3d4e5")
	replied := order.Detail{
		Exchange: testExchange, AssetType: asset.Spot, Pair: pair, OrderID: "851", InternalOrderID: derivedID, ClientOrderID: "851-client", AccountID: "account", ClientID: "client",
		Side: order.Buy, Type: order.Limit, TimeInForce: order.GoodTillCancel, Status: order.New, Price: 105, Amount: 8, TriggerPrice: 95, RemainingAmount: 8, Date: placed, LastUpdated: placed,
	}
	with := func(change func(*order.Detail)) order.Detail {
		d := replied
		change(&d)
		return d
	}
	reported := func(change func(*order.Detail)) order.Detail {
		d := order.Detail{Exchange: testExchange, OrderID: "851", InternalOrderID: storedID, LastUpdated: observed}
		change(&d)
		return d
	}
	for _, tc := range []struct {
		name      string
		reported  order.Detail
		replied   order.Detail
		exp       order.Detail
		mergedNow bool
	}{
		{
			name: "takes the terms, identity and status the venue reports, keeping the reply's date",
			reported: reported(func(d *order.Detail) {
				d.AssetType, d.Type, d.Status, d.Price, d.Amount, d.TriggerPrice, d.TimeInForce, d.RemainingAmount, d.Date = asset.Margin, order.Market, order.Active, 115, 14, 80, order.ImmediateOrCancel, 14, observed
			}),
			replied: replied,
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.AssetType, d.Type, d.Status, d.Price, d.Amount, d.TriggerPrice, d.TimeInForce, d.RemainingAmount, d.LastUpdated = storedID, asset.Margin, order.Market, order.Active, 115, 14, 80, order.ImmediateOrCancel, 14, observed
			}),
		},
		{
			name: "takes the changes the venue reports at the reply's update time, dating them when merged",
			reported: reported(func(d *order.Detail) {
				d.Status, d.ExecutedAmount, d.RemainingAmount, d.LastUpdated = order.PartiallyFilled, 3, 5, placed
			}),
			replied: replied,
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Status, d.ExecutedAmount, d.RemainingAmount = storedID, order.PartiallyFilled, 3, 5
			}),
			mergedNow: true,
		},
		{
			name:     "keeps the terms and update time of the reply when the venue's report changes nothing",
			reported: reported(func(d *order.Detail) { d.Status = order.New }),
			replied:  replied,
			exp:      with(func(d *order.Detail) { d.InternalOrderID = storedID }),
		},
		{
			name:     "takes the venue's quote amount over the reply's, keeping the amount the venue reports none of",
			reported: reported(func(d *order.Detail) { d.Status, d.QuoteAmount = order.New, 150 }),
			replied:  with(func(d *order.Detail) { d.QuoteAmount, d.Amount = 100, 150 }),
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.QuoteAmount, d.Amount, d.LastUpdated = storedID, 150, 150, observed
			}),
		},
		{
			name: "takes the client order ID the venue reports and a pair the reply gives, whatever the venue's empty pair's format",
			reported: reported(func(d *order.Detail) {
				d.ClientOrderID, d.Pair, d.Status = "stored-client", currency.Pair{Delimiter: currency.DashDelimiter}, order.New
			}),
			replied: replied,
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.ClientOrderID, d.LastUpdated = storedID, "stored-client", observed
			}),
		},
		{
			name:     "takes the status and remainder the venue reports over a reply's partial fill, keeping the executed amount the venue gives none of",
			reported: reported(func(d *order.Detail) { d.Status, d.Amount, d.RemainingAmount = order.New, 8, 8 }),
			replied:  with(func(d *order.Detail) { d.Status, d.ExecutedAmount, d.RemainingAmount = order.PartiallyFilled, 2, 6 }),
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Status, d.ExecutedAmount, d.RemainingAmount, d.LastUpdated = storedID, order.New, 2, 8, observed
			}),
		},
		{
			name: "takes the fills the venue reports over those of a reply executed further",
			reported: reported(func(d *order.Detail) {
				d.Status, d.Amount, d.ExecutedAmount, d.RemainingAmount = order.PartiallyFilled, 6, 2, 2
			}),
			replied: with(func(d *order.Detail) { d.Status, d.ExecutedAmount, d.RemainingAmount = order.PartiallyFilled, 3, 5 }),
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Status, d.Amount, d.ExecutedAmount, d.RemainingAmount, d.LastUpdated = storedID, order.PartiallyFilled, 6, 2, 2, observed
			}),
		},
		{
			name:     "keeps the venue's fills and status over a reply's larger amount",
			reported: reported(func(d *order.Detail) { d.Status, d.ExecutedAmount, d.RemainingAmount = order.PartiallyFilled, 2, 6 }),
			replied:  with(func(d *order.Detail) { d.Amount, d.RemainingAmount = 10, 8 }),
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Status, d.Amount, d.ExecutedAmount, d.RemainingAmount, d.LastUpdated = storedID, order.PartiallyFilled, 10, 2, 6, observed
			}),
		},
		{
			name:     "keeps the pending cancellation the venue reports over a reply's partial fill",
			reported: reported(func(d *order.Detail) { d.Status, d.Amount, d.RemainingAmount = order.PendingCancel, 6, 6 }),
			replied:  with(func(d *order.Detail) { d.Status, d.ExecutedAmount, d.RemainingAmount = order.PartiallyFilled, 2, 6 }),
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Status, d.Amount, d.ExecutedAmount, d.RemainingAmount, d.LastUpdated = storedID, order.PendingCancel, 6, 2, 6, observed
			}),
		},
		{
			name:     "takes the live status the venue reports over a pending cancellation the reply reports, as a cancellation can be rejected",
			reported: reported(func(d *order.Detail) { d.Status, d.Amount, d.RemainingAmount = order.Active, 8, 8 }),
			replied:  with(func(d *order.Detail) { d.Status = order.PendingCancel }),
			exp:      with(func(d *order.Detail) { d.InternalOrderID, d.Status, d.LastUpdated = storedID, order.Active, observed }),
		},
		{
			name:     "keeps the remainder the venue reports without a total or an executed amount",
			reported: reported(func(d *order.Detail) { d.Status, d.RemainingAmount = order.PartiallyFilled, 2 }),
			replied:  replied,
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Status, d.RemainingAmount, d.LastUpdated = storedID, order.PartiallyFilled, 2, observed
			}),
		},
		{
			name:     "takes the executed amount the reply gives where the venue gives none",
			reported: reported(func(d *order.Detail) { d.Status, d.Amount, d.RemainingAmount = order.PartiallyFilled, 8, 2 }),
			replied:  with(func(d *order.Detail) { d.ExecutedAmount, d.RemainingAmount = 2, 6 }),
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Status, d.ExecutedAmount, d.RemainingAmount, d.LastUpdated = storedID, order.PartiallyFilled, 2, 2, observed
			}),
		},
		{
			name:     "takes the remainder the reply gives where the venue gives none",
			reported: reported(func(d *order.Detail) { d.Status, d.ExecutedAmount = order.PartiallyFilled, 3 }),
			replied:  with(func(d *order.Detail) { d.ExecutedAmount, d.RemainingAmount = 2, 6 }),
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Status, d.ExecutedAmount, d.RemainingAmount, d.LastUpdated = storedID, order.PartiallyFilled, 3, 6, observed
			}),
		},
		{
			name: "takes only the positive fills the venue reports",
			reported: reported(func(d *order.Detail) {
				d.Side, d.Status, d.Amount, d.ExecutedAmount, d.RemainingAmount = order.Sell, order.PartiallyFilled, -8, -2, -6
			}),
			replied: replied,
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Side, d.Status, d.LastUpdated = storedID, order.Sell, order.PartiallyFilled, observed
			}),
		},
		{
			name:     "keeps the reply's executed amount over a negative one the venue's report derives without a total",
			reported: reported(func(d *order.Detail) { d.Status, d.ExecutedAmount, d.RemainingAmount = order.PartiallyFilled, -6, 6 }),
			replied:  with(func(d *order.Detail) { d.Status, d.ExecutedAmount, d.RemainingAmount = order.PartiallyFilled, 2, 6 }),
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Status, d.ExecutedAmount, d.RemainingAmount = storedID, order.PartiallyFilled, 2, 6
			}),
		},
		{
			name:     "leaves nothing remaining of an order the venue reports filled, taking the executed amount the reply gives",
			reported: reported(func(d *order.Detail) { d.Status, d.Amount = order.Filled, 8 }),
			replied:  with(func(d *order.Detail) { d.Status, d.ExecutedAmount, d.RemainingAmount = order.PartiallyFilled, 2, 6 }),
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Status, d.ExecutedAmount, d.RemainingAmount, d.LastUpdated = storedID, order.Filled, 2, 0, observed
			}),
		},
		{
			name:     "takes the live status and fills the venue reports over those of a filled reply",
			reported: reported(func(d *order.Detail) { d.Status, d.ExecutedAmount, d.RemainingAmount = order.PartiallyFilled, 2, 6 }),
			replied:  with(func(d *order.Detail) { d.Status, d.ExecutedAmount, d.RemainingAmount = order.Filled, 8, 0 }),
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Status, d.ExecutedAmount, d.RemainingAmount, d.LastUpdated = storedID, order.PartiallyFilled, 2, 6, observed
			}),
		},
		{
			name:     "takes the live status the venue reports over a final one the reply reports",
			reported: reported(func(d *order.Detail) { d.Status = order.Active }),
			replied:  with(func(d *order.Detail) { d.Status = order.Cancelled }),
			exp:      with(func(d *order.Detail) { d.InternalOrderID, d.Status, d.LastUpdated = storedID, order.Active, observed }),
		},
		{
			name:     "keeps the final status and fills the venue reports over the reply's final status",
			reported: reported(func(d *order.Detail) { d.Status, d.Price, d.Amount, d.ExecutedAmount = order.Filled, 110, 8, 8 }),
			replied:  with(func(d *order.Detail) { d.Status, d.ExecutedAmount, d.RemainingAmount = order.Cancelled, 2, 6 }),
			exp: with(func(d *order.Detail) {
				d.InternalOrderID, d.Status, d.Price, d.ExecutedAmount, d.RemainingAmount, d.LastUpdated = storedID, order.Filled, 110, 8, 0, observed
			}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reported, replied := tc.reported, tc.replied
			before := time.Now()
			mergeReplacementReply(&reported, &replied)
			exp := tc.exp
			if tc.mergedNow {
				assert.WithinRange(t, replied.LastUpdated, before, time.Now(), "mergeReplacementReply should date a change reported at the reply's update time when it merges it")
				exp.LastUpdated = replied.LastUpdated
			}
			assert.Equal(t, exp, replied, "mergeReplacementReply should merge the venue's report into the replacement the reply derives as a report following the reply does")
			assert.Equal(t, tc.reported, reported, "mergeReplacementReply should leave the venue's report alone")
		})
	}
}

func TestIsReplaced(t *testing.T) {
	t.Parallel()
	s := &store{replaced: map[replacedOrder]bool{{exchange: "bitfinex", orderID: "850"}: true}}
	for _, tc := range []struct {
		name     string
		s        *store
		exchange string
		orderID  string
		exp      bool
	}{
		{"a replaced order", s, "bitfinex", "850", true},
		{"a replaced order of an exchange named in another case", s, "Bitfinex", "850", true},
		{"another order", s, "bitfinex", "851", false},
		{"another exchange's order of the same ID", s, "btc markets", "850", false},
		{"no replacements", &store{}, "bitfinex", "850", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.s.isReplaced(tc.exchange, tc.orderID), "isReplaced should report whether a modification replaced the exchange's order")
		})
	}
}

func TestGetOrdersToSync(t *testing.T) {
	t.Parallel()
	m := OrdersSetup(t)
	m.orderStore.replaced = make(map[replacedOrder]bool)
	for _, d := range []order.Detail{
		{OrderID: "active", Side: order.Buy, Status: order.Active, Amount: 1},
		{OrderID: "unknown", Side: order.Sell, Status: order.UnknownStatus},
		{OrderID: "pending-zero", Side: order.Buy, Status: order.PendingCancel},
		{OrderID: "pending-signed", Side: order.Buy, Status: order.PendingCancel, Amount: -2.5},
		{OrderID: "pending-filled", Side: order.Buy, Status: order.PendingCancel, Amount: 1, ExecutedAmount: 1},
		{OrderID: "pending-sell", Side: order.Sell, Status: order.PendingCancel},
		{OrderID: "active-zero", Side: order.Buy, Status: order.Active},
		{OrderID: "cancelled", Side: order.Buy, Status: order.Cancelled, Amount: 1},
		{OrderID: "replaced-open", Side: order.Buy, Status: order.PartiallyFilled},
		{OrderID: "replaced-sell", Side: order.Sell, Status: order.Active, Amount: -2.5},
		{OrderID: "replaced-final", Side: order.Buy, Status: order.Cancelled},
	} {
		d.Exchange = testExchange
		require.NoError(t, m.orderStore.add(&d), "add must not error")
		if strings.HasPrefix(d.OrderID, "replaced-") {
			m.orderStore.replaced[replacedOrder{exchange: strings.ToLower(testExchange), orderID: d.OrderID}] = true
		}
	}
	m.orderStore.Orders["another"] = []*order.Detail{
		{Exchange: "another", OrderID: "another-pending", Side: order.Buy, Status: order.PendingCancel},
		{Exchange: "another", OrderID: "another-unknown", Side: order.Sell, Status: order.UnknownStatus},
		{Exchange: "another", OrderID: "replaced-open", Side: order.Buy, Status: order.PartiallyFilled},
	}
	m.orderStore.Orders[strings.ToLower("MİX")] = []*order.Detail{{Exchange: "MİX", OrderID: "dotted-active", Side: order.Buy, Status: order.Active, Amount: 1}}
	m.orderStore.Orders["sandbox"] = []*order.Detail{{Exchange: "Sandbox", OrderID: "sandbox-active", Side: order.Buy, Status: order.Active, Amount: 1}}

	for _, tc := range []struct {
		name   string
		filter *order.Filter
		expIDs []string
	}{
		{"no filter", nil, []string{"active", "unknown", "pending-zero", "pending-signed", "pending-filled", "pending-sell", "replaced-open", "replaced-sell", "another-pending", "another-unknown", "dotted-active", "sandbox-active"}},
		{"an exchange filter", &order.Filter{Exchange: testExchange}, []string{"active", "unknown", "pending-zero", "pending-signed", "pending-filled", "pending-sell", "replaced-open", "replaced-sell"}},
		{"an exchange filter naming an exchange whose lower case is not its case folding", &order.Filter{Exchange: "MİX"}, []string{"dotted-active"}},
		{"an exchange filter whose case folding names another exchange", &order.Filter{Exchange: "ſandbox"}, nil},
		{"a side filter", &order.Filter{Side: order.Buy}, []string{"active", "unknown", "pending-zero", "pending-signed", "pending-filled", "replaced-open", "another-pending", "another-unknown", "dotted-active", "sandbox-active"}},
		{"an exchange and side filter", &order.Filter{Exchange: testExchange, Side: order.Buy}, []string{"active", "unknown", "pending-zero", "pending-signed", "pending-filled", "replaced-open"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var ids []string
			for _, d := range m.orderStore.getOrdersToSync(tc.filter) {
				ids = append(ids, d.OrderID)
			}
			assert.ElementsMatch(t, tc.expIDs, ids, "getOrdersToSync should return active and unknown orders, and those pending cancellation or replaced until final whatever their quantities")
		})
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

	t.Run("stores a spread order's negative price", func(t *testing.T) {
		t.Parallel()
		spreadPair := currency.NewPairWithDelimiter("BTC", "USDT_BTC-USDT-SWAP", currency.DashDelimiter)
		placed, reportTime := time.UnixMilli(1700000000000), time.UnixMilli(1700000001000)
		stored := &order.Detail{
			Exchange: testExchange, OrderID: "spread-1", Pair: spreadPair, AssetType: asset.Spread, Side: order.Buy, Type: order.Limit,
			Status: order.Active, Price: -5, Amount: 1, Date: placed, LastUpdated: placed,
		}
		s := &store{
			Orders:                    map[string][]*order.Detail{strings.ToLower(testExchange): {stored}},
			futuresPositionController: futures.SetupPositionController(),
		}
		require.NoError(t, s.updateExisting(&order.Detail{
			Exchange: testExchange, OrderID: "spread-1", Status: order.Filled, Price: -7, ExecutedAmount: 1, AverageExecutedPrice: -7.5, LastUpdated: reportTime,
		}), "updateExisting must not error")
		// The position tracker, which tracks spread orders as futures, lower-cases the stored order's exchange name
		exp := &order.Detail{
			Exchange: strings.ToLower(testExchange), OrderID: "spread-1", Pair: spreadPair, AssetType: asset.Spread, Side: order.Buy, Type: order.Limit,
			Status: order.Filled, Price: -7, Amount: 1, ExecutedAmount: 1, AverageExecutedPrice: -7.5, Date: placed, LastUpdated: reportTime,
		}
		assert.Equal(t, exp, s.Orders[strings.ToLower(testExchange)][0], "updateExisting should store the spread order's negative prices")
	})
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
