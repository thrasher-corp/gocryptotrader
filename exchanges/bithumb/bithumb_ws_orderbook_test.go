package bithumb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestSynchroniseWebsocketOrderbook(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	// With no endpoints set, each job fails before it sends a request
	e.API.Endpoints = e.NewEndpoints()
	e.obm.jobs = make(chan job, maxWSOrderbookJobs)
	e.Websocket = sharedtestvalues.NewTestWebsocket()
	requireStopped := func(msg string) {
		t.Helper()
		stopped := make(chan struct{})
		go func() {
			e.Websocket.Wg.Wait()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(time.Second * 5):
			require.FailNow(t, msg)
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	e.SynchroniseWebsocketOrderbook(ctx)
	for range 2 {
		e.obm.jobs <- job{}
		require.Eventually(t, func() bool { return len(e.obm.jobs) == 0 }, time.Second*5, time.Millisecond, "SynchroniseWebsocketOrderbook must keep taking jobs")
	}
	cancel()
	requireStopped("SynchroniseWebsocketOrderbook must stop when its context ends")

	for range cap(e.obm.jobs) {
		e.obm.jobs <- job{}
	}
	e.SynchroniseWebsocketOrderbook(ctx)
	requireStopped("SynchroniseWebsocketOrderbook must stop when its context has ended")
	require.Empty(t, e.obm.jobs, "SynchroniseWebsocketOrderbook must drain pending jobs when its context has ended")

	for range cap(e.obm.jobs) {
		e.obm.jobs <- job{}
	}
	close(e.Websocket.ShutdownC)
	e.SynchroniseWebsocketOrderbook(t.Context())
	requireStopped("SynchroniseWebsocketOrderbook must stop when the websocket shuts down")
	assert.Empty(t, e.obm.jobs, "SynchroniseWebsocketOrderbook should drain pending jobs when the websocket shuts down")

	t.Run("retired worker cannot drain a replacement queue", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex := new(Exchange)
			ex.Websocket = sharedtestvalues.NewTestWebsocket()
			ex.obm.jobs = make(chan job, 1)
			ctx, retire := context.WithCancel(t.Context())
			ex.SynchroniseWebsocketOrderbook(ctx)
			synctest.Wait()
			ex.obm.jobs = make(chan job, 1)
			ex.obm.jobs <- job{Pair: testPair}
			retire()
			synctest.Wait()
			assert.Len(t, ex.obm.jobs, 1, "replacement job should stay queued")
		})
	})
}

func TestUpdateLocalBuffer(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.obm.state = make(map[currency.Code]map[currency.Code]map[asset.Item]*update)
	ex.obm.jobs = make(chan job, 1)
	ctx, retire := context.WithCancel(t.Context())
	retire()
	frame := &WsOrderbooks{List: []WsOrderbook{{Symbol: testPair}}}
	_, err := ex.UpdateLocalBuffer(ctx, frame)
	require.ErrorIs(t, err, context.Canceled, "an old socket's final frame must be rejected")
	assert.Empty(t, ex.obm.state, "retired reader should not buffer a frame")
	assert.Empty(t, ex.obm.jobs, "retired reader should not request a seed")
	_, err = ex.UpdateLocalBuffer(t.Context(), frame)
	require.NoError(t, err, "a live socket must accept the frame")
	assert.Len(t, ex.obm.jobs, 1, "the first live frame should request a seed")
}

func TestProcessJob(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "exchange setup must succeed")
	ctx, retire := context.WithCancel(t.Context())
	retire()
	require.ErrorIs(t, ex.processJob(ctx, testPair), context.Canceled, "a cancelled job must preserve the seed's cancellation error")
}

func TestSetupOrderbookManager(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	var requests atomic.Int32
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				assert.Fail(t, "retiring the socket should cancel the first seed")
			}
			return
		}
		_, err := w.Write([]byte(`{"status":"0000","data":{"timestamp":"1628835823605","bids":[{"price":"398","quantity":"2"}],"asks":[{"price":"402","quantity":"1"}]}}`))
		assert.NoError(t, err, "server should send the replacement seed")
	}))
	server.Start()
	ex := new(Exchange)
	require.NoError(t, testexch.SetupWithConfig(ex, func(cfg *config.Exchange) {
		cfg.API.Endpoints = map[string]string{exchange.RestSpot.String(): server.URL}
	}), "exchange must use the test REST endpoint")
	ex.Name = t.Name()
	ctx, retire := context.WithCancel(t.Context())
	defer retire()
	ex.setupOrderbookManager(ctx)
	require.NoError(t, ex.wsHandleData(ctx, nil, wsOrderbookResp), "first update must start a seed")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "first seed must reach the server")
	}
	retire()
	ex.setupOrderbookManager(t.Context())
	require.NoError(t, ex.wsHandleData(t.Context(), nil, wsOrderbookResp), "replacement update must start another seed")
	pair := currency.NewPairWithDelimiter("XLM", "KRW", "_")
	require.Eventually(t, func() bool {
		book, err := ex.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
		return err == nil && len(book.Bids) != 0 && book.Bids[0].Price == 398
	}, 5*time.Second, 10*time.Millisecond, "a cancelled seed must not prevent the replacement socket from loading the book")
	assert.Equal(t, int32(2), requests.Load(), "each socket should request one seed")
}

func TestSeedLocalCacheWithBook(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "exchange setup must succeed")
	ex.Name = t.Name()
	pair := currency.NewPairWithDelimiter("XLM", "KRW", "_")
	retired, retire := context.WithCancel(t.Context())
	retire()
	var book Orderbook
	book.Data.Timestamp = types.Time(time.Now())
	book.Data.Bids = OrderbookLevels{{Price: 398, Quantity: 2}}
	book.Data.Asks = OrderbookLevels{{Price: 402, Quantity: 1}}
	require.NoError(t, ex.SeedLocalCacheWithBook(t.Context(), pair, &book), "replacement socket must load its seed")
	book.Data.Timestamp = types.Time(time.Now().Add(-time.Minute))
	book.Data.Bids[0].Price = 397
	require.ErrorIs(t, ex.SeedLocalCacheWithBook(retired, pair, &book), context.Canceled, "late seed from a retired worker must be rejected")
	got, err := ex.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
	require.NoError(t, err, "book must remain available")
	require.NotEmpty(t, got.Bids, "book must retain bids")
	assert.Equal(t, 398.0, got.Bids[0].Price, "a retired worker should leave the replacement seed intact")
}
