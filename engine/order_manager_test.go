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

// sweepExchange lists its open orders by asset, apart from an unlisted asset's, and records the orders looked up and the
// assets whose positions are requested
type sweepExchange struct {
	omfExchange
	pairs    map[asset.Item]currency.Pairs
	features exchange.FeaturesSupported
	open     order.FilteredOrders
	unlisted asset.Item
	listErr  error // of the unlisted asset
	tracked  asset.Items
	trackErr error
	m        sync.Mutex
	lookups  []string
}

func (f *sweepExchange) GetAssetTypes(bool) asset.Items {
	return asset.Items{asset.Futures, asset.Spot}
}

func (f *sweepExchange) GetEnabledPairs(a asset.Item) (currency.Pairs, error) {
	return f.pairs[a], nil
}

func (f *sweepExchange) GetSupportedFeatures() exchange.FeaturesSupported {
	return f.features
}

func (f *sweepExchange) GetActiveOrders(_ context.Context, req *order.MultiOrderRequest) (order.FilteredOrders, error) {
	if req.AssetType == f.unlisted {
		return nil, f.listErr
	}
	return slices.DeleteFunc(slices.Clone(f.open), func(o order.Detail) bool {
		return o.AssetType != req.AssetType || !req.Pairs.Contains(o.Pair, true)
	}), nil
}

func (f *sweepExchange) GetFuturesPositionOrders(_ context.Context, req *futures.PositionsRequest) ([]futures.PositionResponse, error) {
	f.tracked = append(f.tracked, req.Asset)
	return nil, f.trackErr
}

func (f *sweepExchange) GetOrderInfo(ctx context.Context, orderID string, pair currency.Pair, assetType asset.Item) (*order.Detail, error) {
	f.m.Lock()
	defer f.m.Unlock()
	f.lookups = append(f.lookups, orderID)
	return f.omfExchange.GetOrderInfo(ctx, orderID, pair, assetType)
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
	case "4", "5":
		// Position tracking takes only a futures order with its side and date
		return &order.Detail{
			Exchange:    testExchange,
			Pair:        pair,
			AssetType:   assetType,
			Amount:      2.0,
			Side:        order.Short,
			Status:      order.Cancelled,
			Date:        time.Now(),
			LastUpdated: time.Now(),
			OrderID:     orderID,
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

func TestStoreModifyExisting(t *testing.T) {
	t.Parallel()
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

	for _, tc := range []struct {
		name   string
		stored order.Detail
		reply  order.ModifyResponse
		// exp is the order once modified, none when it must stay as stored
		exp *order.Detail
	}{
		{
			name:   "a reply that comes after the stream reported the order filled",
			stored: order.Detail{OrderID: "901", Status: order.Filled, Price: 16, Amount: 2, ExecutedAmount: 2},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.New, Price: 16, Amount: 2, RemainingAmount: 2},
		},
		{
			name:   "a reply without an ID that comes after the stream reported the order cancelled",
			stored: order.Detail{OrderID: "901", Status: order.Cancelled, Price: 8, Amount: 2, ExecutedAmount: 1},
			reply:  order.ModifyResponse{Status: order.PartiallyFilled, Price: 16, Amount: 3, RemainingAmount: 2},
		},
		{
			name:   "a reply that comes after the stream reported the order cancelled with an amount remaining",
			stored: order.Detail{OrderID: "901", Status: order.Cancelled, Price: 8, Amount: 2, RemainingAmount: 1},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.New, Price: 16, Amount: 3, RemainingAmount: 3},
		},
		{
			name:   "a reply that comes after the stream reported the order part filled, then cancelled",
			stored: order.Detail{OrderID: "901", Status: order.PartiallyFilledCancelled, Price: 8, Amount: 2, ExecutedAmount: 1},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 3, RemainingAmount: 2},
		},
		{
			name:   "a reply that comes after the stream reported the order closed",
			stored: order.Detail{OrderID: "901", Status: order.Closed, Price: 8, Amount: 2, ExecutedAmount: 2},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.New, Price: 16, Amount: 3, RemainingAmount: 3},
		},
		{
			name:   "a reply that comes after the stream reported the order rejected",
			stored: order.Detail{OrderID: "901", Status: order.Rejected, Price: 8, Amount: 2},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.New, Price: 16, Amount: 3, RemainingAmount: 3},
		},
		{
			name:   "a reply that reports another end than the stream did",
			stored: order.Detail{OrderID: "901", Status: order.Expired, Price: 16, Amount: 2, ExecutedAmount: 1},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.Cancelled, Price: 16, Amount: 2, RemainingAmount: 1},
		},
		{
			name:   "a reply without a status that comes after the stream reported the order filled",
			stored: order.Detail{OrderID: "901", Status: order.Filled, Price: 16, Amount: 2, ExecutedAmount: 2},
			reply:  order.ModifyResponse{OrderID: "901", Price: 17},
		},
		{
			name:   "a reply that comes after the stream reported a fill",
			stored: order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, ExecutedAmount: 1, RemainingAmount: 3},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.New, Price: 16, Amount: 4, RemainingAmount: 4},
		},
		{
			name:   "a reply without an ID that comes after the stream reported a fill",
			stored: order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, ExecutedAmount: 1, RemainingAmount: 3},
			reply:  order.ModifyResponse{Status: order.New, Price: 16, Amount: 4, RemainingAmount: 4},
		},
		{
			name:   "a reply that comes after the second fill",
			stored: order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, ExecutedAmount: 3.5, RemainingAmount: 0.5},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, RemainingAmount: 3},
		},
		{
			name:   "a reply that comes after a fill known by its remainder alone",
			stored: order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, RemainingAmount: 3},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.New, Price: 16, Amount: 4, RemainingAmount: 4},
		},
		{
			name:   "a new price for a part filled order",
			stored: order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 8, Amount: 4, ExecutedAmount: 1, RemainingAmount: 3},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, RemainingAmount: 3},
			exp:    &order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, ExecutedAmount: 1, RemainingAmount: 3},
		},
		{
			name:   "a new amount for a part filled order",
			stored: order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, ExecutedAmount: 1, RemainingAmount: 3},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 5, RemainingAmount: 4},
			exp:    &order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 5, ExecutedAmount: 1, RemainingAmount: 4},
		},
		{
			name:   "a new price for a part filled order, without its remainder",
			stored: order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 8, Amount: 4, ExecutedAmount: 1, RemainingAmount: 3},
			reply:  order.ModifyResponse{OrderID: "901", Price: 16, Amount: 4},
			exp:    &order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, ExecutedAmount: 1, RemainingAmount: 3},
		},
		{
			name:   "a reply with a fill the stream has yet to report",
			stored: order.Detail{OrderID: "901", Status: order.New, Price: 8, Amount: 4, RemainingAmount: 4},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, RemainingAmount: 3},
			exp:    &order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, RemainingAmount: 3},
		},
		{
			name:   "a new price for a part filled order whose remainder is not known",
			stored: order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 8, Amount: 4, ExecutedAmount: 1},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, RemainingAmount: 3},
			exp:    &order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 4, ExecutedAmount: 1, RemainingAmount: 3},
		},
		{
			name:   "a new price for an order whose remainder is not known",
			stored: order.Detail{OrderID: "901", Status: order.New, Price: 8, Amount: 4},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.New, Price: 16, Amount: 4, RemainingAmount: 4},
			exp:    &order.Detail{OrderID: "901", Status: order.New, Price: 16, Amount: 4, RemainingAmount: 4},
		},
		{
			name:   "a new order in place of a part filled one",
			stored: order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 8, Amount: 4, RemainingAmount: 3},
			reply:  order.ModifyResponse{OrderID: "902", Status: order.New, Price: 16, Amount: 4, RemainingAmount: 4},
			exp:    &order.Detail{OrderID: "902", Status: order.New, Price: 16, Amount: 4, RemainingAmount: 4},
		},
		{
			name:   "a new order in place of a cancelled one",
			stored: order.Detail{OrderID: "901", Status: order.Cancelled, Price: 8, Amount: 2},
			reply:  order.ModifyResponse{OrderID: "902", Status: order.New, Price: 16, Amount: 3, RemainingAmount: 3},
			exp:    &order.Detail{OrderID: "902", Status: order.New, Price: 16, Amount: 3, RemainingAmount: 3},
		},
		{
			name:   "an order that filled at once in place of a cancelled one",
			stored: order.Detail{OrderID: "901", Status: order.Cancelled, Price: 8, Amount: 2},
			reply:  order.ModifyResponse{OrderID: "902", Status: order.Filled, Price: 16, Amount: 3},
			exp:    &order.Detail{OrderID: "902", Status: order.Filled, Price: 16, Amount: 3},
		},
		{
			name:   "a new order without a status in place of an open one",
			stored: order.Detail{OrderID: "901", Status: order.New, Price: 8, Amount: 2, RemainingAmount: 2},
			reply:  order.ModifyResponse{OrderID: "902", Price: 16},
			exp:    &order.Detail{OrderID: "902", Status: order.New, Price: 16, Amount: 2, RemainingAmount: 2},
		},
		{
			name:   "a new order without a status or an amount in place of a cancelled one",
			stored: order.Detail{OrderID: "901", Status: order.Cancelled, Price: 8, Amount: 2},
			reply:  order.ModifyResponse{OrderID: "902", Price: 16},
			exp:    &order.Detail{OrderID: "902", Price: 16, Amount: 2},
		},
		{
			name:   "a new order without a status or an amount in place of one cancelled after executing in part",
			stored: order.Detail{OrderID: "901", Status: order.Cancelled, Price: 8, Amount: 2, ExecutedAmount: 1, RemainingAmount: 1},
			reply:  order.ModifyResponse{OrderID: "902", Price: 16},
			exp:    &order.Detail{OrderID: "902", Price: 16, Amount: 2, ExecutedAmount: 1, RemainingAmount: 1},
		},
		{
			name:   "a new order without a status in place of a filled one",
			stored: order.Detail{OrderID: "901", Status: order.Filled, Price: 8, Amount: 2},
			reply:  order.ModifyResponse{OrderID: "902", Price: 16, Amount: 3, RemainingAmount: 3},
			exp:    &order.Detail{OrderID: "902", Price: 16, Amount: 3, RemainingAmount: 3},
		},
		{
			name:   "a new order without a status in place of an expired one",
			stored: order.Detail{OrderID: "901", Status: order.Expired, Price: 8, Amount: 2},
			reply:  order.ModifyResponse{OrderID: "902", Price: 16, Amount: 3, RemainingAmount: 3},
			exp:    &order.Detail{OrderID: "902", Price: 16, Amount: 3, RemainingAmount: 3},
		},
		{
			name:   "an order that is still open",
			stored: order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 8, Amount: 2, ExecutedAmount: 1, RemainingAmount: 1},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 3, RemainingAmount: 2},
			exp:    &order.Detail{OrderID: "901", Status: order.PartiallyFilled, Price: 16, Amount: 3, ExecutedAmount: 1, RemainingAmount: 2},
		},
		{
			name:   "an open order stored without an amount",
			stored: order.Detail{OrderID: "901", Status: order.New, Price: 8},
			reply:  order.ModifyResponse{OrderID: "901", Status: order.New, Price: 16, Amount: 3, RemainingAmount: 3},
			exp:    &order.Detail{OrderID: "901", Status: order.New, Price: 16, Amount: 3, RemainingAmount: 3},
		},
	} {
		for _, clientOrderID := range []string{"", "client-901"} {
			t.Run(tc.name+map[string]string{"client-901": ", stored with a client order ID"}[clientOrderID], func(t *testing.T) {
				t.Parallel()
				stored, reply := tc.stored, tc.reply
				stored.ClientOrderID, reply.Exchange = clientOrderID, testExchange
				s := store{Orders: map[string][]*order.Detail{strings.ToLower(testExchange): {{OrderID: "900", Status: order.Filled}, &stored}}}
				exp := stored
				require.NoError(t, s.modifyExisting("901", &reply), "modifyExisting must not error")
				if tc.exp != nil {
					exp = *tc.exp
					exp.ClientOrderID, exp.LastUpdated = clientOrderID, stored.LastUpdated
				}
				assert.Equal(t, exp, stored, "modifyExisting should leave the expected order")
				assert.Equal(t, tc.exp == nil, stored.LastUpdated.IsZero(), "modifyExisting should date the order only when it modifies it")
			})
		}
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

func TestOrderManagerProcessSubmittedOrder(t *testing.T) {
	t.Parallel()
	// An order the WS stored before processSubmittedOrder, from an update without the values submitted, as an order
	// list's updates are, takes them from the submission while keeping its own status, fills and times
	t.Run("streamed without submitted values", func(t *testing.T) {
		t.Parallel()
		streamedAt := time.Date(2026, 10, 16, 1, 2, 3, 0, time.UTC)
		submitted := &order.SubmitResponse{
			Exchange:      testExchange,
			OrderID:       "1930",
			ClientOrderID: "submitted-client",
			ClientID:      "gct",
			Type:          order.Limit,
			Side:          order.Sell,
			TimeInForce:   order.GoodTillCancel,
			Pair:          btcusdPair,
			AssetType:     asset.Spot,
			Price:         3,
			Amount:        2,
			QuoteAmount:   6,
			TriggerPrice:  1,
			Leverage:      1,
			Status:        order.New,
			Date:          streamedAt.Add(-time.Second),
			LastUpdated:   streamedAt.Add(-time.Second),
			Fee:           0.2,
			Cost:          9,
			Trades:        []order.TradeHistory{{TID: "submitted-trade", Price: 3, Amount: 2}},
		}
		for _, tc := range []struct {
			name     string
			streamed *order.Detail
			exp      *order.Detail
			active   int
			typed    bool // whether the update carries the order's margin type
		}{
			{
				name: "order list",
				streamed: &order.Detail{
					Exchange:       testExchange,
					OrderID:        "1930",
					ClientOrderID:  "streamed-list",
					Type:           order.OCO,
					Status:         order.Active,
					AssetType:      asset.Spot,
					Pair:           btcusdPair,
					ExecutedAmount: 0.5,
					Date:           streamedAt,
					LastUpdated:    streamedAt,
				},
				exp: &order.Detail{
					Exchange:       testExchange,
					OrderID:        "1930",
					ClientOrderID:  "streamed-list",
					ClientID:       "gct",
					Type:           order.OCO,
					Side:           order.Sell,
					TimeInForce:    order.GoodTillCancel,
					Status:         order.Active,
					AssetType:      asset.Spot,
					Pair:           btcusdPair,
					Price:          3,
					Amount:         2,
					QuoteAmount:    6,
					TriggerPrice:   1,
					Leverage:       1,
					ExecutedAmount: 0.5,
					Date:           streamedAt,
					LastUpdated:    streamedAt,
				},
				active: 1,
			},
			{
				name:  "order without a type, its pair formatted otherwise",
				typed: true,
				streamed: &order.Detail{
					Exchange:             testExchange,
					OrderID:              "1930",
					ClientID:             "streamed-client",
					Side:                 order.Buy,
					TimeInForce:          order.ImmediateOrCancel,
					Status:               order.PartiallyFilled,
					AssetType:            asset.Spot,
					Pair:                 btcusdPair.Format(currency.PairFormat{Delimiter: "/"}),
					Price:                5,
					Amount:               4,
					QuoteAmount:          20,
					TriggerPrice:         7,
					Leverage:             2,
					ExecutedAmount:       1,
					AverageExecutedPrice: 5,
					Cost:                 5,
					Fee:                  0.01,
					Trades:               []order.TradeHistory{{TID: "streamed-trade", Price: 5, Amount: 1}},
					Date:                 streamedAt,
					LastUpdated:          streamedAt,
				},
				exp: &order.Detail{
					Exchange:             testExchange,
					OrderID:              "1930",
					ClientOrderID:        "submitted-client",
					ClientID:             "streamed-client",
					Type:                 order.Limit,
					Side:                 order.Buy,
					TimeInForce:          order.ImmediateOrCancel,
					Status:               order.PartiallyFilled,
					AssetType:            asset.Spot,
					Pair:                 btcusdPair.Format(currency.PairFormat{Delimiter: "/"}),
					Price:                5,
					Amount:               4,
					QuoteAmount:          20,
					TriggerPrice:         7,
					Leverage:             2,
					ExecutedAmount:       1,
					AverageExecutedPrice: 5,
					Cost:                 5,
					Fee:                  0.01,
					Trades:               []order.TradeHistory{{TID: "streamed-trade", Price: 5, Amount: 1}},
					Date:                 streamedAt,
					LastUpdated:          streamedAt,
				},
				active: 1,
			},
			{
				name: "filled order without its side or amounts",
				streamed: &order.Detail{
					Exchange:             testExchange,
					OrderID:              "1930",
					Type:                 order.Limit,
					Status:               order.Filled,
					AssetType:            asset.Spot,
					Pair:                 btcusdPair,
					ExecutedAmount:       2,
					AverageExecutedPrice: 3,
					Cost:                 6,
					Fee:                  0.1,
					Trades:               []order.TradeHistory{{TID: "streamed-fill", Price: 3, Amount: 2}},
					Date:                 streamedAt,
					LastUpdated:          streamedAt,
				},
				exp: &order.Detail{
					Exchange:             testExchange,
					OrderID:              "1930",
					ClientOrderID:        "submitted-client",
					ClientID:             "gct",
					Type:                 order.Limit,
					Side:                 order.Sell,
					TimeInForce:          order.GoodTillCancel,
					Status:               order.Filled,
					AssetType:            asset.Spot,
					Pair:                 btcusdPair,
					Price:                3,
					Amount:               2,
					QuoteAmount:          6,
					TriggerPrice:         1,
					Leverage:             1,
					ExecutedAmount:       2,
					AverageExecutedPrice: 3,
					Cost:                 6,
					Fee:                  0.1,
					Trades:               []order.TradeHistory{{TID: "streamed-fill", Price: 3, Amount: 2}},
					Date:                 streamedAt,
					LastUpdated:          streamedAt,
				},
			},
		} {
			for _, account := range []struct {
				name                string
				asset               asset.Item
				submitted, streamed margin.Type
			}{
				{name: "spot", asset: asset.Spot},
				{name: "cross margin", asset: asset.Margin, submitted: margin.Multi, streamed: margin.Isolated},
				{name: "isolated margin", asset: asset.Margin, submitted: margin.Isolated, streamed: margin.Multi},
			} {
				t.Run(tc.name+", "+account.name, func(t *testing.T) {
					t.Parallel()
					submission, streamed, exp := *submitted, tc.streamed.CopyToPointer(), tc.exp.CopyToPointer()
					submission.AssetType, streamed.AssetType, exp.AssetType = account.asset, account.asset, account.asset
					submission.MarginType, exp.MarginType = account.submitted, account.submitted
					if tc.typed {
						streamed.MarginType, exp.MarginType = account.streamed, account.streamed
					}
					m := OrdersSetup(t)
					require.NoError(t, m.orderStore.add(streamed), "add must not error")
					exp.InternalOrderID = streamed.InternalOrderID
					resp, err := m.processSubmittedOrder(&submission)
					require.NoError(t, err, "processSubmittedOrder must not error")
					stored, err := m.orderStore.getByExchangeAndID(testExchange, "1930")
					require.NoError(t, err, "getByExchangeAndID must not error")
					assert.Equal(t, exp, stored, "the stored order should take only the submitted values the stream left unset")
					assert.Equal(t, exp, resp.Detail, "processSubmittedOrder should return the stored order")
					assert.Len(t, m.orderStore.getActiveOrders(nil), tc.active, "the order should be active only while it is open")
					resp.Detail.Price = 99
					after, err := m.orderStore.getByExchangeAndID(testExchange, "1930")
					require.NoError(t, err, "reading the stored order after changing the response must not error")
					assert.Equal(t, exp, after, "changing the returned copy should leave the stored order unchanged")
				})
			}
		}
	})

	// A submission whose ID a stored order of another asset or pair has, as venues number some orders alike and streams
	// can label an order with another asset, leaves that order as it is stored and returns it, as the order manager did
	// before submissions filled in streamed orders
	t.Run("stored for another asset or pair", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			asset asset.Item
			pair  currency.Pair
		}{
			{name: "another asset", asset: asset.Futures, pair: btcusdPair},
			{name: "another pair", asset: asset.Spot, pair: currency.NewPair(currency.ETH, currency.USD)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := OrdersSetup(t)
				streamed := &order.Detail{Exchange: testExchange, OrderID: "77", ClientOrderID: "spot-list", Type: order.OCO, Status: order.Active, AssetType: asset.Spot, Pair: btcusdPair}
				require.NoError(t, m.orderStore.add(streamed.CopyToPointer()), "add must not error")
				resp, err := m.processSubmittedOrder(&order.SubmitResponse{Exchange: testExchange, OrderID: "77", ClientOrderID: "submitted", Type: order.Limit, Side: order.Sell, AssetType: tc.asset, Pair: tc.pair, Price: 3, Amount: 2, Status: order.New})
				require.NoError(t, err, "processSubmittedOrder must not error")
				stored, err := m.orderStore.getByExchangeAndID(testExchange, "77")
				require.NoError(t, err, "getByExchangeAndID must not error")
				streamed.InternalOrderID = stored.InternalOrderID
				assert.Equal(t, streamed, stored, "the stored order should be left as it is")
				assert.Equal(t, streamed, resp.Detail, "processSubmittedOrder should return the stored order")
				resp.Detail.Price = 99
				after, err := m.orderStore.getByExchangeAndID(testExchange, "77")
				require.NoError(t, err, "reading the stored order after changing the response must not error")
				assert.Equal(t, streamed, after, "changing the returned copy should leave the stored order unchanged")
			})
		}
	})

	// A submission filling in an order a websocket update stored first leaves the order the websocket handler added
	// alone, as the handler reads it after storing it
	t.Run("streamed first", func(t *testing.T) {
		t.Parallel()
		m := OrdersSetup(t)
		wr, err := setupWebsocketRoutineManager(m.orderStore.exchangeManager, m, &SyncManager{}, &currency.Config{CurrencyPairFormat: &currency.PairFormat{}}, false)
		require.NoError(t, err, "setupWebsocketRoutineManager must not error")
		wr.state.Store(readyState)
		var wg sync.WaitGroup
		wg.Go(func() {
			streamed := &order.Detail{Exchange: testExchange, OrderID: "1930", Type: order.OCO, Status: order.Active, AssetType: asset.Spot, Pair: btcusdPair}
			assert.NoError(t, wr.websocketDataHandler(testExchange, streamed), "websocketDataHandler should not error")
		})
		wg.Go(func() {
			// The submission returns once the stream has stored the order, whether or not the handler has finished with it
			if !assert.Eventually(t, func() bool {
				return m.orderStore.exists(&order.Detail{Exchange: testExchange, OrderID: "1930"})
			}, 5*time.Second, time.Millisecond, "the websocket handler should store the order") {
				return
			}
			_, err := m.processSubmittedOrder(&order.SubmitResponse{Exchange: testExchange, OrderID: "1930", Type: order.OCO, Side: order.Sell, AssetType: asset.Spot, Pair: btcusdPair, Price: 3, Amount: 2, Status: order.Active})
			assert.NoError(t, err, "processSubmittedOrder should not error")
		})
		wg.Wait()
	})
}

// TestStoreFillSubmitted ensures that a submission fills the stored order under the store's lock, as updates do
func TestStoreFillSubmitted(t *testing.T) {
	t.Parallel()
	m := OrdersSetup(t)
	require.NoError(t, m.orderStore.add(&order.Detail{Exchange: testExchange, OrderID: "1930", Status: order.Active, AssetType: asset.Spot, Pair: btcusdPair}), "add must not error")
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		// Each update changes the price, so it writes the stored order the submission reads
		for i := range 100 {
			assert.NoError(t, m.orderStore.updateExisting(&order.Detail{Exchange: testExchange, OrderID: "1930", Status: order.Active, AssetType: asset.Spot, Pair: btcusdPair, Side: order.Buy, Price: float64(i + 1), Amount: 2}), "updateExisting should not error")
		}
	})
	wg.Go(func() {
		<-start
		for range 100 {
			assert.NotNil(t, m.orderStore.fillSubmitted(&order.Detail{Exchange: testExchange, OrderID: "1930", AssetType: asset.Spot, Pair: btcusdPair, Type: order.Limit, Side: order.Buy, Price: 3, Amount: 2}), "fillSubmitted should find the stored order")
		}
	})
	close(start)
	wg.Wait()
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
	t.Parallel()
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
	require.NoError(t, m.orderStore.add(&order.Detail{
		Exchange:    testExchange,
		Pair:        pairs[0],
		AssetType:   asset.Futures,
		Type:        order.StopMarket,
		Side:        order.Short,
		Status:      order.New,
		LastUpdated: time.Now().Add(-time.Hour),
		OrderID:     "5",
		Date:        time.Now(),
	}), "add must not error")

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

	// Order 4 is a futures order, whose exchange name position tracking lower-cases, and is not returned by
	// exch.GetActiveOrders(). It will be fetched by exch.GetOrderInfo(), which will say it is cancelled
	res, err = m.GetOrdersFiltered(&order.Filter{OrderID: "4"})
	require.NoError(t, err, "GetOrdersFiltered must not error")
	require.Len(t, res, 1, "GetOrdersFiltered must return the futures order")
	assert.Equal(t, "bitstamp", res[0].Exchange, "position tracking should lower-case the futures order's exchange name")
	assert.Equal(t, order.Cancelled, res[0].Status, "processOrders should update the futures order")

	// Order 5 is a futures stop that closes a whole position, so it has no amount. exch.GetActiveOrders() no longer
	// returns it, and exch.GetOrderInfo() will say it is cancelled
	res, err = m.GetOrdersFiltered(&order.Filter{OrderID: "5"})
	require.NoError(t, err, "GetOrdersFiltered must not error")
	require.Len(t, res, 1, "GetOrdersFiltered must return the futures stop")
	assert.Equal(t, order.Cancelled, res[0].Status, "processOrders should update a futures stop without an amount")

	spotOnly, futuresOnly := currency.NewPair(currency.LTC, currency.USD), currency.NewPair(currency.ETH, currency.USD)
	shared := map[asset.Item]currency.Pairs{asset.Spot: {pairs[0], spotOnly}, asset.Futures: {pairs[0], futuresOnly}}
	for _, tc := range []struct {
		name     string
		pairs    map[asset.Item]currency.Pairs
		unlisted asset.Item
		listErr  error
		tracked  asset.Items // whose positions' orders the exchange doesn't give
		trackErr error
		noLookup bool
		exp      []string
		added    bool // the listed order that isn't stored yet
	}{
		{name: "every listing answers", pairs: shared, exp: []string{"spot", "futures", "no asset", "asset not enabled", "pair of spot alone", "pair of futures alone"}, added: true},
		{name: "the futures listing fails", pairs: shared, unlisted: asset.Futures, listErr: common.ErrNoResponse, exp: []string{"spot", "futures", "listed futures", "no asset", "asset not enabled", "pair of spot alone"}, added: true},
		{name: "the futures listing is empty", pairs: shared, unlisted: asset.Futures, exp: []string{"spot", "futures", "listed futures", "listed on a pair of futures alone", "no asset", "asset not enabled", "pair of spot alone", "pair of futures alone"}, added: true},
		{name: "the futures positions' orders are not given", pairs: shared, tracked: asset.Items{asset.Futures}, trackErr: common.ErrNotYetImplemented, exp: []string{"spot", "futures", "no asset", "asset not enabled", "pair of spot alone", "pair of futures alone"}, added: true},
		{name: "the futures positions' orders are refused", pairs: shared, tracked: asset.Items{asset.Futures}, trackErr: common.ErrNoResponse, exp: []string{"spot", "futures", "no asset", "asset not enabled", "pair of spot alone", "pair of futures alone"}, added: true},
		{name: "the exchange looks up no orders", pairs: shared, noLookup: true, added: true},
		{name: "one order on one pair with none listed", pairs: map[asset.Item]currency.Pairs{asset.Spot: {spotOnly}}, exp: []string{"pair of spot alone"}},
	} {
		t.Run("orders on pairs that assets share/"+tc.name, func(t *testing.T) {
			t.Parallel()
			sweep := &sweepExchange{omfExchange: fakeExchange, pairs: tc.pairs, unlisted: tc.unlisted, listErr: tc.listErr, trackErr: tc.trackErr}
			sweep.features.RESTCapabilities.GetOrder = !tc.noLookup
			sweep.features.FuturesCapabilities.OrderManagerPositionTracking = tc.tracked != nil
			em := NewExchangeManager()
			require.NoError(t, em.Add(sweep), "Add must not error")
			other, err := em.NewExchangeByName("Bitfinex")
			require.NoError(t, err, "NewExchangeByName must not error")
			other.SetDefaults()
			require.NoError(t, em.Add(other), "Add must not error")
			m, err := SetupOrderManager(em, &CommunicationManager{}, &wg, &config.OrderManager{ActivelyTrackFuturesPositions: tc.tracked != nil, FuturesTrackingSeekDuration: time.Hour})
			require.NoError(t, err, "SetupOrderManager must not error")
			m.started.Store(true)
			for _, o := range []order.Detail{
				{OrderID: "another exchange's", Exchange: other.GetName(), AssetType: asset.Spot, Pair: pairs[0]},
				{OrderID: "listed spot", AssetType: asset.Spot, Pair: pairs[0]},
				{OrderID: "listed spot not stored", AssetType: asset.Spot, Pair: pairs[0]},
				{OrderID: "listed futures", AssetType: asset.Futures, Pair: pairs[0]},
				{OrderID: "listed on a pair of futures alone", AssetType: asset.Futures, Pair: futuresOnly},
				{OrderID: "spot", AssetType: asset.Spot, Pair: pairs[0]},
				{OrderID: "futures", AssetType: asset.Futures, Pair: pairs[0]},
				{OrderID: "no asset", Pair: pairs[0]},
				{OrderID: "asset not enabled", AssetType: asset.Margin, Pair: pairs[0]},
				{OrderID: "pair of spot alone", AssetType: asset.Futures, Pair: spotOnly},
				{OrderID: "pair of futures alone", AssetType: asset.Spot, Pair: futuresOnly},
			} {
				o.Exchange = cmp.Or(o.Exchange, testExchange)
				o.Amount, o.Side, o.Status = 2, order.Buy, order.Open
				o.Date, o.LastUpdated = time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
				if strings.HasPrefix(o.OrderID, "listed ") {
					sweep.open = append(sweep.open, o)
				}
				if o.OrderID != "listed spot not stored" {
					require.NoError(t, m.orderStore.add(&o), "add must not error")
				}
			}

			m.processOrders(t.Context())
			assert.ElementsMatch(t, tc.exp, sweep.lookups, "processOrders should look up once each order that no listing shows")
			assert.Equal(t, tc.tracked, sweep.tracked, "processOrders should request the positions of each futures asset it tracks")
			assert.Equal(t, tc.added, m.Exists(&order.Detail{Exchange: testExchange, OrderID: "listed spot not stored"}), "processOrders should store each order a listing shows")
		})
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
	t.Parallel()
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

	for _, tc := range []struct {
		name             string
		asset            asset.Item
		amount, executed float64
		status           order.Status
		exp              int
	}{
		{name: "resting spot order", asset: asset.Spot, amount: 1, status: order.New, exp: 1},
		{name: "resting spot order without an amount", asset: asset.Spot, status: order.New},
		{name: "resting futures order without an amount", asset: asset.USDTMarginedFutures, status: order.New, exp: 1},
		{name: "finished futures order without an amount", asset: asset.USDTMarginedFutures, status: order.Closed},
		{name: "futures order of unknown status", asset: asset.USDTMarginedFutures, amount: 1, exp: 1},
		{name: "futures order of unknown status without an amount", asset: asset.USDTMarginedFutures, exp: 1},
		{name: "futures order of unknown status executed in part", asset: asset.USDTMarginedFutures, amount: 3, executed: 1, exp: 1},
		{name: "futures order of unknown status wholly executed", asset: asset.USDTMarginedFutures, amount: 3, executed: 3, exp: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := OrdersSetup(t)
			d := &order.Detail{Exchange: testExchange, AssetType: tc.asset, Pair: currency.NewBTCUSDT(), Type: order.StopMarket, Side: order.Sell, Status: tc.status, Amount: tc.amount, ExecutedAmount: tc.executed, OrderID: "Test1", Date: time.Now()}
			require.NoError(t, m.orderStore.add(d), "add must not error")
			assert.Len(t, m.orderStore.getActiveOrders(nil), tc.exp, "getActiveOrders should return an order while it is open or its status unknown")
			for _, f := range []struct {
				name    string
				filter  order.Filter
				matches bool
			}{
				{name: "nothing else", matches: true},
				{name: "its side", filter: order.Filter{Side: order.Sell}, matches: true},
				{name: "any side, type and status", filter: order.Filter{Side: order.AnySide, Type: order.AnyType, Status: order.AnyStatus}, matches: true},
				{name: "another side", filter: order.Filter{Side: order.Buy}},
				{name: "another pair", filter: order.Filter{Pair: currency.NewBTCUSD()}},
				{name: "another asset", filter: order.Filter{AssetType: asset.CoinMarginedFutures}},
				{name: "another type", filter: order.Filter{Type: order.Limit}},
				{name: "another status", filter: order.Filter{Status: order.PartiallyFilled}},
				{name: "another order ID", filter: order.Filter{OrderID: "Test2"}},
				{name: "another client order ID", filter: order.Filter{ClientOrderID: "Test2"}},
				{name: "another client ID", filter: order.Filter{ClientID: "Test2"}},
				{name: "another internal order ID", filter: order.Filter{InternalOrderID: uuid.New()}},
				{name: "another account ID", filter: order.Filter{AccountID: "Test2"}},
			} {
				for _, exchange := range []string{"", testExchange} {
					t.Run(f.name+map[bool]string{false: " on any exchange", true: " on its exchange"}[exchange != ""], func(t *testing.T) {
						t.Parallel()
						filter, exp := f.filter, 0
						filter.Exchange = exchange
						if f.matches {
							exp = tc.exp
						}
						assert.Len(t, m.orderStore.getActiveOrders(&filter), exp, "getActiveOrders should return an order that matches the filter while it is open or its status unknown")
					})
				}
			}
		})
	}
}

func TestIsOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		d    order.Detail
		exp  bool
	}{
		{name: "part filled", d: order.Detail{Amount: 2, ExecutedAmount: 1, Status: order.PartiallyFilled}, exp: true},
		{name: "wholly executed futures stop", d: order.Detail{AssetType: asset.CoinMarginedFutures, Type: order.StopMarket, Amount: 2, ExecutedAmount: 2, Status: order.Active}},
		{name: "cancelled", d: order.Detail{Amount: 2, Status: order.Cancelled}},
		{name: "resting futures stop without an amount", d: order.Detail{AssetType: asset.CoinMarginedFutures, Type: order.StopMarket, Status: order.New}, exp: true},
		{name: "resting futures take profit without an amount", d: order.Detail{AssetType: asset.USDTMarginedFutures, Type: order.TakeProfitMarket, Status: order.New}, exp: true},
		{name: "triggered futures take profit without an amount", d: order.Detail{AssetType: asset.USDTMarginedFutures, Type: order.TakeProfitMarket, Status: order.Active, ExecutedAmount: 1}, exp: true},
		{name: "filled futures take profit without an amount", d: order.Detail{AssetType: asset.USDTMarginedFutures, Type: order.TakeProfitMarket, Status: order.Filled, ExecutedAmount: 1}},
		{name: "futures stop without an amount being triggered", d: order.Detail{AssetType: asset.USDTMarginedFutures, Type: order.StopMarket, Status: order.Pending}, exp: true},
		{name: "open futures stop without an amount", d: order.Detail{AssetType: asset.USDTMarginedFutures, Type: order.StopMarket, Status: order.Open}, exp: true},
		{name: "futures stop without an amount being cancelled", d: order.Detail{AssetType: asset.USDTMarginedFutures, Type: order.StopMarket, Status: order.PendingCancel}, exp: true},
		{name: "futures stop without an amount partly filled", d: order.Detail{AssetType: asset.USDTMarginedFutures, Type: order.StopMarket, Status: order.PartiallyFilled, ExecutedAmount: 1}, exp: true},
		{name: "cancelled futures stop without an amount", d: order.Detail{AssetType: asset.CoinMarginedFutures, Type: order.StopMarket, Status: order.Cancelled}},
		{name: "expired futures stop without an amount", d: order.Detail{AssetType: asset.CoinMarginedFutures, Type: order.StopMarket, Status: order.Expired}},
		{name: "futures stop without an amount or a status", d: order.Detail{AssetType: asset.CoinMarginedFutures, Type: order.StopMarket}},
		{name: "futures limit order without an amount", d: order.Detail{AssetType: asset.CoinMarginedFutures, Type: order.Limit, Status: order.New}},
		{name: "futures market order without an amount", d: order.Detail{AssetType: asset.CoinMarginedFutures, Type: order.Market, Status: order.New}},
		{name: "spot order list without an amount", d: order.Detail{AssetType: asset.Spot, Type: order.OCO, Status: order.Active}, exp: true},
		{name: "margin order list without an amount", d: order.Detail{AssetType: asset.Margin, Type: order.OCO, Status: order.New}, exp: true},
		{name: "finished order list without an amount", d: order.Detail{AssetType: asset.Spot, Type: order.OCO, Status: order.Closed}},
		{name: "rejected order list without an amount", d: order.Detail{AssetType: asset.Spot, Type: order.OCO, Status: order.Rejected}},
		{name: "order list without an amount or a status", d: order.Detail{AssetType: asset.Spot, Type: order.OCO}},
		{name: "wholly executed order list", d: order.Detail{AssetType: asset.Spot, Type: order.OCO, Amount: 2, ExecutedAmount: 2, Status: order.Active}},
		{name: "spot stop without an amount", d: order.Detail{AssetType: asset.Spot, Type: order.StopMarket, Status: order.New}},
		{name: "futures stop of another type without an amount", d: order.Detail{AssetType: asset.Futures, Type: order.Stop, Status: order.New}},
		{name: "futures take profit of another type without an amount", d: order.Detail{AssetType: asset.Futures, Type: order.TakeProfit, Status: order.New}},
		{name: "futures stop limit without an amount", d: order.Detail{AssetType: asset.Futures, Type: order.StopLimit, Status: order.New}},
		{name: "futures trailing stop without an amount", d: order.Detail{AssetType: asset.Futures, Type: order.TrailingStop, Status: order.New}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, isOpen(&tc.d), "isOpen should return whether the order can still change")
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
