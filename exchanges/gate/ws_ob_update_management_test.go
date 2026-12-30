package gate

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket/orderbookmanager"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

func TestFetchWebsocketOrderbookSnapshot(t *testing.T) {
	t.Parallel()
	_, err := e.fetchWSOrderbookSnapshot(t.Context(), currency.NewBTCUSDT(), asset.Spread)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	got, err := e.fetchWSOrderbookSnapshot(t.Context(), currency.NewBTCUSDT(), asset.USDTMarginedFutures)
	require.NoError(t, err)
	require.NotEmpty(t, got)
}

func TestExtractOrderbookLimit(t *testing.T) { //nolint:tparallel // Cases read the subscription added to e above and run in order
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Setup must not error")
	_, err := e.extractOrderbookLimit(1337)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = e.extractOrderbookLimit(asset.Spot)
	require.ErrorIs(t, err, subscription.ErrNotFound)

	err = e.Websocket.AddSubscriptions(nil, &subscription.Subscription{Channel: subscription.OrderbookChannel, Interval: kline.Interval(time.Millisecond * 420)})
	require.NoError(t, err)

	_, err = e.extractOrderbookLimit(asset.Spot)
	require.ErrorIs(t, err, errInvalidOrderbookUpdateInterval)

	err = e.Websocket.RemoveSubscriptions(nil, &subscription.Subscription{Channel: subscription.OrderbookChannel, Interval: kline.Interval(time.Millisecond * 420)})
	require.NoError(t, err)

	// Add dummy subscription so that it can be matched and a limit/level can be extracted for initial orderbook sync spot.
	err = e.Websocket.AddSubscriptions(nil, &subscription.Subscription{Channel: subscription.OrderbookChannel, Interval: kline.HundredMilliseconds})
	require.NoError(t, err)

	// Cases read the subscription added to e above and run in order
	for _, tc := range []struct {
		asset asset.Item
		exp   uint64
	}{
		{asset: asset.Spot, exp: 100},
		{asset: asset.USDTMarginedFutures, exp: futuresOrderbookUpdateLimit},
		{asset: asset.CoinMarginedFutures, exp: futuresOrderbookUpdateLimit},
		{asset: asset.DeliveryFutures, exp: deliveryFuturesUpdateLimit},
		{asset: asset.Options, exp: optionOrderbookUpdateLimit},
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			limit, err := e.extractOrderbookLimit(tc.asset)
			require.NoError(t, err)
			require.Equal(t, tc.exp, limit)
		})
	}
}

func TestCheckPendingUpdate(t *testing.T) {
	t.Parallel()

	skip, err := checkPendingUpdate(100, 100, &orderbook.Update{UpdateID: 100})
	require.NoError(t, err)
	require.True(t, skip)

	_, err = checkPendingUpdate(100, 102, &orderbook.Update{UpdateID: 102})
	require.ErrorIs(t, err, orderbookmanager.ErrOrderbookSnapshotOutdated)

	skip, err = checkPendingUpdate(100, 101, &orderbook.Update{UpdateID: 101})
	require.NoError(t, err)
	require.False(t, skip)
}

func TestOBManagerProcessOrderbookUpdateHTTPMocked(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Setup must not error")
	e.Name = "ManagerHTTPMocked"
	require.NoError(t, testexch.MockHTTPInstance(e), "MockHTTPInstance must not error")
	require.NoError(t, storeTestPairs(e), "storeTestPairs must not error")

	// Add dummy subscription so that it can be matched and a limit/level can be extracted for initial orderbook sync spot.
	err := e.Websocket.AddSubscriptions(nil, &subscription.Subscription{Channel: subscription.OrderbookChannel, Interval: kline.TwentyMilliseconds})
	require.NoError(t, err)

	m := orderbookmanager.NewUpdateManager(&orderbookmanager.UpdateManagerParams{
		FetchDelay:         0,
		FetchDeadline:      orderbookmanager.DefaultWSOrderbookUpdateDeadline,
		FetchOrderbook:     e.fetchWSOrderbookSnapshot,
		CheckPendingUpdate: checkPendingUpdate,
		Orderbook:          &e.Websocket.Orderbook,
	})
	err = m.ProcessOrderbookUpdate(t.Context(), 27596272446, &orderbook.Update{
		UpdateID:   27596272447,
		Pair:       currency.NewBTCUSDT(),
		Asset:      asset.Spot,
		AllowEmpty: true,
		UpdateTime: time.Now(),
	})
	require.NoError(t, err, "ProcessOrderbookUpdate must not error")

	// Wait for the background sync goroutine to complete and orderbook to be synced
	require.Eventually(t, func() bool {
		_, err := e.Websocket.Orderbook.LastUpdateID(currency.NewBTCUSDT(), asset.Spot)
		return err == nil
	}, time.Second*30, time.Millisecond*50, "orderbook must eventually be synced")

	err = m.ProcessOrderbookUpdate(t.Context(), 27596272448, &orderbook.Update{
		UpdateID:   27596272449,
		Pair:       currency.NewBTCUSDT(),
		Asset:      asset.Spot,
		AllowEmpty: true,
		UpdateTime: time.Now(),
	})
	require.NoError(t, err, "ProcessOrderbookUpdate must not error on synced orderbook")

	id, err := e.Websocket.Orderbook.LastUpdateID(currency.NewBTCUSDT(), asset.Spot)
	require.NoError(t, err, "LastUpdateID must not error")
	assert.Equal(t, int64(27596272449), id, "LastUpdateID should be updated to orderbook.Update.UpdateID")
}

func TestOrderbookRecoveryAfterSocketRetirement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		asset   asset.Item
		pair    currency.Pair
		process func(*Exchange, context.Context, []byte, asset.Item, time.Time) error
	}{
		{
			asset:   asset.CoinMarginedFutures,
			pair:    currency.NewBTCUSD().Format(currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter}),
			process: (*Exchange).processFuturesOrderbookUpdate,
		},
		{
			asset:   asset.Options,
			pair:    currency.NewPairWithDelimiter("BTC", "USDT-20211130-65000-C", currency.UnderscoreDelimiter),
			process: (*Exchange).processOptionsOrderbookUpdate,
		},
	} {
		t.Run(tc.asset.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "exchange setup must succeed")
				ex.Name = t.Name()
				var fetches int
				ex.wsOBUpdateMgr = orderbookmanager.NewUpdateManager(&orderbookmanager.UpdateManagerParams{
					FetchDelay:    orderbookmanager.DefaultWSOrderbookUpdateTimeDelay,
					FetchDeadline: orderbookmanager.DefaultWSOrderbookUpdateDeadline,
					FetchOrderbook: func(_ context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error) {
						fetches++
						return &orderbook.Book{
							Exchange: ex.Name, Pair: p, Asset: a, LastUpdateID: 101, LastUpdated: time.Now(),
							Bids: orderbook.Levels{{Price: 5, Amount: 1}},
							Asks: orderbook.Levels{{Price: 7, Amount: 1}},
						}, nil
					},
					CheckPendingUpdate: checkPendingUpdate,
					Orderbook:          &ex.Websocket.Orderbook,
				})
				update := func(first, last int64) []byte {
					return fmt.Appendf(nil, `{"t":%d,"s":"%s","U":%d,"u":%d,"b":[{"p":"6","s":2}]}`, time.Now().UnixMilli(), tc.pair, first, last)
				}
				ctx, retire := context.WithCancel(t.Context())
				require.NoError(t, tc.process(ex, ctx, update(100, 101), tc.asset, time.Now()), "the first socket must start a sync")
				time.Sleep(orderbookmanager.DefaultWSOrderbookUpdateTimeDelay / 2)
				retire()
				synctest.Wait()

				require.NoError(t, tc.process(ex, t.Context(), update(102, 103), tc.asset, time.Now()), "the replacement socket's update must be accepted")
				time.Sleep(orderbookmanager.DefaultWSOrderbookUpdateTimeDelay)
				synctest.Wait()
				id, err := ex.Websocket.Orderbook.LastUpdateID(tc.pair, tc.asset)
				require.NoError(t, err, "the replacement socket must sync the book")
				assert.Equal(t, int64(103), id, "the book should include the replacement socket's update")
				assert.Equal(t, 1, fetches, "only the replacement socket should fetch a snapshot")
			})
		})
	}
}
